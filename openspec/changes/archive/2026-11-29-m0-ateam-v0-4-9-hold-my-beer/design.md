## Context

- `boxbotix/bbops` `main` (`3badfd9`) pins `ateam v0.4.6` in `.agents/ateam.json:1` and had neither `.github/workflows/` nor an active branch ruleset on `main`.
- Workstation `ateam` is `v0.4.9` (`39a53023c01dd300c69bf5f29e64a8983d9d0b8f`), which enforces `v0.4.9` contract parity in `ateam doctor --check`, adds `"hold_my_beer"` judge delegation (`Judged-by:` in `ateam state spec-check`), and evaluates PR review records and active rulesets via `ateam review gate`.
- Sibling repository `boxbotix/bbstack` (`#119`, `#122`) runs the same `ateam v0.4.9` + `"hold_my_beer": true` posture with two workflows (`.github/workflows/ci.yml`, `.github/workflows/merge-check.yml`), an active `main` ruleset (`Required` + `Merge check`), `Taskfile.yml` `merge:check`, and `.agents/protocol.md` § 4 *Gate files* — with zero bespoke wrapper scripts.
- Active `main` ruleset `28336575` (`Required` + `Merge check`, `strict_required_status_checks_policy: true`, squash-only) and `allow_auto_merge: true` are now configured on `boxbotix/bbops`.

## Goals / Non-Goals

**Goals:**
- Sync `.agents/` contracts, skills, `openspec/config.yaml`, and `AGENTS.md` Ponytail lines to `ateam v0.4.9` (`ateam doctor --check` passes with zero violations).
- Enforce `CI / Required` (`task verify`) and base-pinned `Merge check` (`ateam review gate`) via `.github/workflows/{ci,merge-check}.yml` and `Taskfile.yml` `merge:check`.
- Enable `"hold_my_beer": true` in `.agents/review-policy.json` while keeping gate-file approvals (`gate-change-approved: <head sha>`) and releases strictly owner-only.

**Non-Goals:**
- Adding `.github/workflows/gate-files.yml`, `scripts/gate-files.sh`, `scripts/close-check.sh`, or any custom bash harness wrappers.
- Supporting Gitea workflows (`bbops`'s canonical forge is GitHub; upstream Gitea prose in shared templates stays dormant).

## Decisions

### Decision 1: Enforce `Required` and `Merge check` directly through `ateam` and GitHub workflows (no wrapper scripts)

- **Option A (Recommended): Mirror `boxbotix/bbstack` (`#119` + `#122`) — `.github/workflows/ci.yml` (`task verify`), `.github/workflows/merge-check.yml` (`ateam review gate --awaiting` + `ateam review gate` checked out at `pull_request.base.sha`), `Taskfile.yml` `merge:check`, and `.agents/protocol.md` § 4 *Gate files*.**
  - *Cost:* Two concise workflow files plus a 4-line `Taskfile.yml` target and protocol/developer adaptation notes.
  - *Blast radius:* GitHub Actions PR/push checks and harness documentation only; zero Go host or UI runtime code touched.
  - *Forecloses:* Automated GitHub check failure on unlabelled gate-file diffs until `C360Studio/ateam#402` lands (mitigated by cross-provider review + owner live-head confirmation).
- **Option B: Maintain custom `scripts/gate-files.sh` / `scripts/close-check.sh` shell scripts and `.github/workflows/gate-files.yml`.**
  - *Cost:* ~1,700+ lines of custom shell + Go test harness duplicating `ateam` logic.
  - *Blast radius:* High maintenance and review churn outside `bbops`'s GCS/COP product scope.
  - *Forecloses:* Clean upstream `ateam` alignment.

### Decision 2: Enable `"hold_my_beer": true` with owner-only gate-file confirmation

- **Option A (Recommended): Set `"hold_my_beer": true` in `.agents/review-policy.json:62` and scope `.agents/contracts/developer.md` + `.agents/protocol.md` § 4 *Gate files* to the Git-pathspec check and owner `gate-change-approved: <head sha>` comment.**
  - *Cost:* Single policy boolean plus explicit adaptation paragraphs in `.agents/protocol.md` and `.agents/contracts/developer.md`.
  - *Blast radius:* Affects `/coordinate` runs and `ateam state spec-check` (`Judged-by:` accepted on non-gate proposals); direct developer sessions and gate-file PRs still require the owner.
  - *Forecloses:* Requiring owner prompts on routine non-gate M3 coordination items while `"hold_my_beer": true` remains set.
- **Option B: Leave `"hold_my_beer": false` and gate every M3 coordination question on the owner.**
  - *Cost:* Manual owner intervention on every M3 `Order:`, proposal, and blocker check.
  - *Blast radius:* Contradicts the owner's M3 autonomous coordination goal.
  - *Forecloses:* Unattended judge delegation.

### Decision 3: Reconcile `v0.4.9` templates surgically while restoring `v0.4.9` Ponytail lines in `AGENTS.md`

- **Option A (Recommended): Refresh unadapted contracts/skills/`openspec/config.yaml` verbatim from `ateam v0.4.9` and merge the two `v0.4.9` Ponytail lines + Close/merge-check rows into `AGENTS.md` and `.agents/rules-index.md` without overwriting `PROVENANCE.md` clean-room rules.**
  - *Cost:* Surgical edits to `AGENTS.md`, `.agents/rules-index.md`, `.agents/protocol.md`, and `.agents/contracts/developer.md`.
  - *Blast radius:* Documentation and `ateam doctor --check` parity only.
  - *Forecloses:* Blind `ateam init --force` overwrites of `bbops` clean-room and E2E gates.
- **Option B: Run `ateam init --force` across root files and re-apply `bbops` rules afterward.**
  - *Cost:* Overwrites `AGENTS.md` and `Taskfile.yml`, risking regressions in `PROVENANCE.md` or Playwright E2E gates.
  - *Blast radius:* Every repository-level verification target.
  - *Forecloses:* Minimal auditable diff.

**Adopter seam:** Developers on GitHub mark PRs ready with `openspec/changes/<id>/` still active (final archive task open, `Hold: OPEN-Q` cleared), wait for `CI / Required` and cross-provider `Verdict: APPROVE` (`Merge check`), archive to `openspec/changes/archive/<date>-<id>/` in one docs-only commit, and — when § 4 *Gate files* prints paths — stop for the owner's live-head `gate-change-approved: <sha>` confirmation before arming `gh pr merge --squash --auto`.

## Risks / Trade-offs

- **`pull_request` workflow self-evaluation on `.github/workflows/merge-check.yml`:** Documented in the workflow header (`C360Studio/ateam#402`); any diff touching `.github/workflows/` is a gate-file change requiring cross-provider review and owner live-head approval.
- **Playwright Chromium cold-install time in `ci.yml`:** Adds ~1–2 minutes on Ubuntu runners so `task test:e2e` runs identically in CI and locally under a 20-minute timeout.
- **Base-pinned `ateam` during PR `#62`:** `merge-check.yml` checks out `pull_request.base.sha` (`3badfd9`, `ateam v0.4.6`), verified compatible with both `ateam review gate --awaiting` and `ATEAM_REQUIRED_CHECKS="Required,Merge check"`.

## Migration Plan

1. Obtain owner `Approved-by:` digest on `proposal.md` + `design.md` (`ateam state spec-queue`) and clear `Hold: OPEN-Q` in `tasks.md`.
2. Verify `task verify` locally and `CI / Required` on PR `#62`, post owner-authorized `review-rounds-continue: 3`, and obtain cross-provider `Verdict: APPROVE` (`Merge check` green).
3. Archive `openspec/changes/m0-ateam-v0-4-9-hold-my-beer/` (promoting `openspec/specs/review-workflow/spec.md`) in one docs-only commit, record owner `gate-change-approved: <head sha>` on the final head SHA, and squash-merge.
4. Rollback: revert the squash commit on `main` (and disable/adjust ruleset `28336575` if needed).

## Open Questions

- **Q1 (Owner approval of `design`-track proposal + gate-file scope):** Approve Decision 1 Option A, Decision 2 Option A, and Decision 3 Option A for `m0-ateam-v0-4-9-hold-my-beer`? **Recommended:** Approve Option A on all three decisions via `Approved-by:` at the `ateam state spec-queue` digest, then confirm live-head `gate-change-approved: <sha>` after cross-provider `Verdict: APPROVE`.
