package mavlink

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"reflect"
	"strings"
	"time"

	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/c360studio/semengine/component"
)

const (
	// FactoryName is the SemEngine component factory name registered for MAVLink v2 UDP ingest.
	FactoryName = "mavlink-udp"
	// DefaultInstanceName is the canonical instance name composed in configs/bbops.json.
	DefaultInstanceName = "mavlink-ingest"

	// DefaultUDPHost is the default local edge bind address (127.0.0.1).
	DefaultUDPHost = "127.0.0.1"
	// DefaultUDPPort is the standard local MAVLink edge UDP port (14550).
	DefaultUDPPort = 14550

	// DefaultSKGHz is the default Lane 2 coalesced SKG snapshot publish rate (1 Hz).
	DefaultSKGHz = 1.0
	// MinSKGHz is the minimum supported Lane 2 SKG snapshot rate (1 Hz).
	MinSKGHz = 1.0
	// MaxSKGHz is the maximum supported Lane 2 SKG snapshot rate (5 Hz).
	MaxSKGHz = 5.0

	// DefaultLinkTimeoutMs is the default per-sysid silence timeout (3000 ms = 3x 1 Hz HEARTBEAT)
	// for sitl-local, direct-bench, and mesh-high-rate links.
	DefaultLinkTimeoutMs = 3000
	// DefaultSupervisoryTimeoutMs is the default per-sysid silence timeout (10000 ms = 2x 0.2 Hz supervisory cadence)
	// for mesh-supervisory links.
	DefaultSupervisoryTimeoutMs = 10000
	// MinLinkTimeoutMs is the minimum configurable per-sysid silence timeout (200 ms = 1 / MaxSKGHz).
	MinLinkTimeoutMs = 200
	// MaxLinkTimeoutMs is the maximum configurable per-sysid silence timeout (5 minutes).
	MaxLinkTimeoutMs = 300_000

	// DefaultTelemetrySubject is the core NATS output wildcard covering Lane 1 and Lane 3.
	DefaultTelemetrySubject = "bbops.telemetry.>"
	// DefaultTelemetryPrefix is the concrete subject prefix derived from DefaultTelemetrySubject.
	DefaultTelemetryPrefix = "bbops.telemetry"
	// DefaultEntitySubject is the JetStream ENTITY subject for Lane 2 and Lane 3 SKG snapshots.
	DefaultEntitySubject = "entity.uxs.upsert"

	// DefaultGCSSysID is the default outbound MAVLink v2 system ID for bbops ground stations (255).
	DefaultGCSSysID uint8 = mavcodec.GCSSystemID
	// MinGCSSysID is the minimum valid outbound station GCS system ID (1).
	MinGCSSysID = 1
	// MaxGCSSysID is the maximum valid outbound station GCS system ID (255).
	MaxGCSSysID = 255

	// MinSigningLinkID is the minimum valid outbound MAVLink v2 signing link_id (0).
	MinSigningLinkID = 0
	// MaxSigningLinkID is the maximum valid outbound MAVLink v2 signing link_id (255).
	MaxSigningLinkID = 255

	// MaxVehicleSessions caps total tracked (endpoint, sysid) vehicle sessions (512),
	// evicting the oldest linkLost session first before refusing excess live admissions.
	MaxVehicleSessions = 512

	minUserPort = 1024
	maxUserPort = 65535
)

// Config describes the JSON configuration accepted by the "mavlink-udp" SemEngine input factory.
type Config struct {
	SKGHz                float64              `json:"skg_hz,omitempty" schema:"type:float,description:Coalesced SKG snapshot publish rate in Hz (1..5),default:1,min:1,max:5"`
	LinkTimeoutMs        int                  `json:"link_timeout_ms,omitempty" schema:"type:int,description:Per-vehicle silence timeout in ms for bench and high-rate links (200..300000),default:3000,min:200,max:300000"`
	SupervisoryTimeoutMs int                  `json:"supervisory_timeout_ms,omitempty" schema:"type:int,description:Per-vehicle silence timeout in ms for mesh-supervisory links (>= link_timeout_ms),default:10000,min:200,max:300000"`
	GCSSysID             *int                 `json:"gcs_sysid,omitempty" schema:"type:int,description:Outbound GCS MAVLink system ID (1..255),default:255,min:1,max:255"`
	SigningLinkID        *int                 `json:"signing_link_id,omitempty" schema:"type:int,description:Outbound MAVLink v2 signing link_id (0..255),default:1,min:0,max:255"`
	AllowedPeers         []string             `json:"allowed_peers,omitempty" schema:"type:array,description:Allowed peer IP or CIDR prefixes for MAVLink UDP admission and actuation"`
	Ports                component.PortConfig `json:"ports" schema:"type:ports,description:External MAVLink UDP input and NATS/JetStream outputs"`
}

var configSchema = component.GenerateConfigSchema(reflect.TypeOf(Config{}))

type resolvedSettings struct {
	udpHost            string
	udpPort            int
	skgHz              float64
	skgInterval        time.Duration
	linkTimeout        time.Duration
	supervisoryTimeout time.Duration
	gcsSysID           uint8
	signingLinkID      uint8
	allowedPeers       []netip.Prefix
	telemetryPrefix    string
	entitySubject      string
	inputPort          component.Port
	outputPorts        []component.Port
}

type strictOptionalInt struct {
	set   bool
	value int
}

func (o *strictOptionalInt) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return errors.New("expected integer value, got null")
	}
	if trimmed[0] != '-' && (trimmed[0] < '0' || trimmed[0] > '9') {
		return fmt.Errorf("expected integer literal, got %s", string(trimmed))
	}
	if strings.ContainsAny(string(trimmed), ".eE") {
		return fmt.Errorf("expected exact integer value, got %s", string(trimmed))
	}
	var parsed int
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		return fmt.Errorf("expected integer value: %w", err)
	}
	o.set = true
	o.value = parsed
	return nil
}

func resolveConfig(rawConfig json.RawMessage) (resolvedSettings, error) {
	var wire struct {
		SKGHz                *float64              `json:"skg_hz"`
		LinkTimeoutMs        *int                  `json:"link_timeout_ms"`
		SupervisoryTimeoutMs *int                  `json:"supervisory_timeout_ms"`
		GCSSysID             strictOptionalInt     `json:"gcs_sysid"`
		SigningLinkID        strictOptionalInt     `json:"signing_link_id"`
		AllowedPeers         []string              `json:"allowed_peers"`
		Ports                *component.PortConfig `json:"ports"`
	}
	trimmed := bytes.TrimSpace(rawConfig)
	if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&wire); err != nil {
			return resolvedSettings{}, fmt.Errorf("mavlink: decode config: %w", err)
		}
	}

	skgHz := DefaultSKGHz
	if wire.SKGHz != nil {
		skgHz = *wire.SKGHz
	}
	if math.IsNaN(skgHz) || math.IsInf(skgHz, 0) || skgHz < MinSKGHz || skgHz > MaxSKGHz {
		return resolvedSettings{}, fmt.Errorf("mavlink: skg_hz %v out of range [%v, %v]", skgHz, MinSKGHz, MaxSKGHz)
	}

	linkTimeoutMs := DefaultLinkTimeoutMs
	if wire.LinkTimeoutMs != nil {
		linkTimeoutMs = *wire.LinkTimeoutMs
	}
	if linkTimeoutMs < MinLinkTimeoutMs || linkTimeoutMs > MaxLinkTimeoutMs {
		return resolvedSettings{}, fmt.Errorf("mavlink: link_timeout_ms %d out of range [%d, %d]", linkTimeoutMs, MinLinkTimeoutMs, MaxLinkTimeoutMs)
	}

	supervisoryTimeoutMs := max(DefaultSupervisoryTimeoutMs, linkTimeoutMs)
	if wire.SupervisoryTimeoutMs != nil {
		supervisoryTimeoutMs = *wire.SupervisoryTimeoutMs
	}
	if supervisoryTimeoutMs < MinLinkTimeoutMs || supervisoryTimeoutMs > MaxLinkTimeoutMs {
		return resolvedSettings{}, fmt.Errorf("mavlink: supervisory_timeout_ms %d out of range [%d, %d]", supervisoryTimeoutMs, MinLinkTimeoutMs, MaxLinkTimeoutMs)
	}
	if supervisoryTimeoutMs < linkTimeoutMs {
		return resolvedSettings{}, fmt.Errorf("mavlink: supervisory_timeout_ms (%d) must be >= link_timeout_ms (%d)", supervisoryTimeoutMs, linkTimeoutMs)
	}

	gcsSysID := int(DefaultGCSSysID)
	if wire.GCSSysID.set {
		gcsSysID = wire.GCSSysID.value
	}
	if gcsSysID < MinGCSSysID || gcsSysID > MaxGCSSysID {
		return resolvedSettings{}, fmt.Errorf("mavlink: gcs_sysid %d out of range [%d, %d]", gcsSysID, MinGCSSysID, MaxGCSSysID)
	}

	signingLinkID := int(DefaultSigningLinkID)
	if wire.SigningLinkID.set {
		signingLinkID = wire.SigningLinkID.value
	}
	if signingLinkID < MinSigningLinkID || signingLinkID > MaxSigningLinkID {
		return resolvedSettings{}, fmt.Errorf("mavlink: signing_link_id %d out of range [%d, %d]", signingLinkID, MinSigningLinkID, MaxSigningLinkID)
	}

	var portCfg component.PortConfig
	if wire.Ports != nil {
		portCfg = *wire.Ports
	}
	if len(portCfg.Inputs) == 0 {
		portCfg.Inputs = []component.PortDefinition{
			{
				Name:        "mavlink_udp",
				Required:    true,
				External:    true,
				Description: "Inbound 0xB1 MAVLink v2 UDP datagrams",
				Config: component.NetworkPort{
					Protocol: "udp",
					Host:     DefaultUDPHost,
					Port:     DefaultUDPPort,
				},
			},
		}
	}
	if len(portCfg.Outputs) == 0 {
		portCfg.Outputs = []component.PortDefinition{
			{
				Name:        "telemetry",
				Description: "Fast 20 Hz kinematics and instant edge transition events",
				Config: component.NATSPort{
					Subject: DefaultTelemetrySubject,
				},
			},
			{
				Name:        "entity_upsert",
				Description: "Coalesced 1-5 Hz and edge-burst VehicleSnapshot SKG upserts",
				Config: component.NATSPort{
					Subject: DefaultEntitySubject,
				},
			},
		}
	}

	if len(portCfg.Inputs) != 1 {
		return resolvedSettings{}, fmt.Errorf("mavlink: expected 1 UDP input port, got %d", len(portCfg.Inputs))
	}
	inPort, err := portCfg.Inputs[0].Resolve(component.DirectionInput)
	if err != nil {
		return resolvedSettings{}, fmt.Errorf("mavlink: resolve input port: %w", err)
	}
	netCfg, ok := inPort.Config.(component.NetworkPort)
	if !ok || !strings.EqualFold(netCfg.Protocol, "udp") {
		return resolvedSettings{}, errors.New("mavlink: input port must be a network port with protocol \"udp\"")
	}
	if netCfg.Port < minUserPort || netCfg.Port > maxUserPort {
		return resolvedSettings{}, fmt.Errorf("mavlink: UDP port %d out of range %d..%d", netCfg.Port, minUserPort, maxUserPort)
	}

	if len(portCfg.Outputs) != 2 {
		return resolvedSettings{}, fmt.Errorf("mavlink: expected 2 NATS output ports (telemetry, entity_upsert), got %d", len(portCfg.Outputs))
	}
	outputs := make([]component.Port, 0, len(portCfg.Outputs))
	var telemetrySubject, entitySubject string
	for _, def := range portCfg.Outputs {
		outPort, resolveErr := def.Resolve(component.DirectionOutput)
		if resolveErr != nil {
			return resolvedSettings{}, fmt.Errorf("mavlink: resolve output port %q: %w", def.Name, resolveErr)
		}
		natsCfg, isNATS := outPort.Config.(component.NATSPort)
		if !isNATS || strings.TrimSpace(natsCfg.Subject) == "" {
			return resolvedSettings{}, fmt.Errorf("mavlink: output port %q must be a non-empty nats port", def.Name)
		}
		switch def.Name {
		case "telemetry":
			if telemetrySubject != "" {
				return resolvedSettings{}, errors.New("mavlink: duplicate \"telemetry\" output port")
			}
			telemetrySubject = natsCfg.Subject
		case "entity_upsert":
			if entitySubject != "" {
				return resolvedSettings{}, errors.New("mavlink: duplicate \"entity_upsert\" output port")
			}
			entitySubject = natsCfg.Subject
		default:
			return resolvedSettings{}, fmt.Errorf("mavlink: unknown output port %q (expected \"telemetry\" or \"entity_upsert\")", def.Name)
		}
		outputs = append(outputs, outPort)
	}

	telemetryPrefix, err := deriveTelemetryPrefix(telemetrySubject)
	if err != nil {
		return resolvedSettings{}, err
	}
	if strings.ContainsAny(entitySubject, "*> \t\r\n") || strings.HasPrefix(entitySubject, ".") || strings.HasSuffix(entitySubject, ".") {
		return resolvedSettings{}, fmt.Errorf("mavlink: entity_upsert subject %q must be a concrete NATS subject without wildcards", entitySubject)
	}

	allowedPeers, err := resolveAllowedPeers(netCfg.Host, wire.AllowedPeers)
	if err != nil {
		return resolvedSettings{}, err
	}

	intervalNs := math.Round(float64(time.Second) / skgHz)
	return resolvedSettings{
		udpHost:            netCfg.Host,
		udpPort:            netCfg.Port,
		skgHz:              skgHz,
		skgInterval:        time.Duration(intervalNs),
		linkTimeout:        time.Duration(linkTimeoutMs) * time.Millisecond,
		supervisoryTimeout: time.Duration(supervisoryTimeoutMs) * time.Millisecond,
		gcsSysID:           uint8(gcsSysID),
		signingLinkID:      uint8(signingLinkID),
		allowedPeers:       allowedPeers,
		telemetryPrefix:    telemetryPrefix,
		entitySubject:      entitySubject,
		inputPort:          inPort,
		outputPorts:        outputs,
	}, nil
}

func isLoopbackUDPHost(udpHost string) bool {
	trimmedHost := strings.TrimSpace(udpHost)
	if strings.EqualFold(trimmedHost, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(trimmedHost)
	return err == nil && addr.Unmap().IsLoopback()
}

func resolveAllowedPeers(udpHost string, rawPeers []string) ([]netip.Prefix, error) {
	loopbackBind := isLoopbackUDPHost(udpHost)
	if len(rawPeers) == 0 {
		if loopbackBind {
			return []netip.Prefix{
				netip.MustParsePrefix("127.0.0.0/8"),
				netip.MustParsePrefix("::1/128"),
			}, nil
		}
		return nil, fmt.Errorf("mavlink: non-loopback UDP bind host %q requires explicit allowed_peers (-mavlink-allow-peer)", udpHost)
	}
	prefixes := make([]netip.Prefix, 0, len(rawPeers))
	for _, entry := range rawPeers {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			return nil, errors.New("mavlink: empty entry in allowed_peers")
		}
		if strings.Contains(trimmed, "/") {
			pfx, err := netip.ParsePrefix(trimmed)
			if err != nil {
				return nil, fmt.Errorf("mavlink: invalid allowed_peers CIDR %q: %w", entry, err)
			}
			unmapped := pfx.Addr().Unmap()
			bits := pfx.Bits()
			if pfx.Addr().Is4In6() {
				if bits <= 96 {
					if !loopbackBind {
						return nil, fmt.Errorf("mavlink: catch-all allowed_peers CIDR %q is prohibited for non-loopback UDP bind %q", entry, udpHost)
					}
					bits = 0
				} else {
					bits -= 96
				}
			}
			norm := netip.PrefixFrom(unmapped, bits).Masked()
			if !loopbackBind && norm.Bits() == 0 {
				return nil, fmt.Errorf("mavlink: catch-all allowed_peers CIDR %q is prohibited for non-loopback UDP bind %q", entry, udpHost)
			}
			prefixes = append(prefixes, norm)
			continue
		}
		addr, err := netip.ParseAddr(trimmed)
		if err != nil {
			return nil, fmt.Errorf("mavlink: invalid allowed_peers address %q: %w", entry, err)
		}
		unmapped := addr.Unmap()
		prefixes = append(prefixes, netip.PrefixFrom(unmapped, unmapped.BitLen()))
	}
	return prefixes, nil
}

func deriveTelemetryPrefix(subject string) (string, error) {
	trimmed := strings.TrimSpace(subject)
	for _, suffix := range []string{".>", ".*"} {
		if strings.HasSuffix(trimmed, suffix) {
			trimmed = strings.TrimSuffix(trimmed, suffix)
			break
		}
	}
	if trimmed == "" || strings.ContainsAny(trimmed, "*> \t\r\n") || strings.HasPrefix(trimmed, ".") || strings.HasSuffix(trimmed, ".") {
		return "", fmt.Errorf("mavlink: invalid telemetry subject %q", subject)
	}
	return trimmed, nil
}

func declarePorts(rawConfig json.RawMessage, _ string) (component.PortConfig, error) {
	s, err := resolveConfig(rawConfig)
	if err != nil {
		return component.PortConfig{}, err
	}
	return component.PortConfigFrom([]component.Port{s.inputPort}, s.outputPorts), nil
}
