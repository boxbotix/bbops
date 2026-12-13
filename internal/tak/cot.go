// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package tak

import (
	"bufio"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/boxbotix/bbops/internal/copvocab"
)

const (
	// CoTUnknownSentinel is the MITRE Case #06-0249 / DTIC ADA637348 exact
	// numeric sentinel (9,999,999 m) representing an unknown hae, ce, or le value.
	CoTUnknownSentinel = 9999999.0

	// bbopsOriginUIDPrefix marks outbound ownship CoT UIDs minted by bbops
	// so inbound echoes from a TAK server are dropped without creating contacts.
	bbopsOriginUIDPrefix = "bbops."

	maxXMLNestingDepth = 32
)

var (
	// ErrEventTooLarge indicates an XML element or inter-element stream segment
	// exceeded the configured per-event byte cap while reading.
	ErrEventTooLarge = errors.New("tak: CoT XML event exceeds max_event_bytes")
	// ErrForbiddenDirective indicates an XML <!DOCTYPE> or <!ENTITY> declaration was encountered.
	ErrForbiddenDirective = errors.New("tak: forbidden XML DOCTYPE/ENTITY directive")
	// ErrMaxDepthExceeded indicates XML element nesting exceeded maxXMLNestingDepth.
	ErrMaxDepthExceeded = errors.New("tak: CoT XML nesting depth exceeded")
	// ErrMalformedXML indicates malformed XML syntax on the CoT stream.
	ErrMalformedXML = errors.New("tak: malformed CoT XML")
)

// ParseOutcome classifies the result of validating one complete CoT <event>.
type ParseOutcome int

const (
	// ParseOK indicates a valid positional responder or marker event.
	ParseOK ParseOutcome = iota
	// ParseDropControl indicates a non-positional t-* control or tasking event.
	ParseDropControl
	// ParseDropEcho indicates an inbound echo carrying the bbops. origin UID prefix.
	ParseDropEcho
	// ParseDropMalformed indicates a semantically malformed event (invalid coordinates, timestamps, etc.).
	ParseDropMalformed
)

// ParsedEvent is the validated, clean-room representation of one CoT v2.0
// positional <event> ready for contact tracking.
type ParsedEvent struct {
	UID         string
	CoTType     string
	ContactType string // copvocab.ContactTypeResponder or copvocab.ContactTypeMarker
	Observed    time.Time
	Stale       time.Time
	Latitude    float64
	Longitude   float64
	Altitude    *float64 // nil strictly when hae == 9999999.0
	CE          *float64 // nil strictly when ce == 9999999.0
	LE          *float64 // nil strictly when le == 9999999.0
	Callsign    string
	CourseDeg   *float64
	SpeedMps    *float64
}

// RawEvent holds the raw extracted attributes from one complete XML <event>
// element read by StreamReader before semantic validation.
type RawEvent struct {
	Version  string
	UID      string
	Type     string
	Time     string
	Start    string
	Stale    string
	How      string
	HasPoint bool
	PointLat string
	PointLon string
	PointHAE string
	PointCE  string
	PointLE  string
	Callsign string
	HasTrack bool
	Course   string
	Speed    string
}

// budgetedByteReader wraps a buffered reader and enforces a strict byte cap
// while tokens are read, implementing io.ByteReader so encoding/xml.Decoder
// reads directly from it without adding an extra unbounded internal buffer.
type budgetedByteReader struct {
	br       *bufio.Reader
	maxBytes int
	used     int
}

func newBudgetedByteReader(r io.Reader, maxBytes int) *budgetedByteReader {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxEventBytes
	}
	return &budgetedByteReader{
		br:       bufio.NewReaderSize(r, 4096),
		maxBytes: maxBytes,
	}
}

func (b *budgetedByteReader) resetBudget() {
	b.used = 0
}

func (b *budgetedByteReader) ReadByte() (byte, error) {
	if b.used >= b.maxBytes {
		return 0, ErrEventTooLarge
	}
	ch, err := b.br.ReadByte()
	if err != nil {
		return 0, err
	}
	b.used++
	return ch, nil
}

func (b *budgetedByteReader) Read(p []byte) (int, error) {
	if b.used >= b.maxBytes {
		return 0, ErrEventTooLarge
	}
	remaining := b.maxBytes - b.used
	if len(p) > remaining {
		p = p[:remaining]
	}
	n, err := b.br.Read(p)
	b.used += n
	return n, err
}

// StreamReader recognizes complete CoT <event> elements from a continuous
// byte stream by XML element boundaries using Go stdlib encoding/xml,
// enforcing maxEventBytes while reading and rejecting <!DOCTYPE>/<!ENTITY>.
type StreamReader struct {
	budget *budgetedByteReader
	dec    *xml.Decoder
}

// NewStreamReader creates a bounded CoT XML element-boundary stream reader.
func NewStreamReader(r io.Reader, maxEventBytes int) *StreamReader {
	if maxEventBytes <= 0 {
		maxEventBytes = DefaultMaxEventBytes
	}
	budget := newBudgetedByteReader(r, maxEventBytes)
	dec := xml.NewDecoder(budget)
	dec.Strict = true
	return &StreamReader{
		budget: budget,
		dec:    dec,
	}
}

// Next reads the next complete <event> element from the stream.
// It returns io.EOF on a clean end-of-stream between events.
// It returns ErrEventTooLarge, ErrForbiddenDirective, ErrMaxDepthExceeded, or
// ErrMalformedXML on stream-level violations; callers should close and reconnect
// the underlying transport when Next returns a non-EOF error.
func (sr *StreamReader) Next() (RawEvent, error) {
	sr.budget.resetBudget()

	for {
		tok, err := sr.dec.Token()
		if err != nil {
			return RawEvent{}, classifyXMLReadError(err)
		}
		switch t := tok.(type) {
		case xml.Directive:
			if isForbiddenDirective(t) {
				return RawEvent{}, ErrForbiddenDirective
			}
			// Any other XML directive on a CoT stream is also unsupported; fail closed.
			return RawEvent{}, ErrForbiddenDirective
		case xml.ProcInst:
			// Allow <?xml ...?> processing instructions between events.
			continue
		case xml.Comment:
			// Allow comments between events; budget still bounds total bytes.
			continue
		case xml.CharData:
			if len(bytes.TrimSpace(t)) == 0 {
				continue
			}
			return RawEvent{}, ErrMalformedXML
		case xml.StartElement:
			if t.Name.Local != "event" {
				// Skip non-<event> top-level element safely within maxEventBytes.
				if err := sr.skipElement(1); err != nil {
					return RawEvent{}, err
				}
				sr.budget.resetBudget()
				continue
			}
			ev, err := sr.readEventElement(t)
			if err != nil {
				return RawEvent{}, err
			}
			sr.budget.resetBudget()
			return ev, nil
		case xml.EndElement:
			return RawEvent{}, ErrMalformedXML
		}
	}
}

func (sr *StreamReader) skipElement(depth int) error {
	for depth > 0 {
		tok, err := sr.dec.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return ErrMalformedXML
			}
			return classifyXMLReadError(err)
		}
		switch tok.(type) {
		case xml.Directive:
			return ErrForbiddenDirective
		case xml.StartElement:
			depth++
			if depth > maxXMLNestingDepth {
				return ErrMaxDepthExceeded
			}
		case xml.EndElement:
			depth--
		}
	}
	return nil
}

func (sr *StreamReader) readEventElement(start xml.StartElement) (RawEvent, error) {
	var ev RawEvent
	for _, a := range start.Attr {
		switch a.Name.Local {
		case "version":
			ev.Version = a.Value
		case "uid":
			ev.UID = a.Value
		case "type":
			ev.Type = a.Value
		case "time":
			ev.Time = a.Value
		case "start":
			ev.Start = a.Value
		case "stale":
			ev.Stale = a.Value
		case "how":
			ev.How = a.Value
		}
	}

	depth := 1
	inDetailDepth := 0
	for depth > 0 {
		tok, err := sr.dec.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return RawEvent{}, ErrMalformedXML
			}
			return RawEvent{}, classifyXMLReadError(err)
		}
		switch t := tok.(type) {
		case xml.Directive:
			return RawEvent{}, ErrForbiddenDirective
		case xml.StartElement:
			depth++
			if depth > maxXMLNestingDepth {
				return RawEvent{}, ErrMaxDepthExceeded
			}
			switch {
			case depth == 2 && t.Name.Local == "point":
				ev.HasPoint = true
				for _, a := range t.Attr {
					switch a.Name.Local {
					case "lat":
						ev.PointLat = a.Value
					case "lon":
						ev.PointLon = a.Value
					case "hae":
						ev.PointHAE = a.Value
					case "ce":
						ev.PointCE = a.Value
					case "le":
						ev.PointLE = a.Value
					}
				}
			case depth == 2 && t.Name.Local == "detail":
				inDetailDepth = depth
			case inDetailDepth == 2 && depth == 3 && t.Name.Local == "contact":
				for _, a := range t.Attr {
					if a.Name.Local == "callsign" && strings.TrimSpace(a.Value) != "" && ev.Callsign == "" {
						ev.Callsign = strings.TrimSpace(a.Value)
					}
				}
			case inDetailDepth == 2 && depth == 3 && t.Name.Local == "track":
				ev.HasTrack = true
				for _, a := range t.Attr {
					switch a.Name.Local {
					case "course":
						ev.Course = a.Value
					case "speed":
						ev.Speed = a.Value
					}
				}
			}
		case xml.EndElement:
			if depth == inDetailDepth {
				inDetailDepth = 0
			}
			depth--
		}
	}
	return ev, nil
}

func isForbiddenDirective(d xml.Directive) bool {
	upper := strings.ToUpper(strings.TrimSpace(string(d)))
	return strings.HasPrefix(upper, "DOCTYPE") || strings.HasPrefix(upper, "ENTITY")
}

func classifyXMLReadError(err error) error {
	if errors.Is(err, io.EOF) {
		return io.EOF
	}
	if errors.Is(err, ErrEventTooLarge) {
		return ErrEventTooLarge
	}
	if errors.Is(err, ErrForbiddenDirective) {
		return ErrForbiddenDirective
	}
	if errors.Is(err, ErrMaxDepthExceeded) {
		return ErrMaxDepthExceeded
	}
	var syntaxErr *xml.SyntaxError
	if errors.As(err, &syntaxErr) {
		return fmt.Errorf("%w: %v", ErrMalformedXML, syntaxErr)
	}
	return err
}

// ParseSingleEvent parses one CoT XML document byte slice through the same
// bounded StreamReader and ValidateRawEvent pipeline used on live sockets.
func ParseSingleEvent(raw []byte, maxEventBytes int) (ParsedEvent, ParseOutcome, error) {
	sr := NewStreamReader(bytes.NewReader(raw), maxEventBytes)
	rawEv, err := sr.Next()
	if err != nil {
		return ParsedEvent{}, ParseDropMalformed, err
	}
	parsed, outcome, valErr := ValidateRawEvent(rawEv)
	return parsed, outcome, valErr
}

// ClassifyCoTType classifies a non-control CoT @type atom string per
// MIL-STD-2525C/D and MITRE Case #06-0249 §3:
//   - t-* / t -> ("", false) (control/tasking; must be dropped)
//   - a-{f,n,u,h}-{A,G,S}* -> (copvocab.ContactTypeResponder, true)
//   - b-m-p-* and any other valid non-control @type -> (copvocab.ContactTypeMarker, true)
func ClassifyCoTType(cotType string) (contactType string, positional bool) {
	trimmed := strings.TrimSpace(cotType)
	if trimmed == "" {
		return "", false
	}
	parts := strings.Split(trimmed, "-")
	if strings.EqualFold(parts[0], "t") {
		return "", false
	}
	if len(parts) >= 3 && parts[0] == "a" {
		affilOK := parts[1] == "f" || parts[1] == "n" || parts[1] == "u" || parts[1] == "h"
		dimOK := parts[2] == "A" || parts[2] == "G" || parts[2] == "S"
		if affilOK && dimOK {
			return copvocab.ContactTypeResponder, true
		}
	}
	return copvocab.ContactTypeMarker, true
}

// ValidateRawEvent validates a framed RawEvent into a ParsedEvent, enforcing
// CoT v2.0 schema fields, bbops. echo suppression, t-* control/tasking drop,
// WGS-84 bounds, stale >= time, and independent exact-equality (== 9999999.0)
// unknown-sentinel omission across hae, ce, and le.
func ValidateRawEvent(raw RawEvent) (ParsedEvent, ParseOutcome, error) {
	if strings.TrimSpace(raw.Version) != "2.0" {
		return ParsedEvent{}, ParseDropMalformed, fmt.Errorf("tak: unsupported CoT version %q", raw.Version)
	}
	if strings.TrimSpace(raw.UID) == "" {
		return ParsedEvent{}, ParseDropMalformed, errors.New("tak: missing CoT uid")
	}
	if strings.HasPrefix(raw.UID, bbopsOriginUIDPrefix) {
		return ParsedEvent{}, ParseDropEcho, nil
	}
	cotType := strings.TrimSpace(raw.Type)
	if cotType == "" {
		return ParsedEvent{}, ParseDropMalformed, errors.New("tak: missing CoT type")
	}
	contactType, positional := ClassifyCoTType(cotType)
	if !positional {
		return ParsedEvent{}, ParseDropControl, nil
	}

	observed, err := parseCoTTimestamp(raw.Time)
	if err != nil {
		return ParsedEvent{}, ParseDropMalformed, fmt.Errorf("tak: invalid CoT time: %w", err)
	}
	stale, err := parseCoTTimestamp(raw.Stale)
	if err != nil {
		return ParsedEvent{}, ParseDropMalformed, fmt.Errorf("tak: invalid CoT stale: %w", err)
	}
	if stale.Before(observed) {
		return ParsedEvent{}, ParseDropMalformed, errors.New("tak: CoT stale precedes time")
	}

	if !raw.HasPoint {
		return ParsedEvent{}, ParseDropMalformed, errors.New("tak: missing CoT point element")
	}
	lat, err := parseFiniteFloat(raw.PointLat)
	if err != nil || lat < -90 || lat > 90 {
		return ParsedEvent{}, ParseDropMalformed, errors.New("tak: invalid WGS-84 latitude")
	}
	lon, err := parseFiniteFloat(raw.PointLon)
	if err != nil || lon < -180 || lon > 180 {
		return ParsedEvent{}, ParseDropMalformed, errors.New("tak: invalid WGS-84 longitude")
	}
	hae, err := parseFiniteFloat(raw.PointHAE)
	if err != nil {
		return ParsedEvent{}, ParseDropMalformed, errors.New("tak: invalid CoT hae")
	}
	ce, err := parseFiniteFloat(raw.PointCE)
	if err != nil || ce < 0 {
		return ParsedEvent{}, ParseDropMalformed, errors.New("tak: invalid CoT ce")
	}
	le, err := parseFiniteFloat(raw.PointLE)
	if err != nil || le < 0 {
		return ParsedEvent{}, ParseDropMalformed, errors.New("tak: invalid CoT le")
	}

	parsed := ParsedEvent{
		UID:         raw.UID,
		CoTType:     cotType,
		ContactType: contactType,
		Observed:    observed,
		Stale:       stale,
		Latitude:    lat,
		Longitude:   lon,
		Callsign:    raw.Callsign,
	}

	// Independent exact numeric equality (== 9999999.0) unknown-sentinel check
	// per MITRE Case #06-0249 / DTIC ADA637348. Values both below (e.g. 9999998.0)
	// and above (e.g. 10000000.0) the sentinel are retained.
	if hae != CoTUnknownSentinel {
		v := hae
		parsed.Altitude = &v
	}
	if ce != CoTUnknownSentinel {
		v := ce
		parsed.CE = &v
	}
	if le != CoTUnknownSentinel {
		v := le
		parsed.LE = &v
	}

	if raw.HasTrack {
		if strings.TrimSpace(raw.Course) != "" {
			if course, cErr := parseFiniteFloat(raw.Course); cErr == nil && course >= 0 && course <= 360 {
				v := course
				parsed.CourseDeg = &v
			}
		}
		if strings.TrimSpace(raw.Speed) != "" {
			if speed, sErr := parseFiniteFloat(raw.Speed); sErr == nil && speed >= 0 {
				v := speed
				parsed.SpeedMps = &v
			}
		}
	}

	return parsed, ParseOK, nil
}

func parseCoTTimestamp(raw string) (time.Time, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, errors.New("empty timestamp")
	}
	ts, err := time.Parse(time.RFC3339Nano, trimmed)
	if err != nil {
		return time.Time{}, err
	}
	return ts.UTC(), nil
}

func parseFiniteFloat(raw string) (float64, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, errors.New("empty numeric field")
	}
	v, err := strconv.ParseFloat(trimmed, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, errors.New("non-finite numeric field")
	}
	return v, nil
}
