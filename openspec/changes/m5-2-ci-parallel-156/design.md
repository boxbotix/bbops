# Design: Parallel CI Legs Behind Aggregate `Required` Check (`#156`)

Author: provider `agy` (`gemini`), model `gemini-4-carbon`, effort `medium`.

## Context

- `.github/workflows/ci.yml:8-9,26-30`: Both `ateam review gate` (`Taskfile.yml:118`, `.github/workflows/merge-check.yml:105`) and the active GitHub ruleset on `main` require workflow `CI` to report exact job check name `Required` (and `Required (draft, skipped)` on draft PRs). Today one serial job runs all phases under `timeout-minutes: 35`.
- `.github/workflows/ci.yml:47-67`: One runner installs UI packages, Playwright Chromium + OS deps, `task`, `golangci-lint`, `ateam`, and `openspec` (~2 min), then runs `task verify` serially (~15.5–18.5 min total: ~1 min fmt/lint, ~5.5 min `go test -race`, ~17 s Vitest, ~5–7 min Playwright, ~3 s spec/doctor).
- `.github/workflows/merge-check.yml:73-79`: Already establishes the repository pattern for gating a required check name behind `needs:` using `if: ${{ always() && ... }}` and dynamic draft-skipped `name:`.
- `Taskfile.yml:29-65,94-114,120-138`: Already exposes discrete sub-tasks `fmt:check`, `lint`, `test`, `test:e2e`, `spec:check`, `test:spec`, and `doctor`, wrapped by `verify`'s `git status --porcelain` cleanliness guard.

## Goals / Non-Goals

- **Goals:** Cut PR and `main` CI wall-clock time from ~15.5–18.5 minutes down to the longest single leg (~6–8 minutes) by running static/spec checks, Go+Vitest tests, and Playwright E2E in parallel behind one aggregate `Required` check; avoid redundant tool installs per leg; preserve `git status --porcelain` drift detection in every leg.
- **Non-Goals:** Changing `Taskfile.yml` local `task verify` behavior, editing GitHub branch-protection rulesets, or altering `Merge check`.

## Decisions

### Decision 1: Three Parallel Legs + `always()` Aggregate `Required` Fan-In vs. Ruleset Multi-Check Edit
- **Option A (Recommended):** Split `.github/workflows/ci.yml` into three parallel jobs—`lint-and-specs` (`fmt:check`, `lint`, PR-base `spec-check --base`, `spec:check`, `test:spec`, `doctor`), `test` (`task test`: `go test -race` + Vitest), and `e2e` (`task test:e2e` + `failure() || cancelled()` artifact upload)—plus a 4th fan-in job `required` (`needs: [lint-and-specs, test, e2e]`, `name: ${{ github.event.pull_request.draft && 'Required (draft, skipped)' || 'Required' }}`, `if: ${{ always() && (github.event_name != 'pull_request' || !github.event.pull_request.draft) }}`) that exits `0` iff all three `needs.<job>.result == 'success'`. *Cost:* Single `.github/workflows/ci.yml` edit. *Blast radius:* `ci.yml` only; zero ruleset or `Taskfile.yml` changes. *Forecloses:* Nothing.
- **Option B:** Expose three separate required check names (`Lint`, `Test`, `E2E`) directly in GitHub's `main` ruleset and `Taskfile.yml:118` (`--required-checks`). *Cost:* Couples branch-protection ruleset admin edits with `Taskfile.yml` and `merge-check.yml` gate files simultaneously, breaking open PRs during rollout. *Blast radius:* Repository ruleset + 3 gate files. *Forecloses:* Atomic single-PR rollout.
- **Adopter seam:** Developers and coordinators continue checking `gh pr checks <pr> --required` (`Required` and `Merge check`) and running `task verify` locally with zero workflow or CLI changes; if any leg fails or times out, `Required` fails and links the failing leg in the same workflow run.

### Decision 2: Per-Leg Scoped Tool Installation & Working-Tree Drift Guard vs. Shared Setup Composite
- **Option A (Recommended):** Install only the binaries each leg invokes (`lint-and-specs`: `npm ci` + `task`, `golangci-lint`, `ateam`, `openspec`; `test`: `npm ci` + `task`; `e2e`: `npm ci` + `playwright install --with-deps chromium` + `task`), and wrap each leg's task execution in `Taskfile.yml:124,132`'s `before/after=$(git status --porcelain)` check. *Cost:* ~25 YAML lines. *Blast radius:* `.github/workflows/ci.yml` only; shaves ~60–90s of unused installs off `test` and `e2e`. *Forecloses:* Nothing.
- **Option B:** Duplicate the full 5-tool + Chromium installation block across all three legs. *Cost:* Wastes ~90s downloading Chromium on `lint-and-specs` and `test` and compiling `golangci-lint`/`ateam` on `test` and `e2e`. *Blast radius:* Extra runner minutes and network flake surface on every push. *Forecloses:* Minimal per-leg startup time.
- **Adopter seam:** If a future `Taskfile.yml` target added to `test` or `e2e` invokes a new external binary, that binary must be added to that leg's install step in `.github/workflows/ci.yml`; doing nothing for standard Go/Vitest/Playwright tests works automatically.

## Risks / Trade-offs

- **Risk:** If an upstream leg is `cancelled` or `skipped`, GitHub skips downstream `needs:` jobs by default, which could leave `Required` unreported or green by omission. **Mitigation:** `if: ${{ always() && (github.event_name != 'pull_request' || !github.event.pull_request.draft) }}` forces `Required` to execute whenever any non-draft run finishes, and its shell check requires every `needs.<leg>.result` to equal `'success'` explicitly (`!= 'success'` -> `exit 1`).
- **Risk:** Running sub-tasks instead of top-level `task verify` could miss `verify`'s dirty-working-tree check. **Mitigation:** Every leg records `before=$(git status --porcelain)` before running its tasks and fails non-zero if `after != before`.

## Migration Plan

1. Land `.github/workflows/ci.yml` and the `review-workflow` spec addition in one PR closing `#156`.
2. Confirm on the PR run itself that all three legs execute concurrently, wall-clock drops to the longest leg, and `ateam review gate --required-checks 'Required,Merge check'` passes without ruleset edits.

## Open Questions

None — both decisions carry recommended defaults covered by proposal approval.
