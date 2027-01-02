package control

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/boxbotix/bbops/internal/mavlink"
	"github.com/boxbotix/bbops/internal/uxsvocab"
	"github.com/c360studio/semengine/pkg/lifecycle"
)

const (
	// DefaultTeleopLeaseTTL expires silent #84 browser velocity streams within < 250ms,
	// strictly ahead of bbnav CommandMux's 300ms companion deadman clamp.
	DefaultTeleopLeaseTTL = 240 * time.Millisecond

	// DefaultTickInterval drives lease-expiry and command-timeout checks.
	DefaultTickInterval = 25 * time.Millisecond

	// DefaultGCSHeartbeatInterval is the 1 Hz outbound MAV_TYPE_GCS liveness cadence.
	DefaultGCSHeartbeatInterval = time.Second

	// DefaultCommandAckTimeout is the non-retrying #77 COMMAND_ACK wait bound on standard/SITL links.
	DefaultCommandAckTimeout = 1500 * time.Millisecond

	// DefaultSupervisoryAckTimeout is the non-retrying #77 COMMAND_ACK wait bound on mesh-supervisory links.
	DefaultSupervisoryAckTimeout = 3500 * time.Millisecond

	// DefaultSigningHoldoff enforces bbnav's 5-second post-connect / link-restoration warmup
	// holdoff on signed start/mode/non-zero velocity commands while adding zero delay to
	// otherwise eligible disarm, hold-position, and stop requests.
	DefaultSigningHoldoff = 5 * time.Second

	maxStoppedSessionsPerVehicle = 64
)

// TargetSource provides atomic per-sysid pinned peer and safety snapshots.
type TargetSource interface {
	ActuationTarget(sysid uint8) (mavlink.ActuationTarget, bool)
}

// KeyedTargetSource extends TargetSource with canonical `(endpoint, sysid)` `<vkey>`
// lookups across multi-vehicle peers sharing the same sysid (`*mavlink.Tracker`, `*mavlink.Component`).
type KeyedTargetSource interface {
	TargetSource
	ActuationTargetByKey(keyOrEntityID string) (mavlink.ActuationTarget, bool)
	ActuationTargetsForSysID(sysid uint8) []mavlink.ActuationTarget
}

// SigningStatusSource optionally exposes link-wide signing state and all admitted
// targets so GET /control/status works even before the first vehicle connects.
type SigningStatusSource interface {
	SigningActive() bool
	ActuationTargets() []mavlink.ActuationTarget
}

// StationIdentitySource optionally exposes the effective outbound station GCS sysid (`1..=255`).
type StationIdentitySource interface {
	GCSSysID() uint8
}

// VehicleControlStatus reports authoritative host-computed signing holdoff and clock-lock
// status for a single admitted `(endpoint, sysid)` vehicle.
type VehicleControlStatus struct {
	VehicleID          string `json:"vehicle_id,omitempty"`
	EntityID           string `json:"entity_id,omitempty"`
	Endpoint           string `json:"endpoint,omitempty"`
	SysID              uint8  `json:"sysid"`
	SigningActive      bool   `json:"signing_active"`
	ClockSyncLocked    bool   `json:"clock_sync_locked"`
	LinkLost           bool   `json:"link_lost"`
	HoldoffRemainingMs int64  `json:"holdoff_remaining_ms"`
}

// StatusResult is the JSON payload returned by GET /control/status.
type StatusResult struct {
	SigningActive bool                   `json:"signing_active"`
	HoldoffMs     int64                  `json:"holdoff_ms"`
	ServerNowMs   int64                  `json:"server_now_ms"`
	Vehicles      []VehicleControlStatus `json:"vehicles"`
}

// ObservationResolver optionally resolves a vehicle observation (optional obsRev,
// authorityEpoch, and UTC observedMs) to a host-monotonic observation revision (`*mavlink.Tracker`).
type ObservationResolver interface {
	ResolveObservation(sysid uint8, obsRev, authorityEpoch uint64, observedMs int64) (uint64, bool)
}

// KeyedObservationResolver extends ObservationResolver with canonical `<vkey>` observation lookups.
type KeyedObservationResolver interface {
	ObservationResolver
	ResolveObservationByKey(keyOrEntityID string, obsRev, authorityEpoch uint64, observedMs int64) (uint64, bool)
}

// FrameSender transmits a single MAVLink v2 frame to a pinned peer UDP endpoint.
type FrameSender interface {
	SendFrame(frame mavcodec.Frame, peer netip.AddrPort) error
}

// RecoverableCommandStore persists discrete CommandEntity creations, revision-fenced CAS transitions,
// atomic displacement persistence, owner-neutral consumed-ACK pool updates, and authoritative
// full-history reads for restart recovery and ambiguity preservation (`pr58-control-simplification D1`).
type RecoverableCommandStore interface {
	Create(ctx context.Context, cmd *CommandEntity) error
	Transition(ctx context.Context, entityID, newPhase, note string, source lifecycle.TransitionSource, ackResult int, detail string, updatedMs int64) error
	TransitionDisplaced(ctx context.Context, entityID, newPhase, note string, source lifecycle.TransitionSource, ackResult int, detail string, updatedMs int64) error
	RecordConsumedAck(ctx context.Context, entityID string, ackAccounted, ackPoolMask int) error
	RecordDisplaced(ctx context.Context, entityID string) error
	Get(ctx context.Context, entityID string) (*CommandEntity, error)
	ListCommands(ctx context.Context) ([]CommandEntity, error)
	ListNonTerminal(ctx context.Context) ([]CommandEntity, error)
}

// LifecycleStore adapts semengine/pkg/lifecycle.Manager to RecoverableCommandStore (`OQ2 Option A`).
type LifecycleStore struct {
	mgr *lifecycle.Manager
}

var _ RecoverableCommandStore = (*LifecycleStore)(nil)

// NewLifecycleStore registers the uxs-command workflow on mgr and returns a CAS-backed LifecycleStore.
func NewLifecycleStore(mgr *lifecycle.Manager) (*LifecycleStore, error) {
	if err := RegisterWorkflow(mgr); err != nil {
		return nil, err
	}
	return &LifecycleStore{mgr: mgr}, nil
}

// Create persists a newly dispatched pending CommandEntity into ENTITY_STATES.
func (s *LifecycleStore) Create(ctx context.Context, cmd *CommandEntity) error {
	if cmd == nil {
		return errors.New("control: nil CommandEntity")
	}
	cp := *cmd
	return s.mgr.Create(ctx, &cp)
}

// Transition executes a revision-fenced CAS phase transition and triple patch on entityID.
func (s *LifecycleStore) Transition(
	ctx context.Context,
	entityID, newPhase, note string,
	source lifecycle.TransitionSource,
	ackResult int,
	detail string,
	updatedMs int64,
) error {
	return s.transition(ctx, entityID, newPhase, note, source, ackResult, false, detail, updatedMs)
}

// TransitionDisplaced executes a revision-fenced CAS phase transition that atomically stamps
// uxs.command.displaced = 1 alongside the phase change so no intermediate durable snapshot loses displacement.
func (s *LifecycleStore) TransitionDisplaced(
	ctx context.Context,
	entityID, newPhase, note string,
	source lifecycle.TransitionSource,
	ackResult int,
	detail string,
	updatedMs int64,
) error {
	return s.transition(ctx, entityID, newPhase, note, source, ackResult, true, detail, updatedMs)
}

func (s *LifecycleStore) transition(
	ctx context.Context,
	entityID, newPhase, note string,
	source lifecycle.TransitionSource,
	ackResult int,
	displaced bool,
	detail string,
	updatedMs int64,
) error {
	return s.mgr.TransitionWith(ctx, WorkflowName, entityID, newPhase, source, note, func(p lifecycle.Participant) error {
		ce, ok := p.(*CommandEntity)
		if !ok {
			return fmt.Errorf("control: unexpected participant type %T", p)
		}
		ce.AckResult = ackResult
		if ackResult >= 0 {
			ce.AckAccounted = 1
			ce.AckPoolMask |= ackPoolFormatV2Bit
			if ackResult < 28 {
				ce.AckPoolMask |= 1 << uint(ackResult)
			}
		}
		if displaced {
			ce.Displaced = DisplacedBroken
		}
		ce.Detail = detail
		ce.UpdatedMs = updatedMs
		return nil
	})
}

// RecordDisplaced executes a revision-fenced CAS triple update marking uxs.command.displaced = 1
// on an already-created CommandEntity without mutating its PhaseState or UpdatedMs transition timestamp.
func (s *LifecycleStore) RecordDisplaced(ctx context.Context, entityID string) error {
	return s.mgr.UpdateFromOperator(ctx, WorkflowName, entityID, map[string]any{
		"displaced": DisplacedBroken,
	})
}

// RecordConsumedAck executes a revision-fenced CAS triple update recording owner-neutral
// #77 COMMAND_ACK pool accounting on an already-created CommandEntity without mutating
// its PhaseState, UpdatedMs transition timestamp, or attributing AckResult to a specific command.
func (s *LifecycleStore) RecordConsumedAck(ctx context.Context, entityID string, ackAccounted, ackPoolMask int) error {
	return s.mgr.UpdateFromOperator(ctx, WorkflowName, entityID, map[string]any{
		"ack_accounted": ackAccounted,
		"ack_pool_mask": ackPoolMask,
	})
}

// Get reads the projected CommandEntity for entityID from ENTITY_STATES.
func (s *LifecycleStore) Get(ctx context.Context, entityID string) (*CommandEntity, error) {
	p, err := s.mgr.Get(ctx, WorkflowName, entityID)
	if err != nil {
		return nil, err
	}
	ce, ok := p.(*CommandEntity)
	if !ok {
		return nil, fmt.Errorf("control: unexpected participant type %T", p)
	}
	cp := *ce
	return &cp, nil
}

// ListCommands enumerates all CommandEntity records (active and terminal) in ENTITY_STATES.
func (s *LifecycleStore) ListCommands(ctx context.Context) ([]CommandEntity, error) {
	items, err := s.mgr.List(ctx, WorkflowName, lifecycle.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]CommandEntity, 0, len(items))
	for _, p := range items {
		ce, ok := p.(*CommandEntity)
		if !ok || ce == nil {
			continue
		}
		out = append(out, *ce)
	}
	return out, nil
}

// ListNonTerminal enumerates non-terminal CommandEntity records (`pending`, `commit_unknown`) in ENTITY_STATES.
func (s *LifecycleStore) ListNonTerminal(ctx context.Context) ([]CommandEntity, error) {
	items, err := s.mgr.List(ctx, WorkflowName, lifecycle.ListOptions{Active: true})
	if err != nil {
		return nil, err
	}
	out := make([]CommandEntity, 0, len(items))
	for _, p := range items {
		ce, ok := p.(*CommandEntity)
		if !ok || ce == nil {
			continue
		}
		out = append(out, *ce)
	}
	return out, nil
}

// ControlError classifies deterministic safety-gate, validation, and transport refusals.
type ControlError struct {
	Status  int
	Code    string
	Message string
}

func (e *ControlError) Error() string {
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// CommandRequest is the inbound operator command payload for POST /control/command.
type CommandRequest struct {
	VehicleID string  `json:"vehicle_id,omitempty"`
	SysID     uint8   `json:"sysid,omitempty"`
	Action    string  `json:"action"`
	Param1    float64 `json:"param1"`
	Param2    float64 `json:"param2,omitempty"`
	Param3    float64 `json:"param3,omitempty"`

	decodedFromJSON bool
	hasParam1       bool
	rawParam1       string
	hasParam2       bool
	rawParam2       string
}

// CommandResult is returned synchronously by SubmitCommand once the single non-retrying
// #76 COMMAND_LONG datagram is sent and the pending CommandEntity is created.
type CommandResult struct {
	CommandID string `json:"command_id"`
	VehicleID string `json:"vehicle_id,omitempty"`
	EntityID  string `json:"entity_id,omitempty"`
	Endpoint  string `json:"endpoint,omitempty"`
	SysID     uint8  `json:"sysid"`
	CmdID     uint16 `json:"cmd_id"`
	Action    string `json:"action"`
	Phase     string `json:"phase"`
	AckResult int    `json:"ack_result"`
	Detail    string `json:"detail"`
	IssuedMs  int64  `json:"issued_ms"`
}

// TeleopRequest is the inbound 10-30 Hz velocity setpoint or stop payload for POST /control/teleop.
type TeleopRequest struct {
	VehicleID            string  `json:"vehicle_id,omitempty"`
	SysID                uint8   `json:"sysid,omitempty"`
	Session              string  `json:"session,omitempty"`
	Seq                  uint64  `json:"seq,omitempty"`
	Frame                string  `json:"frame,omitempty"`
	Vx                   float64 `json:"vx"`
	Vy                   float64 `json:"vy"`
	Vz                   float64 `json:"vz"`
	YawRate              float64 `json:"yaw_rate"`
	Engage               bool    `json:"engage,omitempty"`
	Stop                 bool    `json:"stop,omitempty"`
	ObservedMs           int64   `json:"observed_ms,omitempty"`
	ObservationRev       uint64  `json:"observation_rev,omitempty"`
	AuthorityIncarnation string  `json:"authority_incarnation,omitempty"`
	AuthorityEpoch       uint64  `json:"authority_epoch,omitempty"`
}

// TeleopResult reports lease state after processing a POST /control/teleop request.
type TeleopResult struct {
	VehicleID   string `json:"vehicle_id,omitempty"`
	EntityID    string `json:"entity_id,omitempty"`
	Endpoint    string `json:"endpoint,omitempty"`
	SysID       uint8  `json:"sysid"`
	LeaseActive bool   `json:"lease_active"`
	ExpiresMs   int64  `json:"expires_ms,omitempty"`
}

// Options configures a control.Service instance.
type Options struct {
	Org                   string
	Platform              string
	GCSSysID              uint8
	Targets               TargetSource
	Sender                FrameSender
	Store                 RecoverableCommandStore
	Logger                *slog.Logger
	Now                   func() time.Time
	MonoNow               func() time.Time
	TeleopLeaseTTL        time.Duration
	TickInterval          time.Duration
	GCSHeartbeatInterval  time.Duration
	CommandAckTimeout     time.Duration
	SupervisoryAckTimeout time.Duration
	MissionRetryInterval  time.Duration
	MissionStepTimeout    time.Duration
}

type teleopLease struct {
	vkey               string
	sysid              uint8
	sessionGen         uint64
	peer               netip.AddrPort
	coordFrame         uint8
	session            string
	lastSeq            uint64
	engagedObsRev      uint64
	engagedObsMs       int64
	engagedEpoch       uint64
	engagedIncarnation string
	expiresAt          time.Time
}

type preemptRecoveryState struct {
	latched             bool
	preemptedAtMs       int64
	preemptEpoch        uint64
	preemptObsRev       uint64
	recoveryReady       bool
	recoveryObservedMs  int64
	recoveryObsRev      uint64
	recoveryEpoch       uint64
	recoveryIncarnation string
}

type stoppedSessionRing struct {
	order []string
	set   map[string]struct{}
}

func (r *stoppedSessionRing) add(session string) {
	if session == "" {
		return
	}
	if r.set == nil {
		r.set = make(map[string]struct{})
	}
	if _, exists := r.set[session]; exists {
		return
	}
	if len(r.order) >= maxStoppedSessionsPerVehicle {
		evict := r.order[0]
		r.order = r.order[1:]
		delete(r.set, evict)
	}
	r.order = append(r.order, session)
	r.set[session] = struct{}{}
}

func (r *stoppedSessionRing) contains(session string) bool {
	if session == "" || r == nil || r.set == nil {
		return false
	}
	_, ok := r.set[session]
	return ok
}

type cmdKey struct {
	sysid uint8
	cmdID uint16
	peer  netip.AddrPort
}

type cmdDispatchState uint8

const (
	dispatchReserved cmdDispatchState = iota
	dispatchSending
	dispatchSent
)

type ackReceiptMeta struct {
	fromTracker   bool
	linkEpoch     uint64
	packetOrder   uint64
	ackOrder      uint64
	seqGapCount   uint64
	signingActive bool
}

type earlyCommandAck struct {
	peer       netip.AddrPort
	seq        uint8
	hasSeq     bool
	uncertain  bool
	meta       ackReceiptMeta
	ack        mavcodec.CommandAck
	observedAt time.Time
}

type serviceAckSlot struct {
	active      bool
	ack         mavcodec.CommandAck
	streamOrder uint64
}

type directSeqTracker struct {
	hasSeq           bool
	lastSeq          uint8
	pos              uint64
	hasPendingGap    bool
	pendingGapSeq    uint8
	pendingGapDelta  uint8
	pendingGapHasAck bool
	pendingGapAck    mavcodec.CommandAck
}

func (d *directSeqTracker) evaluate(seq uint8, msg mavcodec.CommandAck, baseOrder uint64, slots *[256]serviceAckSlot) (candOrder uint64, recordSlot, isDup, uncertain bool) {
	prev := slots[seq]
	if !d.hasSeq {
		d.hasSeq = true
		d.lastSeq = seq
		d.pos = 1
		d.hasPendingGap = false
		d.pendingGapHasAck = false
		return baseOrder + 1, true, false, false
	}
	if d.hasPendingGap {
		gapStep := uint8(seq - d.pendingGapSeq)
		if gapStep >= 1 && gapStep <= 64 {
			gapRel := d.pos + uint64(d.pendingGapDelta)
			if d.pendingGapHasAck {
				slots[d.pendingGapSeq] = serviceAckSlot{
					active:      true,
					ack:         d.pendingGapAck,
					streamOrder: baseOrder + gapRel,
				}
			}
			nextRel := gapRel + uint64(gapStep)
			cand := baseOrder + nextRel
			dup := prev.active && prev.ack == msg &&
				(cand <= prev.streamOrder || cand-prev.streamOrder < 256)
			d.hasPendingGap = false
			d.pendingGapHasAck = false
			if !dup {
				d.pos = nextRel
				d.lastSeq = seq
			}
			return cand, !dup, dup, false
		}
		if gapStep == 0 {
			fwdOrder := baseOrder + d.pos + uint64(d.pendingGapDelta)
			if d.pendingGapHasAck && d.pendingGapAck == msg {
				return fwdOrder, false, true, false
			}
			if prev.active && prev.ack == msg {
				if fwdOrder <= prev.streamOrder || fwdOrder-prev.streamOrder < 256 {
					return fwdOrder, false, true, false
				}
				d.pendingGapHasAck = true
				d.pendingGapAck = msg
				return fwdOrder, false, false, true
			}
			d.pendingGapHasAck = true
			d.pendingGapAck = msg
			return fwdOrder, false, false, false
		}
		d.hasPendingGap = false
		d.pendingGapHasAck = false
	}
	delta := uint8(seq - d.lastSeq)
	if delta == 0 {
		cand := baseOrder + d.pos
		dup := prev.active && prev.ack == msg &&
			(cand <= prev.streamOrder || cand-prev.streamOrder < 256)
		return cand, !dup, dup, false
	}
	if delta <= 64 {
		nextRel := d.pos + uint64(delta)
		cand := baseOrder + nextRel
		dup := prev.active && prev.ack == msg &&
			(cand <= prev.streamOrder || cand-prev.streamOrder < 256)
		if !dup {
			d.pos = nextRel
			d.lastSeq = seq
		}
		return cand, !dup, dup, false
	}
	if delta <= 128 {
		fwdOrder := baseOrder + d.pos + uint64(delta)
		if prev.active && prev.ack == msg {
			if fwdOrder <= prev.streamOrder || fwdOrder-prev.streamOrder < 256 {
				return fwdOrder, false, true, false
			}
			d.hasPendingGap = true
			d.pendingGapSeq = seq
			d.pendingGapDelta = delta
			d.pendingGapHasAck = true
			d.pendingGapAck = msg
			return fwdOrder, false, false, true
		}
		d.hasPendingGap = true
		d.pendingGapSeq = seq
		d.pendingGapDelta = delta
		d.pendingGapHasAck = true
		d.pendingGapAck = msg
		return fwdOrder, false, false, false
	}
	back := uint64(uint8(d.lastSeq - seq))
	rel := uint64(1)
	if d.pos > back {
		rel = d.pos - back
	}
	cand := baseOrder + rel
	dup := prev.active && prev.ack == msg &&
		(cand <= prev.streamOrder || cand-prev.streamOrder < 256)
	return cand, !dup, dup, false
}

const (
	legacyAckPoolDisplacedBit = 1 << 27
	legacyAckPoolResultMask   = (1 << 27) - 1
	ackPoolWrapHeldBit        = 1 << 28
	ackPoolWrapSettledBit     = 1 << 29
	ackPoolFormatV2Bit        = 1 << 30
	ackPoolResultMask         = (1 << 28) - 1
)

func poolMaskForCmd(mask uint64, accounted, wrapHeld bool) int {
	pm := int(mask) & ackPoolResultMask
	if accounted || wrapHeld {
		pm |= ackPoolFormatV2Bit
	}
	if wrapHeld {
		pm |= ackPoolWrapHeldBit
	}
	return pm
}

type ackMetaState struct {
	sysid        uint8
	issuedMs     int64
	ackAccounted int
	ackPoolMask  int
	displaced    int
	terminal     bool
}

type inFlightCommand struct {
	entityID            string
	vkey                string
	sessionGen          uint64
	orderSeq            uint64
	sysid               uint8
	cmdID               uint16
	action              string
	issuedPeer          netip.AddrPort
	issuedTargetID      string
	issuedDomain        string
	issuedIncarnation   string
	issuedLinkTier      string
	issuedFromTracker   bool
	issuedLinkEpoch     uint64
	issuedPacketOrder   uint64
	issuedSeqGapCount   uint64
	issuedSigningActive bool
	fromRecovery        bool
	sitlOnly            bool
	targetDisplaced     bool
	dispatch            cmdDispatchState
	abortedNote         string
	abortedDetail       string
	phase               string
	ackResult           int
	detail              string
	ackAccounted        bool
	ackAmbiguous        bool
	wrapReceiptHeld     bool
	ackDeadline         time.Time
	earlyAcks           []earlyCommandAck
}

func (c *inFlightCommand) poolKey() cmdKey {
	return cmdKey{
		sysid: c.sysid,
		cmdID: c.cmdID,
		peer:  c.issuedPeer,
	}
}

type pendingCommandWrite struct {
	entityID     string
	sysid        uint8
	issuedMs     int64
	ackOnly      bool
	displaced    bool
	phase        string
	note         string
	source       lifecycle.TransitionSource
	ackResult    int
	ackAccounted int
	ackPoolMask  int
	detail       string
	updatedMs    int64
}

type retiredControlSession struct {
	key string
	gen uint64
}

type sessionEgressGate struct {
	ch   chan struct{}
	refs int
}

// Service enforces UXS safety gates, non-retrying #76 -> #77 discrete actuation,
// lease-bound #84 velocity teleop, 1 Hz GCS heartbeats, and instant preemption.
type Service struct {
	org                   string
	platform              string
	gcsSysID              uint8
	bootNonce             string
	targets               TargetSource
	sender                FrameSender
	store                 RecoverableCommandStore
	logger                *slog.Logger
	nowFn                 func() time.Time
	monoNowFn             func() time.Time
	bootTime              time.Time
	teleopTTL             time.Duration
	tickInterval          time.Duration
	gcsHeartbeatInterval  time.Duration
	commandAckTimeout     time.Duration
	supervisoryAckTimeout time.Duration
	missionRetryInterval  time.Duration
	missionStepTimeout    time.Duration

	seqCounter atomic.Uint32
	cmdCounter atomic.Uint64
	recovered  atomic.Bool

	// Lock hierarchy: sessionEgressGate.mu (per-vkey) -> mu; recoverMu -> mu; persistMu -> mu.
	// egressGateMu is a short-held leaf lock managing ref-counted sessionEgressGate entries.
	// Never acquire acquireEgressGate, recoverMu, or persistMu while holding mu, and never call
	// ensureRecovered or flushPendingWrites while holding a sessionEgressGate.
	egressGateMu sync.Mutex
	egressGates  map[string]*sessionEgressGate
	recoverMu    sync.Mutex
	persistMu    sync.Mutex

	mu                      sync.Mutex
	expiringKeys            map[string]bool
	gcsSendingKeys          map[string]bool
	sessionGen              map[string]uint64
	retiredGenRing          [mavlink.MaxVehicleSessions]retiredControlSession
	retiredGenIdx           int
	authEpoch               map[string]uint64
	leases                  map[string]*teleopLease
	stoppedSessions         map[string]*stoppedSessionRing
	preemptState            map[string]*preemptRecoveryState
	minEngageObsRev         map[string]uint64
	minEngageObsMs          map[string]int64
	lastObsIncarnation      map[string]string
	inFlight                map[string]*inFlightCommand
	openContinuity          map[string]*inFlightCommand
	unackedCount            map[cmdKey]int
	wrapAckCredit           map[cmdKey]int
	wrapCreditIDs           map[cmdKey][]string
	unackedDetachedIDs      map[cmdKey][]string
	ambiguousSlotIDs        map[cmdKey][]string
	persistedAckMeta        map[string]ackMetaState
	seenAckFrames           map[string]*[256]serviceAckSlot
	directAckSeq            map[string]directSeqTracker
	lastSeenTrackerAckOrder map[string]uint64
	lastSeenTrackerAckSeq   map[string]uint64
	lastAckIncarnation      map[string]string
	lastAckLinkEpoch        map[string]uint64
	lastAckPeer             map[string]netip.AddrPort
	seenAckResultMask       map[cmdKey]uint64
	seenAckResultMaskBySeq  map[cmdKey]*[256]uint64
	preResetAckResultMask   map[cmdKey]uint64
	surplusAckTainted       map[cmdKey]bool
	dispatchedInBoot        map[cmdKey]bool
	pendingWrites           map[string]pendingCommandWrite
	lastGCSHB               map[string]time.Time
	// shortcut: initializes uncommanded/pre-restart SITL drift to [0, 0] because bbstack@327a2f15 MAV_CMD_USER_1 lacks an unchanged-drift wire sentinel, upgrade when #160 lands
	sitlDrift       map[string][2]float32
	activeMissions  map[string]*missionTransferOp
	missionSessions map[string]*missionSessionState

	leaseWake   chan struct{}
	persistWake chan struct{}

	runMu     sync.Mutex
	runCancel context.CancelFunc
	leaseWG   sync.WaitGroup
	cmdWG     sync.WaitGroup
}

func newBootNonce() string {
	var raw [6]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return strconv.FormatUint(uint64(time.Now().UnixNano()), 16)
	}
	return hex.EncodeToString(raw[:])
}

func isNilStore(store RecoverableCommandStore) bool {
	if store == nil {
		return true
	}
	v := reflect.ValueOf(store)
	switch v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return v.IsNil()
	default:
		return false
	}
}

// NewService validates opts and constructs an unstarted control.Service.
func NewService(opts Options) (*Service, error) {
	if err := RegisterVocab(); err != nil {
		return nil, err
	}
	org := strings.TrimSpace(opts.Org)
	if org == "" {
		org = "boxbotix"
	}
	platform := strings.TrimSpace(opts.Platform)
	if platform == "" {
		platform = "bbops"
	}
	if _, err := CommandEntityID(org, platform, "initcheck"); err != nil {
		return nil, err
	}
	if opts.Targets == nil {
		return nil, errors.New("control: Targets is required")
	}
	if opts.Sender == nil {
		return nil, errors.New("control: Sender is required")
	}
	if isNilStore(opts.Store) {
		return nil, errors.New("control: Store is required")
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	monoNowFn := opts.MonoNow
	if monoNowFn == nil {
		monoNowFn = nowFn
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	teleopTTL := opts.TeleopLeaseTTL
	if teleopTTL <= 0 {
		teleopTTL = DefaultTeleopLeaseTTL
	}
	if teleopTTL >= 250*time.Millisecond {
		return nil, fmt.Errorf("control: TeleopLeaseTTL (%v) must be < 250ms", teleopTTL)
	}
	tickInterval := opts.TickInterval
	if tickInterval <= 0 {
		tickInterval = DefaultTickInterval
	}
	gcsHB := opts.GCSHeartbeatInterval
	if gcsHB <= 0 {
		gcsHB = DefaultGCSHeartbeatInterval
	}
	ackTimeout := opts.CommandAckTimeout
	if ackTimeout <= 0 {
		ackTimeout = DefaultCommandAckTimeout
	}
	supAckTimeout := opts.SupervisoryAckTimeout
	if supAckTimeout <= 0 {
		supAckTimeout = DefaultSupervisoryAckTimeout
	}
	missionRetry := opts.MissionRetryInterval
	if missionRetry <= 0 {
		missionRetry = DefaultMissionRetryInterval
	}
	missionTimeout := opts.MissionStepTimeout
	if missionTimeout <= 0 {
		missionTimeout = DefaultMissionStepTimeout
	}

	return &Service{
		org:                     org,
		platform:                platform,
		gcsSysID:                opts.GCSSysID,
		bootNonce:               newBootNonce(),
		targets:                 opts.Targets,
		sender:                  opts.Sender,
		store:                   opts.Store,
		logger:                  logger,
		nowFn:                   nowFn,
		monoNowFn:               monoNowFn,
		bootTime:                nowFn(),
		teleopTTL:               teleopTTL,
		tickInterval:            tickInterval,
		gcsHeartbeatInterval:    gcsHB,
		commandAckTimeout:       ackTimeout,
		supervisoryAckTimeout:   supAckTimeout,
		missionRetryInterval:    missionRetry,
		missionStepTimeout:      missionTimeout,
		expiringKeys:            make(map[string]bool),
		gcsSendingKeys:          make(map[string]bool),
		egressGates:             make(map[string]*sessionEgressGate),
		sessionGen:              make(map[string]uint64),
		authEpoch:               make(map[string]uint64),
		leases:                  make(map[string]*teleopLease),
		stoppedSessions:         make(map[string]*stoppedSessionRing),
		preemptState:            make(map[string]*preemptRecoveryState),
		minEngageObsRev:         make(map[string]uint64),
		minEngageObsMs:          make(map[string]int64),
		lastObsIncarnation:      make(map[string]string),
		inFlight:                make(map[string]*inFlightCommand),
		openContinuity:          make(map[string]*inFlightCommand),
		unackedCount:            make(map[cmdKey]int),
		wrapAckCredit:           make(map[cmdKey]int),
		wrapCreditIDs:           make(map[cmdKey][]string),
		unackedDetachedIDs:      make(map[cmdKey][]string),
		ambiguousSlotIDs:        make(map[cmdKey][]string),
		persistedAckMeta:        make(map[string]ackMetaState),
		seenAckFrames:           make(map[string]*[256]serviceAckSlot),
		directAckSeq:            make(map[string]directSeqTracker),
		lastSeenTrackerAckOrder: make(map[string]uint64),
		lastSeenTrackerAckSeq:   make(map[string]uint64),
		lastAckIncarnation:      make(map[string]string),
		lastAckLinkEpoch:        make(map[string]uint64),
		lastAckPeer:             make(map[string]netip.AddrPort),
		seenAckResultMask:       make(map[cmdKey]uint64),
		seenAckResultMaskBySeq:  make(map[cmdKey]*[256]uint64),
		preResetAckResultMask:   make(map[cmdKey]uint64),
		surplusAckTainted:       make(map[cmdKey]bool),
		dispatchedInBoot:        make(map[cmdKey]bool),
		pendingWrites:           make(map[string]pendingCommandWrite),
		lastGCSHB:               make(map[string]time.Time),
		sitlDrift:               make(map[string][2]float32),
		activeMissions:          make(map[string]*missionTransferOp),
		missionSessions:         make(map[string]*missionSessionState),
		leaseWake:               make(chan struct{}, 1),
		persistWake:             make(chan struct{}, 1),
	}, nil
}

// Start launches decoupled real-time lease-deadman scheduling and background command persistence loops.
func (s *Service) Start(ctx context.Context) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	s.ensureRecovered(ctx)

	s.runMu.Lock()
	defer s.runMu.Unlock()
	if s.runCancel != nil {
		return nil
	}
	runCtx, cancel := context.WithCancel(context.Background())
	s.runCancel = cancel

	leaseTick := s.tickInterval
	if leaseTick > 10*time.Millisecond {
		leaseTick = 10 * time.Millisecond
	}

	// Real-time deadman & GCS heartbeat loop: strictly decoupled from CommandStore I/O.
	s.leaseWG.Add(1)
	go func() {
		defer s.leaseWG.Done()
		ticker := time.NewTicker(leaseTick)
		defer ticker.Stop()
		var timer *time.Timer
		defer func() {
			if timer != nil {
				timer.Stop()
			}
		}()

		for {
			var timerCh <-chan time.Time
			if nextExpiry, ok := s.nextLeaseExpiry(); ok {
				wait := nextExpiry.Sub(s.nowFn())
				if wait < 0 {
					wait = 0
				}
				if timer == nil {
					timer = time.NewTimer(wait)
				} else {
					if !timer.Stop() {
						select {
						case <-timer.C:
						default:
						}
					}
					timer.Reset(wait)
				}
				timerCh = timer.C
			}

			select {
			case <-runCtx.Done():
				return
			case <-s.leaseWake:
				s.advanceRealtime(s.nowFn(), true)
			case <-timerCh:
				s.advanceRealtime(s.nowFn(), true)
			case <-ticker.C:
				s.advanceRealtime(s.nowFn(), true)
			}
		}
	}()

	// Command timeout, heartbeat reconciliation, and durable transition retry loop.
	s.cmdWG.Add(1)
	go func() {
		defer s.cmdWG.Done()
		ticker := time.NewTicker(s.tickInterval)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-s.persistWake:
				s.flushPendingWrites(runCtx)
			case <-ticker.C:
				s.advanceCommands(runCtx, s.nowFn())
			}
		}
	}()

	return nil
}

// Stop cancels background loops and waits for completion.
func (s *Service) Stop(ctx context.Context) error {
	s.runMu.Lock()
	cancel := s.runCancel
	s.runCancel = nil
	s.runMu.Unlock()
	if cancel != nil {
		cancel()
	}
	done := make(chan struct{})
	go func() {
		s.leaseWG.Wait()
		s.cmdWG.Wait()
		close(done)
	}()
	if ctx == nil {
		<-done
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) signalLeaseWake() {
	select {
	case s.leaseWake <- struct{}{}:
	default:
	}
}

func (s *Service) signalPersistWake() {
	select {
	case s.persistWake <- struct{}{}:
	default:
	}
}

func (s *Service) nextLeaseExpiry() (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var earliest time.Time
	for vkey, lease := range s.leases {
		if s.expiringKeys[vkey] {
			continue
		}
		if earliest.IsZero() || lease.expiresAt.Before(earliest) {
			earliest = lease.expiresAt
		}
	}
	return earliest, !earliest.IsZero()
}

func (s *Service) effectiveGCSSysID() uint8 {
	if s.gcsSysID >= mavlink.MinGCSSysID {
		return s.gcsSysID
	}
	if src, ok := s.targets.(StationIdentitySource); ok {
		if id := src.GCSSysID(); id >= mavlink.MinGCSSysID {
			return id
		}
	}
	if src, ok := s.sender.(StationIdentitySource); ok {
		if id := src.GCSSysID(); id >= mavlink.MinGCSSysID {
			return id
		}
	}
	return mavcodec.GCSSystemID
}

func canonicalVehicleKey(sysid uint8, peer netip.AddrPort, target mavlink.ActuationTarget) string {
	if target.VehicleKey != "" {
		return target.VehicleKey
	}
	ap := peer
	if !ap.IsValid() {
		ap = target.PeerAddr
	}
	if ap.IsValid() {
		if vk, err := uxsvocab.FormatVehicleKey(ap, sysid); err == nil {
			return vk
		}
	}
	if target.EntityID != "" {
		if parsed, err := uxsvocab.ParseVehicleEntityID(target.EntityID); err == nil && parsed.Key != "" {
			return parsed.Key
		}
	}
	return strconv.Itoa(int(sysid))
}

func commandVehicleKey(sysid uint8, peer netip.AddrPort, targetEntityID string) string {
	if peer.IsValid() {
		if vk, err := uxsvocab.FormatVehicleKey(peer, sysid); err == nil {
			return vk
		}
	}
	if targetEntityID != "" {
		if parsed, err := uxsvocab.ParseVehicleEntityID(targetEntityID); err == nil && parsed.HasEndpoint {
			return parsed.Key
		}
	}
	return ""
}

func (s *Service) lookupTargetForVehicleKey(vkey string, sysid uint8) (mavlink.ActuationTarget, bool) {
	if ks, ok := s.targets.(KeyedTargetSource); ok {
		if vkey != "" {
			return ks.ActuationTargetByKey(vkey)
		}
		return mavlink.ActuationTarget{}, false
	}
	tgt, ok := s.targets.ActuationTarget(sysid)
	if !ok {
		return mavlink.ActuationTarget{}, false
	}
	if vkey != "" {
		if parsed, err := uxsvocab.ParseVehicleKey(vkey); err == nil && parsed.HasEndpoint {
			if !tgt.PeerAddr.IsValid() || normalizeControlPeer(tgt.PeerAddr) != parsed.Endpoint {
				return mavlink.ActuationTarget{}, false
			}
		}
	}
	return tgt, true
}

func (s *Service) lookupPinnedRequestTarget(vkey string, sysid uint8) (mavlink.ActuationTarget, bool) {
	if ks, ok := s.targets.(KeyedTargetSource); ok {
		if vkey != "" {
			return ks.ActuationTargetByKey(vkey)
		}
		return mavlink.ActuationTarget{}, false
	}
	return s.targets.ActuationTarget(sysid)
}

func (s *Service) lookupAnyTargetForSysID(sysid uint8) (mavlink.ActuationTarget, bool) {
	if ks, ok := s.targets.(KeyedTargetSource); ok {
		all := ks.ActuationTargetsForSysID(sysid)
		if len(all) > 0 {
			return all[0], true
		}
		return mavlink.ActuationTarget{}, false
	}
	return s.targets.ActuationTarget(sysid)
}

func (s *Service) lookupCommandTarget(cmd *inFlightCommand) (mavlink.ActuationTarget, bool) {
	if cmd == nil {
		return mavlink.ActuationTarget{}, false
	}
	if !cmd.issuedPeer.IsValid() && cmd.vkey == "" {
		return s.lookupAnyTargetForSysID(cmd.sysid)
	}
	vk := cmd.vkey
	if vk == "" {
		vk = commandVehicleKey(cmd.sysid, cmd.issuedPeer, cmd.issuedTargetID)
	}
	return s.lookupTargetForVehicleKey(vk, cmd.sysid)
}

func (s *Service) resolveNewRequestTarget(rawVehicleID string, rawSysID uint8, forStop bool) (vkey string, sysid uint8, target mavlink.ActuationTarget, ok bool, err error) {
	trimmedID := strings.TrimSpace(rawVehicleID)
	sysid = rawSysID
	if trimmedID != "" {
		var (
			parsed   uxsvocab.VehicleIdentity
			parseErr error
		)
		if strings.Contains(trimmedID, ".") {
			parsed, parseErr = uxsvocab.ParseVehicleEntityID(trimmedID)
		} else {
			parsed, parseErr = uxsvocab.ParseVehicleKey(trimmedID)
		}
		if parseErr != nil || (parsed.Org != "" && (parsed.Org != s.org || parsed.Platform != s.platform)) {
			return "", 0, mavlink.ActuationTarget{}, false, &ControlError{
				Status:  http.StatusBadRequest,
				Code:    "invalid_vehicle_id",
				Message: fmt.Sprintf("invalid vehicle_id %q (expected canonical vehicle key or local 6-part uxs.vehicle entity ID)", rawVehicleID),
			}
		}
		if rawSysID != 0 && rawSysID != parsed.SysID {
			return "", 0, mavlink.ActuationTarget{}, false, &ControlError{
				Status:  http.StatusBadRequest,
				Code:    "invalid_vehicle_id",
				Message: fmt.Sprintf("vehicle_id %q sysid %d does not match request sysid %d", rawVehicleID, parsed.SysID, rawSysID),
			}
		}
		sysid = parsed.SysID
		if parsed.HasEndpoint {
			tgt, found := s.lookupTargetForVehicleKey(parsed.Key, sysid)
			return parsed.Key, sysid, tgt, found, nil
		}
	}

	if !isValidVehicleSysID(sysid) {
		return "", 0, mavlink.ActuationTarget{}, false, &ControlError{
			Status:  http.StatusBadRequest,
			Code:    "invalid_sysid",
			Message: fmt.Sprintf("sysid %d must be in range [1..254]", sysid),
		}
	}

	if ks, isKeyed := s.targets.(KeyedTargetSource); isKeyed {
		matches := ks.ActuationTargetsForSysID(sysid)
		if len(matches) > 1 {
			return "", sysid, mavlink.ActuationTarget{}, false, &ControlError{
				Status:  http.StatusConflict,
				Code:    "ambiguous_vehicle_sysid",
				Message: fmt.Sprintf("multiple admitted vehicles share sysid %d; specify vehicle_id", sysid),
			}
		}
		if len(matches) == 1 {
			tgt := matches[0]
			vk := canonicalVehicleKey(sysid, tgt.PeerAddr, tgt)
			return vk, sysid, tgt, true, nil
		}
		if forStop {
			s.mu.Lock()
			var leaseKey string
			leaseCount := 0
			for k, l := range s.leases {
				if l.sysid == sysid {
					leaseKey = k
					leaseCount++
				}
			}
			s.mu.Unlock()
			if leaseCount > 1 {
				return "", sysid, mavlink.ActuationTarget{}, false, &ControlError{
					Status:  http.StatusConflict,
					Code:    "ambiguous_vehicle_sysid",
					Message: fmt.Sprintf("multiple active teleop leases share sysid %d; specify vehicle_id", sysid),
				}
			}
			if leaseCount == 1 {
				return leaseKey, sysid, mavlink.ActuationTarget{}, false, nil
			}
		}
		return strconv.Itoa(int(sysid)), sysid, mavlink.ActuationTarget{}, false, nil
	}

	tgt, found := s.targets.ActuationTarget(sysid)
	if !found {
		if forStop {
			s.mu.Lock()
			var leaseKey string
			for k, l := range s.leases {
				if l.sysid == sysid {
					leaseKey = k
					break
				}
			}
			s.mu.Unlock()
			if leaseKey != "" {
				return leaseKey, sysid, mavlink.ActuationTarget{}, false, nil
			}
		}
		return strconv.Itoa(int(sysid)), sysid, mavlink.ActuationTarget{}, false, nil
	}
	vk := canonicalVehicleKey(sysid, tgt.PeerAddr, tgt)
	return vk, sysid, tgt, true, nil
}

func (s *Service) getOrCreateEgressGate(vkey string) *sessionEgressGate {
	s.egressGateMu.Lock()
	defer s.egressGateMu.Unlock()
	gate := s.egressGates[vkey]
	if gate == nil {
		ch := make(chan struct{}, 1)
		ch <- struct{}{}
		gate = &sessionEgressGate{ch: ch}
		s.egressGates[vkey] = gate
	}
	gate.refs++
	return gate
}

func (s *Service) releaseEgressGateRef(vkey string, gate *sessionEgressGate, unlockToken bool) {
	if unlockToken {
		gate.ch <- struct{}{}
	}
	s.egressGateMu.Lock()
	gate.refs--
	if gate.refs <= 0 && s.egressGates[vkey] == gate {
		delete(s.egressGates, vkey)
	}
	s.egressGateMu.Unlock()
}

func (s *Service) acquireEgressGate(vkey string) func() {
	gate := s.getOrCreateEgressGate(vkey)
	<-gate.ch
	var released atomic.Bool
	return func() {
		if !released.CompareAndSwap(false, true) {
			return
		}
		s.releaseEgressGateRef(vkey, gate, true)
	}
}

func (s *Service) acquireEgressGateWithContext(ctx context.Context, vkey string, abortCh <-chan error) (func(), error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	gate := s.getOrCreateEgressGate(vkey)
	if ctx == nil {
		select {
		case <-gate.ch:
		case err := <-abortCh:
			s.releaseEgressGateRef(vkey, gate, false)
			return nil, err
		}
	} else {
		select {
		case <-ctx.Done():
			s.releaseEgressGateRef(vkey, gate, false)
			return nil, ctx.Err()
		case err := <-abortCh:
			s.releaseEgressGateRef(vkey, gate, false)
			return nil, err
		case <-gate.ch:
		}
		if err := ctx.Err(); err != nil {
			s.releaseEgressGateRef(vkey, gate, true)
			return nil, err
		}
	}
	var released atomic.Bool
	return func() {
		if !released.CompareAndSwap(false, true) {
			return
		}
		s.releaseEgressGateRef(vkey, gate, true)
	}, nil
}

func (s *Service) isRetiredSessionLocked(vkey string, sessionGen uint64) bool {
	if vkey == "" || sessionGen == 0 {
		return false
	}
	if curGen := s.sessionGen[vkey]; curGen > sessionGen {
		return true
	}
	for i := range s.retiredGenRing {
		e := s.retiredGenRing[i]
		if e.gen == 0 {
			continue
		}
		if e.key == vkey && sessionGen <= e.gen {
			return true
		}
	}
	return false
}

func (s *Service) isSessionGenRetiredLocked(vkey string, sessionGen uint64, liveTarget mavlink.ActuationTarget, liveOK bool) bool {
	if vkey == "" || sessionGen == 0 {
		return false
	}
	if s.isRetiredSessionLocked(vkey, sessionGen) {
		return true
	}
	if _, isKeyed := s.targets.(KeyedTargetSource); isKeyed {
		if _, _, err := uxsvocab.ParseEndpointVehicleKey(vkey); err == nil {
			if !liveOK || (liveTarget.SessionGen > 0 && liveTarget.SessionGen != sessionGen) {
				return true
			}
		}
	}
	return false
}

func (s *Service) capturePreStopLease(rawVehicleID string, rawSysID uint8) (hadLease bool, leaseKey string, leaseGen uint64, leaseSession string) {
	trimmedID := strings.TrimSpace(rawVehicleID)
	var explicitKey string
	sysid := rawSysID
	if trimmedID != "" {
		var (
			parsed   uxsvocab.VehicleIdentity
			parseErr error
		)
		if strings.Contains(trimmedID, ".") {
			parsed, parseErr = uxsvocab.ParseVehicleEntityID(trimmedID)
		} else {
			parsed, parseErr = uxsvocab.ParseVehicleKey(trimmedID)
		}
		if parseErr != nil {
			return false, "", 0, ""
		}
		sysid = parsed.SysID
		if parsed.HasEndpoint {
			explicitKey = parsed.Key
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if explicitKey != "" {
		if l, ok := s.leases[explicitKey]; ok {
			return true, explicitKey, l.sessionGen, l.session
		}
		return false, explicitKey, 0, ""
	}
	if !isValidVehicleSysID(sysid) {
		return false, "", 0, ""
	}
	count := 0
	for k, l := range s.leases {
		if l.sysid == sysid {
			leaseKey = k
			leaseGen = l.sessionGen
			leaseSession = l.session
			count++
		}
	}
	if count == 1 {
		return true, leaseKey, leaseGen, leaseSession
	}
	return false, "", 0, ""
}

func (s *Service) observeSessionGenLocked(vkey string, sessionGen uint64) {
	if vkey == "" || sessionGen == 0 {
		return
	}
	cur := s.sessionGen[vkey]
	if cur > 0 && sessionGen > cur {
		s.retireTransientVehicleStateLocked(vkey, cur)
	}
	if sessionGen > s.sessionGen[vkey] {
		s.sessionGen[vkey] = sessionGen
	}
}

func (s *Service) retireTransientVehicleStateLocked(vkey string, maxGen uint64) {
	if vkey == "" {
		return
	}
	if cur := s.sessionGen[vkey]; maxGen > 0 && cur > maxGen {
		return
	}
	if maxGen > 0 {
		s.retiredGenRing[s.retiredGenIdx] = retiredControlSession{key: vkey, gen: maxGen}
		s.retiredGenIdx = (s.retiredGenIdx + 1) % len(s.retiredGenRing)
	}
	delete(s.sessionGen, vkey)
	delete(s.authEpoch, vkey)
	delete(s.leases, vkey)
	delete(s.stoppedSessions, vkey)
	delete(s.preemptState, vkey)
	delete(s.minEngageObsRev, vkey)
	delete(s.minEngageObsMs, vkey)
	delete(s.lastObsIncarnation, vkey)
	delete(s.seenAckFrames, vkey)
	delete(s.directAckSeq, vkey)
	delete(s.lastSeenTrackerAckOrder, vkey)
	delete(s.lastSeenTrackerAckSeq, vkey)
	delete(s.lastAckIncarnation, vkey)
	delete(s.lastAckLinkEpoch, vkey)
	delete(s.lastAckPeer, vkey)
	delete(s.lastGCSHB, vkey)
	delete(s.sitlDrift, vkey)
	if op := s.activeMissions[vkey]; op != nil {
		op.abort(&ControlError{
			Status:  http.StatusNotFound,
			Code:    "vehicle_not_admitted",
			Message: fmt.Sprintf("vehicle sysid %d session was evicted during mission transfer", op.sysid),
		})
		delete(s.activeMissions, vkey)
	}
	delete(s.missionSessions, vkey)
}

// OnSessionEvicted retires transient per-session control state when Tracker evicts
// an oldest `linkLost` session at MaxVehicleSessions capacity, preserving durable
// CommandEntity records and replay protection while fencing late old-session work.
func (s *Service) OnSessionEvicted(ev mavlink.EvictedSession) {
	if ev.VehicleKey == "" {
		return
	}
	releaseEgress := s.acquireEgressGate(ev.VehicleKey)
	s.mu.Lock()
	s.retireTransientVehicleStateLocked(ev.VehicleKey, ev.SessionGen)
	s.mu.Unlock()
	releaseEgress()
}

func (s *Service) nextSeq() uint8 {
	return uint8(s.seqCounter.Add(1) - 1)
}

func isValidVehicleSysID(sysid uint8) bool {
	return sysid >= 1 && sysid <= 254
}

func isFiniteFloat(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func narrowFiniteFloat32(v float64) (float32, bool) {
	if !isFiniteFloat(v) {
		return 0, false
	}
	f32 := float32(v)
	if math.IsNaN(float64(f32)) || math.IsInf(float64(f32), 0) {
		return 0, false
	}
	return f32, true
}

const maxExactSITLBlackoutMs = 16_777_216

func cleanZero32(v float32) float32 {
	if v == 0 {
		return 0
	}
	return v
}

func isSITLOnlyCommandID(cmdID uint16) bool {
	return cmdID == mavcodec.MAVCmdUser1
}

func isSITLFaultAction(action string) bool {
	switch action {
	case ActionSITLCompanionBlackout, ActionSITLCRSFOverride, ActionSITLCrossCurrent:
		return true
	default:
		return false
	}
}

func resolveCoordinateFrame(frame string) (uint8, error) {
	switch strings.ToLower(strings.TrimSpace(frame)) {
	case "", FrameLocalNED:
		return mavcodec.MAVFrameLocalNED, nil
	case FrameBodyNED:
		return mavcodec.MAVFrameBodyNED, nil
	default:
		return 0, &ControlError{
			Status:  http.StatusBadRequest,
			Code:    "invalid_frame",
			Message: fmt.Sprintf("unsupported velocity coordinate frame %q (expected %q or %q)", frame, FrameLocalNED, FrameBodyNED),
		}
	}
}

type resolvedCommandSpec struct {
	msg        mavcodec.CommandLong
	doSetMode  bool
	targetMode mavcodec.CompanionMode
}

func parseVehicleDomain(domain string) (mavcodec.VehicleDomain, bool) {
	switch domain {
	case uxsvocab.DomainQuadcopter:
		return mavcodec.DomainQuadcopter, true
	case uxsvocab.DomainRover:
		return mavcodec.DomainRover, true
	case uxsvocab.DomainSurfaceBoat:
		return mavcodec.DomainSurfaceBoat, true
	default:
		return 0, false
	}
}

func customModeWordToFloat32(word uint32) (float32, error) {
	f32 := float32(word)
	if uint32(f32) != word {
		return 0, &ControlError{
			Status:  http.StatusInternalServerError,
			Code:    "lossy_custom_mode",
			Message: fmt.Sprintf("0xB1 custom_mode word 0x%08X does not round-trip exactly through float32 (got 0x%08X)", word, uint32(f32)),
		}
	}
	return f32, nil
}

func encodeDoSetModeParam2(cm mavcodec.CustomMode) (float32, error) {
	word, err := mavcodec.EncodeCustomMode(cm)
	if err != nil {
		return 0, &ControlError{
			Status:  http.StatusInternalServerError,
			Code:    "invalid_custom_mode",
			Message: fmt.Sprintf("encode 0xB1 DO_SET_MODE custom_mode: %v", err),
		}
	}
	return customModeWordToFloat32(word)
}

func parseExactCommandIntParam(decodedFromJSON, hasRaw bool, rawToken string, floatVal float64, minVal, maxVal int64) (int64, bool) {
	if decodedFromJSON {
		if !hasRaw {
			return 0, true
		}
		return parseExactJSONInt64Token(rawToken, minVal, maxVal)
	}
	if !isFiniteFloat(floatVal) || math.Trunc(floatVal) != floatVal ||
		floatVal < float64(minVal) || floatVal > float64(maxVal) {
		return 0, false
	}
	return int64(floatVal), true
}

func canSupersedeInFlight(incomingAction, existingAction string) bool {
	if incomingAction == ActionDisarm && existingAction != ActionDisarm {
		return true
	}
	if incomingAction == ActionMissionPause && existingAction != ActionMissionPause {
		return true
	}
	return false
}

func resolveActionSpec(req CommandRequest) (resolvedCommandSpec, error) {
	action := strings.ToLower(strings.TrimSpace(req.Action))
	isExactIntAction := action == ActionSITLCompanionBlackout ||
		action == ActionSITLCRSFOverride ||
		action == ActionMissionStart ||
		action == ActionMissionPause ||
		action == ActionMissionContinue ||
		action == ActionMissionSetCurrent
	var p1, p2 float32
	p3, ok3 := narrowFiniteFloat32(req.Param3)
	if !ok3 {
		return resolvedCommandSpec{}, &ControlError{
			Status:  http.StatusBadRequest,
			Code:    "non_finite_value",
			Message: "command parameters must be finite float32 numbers",
		}
	}
	if !req.decodedFromJSON || !isExactIntAction {
		var ok1, ok2 bool
		p1, ok1 = narrowFiniteFloat32(req.Param1)
		p2, ok2 = narrowFiniteFloat32(req.Param2)
		if !ok1 || !ok2 {
			return resolvedCommandSpec{}, &ControlError{
				Status:  http.StatusBadRequest,
				Code:    "non_finite_value",
				Message: "command parameters must be finite float32 numbers",
			}
		}
	}
	_ = p3
	base := mavcodec.CommandLong{
		TargetSystem:    req.SysID,
		TargetComponent: mavcodec.CompIDAutopilot1,
		Confirmation:    0,
	}
	switch action {
	case ActionArm:
		base.Command = mavcodec.MAVCmdUser1
		base.Param1 = 0
		base.Param2 = -1
		base.Param5 = 1
		return resolvedCommandSpec{msg: base}, nil
	case ActionDisarm:
		base.Command = mavcodec.MAVCmdUser1
		base.Param1 = 0
		base.Param2 = -1
		base.Param5 = 0
		return resolvedCommandSpec{msg: base}, nil
	case ActionHoldPosition:
		base.Command = mavcodec.MAVCmdNavLoiterUnlim
		return resolvedCommandSpec{msg: base}, nil
	case ActionModeTeleop:
		base.Command = mavcodec.MAVCmdDoSetMode
		base.Param1 = float32(mavcodec.ModeFlagCustomModeEnabled)
		return resolvedCommandSpec{
			msg:        base,
			doSetMode:  true,
			targetMode: mavcodec.ModeTeleopVelocity,
		}, nil
	case ActionModeAutonomous:
		base.Command = mavcodec.MAVCmdDoSetMode
		base.Param1 = float32(mavcodec.ModeFlagCustomModeEnabled)
		return resolvedCommandSpec{
			msg:        base,
			doSetMode:  true,
			targetMode: mavcodec.ModeAutonomousVelocity,
		}, nil
	case ActionMissionStart:
		if req.Param3 != 0 {
			return resolvedCommandSpec{}, &ControlError{
				Status:  http.StatusBadRequest,
				Code:    "invalid_command_param",
				Message: "mission-start param3 must be 0",
			}
		}
		first, okFirst := parseExactCommandIntParam(req.decodedFromJSON, req.hasParam1, req.rawParam1, req.Param1, 0, MaxMissionWaypoints-1)
		last, okLast := parseExactCommandIntParam(req.decodedFromJSON, req.hasParam2, req.rawParam2, req.Param2, 0, MaxMissionWaypoints-1)
		if !okFirst || !okLast || (last != 0 && last < first) {
			return resolvedCommandSpec{}, &ControlError{
				Status:  http.StatusBadRequest,
				Code:    "invalid_command_param",
				Message: "mission-start param1/param2 must be exact integers in [0..127] with param2 == 0 or param2 >= param1",
			}
		}
		base.Command = mavcodec.MAVCmdMissionStart
		base.Param1 = float32(first)
		base.Param2 = float32(last)
		return resolvedCommandSpec{msg: base}, nil
	case ActionMissionPause:
		p1Zero, okP1 := parseExactCommandIntParam(req.decodedFromJSON, req.hasParam1, req.rawParam1, req.Param1, 0, 0)
		p2Zero, okP2 := parseExactCommandIntParam(req.decodedFromJSON, req.hasParam2, req.rawParam2, req.Param2, 0, 0)
		if !okP1 || !okP2 || p1Zero != 0 || p2Zero != 0 || req.Param3 != 0 {
			return resolvedCommandSpec{}, &ControlError{
				Status:  http.StatusBadRequest,
				Code:    "invalid_command_param",
				Message: "mission-pause parameters must be 0",
			}
		}
		base.Command = mavcodec.MAVCmdDoPauseContinue
		base.Param1 = 0
		return resolvedCommandSpec{msg: base}, nil
	case ActionMissionContinue:
		p1Zero, okP1 := parseExactCommandIntParam(req.decodedFromJSON, req.hasParam1, req.rawParam1, req.Param1, 0, 0)
		p2Zero, okP2 := parseExactCommandIntParam(req.decodedFromJSON, req.hasParam2, req.rawParam2, req.Param2, 0, 0)
		if !okP1 || !okP2 || p1Zero != 0 || p2Zero != 0 || req.Param3 != 0 {
			return resolvedCommandSpec{}, &ControlError{
				Status:  http.StatusBadRequest,
				Code:    "invalid_command_param",
				Message: "mission-continue parameters must be 0",
			}
		}
		base.Command = mavcodec.MAVCmdDoPauseContinue
		base.Param1 = 1
		return resolvedCommandSpec{msg: base}, nil
	case ActionMissionSetCurrent:
		if (req.decodedFromJSON && !req.hasParam1) || req.Param3 != 0 {
			return resolvedCommandSpec{}, &ControlError{
				Status:  http.StatusBadRequest,
				Code:    "invalid_command_param",
				Message: "mission-set-current requires explicit integer param1 in [-1..127] and param3 == 0",
			}
		}
		seqIdx, okSeq := parseExactCommandIntParam(req.decodedFromJSON, req.hasParam1, req.rawParam1, req.Param1, -1, MaxMissionWaypoints-1)
		resetFlag, okReset := parseExactCommandIntParam(req.decodedFromJSON, req.hasParam2, req.rawParam2, req.Param2, 0, 1)
		if !okSeq || !okReset {
			return resolvedCommandSpec{}, &ControlError{
				Status:  http.StatusBadRequest,
				Code:    "invalid_command_param",
				Message: "mission-set-current requires exact integer param1 in [-1..127] and param2 in {0, 1}",
			}
		}
		base.Command = mavcodec.MAVCmdDoSetMissionCurrent
		base.Param1 = float32(seqIdx)
		base.Param2 = float32(resetFlag)
		return resolvedCommandSpec{msg: base}, nil
	case ActionSITLCompanionBlackout:
		var durMs uint32
		if req.decodedFromJSON {
			if !req.hasParam1 {
				durMs = 350
			} else {
				exactDur, ok := parseExactJSONUint32Token(req.rawParam1, maxExactSITLBlackoutMs)
				if !ok {
					return resolvedCommandSpec{}, &ControlError{
						Status:  http.StatusBadRequest,
						Code:    "invalid_command_param",
						Message: fmt.Sprintf("sitl-companion-blackout param1 (%s) must be 0 (default 350 ms) or an exact integer millisecond duration in [1..16777216]", req.rawParam1),
					}
				}
				if exactDur == 0 {
					durMs = 350
				} else {
					durMs = exactDur
				}
			}
		} else {
			rawDur := req.Param1
			if rawDur == 0 {
				rawDur = 350
			}
			if rawDur < 1 || rawDur > maxExactSITLBlackoutMs || math.Trunc(rawDur) != rawDur {
				return resolvedCommandSpec{}, &ControlError{
					Status:  http.StatusBadRequest,
					Code:    "invalid_command_param",
					Message: fmt.Sprintf("sitl-companion-blackout param1 (%v) must be 0 (default 350 ms) or an exact integer millisecond duration in [1..16777216]", req.Param1),
				}
			}
			durMs = uint32(rawDur)
		}
		base.Command = mavcodec.MAVCmdUser1
		base.Param1 = float32(durMs)
		base.Param2 = -1
		base.Param5 = -1
		return resolvedCommandSpec{msg: base}, nil
	case ActionSITLCRSFOverride:
		var crsfSwitch float32
		if req.decodedFromJSON {
			if !req.hasParam1 {
				return resolvedCommandSpec{}, &ControlError{
					Status:  http.StatusBadRequest,
					Code:    "invalid_command_param",
					Message: "sitl-crsf-override param1 must be explicit 0 (off) or 1 (on)",
				}
			}
			exactSwitch, ok := parseExactJSONUint32Token(req.rawParam1, 1)
			if !ok {
				return resolvedCommandSpec{}, &ControlError{
					Status:  http.StatusBadRequest,
					Code:    "invalid_command_param",
					Message: fmt.Sprintf("sitl-crsf-override param1 (%s) must be explicit 0 (off) or 1 (on)", req.rawParam1),
				}
			}
			crsfSwitch = float32(exactSwitch)
		} else {
			if (req.Param1 != 0 && req.Param1 != 1) || (p1 != 0 && p1 != 1) {
				return resolvedCommandSpec{}, &ControlError{
					Status:  http.StatusBadRequest,
					Code:    "invalid_command_param",
					Message: fmt.Sprintf("sitl-crsf-override param1 (%v) must be explicit 0 (off) or 1 (on)", req.Param1),
				}
			}
			crsfSwitch = cleanZero32(p1)
		}
		base.Command = mavcodec.MAVCmdUser1
		base.Param1 = 0
		base.Param2 = crsfSwitch
		base.Param5 = -1
		return resolvedCommandSpec{msg: base}, nil
	case ActionSITLCrossCurrent:
		base.Command = mavcodec.MAVCmdUser1
		base.Param1 = 0
		base.Param2 = -1
		base.Param3 = cleanZero32(p1)
		base.Param4 = cleanZero32(p2)
		base.Param5 = -1
		return resolvedCommandSpec{msg: base}, nil
	default:
		return resolvedCommandSpec{}, &ControlError{
			Status:  http.StatusBadRequest,
			Code:    "unsupported_action",
			Message: fmt.Sprintf("unsupported discrete command action %q", req.Action),
		}
	}
}

func (s *Service) isCurrentBootEntityID(entityID string) bool {
	return s.bootNonce != "" && strings.Contains(entityID, "n"+s.bootNonce+"c")
}

func parseCommandInstanceWithSysID(entityID string) (sysid uint8, nano int64, nonce string, seq uint64, ok bool) {
	inst := entityID
	if dot := strings.LastIndexByte(entityID, '.'); dot >= 0 {
		inst = entityID[dot+1:]
	}
	if len(inst) < 7 || inst[0] != 's' {
		return 0, 0, "", 0, false
	}
	tIdx := strings.IndexByte(inst, 't')
	cIdx := strings.LastIndexByte(inst, 'c')
	if tIdx <= 1 || cIdx <= tIdx+2 || cIdx >= len(inst)-1 {
		return 0, 0, "", 0, false
	}
	nIdx := strings.LastIndexByte(inst[:cIdx], 'n')
	if nIdx <= tIdx+1 || nIdx >= cIdx-1 {
		return 0, 0, "", 0, false
	}
	parsedSysID, err := strconv.ParseUint(inst[1:tIdx], 10, 8)
	if err != nil || parsedSysID < 1 || parsedSysID > 254 {
		return 0, 0, "", 0, false
	}
	parsedNano, err := strconv.ParseInt(inst[tIdx+1:nIdx], 36, 64)
	if err != nil {
		return 0, 0, "", 0, false
	}
	parsedSeq, err := strconv.ParseUint(inst[cIdx+1:], 10, 64)
	if err != nil {
		return 0, 0, "", 0, false
	}
	return uint8(parsedSysID), parsedNano, inst[nIdx+1 : cIdx], parsedSeq, true
}

// compareRecoveredEntities defines a strict total order over CommandEntity records
// (`(IssuedMs, hasParsed, nano, nonce, seq, UpdatedMs, ID)`), never mixing in-boot
// sequence numbers ahead of timestamps across boots so slices.SortFunc cannot cycle
// under wall-clock rollback (`pr58-control-simplification D3`).
func compareRecoveredEntities(a, b CommandEntity) int {
	if c := cmp.Compare(a.IssuedMs, b.IssuedMs); c != 0 {
		return c
	}
	_, aNano, aNonce, aSeq, aOK := parseCommandInstanceWithSysID(a.ID)
	_, bNano, bNonce, bSeq, bOK := parseCommandInstanceWithSysID(b.ID)
	if aOK != bOK {
		if aOK {
			return 1
		}
		return -1
	}
	if aOK {
		if c := cmp.Compare(aNano, bNano); c != 0 {
			return c
		}
		if c := cmp.Compare(aNonce, bNonce); c != 0 {
			return c
		}
		if c := cmp.Compare(aSeq, bSeq); c != 0 {
			return c
		}
	}
	if c := cmp.Compare(a.UpdatedMs, b.UpdatedMs); c != 0 {
		return c
	}
	return cmp.Compare(a.ID, b.ID)
}

func comparePendingWrites(a, b pendingCommandWrite) int {
	if c := cmp.Compare(a.issuedMs, b.issuedMs); c != 0 {
		return c
	}
	_, aNano, aNonce, aSeq, aOK := parseCommandInstanceWithSysID(a.entityID)
	_, bNano, bNonce, bSeq, bOK := parseCommandInstanceWithSysID(b.entityID)
	if aOK != bOK {
		if aOK {
			return 1
		}
		return -1
	}
	if aOK {
		if c := cmp.Compare(aNano, bNano); c != 0 {
			return c
		}
		if c := cmp.Compare(aNonce, bNonce); c != 0 {
			return c
		}
		if c := cmp.Compare(aSeq, bSeq); c != 0 {
			return c
		}
	}
	return cmp.Compare(a.entityID, b.entityID)
}

func classifyLegacyBit27(ce CommandEntity) (knownParent5ca, ambiguousLegacyV2Bit27 bool) {
	hasV2LegacyBit27 := (ce.AckPoolMask & (ackPoolFormatV2Bit | legacyAckPoolDisplacedBit)) ==
		(ackPoolFormatV2Bit | legacyAckPoolDisplacedBit)
	knownParent5ca = ce.AckResult < 0 &&
		ce.AckAccounted == 0 &&
		(ce.AckPoolMask&(ackPoolWrapHeldBit|ackPoolWrapSettledBit)) == 0 &&
		hasV2LegacyBit27
	ambiguousLegacyV2Bit27 = ce.Displaced <= 0 &&
		ce.AckResult < 0 &&
		!knownParent5ca &&
		hasV2LegacyBit27
	return knownParent5ca, ambiguousLegacyV2Bit27
}

func (s *Service) ensureRecovered(ctx context.Context) {
	if s.recovered.Load() {
		return
	}

	s.recoverMu.Lock()
	defer s.recoverMu.Unlock()
	if s.recovered.Load() {
		return
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
	}

	allCmds, err := s.store.ListCommands(ctx)
	if err != nil {
		s.logger.Debug("control: deferred command history recovery", slog.Any("error", err))
		return
	}

	now := s.nowFn().UTC()
	updatedMs := now.UnixMilli()

	preRestartSent := make([]CommandEntity, 0, len(allCmds))
	for _, ce := range allCmds {
		if ce.ID == "" || ce.SysID < 1 || ce.SysID > 254 || s.isCurrentBootEntityID(ce.ID) {
			continue
		}
		if ce.AckResult == UnsentAckResult {
			continue
		}
		preRestartSent = append(preRestartSent, ce)
	}
	slices.SortFunc(preRestartSent, compareRecoveredEntities)

	latestSentByKey := make(map[cmdKey]CommandEntity, len(preRestartSent))
	concreteResultMask := make(map[cmdKey]uint64)
	allConcreteMask := make(map[cmdKey]uint64)
	for _, ce := range preRestartSent {
		recPeer := parseEntityPeer(ce.Peer)
		key := cmdKey{sysid: uint8(ce.SysID), cmdID: uint16(ce.CmdID), peer: recPeer}
		latestSentByKey[key] = ce
		if ce.AckResult >= 0 && ce.AckResult < 64 && commandTransitions.IsTerminal(ce.PhaseState) {
			allConcreteMask[key] |= uint64(1) << uint(ce.AckResult)
		}
	}

	s.mu.Lock()
	for _, ce := range preRestartSent {
		recPeer := parseEntityPeer(ce.Peer)
		key := cmdKey{sysid: uint8(ce.SysID), cmdID: uint16(ce.CmdID), peer: recPeer}
		isTerminal := commandTransitions.IsTerminal(ce.PhaseState)
		priorConcreteMask := concreteResultMask[key]
		knownParent5caDisplaced, ambiguousLegacyV2Bit27 := classifyLegacyBit27(ce)
		rowResultMask := ackPoolResultMask
		if knownParent5caDisplaced {
			rowResultMask = legacyAckPoolResultMask
		}
		var mask uint64
		if ce.AckResult >= 0 && ce.AckResult < 64 {
			bit := uint64(1) << uint(ce.AckResult)
			mask |= bit
			concreteResultMask[key] |= bit
		}
		if ce.AckPoolMask > 0 {
			mask |= uint64(ce.AckPoolMask & rowResultMask)
		}
		if mask != 0 {
			s.seenAckResultMask[key] |= mask
			s.preResetAckResultMask[key] |= mask
		}
		isCurrentFormat := (ce.AckPoolMask & (ackPoolFormatV2Bit | ackPoolWrapHeldBit | ackPoolWrapSettledBit)) != 0
		hardDisplaced := !isTerminal && (ce.Displaced > 0 || knownParent5caDisplaced || (ambiguousLegacyV2Bit27 && ce.Displaced == 0))
		wasDisplaced := ce.Displaced > 0 || hardDisplaced || (!isTerminal && ambiguousLegacyV2Bit27)
		legacyWrapHeld := !isCurrentFormat &&
			ce.AckResult < 0 &&
			ce.AckAccounted > 0 &&
			mask != 0 &&
			(mask&^priorConcreteMask) == 0
		wrapHeld := ce.AckResult < 0 &&
			(ce.AckPoolMask&ackPoolWrapSettledBit) == 0 &&
			((ce.AckPoolMask&ackPoolWrapHeldBit) != 0 || legacyWrapHeld)
		accounted := ce.AckAccounted > 0 || ce.AckResult >= 0
		persistedMask := ce.AckPoolMask | (int(mask) & rowResultMask)
		s.persistedAckMeta[ce.ID] = ackMetaState{
			sysid:        uint8(ce.SysID),
			issuedMs:     ce.IssuedMs,
			ackAccounted: max(ce.AckAccounted, boolToInt(accounted)),
			ackPoolMask:  persistedMask,
			displaced:    ce.Displaced,
			terminal:     isTerminal,
		}
		if !recPeer.IsValid() && (ce.AckResult < 0 || !isTerminal || (mask&^allConcreteMask[key]) != 0) {
			s.surplusAckTainted[key] = true
			for _, curCmd := range s.inFlight {
				if curCmd.sysid == key.sysid && curCmd.cmdID == key.cmdID {
					curCmd.ackAmbiguous = true
				}
			}
		}
		if accounted && ce.AckResult < 0 {
			s.ambiguousSlotIDs[key] = appendBoundedIDs(s.ambiguousSlotIDs[key], ce.ID)
		}
		isUnacked := (ce.AckResult == UnacknowledgedResult || ce.PhaseState == PhasePending) && !accounted
		if isUnacked {
			s.unackedCount[key]++
			for _, curCmd := range s.inFlight {
				if curCmd.sysid == key.sysid && curCmd.cmdID == key.cmdID &&
					(!key.peer.IsValid() || curCmd.issuedPeer == key.peer) {
					curCmd.ackAmbiguous = true
				}
			}
		}
		recDomain := strings.TrimSpace(ce.Domain)
		recLinkTier := strings.TrimSpace(ce.LinkTier)
		sitlOnly := isSITLOnlyCommandID(uint16(ce.CmdID))
		recVKey := commandVehicleKey(uint8(ce.SysID), recPeer, ce.Target)
		var (
			recTarget mavlink.ActuationTarget
			recOK     bool
		)
		if recPeer.IsValid() || recVKey != "" {
			recTarget, recOK = s.lookupTargetForVehicleKey(recVKey, uint8(ce.SysID))
		} else {
			recTarget, recOK = s.lookupAnyTargetForSysID(uint8(ce.SysID))
		}
		if !hardDisplaced && recPeer.IsValid() && !isTerminal && recOK {
			probe := inFlightCommand{
				vkey:           recVKey,
				cmdID:          uint16(ce.CmdID),
				issuedPeer:     recPeer,
				issuedTargetID: ce.Target,
				issuedDomain:   recDomain,
				issuedLinkTier: recLinkTier,
				fromRecovery:   true,
				sitlOnly:       sitlOnly,
			}
			_ = observeCommandTargetContinuity(&probe, recTarget, true)
			if probe.targetDisplaced {
				hardDisplaced = true
				wasDisplaced = true
			}
		}
		if !isTerminal && hardDisplaced && ce.Displaced <= 0 && ce.PhaseState != PhasePending {
			_ = s.enqueueDisplacedLocked(ce.ID)
		}
		if ce.PhaseState == PhasePending {
			s.enqueueWriteLocked(pendingCommandWrite{
				entityID:     ce.ID,
				sysid:        uint8(ce.SysID),
				issuedMs:     ce.IssuedMs,
				displaced:    hardDisplaced || ce.Displaced > 0,
				phase:        PhaseCommitUnknown,
				note:         "recovered_indeterminate_after_restart",
				source:       lifecycle.TransitionSourceComponent,
				ackResult:    UnacknowledgedResult,
				ackAccounted: ce.AckAccounted,
				ackPoolMask:  persistedMask,
				detail:       CommitUnknownDetail,
				updatedMs:    updatedMs,
			})
		}
		dispatchedForPool := s.dispatchedInBoot[key]
		if !recPeer.IsValid() {
			for k, v := range s.dispatchedInBoot {
				if v && k.sysid == key.sysid && k.cmdID == key.cmdID {
					dispatchedForPool = true
					break
				}
			}
		}
		if !recPeer.IsValid() || wasDisplaced || dispatchedForPool || latestSentByKey[key].ID != ce.ID || isTerminal {
			if isUnacked {
				s.unackedDetachedIDs[key] = appendBoundedIDs(s.unackedDetachedIDs[key], ce.ID)
			}
			if wrapHeld {
				s.wrapAckCredit[key]++
				s.wrapCreditIDs[key] = appendBoundedIDs(s.wrapCreditIDs[key], ce.ID)
				for _, curCmd := range s.inFlight {
					if curCmd.sysid == key.sysid && curCmd.cmdID == key.cmdID &&
						(!key.peer.IsValid() || curCmd.issuedPeer == key.peer) {
						curCmd.ackAmbiguous = true
					}
				}
			}
			if !isTerminal && !hardDisplaced && ce.Displaced <= 0 && recPeer.IsValid() {
				if _, exists := s.openContinuity[ce.ID]; !exists {
					watchCmd := &inFlightCommand{
						entityID:       ce.ID,
						vkey:           recVKey,
						sysid:          uint8(ce.SysID),
						cmdID:          uint16(ce.CmdID),
						action:         ce.Action,
						issuedPeer:     recPeer,
						issuedTargetID: ce.Target,
						issuedDomain:   recDomain,
						issuedLinkTier: recLinkTier,
						fromRecovery:   true,
						sitlOnly:       sitlOnly,
						dispatch:       dispatchSent,
						phase:          PhaseCommitUnknown,
						detail:         CommitUnknownDetail,
					}
					if recOK {
						_ = observeCommandTargetContinuity(watchCmd, recTarget, true)
					}
					s.openContinuity[ce.ID] = watchCmd
				}
			}
			continue
		}
		if _, exists := s.inFlight[ce.ID]; exists {
			continue
		}
		seq := s.cmdCounter.Add(1)
		recCmd := &inFlightCommand{
			entityID:        ce.ID,
			vkey:            recVKey,
			orderSeq:        seq,
			sysid:           uint8(ce.SysID),
			cmdID:           uint16(ce.CmdID),
			action:          ce.Action,
			issuedPeer:      recPeer,
			issuedTargetID:  ce.Target,
			issuedDomain:    recDomain,
			issuedLinkTier:  recLinkTier,
			fromRecovery:    true,
			sitlOnly:        sitlOnly,
			dispatch:        dispatchSent,
			phase:           PhaseCommitUnknown,
			detail:          CommitUnknownDetail,
			ackAccounted:    accounted,
			ackAmbiguous:    true,
			wrapReceiptHeld: wrapHeld,
			ackDeadline:     now,
		}
		if recOK {
			_ = observeCommandTargetContinuity(recCmd, recTarget, true)
		}
		s.inFlight[ce.ID] = recCmd
		s.openContinuity[ce.ID] = recCmd
	}
	hasWrites := len(s.pendingWrites) > 0
	s.recovered.Store(true)
	s.mu.Unlock()

	if hasWrites {
		s.flushPendingWrites(ctx)
	}
}

func poolMaskInt(mask uint64) int {
	return (int(mask) & ackPoolResultMask) | ackPoolFormatV2Bit
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func appendBoundedIDs(ids []string, id string) []string {
	if id == "" || slices.Contains(ids, id) {
		return ids
	}
	if len(ids) >= maxStoppedSessionsPerVehicle {
		ids = ids[1:]
	}
	return append(ids, id)
}

func (s *Service) observeOpenContinuityForKeyLocked(vkey string, sysid uint8, target mavlink.ActuationTarget) bool {
	normTargetPeer := normalizeControlPeer(target.PeerAddr)
	wrote := false
	for id, cmd := range s.openContinuity {
		if cmd.sysid != sysid {
			continue
		}
		if vkey != "" && cmd.vkey != "" && cmd.vkey != vkey {
			continue
		}
		if cmd.issuedPeer.IsValid() && normTargetPeer.IsValid() && cmd.issuedPeer != normTargetPeer {
			continue
		}
		if commandTransitions.IsTerminal(cmd.phase) || s.persistedAckMeta[id].terminal {
			delete(s.openContinuity, id)
			continue
		}
		_ = observeCommandTargetContinuity(cmd, target, true)
		if cmd.targetDisplaced {
			if s.persistDisplacedCommandLocked(cmd) {
				wrote = true
			}
			s.detachDisplacedCommitUnknownLocked(cmd)
			delete(s.openContinuity, id)
		}
	}
	return wrote
}

func (s *Service) detachDisplacedCommitUnknownLocked(cmd *inFlightCommand) {
	if cmd == nil || cmd.dispatch != dispatchSent || cmd.phase != PhaseCommitUnknown || !cmd.targetDisplaced {
		return
	}
	if _, exists := s.inFlight[cmd.entityID]; !exists {
		return
	}
	delete(s.inFlight, cmd.entityID)
	key := cmd.poolKey()
	if cmd.wrapReceiptHeld {
		cmd.wrapReceiptHeld = false
		s.wrapAckCredit[key]++
		s.wrapCreditIDs[key] = appendBoundedIDs(s.wrapCreditIDs[key], cmd.entityID)
	}
	if !cmd.ackAccounted {
		s.unackedDetachedIDs[key] = appendBoundedIDs(s.unackedDetachedIDs[key], cmd.entityID)
	} else {
		s.ambiguousSlotIDs[key] = appendBoundedIDs(s.ambiguousSlotIDs[key], cmd.entityID)
	}
}

func (s *Service) persistDisplacedCommandLocked(cmd *inFlightCommand) bool {
	if cmd == nil || !cmd.targetDisplaced || cmd.dispatch != dispatchSent {
		return false
	}
	return s.enqueueDisplacedLocked(cmd.entityID)
}

func (s *Service) enqueueDisplacedLocked(entityID string) bool {
	if entityID == "" {
		return false
	}
	if curMeta := s.persistedAckMeta[entityID]; curMeta.displaced > 0 || curMeta.terminal {
		return false
	}
	if prev, exists := s.pendingWrites[entityID]; exists && !prev.ackOnly && commandTransitions.IsTerminal(prev.phase) {
		return false
	}
	s.enqueueWriteLocked(pendingCommandWrite{
		entityID:  entityID,
		ackOnly:   true,
		displaced: true,
	})
	return true
}

func (s *Service) enqueueConsumedAckLocked(entityID string, ackAccounted, ackPoolMask int) bool {
	if entityID == "" {
		return false
	}
	curMeta := s.persistedAckMeta[entityID]
	if curMeta.ackAccounted >= ackAccounted && (curMeta.ackPoolMask&ackPoolMask) == ackPoolMask {
		return false
	}
	s.enqueueWriteLocked(pendingCommandWrite{
		entityID:     entityID,
		ackOnly:      true,
		ackAccounted: ackAccounted,
		ackPoolMask:  ackPoolMask,
	})
	return true
}

func (s *Service) enqueueWriteLocked(w pendingCommandWrite) {
	if curMeta, ok := s.persistedAckMeta[w.entityID]; ok {
		if w.sysid == 0 && curMeta.sysid != 0 {
			w.sysid = curMeta.sysid
		}
		if w.issuedMs == 0 && curMeta.issuedMs != 0 {
			w.issuedMs = curMeta.issuedMs
		}
		if curMeta.ackAccounted > w.ackAccounted {
			w.ackAccounted = curMeta.ackAccounted
		}
		w.ackPoolMask |= curMeta.ackPoolMask
		if curMeta.displaced > 0 && (w.ackOnly || !commandTransitions.IsTerminal(w.phase)) {
			w.displaced = true
		}
	}
	if w.sysid == 0 {
		if parsedSysID, _, _, _, ok := parseCommandInstanceWithSysID(w.entityID); ok {
			w.sysid = parsedSysID
		}
	}
	if prev, exists := s.pendingWrites[w.entityID]; exists {
		if prev.sysid != 0 && w.sysid == 0 {
			w.sysid = prev.sysid
		}
		if prev.issuedMs != 0 && w.issuedMs == 0 {
			w.issuedMs = prev.issuedMs
		}
		if w.ackOnly {
			if prev.sysid == 0 && w.sysid != 0 {
				prev.sysid = w.sysid
			}
			if prev.issuedMs == 0 && w.issuedMs != 0 {
				prev.issuedMs = w.issuedMs
			}
			if w.ackAccounted > prev.ackAccounted {
				prev.ackAccounted = w.ackAccounted
			}
			prev.ackPoolMask |= w.ackPoolMask
			if w.displaced && (prev.ackOnly || !commandTransitions.IsTerminal(prev.phase)) {
				prev.displaced = true
			}
			s.pendingWrites[w.entityID] = prev
			return
		}
		if !prev.ackOnly && commandTransitions.IsTerminal(prev.phase) {
			return
		}
		if prev.ackAccounted > w.ackAccounted {
			w.ackAccounted = prev.ackAccounted
		}
		w.ackPoolMask |= prev.ackPoolMask
		if prev.displaced && !commandTransitions.IsTerminal(w.phase) {
			w.displaced = true
		}
	}
	s.pendingWrites[w.entityID] = w
}

func (s *Service) flushPendingWrites(ctx context.Context) {
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
	}

	s.persistMu.Lock()
	defer s.persistMu.Unlock()

	for pass := 0; pass < 2; pass++ {
		s.mu.Lock()
		if len(s.pendingWrites) == 0 {
			s.mu.Unlock()
			return
		}
		batch := make([]pendingCommandWrite, 0, len(s.pendingWrites))
		for _, w := range s.pendingWrites {
			batch = append(batch, w)
		}
		// Newest-first under the strict total order so newer displaced commands persist
		// before older open siblings on the same vehicle.
		slices.SortFunc(batch, func(a, b pendingCommandWrite) int {
			return -comparePendingWrites(a, b)
		})
		s.mu.Unlock()

		needsFollowupPass := false
		failedDisplacedSysID := make(map[uint8]bool)
		for _, w := range batch {
			if ctx.Err() != nil {
				return
			}
			if w.displaced && w.sysid != 0 && failedDisplacedSysID[w.sysid] {
				continue
			}
			if w.ackOnly {
				s.mu.Lock()
				curMeta := s.persistedAckMeta[w.entityID]
				s.mu.Unlock()

				if w.displaced && !curMeta.terminal && curMeta.displaced <= 0 {
					dispErr := s.store.RecordDisplaced(ctx, w.entityID)
					dispVerified := dispErr == nil
					if !dispVerified && ctx.Err() == nil {
						if got, getErr := s.store.Get(ctx, w.entityID); getErr == nil && got != nil && got.Displaced > 0 {
							dispVerified = true
						}
					}
					if !dispVerified {
						if w.sysid != 0 {
							failedDisplacedSysID[w.sysid] = true
						}
						s.logger.Warn("control: transient command displacement write failed; retaining for retry",
							slog.String("command_id", w.entityID),
							slog.Any("error", dispErr),
						)
						continue
					}
					s.mu.Lock()
					meta := s.persistedAckMeta[w.entityID]
					meta.displaced = DisplacedBroken
					s.persistedAckMeta[w.entityID] = meta
					curMeta = meta
					s.mu.Unlock()
				}

				needAckPatch := w.ackAccounted > curMeta.ackAccounted || (w.ackPoolMask&^curMeta.ackPoolMask) != 0
				if needAckPatch {
					err := s.store.RecordConsumedAck(ctx, w.entityID, w.ackAccounted, w.ackPoolMask)
					verified := err == nil
					if !verified && ctx.Err() == nil {
						if got, getErr := s.store.Get(ctx, w.entityID); getErr == nil && got != nil &&
							got.AckAccounted >= w.ackAccounted && (got.AckPoolMask&w.ackPoolMask) == w.ackPoolMask {
							verified = true
						}
					}
					if !verified {
						s.logger.Warn("control: transient consumed-ack write failed; retaining for retry",
							slog.String("command_id", w.entityID),
							slog.Any("error", err),
						)
						continue
					}
					s.mu.Lock()
					meta := s.persistedAckMeta[w.entityID]
					if w.ackAccounted > meta.ackAccounted {
						meta.ackAccounted = w.ackAccounted
					}
					meta.ackPoolMask |= w.ackPoolMask
					s.persistedAckMeta[w.entityID] = meta
					s.mu.Unlock()
				}

				s.mu.Lock()
				meta := s.persistedAckMeta[w.entityID]
				if cur, exists := s.pendingWrites[w.entityID]; exists && cur.ackOnly &&
					(!cur.displaced || meta.displaced > 0 || meta.terminal) &&
					cur.ackAccounted <= meta.ackAccounted && (cur.ackPoolMask&^meta.ackPoolMask) == 0 {
					delete(s.pendingWrites, w.entityID)
				}
				s.mu.Unlock()
				continue
			}

			var err error
			if w.displaced {
				err = s.store.TransitionDisplaced(
					ctx,
					w.entityID,
					w.phase,
					w.note,
					w.source,
					w.ackResult,
					w.detail,
					w.updatedMs,
				)
			} else {
				err = s.store.Transition(
					ctx,
					w.entityID,
					w.phase,
					w.note,
					w.source,
					w.ackResult,
					w.detail,
					w.updatedMs,
				)
			}
			verified := err == nil
			displacedVerified := verified && w.displaced
			if !verified && ctx.Err() == nil {
				if got, getErr := s.store.Get(ctx, w.entityID); getErr == nil && got != nil {
					if got.PhaseState == w.phase || commandTransitions.IsTerminal(got.PhaseState) {
						verified = true
						displacedVerified = got.Displaced > 0
					}
				}
			}
			if verified {
				s.mu.Lock()
				meta := s.persistedAckMeta[w.entityID]
				if commandTransitions.IsTerminal(w.phase) {
					meta.terminal = true
				}
				if displacedVerified {
					meta.displaced = DisplacedBroken
				}
				if w.ackResult >= 0 {
					meta.ackAccounted = 1
					meta.ackPoolMask |= ackPoolFormatV2Bit
					if w.ackResult < 28 {
						meta.ackPoolMask |= 1 << uint(w.ackResult)
					}
				}
				s.persistedAckMeta[w.entityID] = meta
				if cur, exists := s.pendingWrites[w.entityID]; exists && !cur.ackOnly && cur.phase == w.phase {
					curMeta := s.persistedAckMeta[w.entityID]
					needDisplacedPatch := cur.displaced && curMeta.displaced <= 0
					needPoolPatch := cur.ackResult < 0 &&
						(cur.ackAccounted > curMeta.ackAccounted || (cur.ackPoolMask&^curMeta.ackPoolMask) != 0)
					if !needDisplacedPatch && !needPoolPatch {
						delete(s.pendingWrites, w.entityID)
					} else {
						s.pendingWrites[w.entityID] = pendingCommandWrite{
							entityID:     w.entityID,
							sysid:        w.sysid,
							issuedMs:     w.issuedMs,
							ackOnly:      true,
							displaced:    cur.displaced,
							ackAccounted: cur.ackAccounted,
							ackPoolMask:  cur.ackPoolMask,
						}
						needsFollowupPass = true
					}
				}
				s.mu.Unlock()
				continue
			}
			if w.displaced && w.sysid != 0 {
				failedDisplacedSysID[w.sysid] = true
			}
			s.logger.Warn("control: transient command state write failed; retaining for retry",
				slog.String("command_id", w.entityID),
				slog.String("phase", w.phase),
				slog.Any("error", err),
			)
		}
		if !needsFollowupPass {
			return
		}
	}
}

func (s *Service) isPreemptLatchedLocked(vkey string) bool {
	st := s.preemptState[vkey]
	return st != nil && st.latched
}

func (s *Service) singleKeyForSysIDLocked(sysid uint8) (string, bool) {
	if !isValidVehicleSysID(sysid) {
		return "", false
	}
	if ks, ok := s.targets.(KeyedTargetSource); ok {
		matches := ks.ActuationTargetsForSysID(sysid)
		if len(matches) == 1 {
			return canonicalVehicleKey(sysid, matches[0].PeerAddr, matches[0]), true
		}
		if len(matches) > 1 {
			return "", false
		}
	} else if tgt, ok := s.targets.ActuationTarget(sysid); ok {
		return canonicalVehicleKey(sysid, tgt.PeerAddr, tgt), true
	}

	bare := strconv.Itoa(int(sysid))
	var matched string
	count := 0
	consider := func(k string) {
		if k == matched {
			return
		}
		if k == bare {
			matched = k
			count++
			return
		}
		if parsed, err := uxsvocab.ParseVehicleKey(k); err == nil && parsed.SysID == sysid {
			matched = k
			count++
		}
	}
	for k := range s.preemptState {
		consider(k)
	}
	for k := range s.leases {
		consider(k)
	}
	if count == 1 {
		return matched, true
	}
	return "", false
}

func (s *Service) normalizeLookupVehicleKeyLocked(keyOrEntityID string) (string, bool) {
	trimmed := strings.TrimSpace(keyOrEntityID)
	if trimmed == "" {
		return "", false
	}
	var (
		parsed uxsvocab.VehicleIdentity
		err    error
	)
	if strings.Contains(trimmed, ".") {
		parsed, err = uxsvocab.ParseVehicleEntityID(trimmed)
		if err != nil || parsed.Org != s.org || parsed.Platform != s.platform {
			return "", false
		}
	} else {
		parsed, err = uxsvocab.ParseVehicleKey(trimmed)
		if err != nil {
			return "", false
		}
	}
	if !isValidVehicleSysID(parsed.SysID) {
		return "", false
	}
	if parsed.HasEndpoint {
		return parsed.Key, true
	}
	return s.singleKeyForSysIDLocked(parsed.SysID)
}

// IsPreemptedByKey reports whether keyOrEntityID currently holds an unacknowledged preemption latch.
func (s *Service) IsPreemptedByKey(keyOrEntityID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	vkey, ok := s.normalizeLookupVehicleKeyLocked(keyOrEntityID)
	return ok && s.isPreemptLatchedLocked(vkey)
}

// IsPreempted reports whether an unambiguous single-session sysid currently holds an unacknowledged preemption latch.
func (s *Service) IsPreempted(sysid uint8) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	vkey, ok := s.singleKeyForSysIDLocked(sysid)
	return ok && s.isPreemptLatchedLocked(vkey)
}

// HasActiveLeaseByKey reports whether keyOrEntityID currently has a live #84 velocity teleop lease.
func (s *Service) HasActiveLeaseByKey(keyOrEntityID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	vkey, ok := s.normalizeLookupVehicleKeyLocked(keyOrEntityID)
	if !ok {
		return false
	}
	lease, exists := s.leases[vkey]
	return exists && s.nowFn().Before(lease.expiresAt)
}

// HasActiveLease reports whether an unambiguous single-session sysid currently has a live #84 velocity teleop lease.
func (s *Service) HasActiveLease(sysid uint8) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	vkey, ok := s.singleKeyForSysIDLocked(sysid)
	if !ok {
		return false
	}
	lease, exists := s.leases[vkey]
	return exists && s.nowFn().Before(lease.expiresAt)
}

// Status computes the authoritative signing activation and per-vehicle warmup holdoff
// remaining duration at the host's current clock, optionally filtered by sysid.
func (s *Service) Status(filterSysID *uint8) StatusResult {
	return s.StatusFiltered("", filterSysID)
}

// StatusFiltered computes the authoritative signing activation and per-vehicle warmup
// holdoff remaining duration at the host's current clock, optionally filtered by canonical
// vehicle key and/or sysid.
func (s *Service) StatusFiltered(filterVehicleKey string, filterSysID *uint8) StatusResult {
	res, _ := s.StatusQuery(filterVehicleKey, filterSysID)
	return res
}

// StatusQuery computes the authoritative signing activation and per-vehicle warmup
// holdoff remaining duration at the host's current clock, failing closed with
// 409 ambiguous_vehicle_sysid when a bare-sysid filter matches >= 2 admitted peers.
func (s *Service) StatusQuery(filterVehicleKey string, filterSysID *uint8) (StatusResult, error) {
	wallNow := s.nowFn().UTC()
	monoNow := s.monoNowFn()
	res := StatusResult{
		HoldoffMs:   DefaultSigningHoldoff.Milliseconds(),
		ServerNowMs: wallNow.UnixMilli(),
		Vehicles:    []VehicleControlStatus{},
	}

	appendTarget := func(tgt mavlink.ActuationTarget) {
		if tgt.SigningActive {
			res.SigningActive = true
		}
		res.Vehicles = append(res.Vehicles, s.buildVehicleControlStatus(tgt, monoNow))
	}

	ambiguousErr := func(sysid uint8) error {
		return &ControlError{
			Status:  http.StatusConflict,
			Code:    "ambiguous_vehicle_sysid",
			Message: fmt.Sprintf("multiple admitted vehicles share sysid %d; specify vehicle_id", sysid),
		}
	}

	if src, ok := s.targets.(SigningStatusSource); ok {
		res.SigningActive = src.SigningActive()
	}

	if filterVehicleKey != "" {
		var lookupSysID uint8
		if parsed, err := uxsvocab.ParseVehicleKey(filterVehicleKey); err == nil {
			lookupSysID = parsed.SysID
		}
		if tgt, found := s.lookupTargetForVehicleKey(filterVehicleKey, lookupSysID); found &&
			(filterSysID == nil || tgt.SysID == *filterSysID) {
			appendTarget(tgt)
		}
		return res, nil
	}
	if filterSysID != nil {
		if ks, isKeyed := s.targets.(KeyedTargetSource); isKeyed {
			matches := ks.ActuationTargetsForSysID(*filterSysID)
			if len(matches) > 1 {
				return StatusResult{}, ambiguousErr(*filterSysID)
			}
			if len(matches) == 1 {
				appendTarget(matches[0])
			}
			return res, nil
		}
		if tgt, found := s.targets.ActuationTarget(*filterSysID); found {
			appendTarget(tgt)
		}
		return res, nil
	}
	if src, ok := s.targets.(SigningStatusSource); ok {
		for _, tgt := range src.ActuationTargets() {
			appendTarget(tgt)
		}
	}
	return res, nil
}

func (s *Service) buildVehicleControlStatus(target mavlink.ActuationTarget, now time.Time) VehicleControlStatus {
	vkey := canonicalVehicleKey(target.SysID, target.PeerAddr, target)
	entityID := target.EntityID
	endpoint := ""
	if target.PeerAddr.IsValid() {
		normPeer := normalizeControlPeer(target.PeerAddr)
		endpoint = normPeer.String()
		if entityID == "" {
			if eid, err := uxsvocab.VehicleEntityIDForEndpoint(s.org, s.platform, normPeer, target.SysID); err == nil {
				entityID = eid
			}
		}
	}
	return VehicleControlStatus{
		VehicleID:          vkey,
		EntityID:           entityID,
		Endpoint:           endpoint,
		SysID:              target.SysID,
		SigningActive:      target.SigningActive,
		ClockSyncLocked:    target.ClockSyncLocked,
		LinkLost:           target.LinkLost,
		HoldoffRemainingMs: signingHoldoffRemainingMs(target, now),
	}
}

func signingHoldoffRemainingMs(target mavlink.ActuationTarget, now time.Time) int64 {
	if !target.SigningActive {
		return 0
	}
	if target.LinkLost || target.LinkConnectedAt.IsZero() {
		return DefaultSigningHoldoff.Milliseconds()
	}
	elapsed := now.Sub(target.LinkConnectedAt)
	if elapsed < 0 {
		return DefaultSigningHoldoff.Milliseconds()
	}
	if elapsed >= DefaultSigningHoldoff {
		return 0
	}
	rem := DefaultSigningHoldoff - elapsed
	return int64((rem + time.Millisecond - 1) / time.Millisecond)
}

func isSigningStartAction(actionSlug string) bool {
	switch actionSlug {
	case ActionArm,
		ActionModeTeleop,
		ActionModeAutonomous,
		ActionMissionStart,
		ActionMissionContinue,
		ActionMissionSetCurrent:
		return true
	default:
		return false
	}
}

func validateSigningMotionGate(sysid uint8, target mavlink.ActuationTarget, now time.Time) error {
	if !target.SigningActive {
		return nil
	}
	if remMs := signingHoldoffRemainingMs(target, now); remMs > 0 {
		return &ControlError{
			Status:  http.StatusConflict,
			Code:    "signing_holdoff_active",
			Message: fmt.Sprintf("vehicle sysid %d signed post-connect warmup holdoff active (%d ms remaining)", sysid, remMs),
		}
	}
	if !target.ClockSyncLocked {
		return &ControlError{
			Status:  http.StatusConflict,
			Code:    "clock_sync_unlocked",
			Message: fmt.Sprintf("vehicle sysid %d clock_sync_locked is false (signed motion commands refused; stop/hold/disarm remain available)", sysid),
		}
	}
	return nil
}

func validateTeleopTarget(sysid uint8, coordFrame uint8, target mavlink.ActuationTarget, ok bool) error {
	return validateTeleopTargetAt(sysid, coordFrame, false, target, ok, time.Now())
}

func validateTeleopTargetAt(sysid uint8, coordFrame uint8, nonZeroVelocity bool, target mavlink.ActuationTarget, ok bool, now time.Time) error {
	if !ok || !target.PeerAddr.IsValid() {
		return &ControlError{
			Status:  http.StatusNotFound,
			Code:    "vehicle_not_admitted",
			Message: fmt.Sprintf("vehicle sysid %d is not admitted", sysid),
		}
	}
	if target.LinkLost {
		return &ControlError{
			Status:  http.StatusConflict,
			Code:    "vehicle_link_lost",
			Message: fmt.Sprintf("vehicle sysid %d link is silent (LINK LOST)", sysid),
		}
	}
	if target.LinkTier == uxsvocab.LinkTierMeshSupervisory {
		return &ControlError{
			Status:  http.StatusForbidden,
			Code:    "supervisory_link_tier",
			Message: "continuous #84 velocity teleop is prohibited on mesh-supervisory links",
		}
	}
	if !target.Armed {
		return &ControlError{
			Status:  http.StatusConflict,
			Code:    "vehicle_disarmed",
			Message: fmt.Sprintf("vehicle sysid %d is disarmed", sysid),
		}
	}
	if target.Authority != uxsvocab.AuthorityCompanionTeleop {
		return &ControlError{
			Status:  http.StatusConflict,
			Code:    "authority_not_teleop",
			Message: fmt.Sprintf("vehicle sysid %d authority is %q (companion-teleop required)", sysid, target.Authority),
		}
	}
	if target.CurrentLinkHbUnconfirmed {
		return &ControlError{
			Status:  http.StatusConflict,
			Code:    "authority_not_teleop",
			Message: fmt.Sprintf("vehicle sysid %d velocity teleop suspended pending current-link vehicle heartbeat", sysid),
		}
	}
	if target.TeleopUncertain {
		code := target.TeleopUncertainReason
		status := http.StatusConflict
		switch code {
		case "supervisory_link_only", "supervisory_link_tier":
			code = "supervisory_link_tier"
			status = http.StatusForbidden
		case "vehicle_disarmed", "authority_preempted":
		default:
			code = "authority_not_teleop"
		}
		return &ControlError{
			Status:  status,
			Code:    code,
			Message: fmt.Sprintf("vehicle sysid %d velocity teleop suspended pending corroborated vehicle heartbeat (%s)", sysid, code),
		}
	}
	if coordFrame == mavcodec.MAVFrameBodyNED && !target.HasAttitude {
		return &ControlError{
			Status:  http.StatusConflict,
			Code:    "attitude_unmeasured",
			Message: fmt.Sprintf("vehicle sysid %d lacks measured attitude (#31 ATTITUDE_QUATERNION required for body-ned teleop)", sysid),
		}
	}
	if nonZeroVelocity {
		if err := validateSigningMotionGate(sysid, target, now); err != nil {
			return err
		}
	}
	return nil
}

func formatSITLOnlyMessage(actionSlug, detail string) string {
	if actionSlug == ActionArm || actionSlug == ActionDisarm {
		return fmt.Sprintf("action %q is restricted to sitl-local vehicles (%s): Use RC hardware arm switch", actionSlug, detail)
	}
	return fmt.Sprintf("action %q is restricted to sitl-local vehicles (%s)", actionSlug, detail)
}

func validateCommandTarget(sysid uint8, actionSlug string, sitlOnly bool, target mavlink.ActuationTarget, ok bool) error {
	return validateCommandTargetAt(sysid, actionSlug, sitlOnly, target, ok, time.Now())
}

func validateCommandTargetAt(sysid uint8, actionSlug string, sitlOnly bool, target mavlink.ActuationTarget, ok bool, now time.Time) error {
	if !ok || !target.PeerAddr.IsValid() {
		return &ControlError{
			Status:  http.StatusNotFound,
			Code:    "vehicle_not_admitted",
			Message: fmt.Sprintf("vehicle sysid %d is not admitted", sysid),
		}
	}
	if target.LinkLost {
		return &ControlError{
			Status:  http.StatusConflict,
			Code:    "vehicle_link_lost",
			Message: fmt.Sprintf("vehicle sysid %d link is silent (LINK LOST)", sysid),
		}
	}
	if sitlOnly {
		if target.LinkTier != uxsvocab.LinkTierSITLLocal {
			return &ControlError{
				Status:  http.StatusForbidden,
				Code:    "sitl_only_action",
				Message: formatSITLOnlyMessage(actionSlug, fmt.Sprintf("current link_tier=%q", target.LinkTier)),
			}
		}
		if target.CurrentLinkHbUnconfirmed {
			return &ControlError{
				Status:  http.StatusForbidden,
				Code:    "sitl_only_action",
				Message: formatSITLOnlyMessage(actionSlug, "current-link heartbeat required"),
			}
		}
		if (target.UncertainLinkTier != "" && target.UncertainLinkTier != uxsvocab.LinkTierSITLLocal) ||
			(target.TeleopUncertain &&
				(target.TeleopUncertainReason == "supervisory_link_only" ||
					target.TeleopUncertainReason == "supervisory_link_tier")) {
			effTier := target.UncertainLinkTier
			if effTier == "" {
				effTier = uxsvocab.LinkTierMeshSupervisory
			}
			return &ControlError{
				Status:  http.StatusForbidden,
				Code:    "sitl_only_action",
				Message: formatSITLOnlyMessage(actionSlug, fmt.Sprintf("uncertain link_tier=%q", effTier)),
			}
		}
	}
	if !isSITLFaultAction(actionSlug) {
		if target.Authority == uxsvocab.AuthorityDirectCRSFOverride ||
			(target.TeleopUncertain && target.UncertainAuthority == uxsvocab.AuthorityDirectCRSFOverride) {
			return &ControlError{
				Status:  http.StatusConflict,
				Code:    "authority_preempted",
				Message: "hardware RC pilot override (direct-crsf-override) holds actuator authority",
			}
		}
		if target.Authority == uxsvocab.AuthorityMCUFailsafe && (target.Armed || actionSlug == ActionArm) && actionSlug != ActionDisarm {
			return &ControlError{
				Status:  http.StatusConflict,
				Code:    "authority_preempted",
				Message: "MCU hardware failsafe (mcu-failsafe) holds actuator authority",
			}
		}
		if target.TeleopUncertain && target.UncertainAuthority == uxsvocab.AuthorityMCUFailsafe &&
			(target.Armed || target.UncertainArmed || actionSlug == ActionArm) && actionSlug != ActionDisarm {
			return &ControlError{
				Status:  http.StatusConflict,
				Code:    "authority_preempted",
				Message: "MCU hardware failsafe (mcu-failsafe) holds actuator authority",
			}
		}
		if target.TeleopUncertain && target.UncertainAuthority == "" &&
			target.TeleopUncertainReason == "authority_preempted" && actionSlug != ActionDisarm {
			return &ControlError{
				Status:  http.StatusConflict,
				Code:    "authority_preempted",
				Message: "actuator authority is uncertain (authority_preempted)",
			}
		}
		if isSigningStartAction(actionSlug) {
			if err := validateSigningMotionGate(sysid, target, now); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) validateRequestIdentity(rawVehicleID string, rawSysID uint8) (uint8, error) {
	trimmed := strings.TrimSpace(rawVehicleID)
	sysid := rawSysID
	if trimmed != "" {
		var (
			parsed uxsvocab.VehicleIdentity
			err    error
		)
		if strings.Contains(trimmed, ".") {
			parsed, err = uxsvocab.ParseVehicleEntityID(trimmed)
		} else {
			parsed, err = uxsvocab.ParseVehicleKey(trimmed)
		}
		if err != nil || (parsed.Org != "" && (parsed.Org != s.org || parsed.Platform != s.platform)) {
			return 0, &ControlError{
				Status:  http.StatusBadRequest,
				Code:    "invalid_vehicle_id",
				Message: fmt.Sprintf("invalid vehicle_id %q (expected canonical vehicle key or local 6-part uxs.vehicle entity ID)", rawVehicleID),
			}
		}
		if rawSysID != 0 && rawSysID != parsed.SysID {
			return 0, &ControlError{
				Status:  http.StatusBadRequest,
				Code:    "invalid_vehicle_id",
				Message: fmt.Sprintf("vehicle_id %q sysid %d does not match request sysid %d", rawVehicleID, parsed.SysID, rawSysID),
			}
		}
		sysid = parsed.SysID
	}
	if !isValidVehicleSysID(sysid) {
		return 0, &ControlError{
			Status:  http.StatusBadRequest,
			Code:    "invalid_sysid",
			Message: fmt.Sprintf("sysid %d must be in range [1..254]", sysid),
		}
	}
	return sysid, nil
}

func (s *Service) hasObservationResolver() bool {
	if _, ok := s.targets.(KeyedObservationResolver); ok {
		return true
	}
	_, ok := s.targets.(ObservationResolver)
	return ok
}

func (s *Service) resolveTargetObservation(vkey string, sysid uint8, obsRev, authorityEpoch uint64, observedMs int64) (uint64, bool, bool) {
	if kr, ok := s.targets.(KeyedObservationResolver); ok && vkey != "" {
		if _, _, err := uxsvocab.ParseEndpointVehicleKey(vkey); err == nil {
			rev, matched := kr.ResolveObservationByKey(vkey, obsRev, authorityEpoch, observedMs)
			return rev, true, matched
		}
	}
	if r, ok := s.targets.(ObservationResolver); ok {
		rev, matched := r.ResolveObservation(sysid, obsRev, authorityEpoch, observedMs)
		return rev, true, matched
	}
	return 0, false, false
}

func (s *Service) recordStoppedSessionLocked(vkey string, session string) {
	if vkey == "" || session == "" {
		return
	}
	ring := s.stoppedSessions[vkey]
	if ring == nil {
		ring = &stoppedSessionRing{}
		s.stoppedSessions[vkey] = ring
	}
	ring.add(session)
}

func (s *Service) syncObsIncarnationLocked(vkey string, inc string) {
	if vkey == "" || inc == "" {
		return
	}
	prev := s.lastObsIncarnation[vkey]
	if prev != "" && prev != inc {
		delete(s.sitlDrift, vkey)
		delete(s.minEngageObsRev, vkey)
		delete(s.minEngageObsMs, vkey)
		if st := s.preemptState[vkey]; st != nil {
			st.preemptedAtMs = 0
			st.preemptEpoch = 0
			st.preemptObsRev = 0
			st.recoveryReady = false
			st.recoveryObservedMs = 0
			st.recoveryObsRev = 0
			st.recoveryEpoch = 0
			st.recoveryIncarnation = ""
		}
	}
	s.lastObsIncarnation[vkey] = inc
}

func (s *Service) ensurePreemptRecoveryObservedLocked(vkey string, target mavlink.ActuationTarget, ok bool) {
	st := s.preemptState[vkey]
	if st == nil || !ok || target.LinkLost || target.CurrentLinkHbUnconfirmed || target.TeleopUncertain ||
		target.LinkTier == uxsvocab.LinkTierMeshSupervisory ||
		!target.Armed || target.Authority != uxsvocab.AuthorityCompanionTeleop {
		return
	}
	useObsRev := s.hasObservationResolver() && target.ObservationRev > 0
	if !st.recoveryReady {
		recMs := target.HeartbeatObservedUnixNs / int64(time.Millisecond)
		if !useObsRev && recMs <= st.preemptedAtMs {
			recMs = st.preemptedAtMs + 1
		}
		st.recoveryReady = true
		st.recoveryObservedMs = recMs
		if useObsRev {
			st.recoveryObsRev = target.ObservationRev
			if target.ObservationRev > s.minEngageObsRev[vkey] {
				s.minEngageObsRev[vkey] = target.ObservationRev
			}
		} else if recMs > s.minEngageObsMs[vkey] {
			s.minEngageObsMs[vkey] = recMs
		}
		if target.AuthorityEpoch > 0 {
			st.recoveryEpoch = target.AuthorityEpoch
		}
		if target.AuthorityIncarnation != "" {
			st.recoveryIncarnation = target.AuthorityIncarnation
		}
		return
	}
	if target.AuthorityIncarnation != "" && st.recoveryIncarnation != target.AuthorityIncarnation {
		st.recoveryIncarnation = target.AuthorityIncarnation
		st.recoveryEpoch = target.AuthorityEpoch
		if useObsRev {
			st.recoveryObsRev = target.ObservationRev
		}
	}
}

func (s *Service) validateEngageObservationLocked(vkey string, sysid uint8, session string, req TeleopRequest, target mavlink.ActuationTarget, ok bool, now time.Time) (uint64, bool, error) {
	if !req.Engage {
		return 0, false, nil
	}
	curInc := ""
	if ok {
		curInc = target.AuthorityIncarnation
	}
	s.syncObsIncarnationLocked(vkey, curInc)

	st := s.preemptState[vkey]
	rejectPreempt := func(msg string) error {
		s.recordStoppedSessionLocked(vkey, session)
		return &ControlError{
			Status:  http.StatusConflict,
			Code:    "preemption_latched",
			Message: msg,
		}
	}
	rejectNotEngaged := func(msg string) error {
		s.recordStoppedSessionLocked(vkey, session)
		return &ControlError{
			Status:  http.StatusConflict,
			Code:    "teleop_not_engaged",
			Message: msg,
		}
	}

	if req.AuthorityIncarnation != "" && curInc != "" && req.AuthorityIncarnation != curInc {
		if st != nil {
			return 0, false, rejectPreempt(fmt.Sprintf("vehicle sysid %d teleop authority incarnation mismatch (%q != %q)", sysid, req.AuthorityIncarnation, curInc))
		}
		return 0, false, rejectNotEngaged(fmt.Sprintf("vehicle sysid %d authority incarnation changed (%q -> %q) prior to engage", sysid, req.AuthorityIncarnation, curInc))
	}

	hasResolver := s.hasObservationResolver()
	useObsRev := hasResolver && ok && target.ObservationRev > 0
	hasObsInput := req.ObservationRev > 0 || req.ObservedMs > 0
	var reqObsRev uint64
	if useObsRev && hasObsInput {
		resolvedRev, _, matched := s.resolveTargetObservation(vkey, sysid, req.ObservationRev, req.AuthorityEpoch, req.ObservedMs)
		if !matched {
			if st != nil {
				isPreOverride := st.latched ||
					(st.preemptEpoch > 0 && req.AuthorityEpoch > 0 && req.AuthorityEpoch <= st.preemptEpoch) ||
					(st.preemptedAtMs > 0 && req.ObservationRev == 0 && req.ObservedMs > 0 && req.ObservedMs <= st.preemptedAtMs)
				if !isPreOverride && req.ObservedMs > 0 && st.preemptObsRev > 0 {
					if anyRev, _, anyOK := s.resolveTargetObservation(vkey, sysid, 0, 0, req.ObservedMs); anyOK && anyRev <= st.preemptObsRev {
						isPreOverride = true
					}
				}
				if isPreOverride {
					return 0, true, rejectPreempt(fmt.Sprintf("vehicle sysid %d teleop observation does not match current post-recovery state", sysid))
				}
			}
			return 0, true, rejectNotEngaged(fmt.Sprintf("vehicle sysid %d teleop observation does not match current vehicle state", sysid))
		}
		reqObsRev = resolvedRev
	}
	if ok && target.PostEviction {
		hasIncarnationEvidence := curInc != "" && req.AuthorityIncarnation == curInc
		hasObsRevEvidence := useObsRev && req.ObservationRev > 0 && reqObsRev > 0
		hasObsMsEvidence := useObsRev && req.ObservedMs > 0 && reqObsRev > 0 && req.ObservedMs > target.EvictedHbObsFloorMs
		if !hasIncarnationEvidence && !hasObsRevEvidence && !hasObsMsEvidence {
			return 0, useObsRev, rejectNotEngaged(fmt.Sprintf("vehicle sysid %d teleop engage after session eviction requires current authority_incarnation, observation_rev, or post-eviction observed_ms", sysid))
		}
	}

	if st != nil {
		s.ensurePreemptRecoveryObservedLocked(vkey, target, ok)
		rejectStaleForState := func(msg string) error {
			if st.latched ||
				(st.preemptEpoch > 0 && req.AuthorityEpoch > 0 && req.AuthorityEpoch <= st.preemptEpoch) ||
				(useObsRev && st.preemptObsRev > 0 && reqObsRev > 0 && reqObsRev <= st.preemptObsRev) ||
				(!useObsRev && st.preemptedAtMs > 0 && req.ObservedMs > 0 && req.ObservedMs <= st.preemptedAtMs) {
				return rejectPreempt(msg)
			}
			return rejectNotEngaged(msg)
		}
		if !st.recoveryReady {
			return 0, useObsRev, rejectPreempt(fmt.Sprintf("vehicle sysid %d teleop was preempted — re-engage requires current post-recovery authority observation", sysid))
		}
		hasValidEpoch := false
		if req.AuthorityEpoch > 0 {
			if st.recoveryEpoch == 0 || req.AuthorityEpoch < st.recoveryEpoch {
				return 0, useObsRev, rejectStaleForState(fmt.Sprintf("vehicle sysid %d teleop authority epoch %d precedes recovery epoch %d", sysid, req.AuthorityEpoch, st.recoveryEpoch))
			}
			if ok && target.AuthorityEpoch > 0 && req.AuthorityEpoch != target.AuthorityEpoch {
				return 0, useObsRev, rejectStaleForState(fmt.Sprintf("vehicle sysid %d teleop authority epoch %d does not match current vehicle epoch %d", sysid, req.AuthorityEpoch, target.AuthorityEpoch))
			}
			if curInc != "" && req.AuthorityIncarnation == "" {
				if !hasObsInput {
					return 0, useObsRev, rejectStaleForState(fmt.Sprintf("vehicle sysid %d teleop re-engage requires authority_incarnation or post-recovery observation", sysid))
				}
			} else {
				hasValidEpoch = true
			}
		}
		hasValidObs := false
		if useObsRev {
			if reqObsRev > 0 {
				if st.recoveryObsRev == 0 || reqObsRev < st.recoveryObsRev || (st.preemptObsRev > 0 && reqObsRev <= st.preemptObsRev) {
					return 0, true, rejectStaleForState(fmt.Sprintf("vehicle sysid %d teleop observation_rev %d precedes post-recovery floor %d", sysid, reqObsRev, st.recoveryObsRev))
				}
				hasValidObs = true
			}
		} else if req.ObservedMs > 0 {
			if st.recoveryObservedMs == 0 || req.ObservedMs < st.recoveryObservedMs || req.ObservedMs <= st.preemptedAtMs {
				return 0, false, rejectStaleForState(fmt.Sprintf("vehicle sysid %d teleop was preempted — observed_ms %d precedes post-recovery floor %d", sysid, req.ObservedMs, st.recoveryObservedMs))
			}
			hasValidObs = true
		}
		if !hasValidEpoch && !hasValidObs {
			return 0, useObsRev, rejectStaleForState(fmt.Sprintf("vehicle sysid %d teleop was preempted — re-engage requires current post-recovery authority observation", sysid))
		}
	} else if ok && req.AuthorityEpoch > 0 {
		if target.AuthorityEpoch > 0 && req.AuthorityEpoch != target.AuthorityEpoch {
			return 0, useObsRev, rejectNotEngaged(fmt.Sprintf("vehicle sysid %d authority epoch mismatch (%d vs %d) prior to engage", sysid, req.AuthorityEpoch, target.AuthorityEpoch))
		}
		if curInc != "" && req.AuthorityIncarnation == "" && !hasObsInput {
			return 0, useObsRev, rejectNotEngaged(fmt.Sprintf("vehicle sysid %d authority_epoch requires authority_incarnation or observed_ms", sysid))
		}
	}

	curLease := s.leases[vkey]
	if curLease != nil && !now.Before(curLease.expiresAt) {
		curLease = nil
	}
	if useObsRev {
		minRev := s.minEngageObsRev[vkey]
		if reqObsRev > 0 && minRev > 0 && reqObsRev < minRev {
			s.recordStoppedSessionLocked(vkey, session)
			return 0, true, &ControlError{
				Status:  http.StatusConflict,
				Code:    "teleop_session_superseded",
				Message: fmt.Sprintf("teleop engage observation_rev %d is older than active floor %d on vehicle sysid %d", reqObsRev, minRev, sysid),
			}
		}
		if curLease != nil && curLease.session != "" && curLease.session != session {
			if reqObsRev == 0 && curLease.engagedObsRev > 0 {
				s.recordStoppedSessionLocked(vkey, session)
				return 0, true, &ControlError{
					Status:  http.StatusConflict,
					Code:    "teleop_session_superseded",
					Message: fmt.Sprintf("teleop engage without observation cannot evict newer session %q on vehicle sysid %d", curLease.session, sysid),
				}
			}
			if req.AuthorityEpoch == 0 && curLease.engagedEpoch > 0 && reqObsRev < curLease.engagedObsRev {
				s.recordStoppedSessionLocked(vkey, session)
				return 0, true, &ControlError{
					Status:  http.StatusConflict,
					Code:    "teleop_session_superseded",
					Message: fmt.Sprintf("teleop engage cannot evict newer epoch-fenced session %q on vehicle sysid %d", curLease.session, sysid),
				}
			}
		}
		return reqObsRev, true, nil
	}

	minObs := s.minEngageObsMs[vkey]
	if req.ObservedMs > 0 && minObs > 0 && req.ObservedMs < minObs {
		s.recordStoppedSessionLocked(vkey, session)
		return 0, false, &ControlError{
			Status:  http.StatusConflict,
			Code:    "teleop_session_superseded",
			Message: fmt.Sprintf("teleop engage observed_ms %d is older than active floor %d on vehicle sysid %d", req.ObservedMs, minObs, sysid),
		}
	}
	if curLease != nil && curLease.session != "" && curLease.session != session {
		if req.ObservedMs <= 0 && curLease.engagedObsMs > 0 {
			s.recordStoppedSessionLocked(vkey, session)
			return 0, false, &ControlError{
				Status:  http.StatusConflict,
				Code:    "teleop_session_superseded",
				Message: fmt.Sprintf("teleop engage without observed_ms cannot evict newer session %q on vehicle sysid %d", curLease.session, sysid),
			}
		}
		if req.AuthorityEpoch == 0 && curLease.engagedEpoch > 0 && req.ObservedMs < curLease.engagedObsMs {
			s.recordStoppedSessionLocked(vkey, session)
			return 0, false, &ControlError{
				Status:  http.StatusConflict,
				Code:    "teleop_session_superseded",
				Message: fmt.Sprintf("teleop engage cannot evict newer epoch-fenced session %q on vehicle sysid %d", curLease.session, sysid),
			}
		}
	}
	return 0, false, nil
}

func (s *Service) checkTeleopSessionLocked(vkey string, sysid uint8, session string, seq uint64, engage bool, now time.Time) error {
	if session != "" && s.stoppedSessions[vkey].contains(session) {
		if s.isPreemptLatchedLocked(vkey) {
			return &ControlError{
				Status:  http.StatusConflict,
				Code:    "preemption_latched",
				Message: fmt.Sprintf("vehicle sysid %d teleop session %q was preempted — explicit re-engage required", sysid, session),
			}
		}
		return &ControlError{
			Status:  http.StatusConflict,
			Code:    "teleop_session_stopped",
			Message: fmt.Sprintf("teleop session %q on vehicle sysid %d has already disengaged", session, sysid),
		}
	}
	if s.isPreemptLatchedLocked(vkey) && !engage {
		return &ControlError{
			Status:  http.StatusConflict,
			Code:    "preemption_latched",
			Message: fmt.Sprintf("vehicle sysid %d teleop was preempted — explicit re-engage required", sysid),
		}
	}
	cur := s.leases[vkey]
	if cur != nil && !now.Before(cur.expiresAt) {
		cur = nil
	}
	if !engage {
		if cur == nil {
			return &ControlError{
				Status:  http.StatusConflict,
				Code:    "teleop_not_engaged",
				Message: fmt.Sprintf("vehicle sysid %d has no active teleop lease — explicit engage required", sysid),
			}
		}
		if session != "" && cur.session != "" && session != cur.session {
			return &ControlError{
				Status:  http.StatusConflict,
				Code:    "teleop_session_superseded",
				Message: fmt.Sprintf("teleop session %q was superseded on vehicle sysid %d", session, sysid),
			}
		}
	}
	if cur != nil && seq > 0 && cur.lastSeq > 0 && session == cur.session && seq <= cur.lastSeq {
		return &ControlError{
			Status:  http.StatusConflict,
			Code:    "teleop_seq_superseded",
			Message: fmt.Sprintf("teleop sequence %d is older than latest %d on vehicle sysid %d", seq, cur.lastSeq, sysid),
		}
	}
	return nil
}

func (s *Service) revokeUncertainLease(vkey string, sysid uint8, session string, engage bool, fallbackTarget mavlink.ActuationTarget) {
	releaseEgress := s.acquireEgressGate(vkey)
	defer releaseEgress()

	liveTarget, liveOK := s.lookupTargetForVehicleKey(vkey, sysid)
	var zeroPeer netip.AddrPort
	var zeroFrame uint8
	var zeroGen uint64
	var shouldZero bool
	s.mu.Lock()
	if fallbackTarget.SessionGen > 0 && s.isSessionGenRetiredLocked(vkey, fallbackTarget.SessionGen, liveTarget, liveOK) {
		s.mu.Unlock()
		return
	}
	if liveOK && fallbackTarget.SessionGen > 0 && liveTarget.SessionGen != 0 && liveTarget.SessionGen != fallbackTarget.SessionGen {
		s.mu.Unlock()
		return
	}
	checkFrame := mavcodec.MAVFrameLocalNED
	if prev, had := s.leases[vkey]; had {
		checkFrame = prev.coordFrame
	}
	liveErr := validateTeleopTarget(sysid, checkFrame, liveTarget, liveOK)
	if prev, had := s.leases[vkey]; had &&
		(fallbackTarget.SessionGen == 0 || (prev.sessionGen == fallbackTarget.SessionGen)) {
		sameSession := (session != "" && prev.session == session) || (session == "" && prev.session == "")
		newerObs := (fallbackTarget.ObservationRev > 0 && prev.engagedObsRev > fallbackTarget.ObservationRev) ||
			(fallbackTarget.HeartbeatObservedUnixNs > 0 && prev.engagedObsMs > fallbackTarget.HeartbeatObservedUnixNs/int64(time.Millisecond))
		if liveErr != nil || (!engage && sameSession && !newerObs) {
			zeroPeer = prev.peer
			zeroFrame = prev.coordFrame
			zeroGen = prev.sessionGen
			s.recordStoppedSessionLocked(vkey, prev.session)
			delete(s.leases, vkey)
			s.authEpoch[vkey]++
			shouldZero = true
		}
	}
	if session != "" && (fallbackTarget.SessionGen == 0 || !s.isSessionGenRetiredLocked(vkey, fallbackTarget.SessionGen, liveTarget, liveOK)) && liveOK {
		s.recordStoppedSessionLocked(vkey, session)
	}
	s.mu.Unlock()

	if shouldZero {
		target := liveTarget
		if !liveOK {
			target = fallbackTarget
		}
		if (zeroGen == 0 || target.SessionGen == 0 || target.SessionGen == zeroGen) &&
			(fallbackTarget.SessionGen == 0 || target.SessionGen == 0 || target.SessionGen == fallbackTarget.SessionGen) &&
			!target.LinkLost && target.PeerAddr.IsValid() &&
			target.PeerAddr == zeroPeer &&
			target.LinkTier != uxsvocab.LinkTierMeshSupervisory &&
			target.Authority == uxsvocab.AuthorityCompanionTeleop &&
			target.TeleopUncertainReason != "authority_preempted" &&
			target.TeleopUncertainReason != "supervisory_link_only" {
			_ = s.sendZeroVelocity(sysid, zeroFrame, target.PeerAddr, s.nowFn())
		}
	}
}

// SubmitTeleop validates safety gates and forwards an at-most-once #84 velocity setpoint
// (or explicit zero-velocity release on Stop) to the pinned peer UDP endpoint.
func (s *Service) SubmitTeleop(_ context.Context, req TeleopRequest) (TeleopResult, error) {
	resolvedSysID, err := s.validateRequestIdentity(req.VehicleID, req.SysID)
	if err != nil {
		return TeleopResult{}, err
	}
	req.SysID = resolvedSysID
	vx32, okVx := narrowFiniteFloat32(req.Vx)
	vy32, okVy := narrowFiniteFloat32(req.Vy)
	vz32, okVz := narrowFiniteFloat32(req.Vz)
	yaw32, okYaw := narrowFiniteFloat32(req.YawRate)
	if !okVx || !okVy || !okVz || !okYaw {
		return TeleopResult{}, &ControlError{
			Status:  http.StatusBadRequest,
			Code:    "non_finite_value",
			Message: "teleop velocity and yaw_rate values must be finite float32 numbers",
		}
	}
	coordFrame, err := resolveCoordinateFrame(req.Frame)
	if err != nil {
		return TeleopResult{}, err
	}
	session := strings.TrimSpace(req.Session)

	var (
		hadPreStopLease  bool
		preStopLeaseKey  string
		preStopLeaseGen  uint64
		preStopLeaseSess string
	)
	if req.Stop {
		hadPreStopLease, preStopLeaseKey, preStopLeaseGen, preStopLeaseSess = s.capturePreStopLease(req.VehicleID, req.SysID)
	}

	vkey, sysid, initialTarget, ok, err := s.resolveNewRequestTarget(req.VehicleID, req.SysID, req.Stop)
	if err != nil {
		return TeleopResult{}, err
	}
	req.SysID = sysid

	if req.Stop {
		hadPreLeaseForKey := hadPreStopLease && (preStopLeaseKey == "" || preStopLeaseKey == vkey)
		if !ok && !hadPreLeaseForKey {
			return TeleopResult{
				VehicleID:   vkey,
				SysID:       sysid,
				LeaseActive: false,
			}, nil
		}
		expectedGen := initialTarget.SessionGen
		if expectedGen == 0 && hadPreLeaseForKey {
			expectedGen = preStopLeaseGen
		}

		var releasePeer netip.AddrPort
		var releaseFrame uint8
		var releaseGen uint64
		var shouldZero bool

		releaseEgress := s.acquireEgressGate(vkey)
		defer releaseEgress()

		curTarget, curOK := s.lookupPinnedRequestTarget(vkey, sysid)
		s.mu.Lock()
		if expectedGen > 0 && s.isSessionGenRetiredLocked(vkey, expectedGen, curTarget, curOK) {
			s.mu.Unlock()
			return TeleopResult{
				VehicleID:   vkey,
				SysID:       sysid,
				LeaseActive: false,
			}, nil
		}
		prev, hadLease := s.leases[vkey]
		if !curOK && !hadLease {
			s.mu.Unlock()
			return TeleopResult{
				VehicleID:   vkey,
				SysID:       sysid,
				LeaseActive: false,
			}, nil
		}
		if !ok && hadLease {
			if !hadPreLeaseForKey ||
				(prev.sessionGen > 0 && prev.sessionGen != preStopLeaseGen) ||
				prev.session != preStopLeaseSess {
				s.mu.Unlock()
				return TeleopResult{
					VehicleID:   vkey,
					SysID:       sysid,
					LeaseActive: false,
				}, nil
			}
		}
		if hadLease && expectedGen > 0 && prev.sessionGen > 0 && prev.sessionGen != expectedGen {
			s.mu.Unlock()
			return TeleopResult{
				VehicleID:   vkey,
				SysID:       sysid,
				LeaseActive: false,
			}, nil
		}
		if curOK && curTarget.SessionGen > 0 {
			s.observeSessionGenLocked(vkey, curTarget.SessionGen)
		}
		if curOK || hadLease {
			s.recordStoppedSessionLocked(vkey, session)
		}
		if hadLease && (session == "" || prev.session == "" || prev.session == session) {
			delete(s.leases, vkey)
			s.authEpoch[vkey]++
			releaseFrame = prev.coordFrame
			releasePeer = prev.peer
			releaseGen = prev.sessionGen
			shouldZero = true
		}
		s.mu.Unlock()

		var stopEntityID, stopEndpoint string
		if curOK {
			stopEntityID = curTarget.EntityID
			if curTarget.PeerAddr.IsValid() {
				stopEndpoint = normalizeControlPeer(curTarget.PeerAddr).String()
			}
		} else if ok {
			stopEntityID = initialTarget.EntityID
			if initialTarget.PeerAddr.IsValid() {
				stopEndpoint = normalizeControlPeer(initialTarget.PeerAddr).String()
			}
		}
		if shouldZero && curOK &&
			(expectedGen == 0 || curTarget.SessionGen == 0 || curTarget.SessionGen == expectedGen) &&
			(releaseGen == 0 || curTarget.SessionGen == 0 || curTarget.SessionGen == releaseGen) &&
			!curTarget.LinkLost && curTarget.PeerAddr.IsValid() &&
			curTarget.PeerAddr == releasePeer &&
			curTarget.LinkTier != uxsvocab.LinkTierMeshSupervisory &&
			curTarget.Authority == uxsvocab.AuthorityCompanionTeleop &&
			curTarget.TeleopUncertainReason != "authority_preempted" &&
			curTarget.TeleopUncertainReason != "supervisory_link_only" {
			stopEntityID = curTarget.EntityID
			stopEndpoint = normalizeControlPeer(curTarget.PeerAddr).String()
			_ = s.sendZeroVelocity(sysid, releaseFrame, curTarget.PeerAddr, s.nowFn())
		}
		return TeleopResult{
			VehicleID:   vkey,
			EntityID:    stopEntityID,
			Endpoint:    stopEndpoint,
			SysID:       sysid,
			LeaseActive: false,
		}, nil
	}

	nonZeroVelocity := vx32 != 0 || vy32 != 0 || vz32 != 0 || yaw32 != 0
	monoNow := s.monoNowFn()
	if err := validateTeleopTargetAt(sysid, coordFrame, nonZeroVelocity, initialTarget, ok, monoNow); err != nil {
		if ok && initialTarget.TeleopUncertain {
			s.revokeUncertainLease(vkey, sysid, session, req.Engage, initialTarget)
		}
		return TeleopResult{}, err
	}

	now := s.nowFn()
	s.mu.Lock()
	if initialTarget.SessionGen > 0 {
		if s.isRetiredSessionLocked(vkey, initialTarget.SessionGen) {
			s.mu.Unlock()
			return TeleopResult{}, &ControlError{
				Status:  http.StatusNotFound,
				Code:    "vehicle_not_admitted",
				Message: fmt.Sprintf("vehicle sysid %d session was evicted", sysid),
			}
		}
		s.observeSessionGenLocked(vkey, initialTarget.SessionGen)
	}
	if session != "" && s.stoppedSessions[vkey].contains(session) {
		err := s.checkTeleopSessionLocked(vkey, sysid, session, req.Seq, req.Engage, now)
		s.mu.Unlock()
		return TeleopResult{}, err
	}
	if s.isPreemptLatchedLocked(vkey) && !req.Engage {
		s.mu.Unlock()
		return TeleopResult{}, &ControlError{
			Status:  http.StatusConflict,
			Code:    "preemption_latched",
			Message: fmt.Sprintf("vehicle sysid %d teleop was preempted — explicit re-engage required", sysid),
		}
	}
	if _, _, err := s.validateEngageObservationLocked(vkey, sysid, session, req, initialTarget, ok, now); err != nil {
		s.mu.Unlock()
		return TeleopResult{}, err
	}
	startEpoch := s.authEpoch[vkey]
	lastHB, seenHB := s.lastGCSHB[vkey]
	hasLiveLease := false
	if cur := s.leases[vkey]; cur != nil && now.Before(cur.expiresAt) {
		hasLiveLease = true
	}
	shouldSendGCSHB := (req.Engage || hasLiveLease) &&
		(!seenHB || now.Before(lastHB) || !now.Before(lastHB.Add(s.gcsHeartbeatInterval)))
	s.mu.Unlock()

	if shouldSendGCSHB {
		_ = s.sendGCSHeartbeat(initialTarget.PeerAddr)
	}

	// Per-vehicle serialized egress: enforce overdue lease deadman expiry under the same
	// per-session egress gate as the expiry worker, validate pinned vehicle key, peer,
	// session generation, authority epoch, post-recovery observation, and session/sequence
	// ordering, transmit #84 while holding the per-session gate, and commit the lease only
	// once SendFrame succeeds.
	releaseEgress := s.acquireEgressGate(vkey)
	defer releaseEgress()

	curTarget, curOK := s.lookupPinnedRequestTarget(vkey, sysid)
	s.mu.Lock()
	now = s.nowFn()
	if initialTarget.SessionGen > 0 {
		if s.isSessionGenRetiredLocked(vkey, initialTarget.SessionGen, curTarget, curOK) {
			s.mu.Unlock()
			return TeleopResult{}, &ControlError{
				Status:  http.StatusNotFound,
				Code:    "vehicle_not_admitted",
				Message: fmt.Sprintf("vehicle sysid %d session was evicted", sysid),
			}
		}
		if !curOK || curTarget.SessionGen != initialTarget.SessionGen || curTarget.PeerAddr != initialTarget.PeerAddr {
			s.mu.Unlock()
			return TeleopResult{}, &ControlError{
				Status:  http.StatusConflict,
				Code:    "vehicle_peer_changed",
				Message: fmt.Sprintf("vehicle sysid %d pinned peer changed prior to transmit", sysid),
			}
		}
		s.observeSessionGenLocked(vkey, curTarget.SessionGen)
	} else if curOK && curTarget.SessionGen > 0 {
		if s.isSessionGenRetiredLocked(vkey, curTarget.SessionGen, curTarget, curOK) {
			curOK = false
			curTarget = mavlink.ActuationTarget{}
		} else {
			s.observeSessionGenLocked(vkey, curTarget.SessionGen)
		}
	}
	if prev := s.leases[vkey]; prev != nil && !now.Before(prev.expiresAt) &&
		(initialTarget.SessionGen == 0 || prev.sessionGen == 0 || prev.sessionGen == initialTarget.SessionGen) {
		expPeer := prev.peer
		expFrame := prev.coordFrame
		expGen := prev.sessionGen
		s.recordStoppedSessionLocked(vkey, prev.session)
		delete(s.leases, vkey)
		s.authEpoch[vkey]++
		if s.authEpoch[vkey] == startEpoch+1 && !s.isPreemptLatchedLocked(vkey) {
			startEpoch = s.authEpoch[vkey]
		}
		s.mu.Unlock()
		if target, tOK := s.lookupTargetForVehicleKey(vkey, sysid); tOK &&
			(expGen == 0 || target.SessionGen == 0 || target.SessionGen == expGen) &&
			!target.LinkLost && target.PeerAddr.IsValid() &&
			target.PeerAddr == expPeer &&
			target.LinkTier != uxsvocab.LinkTierMeshSupervisory &&
			target.Authority == uxsvocab.AuthorityCompanionTeleop &&
			target.TeleopUncertainReason != "authority_preempted" &&
			target.TeleopUncertainReason != "supervisory_link_only" {
			_ = s.sendZeroVelocity(sysid, expFrame, target.PeerAddr, now)
		}
		curTarget, curOK = s.lookupPinnedRequestTarget(vkey, sysid)
		s.mu.Lock()
		now = s.nowFn()
		if initialTarget.SessionGen > 0 && s.isSessionGenRetiredLocked(vkey, initialTarget.SessionGen, curTarget, curOK) {
			s.mu.Unlock()
			return TeleopResult{}, &ControlError{
				Status:  http.StatusNotFound,
				Code:    "vehicle_not_admitted",
				Message: fmt.Sprintf("vehicle sysid %d session was evicted", sysid),
			}
		}
	}
	expiresAt := now.Add(s.teleopTTL)
	if err := validateTeleopTargetAt(sysid, coordFrame, nonZeroVelocity, curTarget, curOK, s.monoNowFn()); err != nil {
		var zeroPeer netip.AddrPort
		var zeroFrame uint8
		var zeroGen uint64
		var shouldZero bool
		if curOK && curTarget.TeleopUncertain {
			if prev, had := s.leases[vkey]; had &&
				(initialTarget.SessionGen == 0 || prev.sessionGen == 0 || prev.sessionGen == initialTarget.SessionGen) {
				zeroPeer = prev.peer
				zeroFrame = prev.coordFrame
				zeroGen = prev.sessionGen
				s.recordStoppedSessionLocked(vkey, prev.session)
				delete(s.leases, vkey)
				s.authEpoch[vkey]++
				shouldZero = true
			}
			if req.Engage && session != "" {
				s.recordStoppedSessionLocked(vkey, session)
			}
		}
		s.mu.Unlock()
		if shouldZero &&
			(zeroGen == 0 || curTarget.SessionGen == 0 || curTarget.SessionGen == zeroGen) &&
			!curTarget.LinkLost && curTarget.PeerAddr.IsValid() &&
			curTarget.PeerAddr == zeroPeer &&
			curTarget.LinkTier != uxsvocab.LinkTierMeshSupervisory &&
			curTarget.Authority == uxsvocab.AuthorityCompanionTeleop &&
			curTarget.TeleopUncertainReason != "authority_preempted" &&
			curTarget.TeleopUncertainReason != "supervisory_link_only" {
			_ = s.sendZeroVelocity(sysid, zeroFrame, curTarget.PeerAddr, now)
		}
		return TeleopResult{}, err
	}
	if curTarget.PeerAddr != initialTarget.PeerAddr ||
		(initialTarget.SessionGen > 0 && curTarget.SessionGen != initialTarget.SessionGen) {
		s.mu.Unlock()
		return TeleopResult{}, &ControlError{
			Status:  http.StatusConflict,
			Code:    "vehicle_peer_changed",
			Message: fmt.Sprintf("vehicle sysid %d pinned peer changed prior to transmit", sysid),
		}
	}
	if s.authEpoch[vkey] != startEpoch {
		latched := s.isPreemptLatchedLocked(vkey)
		if req.Engage {
			s.recordStoppedSessionLocked(vkey, session)
		}
		s.mu.Unlock()
		if latched {
			return TeleopResult{}, &ControlError{
				Status:  http.StatusConflict,
				Code:    "preemption_latched",
				Message: fmt.Sprintf("vehicle sysid %d teleop was preempted prior to transmit — explicit re-engage required", sysid),
			}
		}
		return TeleopResult{}, &ControlError{
			Status:  http.StatusConflict,
			Code:    "teleop_not_engaged",
			Message: fmt.Sprintf("vehicle sysid %d teleop lease was revoked prior to transmit", sysid),
		}
	}
	resolvedObsRev, useObsRev, obsErr := s.validateEngageObservationLocked(vkey, sysid, session, req, curTarget, curOK, now)
	if obsErr != nil {
		s.mu.Unlock()
		return TeleopResult{}, obsErr
	}
	if err := s.checkTeleopSessionLocked(vkey, sysid, session, req.Seq, req.Engage, now); err != nil {
		s.mu.Unlock()
		return TeleopResult{}, err
	}
	effectiveSession := session
	effectiveSeq := req.Seq
	if prev := s.leases[vkey]; prev != nil && !req.Engage {
		if effectiveSession == "" {
			effectiveSession = prev.session
		}
		if effectiveSeq == 0 {
			effectiveSeq = prev.lastSeq
		}
	}
	sendPeer := curTarget.PeerAddr
	sendSessionGen := curTarget.SessionGen
	sendEntityID := curTarget.EntityID
	s.mu.Unlock()

	if err := s.sender.SendFrame(mavcodec.Frame{
		Sequence:    s.nextSeq(),
		SystemID:    s.effectiveGCSSysID(),
		ComponentID: mavcodec.CompIDMissionPlanner,
		Message: mavcodec.SetPositionTargetLocalNED{
			TimeBootMs:      s.bootMillis(now),
			TargetSystem:    sysid,
			TargetComponent: mavcodec.CompIDAutopilot1,
			CoordinateFrame: coordFrame,
			TypeMask:        mavcodec.PositionTargetTypeMaskVelocityOnly,
			Vx:              vx32,
			Vy:              vy32,
			Vz:              vz32,
			YawRate:         yaw32,
		},
	}, sendPeer); err != nil {
		return TeleopResult{}, &ControlError{
			Status:  http.StatusServiceUnavailable,
			Code:    "transport_unavailable",
			Message: err.Error(),
		}
	}

	postSendTarget, postSendOK := s.lookupPinnedRequestTarget(vkey, sysid)
	s.mu.Lock()
	if sendSessionGen > 0 && s.isSessionGenRetiredLocked(vkey, sendSessionGen, postSendTarget, postSendOK) {
		s.mu.Unlock()
		return TeleopResult{
			VehicleID:   vkey,
			EntityID:    sendEntityID,
			Endpoint:    normalizeControlPeer(sendPeer).String(),
			SysID:       sysid,
			LeaseActive: false,
		}, nil
	}
	var leaseObsRev uint64
	var leaseObsMs int64
	var leaseEpoch uint64
	var leaseInc string
	if prev := s.leases[vkey]; prev != nil {
		if prev.session != "" && prev.session != effectiveSession {
			s.recordStoppedSessionLocked(vkey, prev.session)
		}
		if !req.Engage {
			leaseObsRev = prev.engagedObsRev
			leaseObsMs = prev.engagedObsMs
			leaseEpoch = prev.engagedEpoch
			leaseInc = prev.engagedIncarnation
		}
	}
	if req.Engage {
		if st := s.preemptState[vkey]; st != nil {
			st.latched = false
		}
		if useObsRev {
			if resolvedObsRev > s.minEngageObsRev[vkey] {
				s.minEngageObsRev[vkey] = resolvedObsRev
			}
			leaseObsRev = resolvedObsRev
		} else if req.ObservedMs > s.minEngageObsMs[vkey] {
			s.minEngageObsMs[vkey] = req.ObservedMs
		}
		leaseObsMs = req.ObservedMs
		leaseEpoch = req.AuthorityEpoch
		leaseInc = req.AuthorityIncarnation
	}
	s.leases[vkey] = &teleopLease{
		vkey:               vkey,
		sysid:              sysid,
		sessionGen:         sendSessionGen,
		peer:               sendPeer,
		coordFrame:         coordFrame,
		session:            effectiveSession,
		lastSeq:            effectiveSeq,
		engagedObsRev:      leaseObsRev,
		engagedObsMs:       leaseObsMs,
		engagedEpoch:       leaseEpoch,
		engagedIncarnation: leaseInc,
		expiresAt:          expiresAt,
	}
	if shouldSendGCSHB {
		s.lastGCSHB[vkey] = now
	}
	s.mu.Unlock()
	releaseEgress()

	s.signalLeaseWake()

	return TeleopResult{
		VehicleID:   vkey,
		EntityID:    sendEntityID,
		Endpoint:    normalizeControlPeer(sendPeer).String(),
		SysID:       sysid,
		LeaseActive: true,
		ExpiresMs:   expiresAt.UTC().UnixMilli(),
	}, nil
}

// SubmitCommand validates safety gates, persists a pending CommandEntity via lifecycle CAS,
// fences against concurrent preemption/peer revocation, and transmits a single non-retrying
// #76 COMMAND_LONG (`Confirmation = 0`) datagram.
func (s *Service) SubmitCommand(ctx context.Context, req CommandRequest) (CommandResult, error) {
	resolvedSysID, err := s.validateRequestIdentity(req.VehicleID, req.SysID)
	if err != nil {
		return CommandResult{}, err
	}
	req.SysID = resolvedSysID
	actionSlug := strings.ToLower(strings.TrimSpace(req.Action))
	req.Action = actionSlug
	spec, err := resolveActionSpec(req)
	if err != nil {
		return CommandResult{}, err
	}
	sitlOnly := isSITLOnlyCommandID(spec.msg.Command)

	s.ensureRecovered(ctx)

	vkey, sysid, initialTarget, ok, err := s.resolveNewRequestTarget(req.VehicleID, req.SysID, false)
	if err != nil {
		return CommandResult{}, err
	}
	req.SysID = sysid
	spec.msg.TargetSystem = sysid

	initialMonoNow := s.monoNowFn()
	if err := validateCommandTargetAt(sysid, actionSlug, sitlOnly, initialTarget, ok, initialMonoNow); err != nil {
		return CommandResult{}, err
	}

	now := s.nowFn()
	s.mu.Lock()
	if initialTarget.SessionGen > 0 {
		if s.isRetiredSessionLocked(vkey, initialTarget.SessionGen) {
			s.mu.Unlock()
			return CommandResult{}, &ControlError{
				Status:  http.StatusNotFound,
				Code:    "vehicle_not_admitted",
				Message: fmt.Sprintf("vehicle sysid %d session was evicted", sysid),
			}
		}
		s.observeSessionGenLocked(vkey, initialTarget.SessionGen)
	}
	s.syncObsIncarnationLocked(vkey, initialTarget.AuthorityIncarnation)
	lastHB, seenHB := s.lastGCSHB[vkey]
	shouldSendGCSHB := !seenHB || now.Before(lastHB) || !now.Before(lastHB.Add(s.gcsHeartbeatInterval))
	s.mu.Unlock()

	if shouldSendGCSHB {
		_ = s.sendGCSHeartbeat(initialTarget.PeerAddr)
	}

	now = s.nowFn()
	nowUTC := now.UTC()
	ackWait := s.commandAckTimeout
	if initialTarget.LinkTier == uxsvocab.LinkTierMeshSupervisory {
		ackWait = s.supervisoryAckTimeout
	}

	cmdSeq := s.cmdCounter.Add(1)
	instance := fmt.Sprintf("s%dt%sn%sc%d", sysid, strconv.FormatInt(nowUTC.UnixNano(), 36), s.bootNonce, cmdSeq)
	entityID, err := CommandEntityID(s.org, s.platform, instance)
	if err != nil {
		return CommandResult{}, err
	}

	s.mu.Lock()
	curTarget, curOK := s.lookupPinnedRequestTarget(vkey, sysid)
	if curOK && curTarget.SessionGen > 0 {
		if s.isRetiredSessionLocked(vkey, curTarget.SessionGen) {
			curOK = false
			curTarget = mavlink.ActuationTarget{}
		} else {
			s.observeSessionGenLocked(vkey, curTarget.SessionGen)
		}
	}
	if err := validateCommandTargetAt(sysid, actionSlug, sitlOnly, curTarget, curOK, s.monoNowFn()); err != nil {
		s.mu.Unlock()
		return CommandResult{}, err
	}
	s.syncObsIncarnationLocked(vkey, curTarget.AuthorityIncarnation)
	if normalizeControlPeer(curTarget.PeerAddr) != normalizeControlPeer(initialTarget.PeerAddr) ||
		(initialTarget.SessionGen > 0 && curTarget.SessionGen != initialTarget.SessionGen) {
		s.mu.Unlock()
		return CommandResult{}, &ControlError{
			Status:  http.StatusConflict,
			Code:    "vehicle_peer_changed",
			Message: fmt.Sprintf("vehicle sysid %d pinned peer changed prior to command registration", sysid),
		}
	}
	if spec.doSetMode {
		domain, domainOK := parseVehicleDomain(curTarget.Domain)
		if !domainOK {
			s.mu.Unlock()
			return CommandResult{}, &ControlError{
				Status:  http.StatusConflict,
				Code:    "unknown_vehicle_domain",
				Message: fmt.Sprintf("vehicle sysid %d has unknown domain %q for DO_SET_MODE", sysid, curTarget.Domain),
			}
		}
		param2, encodeErr := encodeDoSetModeParam2(mavcodec.CustomMode{
			Domain:        domain,
			CompanionMode: spec.targetMode,
		})
		if encodeErr != nil {
			s.mu.Unlock()
			return CommandResult{}, encodeErr
		}
		spec.msg.Param2 = param2
	}
	normPeer := normalizeControlPeer(curTarget.PeerAddr)

	for existingID, existing := range s.inFlight {
		if existing.sysid != sysid || existing.cmdID != spec.msg.Command {
			continue
		}
		if existing.targetDisplaced || (existing.vkey != "" && vkey != "" && existing.vkey != vkey) ||
			(existing.issuedPeer.IsValid() && existing.issuedPeer != normPeer) {
			continue
		}
		if existing.dispatch == dispatchReserved || existing.phase == PhasePending {
			// Emergency Disarm and MissionPause MUST remain available even if another command sharing
			// this MAV_CMD (e.g., SITL Arm/fault on 31010 or MissionContinue on 193) is reserved or pending.
			if canSupersedeInFlight(actionSlug, existing.action) {
				if existing.dispatch == dispatchReserved {
					existing.abortedNote = "superseded_before_send"
					existing.abortedDetail = "Superseded prior to UDP command transmit"
					delete(s.inFlight, existingID)
				}
				continue
			}
			s.mu.Unlock()
			return CommandResult{}, &ControlError{
				Status:  http.StatusConflict,
				Code:    "command_in_flight",
				Message: fmt.Sprintf("command %d is already pending on vehicle sysid %d", spec.msg.Command, sysid),
			}
		}
	}

	startEpoch := s.authEpoch[vkey]
	pinnedPeer := curTarget.PeerAddr
	targetEntityID := curTarget.EntityID
	if targetEntityID == "" && normPeer.IsValid() {
		if eid, eidErr := uxsvocab.VehicleEntityIDForEndpoint(s.org, s.platform, normPeer, sysid); eidErr == nil {
			targetEntityID = eid
		}
	}
	inflight := &inFlightCommand{
		entityID:          entityID,
		vkey:              vkey,
		sessionGen:        curTarget.SessionGen,
		orderSeq:          cmdSeq,
		sysid:             sysid,
		cmdID:             spec.msg.Command,
		action:            actionSlug,
		issuedPeer:        normPeer,
		issuedTargetID:    targetEntityID,
		issuedDomain:      curTarget.Domain,
		issuedIncarnation: curTarget.AuthorityIncarnation,
		issuedLinkTier:    curTarget.LinkTier,
		sitlOnly:          sitlOnly,
		dispatch:          dispatchReserved,
		phase:             PhasePending,
		ackResult:         UnacknowledgedResult,
		detail:            "Awaiting COMMAND_ACK",
	}
	s.inFlight[entityID] = inflight
	s.mu.Unlock()

	entity := &CommandEntity{
		ID:         entityID,
		PhaseState: PhasePending,
		Target:     targetEntityID,
		SysID:      int(sysid),
		CmdID:      int(spec.msg.Command),
		Action:     actionSlug,
		Peer:       normPeer.String(),
		Domain:     curTarget.Domain,
		LinkTier:   curTarget.LinkTier,
		AckResult:  UnacknowledgedResult,
		Displaced:  DisplacedIntact,
		Detail:     "Awaiting COMMAND_ACK",
		IssuedMs:   nowUTC.UnixMilli(),
		UpdatedMs:  nowUTC.UnixMilli(),
	}
	if err := s.store.Create(ctx, entity); err != nil {
		s.mu.Lock()
		delete(s.inFlight, entityID)
		delete(s.pendingWrites, entityID)
		s.mu.Unlock()
		return CommandResult{}, fmt.Errorf("control: create command entity: %w", err)
	}

	// Per-vehicle serialized egress: verify no preemption, link loss, authority revocation,
	// or peer re-pinning occurred while Create was committing, transmit #76 while holding
	// the per-session egress gate, and start ACK eligibility + timeout strictly at dispatch.
	releaseEgress := s.acquireEgressGate(vkey)
	defer releaseEgress()

	postCreateMs := s.nowFn().UTC().UnixMilli()
	sendTarget, sendOK := s.lookupPinnedRequestTarget(vkey, sysid)
	s.mu.Lock()
	curMeta := s.persistedAckMeta[entityID]
	curMeta.sysid = sysid
	curMeta.issuedMs = entity.IssuedMs
	if curMeta.displaced == 0 {
		curMeta.displaced = DisplacedIntact
	}
	s.persistedAckMeta[entityID] = curMeta
	sendMonoNow := s.monoNowFn()
	if initialTarget.SessionGen > 0 && s.isSessionGenRetiredLocked(vkey, initialTarget.SessionGen, sendTarget, sendOK) {
		sendOK = false
		sendTarget = mavlink.ActuationTarget{}
	} else if sendOK && sendTarget.SessionGen > 0 {
		if s.isSessionGenRetiredLocked(vkey, sendTarget.SessionGen, sendTarget, sendOK) {
			sendOK = false
			sendTarget = mavlink.ActuationTarget{}
		} else {
			s.observeSessionGenLocked(vkey, sendTarget.SessionGen)
		}
	}
	targetErr := validateCommandTargetAt(sysid, actionSlug, sitlOnly, sendTarget, sendOK, sendMonoNow)
	if sendOK {
		s.syncObsIncarnationLocked(vkey, sendTarget.AuthorityIncarnation)
	}
	sendTargetEntityID := sendTarget.EntityID
	if sendTargetEntityID == "" && sendTarget.PeerAddr.IsValid() {
		if eid, eidErr := uxsvocab.VehicleEntityIDForEndpoint(s.org, s.platform, normalizeControlPeer(sendTarget.PeerAddr), sysid); eidErr == nil {
			sendTargetEntityID = eid
		}
	}
	peerChanged := targetErr == nil && (normalizeControlPeer(sendTarget.PeerAddr) != normPeer ||
		(initialTarget.SessionGen > 0 && sendTarget.SessionGen != initialTarget.SessionGen) ||
		(entity.Target != "" && sendTargetEntityID != "" && sendTargetEntityID != entity.Target) ||
		(entity.Domain != "" && sendTarget.Domain != entity.Domain))
	p4EligibleDisarm := actionSlug == ActionDisarm && targetErr == nil && inflight.abortedNote == ""
	epochRevoked := !isSITLFaultAction(actionSlug) && !p4EligibleDisarm && s.authEpoch[vkey] != startEpoch &&
		(s.isPreemptLatchedLocked(vkey) || inflight.abortedNote != "")

	if inflight.abortedNote == "" && targetErr == nil && !peerChanged && !epochRevoked {
		for _, other := range s.inFlight {
			if other.entityID == entityID || other.sysid != sysid || other.cmdID != spec.msg.Command {
				continue
			}
			if other.targetDisplaced || (other.vkey != "" && vkey != "" && other.vkey != vkey) ||
				(other.issuedPeer.IsValid() && other.issuedPeer != normPeer) {
				continue
			}
			if other.dispatch != dispatchReserved && other.phase == PhasePending && !canSupersedeInFlight(actionSlug, other.action) {
				targetErr = &ControlError{
					Status:  http.StatusConflict,
					Code:    "command_in_flight",
					Message: fmt.Sprintf("command %d is already pending on vehicle sysid %d", spec.msg.Command, sysid),
				}
				break
			}
		}
	}

	if inflight.abortedNote != "" || epochRevoked || targetErr != nil || peerChanged {
		delete(s.inFlight, entityID)
		abortPhase := PhasePreempted
		abortNote := "preempted_before_send"
		abortDetail := "Preempted prior to UDP command transmit"
		if inflight.abortedNote != "" {
			abortNote = inflight.abortedNote
			abortDetail = inflight.abortedDetail
		}
		retErr := targetErr
		if retErr == nil {
			if peerChanged {
				abortNote = "peer_changed_before_send"
				abortDetail = "Pinned vehicle peer changed prior to UDP command transmit"
				retErr = &ControlError{
					Status:  http.StatusConflict,
					Code:    "vehicle_peer_changed",
					Message: fmt.Sprintf("vehicle sysid %d pinned peer changed prior to transmit", sysid),
				}
			} else if inflight.abortedNote == "link_lost" {
				retErr = &ControlError{
					Status:  http.StatusConflict,
					Code:    "vehicle_link_lost",
					Message: fmt.Sprintf("vehicle sysid %d link is silent (LINK LOST)", sysid),
				}
			} else {
				retErr = &ControlError{
					Status:  http.StatusConflict,
					Code:    "authority_preempted",
					Message: "actuator authority was preempted prior to UDP command transmit",
				}
			}
		} else {
			var ce *ControlError
			if errors.As(retErr, &ce) {
				switch ce.Code {
				case "sitl_only_action", "command_in_flight":
					abortNote = ce.Code + "_before_send"
					abortDetail = ce.Message
				case "vehicle_link_lost":
					abortNote = "link_lost_before_send"
					abortDetail = "Preempted by vehicle link loss prior to transmit"
				}
			}
		}
		s.enqueueWriteLocked(pendingCommandWrite{
			entityID:  entityID,
			sysid:     sysid,
			issuedMs:  entity.IssuedMs,
			phase:     abortPhase,
			note:      abortNote,
			source:    lifecycle.TransitionSourceComponent,
			ackResult: UnsentAckResult,
			detail:    abortDetail,
			updatedMs: postCreateMs,
		})
		s.mu.Unlock()
		releaseEgress()
		s.flushPendingWrites(ctx)
		s.signalPersistWake()
		return CommandResult{}, retErr
	}
	if spec.msg.Command == mavcodec.MAVCmdUser1 && actionSlug != ActionSITLCrossCurrent {
		drift := s.sitlDrift[vkey]
		spec.msg.Param3 = drift[0]
		spec.msg.Param4 = drift[1]
	}
	inflight.issuedPeer = normPeer
	inflight.issuedTargetID = sendTargetEntityID
	inflight.issuedDomain = sendTarget.Domain
	inflight.issuedIncarnation = sendTarget.AuthorityIncarnation
	inflight.issuedLinkTier = sendTarget.LinkTier
	inflight.issuedFromTracker = sendTarget.LinkEpoch > 0 && sendTarget.PacketOrder > 0
	inflight.issuedLinkEpoch = sendTarget.LinkEpoch
	inflight.issuedPacketOrder = sendTarget.PacketOrder
	inflight.issuedSeqGapCount = sendTarget.SeqGapCount
	inflight.issuedSigningActive = sendTarget.SigningActive
	inflight.sessionGen = sendTarget.SessionGen
	inflight.dispatch = dispatchSending
	s.mu.Unlock()

	if err := s.sender.SendFrame(mavcodec.Frame{
		Sequence:    s.nextSeq(),
		SystemID:    s.effectiveGCSSysID(),
		ComponentID: mavcodec.CompIDMissionPlanner,
		Message:     spec.msg,
	}, pinnedPeer); err != nil {
		s.mu.Lock()
		earlyAcks := inflight.earlyAcks
		inflight.earlyAcks = nil
		delete(s.inFlight, entityID)
		s.enqueueWriteLocked(pendingCommandWrite{
			entityID:  entityID,
			sysid:     sysid,
			issuedMs:  entity.IssuedMs,
			phase:     PhasePreempted,
			note:      "udp_send_failed",
			source:    lifecycle.TransitionSourceComponent,
			ackResult: UnsentAckResult,
			detail:    "UDP command transmit failed",
			updatedMs: s.nowFn().UTC().UnixMilli(),
		})
		s.mu.Unlock()
		releaseEgress()
		s.flushPendingWrites(ctx)
		s.signalPersistWake()
		for _, ea := range earlyAcks {
			s.processDedupedCommandAck(vkey, sysid, ea.peer, ea.seq, ea.hasSeq, ea.uncertain, ea.meta, ea.ack, ea.observedAt)
		}
		return CommandResult{}, &ControlError{
			Status:  http.StatusServiceUnavailable,
			Code:    "transport_unavailable",
			Message: err.Error(),
		}
	}

	dispatchNow := s.nowFn().UTC()
	hasSupersededWrite := false
	s.mu.Lock()
	if actionSlug == ActionSITLCrossCurrent && !s.isRetiredSessionLocked(vkey, sendTarget.SessionGen) {
		if sendTarget.AuthorityIncarnation == "" || s.lastObsIncarnation[vkey] == "" || s.lastObsIncarnation[vkey] == sendTarget.AuthorityIncarnation {
			if spec.msg.Param3 == 0 && spec.msg.Param4 == 0 {
				delete(s.sitlDrift, vkey)
			} else {
				s.sitlDrift[vkey] = [2]float32{spec.msg.Param3, spec.msg.Param4}
			}
		}
	}
	key := cmdKey{sysid: sysid, cmdID: spec.msg.Command, peer: normPeer}
	legacyKey := cmdKey{sysid: sysid, cmdID: spec.msg.Command}
	supersededWrapHeld := false
	if s.observeOpenContinuityForKeyLocked(vkey, sysid, sendTarget) {
		hasSupersededWrite = true
	}
	for otherID, other := range s.inFlight {
		if otherID == entityID || other.sysid != sysid || other.dispatch != dispatchSent {
			continue
		}
		if (other.vkey != "" && vkey != "" && other.vkey != vkey) ||
			(other.issuedPeer.IsValid() && normPeer.IsValid() && other.issuedPeer != normPeer) {
			continue
		}
		_ = observeCommandTargetContinuity(other, sendTarget, true)
		if s.persistDisplacedCommandLocked(other) {
			hasSupersededWrite = true
			delete(s.openContinuity, otherID)
		}
		if other.cmdID != spec.msg.Command {
			s.detachDisplacedCommitUnknownLocked(other)
			continue
		}
		otherKey := other.poolKey()
		if otherKey != key {
			s.detachDisplacedCommitUnknownLocked(other)
			continue
		}
		delete(s.inFlight, otherID)
		wasWrapHeld := other.wrapReceiptHeld
		if wasWrapHeld {
			other.wrapReceiptHeld = false
			s.wrapAckCredit[otherKey]++
			s.wrapCreditIDs[otherKey] = appendBoundedIDs(s.wrapCreditIDs[otherKey], other.entityID)
			supersededWrapHeld = true
		}
		if !other.ackAccounted {
			s.unackedDetachedIDs[otherKey] = appendBoundedIDs(s.unackedDetachedIDs[otherKey], other.entityID)
		} else {
			s.ambiguousSlotIDs[otherKey] = appendBoundedIDs(s.ambiguousSlotIDs[otherKey], other.entityID)
		}
		if other.phase == PhasePending {
			supersedeNote := "superseded_by_emergency_disarm"
			if actionSlug == ActionMissionPause {
				supersedeNote = "superseded_by_mission_pause"
			}
			other.phase = PhaseCommitUnknown
			other.ackResult = UnacknowledgedResult
			other.detail = CommitUnknownDetail
			s.enqueueWriteLocked(pendingCommandWrite{
				entityID:     other.entityID,
				sysid:        other.sysid,
				displaced:    other.targetDisplaced,
				phase:        PhaseCommitUnknown,
				note:         supersedeNote,
				source:       lifecycle.TransitionSourceComponent,
				ackResult:    UnacknowledgedResult,
				ackAccounted: boolToInt(other.ackAccounted),
				ackPoolMask:  poolMaskForCmd(s.seenAckResultMask[otherKey], other.ackAccounted, wasWrapHeld),
				detail:       CommitUnknownDetail,
				updatedMs:    dispatchNow.UnixMilli(),
			})
			hasSupersededWrite = true
		}
	}
	priorUnacked := s.unackedCount[key] > 0 || s.wrapAckCredit[key] > 0 || supersededWrapHeld ||
		s.unackedCount[legacyKey] > 0 || s.wrapAckCredit[legacyKey] > 0
	s.unackedCount[key]++
	s.dispatchedInBoot[key] = true
	tainted := s.surplusAckTainted[key] || s.surplusAckTainted[legacyKey]
	inflight.dispatch = dispatchSent
	inflight.ackAmbiguous = !s.recovered.Load() || priorUnacked || tainted
	inflight.ackDeadline = dispatchNow.Add(ackWait)
	if normPeer.IsValid() {
		s.openContinuity[entityID] = inflight
	}
	earlyAcks := inflight.earlyAcks
	inflight.earlyAcks = nil
	if shouldSendGCSHB && !s.isRetiredSessionLocked(vkey, sendTarget.SessionGen) {
		s.lastGCSHB[vkey] = dispatchNow
	}
	s.mu.Unlock()
	releaseEgress()

	if hasSupersededWrite {
		s.flushPendingWrites(ctx)
		s.signalPersistWake()
	}
	for _, ea := range earlyAcks {
		s.processDedupedCommandAck(vkey, sysid, ea.peer, ea.seq, ea.hasSeq, ea.uncertain, ea.meta, ea.ack, ea.observedAt)
	}
	s.signalLeaseWake()

	resPhase := PhasePending
	resAckResult := UnacknowledgedResult
	resDetail := entity.Detail
	if len(earlyAcks) > 0 {
		s.mu.Lock()
		resPhase = inflight.phase
		resAckResult = inflight.ackResult
		resDetail = inflight.detail
		s.mu.Unlock()
	}

	return CommandResult{
		CommandID: entityID,
		VehicleID: vkey,
		EntityID:  sendTargetEntityID,
		Endpoint:  normPeer.String(),
		SysID:     sysid,
		CmdID:     spec.msg.Command,
		Action:    actionSlug,
		Phase:     resPhase,
		AckResult: resAckResult,
		Detail:    resDetail,
		IssuedMs:  entity.IssuedMs,
	}, nil
}

func (s *Service) snapshotPreResetAckHistoryLocked(vkey string, sysid uint8, peer netip.AddrPort) {
	for k, mask := range s.seenAckResultMask {
		if k.sysid == sysid && (!peer.IsValid() || !k.peer.IsValid() || k.peer == peer) && mask != 0 {
			s.preResetAckResultMask[k] |= mask
		}
	}
	for k := range s.seenAckResultMaskBySeq {
		if k.sysid == sysid && (!peer.IsValid() || !k.peer.IsValid() || k.peer == peer) {
			delete(s.seenAckResultMaskBySeq, k)
		}
	}
	if vkey != "" {
		delete(s.seenAckFrames, vkey)
		delete(s.directAckSeq, vkey)
		delete(s.lastSeenTrackerAckOrder, vkey)
		delete(s.lastSeenTrackerAckSeq, vkey)
	}
}

// OnCommandAck correlates a sequence-less inbound #77 COMMAND_ACK against any dispatched
// discrete command for an unambiguous single-session (sysid, ack.Command).
func (s *Service) OnCommandAck(sysid uint8, ack mavcodec.CommandAck, observedAt time.Time) {
	s.handleCommandAck("", netip.AddrPort{}, sysid, 0, false, ack, observedAt)
}

// OnCommandAckFrame correlates an inbound #77 COMMAND_ACK carrying its MAVLink v2 frame sequence
// for an unambiguous single-session sysid.
func (s *Service) OnCommandAckFrame(sysid, seq uint8, ack mavcodec.CommandAck, observedAt time.Time) {
	s.handleCommandAck("", netip.AddrPort{}, sysid, seq, true, ack, observedAt)
}

// OnKeyCommandAck correlates a sequence-less inbound #77 COMMAND_ACK carrying its canonical
// vehicle key and verified peer endpoint (`#114`).
func (s *Service) OnKeyCommandAck(vkey string, peer netip.AddrPort, sysid uint8, ack mavcodec.CommandAck, observedAt time.Time) {
	s.handleCommandAck(vkey, peer, sysid, 0, false, ack, observedAt)
}

// OnKeyCommandAckFrame correlates an inbound #77 COMMAND_ACK carrying its canonical vehicle key,
// verified peer endpoint, and MAVLink v2 frame sequence (`#114`).
func (s *Service) OnKeyCommandAckFrame(vkey string, peer netip.AddrPort, sysid, seq uint8, ack mavcodec.CommandAck, observedAt time.Time) {
	s.handleCommandAck(vkey, peer, sysid, seq, true, ack, observedAt)
}

func (s *Service) handleCommandAck(vkey string, peer netip.AddrPort, sysid, seq uint8, hasSeq bool, ack mavcodec.CommandAck, observedAt time.Time) {
	if ack.Result == mavcodec.MAVResultInProgress {
		return
	}
	s.ensureRecovered(context.Background())
	if observedAt.IsZero() {
		observedAt = s.nowFn()
	}
	obsUTC := observedAt.UTC()

	ackPeer := normalizeControlPeer(peer)
	vkey = strings.TrimSpace(vkey)
	if vkey == "" && ackPeer.IsValid() && isValidVehicleSysID(sysid) {
		if vk, err := uxsvocab.FormatVehicleKey(ackPeer, sysid); err == nil {
			vkey = vk
		}
	}

	var (
		target   mavlink.ActuationTarget
		targetOK bool
	)
	if vkey != "" {
		target, targetOK = s.lookupTargetForVehicleKey(vkey, sysid)
	} else if ks, isKeyed := s.targets.(KeyedTargetSource); isKeyed {
		matches := ks.ActuationTargetsForSysID(sysid)
		if len(matches) > 1 {
			return
		}
		if len(matches) == 1 {
			target = matches[0]
			targetOK = true
			vkey = canonicalVehicleKey(sysid, target.PeerAddr, target)
		}
	} else {
		target, targetOK = s.targets.ActuationTarget(sysid)
		if targetOK {
			vkey = canonicalVehicleKey(sysid, target.PeerAddr, target)
		}
	}
	if !ackPeer.IsValid() && targetOK && target.PeerAddr.IsValid() {
		ackPeer = normalizeControlPeer(target.PeerAddr)
	}
	if vkey == "" {
		vkey = canonicalVehicleKey(sysid, ackPeer, target)
	}

	var (
		ackOrderUncertain bool
		receiptMeta       ackReceiptMeta
	)
	s.mu.Lock()
	if targetOK && target.SessionGen > 0 {
		if s.isRetiredSessionLocked(vkey, target.SessionGen) {
			s.mu.Unlock()
			return
		}
		s.observeSessionGenLocked(vkey, target.SessionGen)
	}
	if targetOK {
		prevInc := s.lastAckIncarnation[vkey]
		prevLinkEpoch := s.lastAckLinkEpoch[vkey]
		prevAckPeer := s.lastAckPeer[vkey]
		if (prevInc != "" && target.AuthorityIncarnation != "" && prevInc != target.AuthorityIncarnation) ||
			(prevLinkEpoch != 0 && target.LinkEpoch != 0 && prevLinkEpoch != target.LinkEpoch) ||
			(prevAckPeer.IsValid() && ackPeer.IsValid() && prevAckPeer != ackPeer) {
			s.snapshotPreResetAckHistoryLocked(vkey, sysid, ackPeer)
		}
		if target.AuthorityIncarnation != "" {
			s.lastAckIncarnation[vkey] = target.AuthorityIncarnation
		}
		if target.LinkEpoch != 0 {
			s.lastAckLinkEpoch[vkey] = target.LinkEpoch
		}
		if ackPeer.IsValid() {
			s.lastAckPeer[vkey] = ackPeer
		}
	}
	if hasSeq {
		slots := s.seenAckFrames[vkey]
		if slots == nil {
			slots = &[256]serviceAckSlot{}
			s.seenAckFrames[vkey] = slots
		}
		fromTracker := targetOK &&
			target.LastAckSeq > 0 &&
			target.LastAckSeq != s.lastSeenTrackerAckSeq[vkey]
		if fromTracker {
			candidateOrder := target.LastAckOrder
			ackOrderUncertain = target.LastAckUncertain
			prev := slots[seq]
			if !ackOrderUncertain && prev.active && prev.ack == ack &&
				(candidateOrder <= prev.streamOrder || candidateOrder-prev.streamOrder < 256) {
				s.mu.Unlock()
				return
			}
			s.lastSeenTrackerAckSeq[vkey] = target.LastAckSeq
			s.lastSeenTrackerAckOrder[vkey] = target.LastAckOrder
			if !ackOrderUncertain {
				slots[seq] = serviceAckSlot{
					active:      true,
					ack:         ack,
					streamOrder: candidateOrder,
				}
			}
			receiptMeta = ackReceiptMeta{
				fromTracker:   true,
				linkEpoch:     target.LinkEpoch,
				packetOrder:   target.PacketOrder,
				ackOrder:      candidateOrder,
				seqGapCount:   target.SeqGapCount,
				signingActive: target.SigningActive,
			}
		} else {
			var baseOrder uint64
			if targetOK && target.PacketOrder > 0 {
				baseOrder = target.PacketOrder
			}
			nextDirect := s.directAckSeq[vkey]
			candOrder, recordSlot, isDup, uncertain := nextDirect.evaluate(seq, ack, baseOrder, slots)
			if isDup {
				s.mu.Unlock()
				return
			}
			ackOrderUncertain = uncertain
			s.directAckSeq[vkey] = nextDirect
			if recordSlot {
				slots[seq] = serviceAckSlot{
					active:      true,
					ack:         ack,
					streamOrder: candOrder,
				}
			}
		}
	}
	s.mu.Unlock()

	s.processDedupedCommandAck(vkey, sysid, ackPeer, seq, hasSeq, ackOrderUncertain, receiptMeta, ack, obsUTC)
}

func canClearSoleWrappedAck(
	cmd *inFlightCommand,
	ackPeer netip.AddrPort,
	ackOrderUncertain bool,
	meta ackReceiptMeta,
) bool {
	if cmd == nil || !cmd.issuedFromTracker || !meta.fromTracker {
		return false
	}
	if cmd.issuedLinkEpoch == 0 || meta.linkEpoch != cmd.issuedLinkEpoch {
		return false
	}
	if meta.signingActive && cmd.issuedSigningActive {
		return true
	}
	// shortcut: unsigned loopback #77 wrap attribution relies on direct OS loopback non-duplicating <256-packet delivery while bbnav sitl@c3227154 lacks --mavlink-signing-key-file, upgrade when #170 lands
	return !meta.signingActive &&
		!cmd.issuedSigningActive &&
		ackPeer.IsValid() &&
		ackPeer.Addr().IsLoopback() &&
		!ackOrderUncertain &&
		cmd.issuedPacketOrder > 0 &&
		meta.ackOrder > cmd.issuedPacketOrder &&
		meta.packetOrder == meta.ackOrder &&
		meta.seqGapCount == cmd.issuedSeqGapCount
}

func isEligibleP4EmergencyDisarm(
	cmd *inFlightCommand,
	ev mavlink.TransitionEvent,
	target mavlink.ActuationTarget,
	targetOK bool,
) bool {
	if cmd == nil || cmd.action != ActionDisarm || cmd.targetDisplaced {
		return false
	}
	if ev.Kind == mavlink.EventKindLinkLost || ev.Authority != uxsvocab.AuthorityMCUFailsafe {
		return false
	}
	if ev.LinkTier != "" && ev.LinkTier != uxsvocab.LinkTierSITLLocal {
		return false
	}
	if targetOK {
		return !target.LinkLost && isApplicableCommandLinkTier(cmd, target)
	}
	return ev.LinkTier == uxsvocab.LinkTierSITLLocal
}

func (s *Service) processDedupedCommandAck(vkey string, sysid uint8, ackPeer netip.AddrPort, seq uint8, hasSeq, ackOrderUncertain bool, receiptMeta ackReceiptMeta, ack mavcodec.CommandAck, obsUTC time.Time) {
	updatedMs := obsUTC.UnixMilli()

	s.mu.Lock()
	var (
		target   mavlink.ActuationTarget
		targetOK bool
	)
	if vkey != "" {
		if _, _, err := uxsvocab.ParseEndpointVehicleKey(vkey); err == nil {
			target, targetOK = s.lookupTargetForVehicleKey(vkey, sysid)
		} else {
			target, targetOK = s.targets.ActuationTarget(sysid)
		}
	} else {
		target, targetOK = s.targets.ActuationTarget(sysid)
	}
	if targetOK && target.SessionGen > 0 && s.isRetiredSessionLocked(vkey, target.SessionGen) {
		s.mu.Unlock()
		return
	}
	if !ackPeer.IsValid() && targetOK && target.PeerAddr.IsValid() {
		ackPeer = normalizeControlPeer(target.PeerAddr)
	}
	key := cmdKey{sysid: sysid, cmdID: ack.Command, peer: ackPeer}
	legacyKey := cmdKey{sysid: sysid, cmdID: ack.Command}
	hasLegacyPool := ackPeer.IsValid()

	for _, cmd := range s.inFlight {
		if cmd.dispatch == dispatchSending && cmd.sysid == sysid && cmd.cmdID == ack.Command &&
			(vkey == "" || cmd.vkey == "" || cmd.vkey == vkey) &&
			(!ackPeer.IsValid() || cmd.issuedPeer == ackPeer) {
			cmd.earlyAcks = append(cmd.earlyAcks, earlyCommandAck{
				peer:       ackPeer,
				seq:        seq,
				hasSeq:     hasSeq,
				uncertain:  ackOrderUncertain,
				meta:       receiptMeta,
				ack:        ack,
				observedAt: obsUTC,
			})
			s.mu.Unlock()
			return
		}
	}

	if targetOK && target.PeerAddr.IsValid() {
		normTargetPeer := normalizeControlPeer(target.PeerAddr)
		for _, cmd := range s.inFlight {
			if cmd.dispatch != dispatchSent || cmd.sysid != sysid {
				continue
			}
			if (vkey != "" && cmd.vkey != "" && cmd.vkey != vkey) ||
				(cmd.issuedPeer.IsValid() && normTargetPeer.IsValid() && cmd.issuedPeer != normTargetPeer) {
				continue
			}
			_ = observeCommandTargetContinuity(cmd, target, true)
			_ = s.persistDisplacedCommandLocked(cmd)
			if cmd.cmdID != ack.Command {
				s.detachDisplacedCommitUnknownLocked(cmd)
			}
		}
		for id, cmd := range s.openContinuity {
			if cmd.sysid != sysid {
				continue
			}
			if (vkey != "" && cmd.vkey != "" && cmd.vkey != vkey) ||
				(cmd.issuedPeer.IsValid() && normTargetPeer.IsValid() && cmd.issuedPeer != normTargetPeer) {
				continue
			}
			if commandTransitions.IsTerminal(cmd.phase) || s.persistedAckMeta[id].terminal {
				delete(s.openContinuity, id)
				continue
			}
			if _, inFlight := s.inFlight[id]; inFlight {
				if cmd.targetDisplaced {
					delete(s.openContinuity, id)
				}
				continue
			}
			_ = observeCommandTargetContinuity(cmd, target, true)
			if cmd.targetDisplaced {
				_ = s.persistDisplacedCommandLocked(cmd)
				delete(s.openContinuity, id)
			}
		}
	}

	var matches []*inFlightCommand
	for _, cmd := range s.inFlight {
		if cmd.dispatch != dispatchSent || cmd.sysid != sysid || cmd.cmdID != ack.Command {
			continue
		}
		if cmd.phase != PhasePending && cmd.phase != PhaseCommitUnknown {
			continue
		}
		if cmd.targetDisplaced {
			s.detachDisplacedCommitUnknownLocked(cmd)
			continue
		}
		if vkey != "" && cmd.vkey != "" && cmd.vkey != vkey {
			continue
		}
		if ackPeer.IsValid() && cmd.issuedPeer.IsValid() && cmd.issuedPeer != ackPeer {
			continue
		}
		if ackPeer.IsValid() && !cmd.issuedPeer.IsValid() {
			continue
		}
		matches = append(matches, cmd)
	}
	if len(matches) > 1 {
		slices.SortFunc(matches, func(a, b *inFlightCommand) int {
			return cmp.Compare(a.orderSeq, b.orderSeq)
		})
	}

	combinedSeenMask := s.seenAckResultMask[key]
	combinedPreResetMask := s.preResetAckResultMask[key]
	legacyUnacked := s.unackedCount[legacyKey]
	legacyWrapCredit := s.wrapAckCredit[legacyKey]
	legacyTainted := s.surplusAckTainted[legacyKey]
	if hasLegacyPool {
		combinedSeenMask |= s.seenAckResultMask[legacyKey]
		combinedPreResetMask |= s.preResetAckResultMask[legacyKey]
	}

	seenSameResultBefore := ack.Result < 64 && (combinedSeenMask&(uint64(1)<<ack.Result)) != 0
	seenBeforeSeqReset := ack.Result < 64 && (combinedPreResetMask&(uint64(1)<<ack.Result)) != 0
	seqMasks := s.seenAckResultMaskBySeq[key]
	seenSameSeqResultBefore := hasSeq && seqMasks != nil && ack.Result < 64 && (seqMasks[seq]&(uint64(1)<<ack.Result)) != 0
	couldBeAccountedDuplicate := seenBeforeSeqReset ||
		ackOrderUncertain ||
		(hasSeq && seenSameSeqResultBefore) ||
		(!hasSeq && seenSameResultBefore)
	if ack.Result < 64 {
		bit := uint64(1) << ack.Result
		s.seenAckResultMask[key] |= bit
		combinedSeenMask |= bit
		if hasSeq {
			if seqMasks == nil {
				seqMasks = &[256]uint64{}
				s.seenAckResultMaskBySeq[key] = seqMasks
			}
			seqMasks[seq] |= bit
		}
	}
	poolMask := poolMaskInt(combinedSeenMask)

	slotPoolMask := func(pool cmdKey, accID string) int {
		if slices.Contains(s.wrapCreditIDs[pool], accID) {
			return poolMask | ackPoolWrapHeldBit
		}
		if inflightCmd, ok := s.inFlight[accID]; ok && inflightCmd.wrapReceiptHeld {
			return poolMask | ackPoolWrapHeldBit
		}
		return poolMask
	}
	settledWrapMask := poolMask | ackPoolWrapHeldBit | ackPoolWrapSettledBit

	var priorUnacked, peerWrapCredit int
	if ackPeer.IsValid() {
		priorUnacked = s.unackedCount[key]
		peerWrapCredit = s.wrapAckCredit[key]
	}
	hasLegacyUncertainty := legacyUnacked > 0 || legacyWrapCredit > 0 || legacyTainted
	if len(matches) == 0 {
		if s.recovered.Load() && ackPeer.IsValid() {
			if s.unackedCount[key] > 0 {
				s.unackedCount[key]--
				if couldBeAccountedDuplicate {
					s.wrapAckCredit[key]++
				}
				if ids := s.unackedDetachedIDs[key]; len(ids) > 0 {
					detachedID := ids[0]
					s.unackedDetachedIDs[key] = ids[1:]
					if couldBeAccountedDuplicate {
						s.wrapCreditIDs[key] = appendBoundedIDs(s.wrapCreditIDs[key], detachedID)
					}
					s.ambiguousSlotIDs[key] = appendBoundedIDs(s.ambiguousSlotIDs[key], detachedID)
				}
			} else if s.wrapAckCredit[key] > 0 {
				if !couldBeAccountedDuplicate {
					s.wrapAckCredit[key]--
					if ids := s.wrapCreditIDs[key]; len(ids) > 0 {
						creditID := ids[0]
						s.wrapCreditIDs[key] = ids[1:]
						_ = s.enqueueConsumedAckLocked(creditID, 1, settledWrapMask)
					}
				}
			} else {
				s.surplusAckTainted[key] = true
			}
			for _, accID := range s.ambiguousSlotIDs[key] {
				_ = s.enqueueConsumedAckLocked(accID, 1, slotPoolMask(key, accID))
			}
		} else if s.recovered.Load() {
			s.surplusAckTainted[legacyKey] = true
		}
		hasWrites := len(s.pendingWrites) > 0
		s.mu.Unlock()
		if hasWrites {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			s.flushPendingWrites(ctx)
			s.signalPersistWake()
		}
		return
	}

	anyTargetDisplaced := false
	for _, cmd := range matches {
		if targetOK && !canReconcileCommandOnTarget(cmd, target, true) {
			anyTargetDisplaced = true
		} else if cmd.targetDisplaced {
			anyTargetDisplaced = true
		}
	}
	wrapAmbiguous := len(matches) == 1 && hasSeq && (ackOrderUncertain || seenSameSeqResultBefore)

	holdingWrapReceipt := len(matches) == 1 && matches[0].wrapReceiptHeld
	nonWrapAmbiguous := !s.recovered.Load() ||
		!ackPeer.IsValid() ||
		anyTargetDisplaced ||
		priorUnacked > 1 ||
		peerWrapCredit > 0 ||
		hasLegacyUncertainty ||
		len(matches) > 1 ||
		matches[0].ackAmbiguous ||
		s.surplusAckTainted[key] ||
		seenBeforeSeqReset ||
		(!hasSeq && seenSameResultBefore)
	if !nonWrapAmbiguous && wrapAmbiguous && priorUnacked == 1 && !holdingWrapReceipt && !matches[0].ackAccounted &&
		canClearSoleWrappedAck(matches[0], ackPeer, ackOrderUncertain, receiptMeta) {
		wrapAmbiguous = false
	}
	ambiguous := nonWrapAmbiguous || wrapAmbiguous

	if ambiguous {
		wroteAny := false
		markAllAmbiguous := nonWrapAmbiguous
		if anyTargetDisplaced || !ackPeer.IsValid() {
			markAllAmbiguous = true
		} else if s.recovered.Load() && peerWrapCredit > 0 && !holdingWrapReceipt {
			if !couldBeAccountedDuplicate {
				s.wrapAckCredit[key]--
				if ids := s.wrapCreditIDs[key]; len(ids) > 0 {
					creditID := ids[0]
					s.wrapCreditIDs[key] = ids[1:]
					if s.enqueueConsumedAckLocked(creditID, 1, settledWrapMask) {
						wroteAny = true
					}
				}
			}
			markAllAmbiguous = true
		} else if s.recovered.Load() && priorUnacked > 0 {
			if !couldBeAccountedDuplicate {
				s.unackedCount[key]--
				if ids := s.unackedDetachedIDs[key]; len(ids) > 0 {
					detachedID := ids[0]
					s.unackedDetachedIDs[key] = ids[1:]
					s.ambiguousSlotIDs[key] = appendBoundedIDs(s.ambiguousSlotIDs[key], detachedID)
				} else {
					for _, cmd := range matches {
						if !cmd.ackAccounted {
							cmd.ackAccounted = true
							s.ambiguousSlotIDs[key] = appendBoundedIDs(s.ambiguousSlotIDs[key], cmd.entityID)
							break
						}
					}
				}
			} else if ids := s.unackedDetachedIDs[key]; len(ids) > 0 {
				s.unackedCount[key]--
				s.wrapAckCredit[key]++
				detachedID := ids[0]
				s.unackedDetachedIDs[key] = ids[1:]
				s.wrapCreditIDs[key] = appendBoundedIDs(s.wrapCreditIDs[key], detachedID)
				s.ambiguousSlotIDs[key] = appendBoundedIDs(s.ambiguousSlotIDs[key], detachedID)
				markAllAmbiguous = true
			} else if !hasLegacyUncertainty && priorUnacked == 1 && len(matches) == 1 && !holdingWrapReceipt && !matches[0].ackAccounted {
				s.unackedCount[key] = 0
				matches[0].ackAccounted = true
				matches[0].wrapReceiptHeld = true
				s.ambiguousSlotIDs[key] = appendBoundedIDs(s.ambiguousSlotIDs[key], matches[0].entityID)
			} else {
				markAllAmbiguous = true
			}
		} else if s.recovered.Load() && priorUnacked == 0 {
			if holdingWrapReceipt {
				if !couldBeAccountedDuplicate {
					matches[0].wrapReceiptHeld = false
					if s.enqueueConsumedAckLocked(matches[0].entityID, 1, settledWrapMask) {
						wroteAny = true
					}
				}
				markAllAmbiguous = true
			} else {
				s.surplusAckTainted[key] = true
				markAllAmbiguous = true
			}
		}
		for _, cmd := range matches {
			if markAllAmbiguous {
				cmd.ackAmbiguous = true
			}
			_ = observeCommandTargetContinuity(cmd, target, targetOK)
			if cmd.targetDisplaced {
				_ = s.persistDisplacedCommandLocked(cmd)
				delete(s.openContinuity, cmd.entityID)
			}
			if cmd.phase == PhasePending {
				cmd.phase = PhaseCommitUnknown
				cmd.ackResult = UnacknowledgedResult
				cmd.detail = CommitUnknownDetail
				cmdMask := poolMaskForCmd(combinedSeenMask, cmd.ackAccounted, cmd.wrapReceiptHeld)
				s.enqueueWriteLocked(pendingCommandWrite{
					entityID:     cmd.entityID,
					sysid:        cmd.sysid,
					displaced:    cmd.targetDisplaced,
					phase:        PhaseCommitUnknown,
					note:         "command_ack_ambiguous",
					source:       lifecycle.TransitionSourceComponent,
					ackResult:    UnacknowledgedResult,
					ackAccounted: boolToInt(cmd.ackAccounted),
					ackPoolMask:  cmdMask,
					detail:       CommitUnknownDetail,
					updatedMs:    updatedMs,
				})
				wroteAny = true
			}
			s.detachDisplacedCommitUnknownLocked(cmd)
		}
		if s.recovered.Load() && ackPeer.IsValid() {
			for _, accID := range s.ambiguousSlotIDs[key] {
				if s.enqueueConsumedAckLocked(accID, 1, slotPoolMask(key, accID)) {
					wroteAny = true
				}
			}
		}
		hasWrites := wroteAny || len(s.pendingWrites) > 0
		s.mu.Unlock()
		if hasWrites {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			s.flushPendingWrites(ctx)
			s.signalPersistWake()
		}
		return
	}

	matched := matches[0]
	s.unackedCount[key] = 0
	wasWrapHeld := matched.wrapReceiptHeld
	matched.wrapReceiptHeld = false
	matched.ackAccounted = true
	finalPoolMask := poolMask
	if wasWrapHeld {
		finalPoolMask = settledWrapMask
		s.ambiguousSlotIDs[key] = slices.DeleteFunc(s.ambiguousSlotIDs[key], func(id string) bool {
			return id == matched.entityID
		})
	}
	nextPhase := PhaseRejected
	note := "command_ack_rejected"
	detail := formatAckResultDetail(ack.Result)
	if ack.Result == mavcodec.MAVResultAccepted {
		nextPhase = PhaseConfirmed
		note = "command_ack_accepted"
	}
	matched.phase = nextPhase
	matched.ackResult = int(ack.Result)
	matched.detail = detail
	delete(s.inFlight, matched.entityID)
	delete(s.openContinuity, matched.entityID)
	s.enqueueWriteLocked(pendingCommandWrite{
		entityID:     matched.entityID,
		sysid:        matched.sysid,
		displaced:    matched.targetDisplaced,
		phase:        nextPhase,
		note:         note,
		source:       lifecycle.TransitionSourceComponent,
		ackResult:    int(ack.Result),
		ackAccounted: 1,
		ackPoolMask:  finalPoolMask,
		detail:       detail,
		updatedMs:    updatedMs,
	})
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	s.flushPendingWrites(ctx)
	s.signalPersistWake()
}

func (s *Service) resolveTransitionEventKey(ev mavlink.TransitionEvent) (string, bool) {
	if vk := strings.TrimSpace(ev.VehicleKey); vk != "" {
		return vk, true
	}
	if ep := parseEntityPeer(ev.Endpoint); ep.IsValid() && isValidVehicleSysID(ev.SysID) {
		if vk, err := uxsvocab.FormatVehicleKey(ep, ev.SysID); err == nil {
			return vk, true
		}
	}
	if eid := strings.TrimSpace(ev.EntityID); eid != "" {
		if parsed, err := uxsvocab.ParseVehicleEntityID(eid); err == nil && parsed.HasEndpoint {
			return parsed.Key, true
		}
	}
	if !isValidVehicleSysID(ev.SysID) {
		return "", false
	}
	if ks, isKeyed := s.targets.(KeyedTargetSource); isKeyed {
		matches := ks.ActuationTargetsForSysID(ev.SysID)
		if len(matches) > 1 {
			return "", false
		}
		if len(matches) == 1 {
			return canonicalVehicleKey(ev.SysID, matches[0].PeerAddr, matches[0]), true
		}
	} else if tgt, ok := s.targets.ActuationTarget(ev.SysID); ok {
		return canonicalVehicleKey(ev.SysID, tgt.PeerAddr, tgt), true
	}
	s.mu.Lock()
	vk, ok := s.singleKeyForSysIDLocked(ev.SysID)
	s.mu.Unlock()
	if ok {
		return vk, true
	}
	return strconv.Itoa(int(ev.SysID)), true
}

// OnTransitionEvent reacts synchronously to Lane 3 authority, LinkTier, and link-loss edges,
// revoking #84 velocity leases, latching preemption, preempting open discrete commands,
// and recording target-continuity displacement (`pr58-control-simplification D2`).
func (s *Service) OnTransitionEvent(ev mavlink.TransitionEvent) {
	vkey, okKey := s.resolveTransitionEventKey(ev)
	if !okKey {
		return
	}
	isPreempt := ev.Kind == mavlink.EventKindLinkLost ||
		ev.Authority == uxsvocab.AuthorityDirectCRSFOverride ||
		ev.Authority == uxsvocab.AuthorityMCUFailsafe

	updatedMs := ev.Timestamp
	if updatedMs <= 0 {
		updatedMs = s.nowFn().UTC().UnixMilli()
	}

	isHeartbeatEvidence := ev.MsgID == mavcodec.MsgIDHeartbeat &&
		(ev.Kind == mavlink.EventKindHeartbeatEdge || ev.Kind == mavlink.EventKindLinkRestored)

	var releaseEgress func()
	if isValidVehicleSysID(ev.SysID) {
		releaseEgress = s.acquireEgressGate(vkey)
	}
	var (
		targetForObs   mavlink.ActuationTarget
		targetForObsOK bool
	)
	if _, _, err := uxsvocab.ParseEndpointVehicleKey(vkey); err == nil {
		targetForObs, targetForObsOK = s.lookupTargetForVehicleKey(vkey, ev.SysID)
	} else {
		targetForObs, targetForObsOK = s.targets.ActuationTarget(ev.SysID)
	}
	s.mu.Lock()
	wroteAny := false
	evGen := ev.SessionGen
	if evGen == 0 && targetForObsOK {
		evGen = targetForObs.SessionGen
	}
	if evGen > 0 {
		if s.isSessionGenRetiredLocked(vkey, evGen, targetForObs, targetForObsOK) {
			s.mu.Unlock()
			if releaseEgress != nil {
				releaseEgress()
			}
			return
		}
		s.observeSessionGenLocked(vkey, evGen)
	}
	normObsPeer := normalizeControlPeer(targetForObs.PeerAddr)
	if !normObsPeer.IsValid() && ev.Endpoint != "" {
		normObsPeer = parseEntityPeer(ev.Endpoint)
	}

	obsInc := ev.AuthorityIncarnation
	if obsInc == "" && targetForObsOK {
		obsInc = targetForObs.AuthorityIncarnation
	}
	s.syncObsIncarnationLocked(vkey, obsInc)
	hasResolver := s.hasObservationResolver()
	evObsRev := ev.ObservationRev
	if evObsRev == 0 && targetForObsOK && targetForObs.ObservationRev > 0 {
		evObsRev = targetForObs.ObservationRev
	}
	useObsRev := hasResolver && evObsRev > 0
	if targetForObsOK {
		if s.observeOpenContinuityForKeyLocked(vkey, ev.SysID, targetForObs) {
			wroteAny = true
		}
		for _, cmd := range s.inFlight {
			if cmd.sysid != ev.SysID || cmd.dispatch != dispatchSent {
				continue
			}
			if (vkey != "" && cmd.vkey != "" && cmd.vkey != vkey) ||
				(normObsPeer.IsValid() && cmd.issuedPeer.IsValid() && cmd.issuedPeer != normObsPeer) {
				continue
			}
			_ = observeCommandTargetContinuity(cmd, targetForObs, true)
			if s.persistDisplacedCommandLocked(cmd) {
				wroteAny = true
				delete(s.openContinuity, cmd.entityID)
			}
			s.detachDisplacedCommitUnknownLocked(cmd)
		}
	}

	if ev.Kind == mavlink.EventKindLinkLost || ev.Kind == mavlink.EventKindLinkRestored {
		prevAckPeer := s.lastAckPeer[vkey]
		alreadySnapshotted := ev.Kind == mavlink.EventKindLinkRestored && targetForObsOK &&
			targetForObs.LinkEpoch != 0 && s.lastAckLinkEpoch[vkey] == targetForObs.LinkEpoch &&
			(!prevAckPeer.IsValid() || !normObsPeer.IsValid() || prevAckPeer == normObsPeer)
		if !alreadySnapshotted {
			s.snapshotPreResetAckHistoryLocked(vkey, ev.SysID, normObsPeer)
		}
		if targetForObsOK {
			if targetForObs.AuthorityIncarnation != "" {
				s.lastAckIncarnation[vkey] = targetForObs.AuthorityIncarnation
			}
			if targetForObs.LinkEpoch != 0 {
				s.lastAckLinkEpoch[vkey] = targetForObs.LinkEpoch
			}
			if normObsPeer.IsValid() {
				s.lastAckPeer[vkey] = normObsPeer
			}
		}
	}
	if isPreempt {
		if op := s.activeMissions[vkey]; op != nil {
			if ev.Kind == mavlink.EventKindLinkLost {
				op.abort(&ControlError{
					Status:  http.StatusConflict,
					Code:    "vehicle_link_lost",
					Message: fmt.Sprintf("vehicle sysid %d link is silent (LINK LOST)", ev.SysID),
				})
			} else {
				op.abort(&ControlError{
					Status:  http.StatusConflict,
					Code:    "authority_preempted",
					Message: fmt.Sprintf("mission transfer preempted by %s", ev.Authority),
				})
			}
		}
		s.authEpoch[vkey]++
		if prev, had := s.leases[vkey]; had {
			s.recordStoppedSessionLocked(vkey, prev.session)
			delete(s.leases, vkey)
		}
		st := s.preemptState[vkey]
		if st == nil {
			st = &preemptRecoveryState{}
			s.preemptState[vkey] = st
		}
		preemptMs := updatedMs
		if !useObsRev && st.preemptedAtMs > preemptMs {
			preemptMs = st.preemptedAtMs
		}
		st.latched = true
		st.preemptedAtMs = preemptMs
		if ev.AuthorityEpoch > st.preemptEpoch {
			st.preemptEpoch = ev.AuthorityEpoch
		}
		if targetForObsOK && targetForObs.AuthorityEpoch > st.preemptEpoch {
			st.preemptEpoch = targetForObs.AuthorityEpoch
		}
		if useObsRev {
			if evObsRev > st.preemptObsRev {
				st.preemptObsRev = evObsRev
			}
			if evObsRev > s.minEngageObsRev[vkey] {
				s.minEngageObsRev[vkey] = evObsRev
			}
		} else if preemptMs > s.minEngageObsMs[vkey] {
			s.minEngageObsMs[vkey] = preemptMs
		}
		st.recoveryReady = false
		st.recoveryObservedMs = 0
		st.recoveryObsRev = 0
		st.recoveryEpoch = 0
		st.recoveryIncarnation = ""

		preemptNote := "authority_preempted"
		preemptDetail := fmt.Sprintf("Preempted by %s", ev.Authority)
		if ev.Kind == mavlink.EventKindLinkLost {
			preemptNote = "link_lost"
			preemptDetail = "Preempted by vehicle link loss"
		}
		for id, cmd := range s.inFlight {
			if cmd.sysid != ev.SysID || isSITLFaultAction(cmd.action) || cmd.targetDisplaced {
				continue
			}
			if vkey != "" && cmd.vkey != "" && cmd.vkey != vkey {
				continue
			}
			if normObsPeer.IsValid() && cmd.issuedPeer.IsValid() && cmd.issuedPeer != normObsPeer {
				continue
			}
			if isEligibleP4EmergencyDisarm(cmd, ev, targetForObs, targetForObsOK) {
				continue
			}
			delete(s.inFlight, id)
			delete(s.openContinuity, id)
			if cmd.dispatch == dispatchReserved {
				cmd.abortedNote = preemptNote
				cmd.abortedDetail = preemptDetail
				continue
			}
			key := cmd.poolKey()
			wasWrapHeld := cmd.wrapReceiptHeld
			if wasWrapHeld {
				cmd.wrapReceiptHeld = false
				s.wrapAckCredit[key]++
				s.wrapCreditIDs[key] = appendBoundedIDs(s.wrapCreditIDs[key], cmd.entityID)
			}
			if cmd.dispatch == dispatchSent && !cmd.ackAccounted {
				s.unackedDetachedIDs[key] = appendBoundedIDs(s.unackedDetachedIDs[key], cmd.entityID)
			} else if cmd.dispatch == dispatchSent && cmd.ackAccounted {
				s.ambiguousSlotIDs[key] = appendBoundedIDs(s.ambiguousSlotIDs[key], cmd.entityID)
			}
			cmd.phase = PhasePreempted
			cmd.detail = preemptDetail
			s.enqueueWriteLocked(pendingCommandWrite{
				entityID:     cmd.entityID,
				sysid:        cmd.sysid,
				displaced:    cmd.targetDisplaced,
				phase:        PhasePreempted,
				note:         preemptNote,
				source:       lifecycle.TransitionSourceComponent,
				ackResult:    UnacknowledgedResult,
				ackAccounted: boolToInt(cmd.ackAccounted),
				ackPoolMask:  poolMaskForCmd(s.seenAckResultMask[key], cmd.ackAccounted, wasWrapHeld),
				detail:       preemptDetail,
				updatedMs:    updatedMs,
			})
			wroteAny = true
		}
	} else {
		if ev.LinkTier == uxsvocab.LinkTierMeshSupervisory {
			if op := s.activeMissions[vkey]; op != nil {
				op.abort(&ControlError{
					Status:  http.StatusForbidden,
					Code:    "supervisory_link_tier",
					Message: "0xB1 mission transfers are prohibited on mesh-supervisory links",
				})
			}
		}
		st := s.preemptState[vkey]
		if ev.LinkTier == uxsvocab.LinkTierMeshSupervisory ||
			!ev.Armed ||
			ev.Authority != uxsvocab.AuthorityCompanionTeleop {
			if prev, had := s.leases[vkey]; had {
				s.authEpoch[vkey]++
				s.recordStoppedSessionLocked(vkey, prev.session)
				delete(s.leases, vkey)
			}
			if useObsRev && evObsRev > s.minEngageObsRev[vkey] {
				s.minEngageObsRev[vkey] = evObsRev
			}
			if st != nil {
				st.recoveryReady = false
				st.recoveryObservedMs = 0
				st.recoveryObsRev = 0
				st.recoveryEpoch = 0
				st.recoveryIncarnation = ""
			}
		} else if st != nil && isHeartbeatEvidence &&
			(!targetForObsOK || (!targetForObs.CurrentLinkHbUnconfirmed && !targetForObs.TeleopUncertain)) {
			if !st.recoveryReady {
				recMs := updatedMs
				recEpoch := ev.AuthorityEpoch
				recInc := ev.AuthorityIncarnation
				if targetForObsOK {
					if hbMs := targetForObs.HeartbeatObservedUnixNs / int64(time.Millisecond); !useObsRev && hbMs > recMs {
						recMs = hbMs
					} else if useObsRev && targetForObs.HeartbeatObservedUnixNs > 0 {
						recMs = targetForObs.HeartbeatObservedUnixNs / int64(time.Millisecond)
					}
					if recEpoch == 0 && targetForObs.AuthorityEpoch > 0 {
						recEpoch = targetForObs.AuthorityEpoch
					}
					if recInc == "" && targetForObs.AuthorityIncarnation != "" {
						recInc = targetForObs.AuthorityIncarnation
					}
				}
				if !useObsRev && recMs <= st.preemptedAtMs {
					recMs = st.preemptedAtMs + 1
				}
				st.recoveryReady = true
				st.recoveryObservedMs = recMs
				st.recoveryEpoch = recEpoch
				st.recoveryIncarnation = recInc
				if useObsRev {
					st.recoveryObsRev = evObsRev
					if evObsRev > s.minEngageObsRev[vkey] {
						s.minEngageObsRev[vkey] = evObsRev
					}
				} else if recMs > s.minEngageObsMs[vkey] {
					s.minEngageObsMs[vkey] = recMs
				}
			} else if ev.AuthorityIncarnation != "" && st.recoveryIncarnation != ev.AuthorityIncarnation {
				st.recoveryIncarnation = ev.AuthorityIncarnation
				st.recoveryEpoch = ev.AuthorityEpoch
				if useObsRev {
					st.recoveryObsRev = evObsRev
				}
			}
		}
	}
	s.mu.Unlock()
	if releaseEgress != nil {
		releaseEgress()
	}

	if wroteAny {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		s.flushPendingWrites(ctx)
		s.signalPersistWake()
	}
}

type expiredLeaseTarget struct {
	vkey       string
	sessionGen uint64
}

type gcsHeartbeatTarget struct {
	vkey       string
	sysid      uint8
	sessionGen uint64
	peer       netip.AddrPort
}

func (s *Service) expireVehicleLease(vkey string, expectedGen uint64, now time.Time) {
	releaseEgress := s.acquireEgressGate(vkey)
	defer releaseEgress()

	var expPeer netip.AddrPort
	var expFrame uint8
	var expSysID uint8
	var expGen uint64
	var shouldZero bool
	var (
		liveTarget mavlink.ActuationTarget
		liveOK     bool
	)
	if _, _, err := uxsvocab.ParseEndpointVehicleKey(vkey); err == nil {
		var lookupSysID uint8
		if parsed, parseErr := uxsvocab.ParseVehicleKey(vkey); parseErr == nil {
			lookupSysID = parsed.SysID
		}
		liveTarget, liveOK = s.lookupTargetForVehicleKey(vkey, lookupSysID)
	}
	s.mu.Lock()
	if expectedGen > 0 && s.isSessionGenRetiredLocked(vkey, expectedGen, liveTarget, liveOK) {
		s.mu.Unlock()
		return
	}
	if lease, ok := s.leases[vkey]; ok && !now.Before(lease.expiresAt) &&
		(expectedGen == 0 || lease.sessionGen == expectedGen) {
		expPeer = lease.peer
		expFrame = lease.coordFrame
		expSysID = lease.sysid
		expGen = lease.sessionGen
		s.recordStoppedSessionLocked(vkey, lease.session)
		delete(s.leases, vkey)
		s.authEpoch[vkey]++
		shouldZero = true
	}
	s.mu.Unlock()

	if shouldZero {
		target := liveTarget
		ok := liveOK
		if _, _, err := uxsvocab.ParseEndpointVehicleKey(vkey); err != nil {
			target, ok = s.targets.ActuationTarget(expSysID)
		}
		if ok &&
			(expGen == 0 || target.SessionGen == 0 || target.SessionGen == expGen) &&
			(expectedGen == 0 || target.SessionGen == 0 || target.SessionGen == expectedGen) &&
			!target.LinkLost && target.PeerAddr.IsValid() &&
			target.PeerAddr == expPeer &&
			target.LinkTier != uxsvocab.LinkTierMeshSupervisory &&
			target.Authority == uxsvocab.AuthorityCompanionTeleop &&
			target.TeleopUncertainReason != "authority_preempted" &&
			target.TeleopUncertainReason != "supervisory_link_only" {
			_ = s.sendZeroVelocity(expSysID, expFrame, target.PeerAddr, now)
		}
	}
}

// advanceRealtime evaluates < 250ms #84 lease deadman expiry and 1 Hz outbound GCS #0 HEARTBEAT
// liveness without touching RecoverableCommandStore persistence. When async is true (background
// real-time scheduler), per-vehicle egress is isolated so a blocked writer on one vehicle cannot
// starve another vehicle's deadman deadline.
func (s *Service) advanceRealtime(now time.Time, async bool) {
	var expiredLeases []expiredLeaseTarget
	activeKeys := make(map[string]uint8)

	s.mu.Lock()
	for vkey, lease := range s.leases {
		if !now.Before(lease.expiresAt) {
			if !async || !s.expiringKeys[vkey] {
				if async {
					s.expiringKeys[vkey] = true
				}
				expiredLeases = append(expiredLeases, expiredLeaseTarget{
					vkey:       vkey,
					sessionGen: lease.sessionGen,
				})
			}
			continue
		}
		activeKeys[vkey] = lease.sysid
	}
	for _, cmd := range s.inFlight {
		if cmd.dispatch == dispatchSent && cmd.phase == PhasePending && now.Before(cmd.ackDeadline) {
			ck := cmd.vkey
			if ck == "" {
				ck = commandVehicleKey(cmd.sysid, cmd.issuedPeer, cmd.issuedTargetID)
			}
			if ck == "" {
				ck = strconv.Itoa(int(cmd.sysid))
			}
			activeKeys[ck] = cmd.sysid
		}
	}
	for vkey, op := range s.activeMissions {
		if op != nil {
			activeKeys[vkey] = op.sysid
		}
	}

	var gcsTargets []gcsHeartbeatTarget
	for vkey, sysid := range activeKeys {
		if async && s.gcsSendingKeys[vkey] {
			continue
		}
		lastHB, seen := s.lastGCSHB[vkey]
		if !seen || now.Before(lastHB) || !now.Before(lastHB.Add(s.gcsHeartbeatInterval)) {
			var (
				target mavlink.ActuationTarget
				ok     bool
			)
			if _, _, err := uxsvocab.ParseEndpointVehicleKey(vkey); err == nil {
				target, ok = s.lookupTargetForVehicleKey(vkey, sysid)
			} else {
				target, ok = s.targets.ActuationTarget(sysid)
			}
			if ok && !target.LinkLost && target.PeerAddr.IsValid() &&
				(target.SessionGen == 0 || !s.isRetiredSessionLocked(vkey, target.SessionGen)) {
				s.lastGCSHB[vkey] = now
				if async {
					s.gcsSendingKeys[vkey] = true
				}
				gcsTargets = append(gcsTargets, gcsHeartbeatTarget{
					vkey:       vkey,
					sysid:      sysid,
					sessionGen: target.SessionGen,
					peer:       target.PeerAddr,
				})
			}
		}
	}
	for vkey := range s.lastGCSHB {
		if _, active := activeKeys[vkey]; !active {
			delete(s.lastGCSHB, vkey)
		}
	}
	s.mu.Unlock()

	if !async {
		for _, el := range expiredLeases {
			s.expireVehicleLease(el.vkey, el.sessionGen, now)
		}
		for _, gt := range gcsTargets {
			_ = s.sendGCSHeartbeat(gt.peer)
		}
		return
	}

	for _, el := range expiredLeases {
		s.leaseWG.Add(1)
		go func(item expiredLeaseTarget, expNow time.Time) {
			defer s.leaseWG.Done()
			defer func() {
				s.mu.Lock()
				delete(s.expiringKeys, item.vkey)
				s.mu.Unlock()
				s.signalLeaseWake()
			}()
			checkNow := s.nowFn()
			if expNow.After(checkNow) {
				checkNow = expNow
			}
			s.expireVehicleLease(item.vkey, item.sessionGen, checkNow)
		}(el, now)
	}

	for _, gt := range gcsTargets {
		s.leaseWG.Add(1)
		go func(item gcsHeartbeatTarget) {
			defer s.leaseWG.Done()
			defer func() {
				s.mu.Lock()
				delete(s.gcsSendingKeys, item.vkey)
				s.mu.Unlock()
			}()
			if item.sessionGen > 0 {
				s.mu.Lock()
				retired := s.isRetiredSessionLocked(item.vkey, item.sessionGen)
				s.mu.Unlock()
				if retired {
					return
				}
			}
			_ = s.sendGCSHeartbeat(item.peer)
		}(gt)
	}
}

func (s *Service) advanceCommands(ctx context.Context, now time.Time) {
	if ctx == nil {
		ctx = context.Background()
	}
	s.ensureRecovered(ctx)

	updatedMs := now.UTC().UnixMilli()

	s.mu.Lock()
	for _, cmd := range s.inFlight {
		if cmd.dispatch != dispatchSent {
			continue
		}
		key := cmd.poolKey()
		if cmd.phase == PhasePending && now.Before(cmd.ackDeadline) {
			if target, ok := s.lookupCommandTarget(cmd); ok {
				_ = observeCommandTargetContinuity(cmd, target, true)
				if s.persistDisplacedCommandLocked(cmd) {
					delete(s.openContinuity, cmd.entityID)
				}
			}
			continue
		}
		if cmd.phase == PhasePending && !now.Before(cmd.ackDeadline) {
			cmd.phase = PhaseCommitUnknown
			cmd.detail = CommitUnknownDetail
			if target, ok := s.lookupCommandTarget(cmd); ok {
				_ = observeCommandTargetContinuity(cmd, target, true)
			}
			if cmd.targetDisplaced {
				delete(s.openContinuity, cmd.entityID)
			}
			s.enqueueWriteLocked(pendingCommandWrite{
				entityID:     cmd.entityID,
				sysid:        cmd.sysid,
				displaced:    cmd.targetDisplaced,
				phase:        PhaseCommitUnknown,
				note:         "command_ack_timeout",
				source:       lifecycle.TransitionSourceComponent,
				ackResult:    UnacknowledgedResult,
				ackAccounted: boolToInt(cmd.ackAccounted),
				ackPoolMask:  poolMaskForCmd(s.seenAckResultMask[key], cmd.ackAccounted, cmd.wrapReceiptHeld),
				detail:       CommitUnknownDetail,
				updatedMs:    updatedMs,
			})
			s.detachDisplacedCommitUnknownLocked(cmd)
			continue
		}
		if cmd.phase == PhaseCommitUnknown {
			if target, ok := s.lookupCommandTarget(cmd); ok {
				_ = observeCommandTargetContinuity(cmd, target, true)
				if cmd.targetDisplaced {
					_ = s.persistDisplacedCommandLocked(cmd)
					delete(s.openContinuity, cmd.entityID)
				}
				s.detachDisplacedCommitUnknownLocked(cmd)
			}
		}
	}

	type continuityTargetKey struct {
		vkey  string
		sysid uint8
	}
	seenContinuity := make(map[continuityTargetKey]bool)
	for _, cmd := range s.openContinuity {
		ck := cmd.vkey
		if ck == "" {
			ck = commandVehicleKey(cmd.sysid, cmd.issuedPeer, cmd.issuedTargetID)
		}
		ctk := continuityTargetKey{vkey: ck, sysid: cmd.sysid}
		if seenContinuity[ctk] {
			continue
		}
		seenContinuity[ctk] = true
		var (
			target mavlink.ActuationTarget
			ok     bool
		)
		if ck != "" {
			target, ok = s.lookupTargetForVehicleKey(ck, cmd.sysid)
		} else {
			target, ok = s.lookupAnyTargetForSysID(cmd.sysid)
		}
		if ok {
			_ = s.observeOpenContinuityForKeyLocked(ck, cmd.sysid, target)
		}
	}
	hasPendingWrites := len(s.pendingWrites) > 0
	s.mu.Unlock()

	if hasPendingWrites {
		s.flushPendingWrites(ctx)
	}
}

// Advance evaluates #84 lease expiry (< 250ms deadman), 1 Hz outbound GCS #0 HEARTBEAT liveness,
// non-retrying #76 -> commit_unknown timeouts, target-continuity displacement, and retained store writes.
func (s *Service) Advance(ctx context.Context, now time.Time) {
	s.advanceRealtime(now, false)
	s.advanceCommands(ctx, now)
}

func (s *Service) sendZeroVelocity(sysid, coordFrame uint8, peer netip.AddrPort, now time.Time) error {
	return s.sender.SendFrame(mavcodec.Frame{
		Sequence:    s.nextSeq(),
		SystemID:    s.effectiveGCSSysID(),
		ComponentID: mavcodec.CompIDMissionPlanner,
		Message: mavcodec.SetPositionTargetLocalNED{
			TimeBootMs:      s.bootMillis(now),
			TargetSystem:    sysid,
			TargetComponent: mavcodec.CompIDAutopilot1,
			CoordinateFrame: coordFrame,
			TypeMask:        mavcodec.PositionTargetTypeMaskVelocityOnly,
			Vx:              0,
			Vy:              0,
			Vz:              0,
			YawRate:         0,
		},
	}, peer)
}

func (s *Service) sendGCSHeartbeat(peer netip.AddrPort) error {
	return s.sender.SendFrame(mavcodec.Frame{
		Sequence:    s.nextSeq(),
		SystemID:    s.effectiveGCSSysID(),
		ComponentID: mavcodec.CompIDMissionPlanner,
		Message: mavcodec.Heartbeat{
			CustomMode:     0,
			Type:           mavcodec.MAVTypeGCS,
			Autopilot:      mavcodec.AutopilotGeneric,
			BaseMode:       0,
			SystemStatus:   mavcodec.MAVStateActive,
			MAVLinkVersion: mavcodec.MAVLinkVersionV2,
		},
	}, peer)
}

func (s *Service) bootMillis(now time.Time) uint32 {
	ms := now.Sub(s.bootTime).Milliseconds()
	if ms < 0 {
		return 0
	}
	return uint32(ms)
}

func normalizeControlPeer(peer netip.AddrPort) netip.AddrPort {
	if !peer.IsValid() {
		return netip.AddrPort{}
	}
	return netip.AddrPortFrom(peer.Addr().Unmap(), peer.Port())
}

func parseEntityPeer(raw string) netip.AddrPort {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return netip.AddrPort{}
	}
	parsed, err := netip.ParseAddrPort(trimmed)
	if err != nil || !parsed.IsValid() {
		return netip.AddrPort{}
	}
	return normalizeControlPeer(parsed)
}

func isApplicableCommandLinkTier(cmd *inFlightCommand, target mavlink.ActuationTarget) bool {
	if cmd == nil || !uxsvocab.IsValidLinkTier(target.LinkTier) {
		return false
	}
	if cmd.sitlOnly {
		if target.LinkTier != uxsvocab.LinkTierSITLLocal || target.CurrentLinkHbUnconfirmed {
			return false
		}
		if (target.UncertainLinkTier != "" && target.UncertainLinkTier != uxsvocab.LinkTierSITLLocal) ||
			(target.TeleopUncertain &&
				(target.TeleopUncertainReason == "supervisory_link_only" ||
					target.TeleopUncertainReason == "supervisory_link_tier")) {
			return false
		}
	}
	return true
}

func targetsMatchContinuity(issuedTargetID, liveEntityID string, sameVerifiedPeer bool) bool {
	if issuedTargetID == "" || liveEntityID == "" || issuedTargetID == liveEntityID {
		return true
	}
	issuedID, err1 := uxsvocab.ParseVehicleEntityID(issuedTargetID)
	liveID, err2 := uxsvocab.ParseVehicleEntityID(liveEntityID)
	if err1 != nil || err2 != nil {
		return false
	}
	if issuedID.Org != liveID.Org || issuedID.Platform != liveID.Platform || issuedID.SysID != liveID.SysID {
		return false
	}
	if sameVerifiedPeer && (!issuedID.HasEndpoint || !liveID.HasEndpoint) {
		return true
	}
	return false
}

func observeCommandTargetContinuity(cmd *inFlightCommand, target mavlink.ActuationTarget, ok bool) bool {
	if cmd == nil || !ok || !target.PeerAddr.IsValid() {
		return false
	}
	curPeer := normalizeControlPeer(target.PeerAddr)
	if !cmd.issuedPeer.IsValid() {
		cmd.targetDisplaced = true
		return false
	}
	samePeer := curPeer == cmd.issuedPeer
	if !samePeer {
		cmd.targetDisplaced = true
	}
	if !targetsMatchContinuity(cmd.issuedTargetID, target.EntityID, samePeer) {
		cmd.targetDisplaced = true
	}
	if cmd.issuedDomain != "" && target.Domain != "" && target.Domain != cmd.issuedDomain {
		cmd.targetDisplaced = true
	} else if !cmd.fromRecovery && cmd.issuedDomain == "" && target.Domain != "" {
		cmd.issuedDomain = target.Domain
	}
	if cmd.issuedIncarnation != "" && target.AuthorityIncarnation != "" && target.AuthorityIncarnation != cmd.issuedIncarnation {
		cmd.targetDisplaced = true
	}
	if cmd.sitlOnly && cmd.fromRecovery &&
		cmd.issuedLinkTier != "" && cmd.issuedLinkTier != uxsvocab.LinkTierSITLLocal {
		cmd.targetDisplaced = true
	}
	if cmd.sitlOnly && !target.LinkLost && !target.CurrentLinkHbUnconfirmed &&
		target.LinkTier != "" && target.LinkTier != uxsvocab.LinkTierSITLLocal {
		cmd.targetDisplaced = true
	}
	if !cmd.targetDisplaced && cmd.issuedIncarnation == "" && target.AuthorityIncarnation != "" {
		cmd.issuedIncarnation = target.AuthorityIncarnation
	}
	return !cmd.targetDisplaced
}

func canReconcileCommandOnTarget(cmd *inFlightCommand, target mavlink.ActuationTarget, ok bool) bool {
	if !observeCommandTargetContinuity(cmd, target, ok) {
		return false
	}
	return isApplicableCommandLinkTier(cmd, target)
}

func formatAckResultDetail(result uint8) string {
	switch result {
	case mavcodec.MAVResultAccepted:
		return "Accepted by vehicle"
	case mavcodec.MAVResultTemporarilyRejected:
		return "Temporarily rejected by vehicle"
	case mavcodec.MAVResultDenied:
		return "Denied by vehicle"
	case mavcodec.MAVResultUnsupported:
		return "Unsupported command"
	case mavcodec.MAVResultFailed:
		return "Execution failed on vehicle"
	case mavcodec.MAVResultCancelled:
		return "Cancelled by vehicle"
	default:
		return "Rejected by vehicle (result=" + strconv.Itoa(int(result)) + ")"
	}
}
