// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package tak

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/boxbotix/bbops/internal/uxsvocab"
)

// spec: tak-interop / Opt-in allowlisted vehicle CoT sharing, deterministic origin UIDs, and split-horizon echo suppression
// spec: host-runtime / Disabled-by-default TAK client host composition and offline validation
func TestSharingConfigValidationAndDefaults(t *testing.T) {
	resolved, err := (SharingConfig{}).Validate()
	if err != nil {
		t.Fatalf("default SharingConfig.Validate: %v", err)
	}
	if resolved.Enabled || len(resolved.AllowSysIDs) != 0 {
		t.Fatalf("default sharing = %+v, want Enabled=false AllowSysIDs=empty", resolved)
	}
	if resolved.MinInterval != time.Second || resolved.MaxExportAge != 0 || resolved.StaleHorizon != 15*time.Second {
		t.Fatalf("default sharing bounds = %+v, want MinInterval=1s MaxExportAge=0 StaleHorizon=15s", resolved)
	}

	// Deduplicates and sorts allow_sysids deterministically.
	resolved2, err := (SharingConfig{
		Enabled:        true,
		AllowSysIDs:    []int{7, 1, 7, 3},
		MinIntervalMs:  1500,
		MaxExportAgeMs: 4000,
		StaleSec:       20,
	}).Validate()
	if err != nil {
		t.Fatalf("valid SharingConfig.Validate: %v", err)
	}
	wantIDs := []uint8{1, 3, 7}
	if !slices.Equal(resolved2.AllowSysIDs, wantIDs) {
		t.Fatalf("AllowSysIDs = %v, want %v", resolved2.AllowSysIDs, wantIDs)
	}
	if resolved2.MinInterval != 1500*time.Millisecond || resolved2.MaxExportAge != 4*time.Second || resolved2.StaleHorizon != 20*time.Second {
		t.Fatalf("resolved2 bounds = %+v", resolved2)
	}

	// Boundary rejections.
	invalidCases := []struct {
		name string
		cfg  SharingConfig
	}{
		{name: "sysid zero", cfg: SharingConfig{Enabled: true, AllowSysIDs: []int{0}}},
		{name: "sysid 255 GCS reserved", cfg: SharingConfig{Enabled: true, AllowSysIDs: []int{255}}},
		{name: "sysid negative", cfg: SharingConfig{Enabled: true, AllowSysIDs: []int{-1}}},
		{name: "sysid overflow", cfg: SharingConfig{Enabled: true, AllowSysIDs: []int{256}}},
		{name: "min_interval negative", cfg: SharingConfig{MinIntervalMs: -1}},
		{name: "min_interval > 1 Hz", cfg: SharingConfig{MinIntervalMs: 999}},
		{name: "max_export_age negative", cfg: SharingConfig{MaxExportAgeMs: -1}},
		{name: "max_export_age too small", cfg: SharingConfig{MaxExportAgeMs: 199}},
		{name: "max_export_age too large", cfg: SharingConfig{MaxExportAgeMs: 300_001}},
		{name: "stale_sec negative", cfg: SharingConfig{StaleSec: -1}},
		{name: "stale_sec below MinTTL", cfg: SharingConfig{StaleSec: 4}},
		{name: "stale_sec above MaxTTL", cfg: SharingConfig{StaleSec: 86401}},
	}
	for _, tc := range invalidCases {
		if _, err := tc.cfg.Validate(); err == nil {
			t.Fatalf("%s: expected validation error, got nil", tc.name)
		}
	}

	// JSON file decoding: allow_sysids must decode as JSON number array (not base64 string).
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "tak-sharing.json")
	rawJSON := `{
		"enabled": false,
		"sharing": {
			"enabled": true,
			"allow_sysids": [4, 1, 4],
			"min_interval_ms": 1000,
			"max_export_age_ms": 3000,
			"stale_sec": 15
		}
	}`
	if err := os.WriteFile(cfgPath, []byte(rawJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadConfigFile(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfigFile: %v", err)
	}
	rs, err := loaded.Sharing.Validate()
	if err != nil {
		t.Fatalf("loaded.Sharing.Validate: %v", err)
	}
	if !rs.Enabled || !slices.Equal(rs.AllowSysIDs, []uint8{1, 4}) {
		t.Fatalf("decoded sharing = %+v, want Enabled=true AllowSysIDs=[1 4]", rs)
	}
}

// spec: tak-interop / Opt-in allowlisted vehicle CoT sharing, deterministic origin UIDs, and split-horizon echo suppression
func TestEncodeVehicleCoTDeterministicUIDDomainAllowlistAndSentinels(t *testing.T) {
	obs := time.Date(2026, 12, 13, 15, 30, 45, 250_000_000, time.UTC)

	domains := []struct {
		sysid    uint8
		domain   string
		wantType string
		wantUID  string
	}{
		{sysid: 1, domain: uxsvocab.DomainQuadcopter, wantType: "a-f-A-M-F-Q", wantUID: "bbops.boxbotix.bbops.uxs.1"},
		{sysid: 2, domain: uxsvocab.DomainRover, wantType: "a-f-G-E-V", wantUID: "bbops.boxbotix.bbops.uxs.2"},
		{sysid: 3, domain: uxsvocab.DomainSurfaceBoat, wantType: "a-f-S-X", wantUID: "bbops.boxbotix.bbops.uxs.3"},
	}

	for _, tc := range domains {
		cand := ShareCandidate{
			Org:                     "boxbotix",
			Platform:                "bbops",
			SysID:                   tc.sysid,
			Domain:                  tc.domain,
			Title:                   fmt.Sprintf("UXS-%d <\"alpha&1\">", tc.sysid),
			HasGlobalPos:            true,
			GlobalPosObservedUnixNs: obs.UnixNano(),
			Latitude:                37.7749123,
			Longitude:               -122.4194456,
			Altitude:                42.75,
			HasLocalPos:             true,
			Vx:                      3.0,
			Vy:                      4.0, // speed = 5.0 m/s, course = atan2(4,3) = 53.13 deg
			HasHeading:              true,
			HeadingDeg:              180.0,
		}
		uid, raw, err := EncodeVehicleCoT("boxbotix", "bbops", cand, 15*time.Second, DefaultMaxEventBytes)
		if err != nil {
			t.Fatalf("%s EncodeVehicleCoT: %v", tc.domain, err)
		}
		if uid != tc.wantUID {
			t.Fatalf("%s uid = %q, want %q", tc.domain, uid, tc.wantUID)
		}
		if !bytes.HasSuffix(raw, []byte("\n")) {
			t.Fatalf("%s payload missing trailing newline: %q", tc.domain, string(raw))
		}

		// Parse back through strict StreamReader to prove wire framing + field allowlist.
		sr := NewStreamReader(bytes.NewReader(raw), DefaultMaxEventBytes)
		rawEv, err := sr.Next()
		if err != nil {
			t.Fatalf("%s StreamReader.Next: %v", tc.domain, err)
		}
		if rawEv.Version != "2.0" || rawEv.UID != tc.wantUID || rawEv.Type != tc.wantType || rawEv.How != "m-g" {
			t.Fatalf("%s header mismatch: %+v", tc.domain, rawEv)
		}
		if rawEv.Time != "2026-12-13T15:30:45.250Z" || rawEv.Start != "2026-12-13T15:30:45.250Z" || rawEv.Stale != "2026-12-13T15:31:00.250Z" {
			t.Fatalf("%s timestamps = (time=%q start=%q stale=%q)", tc.domain, rawEv.Time, rawEv.Start, rawEv.Stale)
		}
		if rawEv.PointCE != "9999999.0" || rawEv.PointLE != "9999999.0" {
			t.Fatalf("%s point ce/le = (%q, %q), want exact 9999999.0 sentinels", tc.domain, rawEv.PointCE, rawEv.PointLE)
		}
		if rawEv.PointLat != "37.7749123" || rawEv.PointLon != "-122.4194456" || rawEv.PointHAE != "42.75" {
			t.Fatalf("%s point lat/lon/hae = (%q, %q, %q)", tc.domain, rawEv.PointLat, rawEv.PointLon, rawEv.PointHAE)
		}
		if rawEv.Callsign != fmt.Sprintf("UXS-%d <\"alpha&1\">", tc.sysid) {
			t.Fatalf("%s callsign = %q", tc.domain, rawEv.Callsign)
		}
		if !rawEv.HasTrack || rawEv.Course != "53.13" || rawEv.Speed != "5.00" {
			t.Fatalf("%s track = (has=%v course=%q speed=%q), want (true, 53.13, 5.00)", tc.domain, rawEv.HasTrack, rawEv.Course, rawEv.Speed)
		}

		// Echoing our exact wire output back into ValidateRawEvent MUST drop as ParseDropEcho.
		if _, outcome, valErr := ValidateRawEvent(rawEv); valErr != nil || outcome != ParseDropEcho {
			t.Fatalf("%s ValidateRawEvent(echo) = (%v, %v), want ParseDropEcho", tc.domain, outcome, valErr)
		}

		// Verify strict XML element allowlist (only event, point, detail, contact, track).
		dec := xml.NewDecoder(bytes.NewReader(raw))
		allowedElems := map[string]bool{"event": true, "point": true, "detail": true, "contact": true, "track": true}
		for {
			tok, tErr := dec.Token()
			if tErr != nil {
				break
			}
			if se, ok := tok.(xml.StartElement); ok && !allowedElems[se.Name.Local] {
				t.Fatalf("%s emitted non-allowlisted XML element <%s>", tc.domain, se.Name.Local)
			}
		}
	}

	// Without heading or local velocity, <track> is omitted cleanly and blank title defaults to UXS-<sysid>.
	minimalCand := ShareCandidate{
		SysID:                   9,
		Domain:                  uxsvocab.DomainQuadcopter,
		Title:                   " \x00\x07 ",
		HasGlobalPos:            true,
		GlobalPosObservedUnixNs: obs.UnixNano(),
		Latitude:                0,
		Longitude:               0,
		Altitude:                -12.5,
	}
	_, minRaw, err := EncodeVehicleCoT("boxbotix", "bbops", minimalCand, 15*time.Second, DefaultMaxEventBytes)
	if err != nil {
		t.Fatalf("minimal EncodeVehicleCoT: %v", err)
	}
	minEv, err := NewStreamReader(bytes.NewReader(minRaw), DefaultMaxEventBytes).Next()
	if err != nil {
		t.Fatalf("minimal Next: %v", err)
	}
	if minEv.HasTrack || minEv.Callsign != "UXS-9" {
		t.Fatalf("minimal event = (HasTrack=%v Callsign=%q), want (false, UXS-9)", minEv.HasTrack, minEv.Callsign)
	}

	// Invalid / prohibited candidates fail closed.
	badCands := []struct {
		name string
		cand ShareCandidate
	}{
		{
			name: "imported cop.provenance.network",
			cand: ShareCandidate{SysID: 1, Domain: uxsvocab.DomainQuadcopter, HasGlobalPos: true, GlobalPosObservedUnixNs: obs.UnixNano(), ProvenanceNetwork: "tak:alpha"},
		},
		{
			name: "cop contact entity ID",
			cand: ShareCandidate{EntityID: "boxbotix.bbops.situational.cop.contact.alpha-0123456789abcdef", SysID: 1, Domain: uxsvocab.DomainQuadcopter, HasGlobalPos: true, GlobalPosObservedUnixNs: obs.UnixNano()},
		},
		{
			name: "foreign org",
			cand: ShareCandidate{Org: "other", SysID: 1, Domain: uxsvocab.DomainQuadcopter, HasGlobalPos: true, GlobalPosObservedUnixNs: obs.UnixNano()},
		},
		{
			name: "unsupported domain",
			cand: ShareCandidate{SysID: 1, Domain: "submarine", HasGlobalPos: true, GlobalPosObservedUnixNs: obs.UnixNano()},
		},
		{
			name: "missing global pos",
			cand: ShareCandidate{SysID: 1, Domain: uxsvocab.DomainQuadcopter, HasGlobalPos: false, GlobalPosObservedUnixNs: obs.UnixNano()},
		},
		{
			name: "lat out of bounds",
			cand: ShareCandidate{SysID: 1, Domain: uxsvocab.DomainQuadcopter, HasGlobalPos: true, GlobalPosObservedUnixNs: obs.UnixNano(), Latitude: 90.01},
		},
		{
			name: "lon NaN",
			cand: ShareCandidate{SysID: 1, Domain: uxsvocab.DomainQuadcopter, HasGlobalPos: true, GlobalPosObservedUnixNs: obs.UnixNano(), Longitude: math.NaN()},
		},
		{
			name: "alt Inf",
			cand: ShareCandidate{SysID: 1, Domain: uxsvocab.DomainQuadcopter, HasGlobalPos: true, GlobalPosObservedUnixNs: obs.UnixNano(), Altitude: math.Inf(1)},
		},
	}
	for _, bc := range badCands {
		if _, _, err := EncodeVehicleCoT("boxbotix", "bbops", bc.cand, 15*time.Second, DefaultMaxEventBytes); err == nil {
			t.Fatalf("%s: expected error, got nil", bc.name)
		}
	}

	// Oversized payload rejected with ErrEventTooLarge.
	bigCand := minimalCand
	bigCand.Title = strings.Repeat("X", DefaultMaxEventBytes)
	if _, _, err := EncodeVehicleCoT("boxbotix", "bbops", bigCand, 15*time.Second, DefaultMaxEventBytes); !errors.Is(err, ErrEventTooLarge) {
		t.Fatalf("oversized err = %v, want ErrEventTooLarge", err)
	}
}

// spec: tak-interop / Opt-in allowlisted vehicle CoT sharing, deterministic origin UIDs, and split-horizon echo suppression
func TestExporterFreshnessBoundariesBenchAndSupervisory(t *testing.T) {
	base := time.Date(2026, 12, 13, 16, 0, 0, 0, time.UTC)

	makeCand := func(sysid uint8, tier string, obs time.Time) ShareCandidate {
		return ShareCandidate{
			Org:                     "boxbotix",
			Platform:                "bbops",
			SysID:                   sysid,
			Domain:                  uxsvocab.DomainQuadcopter,
			Title:                   fmt.Sprintf("UXS-%d", sysid),
			LinkTier:                tier,
			HasGlobalPos:            true,
			GlobalPosObservedUnixNs: obs.UnixNano(),
			Latitude:                37.77,
			Longitude:               -122.41,
			Altitude:                25.0,
		}
	}

	// 1. Disabled exporter emits nothing.
	disCfg, _ := (SharingConfig{Enabled: false, AllowSysIDs: []int{1}}).Validate()
	disExp, err := NewExporter("boxbotix", "bbops", disCfg, DefaultMaxEventBytes)
	if err != nil {
		t.Fatal(err)
	}
	if d, _ := disExp.Export(makeCand(1, uxsvocab.LinkTierSITLLocal, base), base); d.Outcome != ShareSkipDisabled {
		t.Fatalf("disabled exporter outcome = %v, want ShareSkipDisabled", d.Outcome)
	}

	// 2. Enabled exporter with allow_sysids=[1, 2].
	enCfg, err := (SharingConfig{Enabled: true, AllowSysIDs: []int{1, 2}}).Validate()
	if err != nil {
		t.Fatal(err)
	}
	exp, err := NewExporter("boxbotix", "bbops", enCfg, DefaultMaxEventBytes)
	if err != nil {
		t.Fatal(err)
	}

	// Bench link tier (default 3s): age == 3000ms and 3001ms suppressed; 2999ms emitted.
	if d, _ := exp.Evaluate(makeCand(1, uxsvocab.LinkTierDirectBench, base), base.Add(3000*time.Millisecond)); d.Outcome != ShareSkipStale {
		t.Fatalf("bench age==3000ms outcome = %v, want ShareSkipStale", d.Outcome)
	}
	if d, _ := exp.Evaluate(makeCand(1, uxsvocab.LinkTierDirectBench, base), base.Add(3001*time.Millisecond)); d.Outcome != ShareSkipStale {
		t.Fatalf("bench age==3001ms outcome = %v, want ShareSkipStale", d.Outcome)
	}
	if d, _ := exp.Evaluate(makeCand(1, uxsvocab.LinkTierDirectBench, base), base.Add(-time.Millisecond)); d.Outcome != ShareSkipStale {
		t.Fatalf("future obs outcome = %v, want ShareSkipStale", d.Outcome)
	}
	if d, err := exp.Export(makeCand(1, uxsvocab.LinkTierDirectBench, base), base.Add(2999*time.Millisecond)); err != nil || d.Outcome != ShareEmit {
		t.Fatalf("bench age==2999ms = (%v, %v), want ShareEmit", d.Outcome, err)
	}

	// Mesh-supervisory link tier (default 10s): age == 10000ms suppressed; 9999ms emitted.
	if d, _ := exp.Evaluate(makeCand(2, uxsvocab.LinkTierMeshSupervisory, base), base.Add(10*time.Second)); d.Outcome != ShareSkipStale {
		t.Fatalf("supervisory age==10s outcome = %v, want ShareSkipStale", d.Outcome)
	}
	if d, _ := exp.Evaluate(makeCand(2, uxsvocab.LinkTierMeshSupervisory, base), base.Add(10*time.Second+time.Millisecond)); d.Outcome != ShareSkipStale {
		t.Fatalf("supervisory age>10s outcome = %v, want ShareSkipStale", d.Outcome)
	}
	if d, err := exp.Export(makeCand(2, uxsvocab.LinkTierMeshSupervisory, base), base.Add(9999*time.Millisecond)); err != nil || d.Outcome != ShareEmit {
		t.Fatalf("supervisory age==9999ms = (%v, %v), want ShareEmit", d.Outcome, err)
	}

	// Unmeasured HasGlobalPos=false even with non-zero GlobalPosObservedUnixNs (initial heartbeat state) MUST skip.
	noPos := makeCand(1, uxsvocab.LinkTierSITLLocal, base.Add(20*time.Second))
	noPos.HasGlobalPos = false
	if d, _ := exp.Evaluate(noPos, base.Add(20*time.Second)); d.Outcome != ShareSkipNoGlobalPos {
		t.Fatalf("HasGlobalPos=false outcome = %v, want ShareSkipNoGlobalPos", d.Outcome)
	}

	// Unlisted vehicle MUST skip.
	if d, _ := exp.Evaluate(makeCand(3, uxsvocab.LinkTierSITLLocal, base.Add(20*time.Second)), base.Add(20*time.Second)); d.Outcome != ShareSkipUnlisted {
		t.Fatalf("unlisted sysid=3 outcome = %v, want ShareSkipUnlisted", d.Outcome)
	}

	// Imported contact carrying cop.provenance.network MUST be refused even if SysID is in allow_sysids.
	imp := makeCand(1, uxsvocab.LinkTierSITLLocal, base.Add(20*time.Second))
	imp.ProvenanceNetwork = "tak:alpha"
	if d, _ := exp.Evaluate(imp, base.Add(20*time.Second)); d.Outcome != ShareSkipImported {
		t.Fatalf("imported contact outcome = %v, want ShareSkipImported", d.Outcome)
	}

	// Active mavlink per-vehicle MaxExportAge override (when config MaxExportAge == 0).
	customTimeoutCand := makeCand(1, uxsvocab.LinkTierSITLLocal, base.Add(30*time.Second))
	customTimeoutCand.MaxExportAge = 1500 * time.Millisecond
	if d, _ := exp.Evaluate(customTimeoutCand, base.Add(30*time.Second+1500*time.Millisecond)); d.Outcome != ShareSkipStale {
		t.Fatalf("custom active timeout ==1500ms outcome = %v, want ShareSkipStale", d.Outcome)
	}
	if d, _ := exp.Evaluate(customTimeoutCand, base.Add(30*time.Second+1499*time.Millisecond)); d.Outcome != ShareEmit {
		t.Fatalf("custom active timeout ==1499ms outcome = %v, want ShareEmit", d.Outcome)
	}
}

type refShareState struct {
	allow       map[uint8]bool
	minInterval time.Duration
	lastSent    map[uint8]time.Time
	sessionObs  map[uint8]int64
}

func (r *refShareState) evaluate(cand ShareCandidate, now time.Time) ShareOutcome {
	if strings.TrimSpace(cand.ProvenanceNetwork) != "" || strings.Contains(cand.EntityID, ".cop.") {
		return ShareSkipImported
	}
	if !r.allow[cand.SysID] {
		return ShareSkipUnlisted
	}
	if !cand.HasGlobalPos || cand.GlobalPosObservedUnixNs <= 0 {
		return ShareSkipNoGlobalPos
	}
	maxAge := 3 * time.Second
	if cand.LinkTier == uxsvocab.LinkTierMeshSupervisory {
		maxAge = 10 * time.Second
	}
	age := now.Sub(time.Unix(0, cand.GlobalPosObservedUnixNs).UTC())
	if age < 0 || age >= maxAge {
		return ShareSkipStale
	}
	if prev, ok := r.sessionObs[cand.SysID]; ok && prev == cand.GlobalPosObservedUnixNs {
		return ShareSkipUnchanged
	}
	if last, ok := r.lastSent[cand.SysID]; ok && now.Sub(last) < r.minInterval {
		return ShareSkipRateLimited
	}
	return ShareEmit
}

// spec: tak-interop / Opt-in allowlisted vehicle CoT sharing, deterministic origin UIDs, and split-horizon echo suppression
func TestExporterReferenceModelHistory(t *testing.T) {
	cfg, err := (SharingConfig{
		Enabled:       true,
		AllowSysIDs:   []int{1, 2},
		MinIntervalMs: 1000,
		StaleSec:      15,
	}).Validate()
	if err != nil {
		t.Fatal(err)
	}
	exp, err := NewExporter("boxbotix", "bbops", cfg, DefaultMaxEventBytes)
	if err != nil {
		t.Fatal(err)
	}

	ref := &refShareState{
		allow:       map[uint8]bool{1: true, 2: true},
		minInterval: time.Second,
		lastSent:    make(map[uint8]time.Time),
		sessionObs:  make(map[uint8]int64),
	}

	rng := rand.New(rand.NewPCG(20261213, 22))
	now := time.Date(2026, 12, 13, 17, 0, 0, 0, time.UTC)

	// Maintain live state of 3 vehicles (1=bench quad, 2=supervisory boat, 3=unlisted rover) + 1 imported contact.
	type liveVeh struct {
		cand ShareCandidate
	}
	vehicles := map[uint8]*liveVeh{
		1: {cand: ShareCandidate{Org: "boxbotix", Platform: "bbops", SysID: 1, Domain: uxsvocab.DomainQuadcopter, Title: "UXS-1", LinkTier: uxsvocab.LinkTierDirectBench}},
		2: {cand: ShareCandidate{Org: "boxbotix", Platform: "bbops", SysID: 2, Domain: uxsvocab.DomainSurfaceBoat, Title: "UXS-2", LinkTier: uxsvocab.LinkTierMeshSupervisory}},
		3: {cand: ShareCandidate{Org: "boxbotix", Platform: "bbops", SysID: 3, Domain: uxsvocab.DomainRover, Title: "UXS-3", LinkTier: uxsvocab.LinkTierSITLLocal}},
	}

	counts := map[string]int{}
	const steps = 600
	for step := 0; step < steps; step++ {
		action := rng.IntN(10)
		switch action {
		case 0: // disconnect across 5-10 rapid position updates, then reconnect -> current state only
			for u := 0; u < 5+rng.IntN(6); u++ {
				now = now.Add(150 * time.Millisecond)
				v := vehicles[1]
				v.cand.HasGlobalPos = true
				v.cand.GlobalPosObservedUnixNs = now.UnixNano()
				v.cand.Latitude = 37.70 + float64(step)*1e-4 + float64(u)*1e-5
				v.cand.Longitude = -122.40
				v.cand.Altitude = 20.0
			}
			// Reconnect after either a short or long outage (sometimes leaving fix fresh, sometimes stale).
			if rng.IntN(2) == 0 {
				now = now.Add(400 * time.Millisecond)
			} else {
				now = now.Add(3500 * time.Millisecond)
			}
			exp.ResetSession()
			clear(ref.sessionObs)
			counts["reconnect"]++

			// Evaluate only current state of vehicle 1 (zero backlog replay).
			got, gErr := exp.Export(vehicles[1].cand, now)
			if gErr != nil {
				t.Fatalf("step %d reconnect export err: %v", step, gErr)
			}
			want := ref.evaluate(vehicles[1].cand, now)
			if got.Outcome != want {
				t.Fatalf("step %d reconnect outcome = %v, want %v", step, got.Outcome, want)
			}
			if got.Outcome == ShareEmit {
				ref.lastSent[1] = now
				ref.sessionObs[1] = vehicles[1].cand.GlobalPosObservedUnixNs
				counts["reconnect_emit"]++
				assertValidExportAndEcho(t, got)
			} else {
				counts["reconnect_suppressed"]++
			}

		case 1: // imported TAK contact (even reusing allowlisted sysid=1) MUST never export
			now = now.Add(200 * time.Millisecond)
			imp := ShareCandidate{
				EntityID:                "boxbotix.bbops.situational.cop.contact.lab-0123456789abcdef",
				SysID:                   1,
				Domain:                  uxsvocab.DomainQuadcopter,
				Title:                   "ALPHA-TAK",
				LinkTier:                uxsvocab.LinkTierSITLLocal,
				HasGlobalPos:            true,
				GlobalPosObservedUnixNs: now.UnixNano(),
				Latitude:                37.75,
				Longitude:               -122.45,
				Altitude:                10.0,
				ProvenanceNetwork:       "tak:lab",
			}
			got, _ := exp.Export(imp, now)
			want := ref.evaluate(imp, now)
			if got.Outcome != ShareSkipImported || want != ShareSkipImported {
				t.Fatalf("step %d imported outcome = (%v, %v), want ShareSkipImported", step, got.Outcome, want)
			}
			counts["imported"]++

		case 2: // simulate failed TCP write (Evaluate without Commit) must NOT advance rate limiter
			now = now.Add(1100 * time.Millisecond)
			v := vehicles[1]
			v.cand.HasGlobalPos = true
			v.cand.GlobalPosObservedUnixNs = now.UnixNano()
			v.cand.Latitude = 37.71 + float64(step)*1e-5
			v.cand.Longitude = -122.41
			v.cand.Altitude = 15.0
			got, gErr := exp.Evaluate(v.cand, now)
			if gErr != nil {
				t.Fatalf("step %d write-fail evaluate err: %v", step, gErr)
			}
			want := ref.evaluate(v.cand, now)
			if got.Outcome != want {
				t.Fatalf("step %d write-fail outcome = %v, want %v", step, got.Outcome, want)
			}
			if got.Outcome == ShareEmit {
				counts["write_fail_no_commit"]++
			}

		case 3: // advance clock aggressively to trigger bench (3s) and supervisory (10s) staleness
			if rng.IntN(2) == 0 {
				now = now.Add(3 * time.Second)
			} else {
				now = now.Add(10 * time.Second)
			}
			for _, id := range []uint8{1, 2} {
				got, gErr := exp.Export(vehicles[id].cand, now)
				if gErr != nil {
					t.Fatalf("step %d stale check sysid=%d err: %v", step, id, gErr)
				}
				want := ref.evaluate(vehicles[id].cand, now)
				if got.Outcome != want {
					t.Fatalf("step %d stale check sysid=%d outcome = %v, want %v", step, id, got.Outcome, want)
				}
				switch got.Outcome {
				case ShareSkipStale:
					if id == 1 {
						counts["stale_bench"]++
					} else {
						counts["stale_supervisory"]++
					}
				case ShareSkipNoGlobalPos:
					counts["no_global_pos"]++
				case ShareEmit:
					ref.lastSent[id] = now
					ref.sessionObs[id] = vehicles[id].cand.GlobalPosObservedUnixNs
					counts["emit"]++
					assertValidExportAndEcho(t, got)
				}
			}

		default: // normal telemetry update or poll on sysid 1, 2, or 3
			stepDt := time.Duration(100+rng.IntN(1400)) * time.Millisecond
			now = now.Add(stepDt)
			id := uint8(1 + rng.IntN(3))
			v := vehicles[id]
			if rng.IntN(3) != 0 {
				// Fresh fix update (or keep HasGlobalPos=false early on to hit no_global_pos).
				if step > 15 || id != 2 {
					v.cand.HasGlobalPos = true
					v.cand.GlobalPosObservedUnixNs = now.UnixNano()
					v.cand.Latitude = 37.70 + float64(step)*1e-5
					v.cand.Longitude = -122.40 - float64(id)*1e-3
					v.cand.Altitude = 30.0 + float64(id)
				}
			}
			got, gErr := exp.Export(v.cand, now)
			if gErr != nil {
				t.Fatalf("step %d sysid=%d err: %v", step, id, gErr)
			}
			want := ref.evaluate(v.cand, now)
			if got.Outcome != want {
				t.Fatalf("step %d sysid=%d outcome = %v, want %v", step, id, got.Outcome, want)
			}
			switch got.Outcome {
			case ShareEmit:
				if prev, ok := ref.lastSent[id]; ok && now.Sub(prev) < time.Second {
					t.Fatalf("step %d sysid=%d violated <= 1 Hz rate limit: dt=%v", step, id, now.Sub(prev))
				}
				ref.lastSent[id] = now
				ref.sessionObs[id] = v.cand.GlobalPosObservedUnixNs
				counts["emit"]++
				assertValidExportAndEcho(t, got)
			case ShareSkipUnlisted:
				counts["unlisted"]++
			case ShareSkipRateLimited:
				counts["rate_limited"]++
			case ShareSkipUnchanged:
				counts["unchanged"]++
			case ShareSkipNoGlobalPos:
				counts["no_global_pos"]++
			case ShareSkipStale:
				counts["stale_other"]++
			}
		}
	}

	// Prove every boundary class was reached and asserted.
	required := []string{
		"emit", "unlisted", "imported", "rate_limited", "unchanged",
		"stale_bench", "stale_supervisory", "reconnect", "reconnect_emit",
		"reconnect_suppressed", "write_fail_no_commit",
	}
	for _, k := range required {
		if counts[k] == 0 {
			t.Fatalf("reference-model history never reached boundary class %q (counts=%v)", k, counts)
		}
	}
}

func assertValidExportAndEcho(t *testing.T, dec ShareDecision) {
	t.Helper()
	wantUID := "bbops.boxbotix.bbops.uxs." + strconv.Itoa(int(dec.SysID))
	if dec.UID != wantUID {
		t.Fatalf("exported UID = %q, want %q", dec.UID, wantUID)
	}
	rawEv, err := NewStreamReader(bytes.NewReader(dec.Payload), DefaultMaxEventBytes).Next()
	if err != nil {
		t.Fatalf("exported CoT failed StreamReader: %v (payload=%q)", err, string(dec.Payload))
	}
	if rawEv.UID != wantUID || rawEv.PointCE != "9999999.0" || rawEv.PointLE != "9999999.0" {
		t.Fatalf("exported CoT fields mismatch: %+v", rawEv)
	}
	if _, outcome, err := ValidateRawEvent(rawEv); err != nil || outcome != ParseDropEcho {
		t.Fatalf("echo of exported CoT = (%v, %v), want ParseDropEcho", outcome, err)
	}
}

// spec: tak-interop / Opt-in allowlisted vehicle CoT sharing, deterministic origin UIDs, and split-horizon echo suppression
func FuzzEncodeVehicleCoT(f *testing.F) {
	f.Add(uint8(1), uxsvocab.DomainQuadcopter, "UXS-1", 37.7749, -122.4194, 50.0, 2.0, -1.5, 90.0, true, true, "")
	f.Add(uint8(2), uxsvocab.DomainRover, `<bad & "callsign">`, -45.5, 179.9, -10.0, 0.0, 0.0, 360.0, false, true, "")
	f.Add(uint8(3), uxsvocab.DomainSurfaceBoat, "\x00\x1f", 0.0, 0.0, 0.0, 1.0, 0.0, 0.0, true, false, "tak:alpha")

	obsNs := time.Date(2026, 12, 13, 18, 0, 0, 0, time.UTC).UnixNano()
	f.Fuzz(func(t *testing.T, sysid uint8, domain, title string, lat, lon, alt, vx, vy, hdg float64, hasLocal, hasHdg bool, provNet string) {
		cand := ShareCandidate{
			Org:                     "boxbotix",
			Platform:                "bbops",
			SysID:                   sysid,
			Domain:                  domain,
			Title:                   title,
			HasGlobalPos:            true,
			GlobalPosObservedUnixNs: obsNs,
			Latitude:                lat,
			Longitude:               lon,
			Altitude:                alt,
			HasLocalPos:             hasLocal,
			Vx:                      vx,
			Vy:                      vy,
			HasHeading:              hasHdg,
			HeadingDeg:              hdg,
			ProvenanceNetwork:       provNet,
		}
		uid, raw, err := EncodeVehicleCoT("boxbotix", "bbops", cand, 15*time.Second, DefaultMaxEventBytes)
		if strings.TrimSpace(provNet) != "" {
			if err == nil {
				t.Fatalf("exported candidate with ProvenanceNetwork=%q", provNet)
			}
			return
		}
		if err != nil {
			return
		}
		if len(raw) > DefaultMaxEventBytes {
			t.Fatalf("encoded payload %d exceeds %d", len(raw), DefaultMaxEventBytes)
		}
		if !strings.HasPrefix(uid, bbopsOriginUIDPrefix) {
			t.Fatalf("exported UID %q missing bbops. prefix", uid)
		}
		rawEv, parseErr := NewStreamReader(bytes.NewReader(raw), DefaultMaxEventBytes).Next()
		if parseErr != nil {
			t.Fatalf("encoded XML failed strict StreamReader: %v (xml=%q)", parseErr, string(raw))
		}
		if rawEv.UID != uid || rawEv.Version != "2.0" || rawEv.PointCE != "9999999.0" || rawEv.PointLE != "9999999.0" {
			t.Fatalf("round-trip attribute mismatch: %+v", rawEv)
		}
		if _, outcome, valErr := ValidateRawEvent(rawEv); valErr != nil || outcome != ParseDropEcho {
			t.Fatalf("echo suppression failed on encoded frame: outcome=%v err=%v", outcome, valErr)
		}
	})
}
