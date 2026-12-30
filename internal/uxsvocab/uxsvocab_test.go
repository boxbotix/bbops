package uxsvocab

import (
	"encoding/json"
	"math"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/payloadregistry"
	semtypes "github.com/c360studio/semengine/pkg/types"
	"github.com/c360studio/semengine/vocabulary"
)

// spec: mavlink-ingest / UXS consumer vocabulary pack and ADR-102 vehicle entity identity
func TestVocabularyPackAndPredicates(t *testing.T) {
	wantPredicates := []struct {
		name     string
		dataType string
	}{
		{name: "uxs.domain.kind", dataType: "string"},
		{name: "uxs.authority.state", dataType: "string"},
		{name: "uxs.mode.companion", dataType: "string"},
		{name: "uxs.link.tier", dataType: "string"},
		{name: "uxs.health.armed", dataType: "bool"},
		{name: "uxs.health.flags", dataType: "json"},
		{name: "uxs.health.failsafes", dataType: "int"},
		{name: "uxs.health.crcerrors", dataType: "int"},
		{name: "uxs.health.loopdtus", dataType: "int"},
		{name: "uxs.health.maxloopdtus", dataType: "int"},
		{name: "uxs.health.rttus", dataType: "int"},
		{name: "uxs.attitude.quaternion", dataType: "json"},
		{name: "uxs.attitude.rates", dataType: "json"},
		{name: "uxs.kinematics.ned", dataType: "json"},
		{name: "uxs.kinematics.vx", dataType: "float"},
		{name: "uxs.kinematics.vy", dataType: "float"},
		{name: "uxs.kinematics.vz", dataType: "float"},
		{name: "uxs.kinematics.headingdeg", dataType: "float"},
		{name: "uxs.mission.state", dataType: "string"},
		{name: "uxs.mission.seq", dataType: "int"},
		{name: "uxs.mission.total", dataType: "int"},
		{name: "uxs.mission.reachedseq", dataType: "int"},
	}

	allowedDataTypes := map[string]bool{
		vocabulary.DataTypeString:   true,
		vocabulary.DataTypeEntityID: true,
		vocabulary.DataTypeInt:      true,
		vocabulary.DataTypeFloat:    true,
		vocabulary.DataTypeBool:     true,
		vocabulary.DataTypeDateTime: true,
		vocabulary.DataTypeJSON:     true,
	}

	pack, err := LoadPack()
	if err != nil {
		t.Fatalf("LoadPack: %v", err)
	}
	if pack.Name != PackName {
		t.Fatalf("pack.Name = %q, want %q", pack.Name, PackName)
	}
	if len(pack.Predicates) != len(wantPredicates) {
		t.Fatalf("len(pack.Predicates) = %d, want %d", len(pack.Predicates), len(wantPredicates))
	}

	gotNames := UXSPredicates()
	if len(gotNames) != len(wantPredicates) {
		t.Fatalf("len(UXSPredicates()) = %d, want %d", len(gotNames), len(wantPredicates))
	}

	for i, want := range wantPredicates {
		spec := pack.Predicates[i]
		if spec.Name != want.name {
			t.Fatalf("pack.Predicates[%d].Name = %q, want %q", i, spec.Name, want.name)
		}
		if gotNames[i] != want.name {
			t.Fatalf("UXSPredicates()[%d] = %q, want %q", i, gotNames[i], want.name)
		}
		if spec.DataType != want.dataType {
			t.Fatalf("predicate %q DataType = %q, want %q", spec.Name, spec.DataType, want.dataType)
		}
		if !allowedDataTypes[spec.DataType] {
			t.Fatalf("predicate %q DataType %q outside SemEngine closed 7-datatype set", spec.Name, spec.DataType)
		}
		if strings.Contains(spec.Name, "_") || spec.Name != strings.ToLower(spec.Name) {
			t.Fatalf("predicate %q contains underscore or uppercase characters", spec.Name)
		}
		if parts := strings.Split(spec.Name, "."); len(parts) != 3 {
			t.Fatalf("predicate %q has %d segments, want 3", spec.Name, len(parts))
		}
	}

	if len(pack.EntityTypes) != 1 || pack.EntityTypes[0].DomainType != EntityTypeVehicle {
		t.Fatalf("pack.EntityTypes = %+v, want [%s]", pack.EntityTypes, EntityTypeVehicle)
	}
	if VehicleDomainDelegation.Producer != "bbops" || VehicleDomainDelegation.Domain != "uxs" || VehicleDomainDelegation.Type != "vehicle" {
		t.Fatalf("VehicleDomainDelegation = %+v, want {bbops uxs vehicle}", VehicleDomainDelegation)
	}

	// Idempotent global registration.
	if err := Register(); err != nil {
		t.Fatalf("Register (first): %v", err)
	}
	if err := Register(); err != nil {
		t.Fatalf("Register (second idempotent call): %v", err)
	}

	for _, want := range wantPredicates {
		meta := vocabulary.GetPredicateMetadata(want.name)
		if meta == nil {
			t.Fatalf("GetPredicateMetadata(%q) returned nil after Register()", want.name)
		}
		if meta.DataType != want.dataType {
			t.Fatalf("registered %q DataType = %q, want %q", want.name, meta.DataType, want.dataType)
		}
	}
	entityMeta := vocabulary.GetEntityTypeMetadata(EntityTypeVehicle)
	if entityMeta == nil || entityMeta.Domain != "uxs" || entityMeta.Type != "vehicle" {
		t.Fatalf("GetEntityTypeMetadata(%q) = %+v, want uxs.vehicle", EntityTypeVehicle, entityMeta)
	}

	// Reject malformed JSON, unknown fields, and underscore predicate names.
	invalidPacks := []struct {
		name string
		raw  string
	}{
		{name: "empty", raw: ""},
		{name: "unknown field", raw: `{"name":"bad","unknown":1}`},
		{name: "underscore predicate", raw: `{"name":"bad","predicates":[{"name":"uxs.health.loop_dt","data_type":"int"}]}`},
		{name: "invalid datatype", raw: `{"name":"bad","predicates":[{"name":"uxs.health.loopdt","data_type":"double"}]}`},
	}
	for _, tc := range invalidPacks {
		if _, err := loadPackBytes([]byte(tc.raw)); err == nil {
			t.Fatalf("loadPackBytes(%s) succeeded, want error", tc.name)
		}
	}
}

// spec: mavlink-ingest / UXS consumer vocabulary pack and ADR-102 vehicle entity identity
func TestVehicleEntityID(t *testing.T) {
	for _, sysid := range []uint8{1, 2, 42, 254} {
		got, err := VehicleEntityID("boxbotix", "gcs1", sysid)
		if err != nil {
			t.Fatalf("VehicleEntityID(sysid=%d): %v", sysid, err)
		}
		if err := semtypes.ValidateEntityID(got); err != nil {
			t.Fatalf("ValidateEntityID(%q): %v", got, err)
		}
		parsed, err := semtypes.ParseEntityID(got)
		if err != nil {
			t.Fatalf("ParseEntityID(%q): %v", got, err)
		}
		if parsed.Org != "boxbotix" || parsed.Platform != "gcs1" || parsed.System != "robotics" || parsed.Domain != "uxs" || parsed.Type != "vehicle" {
			t.Fatalf("parsed segments = %+v", parsed)
		}
	}

	// Exact 256-byte boundary succeeds; 257-byte input fails.
	// Fixed suffix ".gcs1.robotics.uxs.vehicle.254" is 30 bytes, leaving 226 bytes for org.
	org226 := strings.Repeat("a", 226)
	id256, err := VehicleEntityID(org226, "gcs1", 254)
	if err != nil {
		t.Fatalf("256-byte boundary VehicleEntityID failed: %v", err)
	}
	if len(id256) != semtypes.MaxEntityIDBytes {
		t.Fatalf("len(id256) = %d, want %d", len(id256), semtypes.MaxEntityIDBytes)
	}
	if _, err := VehicleEntityID(org226+"b", "gcs1", 254); err == nil {
		t.Fatal("257-byte VehicleEntityID succeeded, want error")
	}

	invalidCases := []struct {
		name     string
		org      string
		platform string
		sysid    uint8
	}{
		{name: "sysid 0 broadcast", org: "boxbotix", platform: "gcs1", sysid: 0},
		{name: "sysid 255 gcs", org: "boxbotix", platform: "gcs1", sysid: 255},
		{name: "empty org", org: "", platform: "gcs1", sysid: 1},
		{name: "empty platform", org: "boxbotix", platform: "", sysid: 1},
		{name: "dotted org", org: "box.botix", platform: "gcs1", sysid: 1},
		{name: "dotted platform", org: "boxbotix", platform: "gcs.1", sysid: 1},
		{name: "leading hyphen org", org: "-boxbotix", platform: "gcs1", sysid: 1},
		{name: "whitespace platform", org: "boxbotix", platform: "gcs 1", sysid: 1},
	}
	for _, tc := range invalidCases {
		if got, err := VehicleEntityID(tc.org, tc.platform, tc.sysid); err == nil {
			t.Fatalf("%s: VehicleEntityID returned %q without error", tc.name, got)
		}
	}
}

// spec: mavlink-ingest / Constant-predicate Graphable vehicle snapshot payload
func TestVehicleSnapshotConstantPredicatesAndValidation(t *testing.T) {
	wantOrder := SnapshotPredicates()
	if len(wantOrder) != 26 {
		t.Fatalf("len(SnapshotPredicates()) = %d, want 26", len(wantOrder))
	}

	for _, domain := range []string{DomainQuadcopter, DomainRover, DomainSurfaceBoat} {
		initial, err := NewVehicleSnapshot("boxbotix", "alpha", 7, domain)
		if err != nil {
			t.Fatalf("NewVehicleSnapshot(%s): %v", domain, err)
		}
		if err := initial.Validate(); err != nil {
			t.Fatalf("initial.Validate(%s): %v", domain, err)
		}

		populated := &VehicleSnapshot{
			Org:           "boxbotix",
			Platform:      "alpha",
			SysID:         7,
			Title:         "USV- Osprey ",
			Domain:        domain,
			Authority:     AuthorityCompanionTeleop,
			CompanionMode: ModeTeleopVelocity,
			LinkTier:      LinkTierMeshHighRate,
			Armed:         true,
			Flags: HealthFlags{
				ClockSyncLocked:       true,
				TeleopDeadmanClamped:  false,
				CRSFLinkHealthy:       true,
				CompanionTrunkHealthy: true,
			},
			Failsafes:         1,
			CRCErrors:         2,
			LoopDtUs:          1000,
			MaxLoopDtUs:       1450,
			RTTUs:             820,
			Quaternion:        [4]float64{0.70710678, 0, 0, 0.70710678},
			BodyRates:         [3]float64{0.01, -0.02, 0.15},
			NED:               [3]float64{12.5, -4.25, -1.5},
			Vx:                2.4,
			Vy:                -0.6,
			Vz:                0.0,
			HeadingDeg:        360.0,
			MissionState:      MissionStateActive,
			MissionSeq:        1,
			MissionTotal:      3,
			MissionReachedSeq: 0,
			Latitude:          -90.0,
			Longitude:         180.0,
			Altitude:          142.75,
			ObservedAt:        time.Date(2026, 11, 23, 21, 0, 0, 0, time.UTC),
			PoseMetadata:      true,
			HasSysStatus:      true,
			HasAttitude:       true,
			HasLocalPos:       true,
			HasGlobalPos:      true,
			HasHeading:        true,
			HasMission:        true,
			HasMissionReached: true,
		}
		if err := populated.Validate(); err != nil {
			t.Fatalf("populated.Validate(%s): %v", domain, err)
		}

		initTriples := initial.Triples()
		popTriples := populated.Triples()
		if len(initTriples) != 26 || len(popTriples) != 26 {
			t.Fatalf("triples len = (%d, %d), want (26, 26)", len(initTriples), len(popTriples))
		}

		var gotInitPreds, gotPopPreds []string
		for i := range 26 {
			gotInitPreds = append(gotInitPreds, initTriples[i].Predicate)
			gotPopPreds = append(gotPopPreds, popTriples[i].Predicate)
			if initTriples[i].Source == graph.SourceIndexingProfile || popTriples[i].Source == graph.SourceIndexingProfile {
				t.Fatal("snapshot emitted reserved graph.SourceIndexingProfile")
			}
			if initTriples[i].Predicate == vocabulary.EntityIndexingProfile || popTriples[i].Predicate == vocabulary.EntityIndexingProfile {
				t.Fatal("snapshot emitted entity.indexing.profile directly instead of payload registration floor")
			}
		}
		if !slices.Equal(gotInitPreds, wantOrder) {
			t.Fatalf("initial predicates = %v, want %v", gotInitPreds, wantOrder)
		}
		if !slices.Equal(gotPopPreds, wantOrder) {
			t.Fatalf("populated predicates = %v, want %v", gotPopPreds, wantOrder)
		}

		// Verify D2 Option A: DataTypeJSON objects remain native Go structs/arrays.
		if _, ok := popTriples[5].Object.(HealthFlags); !ok {
			t.Fatalf("uxs.health.flags Object type = %T, want HealthFlags", popTriples[5].Object)
		}
		if _, ok := popTriples[11].Object.([4]float64); !ok {
			t.Fatalf("uxs.attitude.quaternion Object type = %T, want [4]float64", popTriples[11].Object)
		}
		if _, ok := popTriples[12].Object.([3]float64); !ok {
			t.Fatalf("uxs.attitude.rates Object type = %T, want [3]float64", popTriples[12].Object)
		}
		if _, ok := popTriples[13].Object.([3]float64); !ok {
			t.Fatalf("uxs.kinematics.ned Object type = %T, want [3]float64", popTriples[13].Object)
		}

		// Birth snapshot marks unmeasured SYS_STATUS timing, pose, & mission triples [8..24] with Confidence=0 and epoch-0 timestamp,
		// while populated snapshot marks measured triples with Confidence=1 and Context="measured".
		epochZero := time.Unix(0, 0).UTC()
		for idx := 8; idx <= 24; idx++ {
			if initTriples[idx].Confidence != 0 || !initTriples[idx].Timestamp.Equal(epochZero) || initTriples[idx].Context != "" {
				t.Fatalf("initial unmeasured triple[%d] (%s) = %+v, want Confidence=0 Timestamp=epoch0", idx, initTriples[idx].Predicate, initTriples[idx])
			}
			if popTriples[idx].Confidence != 1.0 || popTriples[idx].Context != "measured" {
				t.Fatalf("populated measured triple[%d] (%s) = %+v, want Confidence=1 Context=measured", idx, popTriples[idx].Predicate, popTriples[idx])
			}
		}
		if initTriples[18].Object != MissionStateUnknown || initTriples[19].Object != 0 || initTriples[20].Object != 0 || initTriples[21].Object != MissionUnreachedSeq {
			t.Fatalf("initial mission sentinels = (%v, %v, %v, %v), want (unknown, 0, 0, -1)",
				initTriples[18].Object, initTriples[19].Object, initTriples[20].Object, initTriples[21].Object)
		}
		if popTriples[18].Object != MissionStateActive || popTriples[19].Object != 1 || popTriples[20].Object != 3 || popTriples[21].Object != 0 {
			t.Fatalf("populated mission triples = (%v, %v, %v, %v), want (active, 1, 3, 0)",
				popTriples[18].Object, popTriples[19].Object, popTriples[20].Object, popTriples[21].Object)
		}

		// Health-only ObservedAt advancement must not overwrite earlier per-domain pose timestamps,
		// and pose-only ObservedAt advancement must not overwrite HeartbeatObservedUnixNs on #0 HEARTBEAT predicates.
		poseTS := time.Date(2026, 11, 23, 20, 55, 0, 0, time.UTC)
		healthLater := *populated
		healthLater.LocalPosObservedUnixNs = poseTS.UnixNano()
		healthLater.ObservedAt = poseTS.Add(10 * time.Minute)
		laterTriples := healthLater.Triples()
		if !laterTriples[4].Timestamp.Equal(healthLater.ObservedAt) {
			t.Fatalf("legacy health triple timestamp = %v, want %v", laterTriples[4].Timestamp, healthLater.ObservedAt)
		}
		if !laterTriples[13].Timestamp.Equal(poseTS) {
			t.Fatalf("uxs.kinematics.ned timestamp = %v, want preserved %v", laterTriples[13].Timestamp, poseTS)
		}

		hbTS := time.Date(2026, 11, 23, 21, 0, 0, 0, time.UTC)
		sysTS := hbTS.Add(2 * time.Second)
		posOnlyTS := hbTS.Add(6 * time.Second)
		posOnly := *populated
		posOnly.HeartbeatObservedUnixNs = hbTS.UnixNano()
		posOnly.SysStatusObservedUnixNs = sysTS.UnixNano()
		posOnly.LocalPosObservedUnixNs = posOnlyTS.UnixNano()
		posOnly.ObservedAt = posOnlyTS
		posOnlyTriples := posOnly.Triples()
		for _, hbIdx := range []int{0, 1, 2, 3, 4, 5, 25} {
			if !posOnlyTriples[hbIdx].Timestamp.Equal(hbTS) {
				t.Fatalf("posOnly triple[%d] (%s) timestamp = %v, want preserved hbTS %v",
					hbIdx, posOnlyTriples[hbIdx].Predicate, posOnlyTriples[hbIdx].Timestamp, hbTS)
			}
		}
		for _, sysIdx := range []int{6, 7, 8, 9, 10} {
			if !posOnlyTriples[sysIdx].Timestamp.Equal(sysTS) {
				t.Fatalf("posOnly triple[%d] (%s) timestamp = %v, want preserved sysTS %v",
					sysIdx, posOnlyTriples[sysIdx].Predicate, posOnlyTriples[sysIdx].Timestamp, sysTS)
			}
		}
		if !posOnlyTriples[13].Timestamp.Equal(posOnlyTS) {
			t.Fatalf("posOnly uxs.kinematics.ned timestamp = %v, want %v", posOnlyTriples[13].Timestamp, posOnlyTS)
		}

		// JSON Marshal/Unmarshal round-trip (including HeartbeatObservedUnixNs).
		populated.HeartbeatObservedUnixNs = hbTS.UnixNano()
		encoded, err := json.Marshal(populated)
		if err != nil {
			t.Fatalf("Marshal VehicleSnapshot: %v", err)
		}
		var roundTrip VehicleSnapshot
		if err := json.Unmarshal(encoded, &roundTrip); err != nil {
			t.Fatalf("Unmarshal VehicleSnapshot: %v", err)
		}
		if !reflect.DeepEqual(&roundTrip, populated) {
			t.Fatalf("round-trip mismatch:\ngot:  %+v\nwant: %+v", roundTrip, *populated)
		}
	}

	// Boundary and invalid snapshot cases.
	var nilSnap *VehicleSnapshot
	if nilSnap.Validate() == nil || nilSnap.EntityID() != "" || nilSnap.Triples() != nil {
		t.Fatal("nil snapshot did not fail/return empty cleanly")
	}
	if _, err := NewVehicleSnapshot("boxbotix", "alpha", 1, "submarine"); err == nil {
		t.Fatal("NewVehicleSnapshot accepted invalid domain")
	}
	if _, err := NewVehicleSnapshot("boxbotix", "alpha", 0, DomainQuadcopter); err == nil {
		t.Fatal("NewVehicleSnapshot accepted sysid 0")
	}

	baseValid := func() *VehicleSnapshot {
		s, err := NewVehicleSnapshot("boxbotix", "alpha", 3, DomainRover)
		if err != nil {
			t.Fatalf("baseValid: %v", err)
		}
		return s
	}

	// Valid exact boundaries: heading=0, lat=90, lon=-180.
	boundary := baseValid()
	boundary.HeadingDeg = 0
	boundary.Latitude = 90
	boundary.Longitude = -180
	boundary.Title = "   "
	if err := boundary.Validate(); err != nil {
		t.Fatalf("exact boundary Validate failed: %v", err)
	}
	if gotTitle := boundary.Triples()[25].Object; gotTitle != "UXS-3" {
		t.Fatalf("blank title fallback = %v, want UXS-3", gotTitle)
	}

	// Independent HasMission vs HasMissionReached observations and monotonic reset.
	mTS1 := time.Date(2026, 12, 30, 1, 0, 0, 0, time.UTC)
	mTS2 := mTS1.Add(100 * time.Millisecond)
	mTS3 := mTS2.Add(100 * time.Millisecond)

	only42 := baseValid()
	only42.HasMission = true
	only42.MissionState = MissionStateNoMission
	only42.MissionSeq = 0
	only42.MissionTotal = MissionEmptyTotal
	only42.MissionObservedUnixNs = mTS1.UnixNano()
	if err := only42.Validate(); err != nil {
		t.Fatalf("only42.Validate: %v", err)
	}
	only42Tr := only42.Triples()
	for _, idx := range []int{18, 19, 20} {
		if only42Tr[idx].Confidence != 1.0 || only42Tr[idx].Context != "measured" || !only42Tr[idx].Timestamp.Equal(mTS1) {
			t.Fatalf("only42 triple[%d] = %+v, want Confidence=1 Context=measured", idx, only42Tr[idx])
		}
	}
	if only42Tr[20].Object != MissionEmptyTotal {
		t.Fatalf("only42 total = %v, want %d", only42Tr[20].Object, MissionEmptyTotal)
	}
	if only42Tr[21].Confidence != 0.0 || only42Tr[21].Context != "" || only42Tr[21].Object != MissionUnreachedSeq {
		t.Fatalf("only42 reachedseq = %+v, want -1 at Confidence=0", only42Tr[21])
	}

	only46 := baseValid()
	only46.HasMissionReached = true
	only46.MissionReachedSeq = MaxMissionWireSeq
	only46.MissionReachedObservedUnixNs = mTS2.UnixNano()
	if err := only46.Validate(); err != nil {
		t.Fatalf("only46.Validate: %v", err)
	}
	only46Tr := only46.Triples()
	for _, idx := range []int{18, 19, 20} {
		if only46Tr[idx].Confidence != 0.0 || only46Tr[idx].Context != "" {
			t.Fatalf("only46 unmeasured mission triple[%d] = %+v, want Confidence=0", idx, only46Tr[idx])
		}
	}
	if only46Tr[21].Confidence != 1.0 || only46Tr[21].Context != "measured" || only46Tr[21].Object != MaxMissionWireSeq || !only46Tr[21].Timestamp.Equal(mTS2) {
		t.Fatalf("only46 reachedseq = %+v, want %d Confidence=1 Timestamp=%v", only46Tr[21], MaxMissionWireSeq, mTS2)
	}

	// Resetting HasMissionReached -> false with monotonic MissionReachedObservedUnixNs must supersede in ReplaceBySource.
	resetReached := *only46
	resetReached.HasMissionReached = false
	resetReached.MissionReachedSeq = MissionUnreachedSeq
	resetReached.MissionReachedObservedUnixNs = mTS3.UnixNano()
	repReached1 := graph.ReplaceBySource(nil, only46.Triples())
	repReached2 := graph.ReplaceBySource(repReached1.Triples, resetReached.Triples())
	if len(repReached2.Stale) != 0 {
		t.Fatalf("ReplaceBySource rejected mission reachedseq reset: %+v", repReached2.Stale)
	}
	for _, tr := range repReached2.Triples {
		if tr.Predicate == PredicateMissionReachedSeq {
			if tr.Object != MissionUnreachedSeq || tr.Confidence != 0.0 || tr.Context != "" || !tr.Timestamp.Equal(mTS3) {
				t.Fatalf("reset reachedseq triple = %+v, want -1 Confidence=0 Timestamp=%v", tr, mTS3)
			}
		}
	}

	// Check all valid mission states.
	for _, st := range []string{
		MissionStateUnknown,
		MissionStateNoMission,
		MissionStateNotStarted,
		MissionStateActive,
		MissionStatePaused,
		MissionStateComplete,
	} {
		ms := baseValid()
		ms.HasMission = true
		ms.MissionState = st
		ms.MissionSeq = MaxMissionWireSeq
		ms.MissionTotal = MaxMissionWireSeq
		if err := ms.Validate(); err != nil {
			t.Fatalf("valid mission state %q rejected: %v", st, err)
		}
	}

	mutators := []struct {
		name   string
		mutate func(*VehicleSnapshot)
	}{
		{name: "bad sysid", mutate: func(s *VehicleSnapshot) { s.SysID = 255 }},
		{name: "bad domain", mutate: func(s *VehicleSnapshot) { s.Domain = "fixed_wing" }},
		{name: "bad authority", mutate: func(s *VehicleSnapshot) { s.Authority = "manual" }},
		{name: "bad mode", mutate: func(s *VehicleSnapshot) { s.CompanionMode = "rtl" }},
		{name: "bad link tier", mutate: func(s *VehicleSnapshot) { s.LinkTier = "satcom" }},
		{name: "negative failsafes", mutate: func(s *VehicleSnapshot) { s.Failsafes = -1 }},
		{name: "negative crc errors", mutate: func(s *VehicleSnapshot) { s.CRCErrors = -1 }},
		{name: "negative loop dt", mutate: func(s *VehicleSnapshot) { s.LoopDtUs = -1 }},
		{name: "negative max loop dt", mutate: func(s *VehicleSnapshot) { s.MaxLoopDtUs = -1 }},
		{name: "negative rtt", mutate: func(s *VehicleSnapshot) { s.RTTUs = -1 }},
		{name: "negative heartbeat obs ns", mutate: func(s *VehicleSnapshot) { s.HeartbeatObservedUnixNs = -1 }},
		{name: "negative mission obs ns", mutate: func(s *VehicleSnapshot) { s.MissionObservedUnixNs = -1 }},
		{name: "negative mission reached obs ns", mutate: func(s *VehicleSnapshot) { s.MissionReachedObservedUnixNs = -1 }},
		{name: "measured empty mission state", mutate: func(s *VehicleSnapshot) { s.HasMission = true; s.MissionState = "" }},
		{name: "measured invalid mission state", mutate: func(s *VehicleSnapshot) { s.HasMission = true; s.MissionState = "aborting" }},
		{name: "unmeasured invalid mission state", mutate: func(s *VehicleSnapshot) { s.HasMission = false; s.MissionState = MissionStateActive }},
		{name: "unmeasured non-zero mission seq", mutate: func(s *VehicleSnapshot) { s.HasMission = false; s.MissionSeq = 1 }},
		{name: "unmeasured non-zero mission total", mutate: func(s *VehicleSnapshot) { s.HasMission = false; s.MissionTotal = 1 }},
		{name: "negative mission seq", mutate: func(s *VehicleSnapshot) { s.HasMission = true; s.MissionState = MissionStateActive; s.MissionSeq = -1 }},
		{name: "mission seq > 65535", mutate: func(s *VehicleSnapshot) {
			s.HasMission = true
			s.MissionState = MissionStateActive
			s.MissionSeq = MaxMissionWireSeq + 1
		}},
		{name: "negative mission total", mutate: func(s *VehicleSnapshot) {
			s.HasMission = true
			s.MissionState = MissionStateActive
			s.MissionTotal = -1
		}},
		{name: "mission total > 65535", mutate: func(s *VehicleSnapshot) {
			s.HasMission = true
			s.MissionState = MissionStateActive
			s.MissionTotal = MaxMissionWireSeq + 1
		}},
		{name: "mission reached < -1", mutate: func(s *VehicleSnapshot) { s.MissionReachedSeq = -2 }},
		{name: "mission reached > 65535", mutate: func(s *VehicleSnapshot) { s.HasMissionReached = true; s.MissionReachedSeq = MaxMissionWireSeq + 1 }},
		{name: "measured mission reached -1", mutate: func(s *VehicleSnapshot) { s.HasMissionReached = true; s.MissionReachedSeq = -1 }},
		{name: "unmeasured positive mission reached", mutate: func(s *VehicleSnapshot) { s.HasMissionReached = false; s.MissionReachedSeq = 1 }},
		{name: "NaN quaternion", mutate: func(s *VehicleSnapshot) { s.Quaternion[2] = math.NaN() }},
		{name: "+Inf body rate", mutate: func(s *VehicleSnapshot) { s.BodyRates[1] = math.Inf(1) }},
		{name: "-Inf NED", mutate: func(s *VehicleSnapshot) { s.NED[0] = math.Inf(-1) }},
		{name: "NaN vx", mutate: func(s *VehicleSnapshot) { s.Vx = math.NaN() }},
		{name: "+Inf vy", mutate: func(s *VehicleSnapshot) { s.Vy = math.Inf(1) }},
		{name: "-Inf vz", mutate: func(s *VehicleSnapshot) { s.Vz = math.Inf(-1) }},
		{name: "NaN altitude", mutate: func(s *VehicleSnapshot) { s.Altitude = math.NaN() }},
		{name: "heading < 0", mutate: func(s *VehicleSnapshot) { s.HeadingDeg = -0.01 }},
		{name: "heading > 360", mutate: func(s *VehicleSnapshot) { s.HeadingDeg = 360.01 }},
		{name: "lat < -90", mutate: func(s *VehicleSnapshot) { s.Latitude = -90.01 }},
		{name: "lat > 90", mutate: func(s *VehicleSnapshot) { s.Latitude = 90.01 }},
		{name: "lon < -180", mutate: func(s *VehicleSnapshot) { s.Longitude = -180.01 }},
		{name: "lon > 180", mutate: func(s *VehicleSnapshot) { s.Longitude = 180.01 }},
	}
	for _, tc := range mutators {
		s := baseValid()
		tc.mutate(s)
		if err := s.Validate(); err == nil {
			t.Fatalf("Validate(%s) succeeded, want error", tc.name)
		}
	}

	if err := RegisterPayloads(nil); err == nil {
		t.Fatal("RegisterPayloads(nil) succeeded, want error")
	}
	reg := payloadregistry.New()
	if err := RegisterPayloads(reg); err != nil {
		t.Fatalf("RegisterPayloads: %v", err)
	}
	if err := RegisterPayloads(reg); err == nil {
		t.Fatal("duplicate RegisterPayloads succeeded, want error")
	}
}

// spec: mavlink-ingest / Constant-predicate Graphable vehicle snapshot payload
func TestVehicleSnapshotJSONVectorDimensionsViaRegisteredDecoder(t *testing.T) {
	reg := payloadregistry.New()
	if err := RegisterPayloads(reg); err != nil {
		t.Fatalf("RegisterPayloads: %v", err)
	}
	dec := message.NewDecoder(reg)

	valid := &VehicleSnapshot{
		Org:               "boxbotix",
		Platform:          "gcs01",
		SysID:             7,
		Title:             "ROVER-7",
		Domain:            DomainRover,
		Authority:         AuthorityCompanionTeleop,
		CompanionMode:     ModeTeleopVelocity,
		LinkTier:          LinkTierMeshHighRate,
		Armed:             true,
		Quaternion:        [4]float64{1, 0, 0, 0},
		BodyRates:         [3]float64{0.1, -0.2, 0.3},
		NED:               [3]float64{10.5, -4.25, 0.0},
		HeadingDeg:        90.0,
		MissionState:      MissionStateUnknown,
		MissionReachedSeq: MissionUnreachedSeq,
		Latitude:          37.7749,
		Longitude:         -122.4194,
		Altitude:          12.5,
		ObservedAt:        time.Date(2026, 11, 23, 18, 0, 0, 0, time.UTC),
	}

	validEnvelope, err := json.Marshal(message.NewBaseMessage(valid.Schema(), valid, "decoder-test"))
	if err != nil {
		t.Fatalf("marshal valid BaseMessage: %v", err)
	}
	decodedMsg, err := dec.Decode(validEnvelope)
	if err != nil {
		t.Fatalf("dec.Decode(validEnvelope): %v", err)
	}
	gotSnap, ok := decodedMsg.Payload().(*VehicleSnapshot)
	if !ok {
		t.Fatalf("decoded payload = %T, want *VehicleSnapshot", decodedMsg.Payload())
	}
	if gotSnap.Quaternion != valid.Quaternion || gotSnap.BodyRates != valid.BodyRates || gotSnap.NED != valid.NED {
		t.Fatalf("decoded vectors = (%v, %v, %v), want (%v, %v, %v)",
			gotSnap.Quaternion, gotSnap.BodyRates, gotSnap.NED,
			valid.Quaternion, valid.BodyRates, valid.NED)
	}

	// Numeric-zero control: explicit 0 components across all 3 tuples must succeed.
	zeroVecSnap := *valid
	zeroVecSnap.Quaternion = [4]float64{0, 0, 0, 0}
	zeroVecSnap.BodyRates = [3]float64{0, 0, 0}
	zeroVecSnap.NED = [3]float64{0, 0, 0}
	zeroEnvelope, err := json.Marshal(message.NewBaseMessage(zeroVecSnap.Schema(), &zeroVecSnap, "decoder-zero-control"))
	if err != nil {
		t.Fatalf("marshal zero-vector BaseMessage: %v", err)
	}
	zeroDecodedMsg, err := dec.Decode(zeroEnvelope)
	if err != nil {
		t.Fatalf("dec.Decode(zeroEnvelope): %v", err)
	}
	if err := zeroDecodedMsg.Validate(); err != nil {
		t.Fatalf("zeroDecodedMsg.Validate(): %v", err)
	}
	gotZero, ok := zeroDecodedMsg.Payload().(*VehicleSnapshot)
	if !ok || gotZero.Quaternion != [4]float64{} || gotZero.BodyRates != [3]float64{} || gotZero.NED != [3]float64{} {
		t.Fatalf("decoded zero-vector control = %+v, want all-zero vectors", gotZero)
	}

	// Legacy v1 global-only wire payload (no pose_metadata or has_* fields, [1,0,0,0] v1 birth quat):
	// default zero NED, [1,0,0,0] birth quat, and zero heading must NOT decode as Confidence=1 / Context="measured".
	legacyGlobalOnlyRaw := []byte(`{
		"id":"legacy-v1-global-only",
		"type":{"domain":"uxs","category":"vehicle","version":"v1"},
		"payload":{
			"org":"boxbotix","platform":"gcs01","sysid":7,"title":"ROVER-7",
			"domain":"rover","authority":"companion-teleop","companion_mode":"teleop-velocity",
			"link_tier":"mesh-high-rate","armed":true,
			"flags":{"clock_sync_locked":true,"teleop_deadman_clamped":false,"crsf_link_healthy":true,"companion_trunk_healthy":true},
			"failsafes":0,"crc_errors":0,"loop_dt_us":1000,"max_loop_dt_us":1200,"rtt_us":300,
			"quaternion":[1,0,0,0],"body_rates":[0,0,0],"ned":[0,0,0],
			"vx":0,"vy":0,"vz":0,"heading_deg":0,
			"latitude":37.7749,"longitude":-122.4194,"altitude":15.0,
			"observed_at":"2026-11-23T18:00:00Z"
		}
	}`)
	legacyMsg, err := dec.Decode(legacyGlobalOnlyRaw)
	if err != nil {
		t.Fatalf("dec.Decode(legacyGlobalOnlyRaw): %v", err)
	}
	if err := legacyMsg.Validate(); err != nil {
		t.Fatalf("legacyMsg.Validate(): %v", err)
	}
	legacySnap := legacyMsg.Payload().(*VehicleSnapshot)
	if legacySnap.PoseMetadata || legacySnap.HasLocalPos || legacySnap.HasHeading {
		t.Fatalf("legacy v1 payload decoded false measurement flags: %+v", legacySnap)
	}
	legacyByPred := make(map[string]message.Triple, 22)
	for _, tr := range legacySnap.Triples() {
		legacyByPred[tr.Predicate] = tr
	}
	for _, unmeasuredPred := range []string{
		PredicateAttitudeQuaternion,
		PredicateAttitudeRates,
		PredicateKinematicsNED,
		PredicateKinematicsVx,
		PredicateKinematicsVy,
		PredicateKinematicsVz,
		PredicateKinematicsHeadingDeg,
		PredicateMissionState,
		PredicateMissionSeq,
		PredicateMissionTotal,
		PredicateMissionReachedSeq,
	} {
		tr := legacyByPred[unmeasuredPred]
		if tr.Confidence != 0 || tr.Context != "" {
			t.Fatalf("legacy v1 global-only %s = %+v, want Confidence=0 Context=\"\"", unmeasuredPred, tr)
		}
	}
	if legacySnap.MissionState != MissionStateUnknown || legacySnap.MissionReachedSeq != MissionUnreachedSeq {
		t.Fatalf("legacy v1 mission defaults = (%q, %d), want (unknown, -1)", legacySnap.MissionState, legacySnap.MissionReachedSeq)
	}
	if latTr := legacyByPred[vocabulary.GeoLocationLatitude]; latTr.Confidence != 1.0 || latTr.Context != "" {
		t.Fatalf("legacy v1 global-only latitude = %+v, want Confidence=1 Context=\"\"", latTr)
	}

	// Modern wire payload with genuinely measured local zero [0,0,0] and measured 0-deg heading:
	// preserves Confidence=1 and Context="measured" across wire decode.
	measuredZeroSnap, err := NewVehicleSnapshot("boxbotix", "gcs01", 7, DomainRover)
	if err != nil {
		t.Fatalf("NewVehicleSnapshot(measuredZeroSnap): %v", err)
	}
	measuredObs := time.Date(2026, 11, 23, 18, 5, 0, 0, time.UTC)
	measuredZeroSnap.HasSysStatus = true
	measuredZeroSnap.SysStatusObservedUnixNs = measuredObs.UnixNano()
	measuredZeroSnap.HasLocalPos = true
	measuredZeroSnap.LocalPosObservedUnixNs = measuredObs.UnixNano()
	measuredZeroSnap.HasGlobalPos = true
	measuredZeroSnap.GlobalPosObservedUnixNs = measuredObs.UnixNano()
	measuredZeroSnap.Latitude = 37.7749
	measuredZeroSnap.Longitude = -122.4194
	measuredZeroSnap.Altitude = 15.0
	measuredZeroSnap.HasHeading = true
	measuredZeroSnap.HeadingDeg = 0.0
	measuredZeroSnap.HeadingObservedUnixNs = measuredObs.UnixNano()
	measuredZeroSnap.ObservedAt = measuredObs
	measuredZeroWire, err := json.Marshal(message.NewBaseMessage(measuredZeroSnap.Schema(), measuredZeroSnap, "measured-zero"))
	if err != nil {
		t.Fatalf("marshal measuredZeroSnap: %v", err)
	}
	measuredZeroDecoded, err := dec.Decode(measuredZeroWire)
	if err != nil {
		t.Fatalf("dec.Decode(measuredZeroWire): %v", err)
	}
	if err := measuredZeroDecoded.Validate(); err != nil {
		t.Fatalf("measuredZeroDecoded.Validate(): %v", err)
	}
	measuredZeroByPred := make(map[string]message.Triple, 22)
	for _, tr := range measuredZeroDecoded.Payload().(*VehicleSnapshot).Triples() {
		measuredZeroByPred[tr.Predicate] = tr
	}
	for _, measuredPred := range []string{
		PredicateHealthLoopDtUs,
		PredicateHealthMaxLoopDtUs,
		PredicateHealthRTTUs,
		PredicateKinematicsNED,
		PredicateKinematicsHeadingDeg,
		vocabulary.GeoLocationLatitude,
	} {
		tr := measuredZeroByPred[measuredPred]
		if tr.Confidence != 1.0 || tr.Context != "measured" || !tr.Timestamp.Equal(measuredObs) {
			t.Fatalf("measured zero %s = %+v, want Confidence=1 Context=measured Timestamp=%v", measuredPred, tr, measuredObs)
		}
	}
	if attTr := measuredZeroByPred[PredicateAttitudeQuaternion]; attTr.Confidence != 0 || attTr.Context != "" {
		t.Fatalf("unmeasured attitude on measuredZeroSnap = %+v, want Confidence=0", attTr)
	}

	// Pre-upgrade base-format uxs.vehicle.v1 JSON envelope (pose_metadata=true, real observation
	// timestamp, nonzero MCU timings, and NO has_sys_status or sys_status_observed_unix_ns fields):
	// reprocessing through dec.Decode + Triples() must preserve timing values, Confidence=1, and ObservedAt,
	// while still keeping unmeasured pose predicates (has_attitude=false, has_local_pos=false) at Confidence=0.
	preUpgradeObs := time.Date(2026, 11, 24, 20, 15, 30, 0, time.UTC)
	preUpgradeRaw := []byte(`{
		"id":"pre-upgrade-base-vehicle",
		"type":{"domain":"uxs","category":"vehicle","version":"v1"},
		"payload":{
			"org":"boxbotix","platform":"gcs01","sysid":7,"title":"ROVER-7",
			"domain":"rover","authority":"companion-teleop","companion_mode":"teleop-velocity",
			"link_tier":"mesh-high-rate","armed":true,
			"flags":{"clock_sync_locked":true,"teleop_deadman_clamped":false,"crsf_link_healthy":true,"companion_trunk_healthy":true},
			"failsafes":1,"crc_errors":2,"loop_dt_us":2500,"max_loop_dt_us":3100,"rtt_us":420,
			"quaternion":[0,0,0,0],"body_rates":[0,0,0],"ned":[0,0,0],
			"vx":0,"vy":0,"vz":0,"heading_deg":90,
			"latitude":37.7749,"longitude":-122.4194,"altitude":15.0,
			"observed_at":"2026-11-24T20:15:30Z",
			"pose_metadata":true,
			"has_global_pos":true,
			"has_heading":true,
			"global_pos_observed_unix_ns":1795551330000000000,
			"heading_observed_unix_ns":1795551330000000000
		}
	}`)
	preUpgradeMsg, err := dec.Decode(preUpgradeRaw)
	if err != nil {
		t.Fatalf("dec.Decode(preUpgradeRaw): %v", err)
	}
	if err := preUpgradeMsg.Validate(); err != nil {
		t.Fatalf("preUpgradeMsg.Validate(): %v", err)
	}
	preUpgradeSnap := preUpgradeMsg.Payload().(*VehicleSnapshot)
	if !preUpgradeSnap.PoseMetadata || preUpgradeSnap.HasSysStatus || preUpgradeSnap.SysStatusObservedUnixNs != 0 {
		t.Fatalf("preUpgradeSnap metadata = %+v, want PoseMetadata=true HasSysStatus=false SysStatusObservedUnixNs=0", preUpgradeSnap)
	}
	preUpgradeByPred := make(map[string]message.Triple, 22)
	for _, tr := range preUpgradeSnap.Triples() {
		preUpgradeByPred[tr.Predicate] = tr
	}
	wantPreUpgradeTimings := []struct {
		pred string
		want int
	}{
		{pred: PredicateHealthLoopDtUs, want: 2500},
		{pred: PredicateHealthMaxLoopDtUs, want: 3100},
		{pred: PredicateHealthRTTUs, want: 420},
	}
	for _, tc := range wantPreUpgradeTimings {
		tr := preUpgradeByPred[tc.pred]
		if tr.Object != tc.want || tr.Confidence != 1.0 || !tr.Timestamp.Equal(preUpgradeObs) {
			t.Fatalf("pre-upgrade %s = %+v, want Object=%d Confidence=1 Timestamp=%v", tc.pred, tr, tc.want, preUpgradeObs)
		}
	}
	for _, unmeasuredPred := range []string{PredicateAttitudeQuaternion, PredicateKinematicsNED} {
		if tr := preUpgradeByPred[unmeasuredPred]; tr.Confidence != 0.0 || tr.Context != "" {
			t.Fatalf("pre-upgrade unmeasured pose %s = %+v, want Confidence=0", unmeasuredPred, tr)
		}
	}

	// Unmeasured birth wire control (current producer before #1 SYS_STATUS, plus pre-upgrade zero-timing birth
	// even if failsafes/crc_errors were nonzero): timing predicates stay Confidence=0.
	birthControlSnap, err := NewVehicleSnapshot("boxbotix", "gcs01", 7, DomainRover)
	if err != nil {
		t.Fatalf("NewVehicleSnapshot(birthControlSnap): %v", err)
	}
	birthObs := time.Date(2026, 11, 24, 20, 16, 0, 0, time.UTC)
	birthControlSnap.ObservedAt = birthObs
	birthControlSnap.SysStatusObservedUnixNs = birthObs.UnixNano()
	birthWire, err := json.Marshal(message.NewBaseMessage(birthControlSnap.Schema(), birthControlSnap, "birth-control"))
	if err != nil {
		t.Fatalf("marshal birthControlSnap: %v", err)
	}
	birthDecoded, err := dec.Decode(birthWire)
	if err != nil {
		t.Fatalf("dec.Decode(birthWire): %v", err)
	}
	for _, tr := range birthDecoded.Payload().(*VehicleSnapshot).Triples() {
		switch tr.Predicate {
		case PredicateHealthLoopDtUs, PredicateHealthMaxLoopDtUs, PredicateHealthRTTUs:
			if tr.Confidence != 0.0 || tr.Context != "" || !tr.Timestamp.Equal(birthObs) {
				t.Fatalf("birth wire control %s = %+v, want Confidence=0 Context=\"\" Timestamp=%v", tr.Predicate, tr, birthObs)
			}
		}
	}

	preUpgradeZeroTimingRaw := []byte(`{
		"id":"pre-upgrade-zero-timing",
		"type":{"domain":"uxs","category":"vehicle","version":"v1"},
		"payload":{
			"org":"boxbotix","platform":"gcs01","sysid":7,"title":"ROVER-7",
			"domain":"rover","authority":"companion-teleop","companion_mode":"teleop-velocity",
			"link_tier":"mesh-high-rate","armed":false,
			"flags":{"clock_sync_locked":true,"teleop_deadman_clamped":false,"crsf_link_healthy":true,"companion_trunk_healthy":true},
			"failsafes":1,"crc_errors":2,"loop_dt_us":0,"max_loop_dt_us":0,"rtt_us":0,
			"quaternion":[0,0,0,0],"body_rates":[0,0,0],"ned":[0,0,0],
			"vx":0,"vy":0,"vz":0,"heading_deg":0,
			"latitude":0,"longitude":0,"altitude":0,
			"observed_at":"2026-11-24T20:16:30Z",
			"pose_metadata":true
		}
	}`)
	preUpgradeZeroMsg, err := dec.Decode(preUpgradeZeroTimingRaw)
	if err != nil {
		t.Fatalf("dec.Decode(preUpgradeZeroTimingRaw): %v", err)
	}
	for _, tr := range preUpgradeZeroMsg.Payload().(*VehicleSnapshot).Triples() {
		switch tr.Predicate {
		case PredicateHealthLoopDtUs, PredicateHealthMaxLoopDtUs, PredicateHealthRTTUs:
			if tr.Confidence != 0.0 || tr.Context != "" {
				t.Fatalf("pre-upgrade zero-timing control %s = %+v, want Confidence=0", tr.Predicate, tr)
			}
		}
	}

	invalidCases := []struct {
		name   string
		field  string
		rawVal any
		omit   bool
	}{
		{name: "quaternion empty", field: "quaternion", rawVal: []float64{}},
		{name: "quaternion short len 2", field: "quaternion", rawVal: []float64{0.5, 0.5}},
		{name: "quaternion short len 3", field: "quaternion", rawVal: []float64{1, 0, 0}},
		{name: "quaternion oversized len 5", field: "quaternion", rawVal: []float64{1, 0, 0, 0, 0}},
		{name: "quaternion null element", field: "quaternion", rawVal: []any{nil, 0.0, 0.0, 0.0}},
		{name: "quaternion null", field: "quaternion", rawVal: nil},
		{name: "quaternion omitted", field: "quaternion", omit: true},
		{name: "body_rates empty", field: "body_rates", rawVal: []float64{}},
		{name: "body_rates short len 2", field: "body_rates", rawVal: []float64{0.1, 0.2}},
		{name: "body_rates oversized len 4", field: "body_rates", rawVal: []float64{0.1, 0.2, 0.3, 0.4}},
		{name: "body_rates null element", field: "body_rates", rawVal: []any{0.0, nil, 0.0}},
		{name: "body_rates null", field: "body_rates", rawVal: nil},
		{name: "body_rates omitted", field: "body_rates", omit: true},
		{name: "ned empty", field: "ned", rawVal: []float64{}},
		{name: "ned short len 2", field: "ned", rawVal: []float64{1.0, 2.0}},
		{name: "ned oversized len 4", field: "ned", rawVal: []float64{1.0, 2.0, 3.0, 4.0}},
		{name: "ned null element", field: "ned", rawVal: []any{0.0, 0.0, nil}},
		{name: "ned null", field: "ned", rawVal: nil},
		{name: "ned omitted", field: "ned", omit: true},
	}

	for _, tc := range invalidCases {
		var envelope map[string]any
		if err := json.Unmarshal(validEnvelope, &envelope); err != nil {
			t.Fatalf("unmarshal validEnvelope map: %v", err)
		}
		payloadMap, ok := envelope["payload"].(map[string]any)
		if !ok {
			t.Fatalf("envelope[payload] = %T, want map[string]any", envelope["payload"])
		}
		if tc.omit {
			delete(payloadMap, tc.field)
		} else {
			payloadMap[tc.field] = tc.rawVal
		}
		tamperedEnvelope, err := json.Marshal(envelope)
		if err != nil {
			t.Fatalf("marshal tampered envelope (%s): %v", tc.name, err)
		}
		if _, err := dec.Decode(tamperedEnvelope); err == nil {
			t.Fatalf("dec.Decode(%s) succeeded, want error", tc.name)
		}

		// Also verify direct UnmarshalJSON leaves a pre-populated struct untouched on failure.
		tamperedPayload, err := json.Marshal(payloadMap)
		if err != nil {
			t.Fatalf("marshal tampered payload (%s): %v", tc.name, err)
		}
		preserved := *valid
		if err := json.Unmarshal(tamperedPayload, &preserved); err == nil {
			t.Fatalf("json.Unmarshal(%s) succeeded, want error", tc.name)
		}
		if !reflect.DeepEqual(&preserved, valid) {
			t.Fatalf("failed json.Unmarshal(%s) mutated target struct: got %+v, want %+v", tc.name, preserved, *valid)
		}
	}

	if err := json.Unmarshal([]byte("null"), &VehicleSnapshot{}); err == nil {
		t.Fatal("json.Unmarshal(null) succeeded, want error")
	}

	// Invalidated domain (!HasHeading with HeadingObservedUnixNs > 0) MUST carry the invalidation
	// timestamp so graph.ReplaceBySource supersedes a prior measured heading instead of rejecting epochZero!
	t1 := time.Date(2026, 11, 24, 15, 0, 0, 0, time.UTC)
	t2 := t1.Add(250 * time.Millisecond)
	measuredSnap := *valid
	measuredSnap.PoseMetadata = true
	measuredSnap.HasGlobalPos = true
	measuredSnap.GlobalPosObservedUnixNs = t1.UnixNano()
	measuredSnap.HasHeading = true
	measuredSnap.HeadingDeg = 274.5
	measuredSnap.HeadingObservedUnixNs = t1.UnixNano()
	measuredSnap.ObservedAt = t1

	invalidatedSnap := measuredSnap
	invalidatedSnap.HasHeading = false
	invalidatedSnap.HeadingDeg = 0
	invalidatedSnap.HeadingObservedUnixNs = t2.UnixNano()
	invalidatedSnap.GlobalPosObservedUnixNs = t2.UnixNano()
	invalidatedSnap.ObservedAt = t2

	rep1 := graph.ReplaceBySource(nil, measuredSnap.Triples())
	rep2 := graph.ReplaceBySource(rep1.Triples, invalidatedSnap.Triples())
	if len(rep2.Stale) != 0 {
		t.Fatalf("ReplaceBySource rejected invalidated heading as stale: %+v", rep2.Stale)
	}
	for _, tr := range rep2.Triples {
		if tr.Predicate == PredicateKinematicsHeadingDeg {
			if tr.Confidence != 0.0 || tr.Context != "" || tr.Object != 0.0 || !tr.Timestamp.Equal(t2) {
				t.Fatalf("ReplaceBySource invalidated heading triple = %+v, want Object=0 Confidence=0 Timestamp=%v", tr, t2)
			}
		}
	}
}

// spec: mavlink-ingest / UXS consumer vocabulary pack and ADR-102 vehicle entity identity
func TestVehicleKeyAndEndpointEntityID(t *testing.T) {
	v4Peer := netip.MustParseAddrPort("127.0.0.1:14561")
	v4MappedAddr := netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 127, 0, 0, 1})
	v4MappedPeer := netip.AddrPortFrom(v4MappedAddr, 14561)
	v6LoopPeer := netip.MustParseAddrPort("[::1]:14562")
	v6ZonePeer := netip.MustParseAddrPort("[fe80::1234:abcd%en0]:14563")
	maxZone := strings.Repeat("z", MaxIPv6ZoneBytes)
	v6MaxZonePeer := netip.AddrPortFrom(netip.MustParseAddr("fe80::1").WithZone(maxZone), 65535)

	k4, err := FormatVehicleKey(v4Peer, 1)
	if err != nil {
		t.Fatalf("FormatVehicleKey(v4Peer): %v", err)
	}
	if k4 != "v4-127-0-0-1-p14561-s1" {
		t.Fatalf("k4 = %q, want v4-127-0-0-1-p14561-s1", k4)
	}
	k4Mapped, err := FormatVehicleKey(v4MappedPeer, 1)
	if err != nil || k4Mapped != k4 {
		t.Fatalf("FormatVehicleKey(v4MappedPeer) = (%q, %v), want (%q, nil)", k4Mapped, err, k4)
	}

	k6, err := FormatVehicleKey(v6LoopPeer, 254)
	if err != nil {
		t.Fatalf("FormatVehicleKey(v6LoopPeer): %v", err)
	}
	if k6 != "v6-00000000000000000000000000000001-p14562-s254" {
		t.Fatalf("k6 = %q", k6)
	}

	k6Zone, err := FormatVehicleKey(v6ZonePeer, 7)
	if err != nil {
		t.Fatalf("FormatVehicleKey(v6ZonePeer): %v", err)
	}
	if k6Zone != "v6-fe80000000000000000000001234abcd-z656e30-p14563-s7" {
		t.Fatalf("k6Zone = %q", k6Zone)
	}

	k6MaxZone, err := FormatVehicleKey(v6MaxZonePeer, 1)
	if err != nil {
		t.Fatalf("FormatVehicleKey(v6MaxZonePeer): %v", err)
	}

	for _, tc := range []struct {
		key      string
		wantPeer netip.AddrPort
		wantSys  uint8
	}{
		{key: k4, wantPeer: v4Peer, wantSys: 1},
		{key: k6, wantPeer: v6LoopPeer, wantSys: 254},
		{key: k6Zone, wantPeer: v6ZonePeer, wantSys: 7},
		{key: k6MaxZone, wantPeer: v6MaxZonePeer, wantSys: 1},
	} {
		parsed, pErr := ParseVehicleKey(tc.key)
		if pErr != nil {
			t.Fatalf("ParseVehicleKey(%q): %v", tc.key, pErr)
		}
		if !parsed.HasEndpoint || parsed.Endpoint != tc.wantPeer || parsed.SysID != tc.wantSys || parsed.Key != tc.key {
			t.Fatalf("ParseVehicleKey(%q) = %+v, want peer=%v sysid=%d", tc.key, parsed, tc.wantPeer, tc.wantSys)
		}
		ep, sys, epErr := ParseEndpointVehicleKey(tc.key)
		if epErr != nil || ep != tc.wantPeer || sys != tc.wantSys {
			t.Fatalf("ParseEndpointVehicleKey(%q) = (%v, %d, %v)", tc.key, ep, sys, epErr)
		}
		eid, idErr := VehicleEntityIDForEndpoint("boxbotix", "bbops", tc.wantPeer, tc.wantSys)
		if idErr != nil {
			t.Fatalf("VehicleEntityIDForEndpoint(%q): %v", tc.key, idErr)
		}
		if err := semtypes.ValidateEntityID(eid); err != nil {
			t.Fatalf("ValidateEntityID(%q): %v", eid, err)
		}
		parsedEID, eidErr := ParseVehicleEntityID(eid)
		if eidErr != nil {
			t.Fatalf("ParseVehicleEntityID(%q): %v", eid, eidErr)
		}
		if parsedEID.Org != "boxbotix" || parsedEID.Platform != "bbops" || !parsedEID.HasEndpoint || parsedEID.Endpoint != tc.wantPeer || parsedEID.SysID != tc.wantSys || parsedEID.Key != tc.key {
			t.Fatalf("ParseVehicleEntityID(%q) = %+v", eid, parsedEID)
		}
	}

	// Legacy bare sysid parses via ParseVehicleKey and ParseVehicleEntityID, but fails ParseEndpointVehicleKey.
	legacyKey, err := ParseVehicleKey("42")
	if err != nil || legacyKey.HasEndpoint || legacyKey.SysID != 42 || legacyKey.Key != "42" {
		t.Fatalf("ParseVehicleKey(42) = (%+v, %v)", legacyKey, err)
	}
	if _, _, err := ParseEndpointVehicleKey("42"); err == nil {
		t.Fatal("ParseEndpointVehicleKey(42) succeeded, want error")
	}
	legacyEID, err := ParseVehicleEntityID("boxbotix.bbops.robotics.uxs.vehicle.42")
	if err != nil || legacyEID.HasEndpoint || legacyEID.SysID != 42 || legacyEID.Org != "boxbotix" || legacyEID.Platform != "bbops" {
		t.Fatalf("ParseVehicleEntityID(legacy) = (%+v, %v)", legacyEID, err)
	}

	invalidPeers := []struct {
		name  string
		peer  netip.AddrPort
		sysid uint8
	}{
		{name: "zero AddrPort", peer: netip.AddrPort{}, sysid: 1},
		{name: "port 0", peer: netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), 0), sysid: 1},
		{name: "unspecified v4", peer: netip.MustParseAddrPort("0.0.0.0:14550"), sysid: 1},
		{name: "unspecified v6", peer: netip.MustParseAddrPort("[::]:14550"), sysid: 1},
		{name: "unspecified 4in6", peer: netip.AddrPortFrom(netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 0, 0, 0, 0}), 14550), sysid: 1},
		{name: "4in6 with zone", peer: netip.AddrPortFrom(v4MappedAddr.WithZone("en0"), 14550), sysid: 1},
		{name: "v6 zone > 32B", peer: netip.AddrPortFrom(netip.MustParseAddr("fe80::1").WithZone(strings.Repeat("a", MaxIPv6ZoneBytes+1)), 14550), sysid: 1},
		{name: "v6 zone with percent", peer: netip.AddrPortFrom(netip.MustParseAddr("fe80::1").WithZone("en%0"), 14550), sysid: 1},
		{name: "v6 zone with bracket", peer: netip.AddrPortFrom(netip.MustParseAddr("fe80::1").WithZone("en]0"), 14550), sysid: 1},
		{name: "v6 zone with space", peer: netip.AddrPortFrom(netip.MustParseAddr("fe80::1").WithZone("en 0"), 14550), sysid: 1},
		{name: "sysid 0", peer: v4Peer, sysid: 0},
		{name: "sysid 255", peer: v4Peer, sysid: 255},
	}
	for _, tc := range invalidPeers {
		if got, fErr := FormatVehicleKey(tc.peer, tc.sysid); fErr == nil {
			t.Fatalf("%s: FormatVehicleKey succeeded with %q", tc.name, got)
		}
	}

	invalidKeys := []string{
		"",
		"0",
		"255",
		"01",
		"-1",
		"v4-0-0-0-0-p14550-s1",
		"v4-127-0-0-01-p14550-s1",
		"v4-256-0-0-1-p14550-s1",
		"v4-127-0-0-1-p0-s1",
		"v4-127-0-0-1-p01455-s1",
		"v4-127-0-0-1-p65536-s1",
		"v4-127-0-0-1-p14550-s0",
		"v4-127-0-0-1-p14550-s255",
		"v4-127-0-0-1-p14550-s01",
		"v4-127-0-0-1-14550-s1",
		"v4-127-0-0-1-p14550-1",
		"v4-127-0-0-1-p14550-s1-extra",
		"v6-00000000000000000000000000000000-p14550-s1",
		"v6-00000000000000000000ffff7f000001-p14550-s1",
		"v6-FE80000000000000000000001234ABCD-p14550-s1",
		"v6-fe80-p14550-s1",
		"v6-fe80000000000000000000001234abcd-z-p14550-s1",
		"v6-fe80000000000000000000001234abcd-z656E30-p14550-s1",
		"v6-fe80000000000000000000001234abcd-z25-p14550-s1",
		"v6-fe80000000000000000000001234abcd-z" + strings.Repeat("61", MaxIPv6ZoneBytes+1) + "-p14550-s1",
	}
	for _, bad := range invalidKeys {
		if got, pErr := ParseVehicleKey(bad); pErr == nil {
			t.Fatalf("ParseVehicleKey(%q) succeeded: %+v", bad, got)
		}
	}

	// Reject >256-byte endpoint entity ID and non-vehicle 6-part entity IDs.
	longOrg := strings.Repeat("a", 240)
	if got, lErr := VehicleEntityIDForEndpoint(longOrg, "bbops", v4Peer, 1); lErr == nil {
		t.Fatalf("oversized VehicleEntityIDForEndpoint succeeded: %q", got)
	}
	if _, pErr := ParseVehicleEntityID("boxbotix.bbops.situational.cop.contact.alpha-1"); pErr == nil {
		t.Fatal("ParseVehicleEntityID accepted external cop contact")
	}
	if _, pErr := ParseVehicleEntityID(strings.Repeat("a", 257)); pErr == nil {
		t.Fatal("ParseVehicleEntityID accepted >256-byte string")
	}
}

// spec: mavlink-ingest / Constant-predicate Graphable vehicle snapshot payload
func TestVehicleSnapshotEndpointEntityIDAndConstantPredicates(t *testing.T) {
	peer := netip.MustParseAddrPort("127.0.0.1:14561")
	snap, err := NewVehicleSnapshotForEndpoint("boxbotix", "bbops", peer, 1, DomainQuadcopter)
	if err != nil {
		t.Fatalf("NewVehicleSnapshotForEndpoint: %v", err)
	}
	if err := snap.Validate(); err != nil {
		t.Fatalf("snap.Validate: %v", err)
	}
	wantID := "boxbotix.bbops.robotics.uxs.vehicle.v4-127-0-0-1-p14561-s1"
	if got := snap.EntityID(); got != wantID {
		t.Fatalf("snap.EntityID() = %q, want %q", got, wantID)
	}
	triples := snap.Triples()
	wantOrder := SnapshotPredicates()
	if len(triples) != len(wantOrder) {
		t.Fatalf("len(triples) = %d, want %d", len(triples), len(wantOrder))
	}
	for i, tr := range triples {
		if tr.Subject != wantID || tr.Predicate != wantOrder[i] {
			t.Fatalf("triple[%d] = (%q, %q), want (%q, %q)", i, tr.Subject, tr.Predicate, wantID, wantOrder[i])
		}
	}

	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var decoded VehicleSnapshot
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if decoded.Endpoint != "127.0.0.1:14561" || decoded.EntityID() != wantID {
		t.Fatalf("decoded endpoint/entityID = (%q, %q)", decoded.Endpoint, decoded.EntityID())
	}

	for _, badEndpoint := range []string{
		" 127.0.0.1:14561",
		"127.0.0.1:14561 ",
		"not-an-endpoint",
		"0.0.0.0:14561",
		"[::]:14561",
		"127.0.0.1:0",
	} {
		bad := *snap
		bad.Endpoint = badEndpoint
		if err := bad.Validate(); err == nil {
			t.Fatalf("Validate(%q) succeeded, want error", badEndpoint)
		}
		if got := bad.EntityID(); got != "" {
			t.Fatalf("EntityID(%q) = %q, want empty", badEndpoint, got)
		}
	}
}

func referenceValidIPv6Zone(zone string) bool {
	if len(zone) == 0 || len(zone) > 32 {
		return false
	}
	for i := 0; i < len(zone); i++ {
		c := zone[i]
		if c < 0x21 || c > 0x7e || c == '%' || c == '[' || c == ']' || c == '/' {
			return false
		}
	}
	return true
}

func referenceValidEndpointAndSysID(useV4 bool, addrBytes []byte, zone string, port uint16, sysid uint8) (netip.AddrPort, bool) {
	if port == 0 || sysid < 1 || sysid > 254 {
		return netip.AddrPort{}, false
	}
	if useV4 {
		if len(addrBytes) < 4 {
			return netip.AddrPort{}, false
		}
		var b4 [4]byte
		copy(b4[:], addrBytes[:4])
		if b4 == ([4]byte{}) {
			return netip.AddrPort{}, false
		}
		return netip.AddrPortFrom(netip.AddrFrom4(b4), port), true
	}
	if len(addrBytes) < 16 {
		return netip.AddrPort{}, false
	}
	var b16 [16]byte
	copy(b16[:], addrBytes[:16])
	isV4Mapped := b16[0] == 0 && b16[1] == 0 && b16[2] == 0 && b16[3] == 0 &&
		b16[4] == 0 && b16[5] == 0 && b16[6] == 0 && b16[7] == 0 &&
		b16[8] == 0 && b16[9] == 0 && b16[10] == 0xff && b16[11] == 0xff
	if isV4Mapped {
		if zone != "" {
			return netip.AddrPort{}, false
		}
		var b4 [4]byte
		copy(b4[:], b16[12:16])
		if b4 == ([4]byte{}) {
			return netip.AddrPort{}, false
		}
		return netip.AddrPortFrom(netip.AddrFrom4(b4), port), true
	}
	if b16 == ([16]byte{}) {
		return netip.AddrPort{}, false
	}
	if zone != "" && !referenceValidIPv6Zone(zone) {
		return netip.AddrPort{}, false
	}
	return netip.AddrPortFrom(netip.AddrFrom16(b16).WithZone(zone), port), true
}

// spec: mavlink-ingest / UXS consumer vocabulary pack and ADR-102 vehicle entity identity
func TestIPv6ZoneUnspecifiedSlashAndBOMRejections(t *testing.T) {
	badPeers := []netip.AddrPort{
		netip.MustParseAddrPort("[::%en0]:14550"),
		netip.AddrPortFrom(netip.MustParseAddr("::ffff:127.0.0.1").WithZone("en0"), 14550),
		netip.AddrPortFrom(netip.MustParseAddr("::ffff:0.0.0.0").WithZone("en0"), 14550),
		netip.AddrPortFrom(netip.MustParseAddr("fe80::1").WithZone("a/b"), 14550),
		netip.AddrPortFrom(netip.MustParseAddr("fe80::1").WithZone("\xef\xbb\xbfen0"), 14550),
	}
	for _, peer := range badPeers {
		if norm, err := NormalizeVehicleEndpoint(peer); err == nil {
			t.Fatalf("NormalizeVehicleEndpoint(%v) succeeded with %v, want error", peer, norm)
		}
		if key, err := FormatVehicleKey(peer, 1); err == nil {
			t.Fatalf("FormatVehicleKey(%v, 1) succeeded with %q, want error", peer, key)
		}
	}

	badKeys := []string{
		"v6-00000000000000000000000000000000-z656e30-p14550-s1",
		"v6-00000000000000000000ffff7f000001-z656e30-p14550-s1",
		"v6-fe800000000000000000000000000001-z612f62-p14550-s1",
		"v6-fe800000000000000000000000000001-zefbbbf656e30-p14550-s1",
	}
	for _, key := range badKeys {
		if parsed, err := ParseVehicleKey(key); err == nil {
			t.Fatalf("ParseVehicleKey(%q) succeeded with %+v, want error", key, parsed)
		}
	}
}

// spec: mavlink-ingest / UXS consumer vocabulary pack and ADR-102 vehicle entity identity
func FuzzFormatParseVehicleKey(f *testing.F) {
	f.Add(true, []byte{127, 0, 0, 1}, "", uint16(14550), uint8(1), "v4-127-0-0-1-p14550-s1")
	f.Add(false, []byte{0xfe, 0x80, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}, "en0", uint16(14561), uint8(254), "v6-fe800000000000000000000000000001-z656e30-p14561-s254")
	f.Add(false, []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 10, 0, 0, 2}, "", uint16(14550), uint8(7), "v6-00000000000000000000ffff0a000002-p14550-s7")
	f.Add(true, []byte{0, 0, 0, 0}, "", uint16(0), uint8(0), "42")
	f.Add(false, make([]byte, 16), "en0", uint16(14550), uint8(1), "v6-00000000000000000000000000000000-z656e30-p14550-s1")
	f.Add(false, []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 127, 0, 0, 1}, "en0", uint16(14550), uint8(1), "v6-00000000000000000000ffff7f000001-z656e30-p14550-s1")
	f.Add(false, []byte{0xfe, 0x80, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}, "a/b", uint16(14550), uint8(1), "v6-fe800000000000000000000000000001-zefbbbf656e30-p14550-s1")

	f.Fuzz(func(t *testing.T, useV4 bool, addrBytes []byte, zone string, port uint16, sysid uint8, rawKey string) {
		var addr netip.Addr
		if useV4 {
			if len(addrBytes) >= 4 {
				var b4 [4]byte
				copy(b4[:], addrBytes[:4])
				addr = netip.AddrFrom4(b4)
				if zone != "" {
					addr = addr.WithZone(zone)
				}
			}
		} else if len(addrBytes) >= 16 {
			var b16 [16]byte
			copy(b16[:], addrBytes[:16])
			addr = netip.AddrFrom16(b16)
			if zone != "" {
				addr = addr.WithZone(zone)
			}
		}
		if addr.IsValid() {
			peer := netip.AddrPortFrom(addr, port)
			key, err := FormatVehicleKey(peer, sysid)
			wantNorm, wantOK := referenceValidEndpointAndSysID(useV4, addrBytes, zone, port, sysid)
			if wantOK && err != nil {
				t.Fatalf("FormatVehicleKey(%v, %d) failed unexpectedly: %v", peer, sysid, err)
			}
			if !wantOK && err == nil {
				t.Fatalf("FormatVehicleKey(%v, %d) succeeded with %q, want error", peer, sysid, key)
			}
			if err == nil {
				parsed, pErr := ParseVehicleKey(key)
				if pErr != nil {
					t.Fatalf("ParseVehicleKey(%q) failed after FormatVehicleKey: %v", key, pErr)
				}
				if !parsed.HasEndpoint || parsed.Endpoint != wantNorm || parsed.SysID != sysid || parsed.Key != key {
					t.Fatalf("round-trip mismatch for %q: got %+v, want peer=%v sysid=%d", key, parsed, wantNorm, sysid)
				}
				// String endpoint serialization must also round-trip through netip.ParseAddrPort.
				reparsedAP, apErr := netip.ParseAddrPort(wantNorm.String())
				if apErr != nil || reparsedAP != wantNorm {
					t.Fatalf("netip.ParseAddrPort(%q) = (%v, %v), want %v", wantNorm.String(), reparsedAP, apErr, wantNorm)
				}
				eid, eidErr := VehicleEntityIDForEndpoint("boxbotix", "bbops", peer, sysid)
				if eidErr != nil {
					t.Fatalf("VehicleEntityIDForEndpoint(%v, %d): %v", peer, sysid, eidErr)
				}
				parsedEID, peErr := ParseVehicleEntityID(eid)
				if peErr != nil || parsedEID.Endpoint != wantNorm || parsedEID.SysID != sysid || parsedEID.Key != key {
					t.Fatalf("ParseVehicleEntityID(%q) = (%+v, %v)", eid, parsedEID, peErr)
				}
			}
		}

		if parsedRaw, err := ParseVehicleKey(rawKey); err == nil {
			if parsedRaw.HasEndpoint {
				reformatted, fErr := FormatVehicleKey(parsedRaw.Endpoint, parsedRaw.SysID)
				if fErr != nil || reformatted != rawKey {
					t.Fatalf("non-bijective ParseVehicleKey(%q) -> FormatVehicleKey = (%q, %v)", rawKey, reformatted, fErr)
				}
			} else {
				wantLegacy := slices.Contains([]uint8{parsedRaw.SysID}, parsedRaw.SysID)
				if !wantLegacy || parsedRaw.SysID < MinSysID || parsedRaw.SysID > MaxSysID {
					t.Fatalf("invalid legacy ParseVehicleKey(%q) = %+v", rawKey, parsedRaw)
				}
			}
		}
	})
}
