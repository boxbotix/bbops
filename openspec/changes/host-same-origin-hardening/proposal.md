# Harden host same-origin guard against DNS rebinding

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When a browser or local client reaches vehicle control, tactical whiteboard and analyst, or front-door live telemetry and graph streaming endpoints, always verify the requested host against the allowed host list before dispatching even when no browser origin header is present, and continue requiring any supplied origin to match that host in scheme, name, and effective port, while documenting that optional direct-streaming proxy routes bypass the front-door middleware rather than leaving originless requests or streaming and status routes unguarded.
- Derive allowed listener hosts automatically from the already-resolved telemetry and graph streaming endpoints passed into the front-door middleware alongside built-in local loopback defaults, and accept extra reverse-proxy or local-network hostnames through a repeatable one-host-per-flag option that rejects ports, wildcards, and malformed entries offline and at startup, rather than reading separate bind overrides across components, supporting a second comma-separated flag format, or omitting an operator allowlist.

Track: design (adds a host-runtime DNS-rebinding security requirement and updates host boot and CLI wiring in `internal/host/ui.go`, `internal/host/runtime.go`, and `cmd/bbops/main.go`).
Issue: #106
Author: gemini (gemini-4-neon, high)
Approved-by:
Judged-by: codex (gpt-6.2-astra, high) sha256:c4a834b1aca9

## Why

`isSameOriginWebSocketRequest` in `internal/host/ui.go` currently returns `true` whenever `Origin` is absent and otherwise checks only that `Origin` equals `r.Host`. A DNS-rebinding page served from an attacker domain that rebinds to `127.0.0.1` sends matching `Host` and `Origin` headers (or omits `Origin` on same-origin `GET`/SSE calls) and bypasses the guard across `/control/*`, `/cop/*`, and `/ws/*`.

## What changes

- Replace `isSameOriginWebSocketRequest` in `internal/host/ui.go` with one compiled host-admission check (`hostAllowlist`) before dispatch to `/control/*`, all `/cop/*` routes (including `/cop/director/events` and `/cop/copilot/status`), and front-door `/ws/*` routes, reusing the existing single-`Origin`, scheme, hostname, and effective-port checks after `Host` admission (noting that optional direct-output `ui/Caddyfile` routes bypass this middleware).
- Always admit loopback hosts (`localhost`, canonical `127.0.0.0/8`, `::1`, rejecting wildcards, IPv4-mapped IPv6, and zone IDs), automatically derive hosts from the resolved `TelemetryWS` and `GraphWS` URLs passed into `NewUIMiddleware` under the same host-validity rules, and add repeatable one-host-per-occurrence `-allowed-host HOST` + `Options.AllowedHosts` with shared offline/startup validation.
- Add independent-oracle unit tests, `testing.F` fuzzing, host integration tests across `/control/*`, `/cop/*`, and `/ws/*`, and Go mutation checks (`ateam mutate`).

## Capabilities and impact

Extends `openspec/specs/host-runtime/spec.md`. Zero new Go or npm dependencies, zero gate files modified, zero UI changes, and full `PROVENANCE.md` clean-room compliance.
