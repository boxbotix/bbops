// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package copmcp

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/boxbotix/bbops/internal/copvocab"
)

const (
	// CopilotStatusPath reports whether the optional Copilot broker is enabled.
	CopilotStatusPath = "/cop/copilot/status"
	// CopilotSessionPath mints a short-lived loopback bearer session token.
	CopilotSessionPath = "/cop/copilot/session"
	// CopilotTurnPath runs one firewalled Copilot prompt turn against the configured backend.
	CopilotTurnPath = "/cop/copilot/turn"

	// CopilotModeOpenAICompatibleHTTP is the single supported Copilot backend mode.
	CopilotModeOpenAICompatibleHTTP = "openai-compatible-http"

	// MaxCopilotConfigBytes caps -copilot-config JSON files at 64 KiB.
	MaxCopilotConfigBytes int64 = 64 * 1024
	// MaxCopilotSessions bounds live in-memory short-lived session tokens.
	MaxCopilotSessions = 16
	// MinCopilotSessionTTLSec bounds the shortest session token lifetime.
	MinCopilotSessionTTLSec = 60
	// MaxCopilotSessionTTLSec bounds the longest session token lifetime.
	MaxCopilotSessionTTLSec = 900
	// DefaultCopilotSessionTTLSec is the default session token lifetime (5 min).
	DefaultCopilotSessionTTLSec = 300

	maxCopilotPromptBytes    = 2048
	maxCopilotTurnBodyBytes  = 8192
	maxCopilotUpstreamBytes  = 1 << 20
	maxCopilotToolRounds     = 3
	defaultCopilotTimeoutSec = 20
	maxCopilotTimeoutSec     = 60
	minCopilotTimeoutSec     = 5
)

// CopilotConfig configures the optional loopback-brokered Copilot session
// adapter loaded via `-copilot-config <path>`. Disabled by default.
type CopilotConfig struct {
	Enabled           bool     `json:"enabled"`
	Mode              string   `json:"mode,omitempty"`
	EndpointURL       string   `json:"endpoint_url,omitempty"`
	Model             string   `json:"model,omitempty"`
	APIKeyEnv         string   `json:"api_key_env,omitempty"`
	AllowedHosts      []string `json:"allowed_hosts,omitempty"`
	SessionTTLSec     int      `json:"session_ttl_sec,omitempty"`
	RequestTimeoutSec int      `json:"request_timeout_sec,omitempty"`
}

// ResolvedCopilotConfig holds validated runtime settings for the Copilot broker.
type ResolvedCopilotConfig struct {
	Enabled        bool
	Mode           string
	EndpointURL    string
	Model          string
	APIKey         string
	AllowedHosts   []string
	SessionTTL     time.Duration
	RequestTimeout time.Duration
}

// SecretStrings returns secret values that must be redacted from host logs.
func (c CopilotConfig) SecretStrings() []string {
	var secrets []string
	if envName := strings.TrimSpace(c.APIKeyEnv); envName != "" {
		if val := strings.TrimSpace(os.Getenv(envName)); val != "" {
			secrets = append(secrets, val)
		}
	}
	if parsed, err := url.Parse(strings.TrimSpace(c.EndpointURL)); err == nil && parsed.User != nil {
		if pass, ok := parsed.User.Password(); ok && pass != "" {
			secrets = append(secrets, pass)
		}
	}
	return secrets
}

// LoadCopilotConfigFile reads and strictly validates a regular (non-symlink)
// JSON `-copilot-config` file offline before any network listeners bind.
func LoadCopilotConfigFile(path string) (CopilotConfig, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return CopilotConfig{}, nil
	}
	absPath, err := filepath.Abs(trimmed)
	if err != nil {
		return CopilotConfig{}, fmt.Errorf("copmcp: resolve copilot config %q: %w", trimmed, err)
	}
	info, err := os.Lstat(absPath)
	if err != nil {
		return CopilotConfig{}, fmt.Errorf("copmcp: stat copilot config %q: %w", trimmed, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return CopilotConfig{}, fmt.Errorf("copmcp: copilot config %q must be a regular non-symlink file", trimmed)
	}
	if info.Size() > MaxCopilotConfigBytes {
		return CopilotConfig{}, fmt.Errorf("copmcp: copilot config %q exceeds %d bytes", trimmed, MaxCopilotConfigBytes)
	}
	raw, err := os.ReadFile(absPath)
	if err != nil {
		return CopilotConfig{}, fmt.Errorf("copmcp: read copilot config %q: %w", trimmed, err)
	}
	var cfg CopilotConfig
	if err := decodeStrictJSONObject(raw, &cfg); err != nil {
		return CopilotConfig{}, fmt.Errorf("copmcp: parse copilot config %q: %w", trimmed, err)
	}
	if _, err := cfg.Validate(); err != nil {
		return CopilotConfig{}, err
	}
	return cfg, nil
}

// Validate checks CopilotConfig invariants offline without dialing the network.
func (c CopilotConfig) Validate() (ResolvedCopilotConfig, error) {
	if !c.Enabled {
		return ResolvedCopilotConfig{Enabled: false, Mode: "disabled"}, nil
	}
	mode := strings.TrimSpace(c.Mode)
	if mode == "" {
		mode = CopilotModeOpenAICompatibleHTTP
	}
	if mode != CopilotModeOpenAICompatibleHTTP {
		return ResolvedCopilotConfig{}, fmt.Errorf("copmcp: unsupported copilot mode %q (only %q is supported)", mode, CopilotModeOpenAICompatibleHTTP)
	}
	rawURL := strings.TrimSpace(c.EndpointURL)
	if rawURL == "" {
		return ResolvedCopilotConfig{}, errors.New("copmcp: copilot endpoint_url is required when enabled")
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return ResolvedCopilotConfig{}, fmt.Errorf("copmcp: invalid copilot endpoint_url %q", rawURL)
	}
	if parsed.User != nil {
		return ResolvedCopilotConfig{}, errors.New("copmcp: embedded credentials in copilot endpoint_url are forbidden; use api_key_env")
	}
	allowed := normalizeAllowedHosts(c.AllowedHosts)
	if err := validateAllowedHost(parsed.Hostname(), allowed); err != nil {
		return ResolvedCopilotConfig{}, err
	}
	model := strings.TrimSpace(c.Model)
	if model == "" {
		return ResolvedCopilotConfig{}, errors.New("copmcp: copilot model is required when enabled")
	}
	ttlSec := c.SessionTTLSec
	if ttlSec == 0 {
		ttlSec = DefaultCopilotSessionTTLSec
	}
	if ttlSec < MinCopilotSessionTTLSec || ttlSec > MaxCopilotSessionTTLSec {
		return ResolvedCopilotConfig{}, fmt.Errorf("copmcp: session_ttl_sec %d out of [%d..%d]", ttlSec, MinCopilotSessionTTLSec, MaxCopilotSessionTTLSec)
	}
	timeoutSec := c.RequestTimeoutSec
	if timeoutSec == 0 {
		timeoutSec = defaultCopilotTimeoutSec
	}
	if timeoutSec < minCopilotTimeoutSec || timeoutSec > maxCopilotTimeoutSec {
		return ResolvedCopilotConfig{}, fmt.Errorf("copmcp: request_timeout_sec %d out of [%d..%d]", timeoutSec, minCopilotTimeoutSec, maxCopilotTimeoutSec)
	}

	var apiKey string
	if envName := strings.TrimSpace(c.APIKeyEnv); envName != "" {
		apiKey = strings.TrimSpace(os.Getenv(envName))
	}

	return ResolvedCopilotConfig{
		Enabled:        true,
		Mode:           mode,
		EndpointURL:    rawURL,
		Model:          model,
		APIKey:         apiKey,
		AllowedHosts:   allowed,
		SessionTTL:     time.Duration(ttlSec) * time.Second,
		RequestTimeout: time.Duration(timeoutSec) * time.Second,
	}, nil
}

type copilotSession struct {
	token     string
	expiresAt time.Time
}

type copilotBroker struct {
	cfg    ResolvedCopilotConfig
	server *Server
	client *http.Client
	now    func() time.Time

	mu       sync.Mutex
	sessions []copilotSession
}

func newCopilotBroker(cfg ResolvedCopilotConfig, srv *Server, now func() time.Time) *copilotBroker {
	b := &copilotBroker{
		cfg:    cfg,
		server: srv,
		now:    now,
	}
	if cfg.Enabled {
		b.client = newGuardedCopilotHTTPClient(cfg.AllowedHosts, cfg.RequestTimeout)
	}
	return b
}

// ServeCopilotStatus handles GET /cop/copilot/status (never leaks secrets or endpoint URLs).
func (s *Server) ServeCopilotStatus(w http.ResponseWriter, _ *http.Request) {
	if s.copilot == nil || !s.copilot.cfg.Enabled {
		writeJSONEnvelope(w, http.StatusOK, map[string]any{
			"enabled": false,
			"mode":    "disabled",
			"reason":  "offline / unconfigured",
		})
		return
	}
	writeJSONEnvelope(w, http.StatusOK, map[string]any{
		"enabled":         true,
		"mode":            s.copilot.cfg.Mode,
		"model":           s.copilot.cfg.Model,
		"session_ttl_sec": int(s.copilot.cfg.SessionTTL / time.Second),
	})
}

// ServeCopilotSession handles POST /cop/copilot/session, minting a short-lived
// loopback-only session token (max 16 active sessions).
func (s *Server) ServeCopilotSession(w http.ResponseWriter, r *http.Request) {
	if s.copilot == nil || !s.copilot.cfg.Enabled {
		writeJSONError(w, http.StatusServiceUnavailable, "copilot_disabled", "copilot is disabled (start bbops with -copilot-config to enable)")
		return
	}
	if !isLoopbackRemoteAddr(r.RemoteAddr) {
		writeJSONError(w, http.StatusForbidden, "loopback_only", "copilot sessions are restricted to loopback clients")
		return
	}
	sess, err := s.copilot.issueSession()
	if err != nil {
		writeJSONError(w, http.StatusTooManyRequests, "session_limit_reached", err.Error())
		return
	}
	writeJSONEnvelope(w, http.StatusOK, map[string]any{
		"ok": true,
		"session": map[string]any{
			"token":           sess.token,
			"expires_at":      sess.expiresAt.UTC().Format(time.RFC3339Nano),
			"session_ttl_sec": int(s.copilot.cfg.SessionTTL / time.Second),
			"mode":            s.copilot.cfg.Mode,
			"model":           s.copilot.cfg.Model,
		},
	})
}

// CopilotActionRecord documents one tool invocation executed (or blocked) during a turn.
type CopilotActionRecord struct {
	Tool    string `json:"tool"`
	Status  string `json:"status"`
	Summary string `json:"summary,omitempty"`
	Result  any    `json:"result,omitempty"`
	Error   string `json:"error,omitempty"`
}

// ServeCopilotTurn handles POST /cop/copilot/turn authenticated by a short-lived
// loopback bearer token, routing every upstream tool call through Server.CallTool.
func (s *Server) ServeCopilotTurn(w http.ResponseWriter, r *http.Request, shutdownCtx context.Context) {
	if s.copilot == nil || !s.copilot.cfg.Enabled {
		writeJSONError(w, http.StatusServiceUnavailable, "copilot_disabled", "copilot is disabled (start bbops with -copilot-config to enable)")
		return
	}
	if !isLoopbackRemoteAddr(r.RemoteAddr) {
		writeJSONError(w, http.StatusForbidden, "loopback_only", "copilot turns are restricted to loopback clients")
		return
	}
	token := extractBearerToken(r.Header.Get("Authorization"))
	if !s.copilot.validateSession(token) {
		writeJSONError(w, http.StatusUnauthorized, "invalid_session", "missing, invalid, or expired copilot session token")
		return
	}
	raw, ok := readBoundedBody(w, r, maxCopilotTurnBodyBytes)
	if !ok {
		return
	}
	var req struct {
		Prompt string `json:"prompt"`
	}
	if err := decodeStrictJSONObject(raw, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" || len(prompt) > maxCopilotPromptBytes {
		writeJSONError(w, http.StatusBadRequest, "invalid_prompt", fmt.Sprintf("prompt must be 1..%d bytes", maxCopilotPromptBytes))
		return
	}

	reqCtx, cleanup := bindShutdownContext(r.Context(), shutdownCtx)
	defer cleanup()

	reply, actions, blocked, err := s.copilot.executeTurn(reqCtx, prompt)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, "copilot_upstream_error", err.Error())
		return
	}
	writeJSONEnvelope(w, http.StatusOK, map[string]any{
		"ok":              true,
		"reply":           reply,
		"actions":         actions,
		"blocked_actions": blocked,
		"attribution":     s.buildAttribution(s.now().UTC(), 0, false),
	})
}

func (b *copilotBroker) issueSession() (copilotSession, error) {
	now := b.now().UTC()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pruneExpiredLocked(now)
	if len(b.sessions) >= MaxCopilotSessions {
		return copilotSession{}, fmt.Errorf("copmcp: maximum active copilot sessions (%d) reached", MaxCopilotSessions)
	}
	secret, err := randomHexBytes(32)
	if err != nil {
		return copilotSession{}, err
	}
	sess := copilotSession{
		token:     "cop_" + secret,
		expiresAt: now.Add(b.cfg.SessionTTL),
	}
	b.sessions = append(b.sessions, sess)
	return sess, nil
}

func (b *copilotBroker) validateSession(token string) bool {
	if token == "" {
		return false
	}
	now := b.now().UTC()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pruneExpiredLocked(now)
	for _, sess := range b.sessions {
		if subtle.ConstantTimeCompare([]byte(sess.token), []byte(token)) == 1 && now.Before(sess.expiresAt) {
			return true
		}
	}
	return false
}

func (b *copilotBroker) pruneExpiredLocked(now time.Time) {
	kept := b.sessions[:0]
	for _, sess := range b.sessions {
		if now.Before(sess.expiresAt) {
			kept = append(kept, sess)
		}
	}
	b.sessions = kept
}

type chatMessage struct {
	Role       string         `json:"role"`
	Content    string         `json:"content,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
	ToolCalls  []chatToolCall `json:"tool_calls,omitempty"`
}

type chatToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type chatCompletionResponse struct {
	Choices []struct {
		Message chatMessage `json:"message"`
	} `json:"choices"`
}

func (b *copilotBroker) executeTurn(ctx context.Context, prompt string) (string, []CopilotActionRecord, []CopilotActionRecord, error) {
	tools := b.buildOpenAITools()
	messages := []chatMessage{
		{
			Role: "system",
			Content: "You are the bbops COP analyst and read-only viewport director. " +
				"Use only the provided SKG query, viewport, and annotation tools. " +
				"Never attempt vehicle actuation (arm, disarm, takeoff, teleop, or MAVLink commands); " +
				"always report feed source and staleness or offline fallback status.",
		},
		{Role: "user", Content: prompt},
	}

	actions := make([]CopilotActionRecord, 0)
	blocked := make([]CopilotActionRecord, 0)

	for round := 0; round < maxCopilotToolRounds; round++ {
		respMsg, err := b.callChatCompletions(ctx, messages, tools)
		if err != nil {
			return "", actions, blocked, err
		}
		if len(respMsg.ToolCalls) == 0 {
			reply := strings.TrimSpace(respMsg.Content)
			if reply == "" && len(blocked) > 0 {
				reply = "Request blocked by the Hard Actuation Firewall: vehicle actuation is restricted to the human GCS Vehicle control panel."
			}
			return reply, actions, blocked, nil
		}
		messages = append(messages, respMsg)
		for _, tc := range respMsg.ToolCalls {
			toolName := strings.TrimSpace(tc.Function.Name)
			rawArgs := json.RawMessage(strings.TrimSpace(tc.Function.Arguments))
			if len(rawArgs) == 0 {
				rawArgs = json.RawMessage(`{}`)
			}
			res, callErr := b.server.CallTool(ctx, toolName, rawArgs, copvocab.AnnotationAuthorCopilot)
			if callErr != nil {
				var te *ToolError
				if errors.As(callErr, &te) && te.Reason == "actuation_forbidden" {
					blocked = append(blocked, CopilotActionRecord{
						Tool:   toolName,
						Status: "blocked",
						Error:  te.Message,
					})
				} else {
					actions = append(actions, CopilotActionRecord{
						Tool:   toolName,
						Status: "error",
						Error:  callErr.Error(),
					})
				}
				errJSON, _ := json.Marshal(map[string]any{"ok": false, "error": callErr.Error()})
				messages = append(messages, chatMessage{
					Role:       "tool",
					ToolCallID: tc.ID,
					Content:    string(errJSON),
				})
				continue
			}
			actions = append(actions, CopilotActionRecord{
				Tool:   toolName,
				Status: "ok",
				Result: res,
			})
			resJSON, _ := json.Marshal(res)
			messages = append(messages, chatMessage{
				Role:       "tool",
				ToolCallID: tc.ID,
				Content:    string(resJSON),
			})
		}
	}

	finalMsg, err := b.callChatCompletions(ctx, messages, nil)
	if err != nil {
		return "", actions, blocked, err
	}
	return strings.TrimSpace(finalMsg.Content), actions, blocked, nil
}

func (b *copilotBroker) buildOpenAITools() []map[string]any {
	defs := b.server.ToolDefinitions()
	out := make([]map[string]any, 0, len(defs))
	for _, d := range defs {
		out = append(out, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        d.Name,
				"description": d.Description,
				"parameters":  d.InputSchema,
			},
		})
	}
	return out
}

func (b *copilotBroker) callChatCompletions(ctx context.Context, messages []chatMessage, tools []map[string]any) (chatMessage, error) {
	payload := map[string]any{
		"model":    b.cfg.Model,
		"messages": messages,
	}
	if len(tools) > 0 {
		payload["tools"] = tools
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return chatMessage{}, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, b.cfg.RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, b.cfg.EndpointURL, bytes.NewReader(body))
	if err != nil {
		return chatMessage{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if b.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+b.cfg.APIKey)
	}

	resp, err := b.client.Do(req)
	if err != nil {
		return chatMessage{}, fmt.Errorf("copilot upstream request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxCopilotUpstreamBytes+1))
	if err != nil {
		return chatMessage{}, fmt.Errorf("copilot upstream read failed: %w", err)
	}
	if len(raw) > maxCopilotUpstreamBytes {
		return chatMessage{}, errors.New("copilot upstream response exceeds 1 MiB limit")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return chatMessage{}, fmt.Errorf("copilot upstream returned HTTP %d", resp.StatusCode)
	}
	var decoded chatCompletionResponse
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return chatMessage{}, fmt.Errorf("decode copilot response: %w", err)
	}
	if len(decoded.Choices) == 0 {
		return chatMessage{}, errors.New("copilot upstream returned empty choices")
	}
	return decoded.Choices[0].Message, nil
}

func extractBearerToken(header string) string {
	fields := strings.Fields(strings.TrimSpace(header))
	if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") {
		return ""
	}
	return strings.TrimSpace(fields[1])
}

func isLoopbackRemoteAddr(remoteAddr string) bool {
	trimmed := strings.TrimSpace(remoteAddr)
	if trimmed == "" {
		return false
	}
	host := trimmed
	if h, _, err := net.SplitHostPort(trimmed); err == nil {
		host = h
	}
	addr, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return strings.EqualFold(host, "localhost")
	}
	return addr.IsLoopback()
}

func normalizeAllowedHosts(raw []string) []string {
	out := make([]string, 0, len(raw))
	for _, h := range raw {
		clean := strings.ToLower(strings.TrimSpace(h))
		if clean != "" {
			out = append(out, clean)
		}
	}
	return out
}

func isLoopbackHostname(host string) bool {
	lower := strings.ToLower(strings.TrimSpace(host))
	if lower == "localhost" {
		return true
	}
	if addr, err := netip.ParseAddr(lower); err == nil {
		return addr.IsLoopback()
	}
	return false
}

func validateAllowedHost(host string, allowed []string) error {
	clean := strings.ToLower(strings.TrimSpace(host))
	if clean == "" {
		return errors.New("copmcp: empty endpoint host")
	}
	if isLoopbackHostname(clean) {
		return nil
	}
	for _, a := range allowed {
		if clean == a {
			return nil
		}
	}
	return fmt.Errorf("copmcp: remote copilot host %q requires explicit allowed_hosts entry", host)
}

func newGuardedCopilotHTTPClient(allowedHosts []string, timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			if err := validateAllowedHost(host, allowedHosts); err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			if err != nil || len(ips) == 0 {
				return nil, fmt.Errorf("copmcp: resolve %q failed", host)
			}
			for _, ip := range ips {
				ip = ip.Unmap()
				if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
					return nil, fmt.Errorf("copmcp: blocked non-routable IP %s for %q", ip, host)
				}
				if !ip.IsLoopback() && len(allowedHosts) == 0 {
					return nil, fmt.Errorf("copmcp: non-loopback IP %s blocked without allowed_hosts", ip)
				}
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].Unmap().String(), port))
		},
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("copmcp: HTTP redirects are forbidden on copilot upstream")
		},
	}
}
