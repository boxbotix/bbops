# Harden host same-origin guard against DNS rebinding

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When a browser or local client accesses vehicle control, tactical whiteboard and analyst, or live telemetry and graph streaming endpoints, always check the requested host against the allowed host list even when no browser origin header is present, and require any supplied origin to match that host exactly, rather than allowing requests without an origin header or leaving streaming and status routes unguarded.
- By default allow only local loopback hosts plus any single non-wildcard listener address configured for the web and streaming server, while letting operators explicitly allow additional hostnames or addresses for reverse-proxy or local-network setups through an opt-in setting that rejects wildcards and malformed entries at startup, rather than either relying on matching headers alone or omitting an operator allowlist for reverse-proxy deployments.

Track: design (adds a host-runtime DNS-rebinding security requirement and updates host boot and CLI wiring in `internal/host/ui.go`, `internal/host/runtime.go`, `internal/host/config.go`, and `cmd/bbops/main.go`).
Issue: #106
Author: gemini (gemini-4-neon, high)
Approved-by:

## Why

`isSameOriginWebSocketRequest` in `internal/host/ui.go` currently returns `true` whenever `Origin` is absent and otherwise checks only that `Origin` equals `r.Host`. A DNS-rebinding page served from an attacker domain that rebinds to `127.0.0.1` sends matching `Host` and `Origin` headers (or omits `Origin` on same-origin `GET`/SSE calls) and bypasses the guard across `/control/*`, `/cop/*`, and `/ws/*`.

## What changes

- Replace `isSameOriginWebSocketRequest` in `internal/host/ui.go` with a compiled host allowlist (`hostAllowlist`) that unconditionally validates `r.Host` across `/control/*`, all `/cop/*` routes (including `/cop/director/events` and `/cop/copilot/status`), and `/ws/*`, and requires any supplied `Origin` header to match `r.Host` in scheme, canonical host, and effective port.
- Always admit loopback hosts (`localhost`, canonical `127.0.0.0/8`, `::1`, rejecting wildcards, IPv4-mapped IPv6, and zone IDs), automatically include configured non-wildcard HTTP/WebSocket bind hosts (excluding `0.0.0.0`, `::`, and `mavlink-ingest` UDP hosts), and add opt-in `AllowedHosts` / `-allowed-host` with fail-closed validation under `-validate` and startup.
- Add independent-oracle unit tests, `testing.F` fuzzing, host integration tests across `/control/*`, `/cop/*`, and `/ws/*`, and Go mutation checks (`ateam mutate`).

## Capabilities and impact

Extends `openspec/specs/host-runtime/spec.md`. Zero new Go or npm dependencies, zero gate files modified, zero UI changes, and full `PROVENANCE.md` clean-room compliance.
