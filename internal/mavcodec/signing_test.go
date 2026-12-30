package mavcodec

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

func mustTestSigningKey(t *testing.T, seed byte) SigningKey {
	t.Helper()
	var raw [SigningKeySize]byte
	for i := range raw {
		raw[i] = seed + byte(i*7+3)
	}
	key, err := NewSigningKey(raw[:])
	if err != nil {
		t.Fatalf("NewSigningKey: %v", err)
	}
	return key
}

// spec: mavlink-ingest / Clean-room MAVLink v2 SHA-256 frame signing, verification, and replay protection
func TestSignedFrameGoldenOracleAndSingleBitTamper(t *testing.T) {
	var rawKey [SigningKeySize]byte
	for i := range rawKey {
		rawKey[i] = byte(0x10 + i)
	}
	key, err := NewSigningKey(rawKey[:])
	if err != nil {
		t.Fatalf("NewSigningKey: %v", err)
	}

	hbMsg, err := EncodeVehicleHeartbeat(VehicleHeartbeat{
		Armed:        true,
		SystemStatus: MAVStateActive,
		Custom: CustomMode{
			LinkTier:         LinkTierDirectBench,
			HealthFlags:      HealthFlags{ClockSyncLocked: true, CompanionTrunkHealthy: true},
			Domain:           DomainRover,
			CompanionMode:    ModeHoldPosition,
			ControlAuthority: AuthorityCompanionTeleop,
		},
	})
	if err != nil {
		t.Fatalf("EncodeVehicleHeartbeat: %v", err)
	}

	const (
		linkID uint8  = 7
		ts     uint64 = 0x010203040506 // 48-bit test timestamp
	)

	// Independent wire oracle built from scratch using standard MIT MAVLink v2 layout + sha256.Sum256.
	var payload [9]byte
	binary.LittleEndian.PutUint32(payload[0:4], hbMsg.CustomMode)
	payload[4] = hbMsg.Type
	payload[5] = hbMsg.Autopilot
	payload[6] = hbMsg.BaseMode
	payload[7] = hbMsg.SystemStatus
	payload[8] = hbMsg.MAVLinkVersion

	var want []byte
	want = append(want,
		0xFD,               // magic
		9,                  // payload len
		IncompatFlagSigned, // incompat_flags = 0x01
		0,                  // compat_flags
		42,                 // seq
		1,                  // sysid
		CompIDAutopilot1,   // compid
		0, 0, 0,            // msgid #0 HEARTBEAT
	)
	want = append(want, payload[:]...)
	want = binary.LittleEndian.AppendUint16(want, crc16MCRF4XX(want[1:], 50))
	want = append(want, linkID)
	want = append(want,
		byte(ts&0xFF),
		byte((ts>>8)&0xFF),
		byte((ts>>16)&0xFF),
		byte((ts>>24)&0xFF),
		byte((ts>>32)&0xFF),
		byte((ts>>40)&0xFF),
	)
	hInput := append(append([]byte(nil), rawKey[:]...), want...)
	sum := sha256.Sum256(hInput)
	want = append(want, sum[:6]...)

	got, err := EncodeSignedFrame(Frame{
		Sequence:    42,
		SystemID:    1,
		ComponentID: CompIDAutopilot1,
		Message:     hbMsg,
	}, key, linkID, ts)
	if err != nil {
		t.Fatalf("EncodeSignedFrame: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("signed wire bytes mismatch:\n got=%x\nwant=%x", got, want)
	}

	// Unsigned DecodeFrame MUST continue rejecting signed packets (incompat_flags != 0).
	if _, err := DecodeFrame(got); !errors.Is(err, ErrInvalidFrame) {
		t.Fatalf("DecodeFrame(signed) err = %v, want ErrInvalidFrame", err)
	}

	// DecodeVerifiedFrame MUST verify and decode the golden packet cleanly.
	decoded, sig, err := DecodeVerifiedFrame(got, key)
	if err != nil {
		t.Fatalf("DecodeVerifiedFrame(golden): %v", err)
	}
	if decoded.Sequence != 42 || decoded.SystemID != 1 || decoded.ComponentID != CompIDAutopilot1 {
		t.Fatalf("decoded header mismatch: %+v", decoded)
	}
	if sig.LinkID != linkID || sig.Timestamp != ts || !bytes.Equal(sig.Tag[:], sum[:6]) {
		t.Fatalf("decoded signature mismatch: %+v", sig)
	}

	// Wrong key MUST fail with ErrBadSignature.
	wrongKey := mustTestSigningKey(t, 0x99)
	if _, _, err := DecodeVerifiedFrame(got, wrongKey); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("DecodeVerifiedFrame(wrongKey) err = %v, want ErrBadSignature", err)
	}

	// Unsigned packet MUST fail with ErrSignatureRequired.
	unsignedBytes, err := EncodeFrame(Frame{
		Sequence:    42,
		SystemID:    1,
		ComponentID: CompIDAutopilot1,
		Message:     hbMsg,
	})
	if err != nil {
		t.Fatalf("EncodeFrame: %v", err)
	}
	if _, _, err := DecodeVerifiedFrame(unsignedBytes, key); !errors.Is(err, ErrSignatureRequired) {
		t.Fatalf("DecodeVerifiedFrame(unsigned) err = %v, want ErrSignatureRequired", err)
	}

	// Single-bit tamper across every byte of the signed packet MUST fail cleanly.
	for i := range got {
		tampered := append([]byte(nil), got...)
		tampered[i] ^= 0x01
		if _, _, err := DecodeVerifiedFrame(tampered, key); err == nil {
			t.Fatalf("byte %d single-bit tamper unexpectedly verified", i)
		}
	}

	// Trailing byte or truncation MUST fail with ErrInvalidFrame.
	if _, _, err := DecodeVerifiedFrame(append(append([]byte(nil), got...), 0x00), key); !errors.Is(err, ErrInvalidFrame) {
		t.Fatalf("trailing byte err = %v, want ErrInvalidFrame", err)
	}
	if _, _, err := DecodeVerifiedFrame(got[:len(got)-1], key); !errors.Is(err, ErrInvalidFrame) {
		t.Fatalf("truncated signed frame err = %v, want ErrInvalidFrame", err)
	}
}

// spec: mavlink-ingest / Clean-room MAVLink v2 SHA-256 frame signing, verification, and replay protection
func TestSignedFrameAllNineMessagesAndUnsupportedReject(t *testing.T) {
	key := mustTestSigningKey(t, 0x22)
	hbMsg, err := EncodeVehicleHeartbeat(VehicleHeartbeat{
		Armed:        false,
		SystemStatus: MAVStateActive,
		Custom: CustomMode{
			LinkTier:         LinkTierDirectBench,
			HealthFlags:      HealthFlags{ClockSyncLocked: true},
			Domain:           DomainQuadcopter,
			CompanionMode:    ModeDisarmed,
			ControlAuthority: AuthorityCompanionTeleop,
		},
	})
	if err != nil {
		t.Fatalf("EncodeVehicleHeartbeat: %v", err)
	}

	frames := []Frame{
		{Sequence: 1, SystemID: 1, ComponentID: 1, Message: hbMsg},
		{Sequence: 2, SystemID: 1, ComponentID: 1, Message: SysStatus{Load: 500, ErrorsCount1: 2}},
		{Sequence: 3, SystemID: 1, ComponentID: 1, Message: AttitudeQuaternion{TimeBootMs: 100, Q1: 1}},
		{Sequence: 4, SystemID: 1, ComponentID: 1, Message: LocalPositionNED{TimeBootMs: 100, X: 1, Y: 2, Z: -3}},
		{Sequence: 5, SystemID: 1, ComponentID: 1, Message: GlobalPositionInt{TimeBootMs: 100, Lat: 377749000, Lon: -1224194000}},
		{Sequence: 6, SystemID: 2, ComponentID: 1, Message: MissionCurrent{Seq: 1, Total: 4, MissionState: MissionStateActive}},
		{Sequence: 7, SystemID: GCSSystemID, ComponentID: CompIDMissionPlanner, Message: MissionRequestList{TargetSystem: 2, TargetComponent: 1}},
		{Sequence: 8, SystemID: GCSSystemID, ComponentID: CompIDMissionPlanner, Message: MissionCount{Count: 4, TargetSystem: 2, TargetComponent: 1}},
		{Sequence: 9, SystemID: GCSSystemID, ComponentID: CompIDMissionPlanner, Message: MissionClearAll{TargetSystem: 2, TargetComponent: 1}},
		{Sequence: 10, SystemID: 2, ComponentID: 1, Message: MissionItemReached{Seq: 1}},
		{Sequence: 11, SystemID: 2, ComponentID: 1, Message: MissionAck{TargetSystem: GCSSystemID, TargetComponent: CompIDMissionPlanner, Type: MAVMissionAccepted}},
		{Sequence: 12, SystemID: 2, ComponentID: 1, Message: MissionRequestInt{Seq: 1, TargetSystem: GCSSystemID, TargetComponent: CompIDMissionPlanner}},
		{Sequence: 13, SystemID: GCSSystemID, ComponentID: CompIDMissionPlanner, Message: MissionItemInt{Param2: 2.0, X: 377749000, Y: -1224194000, Seq: 1, Command: MAVCmdNavWaypoint, TargetSystem: 2, TargetComponent: 1, Frame: MAVFrameGlobalRelativeAltInt, Autocontinue: 1}},
		{Sequence: 14, SystemID: GCSSystemID, ComponentID: CompIDMissionPlanner, Message: CommandLong{TargetSystem: 1, TargetComponent: 1, Command: MAVCmdNavLoiterUnlim}},
		{Sequence: 15, SystemID: 1, ComponentID: 1, Message: CommandAck{Command: MAVCmdNavLoiterUnlim, Result: MAVResultAccepted, TargetSystem: GCSSystemID, TargetComponent: CompIDMissionPlanner}},
		{Sequence: 16, SystemID: GCSSystemID, ComponentID: CompIDMissionPlanner, Message: SetPositionTargetLocalNED{TargetSystem: 1, TargetComponent: 1, CoordinateFrame: MAVFrameLocalNED, TypeMask: PositionTargetTypeMaskVelocityOnly, Vx: 1.5}},
		{Sequence: 17, SystemID: 1, ComponentID: 1, Message: StatusText{Severity: 6, Text: "SIGNED_OK"}},
	}

	for idx, f := range frames {
		ts := uint64(1_000_000 + idx)
		raw, err := EncodeSignedFrame(f, key, 3, ts)
		if err != nil {
			t.Fatalf("EncodeSignedFrame[%d]: %v", idx, err)
		}
		orig := append([]byte(nil), raw...)
		got, sig, err := DecodeVerifiedFrame(raw, key)
		if err != nil {
			t.Fatalf("DecodeVerifiedFrame[%d]: %v", idx, err)
		}
		if !bytes.Equal(raw, orig) {
			t.Fatalf("DecodeVerifiedFrame[%d] mutated caller input buffer", idx)
		}
		if !framesEqualBitwise(got, f) || sig.Timestamp != ts || sig.LinkID != 3 {
			t.Fatalf("round-trip mismatch at %d: got=%+v sig=%+v", idx, got, sig)
		}
	}

	// Validly signed frame with corrupted CRC MUST fail with ErrBadChecksum.
	validRaw, err := EncodeSignedFrame(frames[0], key, 1, 500)
	if err != nil {
		t.Fatalf("EncodeSignedFrame: %v", err)
	}
	badCRC := append([]byte(nil), validRaw[:len(validRaw)-SignatureTagSize]...)
	crcOff := v2HeaderSize + int(badCRC[1])
	badCRC[crcOff] ^= 0xFF
	badCRCTag := computeSignatureTag(key, badCRC)
	badCRC = append(badCRC, badCRCTag[:]...)
	if _, _, err := DecodeVerifiedFrame(badCRC, key); !errors.Is(err, ErrBadChecksum) {
		t.Fatalf("validly signed bad CRC err = %v, want ErrBadChecksum", err)
	}

	// Validly signed #256 SETUP_SIGNING and excluded legacy mission IDs (#37..#41) MUST be rejected as ErrUnsupportedMessage.
	for _, unsupportedID := range []uint32{37, 38, 39, 40, 41, 256} {
		prefix := []byte{
			V2MagicByte,
			4, // dummy payload length
			IncompatFlagSigned,
			0,
			1,
			GCSSystemID,
			CompIDMissionPlanner,
			byte(unsupportedID), byte(unsupportedID >> 8), byte(unsupportedID >> 16),
			1, 2, 3, 4,
			0xAA, 0xBB, // CRC
			1,                // link_id
			1, 0, 0, 0, 0, 0, // timestamp
		}
		tag := computeSignatureTag(key, prefix)
		pkt := append(prefix, tag[:]...)
		_, _, uErr := DecodeVerifiedFrame(pkt, key)
		if !errors.Is(uErr, ErrUnsupportedMessage) {
			t.Fatalf("signed #%d err = %v, want ErrUnsupportedMessage", unsupportedID, uErr)
		}
		var decErr *DecodeError
		if !errors.As(uErr, &decErr) || decErr.MessageID != unsupportedID {
			t.Fatalf("signed #%d DecodeError = %+v, want MessageID=%d", unsupportedID, decErr, unsupportedID)
		}
	}

	// Validly signed frame with valid X.25 CRC whose payload exceeds common.xml Full v2 Len MUST fail with ErrInvalidFrame.
	overlongSignedBody := []byte{
		V2MagicByte,
		3, // #46 MISSION_ITEM_REACHED maxLen is 2 B
		IncompatFlagSigned,
		0,
		9,
		2,
		CompIDAutopilot1,
		byte(MsgIDMissionItemReached), 0, 0,
		1, 0, 0x7F, // 3-byte payload (> 2 B max)
	}
	overlongCRC := crc16MCRF4XX(overlongSignedBody[1:], 11)
	overlongSignedBody = binary.LittleEndian.AppendUint16(overlongSignedBody, overlongCRC)
	overlongSignedBody = append(overlongSignedBody, 1, 5, 0, 0, 0, 0, 0) // link_id + timestamp
	overlongTag := computeSignatureTag(key, overlongSignedBody)
	overlongSigned := append(overlongSignedBody, overlongTag[:]...)
	if _, _, oErr := DecodeVerifiedFrame(overlongSigned, key); !errors.Is(oErr, ErrInvalidFrame) {
		t.Fatalf("overlong signed #46 err = %v, want ErrInvalidFrame", oErr)
	}
}

// spec: mavlink-ingest / Clean-room MAVLink v2 SHA-256 frame signing, verification, and replay protection
func TestSigningTimestampBoundariesAndKeyRedaction(t *testing.T) {
	key := mustTestSigningKey(t, 0x44)
	if _, err := NewSigningKey(make([]byte, 31)); !errors.Is(err, ErrInvalidFrame) {
		t.Fatalf("31-byte key err = %v, want ErrInvalidFrame", err)
	}
	if _, err := NewSigningKey(make([]byte, 33)); !errors.Is(err, ErrInvalidFrame) {
		t.Fatalf("33-byte key err = %v, want ErrInvalidFrame", err)
	}

	// Redaction check across String, GoString, fmt, JSON, and text marshaling.
	lowerHex := hex.EncodeToString(key.raw[:])
	marshaledJSON, err := json.Marshal(key)
	if err != nil {
		t.Fatalf("json.Marshal(key): %v", err)
	}
	var decodedJSON string
	if err := json.Unmarshal(marshaledJSON, &decodedJSON); err != nil {
		t.Fatalf("json.Unmarshal(key): %v", err)
	}
	marshaledText, err := key.MarshalText()
	if err != nil {
		t.Fatalf("MarshalText(key): %v", err)
	}
	for label, rendered := range map[string]string{
		"String":      key.String(),
		"GoString":    key.GoString(),
		"fmt %v":      fmt.Sprintf("%v", key),
		"fmt %#v":     fmt.Sprintf("%#v", key),
		"MarshalJSON": decodedJSON,
		"MarshalText": string(marshaledText),
	} {
		if !strings.Contains(rendered, "<redacted>") {
			t.Fatalf("%s = %q, want <redacted>", label, rendered)
		}
		if strings.Contains(strings.ToLower(rendered), lowerHex[:8]) {
			t.Fatalf("%s leaked key bytes: %q", label, rendered)
		}
	}

	// Timestamp conversion oracle checks.
	if got, err := SigningTimestampFromTime(SigningEpoch); err != nil || got != 0 {
		t.Fatalf("SigningTimestampFromTime(epoch) = (%d, %v), want (0, nil)", got, err)
	}
	if got, err := SigningTimestampFromTime(SigningEpoch.Add(time.Second + 10*time.Microsecond)); err != nil || got != 100_001 {
		t.Fatalf("SigningTimestampFromTime(+1.00001s) = (%d, %v), want (100001, nil)", got, err)
	}
	if _, err := SigningTimestampFromTime(SigningEpoch.Add(-time.Second)); !errors.Is(err, ErrInvalidFrame) {
		t.Fatalf("pre-epoch err = %v, want ErrInvalidFrame", err)
	}
	overflowTime := time.Unix(signingEpochUnixSec+int64(MaxSigningTimestamp/SigningTicksPerSecond)+1, 0).UTC()
	if _, err := SigningTimestampFromTime(overflowTime); !errors.Is(err, ErrTimestampExhausted) {
		t.Fatalf("overflow time err = %v, want ErrTimestampExhausted", err)
	}

	// Exact 48-bit maximum encodes cleanly; 48-bit maximum + 1 fails with ErrTimestampExhausted.
	f := Frame{
		Sequence:    1,
		SystemID:    1,
		ComponentID: 1,
		Message:     StatusText{Severity: 6, Text: "MAX_TS"},
	}
	maxRaw, err := EncodeSignedFrame(f, key, 1, MaxSigningTimestamp)
	if err != nil {
		t.Fatalf("EncodeSignedFrame(MaxSigningTimestamp): %v", err)
	}
	_, maxSig, err := DecodeVerifiedFrame(maxRaw, key)
	if err != nil || maxSig.Timestamp != MaxSigningTimestamp {
		t.Fatalf("DecodeVerifiedFrame(MaxSigningTimestamp) = (%+v, %v)", maxSig, err)
	}
	if _, err := EncodeSignedFrame(f, key, 1, MaxSigningTimestamp+1); !errors.Is(err, ErrTimestampExhausted) {
		t.Fatalf("EncodeSignedFrame(MaxSigningTimestamp+1) err = %v, want ErrTimestampExhausted", err)
	}
}

// spec: mavlink-ingest / Clean-room MAVLink v2 SHA-256 frame signing, verification, and replay protection
func FuzzDecodeVerifiedFrame(f *testing.F) {
	var rawKey [SigningKeySize]byte
	for i := range rawKey {
		rawKey[i] = byte(i + 1)
	}
	key, err := NewSigningKey(rawKey[:])
	if err != nil {
		f.Fatalf("NewSigningKey: %v", err)
	}
	seedMessages := []Message{
		Heartbeat{CustomMode: 0xB1001200, Type: 10, Autopilot: 12, BaseMode: 0x81, SystemStatus: 4},
		SysStatus{Load: 500, ErrorsCount1: 1},
		AttitudeQuaternion{TimeBootMs: 100, Q1: 1},
		LocalPositionNED{TimeBootMs: 100, X: 1, Y: 2},
		GlobalPositionInt{TimeBootMs: 100, Lat: 377749000, Lon: -1224194000, Hdg: 9000},
		MissionCurrent{Seq: 0, Total: MissionCurrentEmptyTotal, MissionState: MissionStateNoMission},
		MissionRequestList{TargetSystem: 2, TargetComponent: 1},
		MissionCount{TargetSystem: 2, TargetComponent: 1, Count: 3},
		MissionClearAll{TargetSystem: 2, TargetComponent: 1},
		MissionItemReached{Seq: 1},
		MissionAck{TargetSystem: 255, TargetComponent: 190, Type: MAVMissionAccepted},
		MissionRequestInt{TargetSystem: 255, TargetComponent: 190, Seq: 1},
		MissionItemInt{TargetSystem: 2, TargetComponent: 1, Seq: 0, Frame: MAVFrameGlobalRelativeAltInt, Command: MAVCmdNavWaypoint, Autocontinue: 1, Param4: float32(math.NaN()), X: 377749000, Y: -1224194000},
		CommandLong{TargetSystem: 2, TargetComponent: 1, Command: MAVCmdMissionStart},
		CommandAck{Command: MAVCmdMissionStart, Result: MAVResultAccepted, TargetSystem: 255, TargetComponent: 190},
		SetPositionTargetLocalNED{TargetSystem: 2, TargetComponent: 1, CoordinateFrame: MAVFrameLocalNED, TypeMask: 0x07C7, Vx: 1.5},
		StatusText{Severity: 6, Text: "FUZZ"},
	}
	for i, msg := range seedMessages {
		seedRaw, sErr := EncodeSignedFrame(Frame{
			Sequence:    uint8(i + 1),
			SystemID:    1,
			ComponentID: 1,
			Message:     msg,
		}, key, 1, uint64(123456+i))
		if sErr != nil {
			f.Fatalf("EncodeSignedFrame(%T): %v", msg, sErr)
		}
		f.Add(seedRaw)
	}
	f.Add([]byte{})
	f.Add([]byte{0xFD, 1, 0x01, 0, 1, 1, 1, 0, 0, 0})

	f.Fuzz(func(t *testing.T, data []byte) {
		fr, sig, decErr := DecodeVerifiedFrame(data, key)
		if decErr != nil {
			return
		}
		if len(data) < v2HeaderSize+v2ChecksumSize+SignatureTrailerSize {
			t.Fatalf("verified impossibly short frame len=%d", len(data))
		}
		if data[2] != IncompatFlagSigned {
			t.Fatalf("verified frame with incompat_flags=0x%02X", data[2])
		}
		// Independent oracle check: tag MUST match sha256(key || prefix)[:6].
		h := sha256.New()
		_, _ = h.Write(rawKey[:])
		_, _ = h.Write(data[:len(data)-SignatureTagSize])
		sum := h.Sum(nil)
		if !bytes.Equal(sig.Tag[:], sum[:SignatureTagSize]) {
			t.Fatalf("verified signature tag does not match independent SHA-256 oracle")
		}
		if _, err := EncodeSignedFrame(fr, key, sig.LinkID, sig.Timestamp); err != nil {
			t.Fatalf("re-encoding verified frame failed: %v", err)
		}
	})
}
