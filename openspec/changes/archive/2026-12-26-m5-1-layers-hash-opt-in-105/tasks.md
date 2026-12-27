## 1. Proposal Approval Gate

- [x] 1.1 Obtain proposal approval recorded in `proposal.md`.

## 2. Store Invariant Documentation, Subset Reference-Model Tests & Store Mutation Check

- [x] 2.1 Document the strict opt-in explicit `#layers=` hydration invariant at `ui/src/lib/stores/viewport.svelte.ts:712-727` (preserving zero runtime edit), cover all `2^6` (`64`) `COP_LAYERS` subsets against a test-owned expected set plus both pre-M4.4 legacy lists in `ui/src/lib/stores/viewport.test.ts:135-210` (reusing existing malformed and mixed-token assertions, verifying `#layers=vehicles,contacts,alerts` remains a subset after `"annotations"` opt-in, `#layers=vehicles,contacts,trails,grid,alerts` becomes `""` with no other state, and `#sel=...&layers=vehicles,contacts,trails,grid,alerts` omits only `layers=` while preserving unrelated viewport state), and prove 6-step non-destructive UI mutation `detection` on `ui/src/lib/stores/viewport.svelte.ts` (`npm --prefix ui run check` exit `0` + `npm --prefix ui run test -- src/lib/stores/viewport.test.ts` kills mutant + SHA-256 restore verified).

## 3. Persisted-Pin Browser E2E Flow, 6-Step Browser TacticalCanvas Mutation Check & Full Gate

- [x] 3.1 Extend the existing persisted-pin flow in `ui/e2e/cop-director.spec.ts:25-56` before deletion: load the five-layer legacy URL (`/#layers=vehicles,contacts,trails,grid,alerts`) and verify the URL stays unchanged, `Draw (1)` persists, `Annotations` is unpressed, and the in-view pin is absent; enable `Annotations` in `Layers & View` and verify pressed state, visible pin, and empty hash. Prove `ui/src/lib/components/TacticalCanvas.svelte:1714-1716,3049-3063` mutation `detection` with protocol § 3's six-step browser procedure (`mktemp` backup + `npm --prefix ui run check` + `npm --prefix ui run build` + `task test:e2e` + SHA-256 restore), then run `ateam test-spec` and `task verify` exit `0` on a clean tree.
- [x] 3.2 Navigate via `await page.goto("about:blank")` before loading the five-layer legacy `#layers=` URL in `ui/e2e/cop-director.spec.ts:112-120` and assert a non-null `ok()` document response (`#issuecomment-8106537641`) so fresh-document startup mount hydration (`ui/src/routes/+page.svelte:67-72`) and persisted `ENTITY_STATES` `Draw (1)` reconnect are genuinely exercised, rerun the 6-step browser `TacticalCanvas.svelte` mutation check, and pass `task verify` exit `0` on a clean tree.

## 4. Post-Approval OpenSpec Archive

- [x] 4.1 Archive `openspec/changes/m5-1-layers-hash-opt-in-105` to `openspec/changes/archive/<YYYY-MM-DD>-m5-1-layers-hash-opt-in-105` and promote `specs/cop-ui/spec.md` to `openspec/specs/cop-ui/spec.md` in one docs-only commit after cross-provider `APPROVE` and before arming auto-merge.
