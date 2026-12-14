// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

// Package copmcp implements bbops's read-only MCP COP analyst and viewport
// director surface (POST /cop/mcp), viewport-only SSE director bus
// (GET /cop/director/events), operator geo-whiteboard annotation endpoints
// (/cop/annotations), opt-in loopback-brokered Copilot session adapter
// (/cop/copilot/*), and compile-time Hard Actuation Firewall.
//
// Structural firewall invariant: this package MUST NEVER import
// internal/control, internal/mavlink, internal/mavcodec, or internal/tak.
package copmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	semtypes "github.com/c360studio/semengine/pkg/types"
)

const (
	// MaxSSEClients bounds concurrent browser subscribers on GET /cop/director/events.
	MaxSSEClients = 16
	// SubscriberBufferSize bounds queued viewport directives per SSE client (drop-oldest on overflow).
	SubscriberBufferSize = 32

	sseKeepaliveInterval = 20 * time.Second

	// Viewport directive kinds carried on GET /cop/director/events.
	// Annotation creates/deletes reach clients exclusively via ENTITY_STATES.
	DirectiveFlyTo           = "flyTo"
	DirectiveTetherEntity    = "tetherEntity"
	DirectiveToggleLayer     = "toggleLayer"
	DirectiveSetOpticsPreset = "setOpticsPreset"

	minZoomPxPerM = 0.01
	maxZoomPxPerM = 50.0
	minPitchDeg   = 0.0
	maxPitchDeg   = 60.0
	minOpticsGain = 0.5
	maxOpticsGain = 2.0
)

// ViewportDirective is one typed, view-only camera/layer/optics command emitted
// on GET /cop/director/events.
type ViewportDirective struct {
	Seq      uint64    `json:"seq"`
	Kind     string    `json:"kind"`
	IssuedAt time.Time `json:"issued_at"`
	Payload  any       `json:"payload"`
}

// FlyToPayload carries validated camera flight coordinates and orientation.
type FlyToPayload struct {
	Lat        float64  `json:"lat"`
	Lon        float64  `json:"lon"`
	ZoomPxPerM *float64 `json:"zoom_px_per_m,omitempty"`
	BearingDeg *float64 `json:"bearing_deg,omitempty"`
	PitchDeg   *float64 `json:"pitch_deg,omitempty"`
}

// TetherEntityPayload carries validated entity tether and camera follow locks.
type TetherEntityPayload struct {
	EntityID    *string `json:"entity_id"`
	ChaseLock   *bool   `json:"chase_lock,omitempty"`
	CockpitLock *bool   `json:"cockpit_lock,omitempty"`
}

// ToggleLayerPayload carries a validated COP layer visibility change.
type ToggleLayerPayload struct {
	Layer   string `json:"layer"`
	Enabled *bool  `json:"enabled,omitempty"`
}

// SetOpticsPresetPayload carries validated WebGL2 sensor optics settings.
type SetOpticsPresetPayload struct {
	Preset   string   `json:"preset"`
	FlirRamp *string  `json:"flir_ramp,omitempty"`
	Contrast *float64 `json:"contrast,omitempty"`
	Gain     *float64 `json:"gain,omitempty"`
}

type sseSubscriber struct {
	mu     sync.Mutex
	buf    []ViewportDirective
	notify chan struct{}
	closed bool
}

func newSSESubscriber() *sseSubscriber {
	return &sseSubscriber{
		buf:    make([]ViewportDirective, 0, SubscriberBufferSize),
		notify: make(chan struct{}, 1),
	}
}

func (s *sseSubscriber) enqueue(dir ViewportDirective) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if len(s.buf) >= SubscriberBufferSize {
		copy(s.buf, s.buf[1:])
		s.buf[len(s.buf)-1] = dir
	} else {
		s.buf = append(s.buf, dir)
	}
	s.mu.Unlock()
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

func (s *sseSubscriber) drain() []ViewportDirective {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.buf) == 0 {
		return nil
	}
	out := make([]ViewportDirective, len(s.buf))
	copy(out, s.buf)
	s.buf = s.buf[:0]
	return out
}

func (s *sseSubscriber) close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
}

// DirectorBus manages bounded fan-out of typed viewport-only directives to
// connected UI clients over GET /cop/director/events.
type DirectorBus struct {
	mu          sync.RWMutex
	subscribers map[*sseSubscriber]struct{}
	seq         atomic.Uint64
	now         func() time.Time
}

// NewDirectorBus constructs an idle DirectorBus with zero background goroutines.
func NewDirectorBus(now func() time.Time) *DirectorBus {
	if now == nil {
		now = time.Now
	}
	return &DirectorBus{
		subscribers: make(map[*sseSubscriber]struct{}),
		now:         now,
	}
}

// SubscriberCount returns the number of active SSE subscribers.
func (b *DirectorBus) SubscriberCount() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.subscribers)
}

func (b *DirectorBus) subscribe() (*sseSubscriber, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.subscribers) >= MaxSSEClients {
		return nil, fmt.Errorf("copmcp: director SSE client limit (%d) reached", MaxSSEClients)
	}
	sub := newSSESubscriber()
	b.subscribers[sub] = struct{}{}
	return sub, nil
}

func (b *DirectorBus) unsubscribe(sub *sseSubscriber) {
	if sub == nil {
		return
	}
	sub.close()
	b.mu.Lock()
	delete(b.subscribers, sub)
	b.mu.Unlock()
}

// Publish validates kind and fans out a viewport directive non-blockingly to
// every active SSE subscriber (dropping oldest queued item on slow clients).
func (b *DirectorBus) Publish(kind string, payload any) (ViewportDirective, int, error) {
	switch kind {
	case DirectiveFlyTo, DirectiveTetherEntity, DirectiveToggleLayer, DirectiveSetOpticsPreset:
	default:
		return ViewportDirective{}, 0, fmt.Errorf("copmcp: unsupported director directive %q", kind)
	}
	dir := ViewportDirective{
		Seq:      b.seq.Add(1),
		Kind:     kind,
		IssuedAt: b.now().UTC(),
		Payload:  payload,
	}
	b.mu.RLock()
	count := len(b.subscribers)
	for sub := range b.subscribers {
		sub.enqueue(dir)
	}
	b.mu.RUnlock()
	return dir, count, nil
}

// ServeEvents handles GET /cop/director/events as a bounded Server-Sent Events
// stream carrying only viewport directives. It exits cleanly on client
// disconnect or shutdownCtx cancellation.
func (b *DirectorBus) ServeEvents(w http.ResponseWriter, r *http.Request, shutdownCtx context.Context) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	sub, err := b.subscribe()
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "sse_capacity_reached", err.Error())
		return
	}
	defer b.unsubscribe(sub)

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()

	ctx := r.Context()
	if shutdownCtx != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		stop := context.AfterFunc(shutdownCtx, cancel)
		defer func() {
			stop()
			cancel()
		}()
	}

	ticker := time.NewTicker(sseKeepaliveInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case <-sub.notify:
			for _, dir := range sub.drain() {
				encoded, mErr := json.Marshal(dir)
				if mErr != nil {
					continue
				}
				if _, wErr := fmt.Fprintf(w, "event: directive\nid: %d\ndata: %s\n\n", dir.Seq, encoded); wErr != nil {
					return
				}
			}
			flusher.Flush()
		}
	}
}

func validateFlyTo(p FlyToPayload) error {
	if !isFinite(p.Lat) || p.Lat < -90 || p.Lat > 90 {
		return fmt.Errorf("lat %v out of [-90, 90]", p.Lat)
	}
	if !isFinite(p.Lon) || p.Lon < -180 || p.Lon > 180 {
		return fmt.Errorf("lon %v out of [-180, 180]", p.Lon)
	}
	if p.ZoomPxPerM != nil && (!isFinite(*p.ZoomPxPerM) || *p.ZoomPxPerM < minZoomPxPerM || *p.ZoomPxPerM > maxZoomPxPerM) {
		return fmt.Errorf("zoom_px_per_m %v out of [%v, %v]", *p.ZoomPxPerM, minZoomPxPerM, maxZoomPxPerM)
	}
	if p.BearingDeg != nil && (!isFinite(*p.BearingDeg) || *p.BearingDeg < -180 || *p.BearingDeg > 180) {
		return fmt.Errorf("bearing_deg %v out of [-180, 180]", *p.BearingDeg)
	}
	if p.PitchDeg != nil && (!isFinite(*p.PitchDeg) || *p.PitchDeg < minPitchDeg || *p.PitchDeg > maxPitchDeg) {
		return fmt.Errorf("pitch_deg %v out of [%v, %v]", *p.PitchDeg, minPitchDeg, maxPitchDeg)
	}
	return nil
}

func validateTetherEntity(p TetherEntityPayload) error {
	if p.EntityID != nil && *p.EntityID != "" {
		if _, err := semtypes.ParseEntityID(*p.EntityID); err != nil {
			return fmt.Errorf("invalid canonical entity_id %q: %w", *p.EntityID, err)
		}
	}
	if p.ChaseLock != nil && *p.ChaseLock && p.CockpitLock != nil && *p.CockpitLock {
		return errors.New("chase_lock and cockpit_lock cannot both be true")
	}
	return nil
}

func validateToggleLayer(p ToggleLayerPayload) error {
	switch p.Layer {
	case "vehicles", "contacts", "trails", "grid", "alerts", "annotations":
		return nil
	default:
		return fmt.Errorf("unsupported COP layer %q", p.Layer)
	}
}

func validateSetOpticsPreset(p SetOpticsPresetPayload) error {
	switch p.Preset {
	case "normal", "nvg", "flir", "noir":
	default:
		return fmt.Errorf("unsupported optics preset %q", p.Preset)
	}
	if p.FlirRamp != nil {
		switch *p.FlirRamp {
		case "white-hot", "black-hot", "ironbow":
		default:
			return fmt.Errorf("unsupported flir_ramp %q", *p.FlirRamp)
		}
	}
	if p.Contrast != nil && (!isFinite(*p.Contrast) || *p.Contrast < minOpticsGain || *p.Contrast > maxOpticsGain) {
		return fmt.Errorf("contrast %v out of [%v, %v]", *p.Contrast, minOpticsGain, maxOpticsGain)
	}
	if p.Gain != nil && (!isFinite(*p.Gain) || *p.Gain < minOpticsGain || *p.Gain > maxOpticsGain) {
		return fmt.Errorf("gain %v out of [%v, %v]", *p.Gain, minOpticsGain, maxOpticsGain)
	}
	return nil
}

func isFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}
