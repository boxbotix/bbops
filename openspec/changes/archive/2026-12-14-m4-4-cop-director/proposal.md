# Add M4.4 MCP and copilot COP director, SKG analyst queries, and tactical geo-whiteboard

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When operators or the assistant draw map zones, routes, pins, or range-and-bearing arrows, store them as standard knowledge-graph records that stream to every connected screen and support safe removal, rather than keeping them in a separate local file outside the knowledge graph.
- When external assistant tools inspect the map or move the operator's view, expose a local-only read and view-control web endpoint with live view updates streamed over the existing server port and a hard compile-time wall blocking all vehicle control paths, rather than adding a new network port, importing an external protocol kit, or writing temporary camera moves into the knowledge graph.
- When an assistant queries entities by prefix, predicate, or relationship path, limit every query to bounded page and search sizes and include the live, stale, offline, or unconfigured status of every external feed in every answer, while keeping annotation deletion an operator-only map action, rather than allowing unrestricted database queries without feed health context or letting agents delete operator drawings.
- When an operator wants typed or push-to-talk assistant help, keep it disabled by default on offline startup and turn it on only with an optional host settings file pointing to a single compatible chat endpoint that hands the browser a short-lived local session token while keeping any external service keys strictly on the host, rather than storing keys in the browser, maintaining two assistant backends, or requiring network access at startup.
- When operators open drawing tools or the assistant panel on compact desktop screens, show them as collapsible drawers alongside the map toolbar and draw map annotations strictly in neutral colors that never mimic vehicle safety alerts, rather than permanently crowding compact screens or reusing safety alert colors.

Track: design (adds `openspec/specs/cop-director/spec.md`, extends `openspec/specs/host-runtime/spec.md` and `openspec/specs/cop-ui/spec.md`, adds `-copilot-config` boot validation and `/cop/*` routes in `cmd/bbops` and `internal/host`, and wires `AnnotationProjectionContract`).
Issue: #19
Author: gemini (gemini-4-neon, high)
Approved-by:
Judged-by: claude (claude-opus-5-5, medium) sha256:bc2a0963e3b1

## Why

`M4.1`–`M4.3` (`#16`, `#17`, `#18`) delivered the offline MapLibre globe, multi-source `cop.*` contact ingestion, and WebGL2 sensor optics with screen-space reticles. Operators conducting HADR and multi-domain missions now need persistent tactical geo-whiteboard overlays (`cop.annotation.*`), a bounded read-only MCP analyst and deterministic viewport director surface (`internal/copmcp`) that reports honest feed staleness/fallback states, and an optional loopback-brokered typed/push-to-talk copilot—strictly firewalled from `M3.1` vehicle actuation (`COMMAND_LONG` and `SET_POSITION_TARGET_LOCAL_NED`).

## What changes

- Extend `internal/copvocab` (`bbops-cop`) with `cop.annotation.*` predicates, local-authority 6-part `<org>.<platform>.situational.cop.annotation.<slug>` IDs, `cop.annotation.v1` (`AnnotationSnapshot` with `IndexingProfileSignal`), and `AnnotationProjectionContract` for operator revision-fenced deletion (`DELETE /cop/annotations/{id}`).
- Add `internal/copmcp` providing a zero-dependency Go stdlib MCP JSON-RPC 2.0 server (`POST /cop/mcp` only), a closed 8-tool bounded catalog (3 GraphQL analyst queries with spatial/freshness filters and explicit feed-source/staleness/offline attribution + 5 view/whiteboard tools: `fly_to`, `tether_entity`, `toggle_layer`, `set_optics_preset`, `draw_annotation`), viewport-only SSE (`GET /cop/director/events`), a compile-time and test-verified Hard Actuation Firewall, and one optional loopback-brokered `openai-compatible-http` Copilot adapter (`-copilot-config`, disabled by default).
- Extend `ui/` (`skg.svelte.ts`, `viewport.svelte.ts`, `TacticalCanvas.svelte`, `CopWorkspace.svelte`, `WhiteboardTools.svelte`, `CopilotPanel.svelte`, `ui/src/lib/director/`) with `AnnotationEntityState`, `"annotations"` layer rendering in non-safety hues, interactive geo-whiteboard drawing/deletion, SSE viewport-directive dispatch, and a compact collapsible typed/Push-to-Talk Copilot drawer; add SwiftShader per-test timeout headroom in `ui/e2e/ui-optics.spec.ts`.

## Capabilities and impact

Adds `openspec/specs/cop-director/spec.md` and extends `openspec/specs/host-runtime/spec.md` and `openspec/specs/cop-ui/spec.md`. Zero new Go or npm dependencies, zero gate files modified, zero TAK annotation export or actuation (`#19` HADR boundary), and full compliance with `PROVENANCE.md` clean-room rules.
