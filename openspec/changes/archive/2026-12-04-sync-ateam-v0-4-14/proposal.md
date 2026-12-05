# Sync the agent harness with ateam v0.4.14

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When the workstation and CI move to the new release, bring every changed harness document along with it and keep this repository's clean-room, GitHub-only and effort-floor adaptations.
- When a pull request edits the task runner file, it waits for your direct approval of its final head, the same as a workflow or host manifest edit, because that file decides which checks the required CI job runs.
- When a pull request edits only agent instructions, skills or the shared protocol, it now needs an independent review record before it can merge, instead of merging as a documentation change.

Track: design (touches gate files `.agents/hosts/enjoy.toml` and `.github/workflows/merge-check.yml`, and updates `openspec/specs/review-workflow/spec.md`).
Issue: #73
Author: claude (opus, high)
Approved-by: coby (2026-12-04) sha256:63e32a33d5d2

## Why

The workstation runs ateam v0.4.14 while `.agents/ateam.json` pins v0.4.13. `ateam doctor --check` reports three violations (version pin, running and hook binary mismatch, drifted developer contract) and warns that the Enjoy host manifest lacks the v0.4.14 reviewer instruction to read the review skill and reviewer contract from the default branch.

## What changes

Sync the pin, the coordinator, developer and judge contracts, the Enjoy host manifest, the merge-check workflow trigger, the shared protocol, both rule tables and the review-workflow spec against C360Studio/ateam at `4816b3ad5ac97c32ca1bf6f5f4c265d41587952e`. Add `Taskfile.yml` to the bbops gate-file list and pathspec check. Widen the code-PR file list to agent instruction files, the protocol, the rules mirror and all skills. Update provenance headers on modified files and `THIRD_PARTY_NOTICES`.

## Capabilities and impact

The review-workflow delta names `Taskfile.yml` as a gate file and keeps gate-file proposals with the owner under hold-my-beer. This affects contributors, reviewers, the coordinator and CI. Product runtime, `.agents/review-policy.json`, branch protection, and open issues #69 and #70 are outside scope.
