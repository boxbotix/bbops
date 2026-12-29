package e2eharness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/boxbotix/bbops/internal/host"
	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/boxbotix/bbops/internal/mocksitl"
	"github.com/boxbotix/bbops/internal/uxsvocab"
	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/payloadregistry"
	semtypes "github.com/c360studio/semengine/pkg/types"
	"github.com/c360studio/semengine/vocabulary"
)

const (
	defaultOriginLatDeg = 37.7749
	defaultOriginLonDeg = -122.4194
	defaultOriginAltM   = 10.0

	defaultTelemetryInterval = 50 * time.Millisecond
)

var (
	externalContactPayloadType = message.Type{Domain: "e2e", Category: "contact", Version: "v1"}
	missionNodePayloadType     = message.Type{Domain: "ops", Category: "mission", Version: "v1"}
)

// PeerStats summarizes signature- and watermark-verified inbound actuation frames
// received by a simulated signed vehicle peer.
type PeerStats = mocksitl.PeerStats

// Options configures an ephemeral loopback bbops E2E stack.
type Options struct {
	UIDir             string
	TilesDir          string
	VideoConfigPath   string
	DataDir           string
	TelemetryInterval time.Duration
	// BenchGate4 runs a single pre-EKF pose-less direct-bench vehicle (HEARTBEAT + SYS_STATUS + STATUSTEXT only)
	// whose #76 commands reply with wire MAV_RESULT_DENIED without mutating vehicle state.
	BenchGate4 bool
	// Signing boots bbops with an ephemeral 32-byte 0600 MAVLink v2 signing key and runs a
	// signed direct-bench Rover peer verifying all outbound bbops frames and signing telemetry.
	Signing bool
}

// VehicleIDs identifies the 3 canonical multi-domain UXS entities streamed by Stack.
type VehicleIDs struct {
	Quadcopter  string `json:"quadcopter"`
	Rover       string `json:"rover"`
	SurfaceBoat string `json:"surfaceBoat"`
}

// StackInfo summarizes the bound endpoints and seeded entity IDs for a running Stack.
type StackInfo struct {
	Ready             bool       `json:"ready"`
	BaseURL           string     `json:"baseURL"`
	UDPAddr           string     `json:"udpAddr"`
	Org               string     `json:"org"`
	Platform          string     `json:"platform"`
	Vehicles          VehicleIDs `json:"vehicles"`
	ExternalContactID string     `json:"externalContactId"`
	CorridorEntityID  string     `json:"corridorEntityId"`
}

// ExternalContactSeed is a non-UXS external COP contact Graphable fixture published
// into `entity.>` -> `graph-ingest` -> `ENTITY_STATES` for E2E verification.
type ExternalContactSeed struct {
	ID                string     `json:"id"`
	Title             string     `json:"title"`
	ContactType       string     `json:"contact_type"`
	Source            string     `json:"source,omitempty"`
	FeedStatus        string     `json:"feed_status,omitempty"`
	Latitude          float64    `json:"latitude"`
	Longitude         float64    `json:"longitude"`
	Altitude          *float64   `json:"altitude,omitempty"`
	ObservedAt        *time.Time `json:"observed_at,omitempty"`
	ReceivedAt        *time.Time `json:"received_at,omitempty"`
	ExpiresAt         *time.Time `json:"expires_at,omitempty"`
	UncertaintyMeters *float64   `json:"uncertainty_meters,omitempty"`
	MonitorsEntityID  string     `json:"monitors_entity_id,omitempty"`
	CorridorEntityID  string     `json:"corridor_entity_id,omitempty"`
}

func (s *ExternalContactSeed) Schema() message.Type { return externalContactPayloadType }

func (s *ExternalContactSeed) IndexingProfile() string { return vocabulary.IndexingProfileControl }

func (s *ExternalContactSeed) Validate() error {
	if s == nil {
		return errors.New("e2eharness: nil external contact seed")
	}
	parts := strings.Split(s.ID, ".")
	if len(parts) != 6 || parts[3] != "cop" {
		return fmt.Errorf("e2eharness: external contact ID %q must have 6 segments with domain 'cop'", s.ID)
	}
	if _, err := semtypes.ParseEntityID(s.ID); err != nil {
		return fmt.Errorf("e2eharness: invalid external contact ID %q: %w", s.ID, err)
	}
	if strings.TrimSpace(s.Title) == "" {
		return errors.New("e2eharness: external contact title required")
	}
	if math.IsNaN(s.Latitude) || math.IsInf(s.Latitude, 0) || s.Latitude < -90 || s.Latitude > 90 {
		return fmt.Errorf("e2eharness: invalid latitude %v", s.Latitude)
	}
	if math.IsNaN(s.Longitude) || math.IsInf(s.Longitude, 0) || s.Longitude < -180 || s.Longitude > 180 {
		return fmt.Errorf("e2eharness: invalid longitude %v", s.Longitude)
	}
	if s.MonitorsEntityID != "" {
		if _, err := semtypes.ParseEntityID(s.MonitorsEntityID); err != nil {
			return fmt.Errorf("e2eharness: invalid monitors_entity_id %q: %w", s.MonitorsEntityID, err)
		}
	}
	if s.CorridorEntityID != "" {
		if _, err := semtypes.ParseEntityID(s.CorridorEntityID); err != nil {
			return fmt.Errorf("e2eharness: invalid corridor_entity_id %q: %w", s.CorridorEntityID, err)
		}
	}
	for _, tr := range s.Triples() {
		if _, err := vocabulary.ParsePredicate(tr.Predicate); err != nil {
			return fmt.Errorf("e2eharness: invalid predicate %q: %w", tr.Predicate, err)
		}
	}
	return nil
}

func (s *ExternalContactSeed) MarshalJSON() ([]byte, error) {
	type alias ExternalContactSeed
	return json.Marshal((*alias)(s))
}

func (s *ExternalContactSeed) UnmarshalJSON(data []byte) error {
	type alias ExternalContactSeed
	return json.Unmarshal(data, (*alias)(s))
}

func (s *ExternalContactSeed) EntityID() string { return s.ID }

func (s *ExternalContactSeed) Triples() []message.Triple {
	if s == nil || s.ID == "" {
		return nil
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	src := s.Source
	if src == "" {
		src = "e2e-cop-fixture"
	}
	add := func(pred string, obj any) message.Triple {
		return message.Triple{
			Subject:    s.ID,
			Predicate:  pred,
			Object:     obj,
			Source:     src,
			Timestamp:  now,
			Confidence: 1.0,
		}
	}
	triples := []message.Triple{
		add("dc.terms.title", s.Title),
		add("geo.location.latitude", s.Latitude),
		add("geo.location.longitude", s.Longitude),
	}
	if s.Altitude != nil {
		triples = append(triples, add("geo.location.altitude", *s.Altitude))
	}
	if s.ContactType != "" {
		triples = append(triples, add("cop.contact.type", s.ContactType))
	}
	if s.Source != "" {
		triples = append(triples, add("cop.contact.source", s.Source))
	}
	if s.FeedStatus != "" {
		triples = append(triples, add("cop.feed.status", s.FeedStatus))
	}
	if s.ObservedAt != nil {
		triples = append(triples, add("cop.time.observed", s.ObservedAt.UTC().Format(time.RFC3339Nano)))
	}
	if s.ReceivedAt != nil {
		triples = append(triples, add("cop.time.received", s.ReceivedAt.UTC().Format(time.RFC3339Nano)))
	}
	if s.ExpiresAt != nil {
		triples = append(triples, add("cop.time.expires", s.ExpiresAt.UTC().Format(time.RFC3339Nano)))
	}
	if s.UncertaintyMeters != nil {
		triples = append(triples, add("cop.location.uncertainty-m", *s.UncertaintyMeters))
	}
	if s.MonitorsEntityID != "" {
		triples = append(triples, add("cop.contact.monitors", s.MonitorsEntityID))
	}
	if s.CorridorEntityID != "" {
		triples = append(triples, add("cop.mission.corridor", s.CorridorEntityID))
	}
	return triples
}

type missionNodeSeed struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

func (m *missionNodeSeed) Schema() message.Type    { return missionNodePayloadType }
func (m *missionNodeSeed) IndexingProfile() string { return vocabulary.IndexingProfileControl }
func (m *missionNodeSeed) EntityID() string        { return m.ID }
func (m *missionNodeSeed) MarshalJSON() ([]byte, error) {
	type alias missionNodeSeed
	return json.Marshal((*alias)(m))
}
func (m *missionNodeSeed) UnmarshalJSON(data []byte) error {
	type alias missionNodeSeed
	return json.Unmarshal(data, (*alias)(m))
}
func (m *missionNodeSeed) Validate() error {
	if m == nil || m.ID == "" {
		return errors.New("e2eharness: mission node id required")
	}
	_, err := semtypes.ParseEntityID(m.ID)
	return err
}
func (m *missionNodeSeed) Triples() []message.Triple {
	return []message.Triple{
		{
			Subject:    m.ID,
			Predicate:  "dc.terms.title",
			Object:     m.Title,
			Source:     "e2e-mission-fixture",
			Timestamp:  time.Now().UTC().Truncate(time.Millisecond),
			Confidence: 1.0,
		},
	}
}

var (
	_ graph.Graphable = (*ExternalContactSeed)(nil)
	_ graph.Graphable = (*missionNodeSeed)(nil)
)

// Stack composes a live ephemeral loopback bbops runtime with internal/mocksitl.Swarm
// and SKG external-contact fixtures for headless browser E2E suites.
type Stack struct {
	rt          *host.Runtime
	swarm       *mocksitl.Swarm
	ownedTmpDir string
	info        StackInfo
	signingKey  mavcodec.SigningKey
	wrongKey    mavcodec.SigningKey
	stopOnce    sync.Once
}

func clampRate(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// StartStack boots an ephemeral loopback bbops runtime serving opts.UIDir, starts an
// internal/mocksitl.Swarm configured for Default (3-vehicle orbiting fleet), BenchGate4
// (pose-less direct-bench Quadcopter), or Signing (signed direct-bench Rover), and seeds
// external COP contact + 2-hop mission fixtures into ENTITY_STATES.
func StartStack(ctx context.Context, opts Options) (*Stack, error) {
	uiDir := strings.TrimSpace(opts.UIDir)
	if uiDir == "" {
		return nil, errors.New("e2eharness: UIDir is required")
	}
	indexInfo, err := os.Stat(filepath.Join(uiDir, "index.html"))
	if err != nil || indexInfo.IsDir() {
		return nil, fmt.Errorf("e2eharness: UIDir %q missing compiled index.html", uiDir)
	}

	var ownedTmpDir string
	dataDir := strings.TrimSpace(opts.DataDir)
	if dataDir == "" {
		ownedTmpDir, err = os.MkdirTemp("", "bbops-e2e-data-*")
		if err != nil {
			return nil, fmt.Errorf("e2eharness: create temp data dir: %w", err)
		}
		dataDir = ownedTmpDir
	}

	interval := opts.TelemetryInterval
	if interval <= 0 {
		interval = defaultTelemetryInterval
	}

	cleanupTmp := func() {
		if ownedTmpDir != "" {
			_ = os.RemoveAll(ownedTmpDir)
		}
	}

	var signingKeyPath string
	var signingKey, wrongKey mavcodec.SigningKey
	if opts.Signing {
		rawKey := make([]byte, mavcodec.SigningKeySize)
		rawWrong := make([]byte, mavcodec.SigningKeySize)
		for i := range rawKey {
			rawKey[i] = byte(0x31 + i)
			rawWrong[i] = byte(0x91 + i)
		}
		signingKey, err = mavcodec.NewSigningKey(rawKey)
		if err != nil {
			cleanupTmp()
			return nil, err
		}
		wrongKey, err = mavcodec.NewSigningKey(rawWrong)
		if err != nil {
			cleanupTmp()
			return nil, err
		}
		signingKeyPath = filepath.Join(dataDir, "e2e-mavlink-signing.key")
		if err := os.WriteFile(signingKeyPath, rawKey, 0o600); err != nil {
			cleanupTmp()
			return nil, fmt.Errorf("e2eharness: write signing key: %w", err)
		}
		if err := os.Chmod(signingKeyPath, 0o600); err != nil {
			cleanupTmp()
			return nil, fmt.Errorf("e2eharness: chmod signing key: %w", err)
		}
	}

	rt, err := host.StartEphemeral(ctx, host.Options{
		DataDir:               dataDir,
		UIDir:                 uiDir,
		TilesDir:              opts.TilesDir,
		VideoConfigPath:       opts.VideoConfigPath,
		VideoConfigFileSet:    opts.VideoConfigPath != "",
		MAVLinkSigningKeyFile: signingKeyPath,
		Version:               "v0.1.0-e2e",
		Overrides: host.PortOverrides{
			MetricsPort: -1,
		},
		RegisterPayloads: func(reg *payloadregistry.Registry) error {
			if regErr := reg.Register(&payloadregistry.Registration{
				Factory:     func() any { return &ExternalContactSeed{} },
				Domain:      externalContactPayloadType.Domain,
				Category:    externalContactPayloadType.Category,
				Version:     externalContactPayloadType.Version,
				Description: "E2E external COP contact fixture payload",
			}); regErr != nil {
				return regErr
			}
			return reg.Register(&payloadregistry.Registration{
				Factory:     func() any { return &missionNodeSeed{} },
				Domain:      missionNodePayloadType.Domain,
				Category:    missionNodePayloadType.Category,
				Version:     missionNodePayloadType.Version,
				Description: "E2E mission corridor neighbor fixture payload",
			})
		},
	}, 4)
	if err != nil {
		cleanupTmp()
		return nil, fmt.Errorf("e2eharness: start runtime: %w", err)
	}

	readyCtx, readyCancel := context.WithTimeout(ctx, 20*time.Second)
	err = rt.WaitReady(readyCtx)
	readyCancel()
	if err != nil {
		_ = rt.Stop(context.Background())
		cleanupTmp()
		return nil, fmt.Errorf("e2eharness: wait ready: %w", err)
	}

	endpoints := rt.Endpoints()
	platform := rt.Platform()
	contactID := fmt.Sprintf("%s.%s.sensor.cop.vessel.harbor-buoy-7", platform.Org, platform.Platform)
	corridorID := fmt.Sprintf("%s.%s.mission.ops.corridor.channel-north", platform.Org, platform.Platform)

	stack := &Stack{
		rt:          rt,
		ownedTmpDir: ownedTmpDir,
		signingKey:  signingKey,
		wrongKey:    wrongKey,
		info: StackInfo{
			Ready:             true,
			BaseURL:           endpoints.HTTPBaseURL,
			UDPAddr:           endpoints.MAVLinkUDPAddr,
			Org:               platform.Org,
			Platform:          platform.Platform,
			ExternalContactID: contactID,
			CorridorEntityID:  corridorID,
		},
	}

	kinHz := clampRate(float64(time.Second)/float64(interval), mocksitl.MinKinematicsHz, mocksitl.MaxKinematicsHz)
	hbHz := clampRate(kinHz/10.0, 1.0, mocksitl.MaxHeartbeatHz)
	var peers []mocksitl.PeerSpec
	if opts.BenchGate4 {
		stack.info.ExternalContactID = ""
		stack.info.CorridorEntityID = ""
		kinHz = 2.0
		hbHz = 1.0
		peers = []mocksitl.PeerSpec{
			{
				SysID:    1,
				Domain:   mavcodec.DomainQuadcopter,
				LinkTier: mavcodec.LinkTierDirectBench,
				Mode:     mavcodec.ModeDisarmed,
				PoseLess: true,
			},
		}
	} else if opts.Signing {
		stack.info.ExternalContactID = ""
		stack.info.CorridorEntityID = ""
		peers = []mocksitl.PeerSpec{
			{
				SysID:    1,
				Domain:   mavcodec.DomainRover,
				LinkTier: mavcodec.LinkTierDirectBench,
				Mode:     mavcodec.ModeTeleopVelocity,
				NED:      &[3]float64{12.0, -8.0, 0.0},
			},
		}
	} else {
		peers = []mocksitl.PeerSpec{
			{
				SysID:    1,
				Domain:   mavcodec.DomainQuadcopter,
				LinkTier: mavcodec.LinkTierSITLLocal,
				Mode:     mavcodec.ModeAutonomousVelocity,
			},
			{
				SysID:    2,
				Domain:   mavcodec.DomainRover,
				LinkTier: mavcodec.LinkTierMeshHighRate,
				Mode:     mavcodec.ModeAutonomousVelocity,
			},
			{
				SysID:    3,
				Domain:   mavcodec.DomainSurfaceBoat,
				LinkTier: mavcodec.LinkTierDirectBench,
				Mode:     mavcodec.ModeAutonomousVelocity,
			},
		}
	}

	swarm, err := mocksitl.Start(ctx, mocksitl.Config{
		TargetAddr:   endpoints.MAVLinkUDPAddr,
		KinematicsHz: kinHz,
		HeartbeatHz:  hbHz,
		OriginLLA:    [3]float64{defaultOriginLatDeg, defaultOriginLonDeg, defaultOriginAltM},
		HasOriginLLA: true,
		SigningKey:   signingKey,
		Peers:        peers,
	})
	if err != nil {
		_ = stack.Stop(context.Background())
		return nil, fmt.Errorf("e2eharness: start mocksitl swarm: %w", err)
	}
	stack.swarm = swarm

	var quadID, roverID, boatID string
	for _, spec := range peers {
		ap, ok := swarm.VehicleLocalAddr(spec.SysID)
		if !ok {
			_ = stack.Stop(context.Background())
			return nil, fmt.Errorf("e2eharness: missing local UDP addr for sysid %d", spec.SysID)
		}
		vehID, idErr := uxsvocab.VehicleEntityIDForEndpoint(platform.Org, platform.Platform, ap, spec.SysID)
		if idErr != nil {
			_ = stack.Stop(context.Background())
			return nil, idErr
		}
		switch spec.SysID {
		case 1:
			quadID = vehID
		case 2:
			roverID = vehID
		case 3:
			boatID = vehID
		}
	}
	stack.info.Vehicles = VehicleIDs{Quadcopter: quadID, Rover: roverID, SurfaceBoat: boatID}

	if opts.BenchGate4 {
		if err := swarm.EmitStatusText(1, 6, "bench gate4 pre-ekf trunk online"); err != nil {
			_ = stack.Stop(context.Background())
			return nil, err
		}
	}

	if !opts.BenchGate4 && !opts.Signing {
		nowUTC := time.Now().UTC().Truncate(time.Millisecond)
		observedUTC := nowUTC.Add(-12500 * time.Millisecond)
		contactLLA, err := mocksitl.LocalNEDToLLA(
			[3]float64{-26.0, -24.0, 0.0},
			[3]float64{defaultOriginLatDeg, defaultOriginLonDeg, defaultOriginAltM},
		)
		if err != nil {
			_ = stack.Stop(context.Background())
			return nil, err
		}
		if err := stack.publishGraphable(ctx, &missionNodeSeed{
			ID:    corridorID,
			Title: "North Harbor Transit Corridor",
		}); err != nil {
			_ = stack.Stop(context.Background())
			return nil, err
		}
		// Seed distinct ObservedAt vs ReceivedAt while omitting ExpiresAt and UncertaintyMeters so both delayed-feed freshness and unknown-preserving fields are verified.
		if err := stack.UpsertExternalContact(ctx, ExternalContactSeed{
			ID:               contactID,
			Title:            "AIS Vessel Harbor-7",
			ContactType:      "surface-vessel",
			Source:           "ais-receiver-1",
			FeedStatus:       "live",
			Latitude:         contactLLA[0],
			Longitude:        contactLLA[1],
			ObservedAt:       &observedUTC,
			ReceivedAt:       &nowUTC,
			MonitorsEntityID: quadID,
			CorridorEntityID: corridorID,
		}); err != nil {
			_ = stack.Stop(context.Background())
			return nil, err
		}
	}

	if err := stack.waitInitialConvergence(ctx); err != nil {
		_ = stack.Stop(context.Background())
		return nil, err
	}

	return stack, nil
}

// Info returns the resolved HTTP/UDP endpoints and canonical seeded entity IDs.
func (s *Stack) Info() StackInfo { return s.info }

// UpsertExternalContact validates and publishes a non-UXS external COP contact
// entity into `entity.>` -> `graph-ingest` -> `ENTITY_STATES` and awaits KV convergence.
func (s *Stack) UpsertExternalContact(ctx context.Context, seed ExternalContactSeed) error {
	if err := seed.Validate(); err != nil {
		return err
	}
	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	kv, err := s.rt.NATSClient().GetKeyValueBucket(waitCtx, graph.BucketEntityStates)
	if err != nil {
		return fmt.Errorf("e2eharness: lookup ENTITY_STATES: %w", err)
	}
	var prevRev uint64
	if prior, getErr := kv.Get(waitCtx, seed.ID); getErr == nil && prior != nil {
		prevRev = prior.Revision()
	}
	if err := s.publishGraphable(waitCtx, &seed); err != nil {
		return err
	}
	for {
		if entry, getErr := kv.Get(waitCtx, seed.ID); getErr == nil && entry != nil && entry.Revision() > prevRev {
			return nil
		}
		select {
		case <-waitCtx.Done():
			return fmt.Errorf("e2eharness: timed out awaiting ENTITY_STATES upsert for %q: %w", seed.ID, waitCtx.Err())
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func (s *Stack) publishGraphable(ctx context.Context, payload message.Payload) error {
	graphable, ok := payload.(graph.Graphable)
	if !ok {
		return errors.New("e2eharness: payload does not implement graph.Graphable")
	}
	wireBytes, err := json.Marshal(message.NewBaseMessage(payload.Schema(), payload, "bbops-e2e-harness"))
	if err != nil {
		return fmt.Errorf("e2eharness: marshal BaseMessage: %w", err)
	}
	return s.rt.NATSClient().PublishToStream(ctx, "entity."+graphable.EntityID(), wireBytes)
}

func (s *Stack) requireSwarm() (*mocksitl.Swarm, error) {
	if s == nil || s.swarm == nil {
		return nil, errors.New("e2eharness: swarm is not running")
	}
	return s.swarm, nil
}

// PulseCRSFOverride switches sysid to P1 DirectCRSFOverride (HoldPosition + TeleopDeadmanClamped,
// preserving sysid's active LinkTier) and immediately sends a 0xB1 HEARTBEAT frame.
func (s *Stack) PulseCRSFOverride(sysid uint8) error {
	sw, err := s.requireSwarm()
	if err != nil {
		return err
	}
	return sw.PulseCRSFOverride(sysid)
}

// RestoreCompanionTeleop returns sysid to P2 CompanionTeleop (ModeTeleopVelocity when armed,
// ModeDisarmed when disarmed) while preserving its active LinkTier and immediately transmits a 0xB1 HEARTBEAT frame.
func (s *Stack) RestoreCompanionTeleop(sysid uint8) error {
	sw, err := s.requireSwarm()
	if err != nil {
		return err
	}
	return sw.RestoreCompanionTeleop(sysid)
}

// SetVehicleLinkTier switches sysid's 0xB1 LinkTier (`sitl-local`, `direct-bench`,
// `mesh-high-rate`, or `mesh-supervisory`) and immediately emits a 0xB1 HEARTBEAT frame.
func (s *Stack) SetVehicleLinkTier(sysid uint8, tier string) error {
	sw, err := s.requireSwarm()
	if err != nil {
		return err
	}
	var parsed mavcodec.LinkTier
	switch strings.ToLower(strings.TrimSpace(tier)) {
	case uxsvocab.LinkTierSITLLocal:
		parsed = mavcodec.LinkTierSITLLocal
	case uxsvocab.LinkTierDirectBench:
		parsed = mavcodec.LinkTierDirectBench
	case uxsvocab.LinkTierMeshHighRate:
		parsed = mavcodec.LinkTierMeshHighRate
	case uxsvocab.LinkTierMeshSupervisory:
		parsed = mavcodec.LinkTierMeshSupervisory
	default:
		return fmt.Errorf("e2eharness: unsupported link tier %q", tier)
	}
	return sw.SetVehicleLinkTier(sysid, parsed)
}

// SetDropCommandAck configures sysid to drop the next count outbound #77 COMMAND_ACK
// replies while applying the command once and withholding the state #0 HEARTBEAT through
// the ACK timeout so Swarm's existing heartbeat cadence reports the updated state afterward.
func (s *Stack) SetDropCommandAck(sysid uint8, count int) error {
	sw, err := s.requireSwarm()
	if err != nil {
		return err
	}
	return sw.SetDropCommandAck(sysid, count)
}

// GCSHeartbeatCount returns the number of outbound MAV_TYPE_GCS (#0) heartbeats
// received on sysid's simulated UDP peer socket from bbops.
func (s *Stack) GCSHeartbeatCount(sysid uint8) int {
	sw, err := s.requireSwarm()
	if err != nil {
		return 0
	}
	st, ok := sw.VehicleState(sysid)
	if !ok {
		return 0
	}
	return st.GCSHeartbeatCount
}

// TriggerTrunkPull simulates an instant CM5-to-MCU companion trunk disconnect
// (`companion_trunk_healthy = false`, `mcu-failsafe`, failsafe increment) for sysid.
func (s *Stack) TriggerTrunkPull(sysid uint8) error {
	sw, err := s.requireSwarm()
	if err != nil {
		return err
	}
	return sw.TriggerTrunkPull(sysid)
}

// RestoreTrunkHealth restores companion trunk health and P2 CompanionTeleop for sysid.
func (s *Stack) RestoreTrunkHealth(sysid uint8) error {
	sw, err := s.requireSwarm()
	if err != nil {
		return err
	}
	return sw.RestoreTrunkHealth(sysid)
}

// SetPeriodicTelemetryPaused suppresses or resumes periodic #0/#1/#31/#32/#33
// emissions in Swarm for sysid, resetting motion integration timestamps across the pause
// and emitting an immediate current-state #0 HEARTBEAT upon unpausing.
func (s *Stack) SetPeriodicTelemetryPaused(sysid uint8, paused bool) error {
	sw, err := s.requireSwarm()
	if err != nil {
		return err
	}
	return sw.SetPeriodicTelemetryPaused(sysid, paused)
}

// SetVehicleLocalKinematics updates sysid's simulated local NED position and velocity
// (exiting autonomous orbit cleanly without arming the 300 ms teleop deadman) and
// immediately transmits #32 LOCAL_POSITION_NED + #33 GLOBAL_POSITION_INT datagrams.
func (s *Stack) SetVehicleLocalKinematics(sysid uint8, ned, vel [3]float64) error {
	sw, err := s.requireSwarm()
	if err != nil {
		return err
	}
	return sw.SetVehicleLocalKinematics(sysid, ned, vel)
}

// EmitStatusText transmits a MAVLink #253 STATUSTEXT datagram from sysid's UDP peer socket.
func (s *Stack) EmitStatusText(sysid uint8, severity uint8, text string) error {
	sw, err := s.requireSwarm()
	if err != nil {
		return err
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || len(trimmed) > mavcodec.MaxStatusTextBytes {
		return fmt.Errorf("e2eharness: statustext %q must be 1..%d bytes", text, mavcodec.MaxStatusTextBytes)
	}
	return sw.EmitStatusText(sysid, severity, trimmed)
}

// InjectForgedAndReplay sends a wrong-key signed heartbeat claiming P1 CRSF override
// and a replayed signed heartbeat claiming P4 MCU failsafe against sysid.
func (s *Stack) InjectForgedAndReplay(sysid uint8) error {
	if s.signingKey.IsZero() {
		return errors.New("e2eharness: signing is not enabled")
	}
	sw, err := s.requireSwarm()
	if err != nil {
		return err
	}
	return sw.InjectForgedAndReplay(sysid, s.wrongKey)
}

// PeerStats returns verified inbound actuation counters observed by sysid's signed UDP peer.
func (s *Stack) PeerStats(sysid uint8) (PeerStats, error) {
	sw, err := s.requireSwarm()
	if err != nil {
		return PeerStats{}, err
	}
	return sw.PeerStats(sysid)
}

// SetClockSyncLocked updates sysid's clock_sync_locked health flag and immediately bursts a HEARTBEAT.
func (s *Stack) SetClockSyncLocked(sysid uint8, locked bool) error {
	sw, err := s.requireSwarm()
	if err != nil {
		return err
	}
	return sw.SetClockSyncLocked(sysid, locked)
}

// SpawnCollidingPeer binds an additional loopback UDP socket in Swarm streaming 0xB1 telemetry
// for an existing sysid (ordinary disarmed PoseLess=false peer at NED [10, 14, -45]),
// awaits its ENTITY_STATES convergence, and returns its canonical 6-part entity ID.
func (s *Stack) SpawnCollidingPeer(ctx context.Context, sysid uint8) (string, error) {
	if sysid < 1 || sysid > 254 {
		return "", fmt.Errorf("e2eharness: invalid colliding sysid %d", sysid)
	}
	sw, err := s.requireSwarm()
	if err != nil {
		return "", err
	}
	ap, err := sw.AddPeer(mocksitl.PeerSpec{
		SysID:    sysid,
		Domain:   mavcodec.DomainQuadcopter,
		LinkTier: mavcodec.LinkTierDirectBench,
		Mode:     mavcodec.ModeDisarmed,
		NED:      &[3]float64{10.0, 14.0, -45.0},
		PoseLess: false,
	})
	if err != nil {
		return "", err
	}
	vehID, err := uxsvocab.VehicleEntityIDForEndpoint(s.info.Org, s.info.Platform, ap, sysid)
	if err != nil {
		return "", err
	}

	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	kv, err := s.rt.NATSClient().GetKeyValueBucket(waitCtx, graph.BucketEntityStates)
	if err != nil {
		return "", fmt.Errorf("e2eharness: lookup ENTITY_STATES: %w", err)
	}
	for {
		if entry, getErr := kv.Get(waitCtx, vehID); getErr == nil && entry != nil {
			return vehID, nil
		}
		select {
		case <-waitCtx.Done():
			return "", fmt.Errorf("e2eharness: timed out awaiting colliding peer %q: %w", vehID, waitCtx.Err())
		case <-time.After(25 * time.Millisecond):
		}
	}
}

// Stop halts Swarm simulation, stops the embedded runtime, and removes any temporary
// JetStream data directory owned by Stack.
func (s *Stack) Stop(ctx context.Context) error {
	var stopErr error
	s.stopOnce.Do(func() {
		if s.swarm != nil {
			_ = s.swarm.Stop(ctx)
		}
		if s.rt != nil {
			stopErr = s.rt.Stop(ctx)
		}
		if s.ownedTmpDir != "" {
			_ = os.RemoveAll(s.ownedTmpDir)
		}
	})
	return stopErr
}

func (s *Stack) waitInitialConvergence(ctx context.Context) error {
	waitCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	kv, err := s.rt.NATSClient().GetKeyValueBucket(waitCtx, graph.BucketEntityStates)
	if err != nil {
		return fmt.Errorf("e2eharness: lookup ENTITY_STATES: %w", err)
	}

	candidateKeys := []string{
		s.info.Vehicles.Quadcopter,
		s.info.Vehicles.Rover,
		s.info.Vehicles.SurfaceBoat,
		s.info.ExternalContactID,
		s.info.CorridorEntityID,
	}
	requiredKeys := make([]string, 0, len(candidateKeys))
	for _, key := range candidateKeys {
		if key != "" {
			requiredKeys = append(requiredKeys, key)
		}
	}

	for {
		allPresent := true
		for _, key := range requiredKeys {
			if _, getErr := kv.Get(waitCtx, key); getErr != nil {
				allPresent = false
				break
			}
		}
		if allPresent && (s.info.ExternalContactID == "" || s.isTwoHopPathIndexed(waitCtx)) {
			return nil
		}
		select {
		case <-waitCtx.Done():
			return fmt.Errorf("e2eharness: timed out awaiting ENTITY_STATES + pathSearch convergence: %w", waitCtx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (s *Stack) isTwoHopPathIndexed(ctx context.Context) bool {
	reqBody, err := json.Marshal(map[string]any{
		"query": `query($start: String!) { pathSearch(startEntity: $start, direction: "both", maxDepth: 2, maxNodes: 50) { entities { id depth } truncated } }`,
		"variables": map[string]any{
			"start": s.info.Vehicles.Quadcopter,
		},
	})
	if err != nil {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.info.BaseURL+"/graph-gateway/graphql", bytes.NewReader(reqBody))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return false
	}
	var decoded struct {
		Data struct {
			PathSearch *struct {
				Entities []struct {
					ID    string `json:"id"`
					Depth int    `json:"depth"`
				} `json:"entities"`
			} `json:"pathSearch"`
		} `json:"data"`
		Errors []struct{ Message string } `json:"errors"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil || len(decoded.Errors) > 0 || decoded.Data.PathSearch == nil {
		return false
	}
	seen := make(map[string]bool, len(decoded.Data.PathSearch.Entities))
	for _, n := range decoded.Data.PathSearch.Entities {
		seen[n.ID] = true
	}
	return seen[s.info.Vehicles.Quadcopter] && seen[s.info.ExternalContactID] && seen[s.info.CorridorEntityID]
}
