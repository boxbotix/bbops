# Codify strict opt-in `#layers=` URL hash hydration aligned with Layers & View

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When an operator opens a page address that explicitly lists which map layers to show, enable only the known map layers named in that address and keep any unlisted or newly introduced map layers hidden without silently adding them, while continuing to show every map layer by default when the page address omits a map layer list and collapsing the map layer parameter back out of the address once all map layers are turned on through the map layers and view panel.

Track: quick (codifies and verifies existing strict opt-in `#layers=` URL hash hydration and `Layers & View` alignment in `openspec/specs/cop-ui/spec.md` without adding a new spec Requirement, touching a second capability, adding exported surface, or changing boot, durability/ack, or gate files).
Issue: #105
Author: gemini (gemini-4-carbon, medium)
Approved-by:

## Why

PR #103 (`M4.4`) added `"annotations"` to `COP_LAYERS` in `ui/src/lib/stores/viewport.svelte.ts:52-59`. Empty or non-`layers` URL hashes default all six `COP_LAYERS` on, whereas pre-M4.4 explicit URLs (`#layers=vehicles,contacts,alerts` or `#layers=vehicles,contacts,trails,grid,alerts`) hydrate with `"annotations"` hidden. Per the owner decision on `#105` (`#issuecomment-8071791096`) and `#136` (`#issuecomment-8071795251`), `bbops` preserves strict opt-in semantics for explicit `#layers=` URL hashes aligned with `#139`'s collapsed `Layers & View` control while empty hashes default all layers on; `openspec/specs/cop-ui/spec.md` and the Vitest/Playwright suites do not yet specify or lock this contract against regressions.

## What changes

- Update `openspec/specs/cop-ui/spec.md` (`Requirement: Deterministic COP viewport controller verbs and URL hash serialization`) and document the strict opt-in `#layers=` invariant at `ui/src/lib/stores/viewport.svelte.ts:712-727` with zero new runtime migration mechanism or unrequested UI banners.
- Add an exhaustive `2^6` (`64`-subset) `COP_LAYERS` reference-model test in `ui/src/lib/stores/viewport.test.ts` covering empty/non-`layers` hashes, pre-M4.4 `#layers=vehicles,contacts,alerts` and `#layers=vehicles,contacts,trails,grid,alerts`, `#layers=none`, shuffled/duplicate/mixed-unknown tokens, malformed fallbacks, and URL hash collapse to `""` when `"annotations"` completes `COP_LAYERS`.
- Add mounted `TacticalCanvas` `Layers & View` verification in `ui/src/lib/director/director.test.ts`, live Chromium pixel + `Layers & View` opt-in E2E verification in `ui/e2e/cop-director.spec.ts`, and 6-step UI mutation checks on `viewport.svelte.ts` and `TacticalCanvas.svelte`.

## Capabilities and impact

Modifies one existing requirement in `openspec/specs/cop-ui/spec.md`. Touches `ui/src/lib/stores/viewport.svelte.ts`, `ui/src/lib/stores/viewport.test.ts`, `ui/src/lib/director/director.test.ts`, and `ui/e2e/cop-director.spec.ts` only; zero Go packages, zero new dependencies, and zero gate files are modified.
