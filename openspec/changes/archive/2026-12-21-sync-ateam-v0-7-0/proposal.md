# Sync the agent harness, Taskfile forwarding, contracts, and skills with ateam v0.7.0

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When the repository moves to the new harness release, update the version pin, role contracts, coordination and review skills, shared protocol, rule tables, and review-workflow specification together—adopting wording-only judge approvals, subscription usage holds, milestone progress reporting, and warning-only hook latency checks while preserving this project's clean-room, single-forge, gate-file, and frontend mutation safeguards.
- When contributors or automation run local verification targets through the project task runner, forward optional command-line arguments to the specification, test-attribution, and parity check targets while keeping full verification working-tree checks unchanged.

Track: design (modifies gate file `Taskfile.yml` and updates `openspec/specs/review-workflow/spec.md`).
Issue: #124
Author: gemini (gemini-4-carbon, medium)
Approved-by: cglusky (2026-12-21) sha256:e39187b5ee37

## Why

Upstream `C360Studio/ateam` is now at `v0.7.0` (`10189c915957c8b76cc56c43c6f37f22ce745014`), while `.agents/ateam.json` and checked-in harness documents pin `v0.6.6` (`579e7ef5f6899730d4d20e67ccfb70eb9132208a`). Running `ateam v0.7.0` against current `main` fails `ateam doctor --check` on four violations (pin mismatch on `.agents/ateam.json` plus contract drift on `.agents/contracts/{coordinator,developer,judge}.md`). Between `v0.6.6` and `v0.7.0`, upstream shipped judge `Ruling: Yes, with these edits`, later-round edit-scoped simplicity rules, and pre-judge `spec-check` warning checks (`#799`), subscription `ateam usage` holds and `ateam state next` milestone progress bars (`#806`, `#808`, `#825`), removal of `ateam serve` (`#807`), warning-only hook latency under `doctor --check` (`#800`), and Taskfile/skill hygiene updates.

## What changes

Sync `bbops` with `C360Studio/ateam` `v0.7.0` (`10189c915957c8b76cc56c43c6f37f22ce745014`): bump `.agents/ateam.json` to `"v0.7.0"`; sync `.agents/contracts/{coordinator,developer,judge}.md` and `.agents/skills/{coordinate,preflight,review-pr}/SKILL.md` (adding fresh-worktree `npm --prefix ui ci` guidance for `bbops`'s `ui/` package while preserving `bbops` § 4 gate-file and Svelte/JS/TS mutation adaptations); forward `{{.CLI_ARGS}}` in `Taskfile.yml` `spec:check`, `test:spec`, and `doctor`; align `.agents/protocol.md`, `AGENTS.md` (including `## Four inline workflow gates`), and `.agents/rules-index.md` (`#800` hook-latency rule); update `openspec/specs/review-workflow/spec.md`; and bump `40`-char provenance notices on modified files and `THIRD_PARTY_NOTICES`.

## Capabilities and impact

Updates `review-workflow` to cover wording-only `Ruling: Yes, with these edits` approvals, later-round judge edit scoping, and pre-judge `spec-check` warning gating, clears all `ateam doctor --check` violations under `v0.7.0`, and aligns `Taskfile.yml` target flag forwarding. Product runtime behavior (`cmd/`, `internal/`, `ui/`) and clean-room boundaries (`PROVENANCE.md`, `.agents/rules/ip-cleanroom.md`) are untouched.
