// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package copfeeds

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/boxbotix/bbops/internal/copvocab"
	"github.com/c360studio/semengine/message"
)

// BatchPublishFunc publishes a batch of serialized SemEngine BaseMessages onto
// a JetStream subject (strictly EntityUpsertSubject, never bbops.telemetry.>).
type BatchPublishFunc func(ctx context.Context, subject string, msgs [][]byte) error

// ServiceOptions configures a managed COP edge feeds Service.
type ServiceOptions struct {
	Org          string
	Platform     string
	Feeds        []FeedConfig
	PublishBatch BatchPublishFunc
	Logger       *slog.Logger
	HTTPTimeout  time.Duration
}

// Stats holds non-blocking operational counters for Service observability.
type Stats struct {
	FeedCount         int
	PollsCompleted    uint64
	ContactsPublished uint64
	PollErrors        uint64
	PublishErrors     uint64
}

// FeedStatusSnapshot reports the read-only freshness and health of one
// configured external COP feed for analyst staleness/fallback attribution.
type FeedStatusSnapshot struct {
	ID           string     `json:"id"`
	Type         string     `json:"type"`
	Provider     string     `json:"provider"`
	Status       string     `json:"status"`
	LastPollAt   *time.Time `json:"last_poll_at,omitempty"`
	LastError    string     `json:"last_error,omitempty"`
	ContactCount int        `json:"contact_count"`
	TTLSec       *int       `json:"ttl_sec,omitempty"`
}

type feedHealthState struct {
	mu           sync.Mutex
	lastPollAt   time.Time
	lastSuccess  time.Time
	lastError    string
	contactCount int
}

type activeFeed struct {
	cfg    resolvedFeed
	client *http.Client
	health *feedHealthState
}

// Service manages rate-governed external COP edge adapters, publishing
// normalized local-authority cop.contact.v1 snapshots onto entity.cop.upsert.
type Service struct {
	org          string
	platform     string
	feeds        []activeFeed
	publishBatch BatchPublishFunc
	logger       *slog.Logger

	pollsCompleted    atomic.Uint64
	contactsPublished atomic.Uint64
	pollErrors        atomic.Uint64
	publishErrors     atomic.Uint64

	mu      sync.Mutex
	started bool
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

// NewService validates opts and builds an unstarted COP feeds Service.
// When opts.Feeds is empty, Start spawns zero goroutines and performs zero I/O.
func NewService(opts ServiceOptions) (*Service, error) {
	if opts.Org == "" {
		return nil, errors.New("copfeeds: empty org")
	}
	if opts.Platform == "" {
		return nil, errors.New("copfeeds: empty platform")
	}
	if opts.PublishBatch == nil {
		return nil, errors.New("copfeeds: nil PublishBatch function")
	}
	resolved, err := resolveFeeds(opts.Feeds)
	if err != nil {
		return nil, err
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	timeout := opts.HTTPTimeout
	if timeout <= 0 {
		timeout = DefaultHTTPTimeout
	}

	active := make([]activeFeed, 0, len(resolved))
	for _, rf := range resolved {
		af := activeFeed{
			cfg:    rf,
			health: &feedHealthState{},
		}
		if rf.raw.Type != FeedTypeStaticGeoJSON {
			af.client = NewGuardedHTTPClient(rf.allowedHosts, timeout)
		}
		active = append(active, af)
	}

	return &Service{
		org:          opts.Org,
		platform:     opts.Platform,
		feeds:        active,
		publishBatch: opts.PublishBatch,
		logger:       logger,
	}, nil
}

// FeedCount returns the number of active configured external COP feeds.
func (s *Service) FeedCount() int {
	return len(s.feeds)
}

// Stats returns a point-in-time snapshot of Service counters.
func (s *Service) Stats() Stats {
	return Stats{
		FeedCount:         len(s.feeds),
		PollsCompleted:    s.pollsCompleted.Load(),
		ContactsPublished: s.contactsPublished.Load(),
		PollErrors:        s.pollErrors.Load(),
		PublishErrors:     s.publishErrors.Load(),
	}
}

// FeedStatuses returns a read-only point-in-time freshness snapshot for every
// configured feed, reporting "live", "stale", or "offline" status alongside
// last poll time, last error, and contact count.
func (s *Service) FeedStatuses(now time.Time) []FeedStatusSnapshot {
	if s == nil || len(s.feeds) == 0 {
		return nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	out := make([]FeedStatusSnapshot, 0, len(s.feeds))
	for _, feed := range s.feeds {
		var (
			lastPoll    time.Time
			lastSuccess time.Time
			lastErr     string
			contacts    int
		)
		if feed.health != nil {
			feed.health.mu.Lock()
			lastPoll = feed.health.lastPollAt
			lastSuccess = feed.health.lastSuccess
			lastErr = feed.health.lastError
			contacts = feed.health.contactCount
			feed.health.mu.Unlock()
		}
		status := "offline"
		if !lastSuccess.IsZero() {
			age := now.Sub(lastSuccess)
			staleLimit := 3 * feed.cfg.pollInterval
			if feed.cfg.defaultTTL != nil && *feed.cfg.defaultTTL > 0 {
				ttlDur := time.Duration(*feed.cfg.defaultTTL) * time.Second
				if ttlDur > 0 {
					staleLimit = ttlDur
				}
			}
			switch {
			case lastErr != "" && age > staleLimit:
				status = "offline"
			case lastErr != "" || (staleLimit > 0 && age > staleLimit):
				status = "stale"
			default:
				status = "live"
			}
		}
		snap := FeedStatusSnapshot{
			ID:           feed.cfg.raw.ID,
			Type:         feed.cfg.raw.Type,
			Provider:     feed.cfg.providerSlug,
			Status:       status,
			LastError:    lastErr,
			ContactCount: contacts,
		}
		if !lastPoll.IsZero() {
			ts := lastPoll.UTC()
			snap.LastPollAt = &ts
		}
		if feed.cfg.defaultTTL != nil {
			ttl := *feed.cfg.defaultTTL
			snap.TTLSec = &ttl
		}
		out = append(out, snap)
	}
	return out
}

// Start launches one rate-governed polling loop per configured feed.
// Calling Start with zero feeds spawns zero goroutines.
func (s *Service) Start(ctx context.Context) error {
	if ctx == nil {
		return errors.New("copfeeds: nil context")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return nil
	}
	if len(s.feeds) == 0 {
		s.started = true
		return nil
	}
	runCtx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.started = true
	for i := range s.feeds {
		feed := s.feeds[i]
		s.wg.Add(1)
		go s.runFeedLoop(runCtx, feed)
	}
	return nil
}

// Stop cancels all feed polling loops and waits for goroutines to exit until ctx ends.
func (s *Service) Stop(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	cancel := s.cancel
	s.cancel = nil
	s.started = false
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("copfeeds: wait for shutdown: %w", ctx.Err())
	}
}

// PollOnce synchronously polls every configured feed once and publishes any
// normalized ContactSnapshots onto entity.cop.upsert.
func (s *Service) PollOnce(ctx context.Context) error {
	var firstErr error
	for _, feed := range s.feeds {
		if err := s.pollAndPublishFeed(ctx, feed); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (s *Service) runFeedLoop(ctx context.Context, feed activeFeed) {
	defer s.wg.Done()
	_ = s.pollAndPublishFeed(ctx, feed)

	interval := feed.cfg.pollInterval
	if interval < MinPollInterval {
		interval = MinPollInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = s.pollAndPublishFeed(ctx, feed)
		}
	}
}

func (s *Service) pollAndPublishFeed(ctx context.Context, feed activeFeed) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	pollTime := time.Now().UTC()
	snaps, err := s.pollFeed(ctx, feed)
	if err != nil {
		s.pollErrors.Add(1)
		if feed.health != nil {
			feed.health.mu.Lock()
			feed.health.lastPollAt = pollTime
			feed.health.lastError = err.Error()
			feed.health.mu.Unlock()
		}
		s.logger.Warn("copfeeds poll failed",
			"provider", feed.cfg.providerSlug,
			"type", feed.cfg.raw.Type,
			"origin", feed.cfg.scrubbedURI,
			"err", err,
		)
		return err
	}
	s.pollsCompleted.Add(1)
	if len(snaps) == 0 {
		if feed.health != nil {
			feed.health.mu.Lock()
			feed.health.lastPollAt = pollTime
			feed.health.lastSuccess = pollTime
			feed.health.lastError = ""
			feed.health.contactCount = 0
			feed.health.mu.Unlock()
		}
		return nil
	}

	msgs := make([][]byte, 0, len(snaps))
	for _, snap := range snaps {
		if snap == nil {
			continue
		}
		if err := snap.Validate(); err != nil {
			continue
		}
		raw, mErr := json.Marshal(message.NewBaseMessage(snap.Schema(), snap, "bbops-copfeeds"))
		if mErr != nil {
			continue
		}
		msgs = append(msgs, raw)
	}
	if len(msgs) == 0 {
		if feed.health != nil {
			feed.health.mu.Lock()
			feed.health.lastPollAt = pollTime
			feed.health.lastSuccess = pollTime
			feed.health.lastError = ""
			feed.health.contactCount = 0
			feed.health.mu.Unlock()
		}
		return nil
	}
	if err := s.publishBatch(ctx, EntityUpsertSubject, msgs); err != nil {
		if ctx.Err() == nil {
			s.publishErrors.Add(1)
			if feed.health != nil {
				feed.health.mu.Lock()
				feed.health.lastPollAt = pollTime
				feed.health.lastError = err.Error()
				feed.health.mu.Unlock()
			}
			s.logger.Warn("copfeeds publish failed",
				"provider", feed.cfg.providerSlug,
				"count", len(msgs),
				"err", err,
			)
		}
		return err
	}
	if feed.health != nil {
		feed.health.mu.Lock()
		feed.health.lastPollAt = pollTime
		feed.health.lastSuccess = pollTime
		feed.health.lastError = ""
		feed.health.contactCount = len(msgs)
		feed.health.mu.Unlock()
	}
	s.contactsPublished.Add(uint64(len(msgs)))
	return nil
}

func (s *Service) pollFeed(ctx context.Context, feed activeFeed) ([]*copvocab.ContactSnapshot, error) {
	rf := feed.cfg
	switch rf.raw.Type {
	case FeedTypeCSAPI:
		return pollCSAPI(ctx, feed.client, rf, s.org, s.platform)
	case FeedTypeADSBDump1090:
		body, err := fetchBoundedJSON(ctx, feed.client, rf.raw.URL, rf.raw.Headers, "application/json", rf.maxBodyBytes)
		if err != nil {
			return nil, err
		}
		return ParseADSBDump1090(s.org, s.platform, rf.providerSlug, rf.scrubbedURI, rf.defaultTTL, body)
	case FeedTypeADSBOpenSky:
		body, err := fetchBoundedJSON(ctx, feed.client, rf.raw.URL, rf.raw.Headers, "application/json", rf.maxBodyBytes)
		if err != nil {
			return nil, err
		}
		return ParseADSBOpenSky(s.org, s.platform, rf.providerSlug, rf.scrubbedURI, rf.defaultTTL, body)
	case FeedTypeAISJSON:
		body, err := fetchBoundedJSON(ctx, feed.client, rf.raw.URL, rf.raw.Headers, "application/json", rf.maxBodyBytes)
		if err != nil {
			return nil, err
		}
		return ParseAISJSON(s.org, s.platform, rf.providerSlug, rf.scrubbedURI, rf.defaultTTL, body)
	case FeedTypeWeatherGeoJSON:
		body, err := fetchBoundedJSON(ctx, feed.client, rf.raw.URL, rf.raw.Headers, "application/geo+json, application/json", rf.maxBodyBytes)
		if err != nil {
			return nil, err
		}
		return ParseWeatherGeoJSON(s.org, s.platform, rf.providerSlug, rf.scrubbedURI, rf.defaultTTL, body)
	case FeedTypeStaticGeoJSON:
		body, err := readRegularFileBounded(rf.raw.FilePath, rf.maxBodyBytes)
		if err != nil {
			return nil, err
		}
		return ParseStaticGeoJSON(s.org, s.platform, rf.providerSlug, rf.scrubbedURI, rf.defaultCat, rf.defaultTTL, body)
	default:
		return nil, fmt.Errorf("copfeeds: unsupported feed type %q", rf.raw.Type)
	}
}
