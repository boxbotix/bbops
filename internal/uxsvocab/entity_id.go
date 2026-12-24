package uxsvocab

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	semtypes "github.com/c360studio/semengine/pkg/types"
)

const (
	// MinSysID is the lowest valid MAVLink vehicle system ID accepted by bbops.
	MinSysID uint8 = 1
	// MaxSysID is the highest valid MAVLink vehicle system ID (255 is reserved for GCS).
	MaxSysID uint8 = 254

	// MaxIPv6ZoneBytes caps IPv6 RFC 4007 scope zone length in canonical vehicle keys
	// so 6-part ADR-102 entity IDs remain comfortably within SemEngine's 256-byte limit.
	MaxIPv6ZoneBytes = 32

	vehicleSystemSegment = "robotics"
	vehicleDomainSegment = "uxs"
	vehicleTypeSegment   = "vehicle"
)

// VehicleIdentity holds the parsed components of a canonical vehicle leaf key
// (`v4-...`, `v6-...`, or legacy bare `<sysid>`) or 6-part ADR-102 entity ID.
type VehicleIdentity struct {
	Org         string
	Platform    string
	Key         string
	SysID       uint8
	Endpoint    netip.AddrPort
	HasEndpoint bool
}

// ValidateSysID checks that sysid falls in the controllable vehicle range 1..=254.
func ValidateSysID(sysid uint8) error {
	if sysid < MinSysID || sysid > MaxSysID {
		return fmt.Errorf("uxsvocab: sysid %d out of vehicle range [%d, %d]", sysid, MinSysID, MaxSysID)
	}
	return nil
}

func isValidIPv6Zone(zone string) bool {
	if len(zone) == 0 || len(zone) > MaxIPv6ZoneBytes {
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

// NormalizeVehicleEndpoint validates and canonicalizes a vehicle peer endpoint,
// unmapping IPv4-in-IPv6 addresses (`::ffff:a.b.c.d` -> `a.b.c.d`), rejecting
// unspecified addresses (including zoned `[::%zone]`), port 0, IPv4/v4-mapped zones,
// and invalid or >32-byte IPv6 zones.
func NormalizeVehicleEndpoint(peer netip.AddrPort) (netip.AddrPort, error) {
	if !peer.IsValid() {
		return netip.AddrPort{}, errors.New("uxsvocab: invalid vehicle endpoint")
	}
	if peer.Port() == 0 {
		return netip.AddrPort{}, errors.New("uxsvocab: vehicle endpoint port must be in [1, 65535]")
	}
	rawAddr := peer.Addr()
	rawNoZone := rawAddr.WithZone("")
	if (rawNoZone.Is4() || rawNoZone.Is4In6()) && rawAddr.Zone() != "" {
		return netip.AddrPort{}, errors.New("uxsvocab: IPv4 endpoint must not carry an IPv6 zone")
	}
	addr := rawAddr.Unmap()
	addrNoZone := addr.WithZone("")
	if !addr.IsValid() || addrNoZone.IsUnspecified() || addrNoZone.Is4In6() {
		return netip.AddrPort{}, errors.New("uxsvocab: unspecified vehicle endpoint address")
	}
	if addr.Is6() {
		if zone := addr.Zone(); zone != "" && !isValidIPv6Zone(zone) {
			return netip.AddrPort{}, fmt.Errorf("uxsvocab: invalid IPv6 zone %q", zone)
		}
	}
	return netip.AddrPortFrom(addr, peer.Port()), nil
}

// FormatVehicleKey encodes `(peer, sysid)` into its canonical bijective `[a-z0-9-]+`
// vehicle leaf token:
//   - IPv4 / unmapped IPv4-in-IPv6: `v4-<a>-<b>-<c>-<d>-p<port>-s<sysid>`
//   - Pure IPv6: `v6-<32hex>[-z<zonehex>]-p<port>-s<sysid>`
func FormatVehicleKey(peer netip.AddrPort, sysid uint8) (string, error) {
	if err := ValidateSysID(sysid); err != nil {
		return "", err
	}
	norm, err := NormalizeVehicleEndpoint(peer)
	if err != nil {
		return "", err
	}
	addr := norm.Addr()
	var b strings.Builder
	if addr.Is4() {
		oct := addr.As4()
		b.Grow(32)
		b.WriteString("v4-")
		b.WriteString(strconv.Itoa(int(oct[0])))
		b.WriteByte('-')
		b.WriteString(strconv.Itoa(int(oct[1])))
		b.WriteByte('-')
		b.WriteString(strconv.Itoa(int(oct[2])))
		b.WriteByte('-')
		b.WriteString(strconv.Itoa(int(oct[3])))
	} else {
		raw16 := addr.As16()
		var hexBuf [32]byte
		hex.Encode(hexBuf[:], raw16[:])
		zone := addr.Zone()
		b.Grow(48 + len(zone)*2)
		b.WriteString("v6-")
		b.Write(hexBuf[:])
		if zone != "" {
			b.WriteString("-z")
			b.WriteString(hex.EncodeToString([]byte(zone)))
		}
	}
	b.WriteString("-p")
	b.WriteString(strconv.Itoa(int(norm.Port())))
	b.WriteString("-s")
	b.WriteString(strconv.Itoa(int(sysid)))
	return b.String(), nil
}

func parseCanonicalUint(raw string, minVal, maxVal uint64) (uint64, error) {
	if len(raw) == 0 {
		return 0, errors.New("empty numeric token")
	}
	if len(raw) > 1 && raw[0] == '0' {
		return 0, errors.New("leading zero in numeric token")
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, errors.New("non-digit in numeric token")
		}
	}
	v, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || v < minVal || v > maxVal {
		return 0, errors.New("numeric token out of bounds")
	}
	return v, nil
}

func isLowerHex(s string) bool {
	if len(s) == 0 || len(s)%2 != 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func parsePortAndSysIDTokens(portTok, sysTok string) (uint16, uint8, error) {
	if len(portTok) < 2 || portTok[0] != 'p' {
		return 0, 0, errors.New("uxsvocab: missing port token")
	}
	portVal, err := parseCanonicalUint(portTok[1:], 1, 65535)
	if err != nil {
		return 0, 0, fmt.Errorf("uxsvocab: invalid port token %q: %w", portTok, err)
	}
	if len(sysTok) < 2 || sysTok[0] != 's' {
		return 0, 0, errors.New("uxsvocab: missing sysid token")
	}
	sysVal, err := parseCanonicalUint(sysTok[1:], uint64(MinSysID), uint64(MaxSysID))
	if err != nil {
		return 0, 0, fmt.Errorf("uxsvocab: invalid sysid token %q: %w", sysTok, err)
	}
	return uint16(portVal), uint8(sysVal), nil
}

// ParseVehicleKey parses either a canonical endpoint-keyed `<vkey>` (`v4-...` / `v6-...`)
// or a canonical legacy bare `<sysid>` (`"1".."254"`), rejecting non-canonical encodings,
// leading zeros, uppercase hex, IPv4-mapped `v6-` tokens, unspecified IPs, port 0, and
// out-of-range sysids.
func ParseVehicleKey(key string) (VehicleIdentity, error) {
	if key == "" {
		return VehicleIdentity{}, errors.New("uxsvocab: empty vehicle key")
	}
	if strings.HasPrefix(key, "v4-") {
		parts := strings.Split(key[3:], "-")
		if len(parts) != 6 {
			return VehicleIdentity{}, fmt.Errorf("uxsvocab: malformed v4 vehicle key %q", key)
		}
		var oct [4]byte
		for i := 0; i < 4; i++ {
			v, err := parseCanonicalUint(parts[i], 0, 255)
			if err != nil {
				return VehicleIdentity{}, fmt.Errorf("uxsvocab: invalid IPv4 octet in %q: %w", key, err)
			}
			oct[i] = byte(v)
		}
		addr := netip.AddrFrom4(oct)
		if addr.IsUnspecified() {
			return VehicleIdentity{}, fmt.Errorf("uxsvocab: unspecified IPv4 address in %q", key)
		}
		port, sysid, err := parsePortAndSysIDTokens(parts[4], parts[5])
		if err != nil {
			return VehicleIdentity{}, err
		}
		return VehicleIdentity{
			Key:         key,
			SysID:       sysid,
			Endpoint:    netip.AddrPortFrom(addr, port),
			HasEndpoint: true,
		}, nil
	}
	if strings.HasPrefix(key, "v6-") {
		parts := strings.Split(key[3:], "-")
		if len(parts) != 3 && len(parts) != 4 {
			return VehicleIdentity{}, fmt.Errorf("uxsvocab: malformed v6 vehicle key %q", key)
		}
		if len(parts[0]) != 32 || !isLowerHex(parts[0]) {
			return VehicleIdentity{}, fmt.Errorf("uxsvocab: invalid IPv6 hex in %q", key)
		}
		var raw16 [16]byte
		if _, err := hex.Decode(raw16[:], []byte(parts[0])); err != nil {
			return VehicleIdentity{}, fmt.Errorf("uxsvocab: decode IPv6 hex in %q: %w", key, err)
		}
		addr := netip.AddrFrom16(raw16)
		if addr.IsUnspecified() || addr.Is4In6() {
			return VehicleIdentity{}, fmt.Errorf("uxsvocab: non-canonical or unspecified IPv6 address in %q", key)
		}
		portIdx := 1
		if len(parts) == 4 {
			zoneTok := parts[1]
			if len(zoneTok) < 3 || zoneTok[0] != 'z' {
				return VehicleIdentity{}, fmt.Errorf("uxsvocab: malformed IPv6 zone token in %q", key)
			}
			zoneHex := zoneTok[1:]
			if len(zoneHex) > MaxIPv6ZoneBytes*2 || !isLowerHex(zoneHex) {
				return VehicleIdentity{}, fmt.Errorf("uxsvocab: invalid IPv6 zone hex in %q", key)
			}
			zoneBytes, err := hex.DecodeString(zoneHex)
			if err != nil {
				return VehicleIdentity{}, fmt.Errorf("uxsvocab: decode IPv6 zone in %q: %w", key, err)
			}
			zone := string(zoneBytes)
			if !isValidIPv6Zone(zone) {
				return VehicleIdentity{}, fmt.Errorf("uxsvocab: invalid IPv6 zone value in %q", key)
			}
			addr = addr.WithZone(zone)
			portIdx = 2
		}
		port, sysid, err := parsePortAndSysIDTokens(parts[portIdx], parts[portIdx+1])
		if err != nil {
			return VehicleIdentity{}, err
		}
		return VehicleIdentity{
			Key:         key,
			SysID:       sysid,
			Endpoint:    netip.AddrPortFrom(addr, port),
			HasEndpoint: true,
		}, nil
	}

	sysVal, err := parseCanonicalUint(key, uint64(MinSysID), uint64(MaxSysID))
	if err != nil {
		return VehicleIdentity{}, fmt.Errorf("uxsvocab: invalid vehicle key %q: %w", key, err)
	}
	return VehicleIdentity{
		Key:   key,
		SysID: uint8(sysVal),
	}, nil
}

// ParseEndpointVehicleKey parses a canonical endpoint-keyed `<vkey>` (`v4-...` / `v6-...`)
// and rejects legacy bare-`<sysid>` keys that omit an endpoint.
func ParseEndpointVehicleKey(key string) (netip.AddrPort, uint8, error) {
	id, err := ParseVehicleKey(key)
	if err != nil {
		return netip.AddrPort{}, 0, err
	}
	if !id.HasEndpoint {
		return netip.AddrPort{}, 0, fmt.Errorf("uxsvocab: vehicle key %q omits endpoint", key)
	}
	return id.Endpoint, id.SysID, nil
}

func buildVehicleEntityIDWithInstance(org, platform, instance string) (string, error) {
	if org == "" || strings.Contains(org, ".") {
		return "", fmt.Errorf("uxsvocab: invalid org segment %q", org)
	}
	if platform == "" || strings.Contains(platform, ".") {
		return "", fmt.Errorf("uxsvocab: invalid platform segment %q", platform)
	}
	entityID := org + "." + platform + "." + vehicleSystemSegment + "." + vehicleDomainSegment + "." + vehicleTypeSegment + "." + instance
	if len(entityID) > semtypes.MaxEntityIDBytes {
		return "", fmt.Errorf("uxsvocab: entity ID length %d exceeds %d bytes", len(entityID), semtypes.MaxEntityIDBytes)
	}
	if _, err := semtypes.ParseEntityID(entityID); err != nil {
		return "", fmt.Errorf("uxsvocab: invalid entity ID %q: %w", entityID, err)
	}
	return entityID, nil
}

// VehicleEntityID constructs and validates the legacy 6-part SemEngine ADR-102
// entity ID `<org>.<platform>.robotics.uxs.vehicle.<sysid>` (<= 256 bytes).
func VehicleEntityID(org, platform string, sysid uint8) (string, error) {
	if err := ValidateSysID(sysid); err != nil {
		return "", err
	}
	return buildVehicleEntityIDWithInstance(org, platform, strconv.Itoa(int(sysid)))
}

// VehicleEntityIDForEndpoint constructs and validates the canonical 6-part SemEngine
// ADR-102 entity ID `<org>.<platform>.robotics.uxs.vehicle.<vkey>` (<= 256 bytes)
// for a vehicle session identified by `(peer, sysid)`.
func VehicleEntityIDForEndpoint(org, platform string, peer netip.AddrPort, sysid uint8) (string, error) {
	vkey, err := FormatVehicleKey(peer, sysid)
	if err != nil {
		return "", err
	}
	return buildVehicleEntityIDWithInstance(org, platform, vkey)
}

// ParseVehicleEntityID parses and validates a 6-part `<org>.<platform>.robotics.uxs.vehicle.<instance>`
// entity ID across both endpoint-keyed (`<vkey>`) and legacy bare-`<sysid>` instances.
func ParseVehicleEntityID(entityID string) (VehicleIdentity, error) {
	if len(entityID) == 0 || len(entityID) > semtypes.MaxEntityIDBytes {
		return VehicleIdentity{}, fmt.Errorf("uxsvocab: invalid vehicle entity ID length %d", len(entityID))
	}
	if strings.Count(entityID, ".") != 5 {
		return VehicleIdentity{}, fmt.Errorf("uxsvocab: vehicle entity ID %q must have 6 segments", entityID)
	}
	parsed, err := semtypes.ParseEntityID(entityID)
	if err != nil {
		return VehicleIdentity{}, fmt.Errorf("uxsvocab: invalid vehicle entity ID %q: %w", entityID, err)
	}
	if parsed.System != vehicleSystemSegment || parsed.Domain != vehicleDomainSegment || parsed.Type != vehicleTypeSegment {
		return VehicleIdentity{}, fmt.Errorf("uxsvocab: entity ID %q is not robotics.uxs.vehicle", entityID)
	}
	id, err := ParseVehicleKey(parsed.Instance)
	if err != nil {
		return VehicleIdentity{}, err
	}
	id.Org = parsed.Org
	id.Platform = parsed.Platform
	return id, nil
}
