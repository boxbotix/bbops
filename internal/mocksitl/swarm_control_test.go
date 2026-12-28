package mocksitl_test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"sync"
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

// spec: uxs-control / ADR-111 non-retrying #76 COMMAND_LONG execution, #77 COMMAND_ACK correlation, and preemption
// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestDroppedAckCommitUnknownPersistsAcrossPostTimeoutHeartbeatWithZeroRetries(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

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
		Org:                  "boxbotix",
		Platform:             "bbops",
		Targets:              tracker,
		Sender:               sender,
		Store:                store,
		Logger:               slog.New(slog.NewTextHandler(io.Discard, nil)),
		TickInterval:         20 * time.Millisecond,
		GCSHeartbeatInterval: 10 * time.Second, // isolate received-frame accounting to #76 COMMAND_LONG
		CommandAckTimeout:    control.DefaultCommandAckTimeout,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if err := svc.Start(ctx); err != nil {
		t.Fatalf("svc.Start: %v", err)
	}
	defer func() { _ = svc.Stop(context.Background()) }()

	rxDone := make(chan struct{})
	go func() {
		defer close(rxDone)
		buf := make([]byte, 512)
		for {
			n, from, rErr := hostConn.ReadFromUDP(buf)
			if rErr != nil {
				return
			}
			now := time.Now()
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

	// Run Swarm with 10 Hz HeartbeatHz so periodic ticks fire every 100 ms:
	// proves SetDropCommandAck withholds periodic #0 HEARTBEATs across the 1500 ms ACK timeout
	// and reports the updated state on the existing periodic cadence afterward (>= 1600 ms).
	swarm, err := mocksitl.Start(ctx, mocksitl.Config{
		TargetAddr:   hostConn.LocalAddr().String(),
		Vehicles:     1,
		KinematicsHz: 10.0,
		HeartbeatHz:  10.0,
	})
	if err != nil {
		t.Fatalf("mocksitl.Start: %v", err)
	}
	defer func() {
		_ = swarm.Stop(context.Background())
		_ = hostConn.Close()
		<-rxDone
	}()

	// Wait for tracker admission of sysid=1 in startup companion-autonomous mode.
	admitDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(admitDeadline) {
		if tgt, ok := tracker.ActuationTarget(1); ok && tgt.CompanionMode == "autonomous-velocity" {
			break
		}
		time.Sleep(15 * time.Millisecond)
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
	// Wait until Swarm receives and applies the single #76 command, then capture SentHeartbeats
	// so any concurrent hbTicker tick before receipt cannot race the withholding assertion.
	rxDeadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(rxDeadline) {
		if st, ok := swarm.VehicleState(1); ok && st.Mode == mocksitlModeHold() {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if st, ok := swarm.VehicleState(1); !ok || st.Mode != mocksitlModeHold() {
		t.Fatalf("Swarm did not apply dropped-ACK command immediately: %+v", st)
	}
	hbAtApply := swarm.Stats().SentHeartbeats
	acksAtApply := swarm.Stats().SentAcks

	// 1. Wait for control.Service's 1500 ms ACK timeout to transition the command to commit_unknown
	//    while Swarm is still withholding #0 HEARTBEAT (< 1600 ms).
	sawCommitUnknownBeforeHB := false
	timeoutDeadline := time.Now().Add(1580 * time.Millisecond)
	for time.Now().Before(timeoutDeadline) {
		ce, getErr := store.Get(ctx, res.CommandID)
		if getErr == nil && ce.PhaseState == control.PhaseCommitUnknown {
			if swarm.Stats().SentHeartbeats != hbAtApply || swarm.Stats().SentAcks != acksAtApply {
				t.Fatalf("Swarm leaked heartbeat (%d->%d) or ack (%d->%d) before ACK timeout",
					hbAtApply, swarm.Stats().SentHeartbeats, acksAtApply, swarm.Stats().SentAcks)
			}
			if tgt, ok := tracker.ActuationTarget(1); !ok || tgt.CompanionMode != "autonomous-velocity" {
				t.Fatalf("tracker prematurely observed updated mode before ACK timeout: %+v", tgt)
			}
			sawCommitUnknownBeforeHB = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !sawCommitUnknownBeforeHB {
		t.Fatal("command did not enter commit_unknown before post-holdoff periodic HEARTBEAT")
	}

	// 2. Wait for Swarm's existing 10 Hz periodic heartbeat cadence to emit the updated state after the 1600 ms holdoff,
	//    and verify commit_unknown persists across the updated heartbeat with strictly ZERO #76 retries.
	updatedHBDeadline := time.Now().Add(1200 * time.Millisecond)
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

	// Give control.Service extra ticks after the updated heartbeat event to prove commit_unknown is never promoted to confirmed.
	time.Sleep(80 * time.Millisecond)
	ce, err := store.Get(ctx, res.CommandID)
	if err != nil {
		t.Fatalf("store.Get(%s): %v", res.CommandID, err)
	}
	if ce.PhaseState != control.PhaseCommitUnknown {
		t.Fatalf("command phase after updated heartbeat = %q, want %q (never promoted without #77)", ce.PhaseState, control.PhaseCommitUnknown)
	}
	stAfterCmd, _ := swarm.VehicleState(1)
	gcsHBDelta := uint64(stAfterCmd.GCSHeartbeatCount - stBeforeCmd.GCSHeartbeatCount)
	nonHBReceived := (swarm.Stats().ReceivedFrames - rxBeforeCmd) - gcsHBDelta
	if sender.command76Count() != 1 || nonHBReceived != 1 || swarm.Stats().SentAcks != acksAtApply {
		t.Fatalf("zero-retry invariant violated: sent76=%d nonHBReceived=%d swarmAcks=%d",
			sender.command76Count(), nonHBReceived, swarm.Stats().SentAcks)
	}
}

func mocksitlModeHold() mavcodec.CompanionMode {
	return mavcodec.ModeHoldPosition
}
