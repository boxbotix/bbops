## Context

- **Same-origin guard & guarded routes (`internal/host/ui.go:29-39,52-70,107-178,236-287,383-474`):** `isSameOriginWebSocketRequest` returns `true` when `Origin` is absent (`ui.go:237-240`) and otherwise compares `Origin` to `r.Host` without checking whether `r.Host` belongs to loopback or an allowlisted listener host (`ui.go:260-286`). It gates `/control/command`, `/control/teleop` (`ui.go:113`), front-door `/ws/*` (`ui.go:154`), and six `/cop/*` sub-routes (`ui.go:397,409,421,433,453,465`), while `/cop/copilot/status` (`ui.go:439-445`) omits it.
- **Host boot wiring & resolved endpoints (`internal/host/runtime.go:48-72,115-137,252-260,418-431`, `internal/host/config.go:431-515,649-684`, `configs/bbops.json:277,308`, `cmd/bbops/main.go:36-54,68-115`):** `ResolveEndpoints(effectiveCfg)` already incorporates `-bind-host` overrides into `endpoints.TelemetryWS` and `endpoints.GraphWS`, and `extractWebSocketURL` (`config.go:679-683`) maps empty/`0.0.0.0`/`::` binds to `127.0.0.1`. `host.Start` passes `TelemetryWS` and `GraphWS` into `NewUIMiddleware` (`runtime.go:418-428`). No `-allowed-host` flag or host-allowlist validator exists.
- **Existing tests & reverse-proxy contract (`internal/host/config_test.go:383-425,1399-1469`, `internal/host/control_integration_test.go:50-75`, `internal/host/copmcp_integration_test.go:42-57,88-98`, `internal/host/runtime_integration_test.go:2495-2581`, `ui/Caddyfile:17-47`, `cmd/bbops/main_test.go:50-100`):** `ui/Caddyfile` forwards `Host: 127.0.0.1:<proxy-port>` to `:8080` by default (`runtime_integration_test.go:2549-2581`), while optional direct-output `TELEMETRY_WS_HOST`/`GRAPH_WS_HOST` routes (`ui/Caddyfile:18-24,35-41`) proxy straight to `:8081`/`:8082` bypassing this middleware. `config_test.go:385,416,421` uses relative `httptest.NewRequest` URLs (`Host: example.com`), and `config_test.go:1462-1468` checks `gcs.boxbotix.local` with `Origin: http://GCS.BOXBOTIX.LOCAL:80`.

## Goals / Non-Goals

- **Goals:** Block DNS-rebinding requests (matching attacker `Host`+`Origin` and Origin-less `GET`/SSE with attacker `Host`) via one `Host` admission check before dispatch to `/control/*`, all `/cop/*` (including `/cop/copilot/status` and `/cop/director/events`), and front-door `/ws/*`; derive listener hosts from resolved `TelemetryWS`/`GraphWS` endpoints alongside loopback defaults; add repeatable `-allowed-host HOST` with shared offline/startup validation; verify with independent-oracle unit, fuzz (`testing.F`), integration, and `ateam mutate` tests.
- **Non-Goals:** Guarding optional direct-output `ui/Caddyfile` WebSocket routes (`TELEMETRY_WS_HOST`/`GRAPH_WS_HOST`) that bypass `NewUIMiddleware`; adding host guards to `/graph-gateway/graphql`, `/graph-gateway/search`, `/tiles/*`, or static UI fallback; changing SemEngine `service.ManagerConfig` bind interface; modifying MAVLink UDP peer allowlisting (`#112`); adding TLS/token auth.

## Decisions

### Decision 1: Single Front-Door Host Admission Before Dispatch + Existing Origin Match (`internal/host/ui.go`)

- **Option A (One Host admission check before dispatch to `/control/*`, all `/cop/*`, and front-door `/ws/*`, then reuse existing single-Origin, scheme, hostname, and effective-port checks — Recommended):** Replace `isSameOriginWebSocketRequest` with a compiled `hostAllowlist` check run once per covered route group before dispatch (`/control/*`, `/cop/*` covering status/events/MCP/annotations/copilot, and front-door `/ws/*`). Always parse and authorize `r.Host` (even when `Origin` is absent), then if `Origin` is present reuse the existing single-header `Origin`, scheme, case-insensitive/canonical hostname, and effective-port (`80`/`443`) match against `r.Host`. State explicitly that the WebSocket guarantee applies to requests handled by `NewUIMiddleware` (optional direct-output `ui/Caddyfile` routes bypass it).
  - *Cost & Blast Radius:* ~85 LOC in `internal/host/ui.go` (removes 6 duplicate checks in `serveCOPDirectorRoute`); updates `config_test.go:385,416,421` (and `copmcp_integration_test.go:52` if Host runs pre-readiness) to loopback URLs, and updates `config_test.go:1462-1468` to verify `gcs.boxbotix.local` returns `403` by default and `200` with `AllowedHosts: []string{"gcs.boxbotix.local"}`.
  - *Forecloses:* Accepting arbitrary `Host` headers on Origin-less `GET`/SSE, `/cop/copilot/status`, or front-door WebSocket upgrades.
- **Option B (Validate allowlist only when `Origin` is present, and only on mutating `/control/*` and `/cop/*` routes):**
  - *Cost & Blast Radius:* Leaves `GET /cop/director/events` (EventSource omits `Origin` on same-origin `GET`), `GET /cop/copilot/status`, and front-door `/ws/{telemetry,graph}` open to DNS-rebinding reads and exfiltration.
  - *Forecloses:* Uniform defense across all `NewUIMiddleware` same-origin gates.
- **Adopter Seam:** `NewUIMiddleware` / `NewStaticUIMiddleware` with empty `AllowedHosts` enforce loopback-only defaults automatically. Unit tests invoking covered middleware routes directly via `httptest.NewRequest` must use a loopback URL (`http://127.0.0.1:...`) or set `AllowedHosts`. If adopters do nothing, loopback deployments keep working while DNS-rebinding hosts fail closed (`403`).

### Decision 2: Derive Hosts from Resolved WebSocket Endpoints + Repeatable `-allowed-host HOST` (`internal/host/{ui,runtime}.go`, `cmd/bbops/main.go`)

- **Option A (Built-in loopback + hostnames of `wsRoutes.TelemetryWS`/`wsRoutes.GraphWS` + repeatable `-allowed-host HOST` with shared validation — Recommended):** Always admit `localhost` (case-insensitive, no trailing dot) and canonical loopback IP literals (`netip.Addr` with `!Is4In6()`, `Zone() == ""`, and `IsLoopback()`, rejecting `0.0.0.0`, `::`, `::ffff:127.0.0.1`, and zoned IPv6). Inside `NewUIMiddleware`, derive additional hosts solely from the already-resolved `wsRoutes.TelemetryWS` and `wsRoutes.GraphWS` endpoint URLs (`ResolveEndpoints(effectiveCfg)` already applies bind overrides, and `extractWebSocketURL` maps empty/wildcard binds to `127.0.0.1`, keeping MAVLink UDP out of HTTP allowlisting) and validate derived hosts through the exact same host-validity rules. Accept explicit proxy/LAN hostnames via `WebSocketProxyRoutes.AllowedHosts`, `host.Options.AllowedHosts`, and repeatable `-allowed-host HOST` (one host per occurrence, no comma-list syntax), validated through one shared `host.ValidateAllowedHosts` helper called offline in `-validate` and at startup in `host.Start` / `NewUIMiddleware` (rejecting empty entries, wildcards `*`/`0.0.0.0`/`::`, schemes, ports such as `gcs.boxbotix.local:80`, paths, userinfo, trailing dots, or invalid hostnames).
  - *Cost & Blast Radius:* ~60 LOC across `internal/host/ui.go`, `internal/host/runtime.go`, and `cmd/bbops/main.go`; `internal/host/config.go` needs no changes; zero new dependencies; zero overlap with `#112`.
  - *Forecloses:* Separate bind-override reads across component configs, ambiguous comma-list flag syntax, and unvalidated derived or operator hosts.
- **Option B (Read `opts.Overrides.BindHost` and component configs separately, or omit `-allowed-host`):**
  - *Cost & Blast Radius:* Duplicates `ResolveEndpoints` logic and risks coupling UDP binds; omitting `-allowed-host` breaks named reverse-proxy deployments (`gcs.boxbotix.local`) and `-bind-host 0.0.0.0` LAN hosts.
  - *Forecloses:* Single-source endpoint derivation or custom-hostname reverse-proxy deployments.
- **Adopter Seam:** Zero-flag local deployments need no flags. Reverse-proxy or LAN operators repeat `-allowed-host HOST` once per hostname/IP (or set `Options.AllowedHosts`); invalid or port-bearing entries (`-allowed-host gcs.boxbotix.local:80`) fail closed in `-validate` (exit `1`) and before listener bind in `host.Start`.

## Risks / Trade-offs

- **Synthetic `httptest.NewRequest` default host (`example.com`):** Existing unit tests at `config_test.go:385,416,421` pass relative paths defaulting to `Host: example.com`; updating them to `http://127.0.0.1:8080/...` aligns tests with real loopback traffic while proving `example.com` is rejected.
- **Direct-output Caddy routes & read-only GraphQL/search:** Optional direct-output `ui/Caddyfile` routes (`TELEMETRY_WS_HOST`/`GRAPH_WS_HOST`) bypass `NewUIMiddleware`; `/graph-gateway/graphql` and `/graph-gateway/search` remain outside `#106` scope and can be tracked separately if Host gating is desired later.

## Migration Plan

1. Obtain proposal/design approval at the recorded digest (`proposal.md`, `design.md`, `specs/host-runtime/spec.md`).
2. Implement `hostAllowlist`, shared `ValidateAllowedHosts`, resolved-WS host derivation in `NewUIMiddleware`, `Options.AllowedHosts` wiring in `host.Start`, and repeatable `-allowed-host HOST` in `cmd/bbops/main.go`.
3. Update affected `config_test.go` fixtures, add independent-oracle unit/fuzz/integration tests across `/control/*`, `/cop/*`, and `/ws/*`, run `ateam mutate` (`detection`) and `task verify`, then archive after approving review.

## Open Questions

None beyond proposal approval (`Author: gemini (gemini-4-neon, high)`; approving accepts Options 1A and 2A unless another option is named).
