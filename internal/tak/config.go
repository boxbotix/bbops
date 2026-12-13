// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

// Package tak implements a clean-room outbound mTLS 1.2+ Cursor on Target
// (CoT) v2.0 XML client and opt-in vehicle position sharing exporter for bbops,
// derived from MITRE Case #06-0249 / DTIC ADA637348 (event.xsd v2.0,
// _contact.xsd, _track.xsd) and MIL-STD-2525C/D.
package tak

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/boxbotix/bbops/internal/copvocab"
	"github.com/boxbotix/bbops/internal/uxsvocab"
)

const (
	// EntityUpsertSubject is the JetStream subject used for external COP contact upserts.
	EntityUpsertSubject = "entity.cop.upsert"

	// DefaultMaxEventBytes is the streaming per-event CoT XML byte cap (64 KiB).
	DefaultMaxEventBytes = 64 * 1024
	// MinMaxEventBytes is the minimum configurable per-event byte cap.
	MinMaxEventBytes = 1024

	// DefaultQueueSize is the bounded decode queue capacity (drop-oldest on overflow).
	DefaultQueueSize = 256
	// DefaultMaxContacts is the fixed retained contact cap per TAK connection.
	DefaultMaxContacts = 512

	// DefaultFlushInterval is the 4 Hz batch flush cadence onto entity.cop.upsert.
	DefaultFlushInterval = 250 * time.Millisecond
	// DefaultPerContactInterval is the <= 1 Hz per-contact write coalesce interval.
	DefaultPerContactInterval = time.Second
	// DefaultMaxBatchSize is the maximum number of snapshots flushed per JetStream batch.
	DefaultMaxBatchSize = 64

	// DefaultMinTTL is the lower clamp on (stale - time).
	DefaultMinTTL = 5 * time.Second
	// DefaultMaxTTL is the upper clamp on (stale - time).
	DefaultMaxTTL = 24 * time.Hour
	// DefaultClockSkewWindow is the timely arrival tolerance (|received - time| <= 5m).
	DefaultClockSkewWindow = 5 * time.Minute
	// DefaultSkewClampTTL is the maximum clamped TTL for clock-skewed events (15m).
	DefaultSkewClampTTL = 15 * time.Minute
	// DefaultExpiryGrace is the post-expiry grace window before revision-fenced deletion (60s).
	DefaultExpiryGrace = 60 * time.Second

	// DefaultReconnectInitial is the initial reconnect backoff (1s).
	DefaultReconnectInitial = time.Second
	// DefaultReconnectMax is the maximum reconnect backoff (30s).
	DefaultReconnectMax = 30 * time.Second
	// DefaultDialTimeout is the TCP/TLS dial and handshake timeout.
	DefaultDialTimeout = 10 * time.Second

	// DefaultShareMinInterval is the <= 1 Hz per-vehicle outbound CoT export rate cap.
	DefaultShareMinInterval = time.Second
	// DefaultShareStaleHorizon is the default CoT stale - time horizon for exported ownship vehicles.
	DefaultShareStaleHorizon = 15 * time.Second
	// DefaultBenchMaxExportAge is the default max_export_age (3s) for non-supervisory link tiers.
	DefaultBenchMaxExportAge = 3 * time.Second
	// DefaultSupervisoryMaxExportAge is the default max_export_age (10s) for mesh-supervisory links.
	DefaultSupervisoryMaxExportAge = 10 * time.Second
	// MinShareMaxExportAge is the minimum configurable sharing.max_export_age_ms (200ms).
	MinShareMaxExportAge = 200 * time.Millisecond
	// MaxShareMaxExportAge is the maximum configurable sharing.max_export_age_ms (5m).
	MaxShareMaxExportAge = 5 * time.Minute

	maxConfigFileBytes = 64 * 1024
)

// SharingConfig configures opt-in outbound CoT v2.0 XML position sharing for
// explicitly allowlisted local UXS vehicles. Disabled by default with an empty
// allowlist so receive-only deployments transmit zero vehicle markers.
type SharingConfig struct {
	Enabled        bool  `json:"enabled"`
	AllowSysIDs    []int `json:"allow_sysids,omitempty"`
	MinIntervalMs  int   `json:"min_interval_ms,omitempty"`
	MaxExportAgeMs int   `json:"max_export_age_ms,omitempty"`
	StaleSec       int   `json:"stale_sec,omitempty"`
}

// ResolvedSharingConfig carries validated opt-in outbound sharing settings.
type ResolvedSharingConfig struct {
	Enabled      bool
	AllowSysIDs  []uint8
	MinInterval  time.Duration
	MaxExportAge time.Duration // 0 uses each vehicle's active mavlink link-tier timeout (3s bench / 10s supervisory)
	StaleHorizon time.Duration
}

// Config configures the optional, disabled-by-default outbound mTLS TAK client.
// TLS file paths and PEM credentials stay strictly inside the Go host process
// and are never persisted in ConfigManager KV snapshots, HTTP/WS payloads, or logs.
type Config struct {
	Enabled    bool   `json:"enabled"`
	ServerSlug string `json:"server_slug"`
	Address    string `json:"address"`
	ServerName string `json:"server_name,omitempty"`
	CAFile     string `json:"ca_file"`
	CertFile   string `json:"cert_file"`
	KeyFile    string `json:"key_file"`

	MaxEventBytes        int           `json:"max_event_bytes,omitempty"`
	QueueSize            int           `json:"queue_size,omitempty"`
	MaxContacts          int           `json:"max_contacts,omitempty"`
	FlushIntervalMs      int           `json:"flush_interval_ms,omitempty"`
	PerContactIntervalMs int           `json:"per_contact_interval_ms,omitempty"`
	MaxBatchSize         int           `json:"max_batch_size,omitempty"`
	ClockSkewWindowSec   int           `json:"clock_skew_window_sec,omitempty"`
	SkewClampTTLSec      int           `json:"skew_clamp_ttl_sec,omitempty"`
	ExpiryGraceSec       int           `json:"expiry_grace_sec,omitempty"`
	ReconnectInitialMs   int           `json:"reconnect_initial_ms,omitempty"`
	ReconnectMaxMs       int           `json:"reconnect_max_ms,omitempty"`
	DialTimeoutMs        int           `json:"dial_timeout_ms,omitempty"`
	Sharing              SharingConfig `json:"sharing,omitempty"`
}

// ResolvedConfig carries validated TAK settings with all defaults applied.
type ResolvedConfig struct {
	Enabled            bool
	ServerSlug         string
	Address            string
	ServerName         string
	CAFile             string
	CertFile           string
	KeyFile            string
	MaxEventBytes      int
	QueueSize          int
	MaxContacts        int
	FlushInterval      time.Duration
	PerContactInterval time.Duration
	MaxBatchSize       int
	ClockSkewWindow    time.Duration
	SkewClampTTL       time.Duration
	ExpiryGrace        time.Duration
	ReconnectInitial   time.Duration
	ReconnectMax       time.Duration
	DialTimeout        time.Duration
	Sharing            ResolvedSharingConfig
}

// LoadConfigFile reads and strictly decodes a JSON TAK client config file
// (rejecting unknown fields, trailing data, and files exceeding 64 KiB).
func LoadConfigFile(path string) (Config, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return Config{}, errors.New("tak: empty config path")
	}
	f, err := os.Open(trimmed)
	if err != nil {
		return Config{}, errors.New("tak: open config file failed")
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return Config{}, errors.New("tak: stat config file failed")
	}
	if !info.Mode().IsRegular() {
		return Config{}, errors.New("tak: config path must be a regular file")
	}
	if info.Size() > maxConfigFileBytes {
		return Config{}, fmt.Errorf("tak: config file exceeds %d bytes", maxConfigFileBytes)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxConfigFileBytes+1))
	if err != nil {
		return Config{}, errors.New("tak: read config file failed")
	}
	if len(raw) > maxConfigFileBytes {
		return Config{}, fmt.Errorf("tak: config file exceeds %d bytes", maxConfigFileBytes)
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var cfg Config
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("tak: parse config JSON: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return Config{}, errors.New("tak: unexpected trailing JSON data in config")
	}
	return cfg, nil
}

// SecretStrings returns non-empty credential file paths so host logging
// layers can redact them as defense-in-depth.
func (c Config) SecretStrings() []string {
	var out []string
	for _, s := range []string{c.CAFile, c.CertFile, c.KeyFile} {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// Validate checks cfg offline (without dialing TCP) and returns a ResolvedConfig.
// When cfg.Enabled is false, validation succeeds immediately with zero required
// endpoints or certificate files. When cfg.Enabled is true, endpoint syntax,
// server_slug, bounds, and PEM certificate/key/CA files are all verified offline.
// Error messages never echo credential file paths or PEM contents.
func (c Config) Validate() (ResolvedConfig, error) {
	if !c.Enabled {
		return ResolvedConfig{Enabled: false}, nil
	}
	slug, err := copvocab.NormalizeProviderSlug(c.ServerSlug)
	if err != nil {
		return ResolvedConfig{}, fmt.Errorf("tak: invalid server_slug: %w", err)
	}

	addr := strings.TrimSpace(c.Address)
	if addr == "" {
		return ResolvedConfig{}, errors.New("tak: address is required when enabled")
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil || strings.TrimSpace(host) == "" {
		return ResolvedConfig{}, errors.New("tak: address must be host:port")
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return ResolvedConfig{}, errors.New("tak: address port must be in 1..65535")
	}

	serverName := strings.TrimSpace(c.ServerName)
	if serverName == "" {
		serverName = host
	}
	if strings.ContainsAny(serverName, " \t\r\n/\\") {
		return ResolvedConfig{}, errors.New("tak: invalid server_name")
	}

	if strings.TrimSpace(c.CAFile) == "" {
		return ResolvedConfig{}, errors.New("tak: ca_file is required when enabled")
	}
	if strings.TrimSpace(c.CertFile) == "" {
		return ResolvedConfig{}, errors.New("tak: cert_file is required when enabled")
	}
	if strings.TrimSpace(c.KeyFile) == "" {
		return ResolvedConfig{}, errors.New("tak: key_file is required when enabled")
	}

	maxEventBytes := c.MaxEventBytes
	if maxEventBytes == 0 {
		maxEventBytes = DefaultMaxEventBytes
	}
	if maxEventBytes < MinMaxEventBytes || maxEventBytes > DefaultMaxEventBytes {
		return ResolvedConfig{}, fmt.Errorf("tak: max_event_bytes %d out of [%d, %d]", maxEventBytes, MinMaxEventBytes, DefaultMaxEventBytes)
	}

	queueSize := c.QueueSize
	if queueSize == 0 {
		queueSize = DefaultQueueSize
	}
	if queueSize < 1 || queueSize > DefaultQueueSize {
		return ResolvedConfig{}, fmt.Errorf("tak: queue_size %d out of [1, %d]", queueSize, DefaultQueueSize)
	}

	maxContacts := c.MaxContacts
	if maxContacts == 0 {
		maxContacts = DefaultMaxContacts
	}
	if maxContacts < 1 || maxContacts > DefaultMaxContacts {
		return ResolvedConfig{}, fmt.Errorf("tak: max_contacts %d out of [1, %d]", maxContacts, DefaultMaxContacts)
	}

	flushInterval := DefaultFlushInterval
	if c.FlushIntervalMs < 0 {
		return ResolvedConfig{}, errors.New("tak: flush_interval_ms must be non-negative")
	}
	if c.FlushIntervalMs > 0 {
		flushInterval = time.Duration(c.FlushIntervalMs) * time.Millisecond
		if flushInterval < DefaultFlushInterval {
			return ResolvedConfig{}, fmt.Errorf("tak: flush_interval_ms %d must be >= %d (<= 4 Hz)", c.FlushIntervalMs, DefaultFlushInterval.Milliseconds())
		}
	}

	perContactInterval := DefaultPerContactInterval
	if c.PerContactIntervalMs < 0 {
		return ResolvedConfig{}, errors.New("tak: per_contact_interval_ms must be non-negative")
	}
	if c.PerContactIntervalMs > 0 {
		perContactInterval = time.Duration(c.PerContactIntervalMs) * time.Millisecond
		if perContactInterval < DefaultPerContactInterval {
			return ResolvedConfig{}, fmt.Errorf("tak: per_contact_interval_ms %d must be >= %d (<= 1 Hz)", c.PerContactIntervalMs, DefaultPerContactInterval.Milliseconds())
		}
	}

	maxBatchSize := c.MaxBatchSize
	if maxBatchSize == 0 {
		maxBatchSize = DefaultMaxBatchSize
	}
	if maxBatchSize < 1 || maxBatchSize > DefaultMaxBatchSize {
		return ResolvedConfig{}, fmt.Errorf("tak: max_batch_size %d out of [1, %d]", maxBatchSize, DefaultMaxBatchSize)
	}

	clockSkew := DefaultClockSkewWindow
	if c.ClockSkewWindowSec < 0 {
		return ResolvedConfig{}, errors.New("tak: clock_skew_window_sec must be non-negative")
	}
	if c.ClockSkewWindowSec > 0 {
		clockSkew = time.Duration(c.ClockSkewWindowSec) * time.Second
	}

	skewClamp := DefaultSkewClampTTL
	if c.SkewClampTTLSec < 0 {
		return ResolvedConfig{}, errors.New("tak: skew_clamp_ttl_sec must be non-negative")
	}
	if c.SkewClampTTLSec > 0 {
		skewClamp = time.Duration(c.SkewClampTTLSec) * time.Second
	}

	expiryGrace := DefaultExpiryGrace
	if c.ExpiryGraceSec < 0 {
		return ResolvedConfig{}, errors.New("tak: expiry_grace_sec must be non-negative")
	}
	if c.ExpiryGraceSec > 0 {
		expiryGrace = time.Duration(c.ExpiryGraceSec) * time.Second
	}

	reconnectInit := DefaultReconnectInitial
	if c.ReconnectInitialMs < 0 {
		return ResolvedConfig{}, errors.New("tak: reconnect_initial_ms must be non-negative")
	}
	if c.ReconnectInitialMs > 0 {
		reconnectInit = time.Duration(c.ReconnectInitialMs) * time.Millisecond
	}

	reconnectMax := DefaultReconnectMax
	if c.ReconnectMaxMs < 0 {
		return ResolvedConfig{}, errors.New("tak: reconnect_max_ms must be non-negative")
	}
	if c.ReconnectMaxMs > 0 {
		reconnectMax = time.Duration(c.ReconnectMaxMs) * time.Millisecond
	}
	if reconnectMax < reconnectInit {
		return ResolvedConfig{}, errors.New("tak: reconnect_max_ms must be >= reconnect_initial_ms")
	}

	dialTimeout := DefaultDialTimeout
	if c.DialTimeoutMs < 0 {
		return ResolvedConfig{}, errors.New("tak: dial_timeout_ms must be non-negative")
	}
	if c.DialTimeoutMs > 0 {
		dialTimeout = time.Duration(c.DialTimeoutMs) * time.Millisecond
	}

	resolvedSharing, err := c.Sharing.Validate()
	if err != nil {
		return ResolvedConfig{}, err
	}

	resolved := ResolvedConfig{
		Enabled:            true,
		ServerSlug:         slug,
		Address:            addr,
		ServerName:         serverName,
		CAFile:             strings.TrimSpace(c.CAFile),
		CertFile:           strings.TrimSpace(c.CertFile),
		KeyFile:            strings.TrimSpace(c.KeyFile),
		MaxEventBytes:      maxEventBytes,
		QueueSize:          queueSize,
		MaxContacts:        maxContacts,
		FlushInterval:      flushInterval,
		PerContactInterval: perContactInterval,
		MaxBatchSize:       maxBatchSize,
		ClockSkewWindow:    clockSkew,
		SkewClampTTL:       skewClamp,
		ExpiryGrace:        expiryGrace,
		ReconnectInitial:   reconnectInit,
		ReconnectMax:       reconnectMax,
		DialTimeout:        dialTimeout,
		Sharing:            resolvedSharing,
	}

	if _, err := buildTLSConfig(resolved); err != nil {
		return ResolvedConfig{}, err
	}
	return resolved, nil
}

// Validate checks opt-in outbound sharing configuration bounds and returns a
// deterministic ResolvedSharingConfig with deduplicated sorted allow_sysids.
func (s SharingConfig) Validate() (ResolvedSharingConfig, error) {
	seen := make(map[uint8]struct{}, len(s.AllowSysIDs))
	allow := make([]uint8, 0, len(s.AllowSysIDs))
	for _, rawID := range s.AllowSysIDs {
		if rawID < int(uxsvocab.MinSysID) || rawID > int(uxsvocab.MaxSysID) {
			return ResolvedSharingConfig{}, fmt.Errorf("tak: sharing.allow_sysids entry %d out of [%d, %d]", rawID, uxsvocab.MinSysID, uxsvocab.MaxSysID)
		}
		id := uint8(rawID)
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		allow = append(allow, id)
	}
	slices.Sort(allow)

	minInterval := DefaultShareMinInterval
	if s.MinIntervalMs < 0 {
		return ResolvedSharingConfig{}, errors.New("tak: sharing.min_interval_ms must be non-negative")
	}
	if s.MinIntervalMs > 0 {
		minInterval = time.Duration(s.MinIntervalMs) * time.Millisecond
		if minInterval < DefaultShareMinInterval {
			return ResolvedSharingConfig{}, fmt.Errorf("tak: sharing.min_interval_ms %d must be >= %d (<= 1 Hz)", s.MinIntervalMs, DefaultShareMinInterval.Milliseconds())
		}
	}

	var maxExportAge time.Duration
	if s.MaxExportAgeMs < 0 {
		return ResolvedSharingConfig{}, errors.New("tak: sharing.max_export_age_ms must be non-negative")
	}
	if s.MaxExportAgeMs > 0 {
		maxExportAge = time.Duration(s.MaxExportAgeMs) * time.Millisecond
		if maxExportAge < MinShareMaxExportAge || maxExportAge > MaxShareMaxExportAge {
			return ResolvedSharingConfig{}, fmt.Errorf("tak: sharing.max_export_age_ms %d out of [%d, %d]", s.MaxExportAgeMs, MinShareMaxExportAge.Milliseconds(), MaxShareMaxExportAge.Milliseconds())
		}
	}

	staleHorizon := DefaultShareStaleHorizon
	if s.StaleSec < 0 {
		return ResolvedSharingConfig{}, errors.New("tak: sharing.stale_sec must be non-negative")
	}
	if s.StaleSec > 0 {
		staleHorizon = time.Duration(s.StaleSec) * time.Second
		if staleHorizon < DefaultMinTTL || staleHorizon > DefaultMaxTTL {
			return ResolvedSharingConfig{}, fmt.Errorf("tak: sharing.stale_sec %d out of [%d, %d]", s.StaleSec, int(DefaultMinTTL.Seconds()), int(DefaultMaxTTL.Seconds()))
		}
	}

	return ResolvedSharingConfig{
		Enabled:      s.Enabled,
		AllowSysIDs:  allow,
		MinInterval:  minInterval,
		MaxExportAge: maxExportAge,
		StaleHorizon: staleHorizon,
	}, nil
}

// buildTLSConfig constructs a strict mutual-TLS 1.2+ configuration using only
// the provisioned CA certificate, client certificate/key pair, and ServerName.
// Errors never include credential file paths or PEM contents.
func buildTLSConfig(cfg ResolvedConfig) (*tls.Config, error) {
	caPEM, err := os.ReadFile(cfg.CAFile)
	if err != nil {
		return nil, errors.New("tak: failed to read ca_file")
	}
	rootPool := x509.NewCertPool()
	if !rootPool.AppendCertsFromPEM(caPEM) {
		return nil, errors.New("tak: ca_file contains no valid PEM certificates")
	}

	certPEM, err := os.ReadFile(cfg.CertFile)
	if err != nil {
		return nil, errors.New("tak: failed to read cert_file")
	}
	keyPEM, err := os.ReadFile(cfg.KeyFile)
	if err != nil {
		return nil, errors.New("tak: failed to read key_file")
	}
	clientCert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, errors.New("tak: failed to load client certificate and private key pair")
	}

	return &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: false,
		RootCAs:            rootPool,
		Certificates:       []tls.Certificate{clientCert},
		ServerName:         cfg.ServerName,
	}, nil
}
