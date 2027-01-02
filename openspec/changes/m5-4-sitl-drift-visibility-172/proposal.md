# Make live bbstack SITL drift failures visible and align local pin and spec guarantees

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When the scheduled or manually triggered live simulator drift workflow runs against the now-public upstream simulator repository, remove the obsolete cross-repository secret check and custom token plumbing so public checkouts work out of the box with no stored repository secret, keep the workflow on periodic schedule and manual dispatch so pull-request checks remain fast and self-contained, grant issue-writing permission solely to the cross-leg comparison job while keeping the build and test jobs read-only, and use the platform issue endpoint to open or update one single open tracking issue carrying the failure classification, per-leg stage summary, revisions, and workflow run link without auto-closing it on later passing runs, rather than retaining unused secret checks, moving cross-repository Rust builds into every pull request, or adding third-party marketplace actions.
- When a developer launches the local live simulator helper script or reads the host runtime specification, extract the pinned upstream simulator commit dynamically from the repository source of truth so missing-checkout diagnostics always name the active pin and mismatched local checkouts emit a non-fatal warning naming both revisions before building, record mission qualification results explicitly in the live qualification test log, and distinguish always-on pull-request passive-peer verification from scheduled and manually dispatched live simulator qualification in the specification, rather than hardcoding commit hashes or hard-failing local experimental checkouts.

Track: design (modifies gate file `.github/workflows/bbstack-sitl-drift.yml` under `.github/workflows/` and updates `openspec/specs/host-runtime/spec.md`).
Issue: #172
Author: gemini (gemini-4-carbon, medium)
Approved-by: cglusky (2027-01-01) sha256:e46c8556575f

## Why

Both scheduled runs of `bbstack SITL Contract Drift` (`52767662556` and `52981754838`) failed at `Verify BBSTACK_READ_TOKEN secret is configured` without opening any tracking issue, and `boxbotix/bbstack` is now a public repository, making `BBSTACK_READ_TOKEN` dead mechanism. Consequently, the 17-message `0xB1` 2D mission lifecycle still has no linked green GitHub Actions run against live `bbnav sitl`, `openspec/specs/host-runtime/spec.md` blurs always-on required-CI passive-fixture checks with scheduled live `bbnav sitl` runs (where `TestLiveBBStackSITLContractQualification` skips in PR CI), and `scripts/demo-sitl.sh` still prints the stale `327a2f15` pin without warning when `BBSTACK_DIR`'s `HEAD` differs from `mocksitl.UpstreamBBStackCommit`.

## What changes

- Update `.github/workflows/bbstack-sitl-drift.yml` (gate file) to remove the obsolete `BBSTACK_READ_TOKEN` preflight step, custom checkout token, and `preflight-secret` stage plumbing (checking out public `boxbotix/bbstack` directly with `persist-credentials: false`), grant `permissions: { contents: read, issues: write }` strictly to `compare` (leaving `qualify` strictly `contents: read`) so any failed `compare` run (`classification != no-drift`) opens or updates one deduplicated `bug`-labeled tracking issue via the GitHub REST Issues API (`curl` + `jq`, zero third-party Actions), verify offline in `internal/sitldrift/qualify_test.go`, and record one green `workflow_dispatch` run covering the 2-waypoint `Rover`/`SurfaceBoat` mission stages at `mocksitl.UpstreamBBStackCommit` linked on `#172`.
- Update `scripts/demo-sitl.sh` to extract `UpstreamBBStackCommit` dynamically from `internal/mocksitl/swarm.go`, name the current pin in missing-`BBSTACK_DIR` errors, and warn on stderr when `BBSTACK_DIR`'s `HEAD` mismatches or cannot be resolved, tested in `internal/sitldrift/qualify_test.go`; log mission qualification flags in `TestLiveBBStackSITLContractQualification`; and align `openspec/specs/host-runtime/spec.md` and `docs/BBSTACK_SITL.md` with public secret-free `boxbotix/bbstack` checkout and required-CI versus scheduled/dispatched live behavior.

## Capabilities and impact

Modifies `openspec/specs/host-runtime/spec.md`, gate file `.github/workflows/bbstack-sitl-drift.yml`, `scripts/demo-sitl.sh`, `internal/sitldrift/qualify_test.go`, and `docs/BBSTACK_SITL.md`; removes the `BBSTACK_READ_TOKEN` secret requirement, adds zero Go, npm, or GitHub Actions dependencies, and leaves `CI` (`Required`), `Merge check`, and `Taskfile.yml` unchanged.
