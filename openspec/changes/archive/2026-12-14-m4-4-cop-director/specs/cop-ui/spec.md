## ADDED Requirements

### Requirement: Tactical geo-whiteboard overlays, SSE viewport director consumer, and compact Copilot drawer
`skg.svelte.ts`, `viewport.svelte.ts`, `ui/src/lib/director/`, `WhiteboardTools.svelte`, `CopilotPanel.svelte`, `TacticalCanvas.svelte`, and `CopWorkspace.svelte` SHALL parse `cop.annotation.*` onto `AnnotationEntityState` (never `commandableVehicles`), toggle `"annotations"` in `COP_LAYERS` with empty default hash, render annotations in non-safety hues, dispatch validated SSE director verbs, and mount compact non-modal drawers preserving `1024×768` / `200%` layout and hotkey isolation.

#### Scenario: Whiteboard annotations render in non-safety hues, SSE director verbs update viewport state, and compact drawers stay overflow-free
- **WHEN** `ENTITY_STATES` delivers `cop.annotation.*` entities, `WhiteboardTools.svelte` draws and saves/deletes an annotation, `GET /cop/director/events` emits valid viewport verbs plus malformed/actuation payloads, and `CopilotPanel.svelte` opens offline and online at `1024×768` and `200%` zoom
- **THEN** annotations populate `skgStore.annotations` (never `commandableVehicles`) and render in non-safety hues under `"annotations"`, valid SSE verbs update `viewportStore` while bad/actuation payloads drop safely, drawer inputs block single-character hotkeys, offline copilot disables cleanly, and `1024×768` / `200%` stay overflow-free with `Escape` focus return
