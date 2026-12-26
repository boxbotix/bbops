## 1. Proposal Approval Gate

- [ ] 1.1 Hold: OPEN-Q proposal awaits owner approval

## 2. Store Invariant Documentation, Exhaustive Subset Reference-Model Tests & Mutation Check

- [ ] 2.1 Document the strict opt-in explicit `#layers=` hydration invariant at `ui/src/lib/stores/viewport.svelte.ts:712-727` (preserving zero runtime migration logic), add an exhaustive `2^6` (`64`-subset) `COP_LAYERS` reference-model and legacy pre-M4.4 `#layers=vehicles,contacts,alerts` / `#layers=vehicles,contacts,trails,grid,alerts` opt-in collapse test in `ui/src/lib/stores/viewport.test.ts:135-210`, and prove 6-step non-destructive UI mutation `detection` on `ui/src/lib/stores/viewport.svelte.ts` against an auto-enable `"annotations"` migration mutant (`npm --prefix ui run check` exit `0` + `npm --prefix ui run test -- src/lib/stores/viewport.test.ts` kills mutant + SHA-256 restore verified).

## 3. Mounted Layers & View + Live Chromium E2E Verification & Full Gate

- [ ] 3.1 Add mounted `TacticalCanvas` `Layers & View` (`Map Layers` `[data-layer-id="annotations"]` `aria-pressed`, canvas visibility, and `onSyncHash` collapse) coverage in `ui/src/lib/director/director.test.ts:135-156`, prove 6-step non-destructive UI mutation `detection` on `ui/src/lib/components/TacticalCanvas.svelte:1714-1716,3049-3063`, extend `ui/e2e/cop-director.spec.ts:10-56` to verify `/#layers=vehicles,contacts,alerts` and `/#layers=vehicles,contacts,trails,grid,alerts` keep persisted `ENTITY_STATES` annotations retained in `Draw (1)` yet unrendered on `.safety-hud-canvas` with `Annotations` `aria-pressed="false"` inside `Layers & View` until opted in (collapsing `#layers=vehicles,contacts,trails,grid,alerts` back to `""`), and confirm `ateam test-spec` and `task verify` exit `0` on a clean tree.

## 4. Post-Approval OpenSpec Archive

- [ ] 4.1 Archive `openspec/changes/m5-1-layers-hash-opt-in-105` to `openspec/changes/archive/<YYYY-MM-DD>-m5-1-layers-hash-opt-in-105` and promote `specs/cop-ui/spec.md` to `openspec/specs/cop-ui/spec.md` in one docs-only commit after cross-provider `APPROVE` and before arming auto-merge.
