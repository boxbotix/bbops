# Design: CI Job Headroom, SwiftShader Display Density & E2E Poll Hardening (`#154`, `#148`)

Author: provider `agy` (`gemini`), model `gemini-4-carbon`, effort `medium`.

## Context

- `.github/workflows/ci.yml:29-30`: `Required` runs on 2-vCPU `ubuntu-latest` with `timeout-minutes: 20`.
- `.github/workflows/ci.yml:65-75`: `task verify` runs in one job, and `Upload Playwright failure traces and screenshots` uses `if: failure()`, skipping `ui/test-results/` uploads when GitHub cancels a timed-out job (`conclusion: cancelled`).
- `Taskfile.yml:50-65,120-138`: `task verify` runs `fmt:check`, `lint`, `go test -race -count=1 ./...` (~6m10s on CI), Vitest, `npm --prefix ui run build`, and 18 sequential Playwright specs (~10m04s elapsed before Playwright starts).
- `ui/playwright.config.ts:11-35`: runs `workers: 1`, `viewport: { width: 1440, height: 900 }`, `deviceScaleFactor: 2`, and `--use-angle=swiftshader`, software-rasterizing `2880x1800` (`5.18M px`) across stacked WebGL2 and Canvas2D layers in all 18 tests.
- `ui/e2e/cop-workspace.spec.ts:248,604-616`: explicitly verifies `2x` DPR backing-store scaling (`c.width === Math.floor(c.clientWidth * 2)`), whereas lines `3623-3725` exercise `mesh-supervisory` Rover `#2` Disarm/Arm and rapid viewport resizes with `5_000 ms` `data-phase="confirmed"` timeouts (`#148`).
- `ui/e2e/ui-optics.spec.ts:116-145,414-455`: `countGreenSafetyHudPixels` strides `hudData` by 8 bytes (2 pixels), assuming `DPR=2` 4-px physical strokes, with `10_000`–`15_000 ms` SwiftShader shader/screenshot poll budgets.

## Goals / Non-Goals

- **Goals:** Restore generous wall-clock headroom for `Required` on `main` and `M5.2` PRs; cut 2-vCPU SwiftShader pixel raster load by 75% on non-DPR E2E specs while keeping explicit `2x` DPR canvas qualification on CI; preserve Playwright traces on cancelled jobs; close `#148` and `ui-optics.spec.ts` SwiftShader poll flakes.
- **Non-Goals:** Splitting or renaming the `CI` / `Required` check read by `ateam review gate` and `main` ruleset (`.github/workflows/ci.yml:8-9`); changing production `bbops` Go or Svelte runtime behavior.

## Decisions

### Decision 1: `Required` Job Timeout Budget and Cancellation Artifact Upload
- **Option A (Recommended):** Keep the single `Required` job name/contract in `.github/workflows/ci.yml:27-30,68-75`, raise `timeout-minutes` from `20` to `35`, and set the trace upload condition to `if: failure() || cancelled()`. *Cost:* 2 lines in a gate file (requires direct owner SHA confirmation at merge). *Blast radius:* CI workflow config only. *Forecloses:* Nothing.
- **Option B:** Keep `timeout-minutes: 20` and split Go and Playwright into separate parallel jobs. *Cost:* Renames/restructures checks read by `main` ruleset and `Taskfile.yml:118` (`--required-checks 'Required,Merge check'`). *Blast radius:* Repository branch-protection ruleset and merge gate. *Forecloses:* Single-job `task verify` parity without ruleset edits.
- **Adopter seam:** Contributors keep running `task verify` unchanged; if a future CI run hangs past 35 minutes, `playwright-e2e` artifacts are still uploaded on cancellation without developer action.

### Decision 2: SwiftShader `deviceScaleFactor` in CI vs. Explicit Retina Qualification
- **Option A (Recommended):** Set `deviceScaleFactor: process.env.CI ? 1 : 2` in `ui/playwright.config.ts:23` and wrap `ui/e2e/cop-workspace.spec.ts:248`'s DPR canvas-scaling test in a `test.describe` block with `test.use({ deviceScaleFactor: 2 })`. *Cost:* ~6 lines. *Blast radius:* Non-DPR CI E2E specs render `1440x900` (`1.29M px`, 4x fewer SwiftShader pixels) while local runs and CI DPR qualification still test `2x` Retina canvases. *Forecloses:* Implicit `DPR=2` assumptions in unrelated specs that do not request `deviceScaleFactor: 2`.
- **Option B:** Keep `deviceScaleFactor: 2` globally across all 18+ specs and rely solely on raising `timeout-minutes`. *Cost:* Zero config lines, but keeps 2-vCPU SwiftShader saturated at `26M px/frame` across stacked canvases, causing slow PR feedback and shader poll contention. *Blast radius:* All CI runs stay 18–25+ minutes. *Forecloses:* Fast CI E2E turnaround as `M5.2` `#153` adds operator journeys.
- **Adopter seam:** Any new E2E test asserting `window.devicePixelRatio === 2` or `2x` canvas pixel dimensions declares `test.use({ deviceScaleFactor: 2 })`; tests that do nothing run at `1x` on CI and `2x` locally, and DPR-independent helpers read `canvas.width / canvas.clientWidth`.

### Decision 3: DPR-Safe Pixel Stride and Post-Resize Command-Status Reconciliation (`#148`)
- **Option A (Recommended):** In `ui/e2e/ui-optics.spec.ts:116-145,414`, stride `hudData` by `4` bytes (every pixel on `1x`, or `devicePixelRatio >= 2 ? 8 : 4`) so `1.6`–`2 px` strokes are never stepped over at `1x` DPR, and allow `20_000 ms` SwiftShader shader/screenshot poll windows; in `ui/e2e/cop-workspace.spec.ts:3656-3730`, await one animation frame after rapid viewport resizes and use `10_000 ms` `data-phase="confirmed"` reconciliation windows matching `mavlink-signing.spec.ts:120` (`SupervisoryAckTimeout` is `4 s` + `1–4 Hz` SKG delivery). *Cost:* ~15 test lines. *Blast radius:* Test-only (`ui/e2e/`). *Forecloses:* Nothing.
- **Option B:** Add fixed `page.waitForTimeout(2000)` sleeps around every command and optics step. *Cost:* Adds deterministic wall-clock bloat without bounding actual condition readiness. *Blast radius:* Slower local and CI runs. *Forecloses:* Event-driven readiness checks.
- **Adopter seam:** Test authors use `expect(...).toHaveAttribute(..., { timeout: 10_000 })` for `ENTITY_STATES`-reconciled discrete command phases rather than `5_000 ms` on supervisory/SwiftShader stages; doing nothing on existing tests keeps current behavior intact.

## Risks / Trade-offs

- **Risk:** Another E2E pixel helper implicitly assumed `DPR=2`. **Mitigation:** Verified every `devicePixelRatio` / `dpr` / `canvas.width` consumer across `ui/e2e/*.spec.ts` (`cop-workspace.spec.ts:342,608,2355`, `viewport-globe.spec.ts:570`, `ui-optics.spec.ts:130`); all others compute `canvas.width / canvas.clientWidth` dynamically, and `CI=1 task test:e2e` validates the exact CI configuration locally before push.
- **Trade-off:** Touching `.github/workflows/ci.yml` triggers protocol § 4 gate-file confirmation, requiring one explicit owner SHA approval comment before squash-merging.

## Migration Plan

1. Update `.github/workflows/ci.yml`, `ui/playwright.config.ts`, `ui/e2e/cop-workspace.spec.ts`, and `ui/e2e/ui-optics.spec.ts` in one PR closing `#154` and `#148`.
2. Verify both default local (`DPR=2`) and `CI=1` (`DPR=1` default + `DPR=2` scoped) Playwright runs pass, pass `task verify`, obtain cross-provider review + owner `gate-change-approved: <sha>`, and confirm post-merge `main` CI turns green before launching `#150`.

## Open Questions

None — all decisions carry recommended defaults covered by proposal approval.
