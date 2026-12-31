# Design: Live `bbstack` SITL Drift Failure Tracking, Pin Check & Spec Alignment (`#172`)

Author: provider `agy` (`gemini`), model `gemini-4-carbon`, effort `medium`.

## Context

- **Silent `compare` failures in `.github/workflows/bbstack-sitl-drift.yml` (`.github/workflows/bbstack-sitl-drift.yml:22-31,58-76,140-264,266-354`):** The workflow triggers strictly on `schedule` and `workflow_dispatch` with workflow-wide `permissions: contents: read`. `preflight` (`58-76`) fails closed when `BBSTACK_READ_TOKEN` is absent (runs `52767662556` and `52981754838`), and `compare` (`266-354`) classifies `no-drift` (exit `0`) versus `incomplete-evidence`, `setup-failed`, `upstream-main-drift`, `main-build-failed`, `pinned-build-failed`, `pinned-only-failed`, and `both-legs-failed` (exit `1`), writing `$GITHUB_STEP_SUMMARY` without opening or updating a tracking issue.
- **Qualification runner & workflow contract tests (`internal/sitldrift/qualify.go:96-111,1071-1122,1753-1975,1977-2189`, `internal/sitldrift/qualify_test.go:1541-1915,1967-1999`):** Stage 6 of `Qualify` already runs the 2-waypoint `0xB1` mission lifecycle on `Rover (#2)` and `SurfaceBoat (#3)` (`Report.RoverMissionQualified`, `Report.SurfaceBoatMissionQualified`). `TestBBStackSITLDriftWorkflowContract` executes extracted `leg-summary` and `compare-drift` shell steps in `task verify`, while `TestLiveBBStackSITLContractQualification` (`1967-1999`) skips during `task verify` / PR `CI` when `BBNAV_BIN`/`BBOPS_BIN`/`BRIDGE_BIN` and `BBOPS_REQUIRE_LIVE_SITL` are unset and omits mission flags from its `t.Logf` summary (`1987-1998`).
- **Stale pin & unchecked `HEAD` in `scripts/demo-sitl.sh` (`scripts/demo-sitl.sh:4-12`, `internal/mocksitl/swarm.go:29`):** `mocksitl.UpstreamBBStackCommit` pins `c3227154686a562c3871e92086ff9cd938d947a9`, whereas `scripts/demo-sitl.sh:6` hardcodes `327a2f1549f6e274d1e0d1c8db49c453cfb7ab5b` in its missing-`BBSTACK_DIR` error and builds whatever `BBSTACK_DIR` has checked out without comparing `HEAD` against `UpstreamBBStackCommit`.
- **Spec wording versus required PR `CI` (`openspec/specs/host-runtime/spec.md:195-217`, `docs/BBSTACK_SITL.md:37,79`, `.github/workflows/ci.yml:12-179`):** `host-runtime` Scenario 3 (`213-217`) states mission qualification across both the passive fixture and live `bbnav sitl` without separating required PR/`main` `CI` (`task verify` passive `mocksitl` peer; live subprocess test skipped) from the non-required scheduled/dispatched live `bbnav sitl` workflow (`BBOPS_REQUIRE_LIVE_SITL=1`).

## Goals / Non-Goals

- **Goals:** Once the owner sets `BBSTACK_READ_TOKEN`, record one green run of `.github/workflows/bbstack-sitl-drift.yml` covering the 2-waypoint mission stages at pinned `mocksitl.UpstreamBBStackCommit` linked on `#172`; make any failed `compare` job open or update one open tracking issue; make `scripts/demo-sitl.sh` extract `UpstreamBBStackCommit` dynamically, warn on `BBSTACK_DIR` `HEAD` mismatch, and name the current pin; align `openspec/specs/host-runtime/spec.md` (and `docs/BBSTACK_SITL.md`) with required-CI versus scheduled/dispatched live coverage.
- **Non-Goals:** Widening live `bbnav sitl` mission coverage beyond today's 2-waypoint happy path (error ACKs, turns, cross-current during missions), gating PR merges on `bbstack-sitl-drift.yml`, auto-closing tracking issues on green runs, or adding Go/npm/Action dependencies.

## Decisions

### Decision 1: Job-Scoped `compare` Failure Tracking Issue Upsert via GitHub REST API (`.github/workflows/bbstack-sitl-drift.yml`)

- **Option 1A (Job-scoped `issues: write` on `compare` only, marker-matched single open issue upsert via `curl` + `jq` against REST Issues API — Recommended):**
  - Keep top-level `permissions: contents: read` so `qualify` (which compiles and runs cross-repository code) holds zero write permissions; add `permissions: { contents: read, issues: write }` strictly on `compare`.
  - Export `note` alongside `classification` from `compare-drift` before `exit "$exit_code"`, and add `id: report-failure` (`if: ${{ failure() }}`) using `GH_TOKEN: ${{ github.token }}` with `curl -fsSL` + `jq` against `${GITHUB_API_URL}/repos/${GITHUB_REPOSITORY}/issues` (paginating `state=open&per_page=100` to avoid GitHub Search indexing lag and excluding `pull_request` entries) to locate the lowest-numbered open issue whose body contains `<!-- bbops-sitl-drift-tracker -->`.
  - Update that open issue's title and body via `PATCH` when present, or create one `bug`-labeled issue via `POST` when absent (recording classification, per-leg stage/result/SHA table, `UpstreamBBStackCommit`, `bbops` ref/SHA, and workflow run URL), tested in `TestBBStackSITLDriftWorkflowContract` against `httptest.NewServer`. Keep closure manual so a passing branch dispatch or transient recovery never hides an unreviewed failure.
  - *Cost & Blast Radius:* ~65 lines in `.github/workflows/bbstack-sitl-drift.yml` (1 gate file) + `httptest` cases in `internal/sitldrift/qualify_test.go`; `0` new dependencies; `0` write permissions in `qualify`. *Forecloses:* Silent scheduled/secret failures, duplicate daily issues, search-index lag races, and `issues: write` exposure during cross-repo builds.
- **Option 1B (Third-party marketplace issue Action, workflow-wide `issues: write`, or Search API query with auto-close on pass):** Adds third-party Action supply-chain surface, exposes `issues: write` to `qualify`, risks duplicate issues under Search lag, and lets manual dispatches auto-close untriaged `main` failures.
  - *Cost & Blast Radius:* External Action pin maintenance and wider token scope. *Forecloses:* Offline shell execution in `go test` and read-only `qualify` isolation.
- **Adopter Seam:** Operators with `BBSTACK_READ_TOKEN` configured see zero issues while `compare` passes (`no-drift`), and receive at most one open `bug`-labeled tracking issue updated in place whenever `compare` fails until triaged and closed.

### Decision 2: Dynamic `UpstreamBBStackCommit` Pin Verification in `scripts/demo-sitl.sh` & Explicit Required-CI vs Scheduled-Live Spec Split

- **Option 2A (Dynamic `UpstreamBBStackCommit` extraction + non-fatal `HEAD` warning in `scripts/demo-sitl.sh`, mission log fields in `TestLiveBBStackSITLContractQualification`, and explicit `host-runtime` spec split — Recommended):**
  - Resolve `REPO_ROOT` from `$0` in `scripts/demo-sitl.sh` and extract `UpstreamBBStackCommit` dynamically from `internal/mocksitl/swarm.go` (matching `.github/workflows/bbstack-sitl-drift.yml:87`, failing closed if extraction fails). Print that current pin in missing-`BBSTACK_DIR` errors, and whenever `BBSTACK_DIR` is used compare `git -C "$BBSTACK_DIR" rev-parse --verify HEAD` against `UpstreamBBStackCommit`, emitting a stderr warning naming both commits on mismatch (or unresolvable `HEAD`) before continuing.
  - Log `rover_mission=%v boat_mission=%v` in `TestLiveBBStackSITLContractQualification` (`qualify_test.go:1987`), test `scripts/demo-sitl.sh` pin/mismatch branches in `qualify_test.go`, and update `openspec/specs/host-runtime/spec.md` (and `docs/BBSTACK_SITL.md`) to separate required `CI` (`task verify` passive `mocksitl` peer + workflow/script contract checks; live subprocess test skipped) from scheduled/dispatched live `bbnav sitl` (`BBOPS_REQUIRE_LIVE_SITL=1`).
  - *Cost & Blast Radius:* ~25 lines in `scripts/demo-sitl.sh`, 2 log fields + subprocess tests in `qualify_test.go`, and spec/doc updates; `0` production binary changes. *Forecloses:* Stale hardcoded pin text, silent unpinned local builds, and overstating live `bbnav sitl` runs in required PR CI.
- **Option 2B (Hardcode `c3227154...` in `scripts/demo-sitl.sh` or exit `1` on `BBSTACK_DIR` `HEAD` mismatch):** Drifts again on the next pin bump and blocks intentional local testing against candidate `bbstack` branches.
  - *Cost & Blast Radius:* Manual pin sync and broken local branch testing. *Forecloses:* Automatic pin parity and warning-only candidate builds.
- **Adopter Seam:** `task demo:sitl` automatically reports the active `UpstreamBBStackCommit` and warns on stderr when `BBSTACK_DIR` is on another revision without blocking candidate builds.

## Risks / Trade-offs

- **Persistent daily failure updates:** Updating the single open tracking issue in place (`PATCH`) keeps current failure evidence visible with zero daily duplicate issues or comment spam.
- **Owner secret prerequisite:** Live `workflow_dispatch` verification requires the owner to set `BBSTACK_READ_TOKEN` (`Contents: Read-only` on `boxbotix/bbstack`) in `boxbotix/bbops` Actions secrets.

## Migration Plan

1. Obtain owner proposal approval (`Approved-by:`) and owner provisioning of `BBSTACK_READ_TOKEN`.
2. Implement `scripts/demo-sitl.sh`, `.github/workflows/bbstack-sitl-drift.yml`, `internal/sitldrift/qualify_test.go`, and `docs/BBSTACK_SITL.md`; pass `task verify` and `ateam doctor --check`; dispatch `.github/workflows/bbstack-sitl-drift.yml` to record one green run covering the mission stages at `UpstreamBBStackCommit` and link it on `#172` and the PR; then complete cross-provider review, OpenSpec archive, and direct owner `gate-change-approved: <sha>` `--match-head-commit` merge.

## Open Questions

None — both decisions carry recommended options covered by proposal approval (paired with owner prerequisite `BBSTACK_READ_TOKEN`).
