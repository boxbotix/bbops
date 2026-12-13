// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package tak

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/boxbotix/bbops/internal/copvocab"
)

// spec: tak-interop / Bounded CoT XML element framing, SKG write governance, and revision-fenced MutationClient.Delete eviction
func TestStreamReaderElementBoundariesCommentsWhitespaceAndCaps(t *testing.T) {
	stream := strings.Join([]string{
		`<?xml version="1.0" encoding="UTF-8"?>`,
		`<event version="2.0" uid="resp.1" type="a-f-G-U-C" time="2026-12-13T12:00:00Z" start="2026-12-13T12:00:00Z" stale="2026-12-13T12:05:00Z" how="m-g">`,
		`<!-- </event> trick comment inside event -->`,
		`<point lat="37.7749" lon="-122.4194" hae="9999998.0" ce="9999999.0" le="10000000.0"/>`,
		`<detail><contact callsign="ALPHA-1"/><track course="45.5" speed="3.2"/></detail>`,
		`</event >`,
		"\n  \t",
		`<?xml version="1.0" encoding="UTF-8"?>`,
		`<event version="2.0" uid="marker.2" type="b-m-p-s-m" time="2026-12-13T12:00:01Z" stale="2026-12-13T12:05:01Z">`,
		`<point lat="37.7750" lon="-122.4190" hae="9999999.0" ce="10000000.0" le="9999998.0"/>`,
		`<detail><contact callsign="LZ-NORTH"/></detail>`,
		`</event>`,
	}, "")

	sr := NewStreamReader(strings.NewReader(stream), DefaultMaxEventBytes)

	raw1, err := sr.Next()
	if err != nil {
		t.Fatalf("Next(1) unexpected error: %v", err)
	}
	ev1, outcome1, err := ValidateRawEvent(raw1)
	if err != nil || outcome1 != ParseOK {
		t.Fatalf("ValidateRawEvent(1) = (%+v, %v, %v), want ParseOK", ev1, outcome1, err)
	}
	if ev1.UID != "resp.1" || ev1.ContactType != copvocab.ContactTypeResponder || ev1.Callsign != "ALPHA-1" {
		t.Fatalf("unexpected ev1 identity: %+v", ev1)
	}
	if ev1.Altitude == nil || *ev1.Altitude != 9999998.0 {
		t.Fatalf("ev1.Altitude = %v, want 9999998.0", ev1.Altitude)
	}
	if ev1.CE != nil {
		t.Fatalf("ev1.CE = %v, want nil for 9999999.0 sentinel", *ev1.CE)
	}
	if ev1.LE == nil || *ev1.LE != 10000000.0 {
		t.Fatalf("ev1.LE = %v, want 10000000.0", ev1.LE)
	}
	if ev1.CourseDeg == nil || *ev1.CourseDeg != 45.5 || ev1.SpeedMps == nil || *ev1.SpeedMps != 3.2 {
		t.Fatalf("unexpected ev1 track: course=%v speed=%v", ev1.CourseDeg, ev1.SpeedMps)
	}

	raw2, err := sr.Next()
	if err != nil {
		t.Fatalf("Next(2) unexpected error: %v", err)
	}
	ev2, outcome2, err := ValidateRawEvent(raw2)
	if err != nil || outcome2 != ParseOK {
		t.Fatalf("ValidateRawEvent(2) = (%+v, %v, %v), want ParseOK", ev2, outcome2, err)
	}
	if ev2.UID != "marker.2" || ev2.ContactType != copvocab.ContactTypeMarker || ev2.Callsign != "LZ-NORTH" {
		t.Fatalf("unexpected ev2 identity: %+v", ev2)
	}
	if ev2.Altitude != nil {
		t.Fatalf("ev2.Altitude = %v, want nil for 9999999.0 sentinel", *ev2.Altitude)
	}
	if ev2.CE == nil || *ev2.CE != 10000000.0 {
		t.Fatalf("ev2.CE = %v, want 10000000.0", ev2.CE)
	}
	if ev2.LE == nil || *ev2.LE != 9999998.0 {
		t.Fatalf("ev2.LE = %v, want 9999998.0", ev2.LE)
	}

	if _, err := sr.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("Next(3) err = %v, want io.EOF", err)
	}
}

// spec: tak-interop / Bounded CoT XML element framing, SKG write governance, and revision-fenced MutationClient.Delete eviction
func TestStreamReaderRejectsOversizedDoctypeEntityAndDeepNesting(t *testing.T) {
	// 1. Oversized unclosed element exceeds 64 KiB cap while reading.
	oversized := `<event version="2.0" uid="big" type="a-f-G" time="2026-12-13T12:00:00Z" stale="2026-12-13T12:05:00Z"><detail>` +
		strings.Repeat("A", DefaultMaxEventBytes+1024)
	sr := NewStreamReader(strings.NewReader(oversized), DefaultMaxEventBytes)
	if _, err := sr.Next(); !errors.Is(err, ErrEventTooLarge) {
		t.Fatalf("oversized Next() err = %v, want ErrEventTooLarge", err)
	}

	// 2. DOCTYPE bomb rejected before reading event body.
	doctype := `<!DOCTYPE lolz [<!ENTITY lol "lol">]><event version="2.0" uid="x" type="a-f-G" time="2026-12-13T12:00:00Z" stale="2026-12-13T12:05:00Z"><point lat="0" lon="0" hae="0" ce="1" le="1"/></event>`
	sr2 := NewStreamReader(strings.NewReader(doctype), DefaultMaxEventBytes)
	if _, err := sr2.Next(); !errors.Is(err, ErrForbiddenDirective) {
		t.Fatalf("DOCTYPE Next() err = %v, want ErrForbiddenDirective", err)
	}

	// 3. ENTITY directive inside event rejected.
	insideEntity := `<event version="2.0" uid="x" type="a-f-G" time="2026-12-13T12:00:00Z" stale="2026-12-13T12:05:00Z"><!ENTITY bad "1"><point lat="0" lon="0" hae="0" ce="1" le="1"/></event>`
	sr3 := NewStreamReader(strings.NewReader(insideEntity), DefaultMaxEventBytes)
	if _, err := sr3.Next(); !errors.Is(err, ErrForbiddenDirective) {
		t.Fatalf("ENTITY Next() err = %v, want ErrForbiddenDirective", err)
	}

	// 4. Excessive XML nesting depth rejected.
	deep := `<event version="2.0" uid="x" type="a-f-G" time="2026-12-13T12:00:00Z" stale="2026-12-13T12:05:00Z">` +
		strings.Repeat("<a>", maxXMLNestingDepth+2) +
		strings.Repeat("</a>", maxXMLNestingDepth+2) + `</event>`
	sr4 := NewStreamReader(strings.NewReader(deep), DefaultMaxEventBytes)
	if _, err := sr4.Next(); !errors.Is(err, ErrMaxDepthExceeded) {
		t.Fatalf("deep nesting Next() err = %v, want ErrMaxDepthExceeded", err)
	}

	// 5. Truncated / malformed XML rejected.
	sr5 := NewStreamReader(strings.NewReader(`<event version="2.0" uid="x"><point lat="0"`), DefaultMaxEventBytes)
	if _, err := sr5.Next(); !errors.Is(err, ErrMalformedXML) {
		t.Fatalf("truncated XML Next() err = %v, want ErrMalformedXML", err)
	}
}

// spec: tak-interop / Source-scoped COP entity identity, provenance network tagging, and clock-skew-bounded freshness
// spec: tak-interop / Opt-in allowlisted vehicle CoT sharing, deterministic origin UIDs, and split-horizon echo suppression
func TestCoTSentinelClassificationValidationAndEchoDrop(t *testing.T) {
	// Independent exact-equality (== 9999999.0) check across 9999998.0, 9999999.0, 10000000.0 for each field.
	sentinelCases := []struct {
		name           string
		hae, ce, le    string
		wantAlt        *float64
		wantCE, wantLE *float64
	}{
		{"hae below, ce sentinel, le above", "9999998.0", "9999999.0", "10000000.0", ptrF(9999998.0), nil, ptrF(10000000.0)},
		{"hae sentinel, ce above, le below", "9999999.0", "10000000.0", "9999998.0", nil, ptrF(10000000.0), ptrF(9999998.0)},
		{"hae above, ce below, le sentinel", "10000000.0", "9999998.0", "9999999.0", ptrF(10000000.0), ptrF(9999998.0), nil},
		{"negative hae and zero ce/le retained", "-15.0", "0.0", "0.0", ptrF(-15.0), ptrF(0.0), ptrF(0.0)},
		{"all sentinels omitted", "9999999", "9999999.0", "9999999.00", nil, nil, nil},
	}
	for _, tc := range sentinelCases {
		xmlDoc := fmt.Sprintf(
			`<event version="2.0" uid="u1" type="a-f-G-U-C" time="2026-12-13T12:00:00Z" stale="2026-12-13T12:05:00Z"><point lat="37.7" lon="-122.4" hae="%s" ce="%s" le="%s"/></event>`,
			tc.hae, tc.ce, tc.le,
		)
		ev, outcome, err := ParseSingleEvent([]byte(xmlDoc), DefaultMaxEventBytes)
		if err != nil || outcome != ParseOK {
			t.Fatalf("%s: ParseSingleEvent = (%v, %v), want ParseOK", tc.name, outcome, err)
		}
		if !equalFloatPtr(ev.Altitude, tc.wantAlt) {
			t.Fatalf("%s: Altitude = %v, want %v", tc.name, ev.Altitude, tc.wantAlt)
		}
		if !equalFloatPtr(ev.CE, tc.wantCE) {
			t.Fatalf("%s: CE = %v, want %v", tc.name, ev.CE, tc.wantCE)
		}
		if !equalFloatPtr(ev.LE, tc.wantLE) {
			t.Fatalf("%s: LE = %v, want %v", tc.name, ev.LE, tc.wantLE)
		}
	}

	// CoT @type classification table.
	typeCases := []struct {
		cotType string
		want    string
		ok      bool
	}{
		{"a-f-G-U-C", copvocab.ContactTypeResponder, true},
		{"a-n-A-M-F-Q", copvocab.ContactTypeResponder, true},
		{"a-u-S-X", copvocab.ContactTypeResponder, true},
		{"a-h-G", copvocab.ContactTypeResponder, true},
		{"a-u-X-custom", copvocab.ContactTypeMarker, true},
		{"a-f-G2-U", copvocab.ContactTypeMarker, true},
		{"b-m-p-s-m", copvocab.ContactTypeMarker, true},
		{"u-d-p-unknown", copvocab.ContactTypeMarker, true},
		{"t-x-takp-v", "", false},
		{"t-x-d-d", "", false},
		{"t-x-c-t", "", false},
		{"T-X-CTRL", "", false},
	}
	for _, tc := range typeCases {
		got, ok := ClassifyCoTType(tc.cotType)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("ClassifyCoTType(%q) = (%q, %v), want (%q, %v)", tc.cotType, got, ok, tc.want, tc.ok)
		}
	}

	// Control event drops cleanly with ParseDropControl.
	ctrlXML := `<event version="2.0" uid="ctrl-1" type="t-x-takp-v" time="2026-12-13T12:00:00Z" stale="2026-12-13T12:05:00Z"><point lat="0" lon="0" hae="9999999" ce="9999999" le="9999999"/></event>`
	if _, outcome, err := ParseSingleEvent([]byte(ctrlXML), DefaultMaxEventBytes); err != nil || outcome != ParseDropControl {
		t.Fatalf("control event outcome = (%v, %v), want ParseDropControl", outcome, err)
	}

	// Inbound bbops. origin echo drops cleanly with ParseDropEcho.
	echoXML := `<event version="2.0" uid="bbops.boxbotix.bbops.uxs.1" type="a-f-A-M-F-Q" time="2026-12-13T12:00:00Z" stale="2026-12-13T12:05:00Z"><point lat="37.7" lon="-122.4" hae="10" ce="9999999" le="9999999"/></event>`
	if _, outcome, err := ParseSingleEvent([]byte(echoXML), DefaultMaxEventBytes); err != nil || outcome != ParseDropEcho {
		t.Fatalf("echo event outcome = (%v, %v), want ParseDropEcho", outcome, err)
	}

	// Semantic validation rejections.
	invalidDocs := []string{
		// Wrong version
		`<event version="1.0" uid="u" type="a-f-G" time="2026-12-13T12:00:00Z" stale="2026-12-13T12:05:00Z"><point lat="0" lon="0" hae="0" ce="0" le="0"/></event>`,
		// stale < time
		`<event version="2.0" uid="u" type="a-f-G" time="2026-12-13T12:05:00Z" stale="2026-12-13T12:00:00Z"><point lat="0" lon="0" hae="0" ce="0" le="0"/></event>`,
		// lat > 90
		`<event version="2.0" uid="u" type="a-f-G" time="2026-12-13T12:00:00Z" stale="2026-12-13T12:05:00Z"><point lat="91" lon="0" hae="0" ce="0" le="0"/></event>`,
		// lon < -180
		`<event version="2.0" uid="u" type="a-f-G" time="2026-12-13T12:00:00Z" stale="2026-12-13T12:05:00Z"><point lat="0" lon="-181" hae="0" ce="0" le="0"/></event>`,
		// negative ce
		`<event version="2.0" uid="u" type="a-f-G" time="2026-12-13T12:00:00Z" stale="2026-12-13T12:05:00Z"><point lat="0" lon="0" hae="0" ce="-0.1" le="0"/></event>`,
		// negative le
		`<event version="2.0" uid="u" type="a-f-G" time="2026-12-13T12:00:00Z" stale="2026-12-13T12:05:00Z"><point lat="0" lon="0" hae="0" ce="0" le="-1"/></event>`,
		// NaN hae
		`<event version="2.0" uid="u" type="a-f-G" time="2026-12-13T12:00:00Z" stale="2026-12-13T12:05:00Z"><point lat="0" lon="0" hae="NaN" ce="0" le="0"/></event>`,
		// Inf lon
		`<event version="2.0" uid="u" type="a-f-G" time="2026-12-13T12:00:00Z" stale="2026-12-13T12:05:00Z"><point lat="0" lon="+Inf" hae="0" ce="0" le="0"/></event>`,
		// Missing point
		`<event version="2.0" uid="u" type="a-f-G" time="2026-12-13T12:00:00Z" stale="2026-12-13T12:05:00Z"></event>`,
		// Empty UID
		`<event version="2.0" uid="   " type="a-f-G" time="2026-12-13T12:00:00Z" stale="2026-12-13T12:05:00Z"><point lat="0" lon="0" hae="0" ce="0" le="0"/></event>`,
	}
	for i, doc := range invalidDocs {
		_, outcome, err := ParseSingleEvent([]byte(doc), DefaultMaxEventBytes)
		if err == nil || outcome != ParseDropMalformed {
			t.Fatalf("invalidDocs[%d] = (%v, %v), want ParseDropMalformed + error", i, outcome, err)
		}
	}
}

// spec: tak-interop / Bounded CoT XML element framing, SKG write governance, and revision-fenced MutationClient.Delete eviction
func FuzzFrameCoTStream(f *testing.F) {
	f.Add([]byte(`<event version="2.0" uid="u1" type="a-f-G-U-C" time="2026-12-13T12:00:00Z" stale="2026-12-13T12:05:00Z"><!-- </event> --><point lat="37.7" lon="-122.4" hae="10" ce="9999999" le="5"/></event >`))
	f.Add([]byte(`<!DOCTYPE x><event version="2.0" uid="u1" type="a-f-G" time="2026-12-13T12:00:00Z" stale="2026-12-13T12:05:00Z"><point lat="0" lon="0" hae="0" ce="0" le="0"/></event>`))
	f.Add([]byte(`<event version="2.0" uid="bbops.boxbotix.bbops.uxs.1" type="a-f-A" time="2026-12-13T12:00:00Z" stale="2026-12-13T12:05:00Z"><point lat="0" lon="0" hae="0" ce="0" le="0"/></event>`))
	f.Add([]byte(`<other>ignored</other><event version="2.0" uid="u2" type="t-x-takp-v" time="2026-12-13T12:00:00Z" stale="2026-12-13T12:05:00Z"/>`))

	f.Fuzz(func(t *testing.T, data []byte) {
		sr := NewStreamReader(bytes.NewReader(data), 4096)
		for i := 0; i < 64; i++ {
			raw, err := sr.Next()
			if err != nil {
				return
			}
			parsed, outcome, valErr := ValidateRawEvent(raw)
			if outcome == ParseOK {
				if valErr != nil {
					t.Fatalf("ParseOK returned error %v", valErr)
				}
				if strings.HasPrefix(parsed.UID, bbopsOriginUIDPrefix) {
					t.Fatalf("bbops echo leaked through ParseOK: %q", parsed.UID)
				}
				if parsed.Latitude < -90 || parsed.Latitude > 90 || parsed.Longitude < -180 || parsed.Longitude > 180 {
					t.Fatalf("out-of-range coordinates leaked: (%v, %v)", parsed.Latitude, parsed.Longitude)
				}
				if parsed.Stale.Before(parsed.Observed) {
					t.Fatalf("stale < observed leaked: %v < %v", parsed.Stale, parsed.Observed)
				}
				if parsed.Altitude != nil && *parsed.Altitude == CoTUnknownSentinel {
					t.Fatalf("9999999.0 hae sentinel leaked")
				}
				if parsed.CE != nil && (*parsed.CE == CoTUnknownSentinel || *parsed.CE < 0) {
					t.Fatalf("invalid ce leaked: %v", *parsed.CE)
				}
				if parsed.LE != nil && (*parsed.LE == CoTUnknownSentinel || *parsed.LE < 0) {
					t.Fatalf("invalid le leaked: %v", *parsed.LE)
				}
				if parsed.ContactType != copvocab.ContactTypeResponder && parsed.ContactType != copvocab.ContactTypeMarker {
					t.Fatalf("unexpected contact type %q", parsed.ContactType)
				}
			}
		}
	})
}

// spec: tak-interop / Source-scoped COP entity identity, provenance network tagging, and clock-skew-bounded freshness
func FuzzParseCoTEvent(f *testing.F) {
	f.Add("2.0", "uid-1", "a-f-G-U-C", "2026-12-13T12:00:00Z", "2026-12-13T12:05:00Z", "37.7", "-122.4", "9999999.0", "9999998.0", "10000000.0")
	f.Add("2.0", "bbops.org.plat.uxs.1", "a-f-A-M-F-Q", "2026-12-13T12:00:00Z", "2026-12-13T12:01:00Z", "0", "0", "0", "0", "0")
	f.Add("2.0", "ctrl", "t-x-d-d", "2026-12-13T12:00:00Z", "2026-12-13T12:01:00Z", "0", "0", "0", "0", "0")

	f.Fuzz(func(t *testing.T, ver, uid, cotType, tm, stale, lat, lon, hae, ce, le string) {
		raw := RawEvent{
			Version:  ver,
			UID:      uid,
			Type:     cotType,
			Time:     tm,
			Stale:    stale,
			HasPoint: true,
			PointLat: lat,
			PointLon: lon,
			PointHAE: hae,
			PointCE:  ce,
			PointLE:  le,
		}
		parsed, outcome, err := ValidateRawEvent(raw)
		if outcome != ParseOK {
			return
		}
		if err != nil {
			t.Fatalf("ParseOK returned error: %v", err)
		}
		if parsed.Observed.Location() != time.UTC || parsed.Stale.Location() != time.UTC {
			t.Fatalf("timestamps not normalized to UTC")
		}
	})
}

func ptrF(v float64) *float64 { return &v }
