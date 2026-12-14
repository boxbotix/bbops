## Context

- **COP vocabulary & SKG projections (`internal/copvocab/pack.go:25-166`, `internal/copvocab/entity_id.go:57-95`, `internal/copvocab/snapshot.go:436-542`, `internal/copvocab/cop_pack.json:1-134`):** `bbops-cop` registers 23 `cop.*` predicates and `cop.contact` with local-authority 6-part IDs, `ValidateViewshedJSON` GeoJSON CRS84 validation, and `ContactProjectionContract` (`IndexingProfileSignal`).
- **Host boot, routes & actuation firewall (`cmd/bbops/main.go:36-113`, `internal/host/runtime.go:120-127,268-290,323-420`, `internal/host/ui.go:28-163,341-364`, `internal/host/search.go:20-55`, `internal/control/http.go:12-78`):** `host.Start` validates optional feature configs before listener startup, wires `projection.MutationClient` when contracts exist, and serves `/control/command`, `/control/teleop`, `/graph-gateway/search`, `/tiles/*`, and `/ws/*` on one `ServiceManager` HTTP port (`configs/bbops.json:18-54`). `internal/copfeeds/service.go:35-67,118-126` and `internal/tak/service.go:40-82` expose feed counters and use `projection.MutationClient` for revision-fenced deletes.
- **GraphQL, UI stores/canvas & WebGL E2E (`ui/src/lib/graphql.ts:7-172`, `ui/src/lib/stores/skg.svelte.ts:120-264,1078-1153`, `ui/src/lib/stores/viewport.svelte.ts:52-60,112-171,406-534`, `ui/src/lib/components/TacticalCanvas.svelte:1467-1673,1793-1900`, `ui/src/lib/components/CopWorkspace.svelte:194-381`, `ui/src/routes/+page.svelte:33-106`, `ui/e2e/ui-optics.spec.ts:6-11,257-260`):** `skgStore` parses `uxs-vehicle`, `external-contact`, and `generic` entities; `viewportStore` owns `selectEntity`, `tetherEntity`, `setCameraPose`, `toggleLayer`, and `setOpticsPreset` (`COP_LAYERS` defaults serialize to `""`); `TacticalCanvas.svelte` uses compact non-modal toolbar drawers (`Optics` with `Escape` focus return); `ui-optics.spec.ts` runs two SwiftShader WebGL2 tests under default Playwright timeout.

## Goals / Non-Goals

- **Goals:** Persist tactical geo-whiteboard annotations (`polygon`, `polyline`, `pin`, `measure`) as `cop.annotation.*` entities in `ENTITY_STATES`; expose a bounded, zero-dependency read-only MCP analyst & viewport director surface (`internal/copmcp`) backed by `semengine` GraphQL with explicit feed-source and staleness/offline attribution; enforce a compile-time + test-verified Hard Actuation Firewall blocking `COMMAND_LONG` / `SET_POSITION_TARGET_LOCAL_NED` / `/control/*`; provide an optional loopback-brokered typed/PTT Copilot panel that disables cleanly when offline or unconfigured; give `ui/e2e/ui-optics.spec.ts` per-test SwiftShader timeout headroom (`120 s`).
- **Non-Goals:** Exporting annotations to TAK (explicitly deferred by `#19`), adding third-party Go/npm dependencies, adding new TCP listener ports or `configs/bbops.json` migrations, adding a second MCP transport or second Copilot backend, or granting any agent/copilot vehicle actuation reachability.

## Decisions

### Decision 1: `cop.annotation.*` SKG Schema, Persistence, and Revision-Fenced Deletion

- **Option A (Extend `bbops-cop` in `internal/copvocab` + `entity.cop.annotation.upsert` + `projection.MutationClient` delete — Recommended):** Add `cop.annotation` entity type, `AnnotationDomainDelegation`, `AnnotationEntityID(org, platform, id)` (`<org>.<platform>.situational.cop.annotation.<slug>`), 9 lowercase 3-part `cop.annotation.*` predicates (`kind`, `role`, `geometry`, `author`, `notes`, `createdat`, `updatedat`, `rangem`, `bearingdeg`), and `AnnotationSnapshot` (`cop.annotation.v1`, `IndexingProfileSignal`, reusing CRS84 GeoJSON validation capped at `<= 256` vertices / `<= 64 KiB`). Publish upserts to JetStream `entity.cop.annotation.upsert` (matched by `ENTITY` stream `entity.>`) and wire `AnnotationProjectionContract` unconditionally in `host.Start` for operator revision-fenced `Delete` via `POST /cop/annotations` and `DELETE /cop/annotations/{id}` (same-origin, readiness-gated).
  - *Cost & Blast Radius:* ~280 LOC in `internal/copvocab` + ~40 LOC in `internal/host/runtime.go`; zero new NATS streams/buckets; `graph-websocket` and GraphQL pick up annotations automatically.
  - *Forecloses:* Unindexed sidecar JSON files invisible to GraphQL/WS #2.
- **Option B (Separate file/SQLite annotation store outside `ENTITY_STATES`):** Breaks `#19` requirement to persist `cop.annotation.*` in `ENTITY_STATES` and requires separate sync/query plumbing. *Forecloses:* unified SKG analyst queries over annotations.
- **Adopter Seam:** Existing `cop.contact` callers are unchanged; `copvocab.RegisterPayloads` registers both `cop.contact.v1` and `cop.annotation.v1`. Doing nothing keeps `ENTITY_STATES` free of annotations until created.

### Decision 2: Read-Only MCP Transport, SSE Director Bus, and Compile-Time Hard Actuation Firewall

- **Option A (Stdlib MCP JSON-RPC 2.0 on `POST /cop/mcp` only, viewport-only SSE `GET /cop/director/events`, structural package isolation — Recommended):** Implement MCP JSON-RPC 2.0 (`initialize`, `ping`, `tools/list`, `tools/call`) in `internal/copmcp` with Go stdlib only (`encoding/json`, `net/http`) on `POST /cop/mcp` only. `GET /cop/director/events` carries only viewport directives (`flyTo`, `tetherEntity`, `toggleLayer`, `setOpticsPreset`) via bounded per-client SSE fan-out (same-origin, max 16 clients, drop-oldest ring, clean `ShutdownCtx` exit); annotation changes reach clients through `ENTITY_STATES`. Enforce compile-time isolation: `internal/copmcp` imports zero packages from `internal/control`, `internal/mavlink`, `internal/mavcodec`, or `internal/tak`, verified by an import-graph test and negative actuation-tool tests.
  - *Cost & Blast Radius:* ~550 LOC in `internal/copmcp` + ~90 LOC in `internal/host/ui.go`; zero new ports or dependencies; zero `configs/bbops.json` changes.
  - *Forecloses:* Third-party MCP SDK churn, duplicate annotation SSE streams, and ephemeral camera writes to `ENTITY_STATES`.
- **Option B (Add a 3rd NATS `output/websocket` port in `configs/bbops.json` + third-party MCP SDK):** Requires KV flow migration, new port allocation in `StartEphemeral`, and external dependency auditing. *Forecloses:* zero-migration host boot.
- **Option C (Persist ephemeral viewport moves into `ENTITY_STATES` KV):** Causes `PREDICATE_INDEX` / `graph-lexical` churn on every pan/zoom and leaks one user's camera into the SKG. *Forecloses:* clean SKG separation.
- **Adopter Seam:** `isReservedBackendPath` adds `/cop` and `/cop/`; existing `/control/*`, `/ws/*`, `/tiles/*`, and `/graph-gateway/*` routes are untouched. Doing nothing leaves MCP/SSE idle with zero background goroutines.

### Decision 3: Bounded 8-Tool MCP Catalog and Mandatory Feed Staleness/Fallback Attribution

- **Option A (Closed 8-tool schema with strict bounds + mandatory `attribution` block on every analyst result — Recommended):** Expose a closed 8-tool catalog: 3 SKG analyst tools (`query_entities_by_prefix`, `query_entities_by_predicate`, `query_path_search`) backed by `semengine` GraphQL (`POST /graph-gateway/graphql`) plus server-side spatial (`bbox`/`near` haversine) and freshness (`all`/`live`/`stale`) filters, and 5 view/whiteboard tools (`fly_to`, `tether_entity`, `toggle_layer`, `set_optics_preset`, `draw_annotation`). Operator deletion remains strictly on `DELETE /cop/annotations/{id}` (not exposed as an MCP tool). Enforce strict bounds (`limit 1..100`, `max_depth 1..5`, `max_nodes 1..100`, unknown JSON fields rejected). Extend `copfeeds.Service` and `tak.Service` with read-only per-feed status snapshots (`id`, `type`, `status`, `last_poll_at`, `last_error`, `contact_count`) so every analyst response explicitly reports `attribution.feeds` (including `unconfigured`/`offline`/`stale` ADS-B, AIS, CS API, or TAK layers).
  - *Cost & Blast Radius:* ~40 LOC read-only status accessors in `internal/copfeeds` & `internal/tak`; deterministic bounded memory and latency.
  - *Forecloses:* Unbounded GraphQL pass-through queries, agent deletion of operator drawings, or silent omission of stale/offline feeds.
- **Option B (Arbitrary raw GraphQL pass-through tool without feed-status metadata):** Risks unbounded traversal cost and hides offline/stale feed state from analyst answers. *Forecloses:* verifiable bounded analyst safety.
- **Adopter Seam:** `copfeeds` and `tak` callers see only an additive read-only status snapshot method; existing polling/mTLS behavior is unchanged.

### Decision 4: Optional Loopback-Brokered Copilot Session Adapter (`-copilot-config`)

- **Option A (Opt-in `-copilot-config <path>`, disabled on default offline boot, single `openai-compatible-http` mode with short-lived loopback session tokens — Recommended):** Add `-copilot-config` validated offline in `cmd/bbops -validate` and before listener startup in `host.Start` (zero credentials stored in KV). When omitted, `GET /cop/copilot/status` reports `{enabled: false, mode: "disabled"}` and `/cop/copilot/{session,turn}` fail closed (`503 copilot_disabled`) with zero outbound I/O. When configured with one `openai-compatible-http` mode (loopback or allowlisted endpoint, `api_key_env` held on the host, tested against a mock HTTP server), `POST /cop/copilot/session` issues a 256-bit short-lived loopback bearer token (`60..900 s`, max 16 sessions) and `POST /cop/copilot/turn` invokes only `copmcp.Server.CallTool` (same actuation firewall).
  - *Cost & Blast Radius:* ~240 LOC in `internal/copmcp/copilot*.go` + ~25 LOC in `cmd/bbops/main.go` & `internal/host/runtime.go`; zero impact on zero-flag offline boot.
  - *Forecloses:* Browser-held API keys, redundant dual copilot backends, or mandatory online connectivity.
- **Option B (Direct browser-to-provider LLM calls with client-side credentials):** Leaks credentials to browser storage/network inspection and bypasses the host actuation firewall. *Forecloses:* host-enforced firewall and credential isolation.
- **Adopter Seam:** Operators who do not pass `-copilot-config` get a quiet offline boot and a clearly labeled disabled Copilot drawer.

### Decision 5: Tactical Geo-Whiteboard UX, Non-Safety Palette, and Compact Non-Modal Drawers

- **Option A (`"annotations"` in `COP_LAYERS`, `AnnotationEntityState`, non-safety palette, compact non-modal drawers — Recommended):** Add `"annotations"` to `COP_LAYERS` (default visible, keeping default URL hash `""`), parse `cop.annotation.*` into `AnnotationEntityState` in `skg.svelte.ts` (never in `commandableVehicles`), render polygons/polylines/pins/range-bearing arrows in `TacticalCanvas.svelte` strictly in non-safety sky/indigo/slate tones (never `#ef4444`/`#f59e0b`/`#22c55e`), and mount `WhiteboardTools.svelte` and `CopilotPanel.svelte` (typed input + graceful Web Speech API PTT fallback) as compact collapsible non-modal drawers (`aria-expanded`, `aria-controls`, `Escape` focus return, hotkey-safe editable targets).
  - *Cost & Blast Radius:* ~550 LOC across `ui/src/lib/director/`, `WhiteboardTools.svelte`, `CopilotPanel.svelte`, `skg.svelte.ts`, `viewport.svelte.ts`, `TacticalCanvas.svelte`, and `CopWorkspace.svelte`; zero npm deps; preserves `1024×768` / `200%` zoom headroom.
  - *Forecloses:* Permanent sidebars crowding `1024×768` or safety-color collisions.
- **Option B (Always-expanded permanent whiteboard and copilot sidebars):** Causes horizontal overflow / clipped controls at `1024×768` and `200%` zoom. *Forecloses:* compact desktop compliance.
- **Adopter Seam:** Existing `ViewportStore` / `TacticalCanvas` consumers keep unchanged defaults; SSE director subscription is optional and auto-cleans on unmount.

## Risks / Trade-offs

- **SSE connection / shutdown leaks:** Bounded client cap (`16`), drop-oldest channel buffer (`32`), and `ShutdownCtx` cancellation guarantee clean `host.Runtime.Stop` without hanging HTTP handlers.
- **GraphQL self-call latency or readiness races:** `copmcp` queries local loopback `/graph-gateway/graphql` using a bounded `5 s` context timeout and gates all `/cop/*` routes behind `rt.isUIAdmitted()` (`503` pre-ready).
- **Compact layout & hotkey safety:** Drawer inputs live inside standard `<input>`/`<textarea>` elements already excluded by `isEditableHotkeyTarget` (`ui/src/lib/viewport/hotkeys.ts:53-88`), and drawer toggles preserve `1024×768` / `200%` zoom budgets.

## Migration Plan

1. Obtain proposal approval on `proposal.md`, `design.md`, and `specs/{cop-director,host-runtime,cop-ui}/spec.md`.
2. Land `internal/copvocab` annotation vocabulary + `AnnotationSnapshot` + `AnnotationProjectionContract` and read-only feed-status snapshots in `internal/copfeeds` & `internal/tak` with Go unit + `ateam mutate` verification.
3. Land `internal/copmcp` (MCP JSON-RPC 2.0 on `POST /cop/mcp`, 8-tool catalog + GraphQL analyst spatial/staleness filters + feed attribution, viewport-only `DirectorBus` SSE, Hard Actuation Firewall, optional `openai-compatible-http` Copilot session broker) wired into `internal/host` & `cmd/bbops` with `-race` integration and `ateam mutate` verification.
4. Land UI `AnnotationEntityState`, `"annotations"` layer, `ui/src/lib/director/`, `WhiteboardTools.svelte`, `CopilotPanel.svelte`, `TacticalCanvas`/`CopWorkspace` integration, and `ui/e2e/ui-optics.spec.ts` per-test SwiftShader timeout headroom (`120 s`) with Vitest, UI mutation check, and Playwright E2E tests; pass `task verify`.

## Open Questions

None beyond proposal approval (`Author: gemini (gemini-4-neon, high)`; approving accepts Options 1A, 2A, 3A, 4A, and 5A unless another option is named).
