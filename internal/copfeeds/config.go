// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

// Package copfeeds implements clean-room OGC API - Connected Systems (Parts 1 & 2)
// and multi-source situational awareness edge adapters (ADS-B, AIS, weather, and
// static GeoJSON packs) publishing local-authority cop.contact.v1 snapshots onto
// JetStream `entity.cop.upsert`.
package copfeeds

import (
	"bytes"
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
	"sort"
	"strings"
	"time"

	"github.com/boxbotix/bbops/internal/copvocab"
)

const (
	// EntityUpsertSubject is the JetStream subject under ENTITY (`entity.>`) used for external COP contacts.
	EntityUpsertSubject = "entity.cop.upsert"

	// MinPollInterval enforces the <= 4 Hz per-feed edge rate governor floor.
	MinPollInterval = 250 * time.Millisecond

	// DefaultHTTPBodyCapBytes caps each upstream HTTP response body at 4 MiB.
	DefaultHTTPBodyCapBytes int64 = 4 << 20
	// DefaultFileByteCapBytes caps each static local GeoJSON pack at 8 MiB.
	DefaultFileByteCapBytes int64 = 8 << 20
	// DefaultHTTPTimeout bounds each upstream HTTP request.
	DefaultHTTPTimeout = 10 * time.Second

	// MaxConfigFileBytes caps the JSON configuration file loaded via -cop-feeds.
	MaxConfigFileBytes int64 = 1 << 20

	// Supported clean-room feed adapter types.
	FeedTypeCSAPI          = "csapi"
	FeedTypeADSBDump1090   = "adsb-dump1090"
	FeedTypeADSBOpenSky    = "adsb-opensky"
	FeedTypeAISJSON        = "ais-json"
	FeedTypeWeatherGeoJSON = "weather-geojson"
	FeedTypeStaticGeoJSON  = "static-geojson"
)

// Config is the root JSON document accepted by `-cop-feeds <path>`.
type Config struct {
	Feeds []FeedConfig `json:"feeds"`
}

// FeedConfig configures one external COP edge feed adapter.
type FeedConfig struct {
	ID           string            `json:"id"`
	Type         string            `json:"type"`
	URL          string            `json:"url,omitempty"`
	FilePath     string            `json:"file_path,omitempty"`
	Category     string            `json:"category,omitempty"`
	PollInterval string            `json:"poll_interval,omitempty"`
	TTLSec       *int              `json:"ttl_sec,omitempty"`
	AllowedHosts []string          `json:"allowed_hosts,omitempty"`
	Headers      map[string]string `json:"headers,omitempty"`
	HeaderEnv    map[string]string `json:"header_env,omitempty"`
	MaxBodyBytes int64             `json:"max_body_bytes,omitempty"`
}

type resolvedFeed struct {
	raw          FeedConfig
	providerSlug string
	pollInterval time.Duration
	maxBodyBytes int64
	defaultTTL   *int
	defaultCat   string
	scrubbedURI  string
	allowedHosts []string
	headers      map[string]string
}

// SecretStrings returns deduplicated secret values configured across all feeds
// (resolved header_env values, literal headers values, URL credentials, and
// URL query values) so the host runtime can redact them from diagnostic logs.
func (c Config) SecretStrings() []string {
	seen := make(map[string]struct{})
	add := func(v string) {
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return
		}
		seen[trimmed] = struct{}{}
	}
	for _, f := range c.Feeds {
		for _, v := range f.Headers {
			add(v)
		}
		for _, envName := range f.HeaderEnv {
			trimmedEnv := strings.TrimSpace(envName)
			if isValidEnvVarName(trimmedEnv) {
				add(os.Getenv(trimmedEnv))
			}
		}
		if u, err := url.Parse(strings.TrimSpace(f.URL)); err == nil {
			if u.User != nil {
				if pass, hasPass := u.User.Password(); hasPass {
					add(pass)
				} else {
					add(u.User.Username())
				}
			}
			for _, vals := range u.Query() {
				for _, v := range vals {
					add(v)
				}
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for s := range seen {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// LoadConfigFile reads and strictly validates a JSON COP feed configuration file.
// Symlinks, non-regular files, unknown JSON fields, disallowed hosts, and
// sub-250ms poll intervals fail closed before any network listeners bind.
func LoadConfigFile(path string) (Config, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return Config{}, nil
	}
	absPath, err := filepath.Abs(trimmed)
	if err != nil {
		return Config{}, fmt.Errorf("copfeeds: resolve config path %q: %w", trimmed, err)
	}
	data, err := readRegularFileBounded(absPath, MaxConfigFileBytes)
	if err != nil {
		return Config{}, fmt.Errorf("copfeeds: read config %q: %w", trimmed, err)
	}
	var cfg Config
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("copfeeds: parse config %q: %w", trimmed, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return Config{}, fmt.Errorf("copfeeds: unexpected trailing data in %q", trimmed)
	}
	if err := ValidateConfig(cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// ValidateConfig validates all feed definitions offline without making network calls.
func ValidateConfig(cfg Config) error {
	_, err := resolveFeeds(cfg.Feeds)
	return err
}

func resolveFeeds(feeds []FeedConfig) ([]resolvedFeed, error) {
	out := make([]resolvedFeed, 0, len(feeds))
	seen := make(map[string]struct{}, len(feeds))
	for i, f := range feeds {
		rf, err := resolveFeedConfig(f)
		if err != nil {
			return nil, fmt.Errorf("copfeeds: feed[%d] (%q): %w", i, f.ID, err)
		}
		if _, dup := seen[rf.providerSlug]; dup {
			return nil, fmt.Errorf("copfeeds: duplicate feed provider id %q", rf.providerSlug)
		}
		seen[rf.providerSlug] = struct{}{}
		out = append(out, rf)
	}
	return out, nil
}

func resolveFeedConfig(f FeedConfig) (resolvedFeed, error) {
	providerSlug, err := copvocab.NormalizeProviderSlug(f.ID)
	if err != nil {
		return resolvedFeed{}, fmt.Errorf("invalid id: %w", err)
	}

	isFileFeed := f.Type == FeedTypeStaticGeoJSON
	switch f.Type {
	case FeedTypeCSAPI, FeedTypeADSBDump1090, FeedTypeADSBOpenSky, FeedTypeAISJSON, FeedTypeWeatherGeoJSON, FeedTypeStaticGeoJSON:
	default:
		return resolvedFeed{}, fmt.Errorf("unsupported feed type %q", f.Type)
	}

	pollInterval, err := resolvePollInterval(f.Type, f.PollInterval)
	if err != nil {
		return resolvedFeed{}, err
	}

	if f.TTLSec != nil && *f.TTLSec < 0 {
		return resolvedFeed{}, fmt.Errorf("ttl_sec %d must be non-negative", *f.TTLSec)
	}
	var defaultTTL *int
	if f.TTLSec != nil {
		v := *f.TTLSec
		defaultTTL = &v
	} else {
		switch f.Type {
		case FeedTypeCSAPI, FeedTypeADSBDump1090, FeedTypeADSBOpenSky, FeedTypeAISJSON:
			v := 30
			defaultTTL = &v
		case FeedTypeWeatherGeoJSON:
			v := 300
			defaultTTL = &v
		}
	}

	defaultCat := strings.TrimSpace(f.Category)
	if defaultCat != "" && !copvocab.IsValidCategory(defaultCat) {
		return resolvedFeed{}, fmt.Errorf("invalid category %q", defaultCat)
	}
	if isFileFeed && defaultCat == "" {
		defaultCat = copvocab.CategoryGeofence
	}

	maxCap := DefaultHTTPBodyCapBytes
	if isFileFeed {
		maxCap = DefaultFileByteCapBytes
	}
	maxBody := maxCap
	if f.MaxBodyBytes < 0 {
		return resolvedFeed{}, fmt.Errorf("max_body_bytes %d must be positive", f.MaxBodyBytes)
	}
	if f.MaxBodyBytes > 0 {
		if f.MaxBodyBytes > maxCap {
			return resolvedFeed{}, fmt.Errorf("max_body_bytes %d exceeds maximum %d", f.MaxBodyBytes, maxCap)
		}
		maxBody = f.MaxBodyBytes
	}

	allowedHosts := normalizeAllowedHosts(f.AllowedHosts)

	resolvedHeaders, err := resolveFeedHeaders(f, isFileFeed)
	if err != nil {
		return resolvedFeed{}, err
	}

	var scrubbedURI string
	if isFileFeed {
		if strings.TrimSpace(f.URL) != "" {
			return resolvedFeed{}, errors.New("static-geojson feed must set file_path, not url")
		}
		fp := strings.TrimSpace(f.FilePath)
		if fp == "" {
			return resolvedFeed{}, errors.New("static-geojson feed requires file_path")
		}
		absPath, err := filepath.Abs(fp)
		if err != nil {
			return resolvedFeed{}, fmt.Errorf("resolve file_path: %w", err)
		}
		if err := checkRegularFileSafe(absPath, maxBody); err != nil {
			return resolvedFeed{}, err
		}
		f.FilePath = absPath
		scrubbedURI = "file://" + filepath.Base(absPath)
	} else {
		if strings.TrimSpace(f.FilePath) != "" {
			return resolvedFeed{}, errors.New("HTTP feed must set url, not file_path")
		}
		u, err := validateUpstreamFeedURL(f.URL, allowedHosts)
		if err != nil {
			return resolvedFeed{}, err
		}
		scrubbedURI = ScrubURI(u.String())
	}

	return resolvedFeed{
		raw:          f,
		providerSlug: providerSlug,
		pollInterval: pollInterval,
		maxBodyBytes: maxBody,
		defaultTTL:   defaultTTL,
		defaultCat:   defaultCat,
		scrubbedURI:  scrubbedURI,
		allowedHosts: allowedHosts,
		headers:      resolvedHeaders,
	}, nil
}

func resolveFeedHeaders(f FeedConfig, isFileFeed bool) (map[string]string, error) {
	if isFileFeed {
		if len(f.Headers) > 0 || len(f.HeaderEnv) > 0 {
			return nil, errors.New("static-geojson feed must not set headers or header_env")
		}
		return nil, nil
	}
	if len(f.Headers) == 0 && len(f.HeaderEnv) == 0 {
		return nil, nil
	}

	out := make(map[string]string, len(f.Headers)+len(f.HeaderEnv))
	seenLiteral := make(map[string]struct{}, len(f.Headers))
	literalKeys := make([]string, 0, len(f.Headers))
	for k := range f.Headers {
		literalKeys = append(literalKeys, k)
	}
	sort.Strings(literalKeys)
	for _, rawKey := range literalKeys {
		trimmedKey := strings.TrimSpace(rawKey)
		if !isValidHeaderName(trimmedKey) {
			return nil, fmt.Errorf("invalid header name %q", rawKey)
		}
		canon := http.CanonicalHeaderKey(trimmedKey)
		if _, dup := seenLiteral[canon]; dup {
			return nil, fmt.Errorf("duplicate header name %q", canon)
		}
		seenLiteral[canon] = struct{}{}
		val := f.Headers[rawKey]
		if strings.ContainsAny(val, "\r\n") {
			return nil, fmt.Errorf("header %q value contains forbidden CR/LF", canon)
		}
		out[canon] = val
	}

	seenEnv := make(map[string]struct{}, len(f.HeaderEnv))
	envKeys := make([]string, 0, len(f.HeaderEnv))
	for k := range f.HeaderEnv {
		envKeys = append(envKeys, k)
	}
	sort.Strings(envKeys)
	for _, rawKey := range envKeys {
		trimmedKey := strings.TrimSpace(rawKey)
		if !isValidHeaderName(trimmedKey) {
			return nil, fmt.Errorf("invalid header_env header name %q", rawKey)
		}
		canon := http.CanonicalHeaderKey(trimmedKey)
		if _, dup := seenEnv[canon]; dup {
			return nil, fmt.Errorf("duplicate header_env header name %q", canon)
		}
		seenEnv[canon] = struct{}{}
		envName := strings.TrimSpace(f.HeaderEnv[rawKey])
		if !isValidEnvVarName(envName) {
			return nil, fmt.Errorf("invalid header_env variable name %q for header %q", f.HeaderEnv[rawKey], canon)
		}
		val := strings.TrimSpace(os.Getenv(envName))
		if val == "" {
			continue
		}
		if strings.ContainsAny(val, "\r\n") {
			return nil, fmt.Errorf("header_env variable %q for header %q contains forbidden CR/LF", envName, canon)
		}
		out[canon] = val
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func isValidHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if isAlphaNum {
			continue
		}
		switch c {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
		default:
			return false
		}
	}
	return true
}

func isValidEnvVarName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}

func resolvePollInterval(feedType, raw string) (time.Duration, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		switch feedType {
		case FeedTypeWeatherGeoJSON:
			return 30 * time.Second, nil
		case FeedTypeStaticGeoJSON:
			return 60 * time.Second, nil
		default:
			return 2 * time.Second, nil
		}
	}
	d, err := time.ParseDuration(trimmed)
	if err != nil {
		return 0, fmt.Errorf("invalid poll_interval %q: %w", raw, err)
	}
	if d < MinPollInterval {
		return 0, fmt.Errorf("poll_interval %s violates <= 4 Hz rate governor floor (%s)", d, MinPollInterval)
	}
	return d, nil
}

func normalizeAllowedHosts(hosts []string) []string {
	if len(hosts) == 0 {
		return nil
	}
	out := make([]string, 0, len(hosts))
	for _, h := range hosts {
		trimmed := strings.ToLower(strings.TrimSpace(h))
		if trimmed == "" {
			continue
		}
		if hostOnly, _, err := net.SplitHostPort(trimmed); err == nil {
			trimmed = hostOnly
		}
		trimmed = strings.Trim(trimmed, "[]")
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func isLoopbackHostname(host string) bool {
	lower := strings.ToLower(strings.TrimSpace(host))
	if lower == "localhost" {
		return true
	}
	if ip, err := netip.ParseAddr(lower); err == nil {
		return ip.Unmap().IsLoopback()
	}
	return false
}

func isHostExplicitlyAllowed(host string, allowedHosts []string) bool {
	lower := strings.ToLower(strings.TrimSpace(host))
	for _, allowed := range allowedHosts {
		if lower == allowed {
			return true
		}
	}
	return false
}

func validateUpstreamFeedURL(rawURL string, allowedHosts []string) (*url.URL, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil, errors.New("empty upstream url")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" || u.Hostname() == "" {
		return nil, fmt.Errorf("invalid upstream url %q", ScrubURI(trimmed))
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("unsupported upstream url scheme %q (want http or https)", u.Scheme)
	}
	host := strings.ToLower(u.Hostname())
	if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
		unmapped := ip.Unmap()
		if isBlockedAddress(unmapped) {
			return nil, fmt.Errorf("blocked upstream address %s", unmapped)
		}
	}
	if !isLoopbackHostname(host) && !isHostExplicitlyAllowed(host, allowedHosts) {
		return nil, fmt.Errorf("non-loopback upstream host %q requires explicit allowed_hosts entry", host)
	}
	return u, nil
}

func isBlockedAddress(ip netip.Addr) bool {
	unmapped := ip.Unmap()
	return unmapped.IsUnspecified() ||
		unmapped.IsMulticast() ||
		unmapped.IsLinkLocalUnicast() ||
		unmapped.IsLinkLocalMulticast()
}

// ScrubURI returns strictly the public origin (`scheme://host[:port]`) of raw,
// discarding userinfo, path segments (which may carry opaque access tokens),
// query parameters, and fragments so upstream credentials never reach
// `cop.source.uri` or diagnostic logs.
func ScrubURI(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Hostname() == "" {
		return "<redacted>"
	}
	clean := url.URL{
		Scheme: strings.ToLower(u.Scheme),
		Host:   u.Host,
	}
	return clean.String()
}

// ErrAtomicNoFollowUnsupported is returned on platforms without atomic
// rooted no-follow regular-file open support so local config and static-pack
// reads fail closed rather than silently following symlinks.
var ErrAtomicNoFollowUnsupported = errors.New("copfeeds: atomic no-follow regular-file open is unsupported on this platform")

// openRegularFileNoFollow scopes access to absPath's parent directory via
// os.OpenRoot and atomically opens the leaf entry with O_NOFOLLOW (and
// O_NONBLOCK|O_CLOEXEC on Unix) bound directly to the kernel openat call
// (failing closed with ErrAtomicNoFollowUnsupported on platforms without
// atomic no-follow support), then verifies regular-file mode and byte-cap
// bounds via f.Stat() on the opened file handle.
func openRegularFileNoFollow(absPath string, maxBytes int64) (*os.File, error) {
	dir := filepath.Dir(absPath)
	base := filepath.Base(absPath)
	if base == "" || base == "." || base == ".." || strings.ContainsRune(base, filepath.Separator) {
		return nil, fmt.Errorf("invalid regular file path %q", base)
	}
	f, err := openRegularFileInRoot(dir, base)
	if err != nil {
		return nil, fmt.Errorf("open %q (no-follow): %w", base, err)
	}

	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("stat opened %q: %w", base, err)
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("file %q must be a regular file (symlinks and directories refused)", base)
	}
	if info.Size() > maxBytes {
		_ = f.Close()
		return nil, fmt.Errorf("file %q size %d exceeds %d byte cap", base, info.Size(), maxBytes)
	}
	return f, nil
}

func checkRegularFileSafe(absPath string, maxBytes int64) error {
	f, err := openRegularFileNoFollow(absPath, maxBytes)
	if err != nil {
		return err
	}
	_ = f.Close()
	return nil
}

func readRegularFileBounded(absPath string, maxBytes int64) ([]byte, error) {
	base := filepath.Base(absPath)
	f, err := openRegularFileNoFollow(absPath, maxBytes)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = f.Close()
	}()

	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %q: %w", base, err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("file %q exceeds %d byte cap", base, maxBytes)
	}
	return data, nil
}
