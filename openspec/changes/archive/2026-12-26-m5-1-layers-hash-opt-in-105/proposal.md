# Codify strict opt-in `#layers=` URL hash hydration aligned with Layers & View

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When an operator opens a page address that explicitly lists which map layers to show, enable only the known map layers named in that address and keep any unlisted or newly introduced map layers hidden without silently adding them, while continuing to show every map layer by default when the page address omits a map layer list and omitting only the map layer parameter from the address while preserving any other view settings once all map layers are turned on through the map layers and view panel.

Track: quick (codifies and verifies existing strict opt-in `#layers=` URL hash hydration and `Layers & View` alignment in `openspec/specs/cop-ui/spec.md` without adding a new spec Requirement, touching a second capability, adding exported surface, or changing boot, durability/ack, or gate files).
Issue: #105
Author: gemini (gemini-4-carbon, medium)
Approved-by:
Judged-by: codex (gpt-6.3-astra, medium) sha256:52a3c8598b5e

## Why

PR #103 (`M4.4`) added `"annotations"` to `COP_LAYERS` in `ui/src/lib/stores/viewport.svelte.ts:52-59`. Empty or non-`layers` URL hashes default all six `COP_LAYERS` on, whereas pre-M4.4 explicit URLs (`#layers=vehicles,contacts,alerts` or `#layers=vehicles,contacts,trails,grid,alerts`) hydrate with `"annotations"` hidden. Per the owner decision on `#105` (`#issuecomment-8071791096`) and `#136` (`#issuecomment-8071795251`), `bbops` preserves strict opt-in semantics for explicit `#layers=` URL hashes aligned with `#139`'s collapsed `Layers & View` control while empty hashes default all layers on; `openspec/specs/cop-ui/spec.md` and the Vitest/Playwright suites do not yet specify or lock this contract against regressions.

## What changes

- Update `openspec/specs/cop-ui/spec.md` (`Requirement: Deterministic COP viewport controller verbs and URL hash serialization`) and document the strict opt-in `#layers=` invariant at `ui/src/lib/stores/viewport.svelte.ts:712-727` with zero migration logic, UI banner, new dependency, or runtime edit.
- Add a `2^6` (`64`-subset) `COP_LAYERS` reference-model test in `ui/src/lib/stores/viewport.test.ts` reusing existing malformed and mixed-token assertions while covering both pre-M4.4 legacy lists (`#layers=vehicles,contacts,alerts` remaining a subset after opt-in, `#layers=vehicles,contacts,trails,grid,alerts` becoming `""` with no other state, and omitting only `layers=` while preserving unrelated viewport state once all layers are active), plus the 6-step store mutation check on `ui/src/lib/stores/viewport.svelte.ts`.
- Extend the existing persisted-pin flow in `ui/e2e/cop-director.spec.ts` before deletion: load `#layers=vehicles,contacts,trails,grid,alerts` and verify the URL stays unchanged, `Draw (1)` persists, `Annotations` is unpressed, and the pin is absent; enable `Annotations` in `Layers & View` and verify pressed state, visible pin, and empty hash; and prove `TacticalCanvas.svelte` mutation detection with the 6-step browser procedure before running `ateam test-spec` and `task verify` on a clean tree.

## Capabilities and impact

Modifies one existing requirement in `openspec/specs/cop-ui/spec.md`. Touches `ui/src/lib/stores/viewport.svelte.ts`, `ui/src/lib/stores/viewport.test.ts`, and `ui/e2e/cop-director.spec.ts` only; zero Go packages, zero new dependencies, and zero gate files are modified.
