// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package tak

import (
	"fmt"
	"math/rand/v2"
	"sort"
	"testing"
	"time"

	"github.com/boxbotix/bbops/internal/copvocab"
)

// spec: tak-interop / Source-scoped COP entity identity, provenance network tagging, and clock-skew-bounded freshness
func TestTrackerOrdinaryAndClockCorrectedExpiryBoundaries(t *testing.T) {
	tr, err := NewTracker(TrackerOptions{
		Org:        "boxbotix",
		Platform:   "bbops",
		ServerSlug: "lab",
	})
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}

	ts := func(h, m, s int) time.Time {
		return time.Date(2026, 12, 13, h, m, s, 0, time.UTC)
	}
	makeEv := func(uid, cotType string, obs, stale time.Time, lat float64) ParsedEvent {
		ct, _ := ClassifyCoTType(cotType)
		return ParsedEvent{
			UID:         uid,
			CoTType:     cotType,
			ContactType: ct,
			Observed:    obs,
			Stale:       stale,
			Latitude:    lat,
			Longitude:   -122.4,
		}
	}

	// Contact A: ordinary arrivals <, ==, > expires + out-of-order rejection.
	resA1, err := tr.Ingest(makeEv("contact-A", "a-f-G-U-C", ts(12, 0, 0), ts(12, 5, 0), 37.70), ts(12, 0, 10))
	if err != nil || resA1.Outcome != IngestAccepted || resA1.Status != copvocab.FeedStatusLive {
		t.Fatalf("A1 (< expires) = %+v, %v; want Accepted + live", resA1, err)
	}
	// Older @time < incumbent rejected.
	resAOld, err := tr.Ingest(makeEv("contact-A", "a-f-G-U-C", ts(11, 59, 0), ts(12, 4, 0), 37.69), ts(12, 0, 15))
	if err != nil || resAOld.Outcome != IngestOutOfOrder {
		t.Fatalf("A older @time = %+v, %v; want OutOfOrder", resAOld, err)
	}
	// Exact expiry arrival (received == expires): stale, never live.
	resAEq, err := tr.Ingest(makeEv("contact-A", "a-f-G-U-C", ts(12, 1, 0), ts(12, 2, 0), 37.71), ts(12, 2, 0))
	if err != nil || resAEq.Outcome != IngestAccepted || resAEq.Status != copvocab.FeedStatusStale {
		t.Fatalf("A (== expires) = %+v, %v; want Accepted + stale", resAEq, err)
	}
	// After expiry arrival (received > expires): stale, never live.
	resAAfter, err := tr.Ingest(makeEv("contact-A", "a-f-G-U-C", ts(12, 2, 0), ts(12, 3, 0), 37.72), ts(12, 4, 0))
	if err != nil || resAAfter.Outcome != IngestAccepted || resAAfter.Status != copvocab.FeedStatusStale {
		t.Fatalf("A (> expires) = %+v, %v; want Accepted + stale", resAAfter, err)
	}

	// Contact B: exact spec scenario (+2h future-skewed -> clock-corrected after/at/before expiry).
	resB1, err := tr.Ingest(makeEv("contact-B", "a-f-G-U-C", ts(13, 59, 0), ts(14, 4, 0), 37.80), ts(11, 59, 0))
	if err != nil || resB1.Outcome != IngestAccepted || resB1.Status != copvocab.FeedStatusDegraded {
		t.Fatalf("B1 (+2h skew) = %+v, %v; want Accepted + degraded", resB1, err)
	}
	if !resB1.Expires.Equal(ts(12, 4, 0)) {
		t.Fatalf("B1 clamped expires = %v, want 12:04:00Z", resB1.Expires)
	}

	// Clock correction arriving at 12:04 with time=12:00, stale=12:01 (after expiry):
	// accepted, clears degraded, updates raw observed=12:00, status="stale".
	resB2, err := tr.Ingest(makeEv("contact-B", "a-f-G-U-C", ts(12, 0, 0), ts(12, 1, 0), 37.81), ts(12, 4, 0))
	if err != nil || resB2.Outcome != IngestAccepted || resB2.Status != copvocab.FeedStatusStale {
		t.Fatalf("B2 (clock-corrected after expiry) = %+v, %v; want Accepted + stale", resB2, err)
	}
	gotB2, ok := tr.Get(resB2.EntityID)
	if !ok || !gotB2.Observed.Equal(ts(12, 0, 0)) || gotB2.Skewed || !gotB2.Expires.Equal(ts(12, 1, 0)) {
		t.Fatalf("B2 stored state = %+v, want observed=12:00 skewed=false expires=12:01", gotB2)
	}

	// Clock-corrected arrival at 12:05 with time=12:04, stale=12:05 (at expiry): stale.
	resB3, err := tr.Ingest(makeEv("contact-B", "a-f-G-U-C", ts(12, 4, 0), ts(12, 5, 0), 37.82), ts(12, 5, 0))
	if err != nil || resB3.Outcome != IngestAccepted || resB3.Status != copvocab.FeedStatusStale {
		t.Fatalf("B3 (at expiry) = %+v, %v; want Accepted + stale", resB3, err)
	}

	// Clock-corrected arrival at 12:05:30 with time=12:05:20, stale=12:10 (before expiry): live!
	resB4, err := tr.Ingest(makeEv("contact-B", "a-f-G-U-C", ts(12, 5, 20), ts(12, 10, 0), 37.83), ts(12, 5, 30))
	if err != nil || resB4.Outcome != IngestAccepted || resB4.Status != copvocab.FeedStatusLive {
		t.Fatalf("B4 (before expiry) = %+v, %v; want Accepted + live", resB4, err)
	}

	// Same-UID @type update (marker -> responder) reuses the exact same source-scoped ID.
	resM, err := tr.Ingest(makeEv("track-9", "a-u-X-custom", ts(12, 5, 0), ts(12, 10, 0), 37.5), ts(12, 5, 5))
	if err != nil || resM.Outcome != IngestAccepted {
		t.Fatalf("track-9 marker ingest failed: %+v, %v", resM, err)
	}
	resR, err := tr.Ingest(makeEv("track-9", "a-f-G-U-C", ts(12, 5, 10), ts(12, 10, 10), 37.5), ts(12, 5, 12))
	if err != nil || resR.Outcome != IngestAccepted {
		t.Fatalf("track-9 responder ingest failed: %+v, %v", resR, err)
	}
	if resM.EntityID != resR.EntityID {
		t.Fatalf("track-9 ID changed across @type transition: %q -> %q", resM.EntityID, resR.EntityID)
	}
	gotTrack9, _ := tr.Get(resR.EntityID)
	if gotTrack9.ContactType != copvocab.ContactTypeResponder {
		t.Fatalf("track-9 ContactType = %q, want responder", gotTrack9.ContactType)
	}
}

// spec: tak-interop / Bounded CoT XML element framing, SKG write governance, and revision-fenced MutationClient.Delete eviction
func TestTrackerCap512EvictionAndExpirySweep(t *testing.T) {
	tr, err := NewTracker(TrackerOptions{
		Org:        "boxbotix",
		Platform:   "bbops",
		ServerSlug: "lab",
	})
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}
	base := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

	// Ingest 512 distinct contacts with ascending stale times (uid-000 expires earliest).
	ids := make([]string, DefaultMaxContacts)
	for i := 0; i < DefaultMaxContacts; i++ {
		uid := fmt.Sprintf("uid-%03d", i)
		stale := base.Add(time.Duration(60+i) * time.Second)
		res, err := tr.Ingest(ParsedEvent{
			UID:         uid,
			CoTType:     "b-m-p-s-m",
			ContactType: copvocab.ContactTypeMarker,
			Observed:    base,
			Stale:       stale,
			Latitude:    37.0,
			Longitude:   -122.0,
		}, base.Add(time.Duration(i)*time.Millisecond))
		if err != nil || res.Outcome != IngestAccepted {
			t.Fatalf("Ingest(%s) failed: %+v, %v", uid, res, err)
		}
		ids[i] = res.EntityID
	}
	if tr.Len() != DefaultMaxContacts {
		t.Fatalf("Len() = %d, want %d", tr.Len(), DefaultMaxContacts)
	}

	// Drain all 512 contacts via <= 64-item batches so EverPublished is true.
	published := 0
	for step := 0; step < 10; step++ {
		snaps, dels := tr.Tick(base.Add(time.Duration(step) * 250 * time.Millisecond))
		if len(snaps) > DefaultMaxBatchSize {
			t.Fatalf("batch size %d exceeded max %d", len(snaps), DefaultMaxBatchSize)
		}
		if len(dels) != 0 {
			t.Fatalf("unexpected deletes before expiry/overflow: %v", dels)
		}
		published += len(snaps)
	}
	if published != DefaultMaxContacts {
		t.Fatalf("published = %d, want %d", published, DefaultMaxContacts)
	}

	// Admitting contact #513 must evict uid-000 (earliest expires) and queue it for deletion.
	res513, err := tr.Ingest(ParsedEvent{
		UID:         "uid-512",
		CoTType:     "a-f-G-U-C",
		ContactType: copvocab.ContactTypeResponder,
		Observed:    base.Add(3 * time.Second),
		Stale:       base.Add(10 * time.Minute),
		Latitude:    37.1,
		Longitude:   -122.1,
	}, base.Add(3*time.Second))
	if err != nil || res513.Outcome != IngestAccepted {
		t.Fatalf("Ingest(uid-512) failed: %+v, %v", res513, err)
	}
	if tr.Len() != DefaultMaxContacts {
		t.Fatalf("Len() after overflow = %d, want %d", tr.Len(), DefaultMaxContacts)
	}
	if len(res513.Evicted) != 1 || res513.Evicted[0] != ids[0] {
		t.Fatalf("Evicted = %v, want [%s]", res513.Evicted, ids[0])
	}
	_, dels := tr.Tick(base.Add(3*time.Second + 250*time.Millisecond))
	if len(dels) != 1 || dels[0] != ids[0] {
		t.Fatalf("Tick deletes = %v, want [%s]", dels, ids[0])
	}

	// Advance past uid-001's expires (base+61s) + 60s grace = base+121s.
	_, dels2 := tr.Tick(base.Add(121 * time.Second))
	if len(dels2) != 1 || dels2[0] != ids[1] {
		t.Fatalf("post-expiry sweep deletes = %v, want [%s]", dels2, ids[1])
	}
}

// refContact is an independent test-owned reference model derived directly from
// openspec/changes/tak-interop-profile/specs/tak-interop/spec.md.
type refContact struct {
	id            string
	cotType       string
	contactType   string
	observed      time.Time
	stale         time.Time
	received      time.Time
	expires       time.Time
	skewed        bool
	status        string
	dirty         bool
	everPublished bool
	lastPublished time.Time
}

// spec: tak-interop / Source-scoped COP entity identity, provenance network tagging, and clock-skew-bounded freshness
// spec: tak-interop / Bounded CoT XML element framing, SKG write governance, and revision-fenced MutationClient.Delete eviction
func TestTrackerReferenceModelHistory(t *testing.T) {
	const (
		capLimit = 12
		maxBatch = 4
		minTTL   = 5 * time.Second
		maxTTL   = 24 * time.Hour
		skewWin  = 5 * time.Minute
		skewCap  = 15 * time.Minute
		grace    = 60 * time.Second
		perInt   = time.Second
	)
	tr, err := NewTracker(TrackerOptions{
		Org:                "boxbotix",
		Platform:           "bbops",
		ServerSlug:         "ref",
		MaxContacts:        capLimit,
		PerContactInterval: perInt,
		MaxBatchSize:       maxBatch,
		MinTTL:             minTTL,
		MaxTTL:             maxTTL,
		ClockSkewWindow:    skewWin,
		SkewClampTTL:       skewCap,
		ExpiryGrace:        grace,
	})
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}

	// Independent reference model state.
	ref := make(map[string]*refContact)
	refPendingDel := make(map[string]struct{})
	evalRefStatus := func(now, exp time.Time, skewed bool) string {
		if !now.Before(exp) {
			return copvocab.FeedStatusStale
		}
		if skewed {
			return copvocab.FeedStatusDegraded
		}
		return copvocab.FeedStatusLive
	}

	rng := rand.New(rand.NewPCG(20261213, 21))
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	uids := make([]string, 24)
	for i := range uids {
		uids[i] = fmt.Sprintf("peer.%02d", i)
	}
	cotTypes := []string{"a-f-G-U-C", "b-m-p-s-m", "a-u-X-custom", "a-n-S-X"}

	var sawAccepted, sawOutOfOrder, sawFutureSkew, sawClockCorrection, sawOverflow, sawExpiryDelete, sawStaleTransition int
	lastTripleTS := make(map[string]time.Time)

	for step := 0; step < 500; step++ {
		// Advance host clock between 100ms and 8s (with periodic 90s jumps) to reach
		// coalescing, cap overflow, expiry transitions, and post-expiry deletion.
		if step%60 == 59 {
			now = now.Add(90 * time.Second)
		} else {
			now = now.Add(time.Duration(100+rng.IntN(8000)) * time.Millisecond)
		}

		if step%3 == 0 {
			// Run Tick on both tracker and reference model.
			gotSnaps, gotDels := tr.Tick(now)

			// Reference sweep: only clean contacts past expires + grace.
			for id, rc := range ref {
				if !rc.dirty && !now.Before(rc.expires.Add(grace)) {
					delete(ref, id)
					if rc.everPublished {
						refPendingDel[id] = struct{}{}
						sawExpiryDelete++
					}
				}
			}
			for _, rc := range ref {
				ns := evalRefStatus(now, rc.expires, rc.skewed)
				if ns != rc.status {
					rc.status = ns
					rc.dirty = true
					if ns == copvocab.FeedStatusStale {
						sawStaleTransition++
					}
				}
			}
			// Verify batch size cap and <= 1 Hz per-contact cadence.
			if len(gotSnaps) > maxBatch {
				t.Fatalf("step %d: batch %d > maxBatch %d", step, len(gotSnaps), maxBatch)
			}
			for _, snap := range gotSnaps {
				id := snap.EntityID()
				rc, ok := ref[id]
				if !ok {
					t.Fatalf("step %d: published unknown/evicted contact %s", step, id)
				}
				if !rc.lastPublished.IsZero() && now.Before(rc.lastPublished.Add(perInt)) {
					t.Fatalf("step %d: per-contact rate exceeded for %s", step, id)
				}
				if snap.FeedStatus != rc.status {
					t.Fatalf("step %d: snap %s status = %q, ref = %q", step, id, snap.FeedStatus, rc.status)
				}
				if snap.ContactType != rc.contactType {
					t.Fatalf("step %d: snap %s type = %q, ref = %q", step, id, snap.ContactType, rc.contactType)
				}
				triples := snap.Triples()
				if len(triples) == 0 {
					t.Fatalf("step %d: snap %s emitted zero triples", step, id)
				}
				writeTS := triples[0].Timestamp
				if prevTS, hasPrev := lastTripleTS[id]; hasPrev && writeTS.Before(prevTS) {
					t.Fatalf("step %d: snap %s triple Timestamp regressed %v < %v (would be dropped by graph-ingest)", step, id, writeTS, prevTS)
				}
				lastTripleTS[id] = writeTS
				rc.dirty = false
				rc.lastPublished = now
				rc.everPublished = true
			}

			var wantDels []string
			for id := range refPendingDel {
				wantDels = append(wantDels, id)
			}
			sort.Strings(wantDels)
			clear(refPendingDel)

			if len(gotDels) != len(wantDels) {
				t.Fatalf("step %d: deletes = %v, want %v", step, gotDels, wantDels)
			}
			for i := range wantDels {
				if gotDels[i] != wantDels[i] {
					t.Fatalf("step %d: delete[%d] = %q, want %q", step, i, gotDels[i], wantDels[i])
				}
				delete(lastTripleTS, gotDels[i])
			}
			if tr.Len() != len(ref) {
				t.Fatalf("step %d: Len() = %d, ref = %d", step, tr.Len(), len(ref))
			}
			continue
		}

		// Generate a diverse event: timely, past-skewed, future-skewed, older, or expiring.
		uid := uids[rng.IntN(len(uids))]
		cotType := cotTypes[rng.IntN(len(cotTypes))]
		ct, _ := ClassifyCoTType(cotType)

		var obs time.Time
		switch rng.IntN(6) {
		case 0: // future skewed (+2h)
			obs = now.Add(2 * time.Hour)
		case 1: // past skewed (-20m)
			obs = now.Add(-20 * time.Minute)
		case 2: // timely already expired (obs = now - 3m, stale = obs + 1m)
			obs = now.Add(-3 * time.Minute)
		case 3: // timely slightly older than now (-45s)
			obs = now.Add(-45 * time.Second)
		default: // timely fresh
			obs = now.Add(-time.Duration(rng.IntN(10)) * time.Second)
		}
		rawTTL := time.Duration(30+rng.IntN(300)) * time.Second
		stale := obs.Add(rawTTL)

		ev := ParsedEvent{
			UID:         uid,
			CoTType:     cotType,
			ContactType: ct,
			Observed:    obs,
			Stale:       stale,
			Latitude:    37.0 + float64(rng.IntN(100))/1000.0,
			Longitude:   -122.0 - float64(rng.IntN(100))/1000.0,
		}
		res, err := tr.Ingest(ev, now)
		if err != nil {
			t.Fatalf("step %d: Ingest failed: %v", step, err)
		}

		// Mirror in independent reference model.
		id, _ := copvocab.ContactEntityID("boxbotix", "bbops", "ref", uid)
		ttl := rawTTL
		if ttl < minTTL {
			ttl = minTTL
		}
		if ttl > maxTTL {
			ttl = maxTTL
		}
		diff := now.Sub(obs)
		if diff < 0 {
			diff = -diff
		}
		timely := diff <= skewWin
		var exp time.Time
		if timely {
			exp = obs.Add(ttl)
		} else {
			cTTL := ttl
			if cTTL > skewCap {
				cTTL = skewCap
			}
			exp = now.Add(cTTL)
			if obs.After(now.Add(skewWin)) {
				sawFutureSkew++
			}
		}
		status := evalRefStatus(now, exp, !timely)

		if inc, exists := ref[id]; exists {
			if obs.Before(inc.observed) {
				incExpired := !now.Before(inc.expires)
				incFutureSkew := inc.observed.After(inc.received.Add(skewWin))
				clockCorr := incFutureSkew && !now.Before(inc.received) && timely
				if !incExpired && !clockCorr {
					if res.Outcome != IngestOutOfOrder {
						t.Fatalf("step %d: expected OutOfOrder, got %v", step, res.Outcome)
					}
					sawOutOfOrder++
					continue
				}
				if clockCorr {
					sawClockCorrection++
				}
			}
			inc.cotType = cotType
			inc.contactType = ct
			inc.observed = obs
			inc.stale = stale
			inc.received = now
			inc.expires = exp
			inc.skewed = !timely
			inc.status = status
			inc.dirty = true
			delete(refPendingDel, id)
			sawAccepted++
		} else {
			if len(ref) >= capLimit {
				for cid, rc := range ref {
					if !now.Before(rc.expires.Add(grace)) {
						delete(ref, cid)
						if rc.everPublished {
							refPendingDel[cid] = struct{}{}
						}
					}
				}
			}
			for len(ref) >= capLimit {
				var v *refContact
				for _, rc := range ref {
					if v == nil || rc.expires.Before(v.expires) ||
						(rc.expires.Equal(v.expires) && rc.received.Before(v.received)) ||
						(rc.expires.Equal(v.expires) && rc.received.Equal(v.received) && rc.id < v.id) {
						v = rc
					}
				}
				delete(ref, v.id)
				if v.everPublished {
					refPendingDel[v.id] = struct{}{}
				}
				sawOverflow++
			}
			ref[id] = &refContact{
				id:          id,
				cotType:     cotType,
				contactType: ct,
				observed:    obs,
				stale:       stale,
				received:    now,
				expires:     exp,
				skewed:      !timely,
				status:      status,
				dirty:       true,
			}
			delete(refPendingDel, id)
			sawAccepted++
		}

		if res.Outcome != IngestAccepted {
			t.Fatalf("step %d: got outcome %v, want Accepted", step, res.Outcome)
		}
		if res.Status != status || !res.Expires.Equal(exp) {
			t.Fatalf("step %d: got (%q, %v), ref (%q, %v)", step, res.Status, res.Expires, status, exp)
		}
		if tr.Len() != len(ref) || tr.Len() > capLimit {
			t.Fatalf("step %d: Len() = %d, ref = %d, cap = %d", step, tr.Len(), len(ref), capLimit)
		}
	}

	// Prove every boundary class was actively exercised during the reference-model run.
	if sawAccepted == 0 || sawOutOfOrder == 0 || sawFutureSkew == 0 || sawClockCorrection == 0 || sawOverflow == 0 || sawExpiryDelete == 0 || sawStaleTransition == 0 {
		t.Fatalf("incomplete boundary reach: accepted=%d ooo=%d futureSkew=%d clockCorr=%d overflow=%d expiryDel=%d staleTrans=%d",
			sawAccepted, sawOutOfOrder, sawFutureSkew, sawClockCorrection, sawOverflow, sawExpiryDelete, sawStaleTransition)
	}
}
