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
	"net/netip"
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

	// Boundary rejections that hold on every Go word width (32-bit and 64-bit).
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
		{name: "max_export_age MaxInt", cfg: SharingConfig{MaxExportAgeMs: math.MaxInt}},
		{name: "stale_sec negative", cfg: SharingConfig{StaleSec: -1}},
		{name: "stale_sec below MinTTL", cfg: SharingConfig{StaleSec: 4}},
		{name: "stale_sec above MaxTTL", cfg: SharingConfig{StaleSec: 86401}},
		{name: "stale_sec MaxInt", cfg: SharingConfig{StaleSec: math.MaxInt}},
	}
	var (
		wrapOverflowMs  int64 = 18446744074710
		wrapOverflowSec int64 = 18446744089
	)
	// Guard native-int 64-bit duration wrap checks by word width so 32-bit Go builds cleanly
	// while 64-bit hosts still exercise pre-multiplication int64 wrap rejection (including MaxInt ms).
	if strconv.IntSize >= 64 {
		invalidCases = append(invalidCases,
			struct {
				name string
				cfg  SharingConfig
			}{name: "min_interval int64 duration wrap", cfg: SharingConfig{MinIntervalMs: int(wrapOverflowMs)}},
			struct {
				name string
				cfg  SharingConfig
			}{name: "min_interval MaxInt", cfg: SharingConfig{MinIntervalMs: math.MaxInt}},
			struct {
				name string
				cfg  SharingConfig
			}{name: "max_export_age int64 duration wrap", cfg: SharingConfig{MaxExportAgeMs: int(wrapOverflowMs)}},
			struct {
				name string
				cfg  SharingConfig
			}{name: "stale_sec int64 duration wrap", cfg: SharingConfig{StaleSec: int(wrapOverflowSec)}},
		)
	}
	for _, tc := range invalidCases {
		if _, err := tc.cfg.Validate(); err == nil {
			t.Fatalf("%s: expected validation error, got nil", tc.name)
		}
	}

	pki := generateTestPKI(t, "tak.overflow.local")
	baseValid := Config{
		Enabled:    true,
		ServerSlug: "lab",
		Address:    "127.0.0.1:8089",
		ServerName: "tak.overflow.local",
		CAFile:     pki.caFile,
		CertFile:   pki.clientCert,
		KeyFile:    pki.clientKey,
	}

	// Native-int sibling duration overflow checks on 64-bit hosts.
	if strconv.IntSize >= 64 {
		wrapMs := int(wrapOverflowMs)
		wrapSec := int(wrapOverflowSec)
		siblingOverflows := []struct {
			name   string
			mutate func(*Config)
		}{
			{name: "flush_interval_ms wrap", mutate: func(c *Config) { c.FlushIntervalMs = wrapMs }},
			{name: "per_contact_interval_ms wrap", mutate: func(c *Config) { c.PerContactIntervalMs = wrapMs }},
			{name: "clock_skew_window_sec wrap", mutate: func(c *Config) { c.ClockSkewWindowSec = wrapSec }},
			{name: "skew_clamp_ttl_sec wrap", mutate: func(c *Config) { c.SkewClampTTLSec = wrapSec }},
			{name: "expiry_grace_sec wrap", mutate: func(c *Config) { c.ExpiryGraceSec = wrapSec }},
			{name: "reconnect_initial_ms wrap", mutate: func(c *Config) { c.ReconnectInitialMs = wrapMs }},
			{name: "reconnect_max_ms wrap", mutate: func(c *Config) { c.ReconnectMaxMs = wrapMs }},
			{name: "dial_timeout_ms wrap", mutate: func(c *Config) { c.DialTimeoutMs = wrapMs }},
		}
		for _, tc := range siblingOverflows {
			cfg := baseValid
			tc.mutate(&cfg)
			if _, err := cfg.Validate(); err == nil {
				t.Fatalf("sibling %s: expected overflow validation error, got nil", tc.name)
			}
		}
	}

	// Cross-width JSON token overflow checks: oversized 64-bit integer literals must fail
	// closed through LoadConfigFile + Validate on both 32-bit and 64-bit Go builds.
	dir := t.TempDir()
	jsonOverflows := []struct {
		name string
		raw  string
	}{
		{
			name: "sharing.min_interval_ms json overflow",
			raw: fmt.Sprintf(`{"enabled":true,"server_slug":"lab","address":"127.0.0.1:8089","server_name":"tak.overflow.local","ca_file":%q,"cert_file":%q,"key_file":%q,"sharing":{"enabled":true,"min_interval_ms":18446744074710}}`,
				pki.caFile, pki.clientCert, pki.clientKey),
		},
		{
			name: "sharing.max_export_age_ms json overflow",
			raw: fmt.Sprintf(`{"enabled":true,"server_slug":"lab","address":"127.0.0.1:8089","server_name":"tak.overflow.local","ca_file":%q,"cert_file":%q,"key_file":%q,"sharing":{"enabled":true,"max_export_age_ms":18446744074710}}`,
				pki.caFile, pki.clientCert, pki.clientKey),
		},
		{
			name: "sharing.stale_sec json overflow",
			raw: fmt.Sprintf(`{"enabled":true,"server_slug":"lab","address":"127.0.0.1:8089","server_name":"tak.overflow.local","ca_file":%q,"cert_file":%q,"key_file":%q,"sharing":{"enabled":true,"stale_sec":18446744089}}`,
				pki.caFile, pki.clientCert, pki.clientKey),
		},
		{
			name: "flush_interval_ms json overflow",
			raw: fmt.Sprintf(`{"enabled":true,"server_slug":"lab","address":"127.0.0.1:8089","server_name":"tak.overflow.local","ca_file":%q,"cert_file":%q,"key_file":%q,"flush_interval_ms":18446744074710}`,
				pki.caFile, pki.clientCert, pki.clientKey),
		},
		{
			name: "clock_skew_window_sec json overflow",
			raw: fmt.Sprintf(`{"enabled":true,"server_slug":"lab","address":"127.0.0.1:8089","server_name":"tak.overflow.local","ca_file":%q,"cert_file":%q,"key_file":%q,"clock_skew_window_sec":18446744089}`,
				pki.caFile, pki.clientCert, pki.clientKey),
		},
	}
	for i, tc := range jsonOverflows {
		ovPath := filepath.Join(dir, fmt.Sprintf("tak-overflow-%d.json", i))
		if err := os.WriteFile(ovPath, []byte(tc.raw), 0o600); err != nil {
			t.Fatal(err)
		}
		loadedCfg, loadErr := LoadConfigFile(ovPath)
		if loadErr == nil {
			if _, valErr := loadedCfg.Validate(); valErr == nil {
				t.Fatalf("%s: expected JSON decode or Validate rejection, got nil", tc.name)
			}
		}
	}

	// JSON file decoding: allow_sysids must decode as JSON number array (not base64 string).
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
func TestEncodeVehicleCoTDeterministicUIDDatumTrackAndPlatformCop(t *testing.T) {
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

	// 1. MAVLink-sourced snapshots carry MSL Altitude (not WGS-84 HAE) and body HeadingDeg.
	// Verify ShareCandidateFromSnapshot emits hae="9999999.0" (never MSL 45.00),
	// ce="9999999.0", le="9999999.0", and ground-track course from Vx/Vy (never body heading).
	for _, tc := range domains {
		snap, err := uxsvocab.NewVehicleSnapshot("boxbotix", "bbops", tc.sysid, tc.domain)
		if err != nil {
			t.Fatalf("NewVehicleSnapshot: %v", err)
		}
		snap.Title = fmt.Sprintf("UXS-%d <\"alpha&1\">", tc.sysid)
		snap.HasGlobalPos = true
		snap.GlobalPosObservedUnixNs = obs.UnixNano()
		snap.Latitude = 37.7749123
		snap.Longitude = -122.4194456
		snap.Altitude = 45.0 // MAVLink MSL — MUST NOT be emitted as CoT WGS-84 HAE
		snap.HasLocalPos = true
		snap.LocalPosObservedUnixNs = obs.UnixNano()
		snap.Vx = 3.0 // North m/s
		snap.Vy = 4.0 // East m/s -> speed 5.00 m/s, course atan2(4,3) = 53.13 deg
		snap.HasHeading = true
		snap.HeadingDeg = 180.0 // Body heading differs from ground-track course!

		cand := ShareCandidateFromSnapshot(*snap, 3*time.Second)
		uid, raw, err := EncodeVehicleCoT("boxbotix", "bbops", cand, obs, 3*time.Second, 15*time.Second, DefaultMaxEventBytes)
		if err != nil {
			t.Fatalf("%s EncodeVehicleCoT: %v", tc.domain, err)
		}
		if uid != tc.wantUID {
			t.Fatalf("%s uid = %q, want %q", tc.domain, uid, tc.wantUID)
		}
		if !bytes.HasSuffix(raw, []byte("\n")) {
			t.Fatalf("%s payload missing trailing newline: %q", tc.domain, string(raw))
		}

		rawEv, err := NewStreamReader(bytes.NewReader(raw), DefaultMaxEventBytes).Next()
		if err != nil {
			t.Fatalf("%s StreamReader.Next: %v", tc.domain, err)
		}
		if rawEv.Version != "2.0" || rawEv.UID != tc.wantUID || rawEv.Type != tc.wantType || rawEv.How != "m-g" {
			t.Fatalf("%s header mismatch: %+v", tc.domain, rawEv)
		}
		if rawEv.Time != "2026-12-13T15:30:45.250Z" || rawEv.Start != "2026-12-13T15:30:45.250Z" || rawEv.Stale != "2026-12-13T15:31:00.250Z" {
			t.Fatalf("%s timestamps = (time=%q start=%q stale=%q)", tc.domain, rawEv.Time, rawEv.Start, rawEv.Stale)
		}
		if rawEv.PointHAE != "9999999.0" || rawEv.PointCE != "9999999.0" || rawEv.PointLE != "9999999.0" {
			t.Fatalf("%s point hae/ce/le = (%q, %q, %q), want exact 9999999.0 unknown sentinels for MAVLink MSL source", tc.domain, rawEv.PointHAE, rawEv.PointCE, rawEv.PointLE)
		}
		if rawEv.PointLat != "37.7749123" || rawEv.PointLon != "-122.4194456" {
			t.Fatalf("%s point lat/lon = (%q, %q)", tc.domain, rawEv.PointLat, rawEv.PointLon)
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

	// 2. Explicit WGS-84 HAE emits formatted meters; non-finite HAE fails closed.
	haeCand := ShareCandidate{
		SysID:                   1,
		Domain:                  uxsvocab.DomainQuadcopter,
		Title:                   " \x00\x07 ",
		HasGlobalPos:            true,
		GlobalPosObservedUnixNs: obs.UnixNano(),
		Latitude:                10.0,
		Longitude:               20.0,
		HasHAE:                  true,
		HAEMeters:               42.75,
	}
	_, haeRaw, err := EncodeVehicleCoT("boxbotix", "bbops", haeCand, obs, 3*time.Second, 15*time.Second, DefaultMaxEventBytes)
	if err != nil {
		t.Fatalf("explicit HAE EncodeVehicleCoT: %v", err)
	}
	haeEv, err := NewStreamReader(bytes.NewReader(haeRaw), DefaultMaxEventBytes).Next()
	if err != nil {
		t.Fatalf("explicit HAE Next: %v", err)
	}
	if haeEv.PointHAE != "42.75" || haeEv.Callsign != "UXS-1" || haeEv.HasTrack {
		t.Fatalf("explicit HAE event = (hae=%q callsign=%q hasTrack=%v), want (42.75, UXS-1, false)", haeEv.PointHAE, haeEv.Callsign, haeEv.HasTrack)
	}

	// 3. Optional <track> cases: missing, stale, stationary, moving (heading != ground track).
	trackCases := []struct {
		name       string
		hasLocal   bool
		localObs   time.Time
		vx, vy     float64
		now        time.Time
		wantTrack  bool
		wantCourse string
		wantSpeed  string
	}{
		{
			name:      "missing velocity (heading-only global fix)",
			hasLocal:  false,
			localObs:  obs,
			vx:        3.0,
			vy:        4.0,
			now:       obs,
			wantTrack: false,
		},
		{
			name:      "stale velocity at exact maxAge boundary (3s)",
			hasLocal:  true,
			localObs:  obs.Add(-3 * time.Second),
			vx:        3.0,
			vy:        4.0,
			now:       obs,
			wantTrack: false,
		},
		{
			name:      "future velocity timestamp rejected",
			hasLocal:  true,
			localObs:  obs.Add(time.Millisecond),
			vx:        3.0,
			vy:        4.0,
			now:       obs,
			wantTrack: false,
		},
		{
			name:      "stationary velocity (0 m/s) omits undefined ground course",
			hasLocal:  true,
			localObs:  obs,
			vx:        0.0,
			vy:        0.0,
			now:       obs,
			wantTrack: false,
		},
		{
			name:      "near-zero drift below 0.05 m/s omits undefined ground course",
			hasLocal:  true,
			localObs:  obs,
			vx:        0.03,
			vy:        0.03,
			now:       obs,
			wantTrack: false,
		},
		{
			name:       "fresh moving southeast (Vx=-4, Vy=+3 => 143.13 deg, 5.00 m/s)",
			hasLocal:   true,
			localObs:   obs.Add(-2999 * time.Millisecond),
			vx:         -4.0,
			vy:         3.0,
			now:        obs,
			wantTrack:  true,
			wantCourse: "143.13",
			wantSpeed:  "5.00",
		},
		{
			name:       "fresh moving west (Vx=0, Vy=-2.5 => 270.00 deg, 2.50 m/s)",
			hasLocal:   true,
			localObs:   obs,
			vx:         0.0,
			vy:         -2.5,
			now:        obs,
			wantTrack:  true,
			wantCourse: "270.00",
			wantSpeed:  "2.50",
		},
	}
	for _, tc := range trackCases {
		cand := ShareCandidate{
			SysID:                   1,
			Domain:                  uxsvocab.DomainQuadcopter,
			Title:                   "UXS-1",
			HasGlobalPos:            true,
			GlobalPosObservedUnixNs: obs.UnixNano(),
			Latitude:                37.77,
			Longitude:               -122.41,
			HasLocalPos:             tc.hasLocal,
			LocalPosObservedUnixNs:  tc.localObs.UnixNano(),
			Vx:                      tc.vx,
			Vy:                      tc.vy,
		}
		_, raw, encErr := EncodeVehicleCoT("boxbotix", "bbops", cand, tc.now, 3*time.Second, 15*time.Second, DefaultMaxEventBytes)
		if encErr != nil {
			t.Fatalf("track case %q EncodeVehicleCoT: %v", tc.name, encErr)
		}
		ev, parseErr := NewStreamReader(bytes.NewReader(raw), DefaultMaxEventBytes).Next()
		if parseErr != nil {
			t.Fatalf("track case %q Next: %v", tc.name, parseErr)
		}
		if ev.HasTrack != tc.wantTrack {
			t.Fatalf("track case %q HasTrack = %v, want %v (xml=%s)", tc.name, ev.HasTrack, tc.wantTrack, string(raw))
		}
		if tc.wantTrack && (ev.Course != tc.wantCourse || ev.Speed != tc.wantSpeed) {
			t.Fatalf("track case %q course/speed = (%q, %q), want (%q, %q)", tc.name, ev.Course, ev.Speed, tc.wantCourse, tc.wantSpeed)
		}
	}

	// 4. Local platform named "cop" (acme.cop.robotics.uxs.vehicle.1) MUST export cleanly,
	// while external COP contacts and provenance-tagged entities MUST be refused.
	copCfg, err := (SharingConfig{Enabled: true, AllowSysIDs: []int{1}}).Validate()
	if err != nil {
		t.Fatal(err)
	}
	copExp, err := NewExporter("acme", "cop", copCfg, DefaultMaxEventBytes)
	if err != nil {
		t.Fatal(err)
	}
	localCopCand := ShareCandidate{
		EntityID:                "acme.cop.robotics.uxs.vehicle.1",
		Org:                     "acme",
		Platform:                "cop",
		SysID:                   1,
		Domain:                  uxsvocab.DomainQuadcopter,
		Title:                   "UXS-1",
		LinkTier:                uxsvocab.LinkTierDirectBench,
		HasGlobalPos:            true,
		GlobalPosObservedUnixNs: obs.UnixNano(),
		Latitude:                37.77,
		Longitude:               -122.41,
	}
	if d, eErr := copExp.Export(localCopCand, obs); eErr != nil || d.Outcome != ShareEmit || d.UID != "bbops.acme.cop.uxs.1" {
		t.Fatalf("platform=cop local vehicle = (%+v, %v), want ShareEmit uid=bbops.acme.cop.uxs.1", d, eErr)
	}
	epSnap, err := uxsvocab.NewVehicleSnapshotForEndpoint("acme", "cop", netip.MustParseAddrPort("127.0.0.1:14561"), 1, uxsvocab.DomainQuadcopter)
	if err != nil {
		t.Fatalf("NewVehicleSnapshotForEndpoint: %v", err)
	}
	epSnap.HasGlobalPos = true
	epSnap.GlobalPosObservedUnixNs = obs.UnixNano()
	epSnap.Latitude = 37.77
	epSnap.Longitude = -122.41
	epCand := ShareCandidateFromSnapshot(*epSnap, 3*time.Second)
	if _, _, encErr := EncodeVehicleCoT("acme", "cop", epCand, obs, 3*time.Second, 15*time.Second, DefaultMaxEventBytes); encErr != nil {
		t.Fatalf("endpoint-keyed vehicle snapshot EncodeVehicleCoT failed: %v", encErr)
	}
	mismatchedEpCand := epCand
	mismatchedEpCand.EntityID = "acme.cop.robotics.uxs.vehicle.v4-127-0-0-1-p14561-s2"
	if _, _, encErr := EncodeVehicleCoT("acme", "cop", mismatchedEpCand, obs, 3*time.Second, 15*time.Second, DefaultMaxEventBytes); encErr == nil {
		t.Fatal("mismatched sysid endpoint-keyed candidate succeeded, want error")
	}
	extCopCand := localCopCand
	extCopCand.EntityID = "acme.cop.situational.cop.contact.lab-0123456789abcdef"
	if d, _ := copExp.Evaluate(extCopCand, obs.Add(2*time.Second)); d.Outcome != ShareSkipImported {
		t.Fatalf("external cop contact outcome = %v, want ShareSkipImported", d.Outcome)
	}
	provCand := localCopCand
	provCand.ProvenanceNetwork = "tak:lab"
	if d, _ := copExp.Evaluate(provCand, obs.Add(2*time.Second)); d.Outcome != ShareSkipImported {
		t.Fatalf("provenance-tagged candidate outcome = %v, want ShareSkipImported", d.Outcome)
	}

	// 5. Invalid / prohibited candidates fail closed.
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
			name: "explicit HAE Inf",
			cand: ShareCandidate{SysID: 1, Domain: uxsvocab.DomainQuadcopter, HasGlobalPos: true, GlobalPosObservedUnixNs: obs.UnixNano(), HasHAE: true, HAEMeters: math.Inf(1)},
		},
	}
	for _, bc := range badCands {
		if _, _, err := EncodeVehicleCoT("boxbotix", "bbops", bc.cand, obs, 3*time.Second, 15*time.Second, DefaultMaxEventBytes); err == nil {
			t.Fatalf("%s: expected error, got nil", bc.name)
		}
	}

	// Oversized payload rejected with ErrEventTooLarge.
	bigCand := haeCand
	bigCand.Title = strings.Repeat("X", DefaultMaxEventBytes)
	if _, _, err := EncodeVehicleCoT("boxbotix", "bbops", bigCand, obs, 3*time.Second, 15*time.Second, DefaultMaxEventBytes); !errors.Is(err, ErrEventTooLarge) {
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

// spec: tak-interop / Opt-in allowlisted vehicle CoT sharing, deterministic origin UIDs, and split-horizon echo suppression
func TestExporterHandDerivedWireHistory(t *testing.T) {
	// Hand-derived expected wire history for org="acme", platform="cop", allow_sysids=[1, 2].
	cfg, err := (SharingConfig{
		Enabled:       true,
		AllowSysIDs:   []int{1, 2},
		MinIntervalMs: 1000,
		StaleSec:      15,
	}).Validate()
	if err != nil {
		t.Fatal(err)
	}
	exp, err := NewExporter("acme", "cop", cfg, DefaultMaxEventBytes)
	if err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 13, 17, 0, 0, 0, time.UTC)
	mk := func(sysid uint8, obs time.Time, lat float64) ShareCandidate {
		return ShareCandidate{
			EntityID:                fmt.Sprintf("acme.cop.robotics.uxs.vehicle.%d", sysid),
			Org:                     "acme",
			Platform:                "cop",
			SysID:                   sysid,
			Domain:                  uxsvocab.DomainQuadcopter,
			Title:                   fmt.Sprintf("UXS-%d", sysid),
			LinkTier:                uxsvocab.LinkTierDirectBench,
			HasGlobalPos:            true,
			GlobalPosObservedUnixNs: obs.UnixNano(),
			Latitude:                lat,
			Longitude:               -122.40,
		}
	}

	type wireEmit struct {
		label    string
		uid      string
		lat      string
		hae      string
		hasTrack bool
		course   string
		speed    string
	}
	var gotWire []wireEmit
	recordEmit := func(label string, d ShareDecision, completedAt time.Time) {
		exp.Commit(d, completedAt)
		ev, pErr := NewStreamReader(bytes.NewReader(d.Payload), DefaultMaxEventBytes).Next()
		if pErr != nil {
			t.Fatalf("%s parse emitted XML: %v", label, pErr)
		}
		if _, outcome, vErr := ValidateRawEvent(ev); vErr != nil || outcome != ParseDropEcho {
			t.Fatalf("%s echo check = (%v, %v), want ParseDropEcho", label, outcome, vErr)
		}
		gotWire = append(gotWire, wireEmit{
			label:    label,
			uid:      ev.UID,
			lat:      ev.PointLat,
			hae:      ev.PointHAE,
			hasTrack: ev.HasTrack,
			course:   ev.Course,
			speed:    ev.Speed,
		})
	}

	// 1. t=0s: Vehicle 1 fresh moving fix on platform="cop"; write takes 2s (completes t=2.0s).
	c1 := mk(1, t0, 37.70)
	c1.HasLocalPos = true
	c1.LocalPosObservedUnixNs = t0.UnixNano()
	c1.Vx = 3.0
	c1.Vy = 4.0
	if d, err := exp.Evaluate(c1, t0); err != nil || d.Outcome != ShareEmit {
		t.Fatalf("step 1 = (%v, %v), want ShareEmit", d.Outcome, err)
	} else {
		recordEmit("step1-v1-delayed", d, t0.Add(2*time.Second))
	}

	// 2. t=2.0s: Vehicle 2 had a fix at t=-2.0s (now 4.0s old >= 3s after v1's 2s write) -> suppressed!
	c2 := mk(2, t0.Add(-2*time.Second), 37.71)
	if d, err := exp.Evaluate(c2, t0.Add(2*time.Second)); err != nil || d.Outcome != ShareSkipStale {
		t.Fatalf("step 2 = (%v, %v), want ShareSkipStale", d.Outcome, err)
	}

	// 3. t=2.25s: Vehicle 1 new fix only 250ms after delayed write completion -> suppressed!
	c1b := mk(1, t0.Add(2250*time.Millisecond), 37.72)
	if d, err := exp.Evaluate(c1b, t0.Add(2250*time.Millisecond)); err != nil || d.Outcome != ShareSkipRateLimited {
		t.Fatalf("step 3 = (%v, %v), want ShareSkipRateLimited", d.Outcome, err)
	}

	// 4. t=3.0s: Vehicle 1 eligible (1000ms after t=2.0s completion), socket write FAILS (no Commit).
	c1c := mk(1, t0.Add(3*time.Second), 37.73)
	if d, err := exp.Evaluate(c1c, t0.Add(3*time.Second)); err != nil || d.Outcome != ShareEmit {
		t.Fatalf("step 4 (failed write) = (%v, %v), want ShareEmit", d.Outcome, err)
	}

	// 5. t=3.01s: Immediate retry after failed write MUST succeed (rate limit was not advanced).
	if d, err := exp.Evaluate(c1c, t0.Add(3010*time.Millisecond)); err != nil || d.Outcome != ShareEmit {
		t.Fatalf("step 5 (immediate retry) = (%v, %v), want ShareEmit", d.Outcome, err)
	} else {
		recordEmit("step5-v1-retry", d, t0.Add(3010*time.Millisecond))
	}

	// 6. t=3.5s: External COP contact + provenance-tagged contact -> both refused.
	extContact := mk(1, t0.Add(3500*time.Millisecond), 37.74)
	extContact.EntityID = "acme.cop.situational.cop.contact.lab-0123456789abcdef"
	if d, _ := exp.Evaluate(extContact, t0.Add(3500*time.Millisecond)); d.Outcome != ShareSkipImported {
		t.Fatalf("step 6a ext contact = %v, want ShareSkipImported", d.Outcome)
	}
	provContact := mk(1, t0.Add(3500*time.Millisecond), 37.74)
	provContact.ProvenanceNetwork = "tak:lab"
	if d, _ := exp.Evaluate(provContact, t0.Add(3500*time.Millisecond)); d.Outcome != ShareSkipImported {
		t.Fatalf("step 6b prov contact = %v, want ShareSkipImported", d.Outcome)
	}

	// 7. Disconnect across 10 position updates, reconnect at t=5.0s -> ONLY latest update (#10) emitted,
	// with stale LOCAL_POSITION_NED from t=0s omitted (no <track>).
	exp.ResetSession()
	c1Reconnect := mk(1, t0.Add(4900*time.Millisecond), 37.80)
	c1Reconnect.HasLocalPos = true
	c1Reconnect.LocalPosObservedUnixNs = t0.UnixNano() // 5s old >= 3s -> stale velocity
	c1Reconnect.Vx = 3.0
	c1Reconnect.Vy = 4.0
	if d, err := exp.Evaluate(c1Reconnect, t0.Add(5*time.Second)); err != nil || d.Outcome != ShareEmit {
		t.Fatalf("step 7 (reconnect current-only) = (%v, %v), want ShareEmit", d.Outcome, err)
	} else {
		recordEmit("step7-v1-reconnect-stale-vel", d, t0.Add(5*time.Second))
	}

	wantWire := []wireEmit{
		{label: "step1-v1-delayed", uid: "bbops.acme.cop.uxs.1", lat: "37.7000000", hae: "9999999.0", hasTrack: true, course: "53.13", speed: "5.00"},
		{label: "step5-v1-retry", uid: "bbops.acme.cop.uxs.1", lat: "37.7300000", hae: "9999999.0", hasTrack: false},
		{label: "step7-v1-reconnect-stale-vel", uid: "bbops.acme.cop.uxs.1", lat: "37.8000000", hae: "9999999.0", hasTrack: false},
	}
	if !slices.Equal(gotWire, wantWire) {
		t.Fatalf("wire history mismatch:\n got: %+v\nwant: %+v", gotWire, wantWire)
	}
}

type wireWriteLogEntry struct {
	session     int
	sysid       uint8
	obsNs       int64
	domain      string
	callsign    string
	completedAt time.Time
}

// specShouldEmitFromWriteLog is an independent specification oracle computed
// strictly from the external successful-write log, session boundaries, and
// requirement invariants — without mirroring Exporter's internal maps or filter
// order.
func specShouldEmitFromWriteLog(
	org, platform string,
	allow map[uint8]bool,
	minInterval time.Duration,
	session int,
	writes []wireWriteLogEntry,
	cand ShareCandidate,
	evalNow time.Time,
) (wantEmit bool, wantTrack bool) {
	if strings.TrimSpace(cand.ProvenanceNetwork) != "" {
		return false, false
	}
	expectedEntityID := fmt.Sprintf("%s.%s.robotics.uxs.vehicle.%d", org, platform, cand.SysID)
	if cand.EntityID != "" && cand.EntityID != expectedEntityID {
		return false, false
	}
	if !allow[cand.SysID] {
		return false, false
	}
	if !cand.HasGlobalPos || cand.GlobalPosObservedUnixNs <= 0 {
		return false, false
	}
	maxAge := 3 * time.Second
	if cand.LinkTier == uxsvocab.LinkTierMeshSupervisory {
		maxAge = 10 * time.Second
	}
	age := evalNow.Sub(time.Unix(0, cand.GlobalPosObservedUnixNs).UTC())
	if age < 0 || age >= maxAge {
		return false, false
	}
	// Scan the external successful-write log for rate limit (by completion time) and session dedup.
	callsign := sanitizeCallsign(cand.Title, cand.SysID)
	for _, w := range writes {
		if w.sysid != cand.SysID {
			continue
		}
		if evalNow.Sub(w.completedAt) < minInterval {
			return false, false
		}
		if w.session == session && w.obsNs == cand.GlobalPosObservedUnixNs && w.domain == cand.Domain && w.callsign == callsign {
			return false, false
		}
	}
	hasTrack := false
	if cand.HasLocalPos && cand.LocalPosObservedUnixNs > 0 {
		velAge := evalNow.Sub(time.Unix(0, cand.LocalPosObservedUnixNs).UTC())
		if velAge >= 0 && velAge < maxAge && math.Hypot(cand.Vx, cand.Vy) > 0.05 {
			hasTrack = true
		}
	}
	return true, hasTrack
}

// spec: tak-interop / Opt-in allowlisted vehicle CoT sharing, deterministic origin UIDs, and split-horizon echo suppression
func TestExporterReferenceModelHistory(t *testing.T) {
	// Exercise canonical platform="cop" across the entire 600-step history.
	const (
		org      = "acme"
		platform = "cop"
	)
	cfg, err := (SharingConfig{
		Enabled:       true,
		AllowSysIDs:   []int{1, 2},
		MinIntervalMs: 1000,
		StaleSec:      15,
	}).Validate()
	if err != nil {
		t.Fatal(err)
	}
	exp, err := NewExporter(org, platform, cfg, DefaultMaxEventBytes)
	if err != nil {
		t.Fatal(err)
	}

	allow := map[uint8]bool{1: true, 2: true}
	var writeLog []wireWriteLogEntry
	session := 1

	rng := rand.New(rand.NewPCG(20261213, 2202))
	now := time.Date(2026, 12, 13, 17, 0, 0, 0, time.UTC)

	vehicles := map[uint8]*ShareCandidate{
		1: {EntityID: "acme.cop.robotics.uxs.vehicle.1", Org: org, Platform: platform, SysID: 1, Domain: uxsvocab.DomainQuadcopter, Title: "UXS-1", LinkTier: uxsvocab.LinkTierDirectBench},
		2: {EntityID: "acme.cop.robotics.uxs.vehicle.2", Org: org, Platform: platform, SysID: 2, Domain: uxsvocab.DomainSurfaceBoat, Title: "UXS-2", LinkTier: uxsvocab.LinkTierMeshSupervisory},
		3: {EntityID: "acme.cop.robotics.uxs.vehicle.3", Org: org, Platform: platform, SysID: 3, Domain: uxsvocab.DomainRover, Title: "UXS-3", LinkTier: uxsvocab.LinkTierSITLLocal},
	}

	counts := map[string]int{}
	verifyStep := func(step int, cand ShareCandidate, evalNow time.Time, writeDelay time.Duration, failWrite bool) ShareDecision {
		got, gErr := exp.Evaluate(cand, evalNow)
		if gErr != nil {
			t.Fatalf("step %d evaluate err: %v", step, gErr)
		}
		wantEmit, wantTrack := specShouldEmitFromWriteLog(org, platform, allow, time.Second, session, writeLog, cand, evalNow)
		gotEmit := got.Outcome == ShareEmit
		if gotEmit != wantEmit {
			t.Fatalf("step %d sysid=%d entity=%q emit=%v (outcome=%v), want emit=%v at evalNow=%v", step, cand.SysID, cand.EntityID, gotEmit, got.Outcome, wantEmit, evalNow)
		}
		if gotEmit {
			assertValidExportAndEcho(t, org, platform, got, wantTrack)
			if !failWrite {
				completedAt := evalNow.Add(writeDelay)
				exp.Commit(got, completedAt)
				writeLog = append(writeLog, wireWriteLogEntry{
					session:     session,
					sysid:       cand.SysID,
					obsNs:       cand.GlobalPosObservedUnixNs,
					domain:      cand.Domain,
					callsign:    got.Callsign,
					completedAt: completedAt,
				})
				if wantTrack {
					counts["track_present"]++
				} else {
					counts["track_omitted"]++
				}
			}
		}
		return got
	}

	const steps = 600
	for step := 0; step < steps; step++ {
		switch rng.IntN(10) {
		case 0: // delayed write (2s) followed by too-early poll (+250ms) and on-time poll (+1000ms)
			now = now.Add(1500 * time.Millisecond)
			v := vehicles[1]
			v.HasGlobalPos = true
			v.GlobalPosObservedUnixNs = now.UnixNano()
			v.Latitude = 37.70 + float64(step)*1e-4
			v.Longitude = -122.40
			v.HasLocalPos = true
			v.LocalPosObservedUnixNs = now.UnixNano()
			v.Vx = 3.0
			v.Vy = 4.0

			d1 := verifyStep(step, *v, now, 2*time.Second, false)
			if d1.Outcome == ShareEmit {
				now = now.Add(2 * time.Second) // write completed here
				// Poll 250ms after write completion MUST be rate-limited.
				now = now.Add(250 * time.Millisecond)
				v.GlobalPosObservedUnixNs = now.UnixNano()
				dEarly := verifyStep(step, *v, now, 0, false)
				if dEarly.Outcome != ShareSkipRateLimited {
					t.Fatalf("step %d post-delayed-write +250ms = %v, want ShareSkipRateLimited", step, dEarly.Outcome)
				}
				counts["delayed_write_rate_limit"]++
			}

		case 1: // failed write followed by IMMEDIATE retry (+10ms) MUST emit
			now = now.Add(1200 * time.Millisecond)
			v := vehicles[1]
			v.HasGlobalPos = true
			v.GlobalPosObservedUnixNs = now.UnixNano()
			v.Latitude = 37.71 + float64(step)*1e-5
			v.Longitude = -122.41
			v.HasLocalPos = false // missing velocity -> no <track>

			dFail := verifyStep(step, *v, now, 0, true)
			if dFail.Outcome == ShareEmit {
				now = now.Add(10 * time.Millisecond)
				dRetry := verifyStep(step, *v, now, 0, false)
				if dRetry.Outcome != ShareEmit {
					t.Fatalf("step %d immediate retry after failed write = %v, want ShareEmit", step, dRetry.Outcome)
				}
				counts["failed_write_immediate_retry"]++
			}

		case 2: // disconnect across 5-10 rapid position updates, then reconnect -> current state only
			for u := 0; u < 5+rng.IntN(6); u++ {
				now = now.Add(150 * time.Millisecond)
				v := vehicles[1]
				v.HasGlobalPos = true
				v.GlobalPosObservedUnixNs = now.UnixNano()
				v.Latitude = 37.72 + float64(step)*1e-4 + float64(u)*1e-5
				v.Longitude = -122.42
				v.HasLocalPos = true
				v.LocalPosObservedUnixNs = now.UnixNano()
				v.Vx = 0.0
				v.Vy = 0.0 // stationary -> no <track>
			}
			if rng.IntN(2) == 0 {
				now = now.Add(400 * time.Millisecond)
			} else {
				now = now.Add(3500 * time.Millisecond)
			}
			exp.ResetSession()
			session++
			dRec := verifyStep(step, *vehicles[1], now, 0, false)
			if dRec.Outcome == ShareEmit {
				counts["reconnect_emit"]++
			} else {
				counts["reconnect_suppressed"]++
			}

		case 3: // external COP contact and provenance-tagged contact -> always refused
			now = now.Add(200 * time.Millisecond)
			ext := ShareCandidate{
				EntityID:                "acme.cop.situational.cop.contact.lab-0123456789abcdef",
				SysID:                   1,
				Domain:                  uxsvocab.DomainQuadcopter,
				Title:                   "EXT-COP",
				LinkTier:                uxsvocab.LinkTierSITLLocal,
				HasGlobalPos:            true,
				GlobalPosObservedUnixNs: now.UnixNano(),
				Latitude:                37.75,
				Longitude:               -122.45,
			}
			if d := verifyStep(step, ext, now, 0, false); d.Outcome != ShareSkipImported {
				t.Fatalf("step %d external cop contact = %v, want ShareSkipImported", step, d.Outcome)
			}
			counts["external_cop_refused"]++

			prov := *vehicles[1]
			prov.HasGlobalPos = true
			prov.GlobalPosObservedUnixNs = now.UnixNano()
			prov.ProvenanceNetwork = "tak:lab"
			if d := verifyStep(step, prov, now, 0, false); d.Outcome != ShareSkipImported {
				t.Fatalf("step %d provenance contact = %v, want ShareSkipImported", step, d.Outcome)
			}
			counts["provenance_refused"]++

		case 4: // stale bench (3s) and supervisory (10s) expiry transitions
			if rng.IntN(2) == 0 {
				now = now.Add(3 * time.Second)
			} else {
				now = now.Add(10 * time.Second)
			}
			for _, id := range []uint8{1, 2} {
				d := verifyStep(step, *vehicles[id], now, 0, false)
				switch d.Outcome {
				case ShareSkipStale:
					if id == 1 {
						counts["stale_bench"]++
					} else {
						counts["stale_supervisory"]++
					}
				case ShareSkipNoGlobalPos:
					counts["no_global_pos"]++
				}
			}

		default: // normal updates across vehicles 1 (bench), 2 (supervisory), 3 (unlisted)
			now = now.Add(time.Duration(100+rng.IntN(1400)) * time.Millisecond)
			id := uint8(1 + rng.IntN(3))
			v := vehicles[id]
			if rng.IntN(3) != 0 && (step > 15 || id != 2) {
				v.HasGlobalPos = true
				v.GlobalPosObservedUnixNs = now.UnixNano()
				v.Latitude = 37.70 + float64(step)*1e-5
				v.Longitude = -122.40 - float64(id)*1e-3
				switch rng.IntN(3) {
				case 0: // fresh moving velocity
					v.HasLocalPos = true
					v.LocalPosObservedUnixNs = now.UnixNano()
					v.Vx = 2.0
					v.Vy = -1.5
				case 1: // stale velocity (4s old) while global pos is fresh
					v.HasLocalPos = true
					v.LocalPosObservedUnixNs = now.Add(-4 * time.Second).UnixNano()
					v.Vx = 2.0
					v.Vy = 2.0
				case 2: // stationary velocity
					v.HasLocalPos = true
					v.LocalPosObservedUnixNs = now.UnixNano()
					v.Vx = 0
					v.Vy = 0
				}
			}
			d := verifyStep(step, *v, now, 0, false)
			switch d.Outcome {
			case ShareEmit:
				counts["platform_cop_emit"]++
			case ShareSkipUnlisted:
				counts["unlisted"]++
			case ShareSkipRateLimited:
				counts["rate_limited"]++
			case ShareSkipUnchanged:
				counts["unchanged"]++
			case ShareSkipNoGlobalPos:
				counts["no_global_pos"]++
			}
		}
	}

	required := []string{
		"platform_cop_emit", "unlisted", "external_cop_refused", "provenance_refused",
		"delayed_write_rate_limit", "failed_write_immediate_retry",
		"stale_bench", "stale_supervisory", "reconnect_emit", "reconnect_suppressed",
		"track_present", "track_omitted",
	}
	for _, k := range required {
		if counts[k] == 0 {
			t.Fatalf("reference-model history never reached boundary class %q (counts=%v)", k, counts)
		}
	}
}

func assertValidExportAndEcho(t *testing.T, org, platform string, dec ShareDecision, wantTrack bool) {
	t.Helper()
	wantUID := fmt.Sprintf("bbops.%s.%s.uxs.%d", org, platform, dec.SysID)
	if dec.UID != wantUID {
		t.Fatalf("exported UID = %q, want %q", dec.UID, wantUID)
	}
	rawEv, err := NewStreamReader(bytes.NewReader(dec.Payload), DefaultMaxEventBytes).Next()
	if err != nil {
		t.Fatalf("exported CoT failed StreamReader: %v (payload=%q)", err, string(dec.Payload))
	}
	if rawEv.UID != wantUID || rawEv.PointHAE != "9999999.0" || rawEv.PointCE != "9999999.0" || rawEv.PointLE != "9999999.0" {
		t.Fatalf("exported CoT fields mismatch: %+v", rawEv)
	}
	if rawEv.HasTrack != wantTrack {
		t.Fatalf("exported CoT HasTrack = %v, want %v (payload=%q)", rawEv.HasTrack, wantTrack, string(dec.Payload))
	}
	if _, outcome, err := ValidateRawEvent(rawEv); err != nil || outcome != ParseDropEcho {
		t.Fatalf("echo of exported CoT = (%v, %v), want ParseDropEcho", outcome, err)
	}
}

// spec: tak-interop / Opt-in allowlisted vehicle CoT sharing, deterministic origin UIDs, and split-horizon echo suppression
func FuzzEncodeVehicleCoT(f *testing.F) {
	f.Add(uint8(1), uxsvocab.DomainQuadcopter, "UXS-1", 37.7749, -122.4194, false, 50.0, 2.0, -1.5, true, int64(0), "")
	f.Add(uint8(2), uxsvocab.DomainRover, `<bad & "callsign">`, -45.5, 179.9, true, -10.0, 0.0, 0.0, true, int64(5000), "")
	f.Add(uint8(3), uxsvocab.DomainSurfaceBoat, "\x00\x1f", 0.0, 0.0, false, 0.0, 1.0, 0.0, false, int64(0), "tak:alpha")

	now := time.Date(2026, 12, 13, 18, 0, 0, 0, time.UTC)
	obsNs := now.UnixNano()
	f.Fuzz(func(t *testing.T, sysid uint8, domain, title string, lat, lon float64, hasHAE bool, hae, vx, vy float64, hasLocal bool, velAgeMs int64, provNet string) {
		velObs := now.Add(-time.Duration(velAgeMs%10000) * time.Millisecond)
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
			HasHAE:                  hasHAE,
			HAEMeters:               hae,
			HasLocalPos:             hasLocal,
			LocalPosObservedUnixNs:  velObs.UnixNano(),
			Vx:                      vx,
			Vy:                      vy,
			ProvenanceNetwork:       provNet,
		}
		uid, raw, err := EncodeVehicleCoT("boxbotix", "bbops", cand, now, 3*time.Second, 15*time.Second, DefaultMaxEventBytes)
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
		if !hasHAE && rawEv.PointHAE != "9999999.0" {
			t.Fatalf("HasHAE=false emitted hae=%q, want 9999999.0", rawEv.PointHAE)
		}
		if _, outcome, valErr := ValidateRawEvent(rawEv); valErr != nil || outcome != ParseDropEcho {
			t.Fatalf("echo suppression failed on encoded frame: outcome=%v err=%v", outcome, valErr)
		}
		_ = strconv.Itoa(int(sysid))
	})
}
