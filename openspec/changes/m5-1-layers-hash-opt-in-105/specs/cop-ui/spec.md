## MODIFIED Requirements

### Requirement: Deterministic COP viewport controller verbs and URL hash serialization
`ui/src/lib/stores/viewport.svelte.ts` SHALL expose pure TypeScript controller verbs (`selectEntity`, `tetherEntity`, `setChaseLock`, `setDomainFilter`, `toggleLayer`, `setDeclutter`) decoupled from DOM handlers and serialize/hydrate viewport state deterministically via `#...` URL hashes, defaulting all `COP_LAYERS` visible when `layers` is omitted while enforcing strict opt-in visibility on explicit `#layers=` hashes aligned with `Layers & View`.

#### Scenario: Controller verbs mutate selection, tether, chase lock, domain filters, layers, and declutter deterministically
- **WHEN** callers invoke `selectEntity`, `tetherEntity`, `setChaseLock`, `setDomainFilter`, `toggleLayer`, and `setDeclutter` programmatically without DOM events (as shared by keyboard hotkeys and MCP/copilot tools)
- **THEN** reactive viewport state transitions deterministically (including clearing chase lock when camera tether is cleared and preserving domain/layer set invariants)

#### Scenario: Viewport state round-trips through URL hash serialization and sanitizes invalid fragments
- **WHEN** non-default viewport state is serialized to a URL hash string and applied to a fresh viewport store, or a malformed URL hash containing unknown domains, bogus booleans, or unrecognized keys is parsed
- **THEN** valid viewport state round-trips losslessly while unknown or malformed hash parameters fall back safely to canonical defaults without throwing

#### Scenario: Explicit #layers= URL hashes enforce strict opt-in visibility aligned with Layers & View while empty hashes default all layers on
- **WHEN** `viewport.svelte.ts` and `TacticalCanvas.svelte` hydrate empty or non-`layers` hashes (`""`, `"#"`, `#sel=...`), pre-M4.4 explicit `#layers=` lists omitting `"annotations"` (`#layers=vehicles,contacts,alerts`, `#layers=vehicles,contacts,trails,grid,alerts`), `#layers=none`, mixed known-and-unknown lists (`#layers=alerts,bogus,vehicles`), and malformed values (`#layers=`, `#layers=radar`) alongside persisted `cop.annotation.*` entities, and toggle `Annotations` in `Layers & View`
- **THEN** empty, non-`layers`, and malformed/all-unknown `layers` hashes default all `COP_LAYERS` including `"annotations"` visible and omit `layers=` when serialized, `#layers=none` hides all `COP_LAYERS`, and explicit `#layers=` lists with known `COP_LAYERS` tokens enable strictly those known layers in canonical order without auto-enabling `"annotations"` or rewriting the hash on load
- **AND** while `"annotations"` is omitted, `skgStore.annotations` remain in `Draw` without rendering on `.safety-hud-canvas` and `[data-layer-id="annotations"]` in `Layers & View` reports `aria-pressed="false"`, whereas toggling `Annotations` on flips `aria-pressed="true"`, renders annotations on `.safety-hud-canvas`, and syncs the hash (collapsing `layers=` to `""` once all `COP_LAYERS` are active)
