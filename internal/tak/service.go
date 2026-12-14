// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package tak

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/boxbotix/bbops/internal/copvocab"
	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/pkg/projection"
)

const (
	tripleSource         = "bbops-tak-ingest"
	deleteOpTimeout      = 3 * time.Second
	publishOpTimeout     = 5 * time.Second
	shareWriteTimeout    = 3 * time.Second
	minSharePollInterval = 50 * time.Millisecond
	maxSharePollInterval = 250 * time.Millisecond
	maxDeleteRetries     = 3
	maxDeleteTickTries   = 4
	tcpKeepAlivePeriod   = 30 * time.Second
)

// BatchPublishFunc publishes a batch of serialized SemEngine BaseMessages onto
// a JetStream subject (strictly EntityUpsertSubject, never bbops.telemetry.>).
type BatchPublishFunc func(ctx context.Context, subject string, msgs [][]byte) error

// EntityDeleter captures the public revision-fenced read/delete methods on
// semengine/pkg/projection.MutationClient used to evict expired and overflow
// TAK contacts from ENTITY_STATES.
type EntityDeleter interface {
	ReadAuthoritative(ctx context.Context, entityID string) (*graph.ExactEntity, error)
	Delete(ctx context.Context, request projection.DeleteMutation) (projection.MutationReceipt, error)
}

var _ EntityDeleter = (*projection.MutationClient)(nil)

// ServiceOptions configures a managed outbound mTLS TAK client with optional
// opt-in vehicle position sharing.
type ServiceOptions struct {
	Org          string
	Platform     string
	Config       Config
	PublishBatch BatchPublishFunc
	Mutations    EntityDeleter
	Vehicles     VehicleSource
	Logger       *slog.Logger
	Now          func() time.Time
}

// Stats reports non-blocking operational counters for the TAK client service.
type Stats struct {
	Enabled              bool
	SharingEnabled       bool
	Connected            bool
	ConnectAttempts      uint64
	ConnectErrors        uint64
	TLSHandshakeErrors   uint64
	EventsParsed         uint64
	ControlDropped       uint64
	EchoDropped          uint64
	MalformedDropped     uint64
	OversizedErrors      uint64
	DirectiveErrors      uint64
	QueueDropped         uint64
	OutOfOrderDropped    uint64
	DuplicatesDropped    uint64
	ContactsActive       int
	ContactsPublished    uint64
	ContactsDeleted      uint64
	DeleteErrors         uint64
	PublishErrors        uint64
	ShareEventsSent      uint64
	ShareWriteErrors     uint64
	ShareStaleSkipped    uint64
	ShareImportedBlocked uint64
}

type queuedEvent struct {
	raw      RawEvent
	received time.Time
}

// boundedEventQueue is a fixed-capacity mutex-guarded ring buffer that drops
// the oldest entry on overflow so fast TAK bursts never block socket reads or
// grow unbounded memory.
type boundedEventQueue struct {
	mu       sync.Mutex
	buf      []queuedEvent
	head     int
	count    int
	notifyCh chan struct{}
}

func newBoundedEventQueue(capacity int) *boundedEventQueue {
	if capacity < 1 {
		capacity = DefaultQueueSize
	}
	return &boundedEventQueue{
		buf:      make([]queuedEvent, capacity),
		notifyCh: make(chan struct{}, 1),
	}
}

func (q *boundedEventQueue) Push(item queuedEvent) (dropped bool) {
	q.mu.Lock()
	if q.count == len(q.buf) {
		q.buf[q.head] = item
		q.head = (q.head + 1) % len(q.buf)
		dropped = true
	} else {
		tail := (q.head + q.count) % len(q.buf)
		q.buf[tail] = item
		q.count++
	}
	q.mu.Unlock()

	select {
	case q.notifyCh <- struct{}{}:
	default:
	}
	return dropped
}

func (q *boundedEventQueue) Drain(dst []queuedEvent) []queuedEvent {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.count == 0 {
		return dst[:0]
	}
	dst = dst[:0]
	for i := 0; i < q.count; i++ {
		idx := (q.head + i) % len(q.buf)
		dst = append(dst, q.buf[idx])
		q.buf[idx] = queuedEvent{}
	}
	q.head = 0
	q.count = 0
	return dst
}

// Service manages a single disabled-by-default outbound mTLS CoT v2.0 XML
// connection, bounded decode queue, contact tracker, <= 4 Hz entity.cop.upsert
// publisher, revision-fenced MutationClient.Delete evictor, and optional
// opt-in vehicle position exporter.
type Service struct {
	org          string
	platform     string
	cfg          ResolvedConfig
	tlsCfg       *tls.Config
	publishBatch BatchPublishFunc
	mutations    EntityDeleter
	vehicles     VehicleSource
	logger       *slog.Logger
	now          func() time.Time

	queue    *boundedEventQueue
	tracker  *Tracker
	exporter *Exporter

	connected            atomic.Bool
	connectAttempts      atomic.Uint64
	connectErrors        atomic.Uint64
	tlsHandshakeErrors   atomic.Uint64
	eventsParsed         atomic.Uint64
	controlDropped       atomic.Uint64
	echoDropped          atomic.Uint64
	malformedDropped     atomic.Uint64
	oversizedErrors      atomic.Uint64
	directiveErrors      atomic.Uint64
	queueDropped         atomic.Uint64
	outOfOrderDropped    atomic.Uint64
	duplicatesDropped    atomic.Uint64
	contactsActive       atomic.Int64
	contactsPublished    atomic.Uint64
	contactsDeleted      atomic.Uint64
	deleteErrors         atomic.Uint64
	publishErrors        atomic.Uint64
	shareEventsSent      atomic.Uint64
	shareWriteErrors     atomic.Uint64
	shareStaleSkipped    atomic.Uint64
	shareImportedBlocked atomic.Uint64

	mu      sync.Mutex
	started bool
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

// NewService validates opts offline (without dialing TCP) and builds an
// unstarted TAK client Service. When opts.Config.Enabled is false, Start spawns
// zero goroutines and opens zero sockets.
func NewService(opts ServiceOptions) (*Service, error) {
	resolved, err := opts.Config.Validate()
	if err != nil {
		return nil, err
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	if !resolved.Enabled {
		return &Service{
			org:      opts.Org,
			platform: opts.Platform,
			cfg:      resolved,
			logger:   logger,
			now:      nowFn,
		}, nil
	}

	if opts.Org == "" {
		return nil, errors.New("tak: empty org")
	}
	if opts.Platform == "" {
		return nil, errors.New("tak: empty platform")
	}
	if opts.PublishBatch == nil {
		return nil, errors.New("tak: nil PublishBatch function")
	}
	if opts.Mutations == nil {
		return nil, errors.New("tak: nil Mutations client")
	}

	var exporter *Exporter
	if resolved.Sharing.Enabled {
		if opts.Vehicles == nil {
			return nil, errors.New("tak: nil Vehicles source when sharing is enabled")
		}
		var expErr error
		exporter, expErr = NewExporter(opts.Org, opts.Platform, resolved.Sharing, resolved.MaxEventBytes)
		if expErr != nil {
			return nil, expErr
		}
	}

	tlsCfg, err := buildTLSConfig(resolved)
	if err != nil {
		return nil, err
	}
	tracker, err := NewTracker(TrackerOptions{
		Org:                opts.Org,
		Platform:           opts.Platform,
		ServerSlug:         resolved.ServerSlug,
		MaxContacts:        resolved.MaxContacts,
		PerContactInterval: resolved.PerContactInterval,
		MaxBatchSize:       resolved.MaxBatchSize,
		ClockSkewWindow:    resolved.ClockSkewWindow,
		SkewClampTTL:       resolved.SkewClampTTL,
		ExpiryGrace:        resolved.ExpiryGrace,
	})
	if err != nil {
		return nil, err
	}

	return &Service{
		org:          opts.Org,
		platform:     opts.Platform,
		cfg:          resolved,
		tlsCfg:       tlsCfg,
		publishBatch: opts.PublishBatch,
		mutations:    opts.Mutations,
		vehicles:     opts.Vehicles,
		logger:       logger,
		now:          nowFn,
		queue:        newBoundedEventQueue(resolved.QueueSize),
		tracker:      tracker,
		exporter:     exporter,
	}, nil
}

// Enabled reports whether the outbound TAK client is enabled.
func (s *Service) Enabled() bool {
	return s != nil && s.cfg.Enabled
}

// StatusSnapshot reports a read-only point-in-time TAK feed health view for
// analyst staleness and fallback attribution.
type StatusSnapshot struct {
	Enabled        bool   `json:"enabled"`
	ServerSlug     string `json:"server_slug,omitempty"`
	Network        string `json:"network,omitempty"`
	Status         string `json:"status"`
	Connected      bool   `json:"connected"`
	ContactsActive int    `json:"contacts_active"`
}

// Stats returns a point-in-time snapshot of TAK service counters.
func (s *Service) Stats() Stats {
	if s == nil {
		return Stats{}
	}
	return Stats{
		Enabled:              s.cfg.Enabled,
		SharingEnabled:       s.cfg.Sharing.Enabled,
		Connected:            s.connected.Load(),
		ConnectAttempts:      s.connectAttempts.Load(),
		ConnectErrors:        s.connectErrors.Load(),
		TLSHandshakeErrors:   s.tlsHandshakeErrors.Load(),
		EventsParsed:         s.eventsParsed.Load(),
		ControlDropped:       s.controlDropped.Load(),
		EchoDropped:          s.echoDropped.Load(),
		MalformedDropped:     s.malformedDropped.Load(),
		OversizedErrors:      s.oversizedErrors.Load(),
		DirectiveErrors:      s.directiveErrors.Load(),
		QueueDropped:         s.queueDropped.Load(),
		OutOfOrderDropped:    s.outOfOrderDropped.Load(),
		DuplicatesDropped:    s.duplicatesDropped.Load(),
		ContactsActive:       int(s.contactsActive.Load()),
		ContactsPublished:    s.contactsPublished.Load(),
		ContactsDeleted:      s.contactsDeleted.Load(),
		DeleteErrors:         s.deleteErrors.Load(),
		PublishErrors:        s.publishErrors.Load(),
		ShareEventsSent:      s.shareEventsSent.Load(),
		ShareWriteErrors:     s.shareWriteErrors.Load(),
		ShareStaleSkipped:    s.shareStaleSkipped.Load(),
		ShareImportedBlocked: s.shareImportedBlocked.Load(),
	}
}

// StatusSnapshot returns a read-only point-in-time health snapshot ("unconfigured",
// "live", or "offline") for analyst feed-fallback attribution.
func (s *Service) StatusSnapshot() StatusSnapshot {
	if s == nil || !s.cfg.Enabled {
		return StatusSnapshot{
			Enabled: false,
			Status:  "unconfigured",
		}
	}
	connected := s.connected.Load()
	status := "offline"
	if connected {
		status = "live"
	}
	return StatusSnapshot{
		Enabled:        true,
		ServerSlug:     s.cfg.ServerSlug,
		Network:        "tak:" + s.cfg.ServerSlug,
		Status:         status,
		Connected:      connected,
		ContactsActive: int(s.contactsActive.Load()),
	}
}

// Start launches the outbound mTLS reader and coalesced publisher/evictor loops
// when enabled. When disabled, Start is a no-op spawning zero goroutines.
func (s *Service) Start(ctx context.Context) error {
	if ctx == nil {
		return errors.New("tak: nil context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return nil
	}
	s.started = true
	if !s.cfg.Enabled {
		return nil
	}

	runCtx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel

	// shortcut: in-memory tracker does not sweep pre-restart tak:<slug> ENTITY_STATES keys on boot, upgrade when #100 adds restart reconciliation
	s.wg.Add(2)
	go func() {
		defer s.wg.Done()
		s.readLoop(runCtx)
	}()
	go func() {
		defer s.wg.Done()
		s.processLoop(runCtx)
	}()
	return nil
}

// Stop cancels any active TAK connection and waits for background goroutines
// to exit cleanly within ctx.
func (s *Service) Stop(ctx context.Context) error {
	if s == nil {
		return nil
	}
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
		s.connected.Store(false)
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) readLoop(ctx context.Context) {
	backoff := s.cfg.ReconnectInitial
	for {
		if ctx.Err() != nil {
			return
		}
		connectedOK := s.runConnection(ctx)
		if ctx.Err() != nil {
			return
		}
		if connectedOK {
			backoff = s.cfg.ReconnectInitial
		}
		wait := jitteredBackoff(backoff)
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff *= 2
		if backoff > s.cfg.ReconnectMax {
			backoff = s.cfg.ReconnectMax
		}
	}
}

// runConnection dials, completes mutual TLS 1.2+ handshake, and streams CoT
// XML events until error or cancellation. It returns true if the TLS handshake
// succeeded (resetting reconnect backoff).
func (s *Service) runConnection(ctx context.Context) bool {
	s.connectAttempts.Add(1)

	dialCtx, dialCancel := context.WithTimeout(ctx, s.cfg.DialTimeout)
	defer dialCancel()

	dialer := &net.Dialer{
		Timeout:   s.cfg.DialTimeout,
		KeepAlive: tcpKeepAlivePeriod,
	}
	rawConn, err := dialer.DialContext(dialCtx, "tcp", s.cfg.Address)
	if err != nil {
		s.connectErrors.Add(1)
		if ctx.Err() == nil {
			s.logger.Warn("tak tcp dial failed", "server_slug", s.cfg.ServerSlug, "error", err.Error())
		}
		return false
	}

	tlsConn := tls.Client(rawConn, s.tlsCfg.Clone())
	if err := tlsConn.HandshakeContext(dialCtx); err != nil {
		_ = tlsConn.Close()
		s.tlsHandshakeErrors.Add(1)
		s.connectErrors.Add(1)
		if ctx.Err() == nil {
			s.logger.Warn("tak mtls handshake failed", "server_slug", s.cfg.ServerSlug, "error", err.Error())
		}
		return false
	}

	s.connected.Store(true)
	connectedAt := time.Now()
	receivedEvent := false
	connCtx, connCancel := context.WithCancel(ctx)
	var connWG sync.WaitGroup
	defer func() {
		connCancel()
		_ = tlsConn.Close()
		connWG.Wait()
		s.connected.Store(false)
	}()

	// Close the TLS connection promptly on context cancellation so blocked Reads/Writes unblock immediately.
	connWG.Add(1)
	go func() {
		defer connWG.Done()
		<-connCtx.Done()
		_ = tlsConn.SetReadDeadline(time.Now())
		_ = tlsConn.SetWriteDeadline(time.Now())
		_ = tlsConn.Close()
	}()

	if s.cfg.Sharing.Enabled && len(s.cfg.Sharing.AllowSysIDs) > 0 && s.exporter != nil && s.vehicles != nil {
		s.exporter.ResetSession()
		connWG.Add(1)
		go func() {
			defer connWG.Done()
			s.shareLoop(connCtx, tlsConn)
		}()
	}

	reader := NewStreamReader(tlsConn, s.cfg.MaxEventBytes)
	for {
		rawEv, err := reader.Next()
		if err != nil {
			if ctx.Err() != nil {
				return true
			}
			var alertErr tls.AlertError
			switch {
			case errors.As(err, &alertErr) || (!receivedEvent && strings.Contains(err.Error(), "tls:")):
				// Under TLS 1.3, server-side client-cert rejection arrives on the first Read
				// rather than HandshakeContext; count it as a handshake error and keep backoff growing.
				s.tlsHandshakeErrors.Add(1)
				s.connectErrors.Add(1)
				s.logger.Warn("tak mtls post-handshake alert", "server_slug", s.cfg.ServerSlug, "error", err.Error())
			case errors.Is(err, io.EOF):
				s.logger.Info("tak stream closed by peer", "server_slug", s.cfg.ServerSlug)
			case errors.Is(err, ErrEventTooLarge):
				s.oversizedErrors.Add(1)
				s.logger.Warn("tak stream closed: event exceeded max_event_bytes", "server_slug", s.cfg.ServerSlug)
			case errors.Is(err, ErrForbiddenDirective):
				s.directiveErrors.Add(1)
				s.logger.Warn("tak stream closed: forbidden XML directive", "server_slug", s.cfg.ServerSlug)
			default:
				s.malformedDropped.Add(1)
				s.logger.Warn("tak stream closed on read/parse error", "server_slug", s.cfg.ServerSlug)
			}
			return receivedEvent || time.Since(connectedAt) >= s.cfg.ReconnectInitial
		}

		receivedEvent = true
		if s.queue.Push(queuedEvent{raw: rawEv, received: s.now().UTC()}) {
			s.queueDropped.Add(1)
		}
	}
}

func (s *Service) shareLoop(ctx context.Context, conn *tls.Conn) {
	pollInterval := s.cfg.Sharing.MinInterval / 4
	if pollInterval < minSharePollInterval {
		pollInterval = minSharePollInterval
	}
	if pollInterval > maxSharePollInterval {
		pollInterval = maxSharePollInterval
	}

	if !s.sharePass(ctx, conn) {
		return
	}
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !s.sharePass(ctx, conn) {
				return
			}
		}
	}
}

func (s *Service) sharePass(ctx context.Context, conn *tls.Conn) bool {
	return s.sharePassWithConn(ctx, conn)
}

type deadlineWriteCloser interface {
	Write(p []byte) (int, error)
	SetWriteDeadline(t time.Time) error
	Close() error
}

func (s *Service) sharePassWithConn(ctx context.Context, conn deadlineWriteCloser) bool {
	for _, sysid := range s.cfg.Sharing.AllowSysIDs {
		if ctx.Err() != nil {
			return false
		}
		cand, ok := s.vehicles.ShareCandidate(sysid)
		if !ok {
			continue
		}
		// Sample host clock AFTER fetching this candidate's snapshot so earlier
		// delayed writes cannot export an expired fix on a subsequent vehicle
		// and observations arriving mid-pass never appear future-stamped.
		evalNow := s.now().UTC()
		dec, err := s.exporter.Evaluate(cand, evalNow)
		switch dec.Outcome {
		case ShareSkipImported:
			s.shareImportedBlocked.Add(1)
			continue
		case ShareSkipNoGlobalPos, ShareSkipStale:
			s.shareStaleSkipped.Add(1)
			continue
		case ShareEmit:
			_ = conn.SetWriteDeadline(time.Now().Add(shareWriteTimeout))
			if _, wErr := conn.Write(dec.Payload); wErr != nil {
				if ctx.Err() == nil {
					var alertErr tls.AlertError
					if errors.As(wErr, &alertErr) {
						s.tlsHandshakeErrors.Add(1)
					}
					s.shareWriteErrors.Add(1)
					s.logger.Warn("tak outbound share write failed", "server_slug", s.cfg.ServerSlug, "sysid", sysid, "error", wErr.Error())
				}
				_ = conn.Close()
				return false
			}
			// Anchor per-vehicle rate limiting to successful write completion.
			completedAt := s.now().UTC()
			s.exporter.Commit(dec, completedAt)
			s.shareEventsSent.Add(1)
		default:
			_ = err
		}
	}
	return true
}

func (s *Service) processLoop(ctx context.Context) {
	ticker := time.NewTicker(s.cfg.FlushInterval)
	defer ticker.Stop()

	var batch []queuedEvent
	retryDeletes := make(map[string]int)

	drainQueue := func() {
		batch = s.queue.Drain(batch)
		for _, item := range batch {
			parsed, outcome, err := ValidateRawEvent(item.raw)
			switch outcome {
			case ParseDropControl:
				s.controlDropped.Add(1)
				continue
			case ParseDropEcho:
				s.echoDropped.Add(1)
				continue
			case ParseDropMalformed:
				s.malformedDropped.Add(1)
				_ = err
				continue
			case ParseOK:
				s.eventsParsed.Add(1)
			}
			res, ingestErr := s.tracker.Ingest(parsed, item.received)
			if ingestErr != nil {
				s.malformedDropped.Add(1)
				continue
			}
			switch res.Outcome {
			case IngestOutOfOrder:
				s.outOfOrderDropped.Add(1)
			case IngestDuplicate:
				s.duplicatesDropped.Add(1)
			case IngestAccepted:
				delete(retryDeletes, res.EntityID)
			}
		}
		s.contactsActive.Store(int64(s.tracker.Len()))
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.queue.notifyCh:
			drainQueue()
		case <-ticker.C:
			drainQueue()
			snaps, deletes := s.tracker.Tick(s.now().UTC())
			s.contactsActive.Store(int64(s.tracker.Len()))

			if len(snaps) > 0 {
				if !s.publishSnapshots(ctx, snaps) {
					s.tracker.RequeuePublish(snaps, s.now().UTC())
				}
			}
			for _, id := range deletes {
				if _, exists := retryDeletes[id]; !exists {
					retryDeletes[id] = 0
				}
			}
			deleteBudget := s.cfg.MaxBatchSize
			if deleteBudget <= 0 {
				deleteBudget = DefaultMaxBatchSize
			}
			for _, id := range selectPendingDeletes(retryDeletes, deleteBudget) {
				if ctx.Err() != nil {
					return
				}
				if s.tracker.HasContact(id) {
					delete(retryDeletes, id)
					continue
				}
				tries := retryDeletes[id]
				done := s.evictEntity(ctx, id)
				if done {
					delete(retryDeletes, id)
				} else if tries+1 >= maxDeleteTickTries {
					delete(retryDeletes, id)
				} else {
					retryDeletes[id] = tries + 1
				}
			}
		}
	}
}

func (s *Service) publishSnapshots(ctx context.Context, snaps []*copvocab.ContactSnapshot) bool {
	payloads := make([][]byte, 0, len(snaps))
	for _, snap := range snaps {
		if err := snap.Validate(); err != nil {
			s.malformedDropped.Add(1)
			continue
		}
		msg := message.NewBaseMessage(copvocab.ContactPayloadType, snap, tripleSource)
		encoded, err := json.Marshal(msg)
		if err != nil {
			s.publishErrors.Add(1)
			continue
		}
		payloads = append(payloads, encoded)
	}
	if len(payloads) == 0 {
		return true
	}
	pubCtx, cancel := context.WithTimeout(ctx, publishOpTimeout)
	defer cancel()
	if err := s.publishBatch(pubCtx, EntityUpsertSubject, payloads); err != nil {
		s.publishErrors.Add(1)
		if ctx.Err() == nil {
			s.logger.Warn("tak publish batch failed", "server_slug", s.cfg.ServerSlug, "count", len(payloads), "error", err.Error())
		}
		return false
	}
	s.contactsPublished.Add(uint64(len(payloads)))
	return true
}

// evictEntity deletes one evicted contact via SemEngine's public
// projection.MutationClient (ReadAuthoritative + revision-fenced Delete).
// Returns true if the entity is deleted or proven absent after retry.
func (s *Service) evictEntity(ctx context.Context, entityID string) bool {
	for attempt := 0; attempt < maxDeleteRetries; attempt++ {
		if ctx.Err() != nil || s.tracker.HasContact(entityID) {
			return true
		}
		opCtx, cancel := context.WithTimeout(ctx, deleteOpTimeout)
		exact, err := s.mutations.ReadAuthoritative(opCtx, entityID)
		cancel()
		if err != nil {
			var mutErr *projection.MutationError
			if errors.As(err, &mutErr) && mutErr.Kind == projection.MutationNotFound {
				// Return false so the caller retries briefly in case graph-ingest is still
				// materializing an entity.cop.upsert published just before overflow eviction.
				return false
			}
			s.deleteErrors.Add(1)
			if ctx.Err() == nil {
				s.logger.Warn("tak eviction read failed", "server_slug", s.cfg.ServerSlug, "entity_id", entityID, "error", err.Error())
			}
			return false
		}
		if exact == nil || exact.KVRevision == 0 {
			return true
		}

		delCtx, delCancel := context.WithTimeout(ctx, deleteOpTimeout)
		_, delErr := s.mutations.Delete(delCtx, projection.DeleteMutation{
			EntityID:         entityID,
			ExpectedRevision: exact.KVRevision,
		})
		delCancel()
		if delErr == nil {
			s.contactsDeleted.Add(1)
			return true
		}
		var mutErr *projection.MutationError
		if errors.As(delErr, &mutErr) {
			if mutErr.Kind == projection.MutationNotFound {
				return true
			}
			if mutErr.Kind == projection.MutationRevisionConflict {
				continue
			}
		}
		s.deleteErrors.Add(1)
		if ctx.Err() == nil {
			s.logger.Warn("tak eviction delete failed", "server_slug", s.cfg.ServerSlug, "entity_id", entityID, "error", delErr.Error())
		}
		return false
	}
	return false
}

// selectPendingDeletes chooses up to limit entity IDs from retryDeletes for a
// single flush tick, prioritizing lower retry counts (fresh evictions before
// retries) and breaking ties lexically so mass expiry or overflow eviction
// cannot stall processLoop or burst unbounded deletes into graph-index.
func selectPendingDeletes(retryDeletes map[string]int, limit int) []string {
	if len(retryDeletes) == 0 || limit <= 0 {
		return nil
	}
	ids := make([]string, 0, len(retryDeletes))
	for id := range retryDeletes {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		ti, tj := retryDeletes[ids[i]], retryDeletes[ids[j]]
		if ti != tj {
			return ti < tj
		}
		return ids[i] < ids[j]
	})
	if len(ids) > limit {
		ids = ids[:limit]
	}
	return ids
}

// jitteredBackoff applies half-to-full jitter in [base/2, base] to avoid
// synchronized reconnect storms across operators.
func jitteredBackoff(base time.Duration) time.Duration {
	if base <= 0 {
		return time.Millisecond
	}
	half := base / 2
	if half <= 0 {
		return base
	}
	return half + time.Duration(rand.Int64N(int64(half)+1))
}

// FormatServerNetwork returns the canonical cop.provenance.network value
// ("tak:<server-slug>") for a normalized TAK server slug.
func FormatServerNetwork(serverSlug string) (string, error) {
	norm, err := copvocab.NormalizeProviderSlug(serverSlug)
	if err != nil {
		return "", fmt.Errorf("tak: invalid server slug: %w", err)
	}
	return "tak:" + norm, nil
}
