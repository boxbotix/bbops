package mavlink

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/c360studio/semengine/component"
	"github.com/c360studio/semengine/natsclient"
	"github.com/c360studio/semengine/types"
	natsserver "github.com/nats-io/nats-server/v2/server"
)

func writeSigningKeyFile(t *testing.T, dir, name string, raw []byte, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, raw, mode); err != nil {
		t.Fatalf("write key file %s: %v", p, err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatalf("chmod key file %s: %v", p, err)
	}
	return p
}

func makeTestKeyBytes(seed byte) []byte {
	raw := make([]byte, mavcodec.SigningKeySize)
	for i := range raw {
		raw[i] = seed + byte(i*11+5)
	}
	return raw
}

func makeSignedHeartbeat(t *testing.T, key mavcodec.SigningKey, linkID uint8, ts uint64, sysid, seq uint8, armed bool, clockLocked bool) []byte {
	t.Helper()
	hb, err := mavcodec.EncodeVehicleHeartbeat(mavcodec.VehicleHeartbeat{
		Armed:        armed,
		SystemStatus: mavcodec.MAVStateActive,
		Custom: mavcodec.CustomMode{
			LinkTier: mavcodec.LinkTierDirectBench,
			HealthFlags: mavcodec.HealthFlags{
				ClockSyncLocked:       clockLocked,
				CRSFLinkHealthy:       true,
				CompanionTrunkHealthy: true,
			},
			Domain:           mavcodec.DomainRover,
			CompanionMode:    mavcodec.ModeHoldPosition,
			ControlAuthority: mavcodec.AuthorityCompanionTeleop,
		},
	})
	if err != nil {
		t.Fatalf("EncodeVehicleHeartbeat: %v", err)
	}
	raw, err := mavcodec.EncodeSignedFrame(mavcodec.Frame{
		Sequence:    seq,
		SystemID:    sysid,
		ComponentID: mavcodec.CompIDAutopilot1,
		Message:     hb,
	}, key, linkID, ts)
	if err != nil {
		t.Fatalf("EncodeSignedFrame: %v", err)
	}
	return raw
}

func startLocalTestNATS(t *testing.T) *natsclient.Client {
	t.Helper()
	srv, err := natsserver.NewServer(&natsserver.Options{
		Host:      "127.0.0.1",
		Port:      -1,
		JetStream: true,
		StoreDir:  t.TempDir(),
	})
	if err != nil {
		t.Fatalf("natsserver.NewServer: %v", err)
	}
	go srv.Start()
	if !srv.ReadyForConnections(5 * time.Second) {
		t.Fatal("embedded test NATS not ready")
	}
	t.Cleanup(srv.Shutdown)

	client, err := natsclient.NewClient(srv.ClientURL())
	if err != nil {
		t.Fatalf("natsclient.NewClient: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Connect(ctx); err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	if err := client.WaitForConnection(ctx); err != nil {
		t.Fatalf("client.WaitForConnection: %v", err)
	}
	t.Cleanup(func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer closeCancel()
		_ = client.Close(closeCtx)
	})
	return client
}

// spec: host-runtime / Local-only MAVLink signing key file provisioning, offline validation, and runtime secret redaction
func TestLoadSigningKeyFileValidation(t *testing.T) {
	dir := t.TempDir()
	validRaw := makeTestKeyBytes(0x31)

	validPath := writeSigningKeyFile(t, dir, "valid.key", validRaw, 0o600)
	key, err := LoadSigningKeyFile(validPath)
	if err != nil {
		t.Fatalf("LoadSigningKeyFile(valid 0600): %v", err)
	}
	if key.IsZero() || key.String() != "<redacted>" {
		t.Fatalf("unexpected loaded key state: isZero=%v str=%q", key.IsZero(), key.String())
	}

	readOnlyPath := writeSigningKeyFile(t, dir, "readonly.key", validRaw, 0o400)
	if _, err := LoadSigningKeyFile(readOnlyPath); err != nil {
		t.Fatalf("LoadSigningKeyFile(valid 0400): %v", err)
	}

	shortPath := writeSigningKeyFile(t, dir, "short.key", validRaw[:31], 0o600)
	longPath := writeSigningKeyFile(t, dir, "long.key", append(append([]byte(nil), validRaw...), 0xFF), 0o600)
	worldReadablePath := writeSigningKeyFile(t, dir, "world.key", validRaw, 0o644)
	groupReadablePath := writeSigningKeyFile(t, dir, "group.key", validRaw, 0o640)
	otherExecPath := writeSigningKeyFile(t, dir, "other.key", validRaw, 0o601)

	symlinkPath := filepath.Join(dir, "link.key")
	if err := os.Symlink(validPath, symlinkPath); err != nil {
		t.Fatalf("os.Symlink: %v", err)
	}

	for name, path := range map[string]string{
		"empty":     "",
		"missing":   filepath.Join(dir, "does-not-exist.key"),
		"directory": dir,
		"symlink":   symlinkPath,
		"31-byte":   shortPath,
		"33-byte":   longPath,
		"mode-0644": worldReadablePath,
		"mode-0640": groupReadablePath,
		"mode-0601": otherExecPath,
	} {
		if _, err := LoadSigningKeyFile(path); err == nil {
			t.Fatalf("LoadSigningKeyFile(%s) unexpectedly succeeded", name)
		}
	}
}

// spec: mavlink-ingest / Clean-room MAVLink v2 SHA-256 frame signing, verification, and replay protection
func TestSigningWatermarkStoreDurableBoundsAndRestarts(t *testing.T) {
	wmPath := filepath.Join(t.TempDir(), DefaultSigningWatermarkFilename)
	store1, err := OpenSigningWatermarkStore(wmPath)
	if err != nil {
		t.Fatalf("OpenSigningWatermarkStore: %v", err)
	}

	var dirSyncCalls atomic.Int32
	store1.syncDirFn = func(dir string) error {
		dirSyncCalls.Add(1)
		return syncDirectory(dir)
	}

	const (
		entryA = "fpA:1"
		entryB = "fpB:1"
		baseTS = uint64(37_000_000_000) // post-2015 10us ticks
		step   = uint64(20_000)         // 200 ms forward reserve
	)

	// First advance publishes durable upper bound baseTS + step with parent-dir fsync and 0600 perms.
	ts1, err := store1.ReserveAndAdvance(entryA, baseTS, step)
	if err != nil {
		t.Fatalf("ReserveAndAdvance(1): %v", err)
	}
	if ts1 != baseTS {
		t.Fatalf("ts1 = %d, want %d", ts1, baseTS)
	}
	if dirSyncCalls.Load() != 1 {
		t.Fatalf("parent dir sync calls = %d, want 1", dirSyncCalls.Load())
	}
	wantBound1 := baseTS + step
	if got := store1.StoredBound(entryA); got != wantBound1 {
		t.Fatalf("stored bound = %d, want %d", got, wantBound1)
	}
	info, err := os.Stat(wmPath)
	if err != nil {
		t.Fatalf("stat watermark file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("watermark file mode = %04o, want 0600", info.Mode().Perm())
	}

	// Second advance within reserved range stays in memory with zero additional disk writes.
	ts2, err := store1.ReserveAndAdvance(entryA, baseTS, step)
	if err != nil {
		t.Fatalf("ReserveAndAdvance(2): %v", err)
	}
	if ts2 != ts1+1 {
		t.Fatalf("ts2 = %d, want %d", ts2, ts1+1)
	}
	if dirSyncCalls.Load() != 1 {
		t.Fatalf("expected no extra disk publish within reserved range, got %d syncs", dirSyncCalls.Load())
	}

	// Simulate abrupt restart (store1 dropped with zero shutdown write) with stationary clock.
	store2, err := OpenSigningWatermarkStore(wmPath)
	if err != nil {
		t.Fatalf("OpenSigningWatermarkStore(restart 1): %v", err)
	}
	if got := store2.StoredBound(entryA); got != wantBound1 {
		t.Fatalf("reopened stored bound = %d, want %d", got, wantBound1)
	}
	tsAfterAbrupt, err := store2.ReserveAndAdvance(entryA, baseTS, step)
	if err != nil {
		t.Fatalf("ReserveAndAdvance(after abrupt restart): %v", err)
	}
	if tsAfterAbrupt != wantBound1+1 {
		t.Fatalf("post-abrupt-restart ts = %d, want %d (strictly above stored bound)", tsAfterAbrupt, wantBound1+1)
	}
	wantBound2 := tsAfterAbrupt + step

	// Simulate normal restart with rolled-back clock (100 seconds earlier): MUST still resume strictly > wantBound2.
	store3, err := OpenSigningWatermarkStore(wmPath)
	if err != nil {
		t.Fatalf("OpenSigningWatermarkStore(restart 2): %v", err)
	}
	tsAfterRollback, err := store3.ReserveAndAdvance(entryA, baseTS-10_000_000, step)
	if err != nil {
		t.Fatalf("ReserveAndAdvance(after rollback): %v", err)
	}
	if tsAfterRollback != wantBound2+1 {
		t.Fatalf("post-rollback ts = %d, want %d", tsAfterRollback, wantBound2+1)
	}

	// Distinct key fingerprint has an independent bound.
	tsB, err := store3.ReserveAndAdvance(entryB, baseTS, step)
	if err != nil || tsB != baseTS {
		t.Fatalf("ReserveAndAdvance(entryB) = (%d, %v), want (%d, nil)", tsB, err, baseTS)
	}

	// Exhaustion at exact 48-bit maximum: exact MaxSigningTimestamp succeeds, next call fails closed.
	tsMax, err := store3.ReserveAndAdvance("fpMax:1", mavcodec.MaxSigningTimestamp, step)
	if err != nil || tsMax != mavcodec.MaxSigningTimestamp {
		t.Fatalf("ReserveAndAdvance(max) = (%d, %v), want (%d, nil)", tsMax, err, mavcodec.MaxSigningTimestamp)
	}
	if _, err := store3.ReserveAndAdvance("fpMax:1", mavcodec.MaxSigningTimestamp, step); !errors.Is(err, mavcodec.ErrTimestampExhausted) {
		t.Fatalf("ReserveAndAdvance(past max) err = %v, want ErrTimestampExhausted", err)
	}

	// Parent directory sync failure MUST fail closed without advancing in-memory state.
	storeFail, err := OpenSigningWatermarkStore(filepath.Join(t.TempDir(), DefaultSigningWatermarkFilename))
	if err != nil {
		t.Fatalf("OpenSigningWatermarkStore(fail): %v", err)
	}
	storeFail.syncDirFn = func(string) error { return errors.New("injected dir fsync failure") }
	if _, err := storeFail.ReserveAndAdvance(entryA, baseTS, step); err == nil {
		t.Fatal("expected ReserveAndAdvance to fail when parent dir fsync fails")
	}
	if storeFail.StoredBound(entryA) != 0 {
		t.Fatalf("stored bound mutated on failed publish: %d", storeFail.StoredBound(entryA))
	}
}

// spec: mavlink-ingest / Clean-room MAVLink v2 SHA-256 frame signing, verification, and replay protection
func TestSignedComponentFullRangeReplayProtectionAndOutboundSigning(t *testing.T) {
	natsClient := startLocalTestNATS(t)
	key, err := mavcodec.NewSigningKey(makeTestKeyBytes(0x55))
	if err != nil {
		t.Fatalf("NewSigningKey: %v", err)
	}
	wrongKey, err := mavcodec.NewSigningKey(makeTestKeyBytes(0xAA))
	if err != nil {
		t.Fatalf("NewSigningKey(wrong): %v", err)
	}

	wmPath := filepath.Join(t.TempDir(), DefaultSigningWatermarkFilename)
	store, err := OpenSigningWatermarkStore(wmPath)
	if err != nil {
		t.Fatalf("OpenSigningWatermarkStore: %v", err)
	}

	fixedNow := time.Date(2026, time.December, 16, 18, 0, 0, 0, time.UTC)
	nowTicks, err := mavcodec.SigningTimestampFromTime(fixedNow)
	if err != nil {
		t.Fatalf("SigningTimestampFromTime: %v", err)
	}

	probeConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("probe ephemeral UDP port: %v", err)
	}
	udpPort := probeConn.LocalAddr().(*net.UDPAddr).Port
	_ = probeConn.Close()

	rawCfg := []byte(fmt.Sprintf(`{
		"skg_hz": 1,
		"allowed_peers": ["127.0.0.1/32"],
		"ports": {
			"inputs": [{
				"name": "mavlink_udp",
				"required": true,
				"external": true,
				"config": {"kind": "network", "protocol": "udp", "host": "127.0.0.1", "port": %d}
			}],
			"outputs": [
				{"name": "telemetry", "config": {"kind": "nats", "subject": "bbops.telemetry.>"}},
				{"name": "entity_upsert", "config": {"kind": "nats", "subject": "entity.uxs.upsert"}}
			]
		}
	}`, udpPort))
	comp, err := NewComponent(rawCfg, component.Dependencies{
		NATSClient: natsClient,
		Platform:   types.PlatformMeta{Org: "boxbotix", Platform: "bbops"},
	})
	if err != nil {
		t.Fatalf("NewComponent: %v", err)
	}
	comp.SetWallClock(func() time.Time { return fixedNow })
	comp.SetMonoClock(func() time.Time { return fixedNow })
	if err := comp.ConfigureSigning(SigningConfig{
		Key:    key,
		LinkID: DefaultSigningLinkID,
		Store:  store,
	}); err != nil {
		t.Fatalf("ConfigureSigning: %v", err)
	}
	if !comp.SigningActive() {
		t.Fatal("expected SigningActive() == true")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := comp.Initialize(); err != nil {
		t.Fatalf("comp.Initialize: %v", err)
	}
	if err := comp.Start(ctx); err != nil {
		t.Fatalf("comp.Start: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer stopCancel()
		_ = comp.Stop(stopCtx)
	})

	serverAddr := net.UDPAddrFromAddrPort(comp.BoundAddr())
	peerConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP(peer): %v", err)
	}
	defer func() { _ = peerConn.Close() }()

	waitAccepted := func(want uint64) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if comp.Stats().AcceptedFrames >= want {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for AcceptedFrames >= %d (got %d, decodeErrors=%d)", want, comp.Stats().AcceptedFrames, comp.Stats().DecodeErrors)
	}
	waitDecodeErrors := func(want uint64) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if comp.Stats().DecodeErrors >= want {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for DecodeErrors >= %d (got %d)", want, comp.Stats().DecodeErrors)
	}

	// 1. Unsigned heartbeat MUST be rejected with zero replay allocation.
	hbMsg, _ := mavcodec.EncodeVehicleHeartbeat(mavcodec.VehicleHeartbeat{
		SystemStatus: mavcodec.MAVStateActive,
		Custom: mavcodec.CustomMode{
			LinkTier:         mavcodec.LinkTierDirectBench,
			HealthFlags:      mavcodec.HealthFlags{ClockSyncLocked: true},
			Domain:           mavcodec.DomainRover,
			CompanionMode:    mavcodec.ModeHoldPosition,
			ControlAuthority: mavcodec.AuthorityCompanionTeleop,
		},
	})
	unsignedHB, _ := mavcodec.EncodeFrame(mavcodec.Frame{Sequence: 1, SystemID: 1, ComponentID: 1, Message: hbMsg})
	_, _ = peerConn.WriteToUDP(unsignedHB, serverAddr)
	waitDecodeErrors(1)
	if comp.SigningReplayStreamCount() != 0 {
		t.Fatalf("unsigned frame allocated replay stream: %d", comp.SigningReplayStreamCount())
	}

	// 2. Wrong-key heartbeat with far-future timestamp MUST be rejected without allocating replay state.
	forgedHB := makeSignedHeartbeat(t, wrongKey, 0, nowTicks+900_000_000, 1, 1, false, true)
	_, _ = peerConn.WriteToUDP(forgedHB, serverAddr)
	waitDecodeErrors(2)
	if comp.SigningReplayStreamCount() != 0 {
		t.Fatalf("forged frame allocated replay stream: %d", comp.SigningReplayStreamCount())
	}

	// 3. Stale new-stream signed heartbeat (> 60 s behind local time) MUST be rejected without allocating replay state.
	staleHB := makeSignedHeartbeat(t, key, 0, nowTicks-NewStreamMaxPastTicks-1, 1, 1, false, true)
	_, _ = peerConn.WriteToUDP(staleHB, serverAddr)
	waitDecodeErrors(3)
	if comp.SigningReplayStreamCount() != 0 {
		t.Fatalf("stale new-stream frame allocated replay stream: %d", comp.SigningReplayStreamCount())
	}

	// 4. Signed non-heartbeat (#31) for unadmitted sysid=99 MUST NOT allocate replay state.
	unadmittedAtt, err := mavcodec.EncodeSignedFrame(mavcodec.Frame{
		Sequence:    1,
		SystemID:    99,
		ComponentID: 1,
		Message:     mavcodec.AttitudeQuaternion{TimeBootMs: 10, Q1: 1},
	}, key, 0, nowTicks)
	if err != nil {
		t.Fatalf("EncodeSignedFrame(unadmitted): %v", err)
	}
	_, _ = peerConn.WriteToUDP(unadmittedAtt, serverAddr)
	time.Sleep(40 * time.Millisecond)
	if comp.SigningReplayStreamCount() != 0 {
		t.Fatalf("unadmitted sysid allocated replay stream: %d", comp.SigningReplayStreamCount())
	}

	// 5. Admit 65 legitimate signed vehicles (sysid 1..65, compid 1, link_id 0) — verifying NO 64-stream cap!
	for sysid := uint8(1); sysid <= 65; sysid++ {
		pkt := makeSignedHeartbeat(t, key, 0, nowTicks+uint64(sysid), sysid, 1, false, true)
		if _, err := peerConn.WriteToUDP(pkt, serverAddr); err != nil {
			t.Fatalf("WriteToUDP(sysid=%d): %v", sysid, err)
		}
	}
	waitAccepted(65)
	if got := comp.SigningReplayStreamCount(); got != 65 {
		t.Fatalf("SigningReplayStreamCount() = %d, want 65 (no 64-stream ceiling)", got)
	}
	t65, ok := comp.ActuationTarget(65)
	if !ok || !t65.SigningActive || !t65.ClockSyncLocked || !t65.LinkConnectedAt.Equal(fixedNow) {
		t.Fatalf("65th vehicle ActuationTarget mismatch: ok=%v target=%+v", ok, t65)
	}

	// 6. Confirm earlier stream (sysid 1) STILL rejects replayed timestamp while accepting strictly newer timestamp.
	prevDecodeErrors := comp.Stats().DecodeErrors
	replay1 := makeSignedHeartbeat(t, key, 0, nowTicks+1, 1, 2, true, true)
	_, _ = peerConn.WriteToUDP(replay1, serverAddr)
	waitDecodeErrors(prevDecodeErrors + 1)
	if t1, _ := comp.ActuationTarget(1); t1.Armed {
		t.Fatal("replayed heartbeat mutated sysid 1 armed state")
	}
	fresh1 := makeSignedHeartbeat(t, key, 0, nowTicks+2, 1, 2, true, true)
	_, _ = peerConn.WriteToUDP(fresh1, serverAddr)
	waitAccepted(66)
	if t1, _ := comp.ActuationTarget(1); !t1.Armed {
		t.Fatal("strictly newer signed heartbeat failed to update sysid 1")
	}

	// 7. Outbound SendFrame signs packets with strictly increasing timestamps verified by DecodeVerifiedFrame.
	peerAP := netip.MustParseAddrPort(peerConn.LocalAddr().String())
	if err := comp.SendFrame(mavcodec.Frame{
		Sequence:    1,
		SystemID:    mavcodec.GCSSystemID,
		ComponentID: mavcodec.CompIDMissionPlanner,
		Message: mavcodec.CommandLong{
			TargetSystem:    1,
			TargetComponent: 1,
			Command:         mavcodec.MAVCmdNavLoiterUnlim,
		},
	}, peerAP); err != nil {
		t.Fatalf("SendFrame(1): %v", err)
	}
	if err := comp.SendFrame(mavcodec.Frame{
		Sequence:    2,
		SystemID:    mavcodec.GCSSystemID,
		ComponentID: mavcodec.CompIDMissionPlanner,
		Message: mavcodec.CommandLong{
			TargetSystem:    1,
			TargetComponent: 1,
			Command:         mavcodec.MAVCmdNavLoiterUnlim,
		},
	}, peerAP); err != nil {
		t.Fatalf("SendFrame(2): %v", err)
	}

	buf := make([]byte, 512)
	_ = peerConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	n1, _, err := peerConn.ReadFromUDP(buf)
	if err != nil {
		t.Fatalf("ReadFromUDP(1): %v", err)
	}
	_, sig1, err := mavcodec.DecodeVerifiedFrame(buf[:n1], key)
	if err != nil {
		t.Fatalf("DecodeVerifiedFrame(out 1): %v", err)
	}
	n2, _, err := peerConn.ReadFromUDP(buf)
	if err != nil {
		t.Fatalf("ReadFromUDP(2): %v", err)
	}
	_, sig2, err := mavcodec.DecodeVerifiedFrame(buf[:n2], key)
	if err != nil {
		t.Fatalf("DecodeVerifiedFrame(out 2): %v", err)
	}
	if sig1.LinkID != DefaultSigningLinkID || sig2.LinkID != DefaultSigningLinkID || sig2.Timestamp <= sig1.Timestamp {
		t.Fatalf("outbound signed timestamps not strictly increasing: sig1=%+v sig2=%+v", sig1, sig2)
	}
}

// spec: mavlink-ingest / Clean-room MAVLink v2 SHA-256 frame signing, verification, and replay protection
func TestTrackerLinkRestoredResetsLinkConnectedAt(t *testing.T) {
	tr, err := NewTrackerWithTimeouts("boxbotix", "bbops", 500*time.Millisecond, 2*time.Second)
	if err != nil {
		t.Fatalf("NewTrackerWithTimeouts: %v", err)
	}
	tr.SetSigningActive(true)
	peer := netip.MustParseAddrPort("127.0.0.1:14555")
	wall0 := time.Date(2026, time.December, 16, 18, 0, 0, 0, time.UTC)
	mono0 := time.Date(2026, time.December, 16, 18, 0, 0, 0, time.UTC)

	makeHB := func(seq uint8, clockLocked bool) mavcodec.Frame {
		hb, hbErr := mavcodec.EncodeVehicleHeartbeat(mavcodec.VehicleHeartbeat{
			SystemStatus: mavcodec.MAVStateActive,
			Custom: mavcodec.CustomMode{
				LinkTier:         mavcodec.LinkTierDirectBench,
				HealthFlags:      mavcodec.HealthFlags{ClockSyncLocked: clockLocked},
				Domain:           mavcodec.DomainRover,
				CompanionMode:    mavcodec.ModeHoldPosition,
				ControlAuthority: mavcodec.AuthorityCompanionTeleop,
			},
		})
		if hbErr != nil {
			t.Fatalf("EncodeVehicleHeartbeat: %v", hbErr)
		}
		return mavcodec.Frame{Sequence: seq, SystemID: 1, ComponentID: 1, Message: hb}
	}

	// Admit with distinct wall vs monotonic clocks; LinkConnectedAt MUST store mono0 (not wall).
	out1 := tr.IngestFrameWithClock(makeHB(1, true), peer, wall0.Add(30*time.Minute), mono0)
	if !out1.Accepted {
		t.Fatal("initial heartbeat not accepted")
	}
	tgt1, ok := tr.ActuationTarget(1)
	if !ok || !tgt1.SigningActive || !tgt1.ClockSyncLocked || !tgt1.LinkConnectedAt.Equal(mono0) {
		t.Fatalf("initial ActuationTarget = (%+v, %v), want LinkConnectedAt=%v ClockSyncLocked=true", tgt1, ok, mono0)
	}

	// Silence past 500 ms triggers link_lost and drops ClockSyncLocked to false.
	monoLost := mono0.Add(time.Second)
	if _, lost := tr.evaluateSilenceSysIDAt(1, wall0.Add(time.Second), monoLost); !lost {
		t.Fatal("expected link_lost after 1s silence")
	}
	tgtLost, ok := tr.ActuationTarget(1)
	if !ok || !tgtLost.LinkLost || tgtLost.ClockSyncLocked {
		t.Fatalf("expected LinkLost=true ClockSyncLocked=false after silence, got (%+v, %v)", tgtLost, ok)
	}

	// Restore via non-heartbeat #1 SYS_STATUS (with wall jumped +20m while mono is mono0+10s):
	// LinkConnectedAt MUST reset to monoRestore, CurrentLinkHbUnconfirmed=true, and ClockSyncLocked MUST stay false.
	monoRestore := mono0.Add(10 * time.Second)
	sysStatus := mavcodec.Frame{
		Sequence:    2,
		SystemID:    1,
		ComponentID: 1,
		Message: mavcodec.SysStatus{
			VoltageBattery:   12400,
			CurrentBattery:   150,
			BatteryRemaining: 88,
		},
	}
	out2 := tr.IngestFrameWithClock(sysStatus, peer, wall0.Add(20*time.Minute), monoRestore)
	if !out2.Accepted {
		t.Fatal("restored SYS_STATUS not accepted")
	}
	tgt2, ok := tr.ActuationTarget(1)
	if !ok || tgt2.LinkLost || !tgt2.CurrentLinkHbUnconfirmed || tgt2.ClockSyncLocked || !tgt2.LinkConnectedAt.Equal(monoRestore) {
		t.Fatalf("post-SYS_STATUS restore ActuationTarget = (%+v, %v), want LinkLost=false CurrentLinkHbUnconfirmed=true ClockSyncLocked=false LinkConnectedAt=%v", tgt2, ok, monoRestore)
	}

	// Confirmed UNLOCKED heartbeat confirms current-link heartbeat with urgent SKG sync while keeping ClockSyncLocked=false.
	out3 := tr.IngestFrameWithClock(makeHB(3, false), peer, wall0.Add(20*time.Minute+time.Second), monoRestore.Add(time.Second))
	if !out3.Accepted || !out3.UrgentSKGSync {
		t.Fatalf("unlocked heartbeat on restored link outcome = %+v, want Accepted=true UrgentSKGSync=true", out3)
	}
	tgt3, ok := tr.ActuationTarget(1)
	if !ok || tgt3.CurrentLinkHbUnconfirmed || tgt3.ClockSyncLocked || !tgt3.LinkConnectedAt.Equal(monoRestore) {
		t.Fatalf("unlocked heartbeat ActuationTarget = (%+v, %v), want confirmed ClockSyncLocked=false LinkConnectedAt=%v", tgt3, ok, monoRestore)
	}

	// Confirmed LOCKED heartbeat flips ClockSyncLocked=true while preserving monoRestore LinkConnectedAt.
	out4 := tr.IngestFrameWithClock(makeHB(4, true), peer, wall0.Add(20*time.Minute+2*time.Second), monoRestore.Add(2*time.Second))
	if !out4.Accepted {
		t.Fatal("locked heartbeat on restored link not accepted")
	}
	tgt4, ok := tr.ActuationTarget(1)
	if !ok || tgt4.CurrentLinkHbUnconfirmed || !tgt4.ClockSyncLocked || !tgt4.LinkConnectedAt.Equal(monoRestore) {
		t.Fatalf("locked heartbeat ActuationTarget = (%+v, %v), want confirmed ClockSyncLocked=true LinkConnectedAt=%v", tgt4, ok, monoRestore)
	}
}

// spec: mavlink-ingest / Clean-room MAVLink v2 SHA-256 frame signing, verification, and replay protection
func TestSignedOutboundConcurrentHeartbeatsAndCommandsStrictlyOrdered(t *testing.T) {
	key, err := mavcodec.NewSigningKey(makeTestKeyBytes(0x63))
	if err != nil {
		t.Fatalf("NewSigningKey: %v", err)
	}
	store, err := OpenSigningWatermarkStore(filepath.Join(t.TempDir(), DefaultSigningWatermarkFilename))
	if err != nil {
		t.Fatalf("OpenSigningWatermarkStore: %v", err)
	}

	natsClient := startLocalTestNATS(t)
	probeConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("probe ephemeral UDP port: %v", err)
	}
	udpPort := probeConn.LocalAddr().(*net.UDPAddr).Port
	_ = probeConn.Close()

	rawCfg := []byte(fmt.Sprintf(`{
		"skg_hz": 1,
		"allowed_peers": ["127.0.0.1/32"],
		"ports": {
			"inputs": [{
				"name": "mavlink_udp",
				"required": true,
				"external": true,
				"config": {"kind": "network", "protocol": "udp", "host": "127.0.0.1", "port": %d}
			}],
			"outputs": [
				{"name": "telemetry", "config": {"kind": "nats", "subject": "bbops.telemetry.>"}},
				{"name": "entity_upsert", "config": {"kind": "nats", "subject": "entity.uxs.upsert"}}
			]
		}
	}`, udpPort))
	comp, err := NewComponent(rawCfg, component.Dependencies{
		NATSClient: natsClient,
		Platform:   types.PlatformMeta{Org: "boxbotix", Platform: "bbops"},
	})
	if err != nil {
		t.Fatalf("NewComponent: %v", err)
	}
	if err := comp.ConfigureSigning(SigningConfig{
		Key:         key,
		LinkID:      DefaultSigningLinkID,
		Store:       store,
		ReserveStep: DefaultOutboundReserveStep,
	}); err != nil {
		t.Fatalf("ConfigureSigning: %v", err)
	}
	fixedNow := time.Date(2026, time.December, 16, 18, 5, 0, 0, time.UTC)
	comp.SetWallClock(func() time.Time { return fixedNow })
	comp.SetMonoClock(func() time.Time { return fixedNow })

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := comp.Initialize(); err != nil {
		t.Fatalf("comp.Initialize: %v", err)
	}
	if err := comp.Start(ctx); err != nil {
		t.Fatalf("comp.Start: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		_ = comp.Stop(stopCtx)
	})

	peerConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP(peer): %v", err)
	}
	defer func() { _ = peerConn.Close() }()
	peerAP := netip.MustParseAddrPort(peerConn.LocalAddr().String())

	// Delay the command right before UDP socket write while concurrent GCS heartbeats,
	// moving setpoints, and zero-velocity stops contend on SendFrame; sendMu must keep
	// wire write timestamps strictly ascending so the receiver never drops a command as replay.
	cmdEnteredWrite := make(chan struct{}, 1)
	comp.beforeSignedWrite = func(frame mavcodec.Frame, _ []byte) {
		if frame.Message.MessageID() == mavcodec.MsgIDCommandLong {
			select {
			case cmdEnteredWrite <- struct{}{}:
			default:
			}
			time.Sleep(25 * time.Millisecond)
		}
	}

	errCh := make(chan error, 4)
	go func() {
		errCh <- comp.SendFrame(mavcodec.Frame{
			Sequence:    1,
			SystemID:    mavcodec.GCSSystemID,
			ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem:    1,
				TargetComponent: 1,
				Command:         mavcodec.MAVCmdNavLoiterUnlim,
			},
		}, peerAP)
	}()

	<-cmdEnteredWrite
	go func() {
		errCh <- comp.SendFrame(mavcodec.Frame{
			Sequence:    2,
			SystemID:    mavcodec.GCSSystemID,
			ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.Heartbeat{
				Type:           mavcodec.MAVTypeGCS,
				Autopilot:      mavcodec.AutopilotGeneric,
				SystemStatus:   mavcodec.MAVStateActive,
				MAVLinkVersion: mavcodec.MAVLinkVersionV2,
			},
		}, peerAP)
	}()
	go func() {
		errCh <- comp.SendFrame(mavcodec.Frame{
			Sequence:    3,
			SystemID:    mavcodec.GCSSystemID,
			ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.SetPositionTargetLocalNED{
				TargetSystem:    1,
				TargetComponent: 1,
				CoordinateFrame: mavcodec.MAVFrameLocalNED,
				TypeMask:        mavcodec.PositionTargetTypeMaskVelocityOnly,
				Vx:              1.0,
			},
		}, peerAP)
	}()
	go func() {
		errCh <- comp.SendFrame(mavcodec.Frame{
			Sequence:    4,
			SystemID:    mavcodec.GCSSystemID,
			ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.SetPositionTargetLocalNED{
				TargetSystem:    1,
				TargetComponent: 1,
				CoordinateFrame: mavcodec.MAVFrameLocalNED,
				TypeMask:        mavcodec.PositionTargetTypeMaskVelocityOnly,
			},
		}, peerAP)
	}()

	for i := 0; i < 4; i++ {
		if sendErr := <-errCh; sendErr != nil {
			t.Fatalf("concurrent SendFrame %d failed: %v", i, sendErr)
		}
	}

	buf := make([]byte, 512)
	_ = peerConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var prevTS uint64
	for i := 0; i < 4; i++ {
		n, _, err := peerConn.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("ReadFromUDP(%d): %v", i, err)
		}
		_, sig, err := mavcodec.DecodeVerifiedFrame(buf[:n], key)
		if err != nil {
			t.Fatalf("DecodeVerifiedFrame(%d): %v", i, err)
		}
		if sig.Timestamp <= prevTS {
			t.Fatalf("out-of-order signed wire timestamp at packet %d: got %d <= prev %d", i, sig.Timestamp, prevTS)
		}
		prevTS = sig.Timestamp
	}
}

// spec: mavlink-ingest / Clean-room MAVLink v2 SHA-256 frame signing, verification, and replay protection
func TestComponentSetMonoClockPreservesDefaultWallClock(t *testing.T) {
	c := &Component{}
	epoch := time.Unix(0, 0).UTC()
	c.SetMonoClock(func() time.Time { return epoch })

	before := time.Now().Add(-time.Second)
	wall, mono := c.currentClocks()
	after := time.Now().Add(time.Second)

	if !mono.Equal(epoch) {
		t.Fatalf("mono = %v, want %v", mono, epoch)
	}
	if wall.Before(before) || wall.After(after) {
		t.Fatalf("wall = %v, want unmodified current wall time within [%v, %v]", wall, before, after)
	}
}
