// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package tak

import (
	"fmt"
	"sort"
	"time"

	"github.com/boxbotix/bbops/internal/copvocab"
)

// IngestOutcome reports how Tracker handled a validated ParsedEvent.
type IngestOutcome int

const (
	// IngestAccepted indicates the contact was inserted or updated.
	IngestAccepted IngestOutcome = iota
	// IngestDuplicate indicates an exact duplicate observation was skipped.
	IngestDuplicate
	// IngestOutOfOrder indicates an older @time observation was rejected.
	IngestOutOfOrder
)

// IngestResult summarizes the state transition produced by Tracker.Ingest.
type IngestResult struct {
	EntityID string
	Outcome  IngestOutcome
	Status   string
	Expires  time.Time
	Evicted  []string
}

// TrackedContact captures the live host-side state of one retained TAK contact.
type TrackedContact struct {
	EntityID      string
	UID           string
	CoTType       string
	ContactType   string
	Callsign      string
	Latitude      float64
	Longitude     float64
	Altitude      *float64
	CE            *float64
	LE            *float64
	CourseDeg     *float64
	SpeedMps      *float64
	Observed      time.Time
	Stale         time.Time
	Received      time.Time
	Expires       time.Time
	Skewed        bool
	Status        string
	Dirty         bool
	DirtySince    time.Time
	LastPublished time.Time
	EverPublished bool
}

// TrackerOptions configures deterministic TAK contact tracking and coalescing.
type TrackerOptions struct {
	Org                string
	Platform           string
	ServerSlug         string
	MaxContacts        int
	PerContactInterval time.Duration
	MaxBatchSize       int
	MinTTL             time.Duration
	MaxTTL             time.Duration
	ClockSkewWindow    time.Duration
	SkewClampTTL       time.Duration
	ExpiryGrace        time.Duration
}

// Tracker maintains bounded, source-scoped TAK contact state, clock-skew
// freshness transitions, fixed-cap earliest-expiry eviction, and rate-governed
// batch publication scheduling. All methods are pure and deterministic with
// respect to supplied timestamps (not concurrency-safe; owned by one goroutine).
type Tracker struct {
	org                string
	platform           string
	serverSlug         string
	maxContacts        int
	perContactInterval time.Duration
	maxBatchSize       int
	minTTL             time.Duration
	maxTTL             time.Duration
	clockSkewWindow    time.Duration
	skewClampTTL       time.Duration
	expiryGrace        time.Duration

	contacts       map[string]*TrackedContact
	pendingDeletes map[string]struct{}
	buildErrors    uint64
}

// NewTracker constructs a validated Tracker with spec-default bounds.
func NewTracker(opts TrackerOptions) (*Tracker, error) {
	if opts.Org == "" {
		return nil, fmt.Errorf("tak: empty org")
	}
	if opts.Platform == "" {
		return nil, fmt.Errorf("tak: empty platform")
	}
	normSlug, err := copvocab.NormalizeProviderSlug(opts.ServerSlug)
	if err != nil {
		return nil, fmt.Errorf("tak: invalid server slug: %w", err)
	}
	maxContacts := opts.MaxContacts
	if maxContacts <= 0 {
		maxContacts = DefaultMaxContacts
	}
	perContactInterval := opts.PerContactInterval
	if perContactInterval <= 0 {
		perContactInterval = DefaultPerContactInterval
	}
	maxBatchSize := opts.MaxBatchSize
	if maxBatchSize <= 0 {
		maxBatchSize = DefaultMaxBatchSize
	}
	minTTL := opts.MinTTL
	if minTTL <= 0 {
		minTTL = DefaultMinTTL
	}
	maxTTL := opts.MaxTTL
	if maxTTL <= 0 {
		maxTTL = DefaultMaxTTL
	}
	clockSkewWindow := opts.ClockSkewWindow
	if clockSkewWindow <= 0 {
		clockSkewWindow = DefaultClockSkewWindow
	}
	skewClampTTL := opts.SkewClampTTL
	if skewClampTTL <= 0 {
		skewClampTTL = DefaultSkewClampTTL
	}
	expiryGrace := opts.ExpiryGrace
	if expiryGrace <= 0 {
		expiryGrace = DefaultExpiryGrace
	}

	return &Tracker{
		org:                opts.Org,
		platform:           opts.Platform,
		serverSlug:         normSlug,
		maxContacts:        maxContacts,
		perContactInterval: perContactInterval,
		maxBatchSize:       maxBatchSize,
		minTTL:             minTTL,
		maxTTL:             maxTTL,
		clockSkewWindow:    clockSkewWindow,
		skewClampTTL:       skewClampTTL,
		expiryGrace:        expiryGrace,
		contacts:           make(map[string]*TrackedContact),
		pendingDeletes:     make(map[string]struct{}),
	}, nil
}

// Len returns the current number of retained contacts.
func (t *Tracker) Len() int {
	return len(t.contacts)
}

// Get returns a defensive copy of the tracked contact for entityID, if present.
func (t *Tracker) Get(entityID string) (TrackedContact, bool) {
	c, ok := t.contacts[entityID]
	if !ok {
		return TrackedContact{}, false
	}
	return cloneContact(c), true
}

// HasContact reports whether entityID is currently retained (used before
// retrying a deferred deletion so a revived contact is never deleted).
func (t *Tracker) HasContact(entityID string) bool {
	_, ok := t.contacts[entityID]
	return ok
}

// BuildErrors returns the count of retained contacts skipped during Tick due to
// snapshot construction failure.
func (t *Tracker) BuildErrors() uint64 {
	return t.buildErrors
}

// RequeuePublish restores dirty state on retained contacts whose batch publish
// failed so they are retried on the next Tick instead of being silently lost.
func (t *Tracker) RequeuePublish(snaps []*copvocab.ContactSnapshot, now time.Time) {
	now = now.UTC()
	for _, snap := range snaps {
		if snap == nil {
			continue
		}
		id := snap.EntityID()
		c, ok := t.contacts[id]
		if !ok {
			continue
		}
		c.Dirty = true
		if c.DirtySince.IsZero() {
			c.DirtySince = now
		}
		c.LastPublished = time.Time{}
	}
}

// Ingest reconciles one validated ParsedEvent arriving at host timestamp received.
func (t *Tracker) Ingest(ev ParsedEvent, received time.Time) (IngestResult, error) {
	received = received.UTC()
	entityID, err := copvocab.ContactEntityID(t.org, t.platform, t.serverSlug, ev.UID)
	if err != nil {
		return IngestResult{}, err
	}

	ttl := clampDuration(ev.Stale.Sub(ev.Observed), t.minTTL, t.maxTTL)
	timely := isTimely(ev.Observed, received, t.clockSkewWindow)

	var expires time.Time
	skewed := !timely
	if timely {
		expires = ev.Observed.Add(ttl)
	} else {
		clamped := ttl
		if clamped > t.skewClampTTL {
			clamped = t.skewClampTTL
		}
		expires = received.Add(clamped)
	}
	status := evaluateStatus(received, expires, skewed)

	if inc, exists := t.contacts[entityID]; exists {
		if ev.Observed.Before(inc.Observed) {
			incExpired := !received.Before(inc.Expires)
			incFutureSkewed := inc.Observed.After(inc.Received.Add(t.clockSkewWindow))
			clockCorrection := incFutureSkewed && !received.Before(inc.Received) && timely
			if !incExpired && !clockCorrection {
				return IngestResult{
					EntityID: entityID,
					Outcome:  IngestOutOfOrder,
					Status:   inc.Status,
					Expires:  inc.Expires,
				}, nil
			}
		} else if ev.Observed.Equal(inc.Observed) && isExactDuplicate(inc, ev, status, expires) {
			return IngestResult{
				EntityID: entityID,
				Outcome:  IngestDuplicate,
				Status:   inc.Status,
				Expires:  inc.Expires,
			}, nil
		}

		updateContact(inc, ev, received, expires, skewed, status)
		delete(t.pendingDeletes, entityID)
		return IngestResult{
			EntityID: entityID,
			Outcome:  IngestAccepted,
			Status:   status,
			Expires:  expires,
		}, nil
	}

	var evicted []string
	if len(t.contacts) >= t.maxContacts {
		evicted = append(evicted, t.sweepExpiredLocked(received, true)...)
	}
	for len(t.contacts) >= t.maxContacts {
		victimID := t.selectOverflowVictim()
		if victimID == "" {
			break
		}
		victim := t.contacts[victimID]
		delete(t.contacts, victimID)
		if victim.EverPublished {
			t.pendingDeletes[victimID] = struct{}{}
		}
		evicted = append(evicted, victimID)
	}

	c := &TrackedContact{
		EntityID: entityID,
		UID:      ev.UID,
	}
	updateContact(c, ev, received, expires, skewed, status)
	t.contacts[entityID] = c
	delete(t.pendingDeletes, entityID)

	return IngestResult{
		EntityID: entityID,
		Outcome:  IngestAccepted,
		Status:   status,
		Expires:  expires,
		Evicted:  evicted,
	}, nil
}

// Tick evaluates contact expiry at now, queues expired contacts (now >= expires + grace)
// for revision-fenced deletion, transitions newly-expired contacts (now >= expires)
// to "stale", and returns up to MaxBatchSize snapshots respecting <= 1 Hz per-contact
// coalescing along with all pending entity IDs to delete from ENTITY_STATES.
func (t *Tracker) Tick(now time.Time) (snapshots []*copvocab.ContactSnapshot, deleteIDs []string) {
	now = now.UTC()
	t.sweepExpiredLocked(now, false)

	// Re-evaluate freshness status for all remaining contacts.
	ready := make([]*TrackedContact, 0, len(t.contacts))
	for _, c := range t.contacts {
		newStatus := evaluateStatus(now, c.Expires, c.Skewed)
		if newStatus != c.Status {
			c.Status = newStatus
			if !c.Dirty {
				c.Dirty = true
				c.DirtySince = now
			}
		}
		if c.Dirty && (c.LastPublished.IsZero() || !now.Before(c.LastPublished.Add(t.perContactInterval))) {
			ready = append(ready, c)
		}
	}

	// Deterministic ordering: oldest DirtySince first, tie-broken by EntityID.
	sort.Slice(ready, func(i, j int) bool {
		if !ready[i].DirtySince.Equal(ready[j].DirtySince) {
			return ready[i].DirtySince.Before(ready[j].DirtySince)
		}
		return ready[i].EntityID < ready[j].EntityID
	})

	limit := len(ready)
	if limit > t.maxBatchSize {
		limit = t.maxBatchSize
	}
	snapshots = make([]*copvocab.ContactSnapshot, 0, limit)
	for _, c := range ready[:limit] {
		snap, err := t.buildSnapshot(c)
		if err != nil {
			t.buildErrors++
			c.Dirty = false
			continue
		}
		c.Dirty = false
		c.LastPublished = now
		c.EverPublished = true
		snapshots = append(snapshots, snap)
	}

	if len(t.pendingDeletes) > 0 {
		deleteIDs = make([]string, 0, len(t.pendingDeletes))
		for id := range t.pendingDeletes {
			deleteIDs = append(deleteIDs, id)
		}
		sort.Strings(deleteIDs)
		clear(t.pendingDeletes)
	}

	return snapshots, deleteIDs
}

func (t *Tracker) sweepExpiredLocked(now time.Time, includeDirty bool) []string {
	var expired []string
	for id, c := range t.contacts {
		if !includeDirty && c.Dirty {
			continue
		}
		if !now.Before(c.Expires.Add(t.expiryGrace)) {
			expired = append(expired, id)
		}
	}
	sort.Strings(expired)
	for _, id := range expired {
		c := t.contacts[id]
		delete(t.contacts, id)
		if c.EverPublished {
			t.pendingDeletes[id] = struct{}{}
		}
	}
	return expired
}

func (t *Tracker) selectOverflowVictim() string {
	var victim *TrackedContact
	for _, c := range t.contacts {
		if victim == nil || isEarlierEvictionTarget(c, victim) {
			victim = c
		}
	}
	if victim == nil {
		return ""
	}
	return victim.EntityID
}

// isEarlierEvictionTarget orders candidates by earliest Expires, tie-breaking
// by oldest Received, then lexicographically smallest EntityID.
func isEarlierEvictionTarget(a, b *TrackedContact) bool {
	if !a.Expires.Equal(b.Expires) {
		return a.Expires.Before(b.Expires)
	}
	if !a.Received.Equal(b.Received) {
		return a.Received.Before(b.Received)
	}
	return a.EntityID < b.EntityID
}

func (t *Tracker) buildSnapshot(c *TrackedContact) (*copvocab.ContactSnapshot, error) {
	snap, err := copvocab.NewTAKContactSnapshot(t.org, t.platform, t.serverSlug, c.UID, c.ContactType, c.CoTType)
	if err != nil {
		return nil, err
	}
	if c.Callsign != "" {
		snap.Title = c.Callsign
	} else {
		snap.Title = c.UID
	}
	lat := c.Latitude
	lon := c.Longitude
	snap.Latitude = &lat
	snap.Longitude = &lon
	snap.Altitude = cloneFloatPtr(c.Altitude)
	snap.UncertaintyM = cloneFloatPtr(c.CE)
	snap.VerticalUncertaintyM = cloneFloatPtr(c.LE)
	obs := c.Observed
	rec := c.Received
	exp := c.Expires
	snap.TimeObserved = &obs
	snap.TimeReceived = &rec
	snap.TimeExpires = &exp
	snap.FeedStatus = c.Status
	snap.CourseDeg = cloneFloatPtr(c.CourseDeg)
	snap.TrackSpeedMps = cloneFloatPtr(c.SpeedMps)
	return snap, nil
}

func updateContact(c *TrackedContact, ev ParsedEvent, received, expires time.Time, skewed bool, status string) {
	c.CoTType = ev.CoTType
	c.ContactType = ev.ContactType
	c.Callsign = ev.Callsign
	c.Latitude = ev.Latitude
	c.Longitude = ev.Longitude
	c.Altitude = cloneFloatPtr(ev.Altitude)
	c.CE = cloneFloatPtr(ev.CE)
	c.LE = cloneFloatPtr(ev.LE)
	c.CourseDeg = cloneFloatPtr(ev.CourseDeg)
	c.SpeedMps = cloneFloatPtr(ev.SpeedMps)
	c.Observed = ev.Observed
	c.Stale = ev.Stale
	c.Received = received
	c.Expires = expires
	c.Skewed = skewed
	c.Status = status
	if !c.Dirty {
		c.Dirty = true
		c.DirtySince = received
	}
}

func evaluateStatus(now, expires time.Time, skewed bool) string {
	if !now.Before(expires) {
		return copvocab.FeedStatusStale
	}
	if skewed {
		return copvocab.FeedStatusDegraded
	}
	return copvocab.FeedStatusLive
}

func isTimely(observed, received time.Time, window time.Duration) bool {
	diff := received.Sub(observed)
	if diff < 0 {
		diff = -diff
	}
	return diff <= window
}

func clampDuration(d, minD, maxD time.Duration) time.Duration {
	if d < minD {
		return minD
	}
	if d > maxD {
		return maxD
	}
	return d
}

func isExactDuplicate(inc *TrackedContact, ev ParsedEvent, status string, expires time.Time) bool {
	return inc.CoTType == ev.CoTType &&
		inc.ContactType == ev.ContactType &&
		inc.Callsign == ev.Callsign &&
		inc.Latitude == ev.Latitude &&
		inc.Longitude == ev.Longitude &&
		equalFloatPtr(inc.Altitude, ev.Altitude) &&
		equalFloatPtr(inc.CE, ev.CE) &&
		equalFloatPtr(inc.LE, ev.LE) &&
		equalFloatPtr(inc.CourseDeg, ev.CourseDeg) &&
		equalFloatPtr(inc.SpeedMps, ev.SpeedMps) &&
		inc.Stale.Equal(ev.Stale) &&
		inc.Status == status &&
		inc.Expires.Equal(expires)
}

func equalFloatPtr(a, b *float64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func cloneFloatPtr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneContact(c *TrackedContact) TrackedContact {
	cp := *c
	cp.Altitude = cloneFloatPtr(c.Altitude)
	cp.CE = cloneFloatPtr(c.CE)
	cp.LE = cloneFloatPtr(c.LE)
	cp.CourseDeg = cloneFloatPtr(c.CourseDeg)
	cp.SpeedMps = cloneFloatPtr(c.SpeedMps)
	return cp
}
