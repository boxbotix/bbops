# Design: Public `bbstack` SITL Drift Checkout, Failure Tracking, Pin Check & Spec Alignment (`#172`)

Author: provider `agy` (`gemini`), model `gemini-4-carbon`, effort `medium`.

## Context

- **Obsolete `BBSTACK_READ_TOKEN` guard & silent `compare` failures (`.github/workflows/bbstack-sitl-drift.yml:5-19,22-31,58-76,102-111,140-264,266-354`):** `boxbotix/bbstack` is now public (`visibility: PUBLIC`, `isPrivate: false`), making `Verify BBSTACK_READ_TOKEN secret is configured` (`58-76`, where scheduled runs `52767662556` and `52981754838` failed), `token: ${{ secrets.BBSTACK_READ_TOKEN }}` (`109`), and `preflight-secret` stage plumbing (`152,173,290,299`) obsolete. Meanwhile `compare` (`266-354`) exits `1` on non-`no-drift` classifications without opening or updating any tracking issue.
- **Qualification runner & workflow contract tests (`internal/sitldrift/qualify.go:96-111,1071-1122,1753-1975,1977-2189`, `internal/sitldrift/qualify_test.go:1541-1915,1967-1999`):** Stage 6 of `Qualify` already runs the 2-waypoint `0xB1` mission lifecycle on `Rover (#2)` and `SurfaceBoat (#3)` (`Report.RoverMissionQualified`, `Report.SurfaceBoatMissionQualified`). `TestBBStackSITLDriftWorkflowContract` still requires `BBSTACK_READ_TOKEN` snippets (`1561-1564`) and tests extracted `leg-summary` and `compare-drift` shell steps, while `TestLiveBBStackSITLContractQualification` (`1967-1999`) skips during `task verify` / PR `CI` when `BBNAV_BIN`/`BBOPS_BIN`/`BRIDGE_BIN` and `BBOPS_REQUIRE_LIVE_SITL` are unset and omits mission flags from `t.Logf` (`1987-1998`).
- **Stale pin & unchecked `HEAD` in `scripts/demo-sitl.sh` (`scripts/demo-sitl.sh:4-12`, `internal/mocksitl/swarm.go:29`):** `mocksitl.UpstreamBBStackCommit` pins `c3227154686a562c3871e92086ff9cd938d947a9`, whereas `scripts/demo-sitl.sh:6` hardcodes `327a2f1549f6e274d1e0d1c8db49c453cfb7ab5b` in its missing-`BBSTACK_DIR` error and builds whatever `BBSTACK_DIR` has checked out without comparing `HEAD` against `UpstreamBBStackCommit`.
- **Spec & runbook wording versus required PR `CI` (`openspec/specs/host-runtime/spec.md:195-217`, `docs/BBSTACK_SITL.md:37,76-82`, `.github/workflows/ci.yml:12-179`):** Both still describe `BBSTACK_READ_TOKEN` authentication, and `host-runtime` Scenario 3 (`213-217`) states mission qualification across both the passive fixture and live `bbnav sitl` without separating required PR/`main` `CI` (`task verify` passive `mocksitl` peer; live subprocess test skipped) from the non-required scheduled/dispatched live `bbnav sitl` workflow (`BBOPS_REQUIRE_LIVE_SITL=1`).

## Goals / Non-Goals

- **Goals:** Remove obsolete `BBSTACK_READ_TOKEN` preflight/token plumbing so `.github/workflows/bbstack-sitl-drift.yml` checks out public `boxbotix/bbstack` directly with zero custom secrets; record one green run of the drift workflow covering the 2-waypoint mission stages at pinned `mocksitl.UpstreamBBStackCommit` linked on `#172`; make any failed `compare` job open or update one open tracking issue; make `scripts/demo-sitl.sh` extract `UpstreamBBStackCommit` dynamically, warn on `BBSTACK_DIR` `HEAD` mismatch, and name the current pin; align `openspec/specs/host-runtime/spec.md` and `docs/BBSTACK_SITL.md` with required-CI versus scheduled/dispatched live coverage.
- **Non-Goals:** Widening live `bbnav sitl` mission coverage beyond today's 2-waypoint happy path (error ACKs, turns, cross-current during missions), gating PR merges on cross-repo Cargo builds, auto-closing tracking issues on green runs, or adding Go/npm/Action dependencies.

## Decisions

### Decision 1: Secret-Free Public `boxbotix/bbstack` Checkout on `schedule` + `workflow_dispatch` and Job-Scoped `compare` Failure Tracking Issue Upsert (`.github/workflows/bbstack-sitl-drift.yml`)

- **Option 1A (Delete `BBSTACK_READ_TOKEN` preflight/token override for public `boxbotix/bbstack`, keep non-PR `schedule` + `workflow_dispatch` triggers, and upsert one open tracking issue via `compare`-scoped `issues: write` REST call — Recommended):**
  - Delete `id: preflight` (`58-76`), `token: ${{ secrets.BBSTACK_READ_TOKEN }}` (`109`), and `preflight-secret` stage tracking (`152,173,290,299`), checking out public `boxbotix/bbstack` directly via `actions/checkout` (`persist-credentials: false`, default automatic `${{ github.token }}`) across `fail-fast: false` `[pinned, main]`. Keep triggers strictly `schedule` and `workflow_dispatch` so PR `CI` stays fast, hermetic, and decoupled from cross-repo Cargo compile times and upstream `bbstack` `main` drift.
  - Keep workflow-level `permissions: contents: read` so `qualify` holds zero write permissions; add `permissions: { contents: read, issues: write }` strictly on `compare`, export `note` alongside `classification` from `compare-drift` before `exit "$exit_code"`, and add `id: report-failure` (`if: ${{ failure() }}`) using `GH_TOKEN: ${{ github.token }}` with `curl -fsSL` + `jq` against `${GITHUB_API_URL}/repos/${GITHUB_REPOSITORY}/issues` (paginating `state=open&per_page=100` to avoid GitHub Search indexing lag and excluding `pull_request` items) to `PATCH` the lowest-numbered open `<!-- bbops-sitl-drift-tracker -->` issue or `POST` one `bug`-labeled issue, leaving closure manual and testing all branches in `TestBBStackSITLDriftWorkflowContract` via `httptest.NewServer`.
  - *Cost & Blast Radius:* Net ~45 lines in `.github/workflows/bbstack-sitl-drift.yml` (1 gate file) + `httptest` cases in `internal/sitldrift/qualify_test.go`; `0` secrets or new dependencies; `0` write permissions in `qualify`. *Forecloses:* Missing/expired `BBSTACK_READ_TOKEN` failures, silent scheduled failures, duplicate daily issues, search-index lag races, and `issues: write` exposure during builds.
- **Option 1B (Retain `BBSTACK_READ_TOKEN` or move cross-repo `cargo build -p bbnav` into required PR `CI`):** Retains dead secret/rotation failure modes for a public repository or couples every `bbops` PR merge to external repository/crates.io availability and multi-minute Rust builds.
  - *Cost & Blast Radius:* Unneeded secret management or multi-minute PR CI slowdown and external flake coupling. *Forecloses:* Zero-secret operations or hermetic PR merges.
- **Option 1C (Third-party marketplace issue Action, workflow-wide `issues: write`, or Search API query with auto-close on pass):** Adds third-party Action supply-chain surface, exposes `issues: write` to `qualify`, risks duplicate issues under Search lag, and lets manual branch dispatches auto-close untriaged `main` failures.
  - *Cost & Blast Radius:* External Action maintenance and wider token scope. *Forecloses:* Offline shell execution in `go test` and read-only `qualify` isolation.
- **Adopter Seam:** Zero custom repository secrets are needed; `schedule` and `workflow_dispatch` runs check out public `boxbotix/bbstack` automatically, touch no issues on `no-drift`, and update at most one open `bug`-labeled tracking issue whenever `compare` fails until closed by triage.

### Decision 2: Dynamic `UpstreamBBStackCommit` Pin Verification in `scripts/demo-sitl.sh` & Explicit Required-CI vs Scheduled-Live Spec Split

- **Option 2A (Dynamic `UpstreamBBStackCommit` extraction + non-fatal `HEAD` warning in `scripts/demo-sitl.sh`, mission log fields in `TestLiveBBStackSITLContractQualification`, and explicit `host-runtime` spec split — Recommended):**
  - Resolve `REPO_ROOT` from `$0` in `scripts/demo-sitl.sh` and extract `UpstreamBBStackCommit` dynamically from `internal/mocksitl/swarm.go` (matching `.github/workflows/bbstack-sitl-drift.yml:87`, failing closed if extraction fails). Print that current pin in missing-`BBSTACK_DIR` errors, and whenever `BBSTACK_DIR` is used compare `git -C "$BBSTACK_DIR" rev-parse --verify HEAD` against `UpstreamBBStackCommit`, emitting a stderr warning naming both commits on mismatch (or unresolvable `HEAD`) before continuing.
  - Log `rover_mission=%v boat_mission=%v` in `TestLiveBBStackSITLContractQualification` (`qualify_test.go:1987`), test `scripts/demo-sitl.sh` pin/mismatch branches in `qualify_test.go`, and update `openspec/specs/host-runtime/spec.md` and `docs/BBSTACK_SITL.md` to drop `BBSTACK_READ_TOKEN` and separate required `CI` (`task verify` passive `mocksitl` peer + workflow/script contract checks; live subprocess test skipped) from scheduled/dispatched live `bbnav sitl` (`BBOPS_REQUIRE_LIVE_SITL=1`).
  - *Cost & Blast Radius:* ~25 lines in `scripts/demo-sitl.sh`, 2 log fields + subprocess tests in `qualify_test.go`, and spec/doc updates; `0` production binary changes. *Forecloses:* Stale hardcoded pin text, silent unpinned local builds, and overstating live `bbnav sitl` runs in required PR CI.
- **Option 2B (Hardcode `c3227154...` in `scripts/demo-sitl.sh` or exit `1` on `BBSTACK_DIR` `HEAD` mismatch):** Drifts again on the next pin bump and blocks intentional local testing against candidate `bbstack` branches.
  - *Cost & Blast Radius:* Manual pin sync and broken local branch testing. *Forecloses:* Automatic pin parity and warning-only candidate builds.
- **Adopter Seam:** `task demo:sitl` automatically reports the active `UpstreamBBStackCommit` and warns on stderr when `BBSTACK_DIR` is on another revision without blocking candidate builds.

## Risks / Trade-offs

- **Persistent daily failure updates:** Updating the single open tracking issue in place (`PATCH`) keeps current failure evidence visible with zero daily duplicate issues or comment spam.
- **Uncached Rust compile time (~2–3 min per leg):** Running `[pinned, main]` in parallel (`fail-fast: false`) keeps scheduled/manual wall-clock under ~5 minutes without touching PR CI budgets.

## Migration Plan

1. Obtain owner proposal approval (`Approved-by:`) on the updated public-`bbstack` digest (zero repository secret setup needed).
2. Implement `scripts/demo-sitl.sh`, `.github/workflows/bbstack-sitl-drift.yml`, `internal/sitldrift/qualify_test.go`, and `docs/BBSTACK_SITL.md`; pass `task verify` and `ateam doctor --check`; dispatch `.github/workflows/bbstack-sitl-drift.yml` on the branch to record one green run covering the mission stages at `UpstreamBBStackCommit` and link it on `#172` and PR `#187`; then complete cross-provider review, OpenSpec archive, and direct owner `gate-change-approved: <sha>` `--match-head-commit` merge.

## Open Questions

None — both decisions carry recommended options covered by proposal approval, and public `boxbotix/bbstack` eliminates the `BBSTACK_READ_TOKEN` prerequisite.
