package mavlink

import (
	"context"
	"maps"
	"slices"
	"sync"
)

// ConfirmedRevision tracks the last confirmed SKG revision for a specific
// admitted session incarnation (`SessionGen`) on a canonical vehicle key.
type ConfirmedRevision struct {
	SessionGen uint64
	Rev        uint64
}

// BatchPublishFunc publishes a batch of serialized BaseMessage payloads onto a JetStream subject.
type BatchPublishFunc func(ctx context.Context, subject string, msgs [][]byte) error

// UrgentBuildFunc builds serialized SnapshotBatchItems for a sorted slice of urgent vehicle keys.
type UrgentBuildFunc func(keys []string) ([]SnapshotBatchItem, error)

// PeriodicBuildFunc builds serialized SnapshotBatchItems at flush time for sessions
// whose `(SessionGen, Rev)` is newer than confirmedRevs[vehicleKey].
type PeriodicBuildFunc func(confirmedRevs map[string]ConfirmedRevision) ([]SnapshotBatchItem, error)

// ActiveSessionGenFunc reports the currently live or silent admitted `SessionGen`
// for vehicleKey in Tracker, returning false if vehicleKey is not admitted.
type ActiveSessionGenFunc func(vehicleKey string) (uint64, bool)

type retiredSessionEntry struct {
	key string
	gen uint64
}

// Publisher decouples datagram reads and periodic SKG ticks from JetStream acknowledgements,
// draining urgent dirty vehicle keys strictly ahead of coalesced periodic notifications,
// retiring transient per-session state upon eviction, and fencing delayed batch completions
// by monotonic `SessionGen` so late work from an old session cannot suppress a re-admitted one.
type Publisher struct {
	subject       string
	publishBatch  BatchPublishFunc
	buildUrgent   UrgentBuildFunc
	buildPeriodic PeriodicBuildFunc
	onError       func()

	wakeCh chan struct{}

	mu              sync.Mutex
	urgentKeys      map[string]struct{}
	periodicPending bool
	flushing        bool
	activeGen       ActiveSessionGenFunc
	lastConfirmed   map[string]ConfirmedRevision
	retiredRing     [MaxVehicleSessions]retiredSessionEntry
	retiredIdx      int
}

// NewPublisher creates a non-blocking build-at-flush SKG batch publisher for subject.
func NewPublisher(
	subject string,
	publishBatch BatchPublishFunc,
	buildUrgent UrgentBuildFunc,
	buildPeriodic PeriodicBuildFunc,
	onError func(),
) *Publisher {
	if onError == nil {
		onError = func() {}
	}
	return &Publisher{
		subject:       subject,
		publishBatch:  publishBatch,
		buildUrgent:   buildUrgent,
		buildPeriodic: buildPeriodic,
		onError:       onError,
		wakeCh:        make(chan struct{}, 1),
		urgentKeys:    make(map[string]struct{}),
		lastConfirmed: make(map[string]ConfirmedRevision),
	}
}

// SetActiveSessionGen wires Tracker.ActiveSessionGen so delayed publishBatch completions
// from evicted sessions never leak entries or suppress newly re-admitted sessions.
func (p *Publisher) SetActiveSessionGen(fn ActiveSessionGenFunc) {
	p.mu.Lock()
	p.activeGen = fn
	p.mu.Unlock()
}

// RetireSession retires transient publication state (`urgentKeys` and `lastConfirmed`)
// for an evicted `(vehicleKey, sessionGen)` session so re-admission starts fresh and
// per-key maps remain bounded by MaxVehicleSessions.
func (p *Publisher) RetireSession(vehicleKey string, sessionGen uint64) {
	if vehicleKey == "" {
		return
	}
	p.mu.Lock()
	if cur, ok := p.lastConfirmed[vehicleKey]; ok && (sessionGen == 0 || cur.SessionGen <= sessionGen) {
		delete(p.lastConfirmed, vehicleKey)
	}
	if activeFn := p.activeGen; activeFn != nil {
		if liveGen, alive := activeFn(vehicleKey); !alive || (sessionGen > 0 && liveGen <= sessionGen) {
			delete(p.urgentKeys, vehicleKey)
		}
	} else {
		delete(p.urgentKeys, vehicleKey)
	}
	if sessionGen > 0 {
		p.retiredRing[p.retiredIdx] = retiredSessionEntry{key: vehicleKey, gen: sessionGen}
		p.retiredIdx = (p.retiredIdx + 1) % len(p.retiredRing)
	}
	p.mu.Unlock()
}

func (p *Publisher) isRetiredLocked(vehicleKey string, sessionGen uint64) bool {
	if sessionGen == 0 {
		return false
	}
	for i := range p.retiredRing {
		e := p.retiredRing[i]
		if e.gen == 0 {
			continue
		}
		if e.key == vehicleKey && sessionGen <= e.gen {
			return true
		}
	}
	return false
}

// ConfirmedKeyCount returns the number of entries currently held in lastConfirmed.
func (p *Publisher) ConfirmedKeyCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.lastConfirmed)
}

// NotifyPeriodic marks a coalesced Lane 2 periodic SKG flush pending without blocking
// or marshaling snapshots on the ticker goroutine.
func (p *Publisher) NotifyPeriodic() {
	p.mu.Lock()
	p.periodicPending = true
	p.mu.Unlock()

	select {
	case p.wakeCh <- struct{}{}:
	default:
	}
}

// NotifyUrgent marks vehicleKey dirty for an immediate out-of-band Lane 3 SKG flush
// without blocking the datagram read loop.
func (p *Publisher) NotifyUrgent(vehicleKey string) {
	if vehicleKey == "" {
		return
	}
	p.mu.Lock()
	p.urgentKeys[vehicleKey] = struct{}{}
	p.mu.Unlock()

	select {
	case p.wakeCh <- struct{}{}:
	default:
	}
}

func (p *Publisher) hasPending() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.urgentKeys) > 0 || p.periodicPending || p.flushing
}

// Run drains urgent dirty vehicle keys strictly ahead of coalesced periodic flushes until ctx is canceled.
// Must be invoked by a single worker goroutine.
func (p *Publisher) Run(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		urgent, periodic := p.takeWork()
		if len(urgent) > 0 {
			p.flushUrgent(ctx, urgent)
			p.finishWork()
			continue
		}
		if periodic {
			p.flushPeriodic(ctx)
			p.finishWork()
			continue
		}

		select {
		case <-ctx.Done():
			return
		case <-p.wakeCh:
		}
	}
}

func (p *Publisher) takeWork() (urgent []string, periodic bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.urgentKeys) > 0 {
		urgent = make([]string, 0, len(p.urgentKeys))
		for k := range p.urgentKeys {
			urgent = append(urgent, k)
		}
		clear(p.urgentKeys)
		slices.Sort(urgent)
		p.flushing = true
		return urgent, false
	}
	if p.periodicPending {
		p.periodicPending = false
		p.flushing = true
		return nil, true
	}
	return nil, false
}

func (p *Publisher) finishWork() {
	p.mu.Lock()
	p.flushing = false
	p.mu.Unlock()
}

func (p *Publisher) flushUrgent(ctx context.Context, keys []string) {
	if p.buildUrgent == nil || len(keys) == 0 {
		return
	}
	items, err := p.buildUrgent(keys)
	if err != nil {
		p.onError()
		return
	}
	p.flushItems(ctx, items)
}

func (p *Publisher) flushPeriodic(ctx context.Context) {
	if p.buildPeriodic == nil {
		return
	}
	p.mu.Lock()
	confirmedSnap := maps.Clone(p.lastConfirmed)
	p.mu.Unlock()

	items, err := p.buildPeriodic(confirmedSnap)
	if err != nil {
		p.onError()
		return
	}
	p.flushItems(ctx, items)
}

func itemKey(it SnapshotBatchItem) string {
	if it.VehicleKey != "" {
		return it.VehicleKey
	}
	return ""
}

func (p *Publisher) flushItems(ctx context.Context, items []SnapshotBatchItem) {
	if len(items) == 0 || p.publishBatch == nil || ctx.Err() != nil {
		return
	}
	filtered := make([]SnapshotBatchItem, 0, len(items))
	msgs := make([][]byte, 0, len(items))

	p.mu.Lock()
	activeFn := p.activeGen
	for _, it := range items {
		k := itemKey(it)
		if k == "" {
			continue
		}
		if p.isRetiredLocked(k, it.SessionGen) {
			continue
		}
		if activeFn != nil && it.SessionGen > 0 {
			if liveGen, alive := activeFn(k); !alive || liveGen != it.SessionGen {
				continue
			}
		}
		if cur, ok := p.lastConfirmed[k]; ok {
			if it.SessionGen > 0 && cur.SessionGen > it.SessionGen {
				continue
			}
			if cur.SessionGen == it.SessionGen && it.Rev <= cur.Rev {
				continue
			}
		}
		filtered = append(filtered, it)
		msgs = append(msgs, it.Payload)
	}
	p.mu.Unlock()

	if len(msgs) == 0 {
		return
	}
	if err := p.publishBatch(ctx, p.subject, msgs); err != nil {
		if ctx.Err() == nil {
			p.onError()
		}
		return
	}

	p.mu.Lock()
	activeFn = p.activeGen
	for _, it := range filtered {
		k := itemKey(it)
		if p.isRetiredLocked(k, it.SessionGen) {
			continue
		}
		if activeFn != nil && it.SessionGen > 0 {
			if liveGen, alive := activeFn(k); !alive || liveGen != it.SessionGen {
				continue
			}
		}
		cur, ok := p.lastConfirmed[k]
		if ok && it.SessionGen > 0 && cur.SessionGen > it.SessionGen {
			continue
		}
		if !ok || cur.SessionGen != it.SessionGen || it.Rev > cur.Rev {
			p.lastConfirmed[k] = ConfirmedRevision{
				SessionGen: it.SessionGen,
				Rev:        it.Rev,
			}
		}
	}
	p.mu.Unlock()
}
