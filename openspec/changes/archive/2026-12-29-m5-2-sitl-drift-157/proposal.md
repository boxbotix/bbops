# Add scheduled non-required live bbstack SITL contract-drift workflow and closed-loop qualification

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When the scheduled or manually triggered live simulator drift workflow runs, restrict its triggers strictly to periodic schedule and manual dispatch so it never executes on pull requests or default-branch pushes and never blocks merges, fail fast with a plain setup notice that reveals no secret values whenever the scoped read-only cross-repository token is absent, purge checkout credentials from disk before compiling or running tests, and run the pinned upstream simulator revision and the upstream main branch in separate non-canceling parallel legs with step summaries so baseline regressions are immediately separated from upstream changes, rather than soft-skipping missing secrets or running both revisions serially in one job.
- When automated headless closed-loop simulator qualification executes, launch the compiled station host, discovery bridge, and live simulator processes on ephemeral loopback ports from a dedicated qualification package unlinked from production binaries, verify cold-start three-domain telemetry admission, simulator arming and fault directives, velocity teleop with deadman clamping, and flight-mode transitions using physics-tolerant kinematics and graph assertions, fail closed whenever live simulator execution is required, and validate the qualification runner and workflow contract during normal local verification against a single-socket passive-discovery test peer with mutation checks, rather than relying on shell scripts without streaming graph checks or leaving qualification assertions skipped in standard test runs.

Track: design (adds a Requirement to `openspec/specs/host-runtime/spec.md` and creates `.github/workflows/bbstack-sitl-drift.yml` under the `.github/workflows/` gate path).
Issue: #157
Author: gemini (gemini-4-carbon, medium)
Approved-by: cglusky (2026-12-29) sha256:1cc792fb55df

## Why

Live `boxbotix/bbstack` (`bbnav sitl`) interoperability (`task demo:sitl` / `scripts/demo-sitl.sh` / `docs/BBSTACK_SITL.md`) is currently manual-only. Nothing in continuous integration builds and qualifies `bbops` and `cmd/bbops-mock-sitl -bridge-sitl` against real `bbnav sitl` firmware, leaving wire or behavioral drift against `mocksitl.UpstreamBBStackCommit` or newer `boxbotix/bbstack` `main` commits undetected. Because `boxbotix/bbops` is public and `boxbotix/bbstack` is private, cross-repository qualification must never run on `pull_request` triggers and must instead run as a non-required `schedule` + `workflow_dispatch` workflow authenticated via a scoped read-only secret (`BBSTACK_READ_TOKEN`).

## What changes

- Add `.github/workflows/bbstack-sitl-drift.yml` (gate file, `permissions: contents: read`, triggered strictly on `schedule` and `workflow_dispatch`, never `pull_request` or `push`), validating `BBSTACK_READ_TOKEN` presence before checkout with a non-secret-leaking diagnostic, checking out `boxbotix/bbstack` (`persist-credentials: false`) across a `fail-fast: false` `[pinned, main]` matrix (`pinned` resolved from `internal/mocksitl.UpstreamBBStackCommit`), building `bbnav`, `./bin/bbops`, and `./bin/bbops-mock-sitl`, executing headless closed-loop qualification, and publishing a per-leg `$GITHUB_STEP_SUMMARY` drift report.
- Add `internal/sitldrift` (`qualify.go` + `qualify_test.go`, unimported by `cmd/bbops` and `cmd/bbops-mock-sitl`) driving the compiled `bbnav sitl`, `bbops-mock-sitl -bridge-sitl`, and `bbops` binaries over ephemeral loopback ports across 3-domain (`Quadcopter`, `Rover`, `SurfaceBoat`) `0xB1` telemetry/SKG admission, positional `MAV_CMD_USER_1 (31010)` arming/disarming and fault/current directives, `#84` velocity teleop + deadman clamp, and `#76` `DO_SET_MODE` / `NAV_LOITER_UNLIM` transitions, backed by always-on `task verify` unit/passive-peer tests, workflow invariant checks, `ateam mutate` `detection`, and `docs/BBSTACK_SITL.md` runbook updates.

## Capabilities and impact

Modifies `openspec/specs/host-runtime/spec.md`, creates gate file `.github/workflows/bbstack-sitl-drift.yml`, adds `internal/sitldrift`, updates `docs/BBSTACK_SITL.md`, and adds zero Go or npm dependencies while leaving `CI` (`Required`), `Merge check`, and `Taskfile.yml` unchanged.
