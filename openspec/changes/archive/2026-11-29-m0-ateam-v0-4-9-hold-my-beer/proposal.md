# Proposal: Pin ateam v0.4.9, adopt GitHub merge-gate workflows, and enable hold-my-beer mode

Track: `design` (modifies gate files `.agents/review-policy.json` and `.github/workflows/{ci,merge-check}.yml`, and adds capability `review-workflow`)
Addresses: #61
Author: `gemini` (`gemini-4-carbon`, `default`)
Approved-by: coby (2026-11-29) sha256:d707ee81a363

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- **When a pull request opens, updates, or awaits review on GitHub:** GitHub Actions runs `CI / Required` (`task verify`) and `Merge check` (`ateam review gate` built from the base commit, kept pending until `reviewed-by:` lands), enforced by the active `main` ruleset (`Required` + `Merge check`, strict up-to-date, squash-only) with zero custom wrapper shell scripts.
- **When a coordinated milestone pauses at a routine question, proposal, third review rejection, or resolved blocker:** instead of stopping for your reply on every item, the coordinator asks a separate high-effort model from a different provider to rule from the written evidence and comment on the issue or pull request; inconclusive questions, gate-file changes, and releases still stop directly for you.
- **When local verification or pull request checks validate agent contracts and workflow rules:** every check uses `ateam v0.4.9`, the two `v0.4.9` Ponytail existence/defensive-code lines in `AGENTS.md`, archive-after-approval Close sequencing, and `.agents/protocol.md` § 4 *Gate files* owner-comment confirmation rather than a separate `gate-files.yml` workflow.

## Why

`bbops` `main` (`3badfd9`) pins `ateam v0.4.6` while the workstation binary runs `v0.4.9` (`39a5302`), had no `.github/workflows` or `main` ruleset (`ateam review gate` previously failed with `rules found: []`), and omitted `v0.4.9`'s two Ponytail existence/defensive-code lines in `AGENTS.md`. Syncing to `v0.4.9`, adopting `boxbotix/bbstack`'s clean two-workflow enforcement (`CI` + `Merge check`), and setting `"hold_my_beer": true` puts `ateam` in charge of enforcement without bespoke harness scripts.

## What Changes

- Bump `.agents/ateam.json` to `"v0.4.9"` and set `"hold_my_beer": true` in `.agents/review-policy.json`.
- Add `.github/workflows/ci.yml` (`CI / Required`) and `.github/workflows/merge-check.yml` (`Merge check`), plus `task merge:check` in `Taskfile.yml`, paired with the active `main` ruleset (`Required` + `Merge check`).
- Refresh `v0.4.7`–`v0.4.9` contracts/skills/`openspec/config.yaml`, add the two `v0.4.9` Ponytail lines in `AGENTS.md`, and document the `bbops` GitHub-only + § 4 *Gate files* adaptation in `.agents/protocol.md` and `.agents/contracts/developer.md`.
- Add the `review-workflow` capability specification mirroring `boxbotix/bbstack`.

Out of scope: `.github/workflows/gate-files.yml`, `scripts/gate-files.sh`, custom wrapper scripts, Gitea workflows, and M3 `Order:` sequencing.

## Capabilities

### New Capabilities
- `review-workflow`: defines pending `Merge check` evaluation via the base-pinned `ateam` awaiting probe and `hold_my_beer` judge delegation preserving owner-only gate approvals.

## Impact

- `.agents/ateam.json`, `.agents/review-policy.json`, `.github/workflows/{ci,merge-check}.yml`, `Taskfile.yml`, `.agents/contracts/{coordinator,developer,judge,reviewer}.md`, `.agents/skills/{coordinate,design}/SKILL.md`, `.agents/protocol.md`, `AGENTS.md`, `.agents/rules-index.md`, `openspec/config.yaml`, `THIRD_PARTY_NOTICES`, `openspec/specs/review-workflow/spec.md`.
