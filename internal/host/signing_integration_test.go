package host

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boxbotix/bbops/internal/control"
	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/boxbotix/bbops/internal/mavlink"
)

func writeHostSigningKey(t *testing.T, dir, name string, raw []byte, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, raw, mode); err != nil {
		t.Fatalf("write key file: %v", err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatalf("chmod key file: %v", err)
	}
	return p
}

func makeHostSignedHB(t *testing.T, key mavcodec.SigningKey, linkID uint8, ts uint64, sysid, seq uint8, armed, clockLocked bool) []byte {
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
			CompanionMode:    mavcodec.ModeTeleopVelocity,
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

// spec: host-runtime / Local-only MAVLink signing key file provisioning, offline validation, and runtime secret redaction
// spec: mavlink-ingest / Clean-room MAVLink v2 SHA-256 frame signing, verification, and replay protection
// spec: uxs-control / Signing 5-second post-connect and link-restoration holdoff and clock_sync_locked actuation gate
func TestHostSignedLifecycleRedactionHoldoffAndRestartWatermarks(t *testing.T) {
	keyDir := t.TempDir()
	rawKey := make([]byte, mavcodec.SigningKeySize)
	for i := range rawKey {
		rawKey[i] = byte(0x41 + i) // printable ASCII bytes to stress log/KV redaction!
	}
	validKeyPath := writeHostSigningKey(t, keyDir, "signing.key", rawKey, 0o600)
	badPermPath := writeHostSigningKey(t, keyDir, "badperm.key", rawKey, 0o644)
	shortPath := writeHostSigningKey(t, keyDir, "short.key", rawKey[:31], 0o600)

	// Invalid key files MUST fail before binding listeners.
	for name, path := range map[string]string{"badperm": badPermPath, "short": shortPath} {
		if _, err := ValidateMAVLinkSigningKeyFile(path); err == nil {
			t.Fatalf("ValidateMAVLinkSigningKeyFile(%s) unexpectedly succeeded", name)
		}
	}

	key, err := mavcodec.NewSigningKey(rawKey)
	if err != nil {
		t.Fatalf("NewSigningKey: %v", err)
	}
	wrongKeyBytes := make([]byte, mavcodec.SigningKeySize)
	for i := range wrongKeyBytes {
		wrongKeyBytes[i] = byte(0xA0 + i)
	}
	wrongKey, err := mavcodec.NewSigningKey(wrongKeyBytes)
	if err != nil {
		t.Fatalf("NewSigningKey(wrong): %v", err)
	}

	sharedDataDir := t.TempDir()
	baseTime := time.Date(2026, time.December, 16, 18, 30, 0, 0, time.UTC)
	var clockMu sync.Mutex
	curWall := baseTime
	curMono := baseTime
	wallFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curWall
	}
	monoFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curMono
	}
	setWall := func(next time.Time) {
		clockMu.Lock()
		curWall = next
		clockMu.Unlock()
	}
	setMono := func(next time.Time) {
		clockMu.Lock()
		curMono = next
		clockMu.Unlock()
	}

	// Host startup MUST fail closed on explicitly supplied empty or all-whitespace signing key paths.
	if _, err := Start(context.Background(), Options{
		DataDir:               t.TempDir(),
		MAVLinkSigningKeyFile: "   ",
		Logger:                slog.New(slog.DiscardHandler),
	}); err == nil {
		t.Fatal("host.Start unexpectedly accepted whitespace MAVLinkSigningKeyFile")
	}
	if _, err := Start(context.Background(), Options{
		DataDir:                  t.TempDir(),
		MAVLinkSigningKeyFile:    "",
		MAVLinkSigningKeyFileSet: true,
		Logger:                   slog.New(slog.DiscardHandler),
	}); err == nil {
		t.Fatal("host.Start unexpectedly accepted explicitly set empty MAVLinkSigningKeyFile")
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	rt1, err := StartEphemeral(ctx, Options{
		DataDir:               sharedDataDir,
		MAVLinkSigningKeyFile: validKeyPath,
		Now:                   wallFn,
		MonoNow:               monoFn,
		Logger:                logger,
	}, 3)
	if err != nil {
		t.Fatalf("StartEphemeral(rt1): %v", err)
	}
	if err := rt1.WaitReady(ctx); err != nil {
		_ = rt1.Stop(context.Background())
		t.Fatalf("WaitReady(rt1): %v", err)
	}

	// Verify GET /control/status enforces same-origin allowlist and reports signing_active=true pre-admission.
	httpClient := &http.Client{Timeout: 3 * time.Second}
	badOriginReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, rt1.Endpoints().HTTPBaseURL+control.StatusFrontDoorPath, nil)
	badOriginReq.Host = "evil.example:8080"
	badOriginReq.Header.Set("Origin", "http://evil.example:8080")
	badResp, err := httpClient.Do(badOriginReq)
	if err != nil {
		t.Fatalf("GET /control/status bad origin: %v", err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusForbidden {
		t.Fatalf("bad origin /control/status = %d, want 403", badResp.StatusCode)
	}

	postReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, rt1.Endpoints().HTTPBaseURL+control.StatusFrontDoorPath, strings.NewReader(`{}`))
	postReq.Header.Set("Origin", rt1.Endpoints().HTTPBaseURL)
	postResp, err := httpClient.Do(postReq)
	if err != nil {
		t.Fatalf("POST /control/status: %v", err)
	}
	_ = postResp.Body.Close()
	if postResp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST /control/status = %d, want 405", postResp.StatusCode)
	}

	fetchStatus := func(rt *Runtime, query string) control.StatusResult {
		t.Helper()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, rt.Endpoints().HTTPBaseURL+control.StatusFrontDoorPath+query, nil)
		req.Header.Set("Origin", rt.Endpoints().HTTPBaseURL)
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatalf("GET /control/status%s: %v", query, err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /control/status%s status=%d body=%s", query, resp.StatusCode, string(body))
		}
		var env control.Envelope[control.StatusResult]
		if err := json.Unmarshal(body, &env); err != nil || !env.OK || env.Result == nil {
			t.Fatalf("decode /control/status: err=%v body=%s", err, string(body))
		}
		return *env.Result
	}

	preSt := fetchStatus(rt1, "")
	if !preSt.SigningActive || preSt.HoldoffMs != 5000 || len(preSt.Vehicles) != 0 {
		t.Fatalf("pre-admission status = %+v", preSt)
	}

	peerConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP(peer): %v", err)
	}
	defer func() { _ = peerConn.Close() }()
	udpAddr, err := net.ResolveUDPAddr("udp4", rt1.Endpoints().MAVLinkUDPAddr)
	if err != nil {
		t.Fatalf("ResolveUDPAddr: %v", err)
	}

	baseTicks, err := mavcodec.SigningTimestampFromTime(baseTime)
	if err != nil {
		t.Fatalf("SigningTimestampFromTime: %v", err)
	}

	// Wrong-key heartbeat MUST NOT admit vehicle.
	_, _ = peerConn.WriteToUDP(makeHostSignedHB(t, wrongKey, 0, baseTicks+1, 1, 1, true, true), udpAddr)
	time.Sleep(40 * time.Millisecond)
	if st := fetchStatus(rt1, "?sysid=1"); len(st.Vehicles) != 0 {
		t.Fatalf("wrong-key heartbeat admitted vehicle: %+v", st.Vehicles)
	}

	// Valid signed heartbeat admits sysid=1 with 5000 ms warmup remaining.
	_, _ = peerConn.WriteToUDP(makeHostSignedHB(t, key, 0, baseTicks+2, 1, 1, true, true), udpAddr)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if st := fetchStatus(rt1, "?sysid=1"); len(st.Vehicles) == 1 {
			if st.Vehicles[0].HoldoffRemainingMs != 5000 || !st.Vehicles[0].ClockSyncLocked {
				t.Fatalf("unexpected initial vehicle status: %+v", st.Vehicles[0])
			}
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	postControl := func(rt *Runtime, path string, payload any) (int, []byte) {
		t.Helper()
		b, _ := json.Marshal(payload)
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, rt.Endpoints().HTTPBaseURL+path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", rt.Endpoints().HTTPBaseURL)
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, body
	}

	// Hold monotonic elapsed time at 1s while jumping wall clock +10m and -10m:
	// holdoff MUST stay fixed at 4000 ms for status, Arm, modes, and nonzero #84!
	setMono(baseTime.Add(1 * time.Second))
	for _, jumpedWall := range []time.Time{baseTime.Add(10 * time.Minute), baseTime.Add(-10 * time.Minute)} {
		setWall(jumpedWall)
		if st := fetchStatus(rt1, "?sysid=1"); len(st.Vehicles) != 1 || st.Vehicles[0].HoldoffRemainingMs != 4000 {
			t.Fatalf("wall=%v at 1s mono: status = %+v, want holdoff_remaining_ms=4000", jumpedWall, st.Vehicles)
		}
		for _, sitlAct := range []string{"arm", "disarm"} {
			code, body := postControl(rt1, control.CommandFrontDoorPath, map[string]any{"sysid": 1, "action": sitlAct})
			if code != http.StatusForbidden || !strings.Contains(string(body), "sitl_only_action") || !strings.Contains(string(body), "Use RC hardware arm switch") {
				t.Fatalf("wall=%v direct-bench %s = (%d, %s), want 403 sitl_only_action", jumpedWall, sitlAct, code, string(body))
			}
		}
		for _, action := range []string{"mode-teleop", "mode-autonomous"} {
			code, body := postControl(rt1, control.CommandFrontDoorPath, map[string]any{"sysid": 1, "action": action})
			if code != http.StatusConflict || !strings.Contains(string(body), "signing_holdoff_active") {
				t.Fatalf("wall=%v warmup %s = (%d, %s), want 409 signing_holdoff_active", jumpedWall, action, code, string(body))
			}
		}
		code, body := postControl(rt1, control.TeleopFrontDoorPath, map[string]any{
			"sysid": 1, "frame": "local-ned", "vx": 1.0, "vy": 0, "vz": 0, "yaw_rate": 0, "engage": true,
		})
		if code != http.StatusConflict || !strings.Contains(string(body), "signing_holdoff_active") {
			t.Fatalf("wall=%v warmup non-zero teleop = (%d, %s), want 409 signing_holdoff_active", jumpedWall, code, string(body))
		}
	}
	setWall(baseTime.Add(1 * time.Second))

	// During warmup (1s mono): hold-position MUST transmit signed #76 immediately!
	code, body := postControl(rt1, control.CommandFrontDoorPath, map[string]any{"sysid": 1, "action": "hold-position"})
	if code != http.StatusOK {
		t.Fatalf("immediate warmup hold-position = (%d, %s), want 200", code, string(body))
	}

	readNextSignedCmd := func(wantMsgID uint32) (mavcodec.Frame, mavcodec.Signature) {
		t.Helper()
		buf := make([]byte, 512)
		_ = peerConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		for {
			n, _, err := peerConn.ReadFromUDP(buf)
			if err != nil {
				t.Fatalf("ReadFromUDP(want msg #%d): %v", wantMsgID, err)
			}
			fr, sig, err := mavcodec.DecodeVerifiedFrame(buf[:n], key)
			if err != nil {
				t.Fatalf("outbound frame failed signature verification: %v", err)
			}
			if fr.Message.MessageID() == wantMsgID {
				return fr, sig
			}
		}
	}

	_, sigHold1 := readNextSignedCmd(mavcodec.MsgIDCommandLong)

	// Advance monotonic clock to 5000 ms (leaving wall clock behind at +1s) -> holdoff clears!
	setMono(baseTime.Add(5 * time.Second))
	if st := fetchStatus(rt1, "?sysid=1"); len(st.Vehicles) != 1 || st.Vehicles[0].HoldoffRemainingMs != 0 {
		t.Fatalf("post-5s status = %+v, want holdoff_remaining_ms=0", st)
	}
	code, body = postControl(rt1, control.TeleopFrontDoorPath, map[string]any{
		"sysid": 1, "session": "s1", "seq": 1, "frame": "local-ned", "vx": 1.2, "vy": 0, "vz": 0, "yaw_rate": 0, "engage": true,
	})
	if code != http.StatusOK {
		t.Fatalf("post-5s non-zero teleop = (%d, %s), want 200", code, string(body))
	}
	_, sigTeleop := readNextSignedCmd(mavcodec.MsgIDSetPositionTargetLocalNED)
	if sigTeleop.Timestamp <= sigHold1.Timestamp {
		t.Fatalf("teleop timestamp %d <= hold timestamp %d", sigTeleop.Timestamp, sigHold1.Timestamp)
	}

	// Verify zero signing key bytes/hex/paths leaked into ConfigManager KV or logs.
	cfgJSON, err := json.Marshal(rt1.configManager.GetConfig().Get())
	if err != nil {
		t.Fatalf("marshal ConfigManager config: %v", err)
	}
	for _, needle := range []string{string(rawKey), hex.EncodeToString(rawKey), validKeyPath} {
		if strings.Contains(string(cfgJSON), needle) {
			t.Fatalf("ConfigManager KV leaked signing secret or path %q", needle)
		}
	}

	// Normal shutdown of rt1 leaves the durable watermark bound intact.
	stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
	if err := rt1.Stop(stopCtx); err != nil {
		stopCancel()
		t.Fatalf("rt1.Stop: %v", err)
	}
	stopCancel()

	// Verify logs contain zero signing key material even after debug logging.
	logs := logBuf.String()
	for _, secret := range key.SecretStrings() {
		if strings.Contains(logs, secret) {
			t.Fatalf("runtime logs leaked signing key material")
		}
	}

	// Restart rt2 on the SAME DataDir with a ROLLED-BACK clock (10 minutes earlier!).
	// Post-restart signed outbound timestamp MUST still be strictly greater than pre-restart bound!
	wmPath := filepath.Join(sharedDataDir, mavlink.DefaultSigningWatermarkFilename)
	wmBefore, err := mavlink.OpenSigningWatermarkStore(wmPath)
	if err != nil {
		t.Fatalf("OpenSigningWatermarkStore: %v", err)
	}
	storedBoundBeforeRestart := wmBefore.StoredBound(key.Fingerprint() + ":1")
	if storedBoundBeforeRestart < sigTeleop.Timestamp {
		t.Fatalf("stored bound %d < last sent %d", storedBoundBeforeRestart, sigTeleop.Timestamp)
	}

	rolledBack := baseTime.Add(-10 * time.Minute)
	setWall(rolledBack)
	setMono(baseTime.Add(10 * time.Second))
	rt2, err := StartEphemeral(ctx, Options{
		DataDir:               sharedDataDir,
		MAVLinkSigningKeyFile: validKeyPath,
		Now:                   wallFn,
		MonoNow:               monoFn,
	}, 3)
	if err != nil {
		t.Fatalf("StartEphemeral(rt2): %v", err)
	}
	t.Cleanup(func() {
		sc, sf := context.WithTimeout(context.Background(), 10*time.Second)
		defer sf()
		_ = rt2.Stop(sc)
	})
	if err := rt2.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady(rt2): %v", err)
	}

	udpAddr2, err := net.ResolveUDPAddr("udp4", rt2.Endpoints().MAVLinkUDPAddr)
	if err != nil {
		t.Fatalf("ResolveUDPAddr(rt2): %v", err)
	}
	rolledTicks, err := mavcodec.SigningTimestampFromTime(rolledBack)
	if err != nil {
		t.Fatalf("SigningTimestampFromTime(rolledBack): %v", err)
	}
	_, _ = peerConn.WriteToUDP(makeHostSignedHB(t, key, 0, rolledTicks+1, 1, 1, true, true), udpAddr2)
	deadline2 := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline2) {
		if st := fetchStatus(rt2, "?sysid=1"); len(st.Vehicles) == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Immediate signed hold-position after restart MUST carry timestamp strictly > storedBoundBeforeRestart!
	code, body = postControl(rt2, control.CommandFrontDoorPath, map[string]any{"sysid": 1, "action": "hold-position"})
	if code != http.StatusOK {
		t.Fatalf("post-restart hold-position = (%d, %s), want 200", code, string(body))
	}
	_, sigAfterRestart := readNextSignedCmd(mavcodec.MsgIDCommandLong)
	if sigAfterRestart.Timestamp <= storedBoundBeforeRestart {
		t.Fatalf("post-restart outbound timestamp %d <= stored bound %d (rollback monotonicity violated)", sigAfterRestart.Timestamp, storedBoundBeforeRestart)
	}
}

// spec: host-runtime / Configurable station MAVLink signing link_id and outbound GCS sysid offline validation
// spec: uxs-control / Pin-on-admission MAVLink v2 UDP command egress and 1 Hz GCS liveness
// spec: uxs-control / ADR-111 non-retrying #76 COMMAND_LONG execution, #77 COMMAND_ACK correlation, and preemption
func TestHostStationIdentityAndMultiVehicleSameSysIDSigningC2(t *testing.T) {
	intPtr := func(v int) *int { return &v }

	keyDir := t.TempDir()
	rawKey := make([]byte, mavcodec.SigningKeySize)
	for i := range rawKey {
		rawKey[i] = byte(0x21 + i)
	}
	keyPath := writeHostSigningKey(t, keyDir, "station.key", rawKey, 0o600)
	key, err := mavcodec.NewSigningKey(rawKey)
	if err != nil {
		t.Fatalf("NewSigningKey: %v", err)
	}

	cases := []struct {
		name           string
		overrides      PortOverrides
		wantGCSSysID   uint8
		wantLinkID     uint8
		wantWMKey      string
		multiSameSysID bool
	}{
		{
			name:         "default_omission_255_1",
			overrides:    PortOverrides{MetricsPort: -1},
			wantGCSSysID: 255,
			wantLinkID:   1,
			wantWMKey:    key.Fingerprint() + ":1",
		},
		{
			name: "link_only_zero_255_0",
			overrides: PortOverrides{
				MetricsPort:          -1,
				MAVLinkSigningLinkID: intPtr(0),
			},
			wantGCSSysID: 255,
			wantLinkID:   0,
			wantWMKey:    key.Fingerprint() + ":0",
		},
		{
			name: "paired_250_7_and_multi_vehicle_same_sysid",
			overrides: PortOverrides{
				MetricsPort:          -1,
				MAVLinkGCSSysID:      intPtr(250),
				MAVLinkSigningLinkID: intPtr(7),
			},
			wantGCSSysID:   250,
			wantLinkID:     7,
			wantWMKey:      key.Fingerprint() + ":7:sys250",
			multiSameSysID: true,
		},
	}

	sharedDataDir := t.TempDir()
	httpClient := &http.Client{Timeout: 4 * time.Second}

	for idx, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
			defer cancel()

			baseTime := time.Date(2026, time.December, 23, 15, idx*5, 0, 0, time.UTC)
			var clockMu sync.Mutex
			curMono := baseTime
			monoFn := func() time.Time {
				clockMu.Lock()
				defer clockMu.Unlock()
				return curMono
			}
			advanceMono := func(d time.Duration) {
				clockMu.Lock()
				curMono = curMono.Add(d)
				clockMu.Unlock()
			}

			rt, startErr := StartEphemeral(ctx, Options{
				DataDir:               sharedDataDir,
				UIDir:                 t.TempDir(),
				MAVLinkSigningKeyFile: keyPath,
				Overrides:             tc.overrides,
				Now:                   func() time.Time { return baseTime },
				MonoNow:               monoFn,
				Logger:                slog.New(slog.DiscardHandler),
			}, 3)
			if startErr != nil {
				t.Fatalf("StartEphemeral: %v", startErr)
			}
			defer func() {
				sc, sf := context.WithTimeout(context.Background(), 10*time.Second)
				defer sf()
				_ = rt.Stop(sc)
			}()
			if err := rt.WaitReady(ctx); err != nil {
				t.Fatalf("WaitReady: %v", err)
			}

			serverUDP, err := net.ResolveUDPAddr("udp4", rt.Endpoints().MAVLinkUDPAddr)
			if err != nil {
				t.Fatalf("ResolveUDPAddr: %v", err)
			}

			openSignedPeer := func(peerLinkID uint8) (*net.UDPConn, string) {
				conn, lErr := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
				if lErr != nil {
					t.Fatalf("ListenUDP: %v", lErr)
				}
				t.Cleanup(func() { _ = conn.Close() })
				ticks, tsErr := mavcodec.SigningTimestampFromTime(baseTime)
				if tsErr != nil {
					t.Fatalf("SigningTimestampFromTime: %v", tsErr)
				}
				if _, wErr := conn.WriteToUDP(makeHostSignedHB(t, key, peerLinkID, ticks+1, 1, 1, true, true), serverUDP); wErr != nil {
					t.Fatalf("WriteToUDP HB: %v", wErr)
				}
				// Also send #31 ATTITUDE_QUATERNION so teleop attitude gate is measured.
				attRaw, encErr := mavcodec.EncodeSignedFrame(mavcodec.Frame{
					Sequence: 2, SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1,
					Message: mavcodec.AttitudeQuaternion{Q1: 1},
				}, key, peerLinkID, ticks+2)
				if encErr != nil {
					t.Fatalf("EncodeSignedFrame(#31): %v", encErr)
				}
				if _, wErr := conn.WriteToUDP(attRaw, serverUDP); wErr != nil {
					t.Fatalf("WriteToUDP(#31): %v", wErr)
				}
				ap := conn.LocalAddr().(*net.UDPAddr).AddrPort()
				var vkey string
				deadline := time.Now().Add(3 * time.Second)
				for time.Now().Before(deadline) {
					req, _ := http.NewRequestWithContext(ctx, http.MethodGet, rt.Endpoints().HTTPBaseURL+control.StatusFrontDoorPath, nil)
					req.Header.Set("Origin", rt.Endpoints().HTTPBaseURL)
					resp, doErr := httpClient.Do(req)
					if doErr == nil {
						raw, _ := io.ReadAll(resp.Body)
						_ = resp.Body.Close()
						var env control.Envelope[control.StatusResult]
						if json.Unmarshal(raw, &env) == nil && env.Result != nil {
							for _, v := range env.Result.Vehicles {
								if v.Endpoint == ap.String() && v.VehicleID != "" {
									vkey = v.VehicleID
									break
								}
							}
						}
					}
					if vkey != "" {
						break
					}
					time.Sleep(15 * time.Millisecond)
				}
				if vkey == "" {
					t.Fatalf("timed out waiting for peer %s admission in /control/status", ap)
				}
				return conn, vkey
			}

			postControl := func(path string, payload map[string]any) (int, []byte) {
				raw, _ := json.Marshal(payload)
				req, _ := http.NewRequestWithContext(ctx, http.MethodPost, rt.Endpoints().HTTPBaseURL+path, bytes.NewReader(raw))
				req.Header.Set("Origin", rt.Endpoints().HTTPBaseURL)
				req.Header.Set("Content-Type", "application/json")
				resp, doErr := httpClient.Do(req)
				if doErr != nil {
					t.Fatalf("POST %s: %v", path, doErr)
				}
				defer func() { _ = resp.Body.Close() }()
				b, _ := io.ReadAll(resp.Body)
				return resp.StatusCode, b
			}

			readSignedMsg := func(conn *net.UDPConn, wantMsgID uint32) (mavcodec.Frame, mavcodec.Signature) {
				buf := make([]byte, 512)
				deadline := time.Now().Add(3 * time.Second)
				for time.Now().Before(deadline) {
					_ = conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
					n, _, rErr := conn.ReadFromUDP(buf)
					if rErr != nil {
						continue
					}
					f, sig, dErr := mavcodec.DecodeVerifiedFrame(buf[:n], key)
					if dErr != nil {
						t.Fatalf("DecodeVerifiedFrame: %v", dErr)
					}
					if f.SystemID != tc.wantGCSSysID || sig.LinkID != tc.wantLinkID {
						t.Fatalf("outbound signed frame (SystemID=%d, LinkID=%d), want (%d, %d)",
							f.SystemID, sig.LinkID, tc.wantGCSSysID, tc.wantLinkID)
					}
					if f.Message.MessageID() == wantMsgID {
						return f, sig
					}
				}
				t.Fatalf("timed out waiting for signed msgID=%d", wantMsgID)
				return mavcodec.Frame{}, mavcodec.Signature{}
			}

			peerA, vkeyA := openSignedPeer(0)
			var peerB *net.UDPConn
			var vkeyB string
			if tc.multiSameSysID {
				peerB, vkeyB = openSignedPeer(2)
			}

			// Advance monotonic clock past 5s post-connect signing holdoff.
			advanceMono(5100 * time.Millisecond)

			if tc.multiSameSysID {
				// Bare-sysid command MUST fail closed with 409 ambiguous_vehicle_sysid and zero packets on either peer!
				code, body := postControl(control.CommandFrontDoorPath, map[string]any{"sysid": 1, "action": "hold-position"})
				if code != http.StatusConflict || !strings.Contains(string(body), "ambiguous_vehicle_sysid") {
					t.Fatalf("bare-sysid POST /control/command = (%d, %s), want 409 ambiguous_vehicle_sysid", code, string(body))
				}
			}

			cmdPayload := map[string]any{"sysid": 1, "action": "hold-position"}
			if tc.multiSameSysID {
				cmdPayload = map[string]any{"vehicle_id": vkeyA, "action": "hold-position"}
			}
			code, body := postControl(control.CommandFrontDoorPath, cmdPayload)
			if code != http.StatusOK {
				t.Fatalf("POST /control/command = (%d, %s), want 200", code, string(body))
			}
			var cmdEnv control.Envelope[control.CommandResult]
			if err := json.Unmarshal(body, &cmdEnv); err != nil || cmdEnv.Result == nil {
				t.Fatalf("decode CommandResult: %v (%s)", err, string(body))
			}
			_, _ = readSignedMsg(peerA, mavcodec.MsgIDCommandLong)

			// Send signed #77 COMMAND_ACK targeting effective station SystemID -> settles to confirmed!
			ackTicks, _ := mavcodec.SigningTimestampFromTime(baseTime.Add(time.Second))
			ackRaw, err := mavcodec.EncodeSignedFrame(mavcodec.Frame{
				Sequence: 10, SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1,
				Message: mavcodec.CommandAck{
					Command:         mavcodec.MAVCmdNavLoiterUnlim,
					Result:          mavcodec.MAVResultAccepted,
					TargetSystem:    tc.wantGCSSysID,
					TargetComponent: mavcodec.CompIDMissionPlanner,
				},
			}, key, 0, ackTicks)
			if err != nil {
				t.Fatalf("EncodeSignedFrame(#77): %v", err)
			}
			if _, err := peerA.WriteToUDP(ackRaw, serverUDP); err != nil {
				t.Fatalf("WriteToUDP(#77): %v", err)
			}

			gqlURL := rt.Endpoints().HTTPBaseURL + "/graph-gateway/graphql"
			confirmed := false
			confirmDeadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(confirmDeadline) {
				reqBody, _ := json.Marshal(map[string]any{
					"query":     `query($id: String!) { entity(id: $id) { entity { triples { predicate object } } } }`,
					"variables": map[string]any{"id": cmdEnv.Result.CommandID},
				})
				gqlReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, gqlURL, bytes.NewReader(reqBody))
				gqlReq.Header.Set("Content-Type", "application/json")
				if gqlResp, doErr := httpClient.Do(gqlReq); doErr == nil {
					gqlRaw, _ := io.ReadAll(gqlResp.Body)
					_ = gqlResp.Body.Close()
					var decoded struct {
						Data struct {
							Entity *struct {
								Entity struct {
									Triples []struct {
										Predicate string `json:"predicate"`
										Object    any    `json:"object"`
									} `json:"triples"`
								} `json:"entity"`
							} `json:"entity"`
						} `json:"data"`
					}
					if json.Unmarshal(gqlRaw, &decoded) == nil && decoded.Data.Entity != nil {
						for _, tr := range decoded.Data.Entity.Entity.Triples {
							if tr.Predicate == control.PredicateCommandPhase && tr.Object == control.PhaseConfirmed {
								confirmed = true
								break
							}
						}
					}
				}
				if confirmed {
					break
				}
				time.Sleep(25 * time.Millisecond)
			}
			if !confirmed {
				t.Fatalf("timed out waiting for command %s confirmed via station-targeted #77 ACK", cmdEnv.Result.CommandID)
			}

			// Also verify signed #84 teleop stamps (wantGCSSysID, wantLinkID) on target peer (peerB when multiSameSysID, else peerA).
			teleopConn := peerA
			teleopPayload := map[string]any{"sysid": 1, "session": "s-ident", "seq": 1, "vx": 1.2, "engage": true}
			if tc.multiSameSysID {
				teleopConn = peerB
				teleopPayload = map[string]any{"vehicle_id": vkeyB, "session": "s-ident-b", "seq": 1, "vx": 1.2, "engage": true}
			}
			tCode, tBody := postControl(control.TeleopFrontDoorPath, teleopPayload)
			if tCode != http.StatusOK {
				t.Fatalf("POST /control/teleop = (%d, %s), want 200", tCode, string(tBody))
			}
			_, sig84 := readSignedMsg(teleopConn, mavcodec.MsgIDSetPositionTargetLocalNED)

			stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
			if err := rt.Stop(stopCtx); err != nil {
				stopCancel()
				t.Fatalf("rt.Stop: %v", err)
			}
			stopCancel()

			wmStore, err := mavlink.OpenSigningWatermarkStore(filepath.Join(sharedDataDir, mavlink.DefaultSigningWatermarkFilename))
			if err != nil {
				t.Fatalf("OpenSigningWatermarkStore: %v", err)
			}
			if gotBound := wmStore.StoredBound(tc.wantWMKey); gotBound < sig84.Timestamp {
				t.Fatalf("watermark bound for %q = %d, want >= %d", tc.wantWMKey, gotBound, sig84.Timestamp)
			}
		})
	}
}
