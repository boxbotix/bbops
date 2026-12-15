## Context

- **Same-origin guard & guarded routes (`internal/host/ui.go:29-39,52-70,107-178,236-287,383-474`):** `isSameOriginWebSocketRequest` returns `true` when `Origin` is absent (`ui.go:237-240`) and otherwise compares `Origin` to `r.Host` without checking whether `r.Host` belongs to loopback or an allowlisted listener host (`ui.go:260-286`). It gates `/control/command`, `/control/teleop` (`ui.go:113`), `/ws/*` (`ui.go:154`), and `/cop/{mcp,director/events,annotations,annotations/*,copilot/session,copilot/turn}` (`ui.go:397,409,421,433,453,465`), while `/cop/copilot/status` (`ui.go:439-445`) omits it.
- **Host boot wiring & listener configuration (`internal/host/runtime.go:48-72,115-137,252-260,418-431`, `internal/host/config.go:68-80,262-300,649-684`, `configs/bbops.json:277,308`, `cmd/bbops/main.go:36-54,68-115`):** `host.Start` constructs `NewUIMiddleware` without passing configured listener hosts or operator-allowlisted hosts. `-bind-host` (`cmd/bbops/main.go:52`) defaults to `127.0.0.1` in `configs/bbops.json`; no `-allowed-host` flag or host-allowlist validator exists.
- **Existing tests & reverse-proxy contract (`internal/host/config_test.go:383-425,1399-1469`, `internal/host/control_integration_test.go:50-75`, `internal/host/copmcp_integration_test.go:42-57,88-98`, `internal/host/runtime_integration_test.go:2540-2581`, `ui/Caddyfile:17-47`, `cmd/bbops/main_test.go:50-100`):** `ui/Caddyfile` forwards `Host: 127.0.0.1:<proxy-port>` to `:8080` (`runtime_integration_test.go:2549-2581`). `config_test.go:385,416,421` uses relative `httptest.NewRequest` URLs (`Host: example.com`), and `config_test.go:1462-1468` exercises `gcs.boxbotix.local` with `:80` normalization.

## Goals / Non-Goals

- **Goals:** Block DNS-rebinding requests (matching attacker `Host`+`Origin` and Origin-less `GET`/SSE with attacker `Host`) across `/control/*`, `/cop/*`, and `/ws/*`; default strictly to loopback (`localhost`, canonical `127.0.0.0/8`, `::1`) plus any non-wildcard WebSocket/HTTP bind host; provide explicit validated `AllowedHosts` / `-allowed-host` for reverse-proxy and LAN hostnames; prove behavior with independent-oracle unit, fuzz (`testing.F`), integration, and `ateam mutate` tests.
- **Non-Goals:** Adding host guards to read-only `/graph-gateway/graphql`, `/graph-gateway/search`, `/tiles/*`, or static UI fallback; changing SemEngine `service.ManagerConfig` bind interface; modifying MAVLink UDP peer allowlisting (`#112`); adding bearer/TLS authentication.

## Decisions

### Decision 1: Unconditional Host Allowlist Across `/control/*`, `/cop/*`, and `/ws/*` Including Absent-`Origin` Requests (`internal/host/ui.go`)

- **Option A (Validate `r.Host` unconditionally across `/control/*`, all `/cop/*` including `/cop/copilot/status`, and `/ws/*`, plus exact `Origin` match when present — Recommended):** Replace `isSameOriginWebSocketRequest` with a `hostAllowlist` check that always parses and authorizes `r.Host` (rejecting empty/malformed/non-allowlisted hosts even when `Origin` is absent, closing `EventSource` and `GET` DNS rebinding), and when `Origin` is present requires a single valid `Origin` matching `r.Host` in scheme, canonical host, and effective port (`80`/`443` defaults). Allow any port on an allowlisted host so `ui/Caddyfile` proxies on `127.0.0.1:<proxy-port>` continue working while cross-port `Origin` mismatches stay `403`.
  - *Cost & Blast Radius:* ~90 LOC in `internal/host/ui.go`; updates `config_test.go:385,416,421` to explicit loopback URLs and `config_test.go:1462-1468` to assert `gcs.boxbotix.local` returns `403` by default and `200` only when explicitly allowlisted.
  - *Forecloses:* Accepting arbitrary `Host` headers on Origin-less `GET`/SSE or WebSocket requests.
- **Option B (Validate allowlist only when `Origin` is present, and only on mutating `/control/*` and `/cop/*` routes):**
  - *Cost & Blast Radius:* Leaves `GET /cop/director/events` (SSE omits `Origin` on same-origin `GET`), `GET /cop/copilot/status`, and `/ws/{telemetry,graph}` open to DNS-rebinding reads and telemetry/SKG exfiltration.
  - *Forecloses:* Uniform protection across all `ui.go` same-origin gates.
- **Adopter Seam:** `NewUIMiddleware` / `NewStaticUIMiddleware` with empty `AllowedHosts` enforce loopback-only defaults automatically. Unit tests invoking guarded middleware routes directly via `httptest.NewRequest` must use a loopback URL (`http://127.0.0.1:...`) or configure `AllowedHosts`. If adopters do nothing, local loopback operators keep working while DNS-rebinding hosts fail closed (`403`).

### Decision 2: Default Loopback Allowlist, Non-Wildcard Listener Derivation & Opt-In `-allowed-host` (`internal/host/{ui,config,runtime}.go`, `cmd/bbops/main.go`)

- **Option A (Built-in loopback + non-wildcard HTTP/WS listener host + validated `AllowedHosts` / `-allowed-host` — Recommended):** Always admit `localhost` (case-insensitive, no trailing dot) and canonical loopback IP literals (`netip.Addr` with `!Is4In6()`, `Zone() == ""`, and `IsLoopback()`, rejecting `0.0.0.0`, `::`, `::ffff:127.0.0.1`, and zoned IPv6). In `host.Start`, also collect non-wildcard hosts from `opts.Overrides.BindHost` and `effectiveCfg`'s `telemetry-websocket`/`graph-websocket` outputs (explicitly excluding `0.0.0.0`, `::`, and `mavlink-ingest` UDP hosts so LAN MAVLink binds under `#112` never widen HTTP). Add `WebSocketProxyRoutes.AllowedHosts`, `host.Options.AllowedHosts`, `host.ValidateAllowedHosts`, and repeatable/comma-separated `-allowed-host` in `cmd/bbops/main.go`, rejecting empty entries, wildcards (`*`, `0.0.0.0`, `::`), schemes, ports, paths, userinfo, trailing dots, or invalid hostnames offline in `-validate` and before listener bind in `NewUIMiddleware`/`host.Start`.
  - *Cost & Blast Radius:* ~70 LOC across `ui.go`, `config.go`, `runtime.go`, and `cmd/bbops/main.go`; zero new dependencies; clean separation from `#112`'s MAVLink flags.
  - *Forecloses:* Treating wildcard binds (`0.0.0.0`, `::`) as open host allowlists or silently accepting malformed host entries.
- **Option B (Loopback + non-wildcard `BindHost` only, no `AllowedHosts` or `-allowed-host`):**
  - *Cost & Blast Radius:* Saves ~25 LOC, but leaves operators behind a named reverse proxy (`ui/Caddyfile` at `gcs.boxbotix.local`) or `-bind-host 0.0.0.0` with no supported way to allow their host.
  - *Forecloses:* Named reverse-proxy and custom-DNS deployments.
- **Adopter Seam:** Zero-flag local usage requires no new flags. Operators serving `bbops` under a custom hostname or proxy pass `-allowed-host gcs.boxbotix.local` (repeatable or comma-separated) or set `host.Options.AllowedHosts`. Invalid entries fail closed with exit code `1` in `-validate` and startup error in `host.Start`.

## Risks / Trade-offs

- **Synthetic `httptest.NewRequest` default host (`example.com`):** Existing unit tests at `config_test.go:385,416,421` pass relative paths that Go defaults to `Host: example.com`. Updating those tests to `http://127.0.0.1:8080/...` aligns them with loopback runtime traffic while proving `example.com` is rejected.
- **Read-only GraphQL/search routes:** `/graph-gateway/graphql` and `/graph-gateway/search` are outside `#106` scope; if read-only graph queries also require Host allowlisting later, track in a follow-up issue.

## Migration Plan

1. Obtain proposal/design approval at the recorded digest (`proposal.md`, `design.md`, `specs/host-runtime/spec.md`).
2. Implement `hostAllowlist`, `ValidateAllowedHosts`, listener-host derivation in `host.Start`, and `-allowed-host` in `cmd/bbops/main.go`.
3. Update affected `config_test.go` fixtures, add independent-oracle unit/fuzz/integration tests across `/control/*`, `/cop/*`, and `/ws/*`, run `ateam mutate` (`detection`) and `task verify`, then archive after approving review.

## Open Questions

None beyond proposal approval (`Author: gemini (gemini-4-neon, high)`; approving accepts Options 1A and 2A unless another option is named).
