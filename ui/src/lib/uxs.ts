// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

export const MIN_VEHICLE_SYSID = 1;
export const MAX_VEHICLE_SYSID = 254;
export const MAX_ENTITY_ID_BYTES = 256;
export const MAX_TRACKED_VEHICLE_KEYS = 512;

export const UXS_DOMAIN_KINDS = [
  "quadcopter",
  "rover",
  "surface-boat",
] as const;
export type UxsDomainKind = (typeof UXS_DOMAIN_KINDS)[number];

export const CONTROL_AUTHORITIES = [
  "direct-crsf-override",
  "companion-teleop",
  "companion-autonomous",
  "mcu-failsafe",
] as const;
export type ControlAuthority = (typeof CONTROL_AUTHORITIES)[number];

export const COMPANION_MODES = [
  "disarmed",
  "teleop-velocity",
  "autonomous-velocity",
  "hold-position",
] as const;
export type CompanionMode = (typeof COMPANION_MODES)[number];

export const LINK_TIERS = [
  "sitl-local",
  "direct-bench",
  "mesh-high-rate",
  "mesh-supervisory",
] as const;
export type LinkTier = (typeof LINK_TIERS)[number];

export const UXS_MISSION_STATES = [
  "unknown",
  "no-mission",
  "not-started",
  "active",
  "paused",
  "complete",
] as const;
export type UxsMissionState = (typeof UXS_MISSION_STATES)[number];

export const MISSION_UNREACHED_SEQ = -1;
export const MISSION_EMPTY_TOTAL = 65535;
export const MAX_MISSION_WIRE_SEQ = 65535;
export const MAX_MISSION_WAYPOINTS = 128;

export interface HealthFlags {
  clock_sync_locked: boolean;
  teleop_deadman_clamped: boolean;
  crsf_link_healthy: boolean;
  companion_trunk_healthy: boolean;
}

export interface ParsedVehicleKey {
  vehicleKey: string;
  sysid: number;
  hasEndpoint: boolean;
  endpoint?: string;
}

export interface ParsedVehicleEntityId {
  org: string;
  platform: string;
  vehicleKey: string;
  sysid: number;
  endpoint?: string;
}

const CANONICAL_DECIMAL_RE = /^(?:[1-9]\d*)$/;
const CANONICAL_NONNEG_DECIMAL_RE = /^(?:0|[1-9]\d*)$/;
const LOWER_HEX_RE = /^[0-9a-f]+$/;
const ENTITY_ID_SEGMENT_RE = /^[A-Za-z0-9][A-Za-z0-9_-]*$/;
const CANONICAL_ENTITY_ID_PARTS = 6;
const MAX_IPV6_ZONE_BYTES = 32;

export function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

export function isFiniteNumber(value: unknown): value is number {
  return typeof value === "number" && Number.isFinite(value);
}

export function isNonNegativeInt(value: unknown): value is number {
  return (
    typeof value === "number" &&
    Number.isInteger(value) &&
    Number.isFinite(value) &&
    value >= 0
  );
}

export function isValidVehicleSysId(value: unknown): value is number {
  return (
    typeof value === "number" &&
    Number.isInteger(value) &&
    value >= MIN_VEHICLE_SYSID &&
    value <= MAX_VEHICLE_SYSID
  );
}

export function parseCanonicalSysIdSegment(segment: string): number | null {
  if (!CANONICAL_DECIMAL_RE.test(segment)) {
    return null;
  }
  const parsed = Number(segment);
  return isValidVehicleSysId(parsed) ? parsed : null;
}

function parseCanonicalPortSegment(segment: string): number | null {
  if (!CANONICAL_DECIMAL_RE.test(segment)) {
    return null;
  }
  const parsed = Number(segment);
  return Number.isInteger(parsed) && parsed >= 1 && parsed <= 65535
    ? parsed
    : null;
}

function parseCanonicalOctetSegment(segment: string): number | null {
  if (!CANONICAL_NONNEG_DECIMAL_RE.test(segment)) {
    return null;
  }
  const parsed = Number(segment);
  return Number.isInteger(parsed) && parsed >= 0 && parsed <= 255
    ? parsed
    : null;
}

function isValidIpv6ZoneBytes(bytes: Uint8Array): boolean {
  if (bytes.length === 0 || bytes.length > MAX_IPV6_ZONE_BYTES) {
    return false;
  }
  for (let i = 0; i < bytes.length; i += 1) {
    const b = bytes[i]!;
    if (
      b <= 0x20 ||
      b >= 0x7f ||
      b === 0x25 || // %
      b === 0x5b || // [
      b === 0x5d || // ]
      b === 0x2f // /
    ) {
      return false;
    }
  }
  return true;
}

function isValidIpv6Zone(zone: string): boolean {
  if (zone.length === 0 || zone.length > MAX_IPV6_ZONE_BYTES) {
    return false;
  }
  for (let i = 0; i < zone.length; i += 1) {
    const code = zone.charCodeAt(i);
    if (code <= 0x20 || code >= 0x7f) {
      return false;
    }
  }
  return isValidIpv6ZoneBytes(new TextEncoder().encode(zone));
}

function bytesToLowerHex(bytes: Uint8Array): string {
  let out = "";
  for (const b of bytes) {
    out += b.toString(16).padStart(2, "0");
  }
  return out;
}

function lowerHexToBytes(hex: string): Uint8Array | null {
  if (hex.length === 0 || hex.length % 2 !== 0 || !LOWER_HEX_RE.test(hex)) {
    return null;
  }
  const out = new Uint8Array(hex.length / 2);
  for (let i = 0; i < out.length; i += 1) {
    out[i] = Number.parseInt(hex.slice(i * 2, i * 2 + 2), 16);
  }
  return out;
}

function isIpv4MappedIpv6Bytes(bytes: Uint8Array): boolean {
  if (bytes.length !== 16) {
    return false;
  }
  for (let i = 0; i < 10; i += 1) {
    if (bytes[i] !== 0) {
      return false;
    }
  }
  return bytes[10] === 0xff && bytes[11] === 0xff;
}

function formatCanonicalIpv6(bytes: Uint8Array): string {
  const words = new Array<number>(8);
  for (let i = 0; i < 8; i += 1) {
    words[i] = ((bytes[i * 2] ?? 0) << 8) | (bytes[i * 2 + 1] ?? 0);
  }
  let bestStart = -1;
  let bestLen = 0;
  let curStart = -1;
  let curLen = 0;
  for (let i = 0; i < 8; i += 1) {
    if (words[i] === 0) {
      if (curStart < 0) {
        curStart = i;
        curLen = 1;
      } else {
        curLen += 1;
      }
      if (curLen >= 2 && curLen > bestLen) {
        bestStart = curStart;
        bestLen = curLen;
      }
    } else {
      curStart = -1;
      curLen = 0;
    }
  }
  if (bestStart < 0) {
    return words.map((w) => w.toString(16)).join(":");
  }
  const left = words
    .slice(0, bestStart)
    .map((w) => w.toString(16))
    .join(":");
  const right = words
    .slice(bestStart + bestLen)
    .map((w) => w.toString(16))
    .join(":");
  return `${left}::${right}`;
}

function parseIpv4Bytes(host: string): [number, number, number, number] | null {
  const parts = host.split(".");
  if (parts.length !== 4) {
    return null;
  }
  const a = parseCanonicalOctetSegment(parts[0] ?? "");
  const b = parseCanonicalOctetSegment(parts[1] ?? "");
  const c = parseCanonicalOctetSegment(parts[2] ?? "");
  const d = parseCanonicalOctetSegment(parts[3] ?? "");
  if (a === null || b === null || c === null || d === null) {
    return null;
  }
  return [a, b, c, d];
}

function parseIpv6Bytes(rawAddr: string): Uint8Array | null {
  if (rawAddr.length === 0 || rawAddr.includes("%")) {
    return null;
  }
  let addr = rawAddr;
  let embeddedV4: [number, number, number, number] | null = null;
  if (addr.includes(".")) {
    const lastColon = addr.lastIndexOf(":");
    if (lastColon < 0) {
      return null;
    }
    embeddedV4 = parseIpv4Bytes(addr.slice(lastColon + 1));
    if (!embeddedV4) {
      return null;
    }
    const hi = ((embeddedV4[0] << 8) | embeddedV4[1]).toString(16);
    const lo = ((embeddedV4[2] << 8) | embeddedV4[3]).toString(16);
    addr = `${addr.slice(0, lastColon)}:${hi}:${lo}`;
  }

  const dblParts = addr.split("::");
  if (dblParts.length > 2) {
    return null;
  }
  const parseGroups = (seg: string): number[] | null => {
    if (seg.length === 0) {
      return [];
    }
    const items = seg.split(":");
    const vals: number[] = [];
    for (const item of items) {
      if (!/^[0-9A-Fa-f]{1,4}$/.test(item)) {
        return null;
      }
      vals.push(Number.parseInt(item, 16));
    }
    return vals;
  };

  let words: number[];
  if (dblParts.length === 1) {
    const parsed = parseGroups(dblParts[0] ?? "");
    if (!parsed || parsed.length !== 8) {
      return null;
    }
    words = parsed;
  } else {
    const left = parseGroups(dblParts[0] ?? "");
    const right = parseGroups(dblParts[1] ?? "");
    if (!left || !right || left.length + right.length >= 8) {
      return null;
    }
    const zeros = new Array<number>(8 - left.length - right.length).fill(0);
    words = [...left, ...zeros, ...right];
  }

  const out = new Uint8Array(16);
  for (let i = 0; i < 8; i += 1) {
    const w = words[i] ?? 0;
    out[i * 2] = (w >> 8) & 0xff;
    out[i * 2 + 1] = w & 0xff;
  }
  return out;
}

export function formatVehicleKey(
  endpoint: string,
  sysid: number,
): string | null {
  if (!isValidVehicleSysId(sysid)) {
    return null;
  }
  const trimmed = endpoint.trim();
  if (trimmed.length === 0) {
    return null;
  }

  if (trimmed.startsWith("[")) {
    const closeBracket = trimmed.indexOf("]");
    if (closeBracket <= 1 || trimmed[closeBracket + 1] !== ":") {
      return null;
    }
    const port = parseCanonicalPortSegment(trimmed.slice(closeBracket + 2));
    if (port === null) {
      return null;
    }
    const inner = trimmed.slice(1, closeBracket);
    let hostPart = inner;
    let zone = "";
    const pctIdx = inner.indexOf("%");
    if (pctIdx >= 0) {
      hostPart = inner.slice(0, pctIdx);
      zone = inner.slice(pctIdx + 1);
      if (!isValidIpv6Zone(zone)) {
        return null;
      }
    }
    const v6Bytes = parseIpv6Bytes(hostPart);
    if (!v6Bytes) {
      return null;
    }
    if (v6Bytes.every((b) => b === 0)) {
      return null;
    }
    if (isIpv4MappedIpv6Bytes(v6Bytes)) {
      if (zone.length > 0) {
        return null;
      }
      const a = v6Bytes[12] ?? 0;
      const b = v6Bytes[13] ?? 0;
      const c = v6Bytes[14] ?? 0;
      const d = v6Bytes[15] ?? 0;
      if (a === 0 && b === 0 && c === 0 && d === 0) {
        return null;
      }
      return `v4-${a}-${b}-${c}-${d}-p${port}-s${sysid}`;
    }
    const addrHex = bytesToLowerHex(v6Bytes);
    if (zone.length > 0) {
      const zoneHex = bytesToLowerHex(new TextEncoder().encode(zone));
      return `v6-${addrHex}-z${zoneHex}-p${port}-s${sysid}`;
    }
    return `v6-${addrHex}-p${port}-s${sysid}`;
  }

  const colonIdx = trimmed.indexOf(":");
  if (colonIdx <= 0 || trimmed.indexOf(":", colonIdx + 1) >= 0) {
    return null;
  }
  const v4 = parseIpv4Bytes(trimmed.slice(0, colonIdx));
  const port = parseCanonicalPortSegment(trimmed.slice(colonIdx + 1));
  if (!v4 || port === null) {
    return null;
  }
  if (v4[0] === 0 && v4[1] === 0 && v4[2] === 0 && v4[3] === 0) {
    return null;
  }
  return `v4-${v4[0]}-${v4[1]}-${v4[2]}-${v4[3]}-p${port}-s${sysid}`;
}

export function parseEndpointVehicleKey(
  segment: string,
): (ParsedVehicleKey & { hasEndpoint: true; endpoint: string }) | null {
  if (typeof segment !== "string" || !ENTITY_ID_SEGMENT_RE.test(segment)) {
    return null;
  }
  const parts = segment.split("-");
  if (parts[0] === "v4") {
    if (parts.length !== 7) {
      return null;
    }
    const a = parseCanonicalOctetSegment(parts[1] ?? "");
    const b = parseCanonicalOctetSegment(parts[2] ?? "");
    const c = parseCanonicalOctetSegment(parts[3] ?? "");
    const d = parseCanonicalOctetSegment(parts[4] ?? "");
    const pSeg = parts[5] ?? "";
    const sSeg = parts[6] ?? "";
    if (
      a === null ||
      b === null ||
      c === null ||
      d === null ||
      (a === 0 && b === 0 && c === 0 && d === 0) ||
      !pSeg.startsWith("p") ||
      !sSeg.startsWith("s")
    ) {
      return null;
    }
    const port = parseCanonicalPortSegment(pSeg.slice(1));
    const sysid = parseCanonicalSysIdSegment(sSeg.slice(1));
    if (port === null || sysid === null) {
      return null;
    }
    return {
      vehicleKey: segment,
      sysid,
      hasEndpoint: true,
      endpoint: `${a}.${b}.${c}.${d}:${port}`,
    };
  }

  if (parts[0] === "v6") {
    if (parts.length !== 4 && parts.length !== 5) {
      return null;
    }
    const addrHex = parts[1] ?? "";
    if (addrHex.length !== 32) {
      return null;
    }
    const v6Bytes = lowerHexToBytes(addrHex);
    if (
      !v6Bytes ||
      v6Bytes.every((b) => b === 0) ||
      isIpv4MappedIpv6Bytes(v6Bytes)
    ) {
      return null;
    }
    let idx = 2;
    let zone = "";
    if (parts.length === 5) {
      const zSeg = parts[2] ?? "";
      if (!zSeg.startsWith("z") || zSeg.length < 3 || zSeg.length > 1 + 64) {
        return null;
      }
      const zoneBytes = lowerHexToBytes(zSeg.slice(1));
      if (!zoneBytes || !isValidIpv6ZoneBytes(zoneBytes)) {
        return null;
      }
      try {
        zone = new TextDecoder("utf-8", {
          fatal: true,
          ignoreBOM: true,
        }).decode(zoneBytes);
      } catch {
        return null;
      }
      if (!isValidIpv6Zone(zone)) {
        return null;
      }
      idx = 3;
    }
    const pSeg = parts[idx] ?? "";
    const sSeg = parts[idx + 1] ?? "";
    if (!pSeg.startsWith("p") || !sSeg.startsWith("s")) {
      return null;
    }
    const port = parseCanonicalPortSegment(pSeg.slice(1));
    const sysid = parseCanonicalSysIdSegment(sSeg.slice(1));
    if (port === null || sysid === null) {
      return null;
    }
    const formattedIp = formatCanonicalIpv6(v6Bytes);
    const endpoint =
      zone.length > 0
        ? `[${formattedIp}%${zone}]:${port}`
        : `[${formattedIp}]:${port}`;
    return {
      vehicleKey: segment,
      sysid,
      hasEndpoint: true,
      endpoint,
    };
  }

  return null;
}

export function parseVehicleKey(segment: string): ParsedVehicleKey | null {
  if (typeof segment !== "string" || segment.length === 0) {
    return null;
  }
  const ep = parseEndpointVehicleKey(segment);
  if (ep !== null) {
    return ep;
  }
  const sysid = parseCanonicalSysIdSegment(segment);
  if (sysid !== null) {
    return {
      vehicleKey: String(sysid),
      sysid,
      hasEndpoint: false,
    };
  }
  return null;
}

export function isEndpointVehicleKey(segment: unknown): segment is string {
  return (
    typeof segment === "string" && parseEndpointVehicleKey(segment) !== null
  );
}

export function parseSixPartEntityId(
  id: unknown,
): [string, string, string, string, string, string] | null {
  if (typeof id !== "string") {
    return null;
  }
  if (id.length === 0 || id.length > MAX_ENTITY_ID_BYTES) {
    return null;
  }
  const parts = id.split(".");
  if (parts.length !== CANONICAL_ENTITY_ID_PARTS) {
    return null;
  }
  for (const part of parts) {
    if (!ENTITY_ID_SEGMENT_RE.test(part)) {
      return null;
    }
  }
  return parts as [string, string, string, string, string, string];
}

export function isValidEntityIdString(value: unknown): value is string {
  return parseSixPartEntityId(value) !== null;
}

export function vehicleEntityIdForEndpoint(
  org: string,
  platform: string,
  endpoint: string,
  sysid: number,
): string | null {
  const key = formatVehicleKey(endpoint, sysid);
  if (!key) {
    return null;
  }
  const id = `${org}.${platform}.robotics.uxs.vehicle.${key}`;
  return parseSixPartEntityId(id) !== null ? id : null;
}

export function parseVehicleEntityId(id: string): ParsedVehicleEntityId | null {
  const parts = parseSixPartEntityId(id);
  if (!parts) {
    return null;
  }
  const [org, platform, system, domain, entityType, instance] = parts;
  if (system !== "robotics" || domain !== "uxs" || entityType !== "vehicle") {
    return null;
  }
  const parsedKey = parseVehicleKey(instance);
  if (parsedKey === null) {
    return null;
  }
  return {
    org,
    platform,
    vehicleKey: parsedKey.vehicleKey,
    sysid: parsedKey.sysid,
    ...(parsedKey.endpoint !== undefined
      ? { endpoint: parsedKey.endpoint }
      : {}),
  };
}

export function resolveVehicleKey(vehicle: {
  readonly id: string;
  readonly sysid: number;
  readonly vehicleKey?: string;
}): string {
  if (typeof vehicle.vehicleKey === "string" && vehicle.vehicleKey.length > 0) {
    return vehicle.vehicleKey;
  }
  return parseVehicleEntityId(vehicle.id)?.vehicleKey ?? String(vehicle.sysid);
}

export function telemetryLookupKey(vehicle: {
  readonly id: string;
  readonly sysid: number;
  readonly vehicleKey?: string;
}): string | number {
  const key = resolveVehicleKey(vehicle);
  return isEndpointVehicleKey(key) ? key : vehicle.sysid;
}

export function telemetryLookupKeyFromParts(
  vkey: string,
  sysid: number,
): string | number {
  return isEndpointVehicleKey(vkey) ? vkey : sysid;
}

export function isUxsDomainKind(value: unknown): value is UxsDomainKind {
  return (
    typeof value === "string" &&
    (UXS_DOMAIN_KINDS as readonly string[]).includes(value)
  );
}

export function isControlAuthority(value: unknown): value is ControlAuthority {
  return (
    typeof value === "string" &&
    (CONTROL_AUTHORITIES as readonly string[]).includes(value)
  );
}

export function isCompanionMode(value: unknown): value is CompanionMode {
  return (
    typeof value === "string" &&
    (COMPANION_MODES as readonly string[]).includes(value)
  );
}

export function isLinkTier(value: unknown): value is LinkTier {
  return (
    typeof value === "string" &&
    (LINK_TIERS as readonly string[]).includes(value)
  );
}

export function isUxsMissionState(value: unknown): value is UxsMissionState {
  return (
    typeof value === "string" &&
    (UXS_MISSION_STATES as readonly string[]).includes(value)
  );
}

export function parseHealthFlags(value: unknown): HealthFlags | null {
  if (!isRecord(value)) {
    return null;
  }
  const {
    clock_sync_locked,
    teleop_deadman_clamped,
    crsf_link_healthy,
    companion_trunk_healthy,
  } = value;
  if (
    typeof clock_sync_locked !== "boolean" ||
    typeof teleop_deadman_clamped !== "boolean" ||
    typeof crsf_link_healthy !== "boolean" ||
    typeof companion_trunk_healthy !== "boolean"
  ) {
    return null;
  }
  return {
    clock_sync_locked,
    teleop_deadman_clamped,
    crsf_link_healthy,
    companion_trunk_healthy,
  };
}

export function parseFiniteTuple3(
  value: unknown,
): [number, number, number] | null {
  if (
    !Array.isArray(value) ||
    value.length !== 3 ||
    !isFiniteNumber(value[0]) ||
    !isFiniteNumber(value[1]) ||
    !isFiniteNumber(value[2])
  ) {
    return null;
  }
  return [value[0], value[1], value[2]];
}

export function parseFiniteTuple4(
  value: unknown,
): [number, number, number, number] | null {
  if (
    !Array.isArray(value) ||
    value.length !== 4 ||
    !isFiniteNumber(value[0]) ||
    !isFiniteNumber(value[1]) ||
    !isFiniteNumber(value[2]) ||
    !isFiniteNumber(value[3])
  ) {
    return null;
  }
  return [value[0], value[1], value[2], value[3]];
}

export function isValidHeadingDeg(value: unknown): value is number {
  return isFiniteNumber(value) && value >= 0 && value <= 360;
}

export function isValidLatLon(lat: unknown, lon: unknown): boolean {
  return (
    isFiniteNumber(lat) &&
    isFiniteNumber(lon) &&
    lat >= -90 &&
    lat <= 90 &&
    lon >= -180 &&
    lon <= 180
  );
}
