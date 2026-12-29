package mocksitl_test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boxbotix/bbops/internal/control"
	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/boxbotix/bbops/internal/mavlink"
	"github.com/boxbotix/bbops/internal/mocksitl"
	"github.com/c360studio/semengine/pkg/lifecycle"
)

type memCommandStore struct {
	mu       sync.Mutex
	entities map[string]control.CommandEntity
}

func newMemCommandStore() *memCommandStore {
	return &memCommandStore{entities: make(map[string]control.CommandEntity)}
}

func (s *memCommandStore) Create(_ context.Context, cmd *control.CommandEntity) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entities[cmd.EntityID()] = *cmd
	return nil
}

func (s *memCommandStore) Transition(_ context.Context, entityID, newPhase, _ string, _ lifecycle.TransitionSource, ackResult int, detail string, updatedMs int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ce := s.entities[entityID]
	ce.PhaseState = newPhase
	ce.AckResult = ackResult
	ce.Detail = detail
	ce.UpdatedMs = updatedMs
	s.entities[entityID] = ce
	return nil
}

func (s *memCommandStore) TransitionDisplaced(ctx context.Context, entityID, newPhase, note string, src lifecycle.TransitionSource, ackResult int, detail string, updatedMs int64) error {
	s.mu.Lock()
	ce := s.entities[entityID]
	ce.Displaced = control.DisplacedBroken
	s.entities[entityID] = ce
	s.mu.Unlock()
	return s.Transition(ctx, entityID, newPhase, note, src, ackResult, detail, updatedMs)
}

func (s *memCommandStore) RecordConsumedAck(_ context.Context, entityID string, ackAccounted, ackPoolMask int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ce := s.entities[entityID]
	ce.AckAccounted = ackAccounted
	ce.AckPoolMask = ackPoolMask
	s.entities[entityID] = ce
	return nil
}

func (s *memCommandStore) RecordDisplaced(_ context.Context, entityID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ce := s.entities[entityID]
	ce.Displaced = control.DisplacedBroken
	s.entities[entityID] = ce
	return nil
}

func (s *memCommandStore) Get(_ context.Context, entityID string) (*control.CommandEntity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ce, ok := s.entities[entityID]
	if !ok {
		return nil, osErrNotExist
	}
	cp := ce
	return &cp, nil
}

var osErrNotExist = &net.OpError{Op: "get", Err: io.EOF}

func (s *memCommandStore) ListCommands(_ context.Context) ([]control.CommandEntity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]control.CommandEntity, 0, len(s.entities))
	for _, ce := range s.entities {
		out = append(out, ce)
	}
	return out, nil
}

func (s *memCommandStore) ListNonTerminal(_ context.Context) ([]control.CommandEntity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []control.CommandEntity
	for _, ce := range s.entities {
		if ce.PhaseState == control.PhasePending || ce.PhaseState == control.PhaseCommitUnknown {
			out = append(out, ce)
		}
	}
	return out, nil
}

type udpFrameSender struct {
	conn       *net.UDPConn
	mu         sync.Mutex
	cmd76Count int
}

func (u *udpFrameSender) SendFrame(frame mavcodec.Frame, peer netip.AddrPort) error {
	raw, err := mavcodec.EncodeFrame(frame)
	if err != nil {
		return err
	}
	if frame.Message != nil && frame.Message.MessageID() == mavcodec.MsgIDCommandLong {
		u.mu.Lock()
		u.cmd76Count++
		u.mu.Unlock()
	}
	_, err = u.conn.WriteToUDP(raw, net.UDPAddrFromAddrPort(peer))
	return err
}

func (u *udpFrameSender) command76Count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.cmd76Count
}

type atomicTestClock struct {
	ns atomic.Int64
}

func newAtomicTestClock(t0 time.Time) *atomicTestClock {
	c := &atomicTestClock{}
	c.ns.Store(t0.UTC().UnixNano())
	return c
}

func (c *atomicTestClock) Now() time.Time {
	return time.Unix(0, c.ns.Load()).UTC()
}

func (c *atomicTestClock) Advance(d time.Duration) time.Time {
	next := c.ns.Add(int64(d))
	return time.Unix(0, next).UTC()
}

// spec: uxs-control / ADR-111 non-retrying #76 COMMAND_LONG execution, #77 COMMAND_ACK correlation, and preemption
// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestDroppedAckCommitUnknownPersistsAcrossPostTimeoutHeartbeatWithZeroRetries(t *testing.T) {
	cases := []struct {
		name               string
		linkTier           mavcodec.LinkTier
		ackTimeout         time.Duration
		holdoffDuration    time.Duration
		midHoldoffCheckAt  time.Duration
		postTimeoutCheckAt time.Duration
	}{
		{
			name:               "sitl_local_1500ms_timeout_1600ms_holdoff",
			linkTier:           mavcodec.LinkTierSITLLocal,
			ackTimeout:         control.DefaultCommandAckTimeout,
			holdoffDuration:    1600 * time.Millisecond,
			midHoldoffCheckAt:  900 * time.Millisecond,
			postTimeoutCheckAt: 1520 * time.Millisecond,
		},
		{
			name:               "mesh_supervisory_3500ms_timeout_3600ms_holdoff",
			linkTier:           mavcodec.LinkTierMeshSupervisory,
			ackTimeout:         control.DefaultSupervisoryAckTimeout,
			holdoffDuration:    3600 * time.Millisecond,
			midHoldoffCheckAt:  2200 * time.Millisecond,
			postTimeoutCheckAt: 3520 * time.Millisecond,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			clock := newAtomicTestClock(time.Date(2026, 12, 28, 18, 0, 0, 0, time.UTC))

			hostConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
			if err != nil {
				t.Fatalf("ListenUDP: %v", err)
			}
			defer func() { _ = hostConn.Close() }()

			tracker, err := mavlink.NewTracker("boxbotix", "bbops")
			if err != nil {
				t.Fatalf("NewTracker: %v", err)
			}
			store := newMemCommandStore()
			sender := &udpFrameSender{conn: hostConn}

			svc, err := control.NewService(control.Options{
				Org:                   "boxbotix",
				Platform:              "bbops",
				Targets:               tracker,
				Sender:                sender,
				Store:                 store,
				Logger:                slog.New(slog.NewTextHandler(io.Discard, nil)),
				Now:                   clock.Now,
				MonoNow:               clock.Now,
				TickInterval:          20 * time.Millisecond,
				GCSHeartbeatInterval:  10 * time.Second,
				CommandAckTimeout:     control.DefaultCommandAckTimeout,
				SupervisoryAckTimeout: control.DefaultSupervisoryAckTimeout,
			})
			if err != nil {
				t.Fatalf("NewService: %v", err)
			}

			rxDone := make(chan struct{})
			go func() {
				defer close(rxDone)
				buf := make([]byte, 512)
				for {
					n, from, rErr := hostConn.ReadFromUDP(buf)
					if rErr != nil {
						return
					}
					now := clock.Now()
					peer := from.AddrPort()
					out := tracker.IngestDatagram(buf[:n], peer, now)
					if out.CommandAck != nil {
						svc.OnKeyCommandAckFrame(out.VehicleKey, peer, out.SysID, out.CommandAckSeq, *out.CommandAck, now)
					}
					for _, ev := range out.Events {
						svc.OnTransitionEvent(ev)
					}
				}
			}()

			// Run Swarm with 10 Hz HeartbeatHz (100 ms periodic ticks) and controlled clock.Now:
			// proves periodic hbTicker ticks fire repeatedly while clock < holdoff without leaking #0 HEARTBEAT,
			// and emit the updated state automatically on the existing periodic cadence once clock >= holdoff.
			swarm, err := mocksitl.Start(ctx, mocksitl.Config{
				TargetAddr:   hostConn.LocalAddr().String(),
				KinematicsHz: 10.0,
				HeartbeatHz:  10.0,
				Now:          clock.Now,
				Peers: []mocksitl.PeerSpec{{
					SysID:    1,
					Domain:   mavcodec.DomainQuadcopter,
					LinkTier: tc.linkTier,
					Mode:     mavcodec.ModeAutonomousVelocity,
				}},
			})
			if err != nil {
				t.Fatalf("mocksitl.Start: %v", err)
			}
			defer func() {
				_ = swarm.Stop(context.Background())
				_ = hostConn.Close()
				<-rxDone
			}()

			admitDeadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(admitDeadline) {
				if tgt, ok := tracker.ActuationTarget(1); ok && tgt.CompanionMode == "autonomous-velocity" {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if _, ok := tracker.ActuationTarget(1); !ok {
				t.Fatal("timed out waiting for sysid=1 tracker admission")
			}

			if err := swarm.SetDropCommandAck(1, 1); err != nil {
				t.Fatalf("SetDropCommandAck: %v", err)
			}

			rxBeforeCmd := swarm.Stats().ReceivedFrames
			stBeforeCmd, _ := swarm.VehicleState(1)
			res, err := svc.SubmitCommand(ctx, control.CommandRequest{
				SysID:  1,
				Action: "hold-position",
			})
			if err != nil {
				t.Fatalf("SubmitCommand(hold-position): %v", err)
			}

			rxDeadline := time.Now().Add(500 * time.Millisecond)
			for time.Now().Before(rxDeadline) {
				if st, ok := swarm.VehicleState(1); ok && st.Mode == mavcodec.ModeHoldPosition {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			if st, ok := swarm.VehicleState(1); !ok || st.Mode != mavcodec.ModeHoldPosition {
				t.Fatalf("Swarm did not apply dropped-ACK command immediately: %+v", st)
			}
			hbAtApply := swarm.Stats().SentHeartbeats
			acksAtApply := swarm.Stats().SentAcks

			// 1. Mid-holdoff check (at +2200 ms on supervisory, strictly past 1600 ms standard holdoff!):
			//    let real 10 Hz hbTicker fire across 160 ms and prove ZERO #0 HEARTBEATs or #77 ACKs leak!
			nowMid := clock.Advance(tc.midHoldoffCheckAt)
			svc.Advance(ctx, nowMid)
			time.Sleep(160 * time.Millisecond)
			if swarm.Stats().SentHeartbeats != hbAtApply || swarm.Stats().SentAcks != acksAtApply {
				t.Fatalf("Swarm leaked heartbeat (%d->%d) or ack (%d->%d) at +%v before %v holdoff",
					hbAtApply, swarm.Stats().SentHeartbeats, acksAtApply, swarm.Stats().SentAcks, tc.midHoldoffCheckAt, tc.holdoffDuration)
			}
			if ce, getErr := store.Get(ctx, res.CommandID); getErr != nil || ce.PhaseState != control.PhasePending {
				t.Fatalf("command phase at +%v = %+v err=%v, want pending before %v timeout",
					tc.midHoldoffCheckAt, ce, getErr, tc.ackTimeout)
			}

			// 2. Advance past ACK timeout (+1520 ms standard / +3520 ms supervisory, still < 1600 ms / 3600 ms holdoff):
			//    command transitions to commit_unknown while #0 HEARTBEAT remains withheld across 140 ms of 10 Hz ticks!
			nowTimeout := clock.Advance(tc.postTimeoutCheckAt - tc.midHoldoffCheckAt)
			svc.Advance(ctx, nowTimeout)
			time.Sleep(140 * time.Millisecond)
			ceAtTimeout, err := store.Get(ctx, res.CommandID)
			if err != nil || ceAtTimeout.PhaseState != control.PhaseCommitUnknown {
				t.Fatalf("command did not enter commit_unknown at +%v: ce=%+v err=%v", tc.postTimeoutCheckAt, ceAtTimeout, err)
			}
			if swarm.Stats().SentHeartbeats != hbAtApply || swarm.Stats().SentAcks != acksAtApply {
				t.Fatalf("Swarm leaked heartbeat (%d->%d) or ack (%d->%d) before %v holdoff elapsed",
					hbAtApply, swarm.Stats().SentHeartbeats, acksAtApply, swarm.Stats().SentAcks, tc.holdoffDuration)
			}
			if tgt, ok := tracker.ActuationTarget(1); !ok || tgt.CompanionMode != "autonomous-velocity" {
				t.Fatalf("tracker prematurely observed updated mode before holdoff elapsed: %+v", tgt)
			}

			// 3. Advance clock past holdoff (1600 ms / 3600 ms) so Swarm's existing 10 Hz periodic hbTicker reports
			//    hold-position, and verify commit_unknown persists across the updated heartbeat with 1 transmission.
			nowRelease := clock.Advance(tc.holdoffDuration - tc.postTimeoutCheckAt + 20*time.Millisecond)
			updatedHBDeadline := time.Now().Add(900 * time.Millisecond)
			sawUpdatedTrackerMode := false
			for time.Now().Before(updatedHBDeadline) {
				if tgt, ok := tracker.ActuationTarget(1); ok && tgt.CompanionMode == "hold-position" {
					sawUpdatedTrackerMode = true
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if !sawUpdatedTrackerMode {
				t.Fatal("tracker never observed post-timeout hold-position HEARTBEAT from existing Swarm cadence")
			}

			svc.Advance(ctx, nowRelease.Add(50*time.Millisecond))
			ceAfter, err := store.Get(ctx, res.CommandID)
			if err != nil {
				t.Fatalf("store.Get(%s): %v", res.CommandID, err)
			}
			if ceAfter.PhaseState != control.PhaseCommitUnknown {
				t.Fatalf("command phase after updated heartbeat = %q, want %q (never promoted without #77)",
					ceAfter.PhaseState, control.PhaseCommitUnknown)
			}
			stAfterCmd, _ := swarm.VehicleState(1)
			gcsHBDelta := uint64(stAfterCmd.GCSHeartbeatCount - stBeforeCmd.GCSHeartbeatCount)
			nonHBReceived := (swarm.Stats().ReceivedFrames - rxBeforeCmd) - gcsHBDelta
			if sender.command76Count() != 1 || nonHBReceived != 1 || swarm.Stats().SentAcks != acksAtApply {
				t.Fatalf("zero-retry invariant violated: sent76=%d nonHBReceived=%d swarmAcks=%d",
					sender.command76Count(), nonHBReceived, swarm.Stats().SentAcks)
			}
		})
	}
}
