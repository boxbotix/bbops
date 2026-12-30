package mavcodec

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"testing"
)

// crc16MCRF4XX computes ITU-T X.25 / MCRF4XX CRC-16 independently from gomavlib
// as a clean-room test oracle for MAVLink v2 wire bytes.
func crc16MCRF4XX(body []byte, crcExtra byte) uint16 {
	crc := uint16(0xFFFF)
	accumulate := func(b byte) {
		tmp := b ^ byte(crc&0xFF)
		tmp ^= tmp << 4
		crc = (crc >> 8) ^ (uint16(tmp) << 8) ^ (uint16(tmp) << 3) ^ (uint16(tmp) >> 4)
	}
	for _, b := range body {
		accumulate(b)
	}
	accumulate(crcExtra)
	return crc
}

// spec: mavlink-ingest / Clean-room common.xml MAVLink v2 frame codec and zero-GPLv3 dependency guard
func TestFrameCodecAllNineMessagesAndWireOracle(t *testing.T) {
	hbMsg, err := EncodeVehicleHeartbeat(VehicleHeartbeat{
		Armed:        true,
		SystemStatus: 4,
		Custom: CustomMode{
			LinkTier:         LinkTierMeshHighRate,
			HealthFlags:      HealthFlags{ClockSyncLocked: true, CRSFLinkHealthy: true, CompanionTrunkHealthy: true},
			Domain:           DomainSurfaceBoat,
			CompanionMode:    ModeTeleopVelocity,
			ControlAuthority: AuthorityCompanionTeleop,
		},
	})
	if err != nil {
		t.Fatalf("EncodeVehicleHeartbeat: %v", err)
	}

	// Independent MAVLink v2 wire-byte oracle for #0 HEARTBEAT (CRC_EXTRA = 50, wire field order: custom_mode u32, type u8, autopilot u8, base_mode u8, system_status u8, mavlink_version u8).
	var wantHBPayload [9]byte
	binary.LittleEndian.PutUint32(wantHBPayload[0:4], hbMsg.CustomMode)
	wantHBPayload[4] = hbMsg.Type
	wantHBPayload[5] = hbMsg.Autopilot
	wantHBPayload[6] = hbMsg.BaseMode
	wantHBPayload[7] = hbMsg.SystemStatus
	wantHBPayload[8] = hbMsg.MAVLinkVersion

	var wantHBFrame []byte
	wantHBFrame = append(wantHBFrame,
		0xFD,    // V2 magic
		9,       // payload length (mavlink_version = 3 is non-zero, so no V2 truncation)
		0,       // incompat_flags
		0,       // compat_flags
		17,      // seq
		42,      // sysid
		1,       // compid
		0, 0, 0, // msgid = 0 (24-bit LE)
	)
	wantHBFrame = append(wantHBFrame, wantHBPayload[:]...)
	hbCRC := crc16MCRF4XX(wantHBFrame[1:], 50)
	wantHBFrame = binary.LittleEndian.AppendUint16(wantHBFrame, hbCRC)

	gotHBBytes, err := EncodeFrame(Frame{
		Sequence:    17,
		SystemID:    42,
		ComponentID: CompIDAutopilot1,
		Message:     hbMsg,
	})
	if err != nil {
		t.Fatalf("EncodeFrame(Heartbeat): %v", err)
	}
	if !bytes.Equal(gotHBBytes, wantHBFrame) {
		t.Fatalf("Heartbeat wire bytes = %x, want oracle %x", gotHBBytes, wantHBFrame)
	}

	cases := []struct {
		name string
		in   Frame
	}{
		{
			name: "#0 HEARTBEAT",
			in: Frame{
				Sequence:    0,
				SystemID:    1,
				ComponentID: CompIDAutopilot1,
				Message:     hbMsg,
			},
		},
		{
			name: "#1 SYS_STATUS (including v2 extended sensor bitmaps)",
			in: Frame{
				Sequence:    11,
				SystemID:    2,
				ComponentID: CompIDAutopilot1,
				Message: SysStatus{
					SensorsPresent:         0x0000FC1F,
					SensorsEnabled:         0x0000FC1F,
					SensorsHealth:          0x0000FC1F,
					Load:                   985,
					VoltageBattery:         16800,
					CurrentBattery:         1420,
					BatteryRemaining:       84,
					DropRateComm:           0,
					ErrorsComm:             3,
					ErrorsCount1:           1,
					ErrorsCount2:           1390,
					ErrorsCount3:           740,
					ErrorsCount4:           0,
					SensorsPresentExtended: 0x00000005,
					SensorsEnabledExtended: 0x00000005,
					SensorsHealthExtended:  0x00000001,
				},
			},
		},
		{
			name: "#31 ATTITUDE_QUATERNION (including v2 repr_offset_q)",
			in: Frame{
				Sequence:    31,
				SystemID:    12,
				ComponentID: CompIDAutopilot1,
				Message: AttitudeQuaternion{
					TimeBootMs:  124500,
					Q1:          0.70710677,
					Q2:          0.01,
					Q3:          -0.02,
					Q4:          0.70710677,
					Rollspeed:   0.05,
					Pitchspeed:  -0.03,
					Yawspeed:    0.22,
					ReprOffsetQ: [4]float32{1, 0, 0, 0},
				},
			},
		},
		{
			name: "#32 LOCAL_POSITION_NED (USV crab-angle drift)",
			in: Frame{
				Sequence:    32,
				SystemID:    77,
				ComponentID: CompIDAutopilot1,
				Message: LocalPositionNED{
					TimeBootMs: 124550,
					X:          48.25,
					Y:          -19.5,
					Z:          0.12,
					Vx:         3.1,
					Vy:         -0.85,
					Vz:         0.0,
				},
			},
		},
		{
			name: "#33 GLOBAL_POSITION_INT",
			in: Frame{
				Sequence:    33,
				SystemID:    108,
				ComponentID: CompIDAutopilot1,
				Message: GlobalPositionInt{
					TimeBootMs:  124600,
					Lat:         327157360,
					Lon:         -1171610870,
					Alt:         14250,
					RelativeAlt: 1200,
					Vx:          310,
					Vy:          -85,
					Vz:          0,
					Hdg:         27450,
				},
			},
		},
		{
			name: "#76 COMMAND_LONG",
			in: Frame{
				Sequence:    76,
				SystemID:    254,
				ComponentID: CompIDAutopilot1,
				Message: CommandLong{
					TargetSystem:    12,
					TargetComponent: CompIDAutopilot1,
					Command:         400, // MAV_CMD_COMPONENT_ARM_DISARM
					Confirmation:    0,
					Param1:          1.0,
					Param2:          0,
					Param3:          0,
					Param4:          0,
					Param5:          0,
					Param6:          0,
					Param7:          0,
				},
			},
		},
		{
			name: "#77 COMMAND_ACK (including v2 progress/result_param2/target IDs)",
			in: Frame{
				Sequence:    77,
				SystemID:    12,
				ComponentID: CompIDAutopilot1,
				Message: CommandAck{
					Command:         400,
					Result:          0, // MAV_RESULT_ACCEPTED
					Progress:        100,
					ResultParam2:    -7,
					TargetSystem:    254,
					TargetComponent: CompIDAutopilot1,
				},
			},
		},
		{
			name: "#84 SET_POSITION_TARGET_LOCAL_NED (type_mask 0x07C7 velocity + yaw_rate)",
			in: Frame{
				Sequence:    84,
				SystemID:    254,
				ComponentID: CompIDAutopilot1,
				Message: SetPositionTargetLocalNED{
					TimeBootMs:      124650,
					TargetSystem:    77,
					TargetComponent: CompIDAutopilot1,
					CoordinateFrame: 1, // MAV_FRAME_LOCAL_NED
					TypeMask:        0x07C7,
					X:               0,
					Y:               0,
					Z:               0,
					Vx:              2.5,
					Vy:              -0.4,
					Vz:              0.0,
					Afx:             0,
					Afy:             0,
					Afz:             0,
					Yaw:             0,
					YawRate:         0.35,
				},
			},
		},
		{
			name: "#253 STATUSTEXT (50-byte exact boundary + chunk metadata)",
			in: Frame{
				Sequence:    253,
				SystemID:    254,
				ComponentID: CompIDAutopilot1,
				Message: StatusText{
					Severity: 4, // MAV_SEVERITY_WARNING
					Text:     strings.Repeat("X", MaxStatusTextBytes),
					ID:       9,
					ChunkSeq: 1,
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wire, err := EncodeFrame(tc.in)
			if err != nil {
				t.Fatalf("EncodeFrame: %v", err)
			}
			if len(wire) < 12 || wire[0] != V2MagicByte {
				t.Fatalf("wire frame invalid header: %x", wire)
			}

			decoded, err := DecodeFrame(wire)
			if err != nil {
				t.Fatalf("DecodeFrame: %v", err)
			}
			if !framesEqualBitwise(decoded, tc.in) {
				t.Fatalf("round-trip mismatch:\ngot:  %+v\nwant: %+v", decoded, tc.in)
			}
		})
	}
}

// spec: mavlink-ingest / Clean-room common.xml MAVLink v2 frame codec and zero-GPLv3 dependency guard
func TestFrameCodecErrorPaths(t *testing.T) {
	validWire, err := EncodeFrame(Frame{
		Sequence:    5,
		SystemID:    1,
		ComponentID: CompIDAutopilot1,
		Message: LocalPositionNED{
			TimeBootMs: 500,
			X:          1.0,
			Y:          2.0,
			Z:          -3.0,
		},
	})
	if err != nil {
		t.Fatalf("EncodeFrame baseline: %v", err)
	}

	// 1. Empty slice.
	if _, err := DecodeFrame(nil); !errors.Is(err, ErrInvalidFrame) {
		t.Fatalf("DecodeFrame(nil) err = %v, want ErrInvalidFrame", err)
	}

	// 2. Legacy MAVLink v1 (0xFE) magic and arbitrary non-v2 magic.
	v1Packet := []byte{V1MagicByte, 9, 0, 1, 1, 0, 0, 0, 0, 0, 2, 0, 1, 4, 3, 0x00, 0x00}
	if _, err := DecodeFrame(v1Packet); !errors.Is(err, ErrNonV2Frame) {
		t.Fatalf("DecodeFrame(v1 0xFE) err = %v, want ErrNonV2Frame", err)
	}
	if _, err := DecodeFrame([]byte{0x42, 0x00}); !errors.Is(err, ErrNonV2Frame) {
		t.Fatalf("DecodeFrame(0x42) err = %v, want ErrNonV2Frame", err)
	}

	// 3. Truncated packets at every cut point.
	for cut := 1; cut < len(validWire); cut++ {
		if _, err := DecodeFrame(validWire[:cut]); !errors.Is(err, ErrInvalidFrame) {
			t.Fatalf("DecodeFrame(truncated len=%d) err = %v, want ErrInvalidFrame", cut, err)
		}
	}

	// 4. Corrupted X.25 CRC byte.
	badCRC := bytes.Clone(validWire)
	badCRC[len(badCRC)-1] ^= 0xFF
	if _, err := DecodeFrame(badCRC); !errors.Is(err, ErrBadChecksum) {
		t.Fatalf("DecodeFrame(corrupted CRC) err = %v, want ErrBadChecksum", err)
	}

	// 5. Trailing unread bytes after valid frame.
	withTrailing := append(bytes.Clone(validWire), 0x99)
	if _, err := DecodeFrame(withTrailing); !errors.Is(err, ErrInvalidFrame) {
		t.Fatalf("DecodeFrame(trailing byte) err = %v, want ErrInvalidFrame", err)
	}

	// 6. Unverified V2 signed incompatibility flag (0x01).
	signedPacket := []byte{
		V2MagicByte, 0, 0x01, 0, 1, 1, 1, 0, 0, 0,
		0x00, 0x00, // checksum
		0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, // 13-byte signature trailer
	}
	if _, err := DecodeFrame(signedPacket); !errors.Is(err, ErrInvalidFrame) {
		t.Fatalf("DecodeFrame(signed flag 0x01) err = %v, want ErrInvalidFrame", err)
	}

	// 7. Zero sysid or compid in V2 header with independently computed valid X.25 CRCs.
	zeroSysID := buildRawV2Packet(5, 0, CompIDAutopilot1, MsgIDHeartbeat, []byte{0x00}, 50)
	if _, err := DecodeFrame(zeroSysID); !errors.Is(err, ErrInvalidFrame) {
		t.Fatalf("DecodeFrame(valid-CRC sysid=0) err = %v, want ErrInvalidFrame", err)
	}
	zeroCompID := buildRawV2Packet(5, 1, 0, MsgIDHeartbeat, []byte{0x00}, 50)
	if _, err := DecodeFrame(zeroCompID); !errors.Is(err, ErrInvalidFrame) {
		t.Fatalf("DecodeFrame(valid-CRC compid=0) err = %v, want ErrInvalidFrame", err)
	}

	// 8. Unsupported and excluded legacy mission message IDs (#24 GPS_RAW_INT, #30 ATTITUDE, #37..#41, #70, #75, #9999).
	for _, msgID := range []uint32{24, 30, 37, 38, 39, 40, 41, 70, 75, 9999} {
		pkt := []byte{
			V2MagicByte,
			2,    // payload len
			0, 0, // flags
			1, 1, 1, // seq, sysid, compid
			byte(msgID), byte(msgID >> 8), byte(msgID >> 16),
			0xAA, 0xBB, // payload
			0x12, 0x34, // checksum
		}
		_, err := DecodeFrame(pkt)
		if !errors.Is(err, ErrUnsupportedMessage) {
			t.Fatalf("DecodeFrame(unsupported #%d) err = %v, want ErrUnsupportedMessage", msgID, err)
		}
		var decErr *DecodeError
		if !errors.As(err, &decErr) || decErr.MessageID != msgID {
			t.Fatalf("DecodeFrame(unsupported #%d) DecodeError = %+v, want MessageID=%d", msgID, decErr, msgID)
		}
	}

	// 9. EncodeFrame validation errors (including typed nil pointers for all 17 contract types).
	encodeRejects := []Frame{
		{SystemID: 0, ComponentID: 1, Message: Heartbeat{}},
		{SystemID: 1, ComponentID: 0, Message: Heartbeat{}},
		{SystemID: 1, ComponentID: 1, Message: nil},
		{SystemID: 1, ComponentID: 1, Message: (*Heartbeat)(nil)},
		{SystemID: 1, ComponentID: 1, Message: (*SysStatus)(nil)},
		{SystemID: 1, ComponentID: 1, Message: (*AttitudeQuaternion)(nil)},
		{SystemID: 1, ComponentID: 1, Message: (*LocalPositionNED)(nil)},
		{SystemID: 1, ComponentID: 1, Message: (*GlobalPositionInt)(nil)},
		{SystemID: 1, ComponentID: 1, Message: (*MissionCurrent)(nil)},
		{SystemID: 1, ComponentID: 1, Message: (*MissionRequestList)(nil)},
		{SystemID: 1, ComponentID: 1, Message: (*MissionCount)(nil)},
		{SystemID: 1, ComponentID: 1, Message: (*MissionClearAll)(nil)},
		{SystemID: 1, ComponentID: 1, Message: (*MissionItemReached)(nil)},
		{SystemID: 1, ComponentID: 1, Message: (*MissionAck)(nil)},
		{SystemID: 1, ComponentID: 1, Message: (*MissionRequestInt)(nil)},
		{SystemID: 1, ComponentID: 1, Message: (*MissionItemInt)(nil)},
		{SystemID: 1, ComponentID: 1, Message: (*CommandLong)(nil)},
		{SystemID: 1, ComponentID: 1, Message: (*CommandAck)(nil)},
		{SystemID: 1, ComponentID: 1, Message: (*SetPositionTargetLocalNED)(nil)},
		{SystemID: 1, ComponentID: 1, Message: (*StatusText)(nil)},
		{SystemID: 1, ComponentID: 1, Message: StatusText{Severity: 3, Text: strings.Repeat("A", MaxStatusTextBytes+1)}},
		{SystemID: 1, ComponentID: 1, Message: StatusText{Severity: 3, Text: "bad\x00nul"}},
	}
	for i, bad := range encodeRejects {
		if _, err := EncodeFrame(bad); !errors.Is(err, ErrInvalidFrame) {
			t.Fatalf("EncodeFrame(invalid[%d]) err = %v, want ErrInvalidFrame", i, err)
		}
	}
}

func buildRawV2Packet(seq, sysid, compid uint8, msgID uint32, payload []byte, crcExtra byte) []byte {
	pkt := make([]byte, 0, 12+len(payload))
	pkt = append(pkt,
		V2MagicByte,
		byte(len(payload)),
		0, 0, // incompat_flags, compat_flags
		seq,
		sysid,
		compid,
		byte(msgID), byte(msgID>>8), byte(msgID>>16),
	)
	pkt = append(pkt, payload...)
	crc := crc16MCRF4XX(pkt[1:], crcExtra)
	return binary.LittleEndian.AppendUint16(pkt, crc)
}

// spec: mavlink-ingest / Clean-room common.xml MAVLink v2 frame codec and zero-GPLv3 dependency guard
func TestFrameCodecPayloadTruncationBoundaryAndPointerMessages(t *testing.T) {
	specs := []struct {
		msgID    uint32
		crcExtra byte
		maxLen   int
		zeroVal  Message
		zeroPtr  Message
		sampleV  Message
		sampleP  Message
	}{
		{
			msgID: MsgIDHeartbeat, crcExtra: 50, maxLen: 9,
			zeroVal: Heartbeat{}, zeroPtr: &Heartbeat{},
			sampleV: Heartbeat{Type: MAVTypeGroundRover, BaseMode: ModeFlagCustomModeEnabled, CustomMode: 0xB1001001, MAVLinkVersion: 3},
			sampleP: &Heartbeat{Type: MAVTypeGroundRover, BaseMode: ModeFlagCustomModeEnabled, CustomMode: 0xB1001001, MAVLinkVersion: 3},
		},
		{
			msgID: MsgIDSysStatus, crcExtra: 124, maxLen: 43,
			zeroVal: SysStatus{}, zeroPtr: &SysStatus{},
			sampleV: SysStatus{Load: 450, VoltageBattery: 16200, ErrorsComm: 2},
			sampleP: &SysStatus{Load: 450, VoltageBattery: 16200, ErrorsComm: 2},
		},
		{
			msgID: MsgIDAttitudeQuaternion, crcExtra: 246, maxLen: 48,
			zeroVal: AttitudeQuaternion{}, zeroPtr: &AttitudeQuaternion{},
			sampleV: AttitudeQuaternion{TimeBootMs: 42, Q1: 1, Rollspeed: 0.25},
			sampleP: &AttitudeQuaternion{TimeBootMs: 42, Q1: 1, Rollspeed: 0.25},
		},
		{
			msgID: MsgIDLocalPositionNED, crcExtra: 185, maxLen: 28,
			zeroVal: LocalPositionNED{}, zeroPtr: &LocalPositionNED{},
			sampleV: LocalPositionNED{TimeBootMs: 99, X: 3.5, Y: -1.25, Z: -10.0, Vx: 1.5},
			sampleP: &LocalPositionNED{TimeBootMs: 99, X: 3.5, Y: -1.25, Z: -10.0, Vx: 1.5},
		},
		{
			msgID: MsgIDGlobalPositionInt, crcExtra: 104, maxLen: 28,
			zeroVal: GlobalPositionInt{}, zeroPtr: &GlobalPositionInt{},
			sampleV: GlobalPositionInt{TimeBootMs: 120, Lat: 377749000, Lon: -1224194000, Alt: 15000, Hdg: 18000},
			sampleP: &GlobalPositionInt{TimeBootMs: 120, Lat: 377749000, Lon: -1224194000, Alt: 15000, Hdg: 18000},
		},
		{
			msgID: MsgIDMissionCurrent, crcExtra: 28, maxLen: 18,
			zeroVal: MissionCurrent{}, zeroPtr: &MissionCurrent{},
			sampleV: MissionCurrent{Seq: 0, Total: MissionCurrentEmptyTotal, MissionState: MissionStateNoMission, RallyPointsID: 7},
			sampleP: &MissionCurrent{Seq: 0, Total: MissionCurrentEmptyTotal, MissionState: MissionStateNoMission, RallyPointsID: 7},
		},
		{
			msgID: MsgIDMissionRequestList, crcExtra: 132, maxLen: 3,
			zeroVal: MissionRequestList{}, zeroPtr: &MissionRequestList{},
			sampleV: MissionRequestList{TargetSystem: 2, TargetComponent: 1, MissionType: MAVMissionTypeFence},
			sampleP: &MissionRequestList{TargetSystem: 2, TargetComponent: 1, MissionType: MAVMissionTypeFence},
		},
		{
			msgID: MsgIDMissionCount, crcExtra: 221, maxLen: 9,
			zeroVal: MissionCount{}, zeroPtr: &MissionCount{},
			sampleV: MissionCount{Count: 128, TargetSystem: 2, TargetComponent: 1, MissionType: MAVMissionTypeMission, OpaqueID: 0x01020304},
			sampleP: &MissionCount{Count: 128, TargetSystem: 2, TargetComponent: 1, MissionType: MAVMissionTypeMission, OpaqueID: 0x01020304},
		},
		{
			msgID: MsgIDMissionClearAll, crcExtra: 232, maxLen: 3,
			zeroVal: MissionClearAll{}, zeroPtr: &MissionClearAll{},
			sampleV: MissionClearAll{TargetSystem: 2, TargetComponent: 1, MissionType: MAVMissionTypeRally},
			sampleP: &MissionClearAll{TargetSystem: 2, TargetComponent: 1, MissionType: MAVMissionTypeRally},
		},
		{
			msgID: MsgIDMissionItemReached, crcExtra: 11, maxLen: 2,
			zeroVal: MissionItemReached{}, zeroPtr: &MissionItemReached{},
			sampleV: MissionItemReached{Seq: 127},
			sampleP: &MissionItemReached{Seq: 127},
		},
		{
			msgID: MsgIDMissionAck, crcExtra: 153, maxLen: 8,
			zeroVal: MissionAck{}, zeroPtr: &MissionAck{},
			sampleV: MissionAck{TargetSystem: 255, TargetComponent: 190, Type: MAVMissionOperationCancelled, OpaqueID: 99},
			sampleP: &MissionAck{TargetSystem: 255, TargetComponent: 190, Type: MAVMissionOperationCancelled, OpaqueID: 99},
		},
		{
			msgID: MsgIDMissionRequestInt, crcExtra: 196, maxLen: 5,
			zeroVal: MissionRequestInt{}, zeroPtr: &MissionRequestInt{},
			sampleV: MissionRequestInt{Seq: 4, TargetSystem: 255, TargetComponent: 190, MissionType: MAVMissionTypeMission},
			sampleP: &MissionRequestInt{Seq: 4, TargetSystem: 255, TargetComponent: 190, MissionType: MAVMissionTypeMission},
		},
		{
			msgID: MsgIDMissionItemInt, crcExtra: 38, maxLen: 38,
			zeroVal: MissionItemInt{}, zeroPtr: &MissionItemInt{},
			sampleV: MissionItemInt{Param2: 2.5, Param4: float32(math.NaN()), X: 377749000, Y: -1224194000, Z: 10.5, Seq: 3, Command: MAVCmdNavWaypoint, TargetSystem: 2, TargetComponent: 1, Frame: MAVFrameGlobalRelativeAltInt, Autocontinue: 1},
			sampleP: &MissionItemInt{Param2: 2.5, Param4: float32(math.NaN()), X: 377749000, Y: -1224194000, Z: 10.5, Seq: 3, Command: MAVCmdNavWaypoint, TargetSystem: 2, TargetComponent: 1, Frame: MAVFrameGlobalRelativeAltInt, Autocontinue: 1},
		},
		{
			msgID: MsgIDCommandLong, crcExtra: 152, maxLen: 33,
			zeroVal: CommandLong{}, zeroPtr: &CommandLong{},
			sampleV: CommandLong{TargetSystem: 1, TargetComponent: 1, Command: 400, Param1: 1},
			sampleP: &CommandLong{TargetSystem: 1, TargetComponent: 1, Command: 400, Param1: 1},
		},
		{
			msgID: MsgIDCommandAck, crcExtra: 143, maxLen: 10,
			zeroVal: CommandAck{}, zeroPtr: &CommandAck{},
			sampleV: CommandAck{Command: 400, Result: 0, Progress: 100, TargetSystem: 255, TargetComponent: 190},
			sampleP: &CommandAck{Command: 400, Result: 0, Progress: 100, TargetSystem: 255, TargetComponent: 190},
		},
		{
			msgID: MsgIDSetPositionTargetLocalNED, crcExtra: 143, maxLen: 53,
			zeroVal: SetPositionTargetLocalNED{}, zeroPtr: &SetPositionTargetLocalNED{},
			sampleV: SetPositionTargetLocalNED{TargetSystem: 2, TargetComponent: 1, CoordinateFrame: 1, TypeMask: 0x07C7, Vx: 2.0, YawRate: 0.1},
			sampleP: &SetPositionTargetLocalNED{TargetSystem: 2, TargetComponent: 1, CoordinateFrame: 1, TypeMask: 0x07C7, Vx: 2.0, YawRate: 0.1},
		},
		{
			msgID: MsgIDStatusText, crcExtra: 83, maxLen: 54,
			zeroVal: StatusText{}, zeroPtr: &StatusText{},
			sampleV: StatusText{Severity: 4, Text: "deadman clamped"},
			sampleP: &StatusText{Severity: 4, Text: "deadman clamped"},
		},
	}

	for _, tc := range specs {
		// 1. 0-byte empty wire payload with valid X.25 CRC MUST be rejected with ErrInvalidFrame.
		emptyWire := buildRawV2Packet(9, 1, CompIDAutopilot1, tc.msgID, nil, tc.crcExtra)
		if len(emptyWire) != 12 {
			t.Fatalf("msg #%d emptyWire len = %d, want 12", tc.msgID, len(emptyWire))
		}
		_, err := DecodeFrame(emptyWire)
		if !errors.Is(err, ErrInvalidFrame) {
			t.Fatalf("msg #%d DecodeFrame(0-byte payload) err = %v, want ErrInvalidFrame", tc.msgID, err)
		}
		var decErr *DecodeError
		if !errors.As(err, &decErr) || decErr.MessageID != tc.msgID {
			t.Fatalf("msg #%d DecodeError = %+v, want MessageID=%d", tc.msgID, decErr, tc.msgID)
		}

		// 2. 1-byte all-zero wire payload ([0x00], 13 bytes total) with valid X.25 CRC MUST succeed
		// and match EncodeFrame on both value and pointer zero structs.
		oneZeroWire := buildRawV2Packet(9, 1, CompIDAutopilot1, tc.msgID, []byte{0x00}, tc.crcExtra)
		if len(oneZeroWire) != 13 {
			t.Fatalf("msg #%d oneZeroWire len = %d, want 13", tc.msgID, len(oneZeroWire))
		}
		decodedZero, err := DecodeFrame(oneZeroWire)
		if err != nil {
			t.Fatalf("msg #%d DecodeFrame(1-byte zero payload): %v", tc.msgID, err)
		}
		wantZeroFrame := Frame{Sequence: 9, SystemID: 1, ComponentID: CompIDAutopilot1, Message: tc.zeroVal}
		if !framesEqualBitwise(decodedZero, wantZeroFrame) {
			t.Fatalf("msg #%d decoded 1-byte zero = %+v, want %+v", tc.msgID, decodedZero, wantZeroFrame)
		}

		encZeroVal, err := EncodeFrame(wantZeroFrame)
		if err != nil {
			t.Fatalf("msg #%d EncodeFrame(zeroVal): %v", tc.msgID, err)
		}
		encZeroPtr, err := EncodeFrame(Frame{Sequence: 9, SystemID: 1, ComponentID: CompIDAutopilot1, Message: tc.zeroPtr})
		if err != nil {
			t.Fatalf("msg #%d EncodeFrame(zeroPtr): %v", tc.msgID, err)
		}
		if !bytes.Equal(encZeroVal, oneZeroWire) || !bytes.Equal(encZeroPtr, oneZeroWire) {
			t.Fatalf("msg #%d zero wire mismatch: val=%x ptr=%x oracle=%x", tc.msgID, encZeroVal, encZeroPtr, oneZeroWire)
		}

		// 3. Populated value and pointer Message forms produce byte-identical wire packets and decode identically.
		encSampleVal, err := EncodeFrame(Frame{Sequence: 21, SystemID: 3, ComponentID: CompIDAutopilot1, Message: tc.sampleV})
		if err != nil {
			t.Fatalf("msg #%d EncodeFrame(sampleV): %v", tc.msgID, err)
		}
		encSamplePtr, err := EncodeFrame(Frame{Sequence: 21, SystemID: 3, ComponentID: CompIDAutopilot1, Message: tc.sampleP})
		if err != nil {
			t.Fatalf("msg #%d EncodeFrame(sampleP): %v", tc.msgID, err)
		}
		if !bytes.Equal(encSampleVal, encSamplePtr) {
			t.Fatalf("msg #%d value vs pointer wire bytes differ: val=%x ptr=%x", tc.msgID, encSampleVal, encSamplePtr)
		}
		decSample, err := DecodeFrame(encSamplePtr)
		if err != nil {
			t.Fatalf("msg #%d DecodeFrame(encSamplePtr): %v", tc.msgID, err)
		}
		if !framesEqualBitwise(decSample, Frame{Sequence: 21, SystemID: 3, ComponentID: CompIDAutopilot1, Message: tc.sampleV}) {
			t.Fatalf("msg #%d pointer round-trip mismatch: got %+v", tc.msgID, decSample)
		}

		// 4. Exact Full v2 Len wire payload succeeds while maxLen+1 payload with valid X.25 CRC MUST fail with ErrInvalidFrame.
		fullZeroWire := buildRawV2Packet(11, 1, CompIDAutopilot1, tc.msgID, make([]byte, tc.maxLen), tc.crcExtra)
		decFullZero, err := DecodeFrame(fullZeroWire)
		if err != nil {
			t.Fatalf("msg #%d DecodeFrame(exact maxLen=%d): %v", tc.msgID, tc.maxLen, err)
		}
		if !framesEqualBitwise(decFullZero, Frame{Sequence: 11, SystemID: 1, ComponentID: CompIDAutopilot1, Message: tc.zeroVal}) {
			t.Fatalf("msg #%d exact maxLen decode = %+v, want zeroVal", tc.msgID, decFullZero)
		}
		overlongPayload := make([]byte, tc.maxLen+1)
		overlongPayload[tc.maxLen] = 0x5A
		overlongWire := buildRawV2Packet(12, 1, CompIDAutopilot1, tc.msgID, overlongPayload, tc.crcExtra)
		_, err = DecodeFrame(overlongWire)
		if !errors.Is(err, ErrInvalidFrame) {
			t.Fatalf("msg #%d DecodeFrame(overlong len=%d > %d) err = %v, want ErrInvalidFrame", tc.msgID, tc.maxLen+1, tc.maxLen, err)
		}
		if !errors.As(err, &decErr) || decErr.MessageID != tc.msgID {
			t.Fatalf("msg #%d overlong DecodeError = %+v, want MessageID=%d", tc.msgID, decErr, tc.msgID)
		}
	}
}

// spec: mavlink-ingest / Clean-room common.xml MAVLink v2 frame codec and zero-GPLv3 dependency guard
func TestMissionMessagesIndependentWireOraclesAndConstants(t *testing.T) {
	// Independent literal checks for MIT common.xml mission enums and command/frame constants.
	if MAVCmdNavWaypoint != 16 || MAVCmdDoPauseContinue != 193 || MAVCmdDoSetMissionCurrent != 224 || MAVCmdMissionStart != 300 {
		t.Fatalf("mission MAV_CMD constants = (%d,%d,%d,%d), want (16,193,224,300)",
			MAVCmdNavWaypoint, MAVCmdDoPauseContinue, MAVCmdDoSetMissionCurrent, MAVCmdMissionStart)
	}
	if MAVFrameGlobalInt != 5 || MAVFrameGlobalRelativeAltInt != 6 || MAVResultFailed != 4 {
		t.Fatalf("frame/result constants = (%d,%d,%d), want (5,6,4)", MAVFrameGlobalInt, MAVFrameGlobalRelativeAltInt, MAVResultFailed)
	}
	if MAVMissionTypeMission != 0 || MAVMissionTypeFence != 1 || MAVMissionTypeRally != 2 || MAVMissionTypeAll != 255 {
		t.Fatalf("MAV_MISSION_TYPE constants mismatch")
	}
	if MAVMissionAccepted != 0 || MAVMissionError != 1 || MAVMissionUnsupportedFrame != 2 || MAVMissionUnsupported != 3 ||
		MAVMissionNoSpace != 4 || MAVMissionInvalid != 5 || MAVMissionInvalidParam1 != 6 || MAVMissionInvalidParam2 != 7 ||
		MAVMissionInvalidParam3 != 8 || MAVMissionInvalidParam4 != 9 || MAVMissionInvalidParam5X != 10 || MAVMissionInvalidParam6Y != 11 ||
		MAVMissionInvalidParam7 != 12 || MAVMissionInvalidSequence != 13 || MAVMissionDenied != 14 || MAVMissionOperationCancelled != 15 {
		t.Fatalf("MAV_MISSION_RESULT constants mismatch")
	}
	if MissionStateUnknown != 0 || MissionStateNoMission != 1 || MissionStateNotStarted != 2 ||
		MissionStateActive != 3 || MissionStatePaused != 4 || MissionStateComplete != 5 || MissionCurrentEmptyTotal != 65535 {
		t.Fatalf("MISSION_STATE / empty total constants mismatch")
	}

	nanBits := uint32(0x7fc00123)
	nanVal := math.Float32frombits(nanBits)

	// Hand-built little-endian MAVLink v2 payload + independent X.25 CRC_EXTRA golden vectors
	// matching MIT common.xml @ b864fb4d6da1ca9edf41ca23669e9a1b5543329c (§ 1.1–1.2).
	var curFull [18]byte
	binary.LittleEndian.PutUint16(curFull[0:2], 3)
	binary.LittleEndian.PutUint16(curFull[2:4], 12)
	curFull[4] = MissionStateActive
	curFull[5] = 0
	binary.LittleEndian.PutUint32(curFull[6:10], 0x11223344)
	binary.LittleEndian.PutUint32(curFull[10:14], 0x55667788)
	binary.LittleEndian.PutUint32(curFull[14:18], 0x99AABBCC)

	var curNoMission [5]byte // trimmed from 18 B to 5 B because bytes 5..18 are 0x00
	binary.LittleEndian.PutUint16(curNoMission[0:2], 0)
	binary.LittleEndian.PutUint16(curNoMission[2:4], 65535)
	curNoMission[4] = MissionStateNoMission

	var cntFull [9]byte
	binary.LittleEndian.PutUint16(cntFull[0:2], 64)
	cntFull[2] = 2
	cntFull[3] = 1
	cntFull[4] = MAVMissionTypeMission
	binary.LittleEndian.PutUint32(cntFull[5:9], 0xCAFEBABE)

	var ackFull [8]byte
	ackFull[0] = 255
	ackFull[1] = 190
	ackFull[2] = MAVMissionOperationCancelled
	ackFull[3] = MAVMissionTypeMission
	binary.LittleEndian.PutUint32(ackFull[4:8], 0x0A0B0C0D)

	var reqIntTrimmed [4]byte // mission_type == 0 trims 5 B -> 4 B
	binary.LittleEndian.PutUint16(reqIntTrimmed[0:2], 19)
	reqIntTrimmed[2] = 255
	reqIntTrimmed[3] = 190

	var itemFull [38]byte
	binary.LittleEndian.PutUint32(itemFull[0:4], math.Float32bits(0.0))
	binary.LittleEndian.PutUint32(itemFull[4:8], math.Float32bits(3.5))
	binary.LittleEndian.PutUint32(itemFull[8:12], math.Float32bits(0.0))
	binary.LittleEndian.PutUint32(itemFull[12:16], nanBits)
	binary.LittleEndian.PutUint32(itemFull[16:20], uint32(int32(377749123)))
	yNeg := int32(-1224194567)
	binary.LittleEndian.PutUint32(itemFull[20:24], uint32(yNeg))
	binary.LittleEndian.PutUint32(itemFull[24:28], math.Float32bits(14.25))
	binary.LittleEndian.PutUint16(itemFull[28:30], 7)
	binary.LittleEndian.PutUint16(itemFull[30:32], MAVCmdNavWaypoint)
	itemFull[32] = 2
	itemFull[33] = 1
	itemFull[34] = MAVFrameGlobalRelativeAltInt
	itemFull[35] = 0
	itemFull[36] = 1
	itemFull[37] = MAVMissionTypeFence // non-zero ext byte keeps full 38 B on wire

	oracles := []struct {
		name     string
		seq      uint8
		sysid    uint8
		compid   uint8
		msg      Message
		msgID    uint32
		crcExtra byte
		payload  []byte
	}{
		{
			name: "#42 MISSION_CURRENT full 18 B",
			seq:  42, sysid: 2, compid: 1,
			msg:      MissionCurrent{Seq: 3, Total: 12, MissionState: MissionStateActive, MissionID: 0x11223344, FenceID: 0x55667788, RallyPointsID: 0x99AABBCC},
			msgID:    42,
			crcExtra: 28,
			payload:  curFull[:],
		},
		{
			name: "#42 MISSION_CURRENT NO_MISSION trimmed 5 B (total=65535)",
			seq:  43, sysid: 2, compid: 1,
			msg:      MissionCurrent{Seq: 0, Total: MissionCurrentEmptyTotal, MissionState: MissionStateNoMission},
			msgID:    42,
			crcExtra: 28,
			payload:  curNoMission[:],
		},
		{
			name: "#43 MISSION_REQUEST_LIST mission_type=0 trimmed to 2 B",
			seq:  44, sysid: 255, compid: 190,
			msg:      MissionRequestList{TargetSystem: 2, TargetComponent: 1, MissionType: MAVMissionTypeMission},
			msgID:    43,
			crcExtra: 132,
			payload:  []byte{2, 1},
		},
		{
			name: "#43 MISSION_REQUEST_LIST non-zero mission_type 3 B",
			seq:  45, sysid: 255, compid: 190,
			msg:      MissionRequestList{TargetSystem: 2, TargetComponent: 1, MissionType: MAVMissionTypeFence},
			msgID:    43,
			crcExtra: 132,
			payload:  []byte{2, 1, 1},
		},
		{
			name: "#44 MISSION_COUNT full 9 B",
			seq:  46, sysid: 255, compid: 190,
			msg:      MissionCount{Count: 64, TargetSystem: 2, TargetComponent: 1, MissionType: MAVMissionTypeMission, OpaqueID: 0xCAFEBABE},
			msgID:    44,
			crcExtra: 221,
			payload:  cntFull[:],
		},
		{
			name: "#45 MISSION_CLEAR_ALL trimmed 2 B and full 3 B",
			seq:  47, sysid: 255, compid: 190,
			msg:      MissionClearAll{TargetSystem: 3, TargetComponent: 1, MissionType: MAVMissionTypeRally},
			msgID:    45,
			crcExtra: 232,
			payload:  []byte{3, 1, 2},
		},
		{
			name: "#46 MISSION_ITEM_REACHED 2 B",
			seq:  48, sysid: 2, compid: 1,
			msg:      MissionItemReached{Seq: 0x0201},
			msgID:    46,
			crcExtra: 11,
			payload:  []byte{0x01, 0x02},
		},
		{
			name: "#47 MISSION_ACK full 8 B",
			seq:  49, sysid: 2, compid: 1,
			msg:      MissionAck{TargetSystem: 255, TargetComponent: 190, Type: MAVMissionOperationCancelled, MissionType: MAVMissionTypeMission, OpaqueID: 0x0A0B0C0D},
			msgID:    47,
			crcExtra: 153,
			payload:  ackFull[:],
		},
		{
			name: "#51 MISSION_REQUEST_INT trimmed 4 B",
			seq:  51, sysid: 2, compid: 1,
			msg:      MissionRequestInt{Seq: 19, TargetSystem: 255, TargetComponent: 190, MissionType: MAVMissionTypeMission},
			msgID:    51,
			crcExtra: 196,
			payload:  reqIntTrimmed[:],
		},
		{
			name: "#73 MISSION_ITEM_INT full 38 B with bitwise NaN param4",
			seq:  73, sysid: 255, compid: 190,
			msg: MissionItemInt{
				Param1: 0.0, Param2: 3.5, Param3: 0.0, Param4: nanVal,
				X: 377749123, Y: -1224194567, Z: 14.25,
				Seq: 7, Command: MAVCmdNavWaypoint, TargetSystem: 2, TargetComponent: 1,
				Frame: MAVFrameGlobalRelativeAltInt, Current: 0, Autocontinue: 1, MissionType: MAVMissionTypeFence,
			},
			msgID:    73,
			crcExtra: 38,
			payload:  itemFull[:],
		},
	}

	for _, tc := range oracles {
		t.Run(tc.name, func(t *testing.T) {
			wantWire := buildRawV2Packet(tc.seq, tc.sysid, tc.compid, tc.msgID, tc.payload, tc.crcExtra)
			inFrame := Frame{Sequence: tc.seq, SystemID: tc.sysid, ComponentID: tc.compid, Message: tc.msg}
			gotWire, err := EncodeFrame(inFrame)
			if err != nil {
				t.Fatalf("EncodeFrame: %v", err)
			}
			if !bytes.Equal(gotWire, wantWire) {
				t.Fatalf("wire bytes mismatch:\n got=%x\nwant=%x", gotWire, wantWire)
			}
			decoded, err := DecodeFrame(wantWire)
			if err != nil {
				t.Fatalf("DecodeFrame: %v", err)
			}
			if !framesEqualBitwise(decoded, inFrame) {
				t.Fatalf("decoded mismatch:\n got=%+v\nwant=%+v", decoded, inFrame)
			}
			if gotItem, isItem := decoded.Message.(MissionItemInt); isItem {
				if math.Float32bits(gotItem.Param4) != nanBits {
					t.Fatalf("Param4 NaN payload bits = 0x%08x, want 0x%08x", math.Float32bits(gotItem.Param4), nanBits)
				}
			}
		})
	}
}

// spec: mavlink-ingest / Clean-room common.xml MAVLink v2 frame codec and zero-GPLv3 dependency guard
func FuzzDecodeFrame(f *testing.F) {
	seedMessages := []Message{
		Heartbeat{Type: MAVTypeQuadrotor, Autopilot: AutopilotGeneric, BaseMode: ModeFlagCustomModeEnabled, CustomMode: 0xB1000000, MAVLinkVersion: MAVLinkVersionV2},
		SysStatus{Load: 500, VoltageBattery: 14800, ErrorsComm: 1},
		AttitudeQuaternion{TimeBootMs: 10, Q1: 1},
		LocalPositionNED{TimeBootMs: 20, X: 1, Vy: -2},
		GlobalPositionInt{TimeBootMs: 30, Lat: 100, Lon: -200, Hdg: 9000},
		MissionCurrent{Seq: 0, Total: MissionCurrentEmptyTotal, MissionState: MissionStateNoMission},
		MissionRequestList{TargetSystem: 2, TargetComponent: 1, MissionType: MAVMissionTypeMission},
		MissionCount{Count: 4, TargetSystem: 2, TargetComponent: 1, MissionType: MAVMissionTypeMission},
		MissionClearAll{TargetSystem: 2, TargetComponent: 1, MissionType: MAVMissionTypeMission},
		MissionItemReached{Seq: 2},
		MissionAck{TargetSystem: 255, TargetComponent: 190, Type: MAVMissionAccepted},
		MissionRequestInt{Seq: 1, TargetSystem: 255, TargetComponent: 190},
		MissionItemInt{Param2: 2.0, Param4: float32(math.NaN()), X: 377749000, Y: -1224194000, Seq: 1, Command: MAVCmdNavWaypoint, TargetSystem: 2, TargetComponent: 1, Frame: MAVFrameGlobalRelativeAltInt, Autocontinue: 1},
		CommandLong{TargetSystem: 1, TargetComponent: 1, Command: 400, Param1: 1},
		CommandAck{Command: 400, Result: 0, Progress: 100},
		SetPositionTargetLocalNED{TargetSystem: 1, TargetComponent: 1, CoordinateFrame: 1, TypeMask: 0x07C7, Vx: 1.5},
		StatusText{Severity: 6, Text: "bbnav trunk locked"},
	}
	for i, msg := range seedMessages {
		wire, err := EncodeFrame(Frame{Sequence: uint8(i), SystemID: 1, ComponentID: 1, Message: msg})
		if err != nil {
			f.Fatalf("seed EncodeFrame(%d): %v", i, err)
		}
		f.Add(wire)
	}
	f.Add([]byte{})
	f.Add([]byte{0xFE, 0x09, 0x00, 0x01, 0x01, 0x00})
	f.Add([]byte{0xFD, 0x01, 0x00, 0x00, 0x01, 0x01, 0x01, 0x18, 0x00, 0x00, 0x01, 0x00, 0x00})

	f.Fuzz(func(t *testing.T, raw []byte) {
		decoded, err := DecodeFrame(raw)
		if err != nil {
			var decErr *DecodeError
			if !errors.As(err, &decErr) {
				t.Fatalf("DecodeFrame error %T is not *DecodeError: %v", err, err)
			}
			return
		}
		reencoded, err := EncodeFrame(decoded)
		if err != nil {
			t.Fatalf("EncodeFrame(%+v) failed on decoded frame: %v", decoded, err)
		}
		redecoded, err := DecodeFrame(reencoded)
		if err != nil {
			t.Fatalf("DecodeFrame(reencoded) failed: %v", err)
		}
		if !framesEqualBitwise(redecoded, decoded) {
			t.Fatalf("round-trip mismatch:\ngot:  %+v\nwant: %+v", redecoded, decoded)
		}
	})
}

func framesEqualBitwise(a, b Frame) bool {
	if a.Sequence != b.Sequence || a.SystemID != b.SystemID || a.ComponentID != b.ComponentID {
		return false
	}
	switch ma := a.Message.(type) {
	case Heartbeat:
		mb, ok := b.Message.(Heartbeat)
		return ok && ma == mb
	case SysStatus:
		mb, ok := b.Message.(SysStatus)
		return ok && ma == mb
	case AttitudeQuaternion:
		mb, ok := b.Message.(AttitudeQuaternion)
		return ok && ma.TimeBootMs == mb.TimeBootMs &&
			f32Eq(ma.Q1, mb.Q1) && f32Eq(ma.Q2, mb.Q2) && f32Eq(ma.Q3, mb.Q3) && f32Eq(ma.Q4, mb.Q4) &&
			f32Eq(ma.Rollspeed, mb.Rollspeed) && f32Eq(ma.Pitchspeed, mb.Pitchspeed) && f32Eq(ma.Yawspeed, mb.Yawspeed) &&
			f32Eq(ma.ReprOffsetQ[0], mb.ReprOffsetQ[0]) && f32Eq(ma.ReprOffsetQ[1], mb.ReprOffsetQ[1]) &&
			f32Eq(ma.ReprOffsetQ[2], mb.ReprOffsetQ[2]) && f32Eq(ma.ReprOffsetQ[3], mb.ReprOffsetQ[3])
	case LocalPositionNED:
		mb, ok := b.Message.(LocalPositionNED)
		return ok && ma.TimeBootMs == mb.TimeBootMs &&
			f32Eq(ma.X, mb.X) && f32Eq(ma.Y, mb.Y) && f32Eq(ma.Z, mb.Z) &&
			f32Eq(ma.Vx, mb.Vx) && f32Eq(ma.Vy, mb.Vy) && f32Eq(ma.Vz, mb.Vz)
	case GlobalPositionInt:
		mb, ok := b.Message.(GlobalPositionInt)
		return ok && ma == mb
	case MissionCurrent:
		mb, ok := b.Message.(MissionCurrent)
		return ok && ma == mb
	case MissionRequestList:
		mb, ok := b.Message.(MissionRequestList)
		return ok && ma == mb
	case MissionCount:
		mb, ok := b.Message.(MissionCount)
		return ok && ma == mb
	case MissionClearAll:
		mb, ok := b.Message.(MissionClearAll)
		return ok && ma == mb
	case MissionItemReached:
		mb, ok := b.Message.(MissionItemReached)
		return ok && ma == mb
	case MissionAck:
		mb, ok := b.Message.(MissionAck)
		return ok && ma == mb
	case MissionRequestInt:
		mb, ok := b.Message.(MissionRequestInt)
		return ok && ma == mb
	case MissionItemInt:
		mb, ok := b.Message.(MissionItemInt)
		return ok && ma.X == mb.X && ma.Y == mb.Y &&
			ma.Seq == mb.Seq && ma.Command == mb.Command &&
			ma.TargetSystem == mb.TargetSystem && ma.TargetComponent == mb.TargetComponent &&
			ma.Frame == mb.Frame && ma.Current == mb.Current &&
			ma.Autocontinue == mb.Autocontinue && ma.MissionType == mb.MissionType &&
			f32Eq(ma.Param1, mb.Param1) && f32Eq(ma.Param2, mb.Param2) &&
			f32Eq(ma.Param3, mb.Param3) && f32Eq(ma.Param4, mb.Param4) &&
			f32Eq(ma.Z, mb.Z)
	case CommandLong:
		mb, ok := b.Message.(CommandLong)
		return ok && ma.TargetSystem == mb.TargetSystem && ma.TargetComponent == mb.TargetComponent &&
			ma.Command == mb.Command && ma.Confirmation == mb.Confirmation &&
			f32Eq(ma.Param1, mb.Param1) && f32Eq(ma.Param2, mb.Param2) && f32Eq(ma.Param3, mb.Param3) &&
			f32Eq(ma.Param4, mb.Param4) && f32Eq(ma.Param5, mb.Param5) && f32Eq(ma.Param6, mb.Param6) &&
			f32Eq(ma.Param7, mb.Param7)
	case CommandAck:
		mb, ok := b.Message.(CommandAck)
		return ok && ma == mb
	case SetPositionTargetLocalNED:
		mb, ok := b.Message.(SetPositionTargetLocalNED)
		return ok && ma.TimeBootMs == mb.TimeBootMs && ma.TargetSystem == mb.TargetSystem &&
			ma.TargetComponent == mb.TargetComponent && ma.CoordinateFrame == mb.CoordinateFrame &&
			ma.TypeMask == mb.TypeMask &&
			f32Eq(ma.X, mb.X) && f32Eq(ma.Y, mb.Y) && f32Eq(ma.Z, mb.Z) &&
			f32Eq(ma.Vx, mb.Vx) && f32Eq(ma.Vy, mb.Vy) && f32Eq(ma.Vz, mb.Vz) &&
			f32Eq(ma.Afx, mb.Afx) && f32Eq(ma.Afy, mb.Afy) && f32Eq(ma.Afz, mb.Afz) &&
			f32Eq(ma.Yaw, mb.Yaw) && f32Eq(ma.YawRate, mb.YawRate)
	case StatusText:
		mb, ok := b.Message.(StatusText)
		return ok && ma == mb
	default:
		return false
	}
}

func f32Eq(a, b float32) bool {
	if math.IsNaN(float64(a)) && math.IsNaN(float64(b)) {
		return true
	}
	return math.Float32bits(a) == math.Float32bits(b)
}
