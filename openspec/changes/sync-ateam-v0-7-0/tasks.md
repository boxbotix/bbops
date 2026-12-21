## Approval

- [x] 1.1 Owner approves the proposal, design, and spec delta at the current digest.
  Premises: `.agents/protocol.md:23`, `.agents/protocol.md:61-67`. Acceptance: `Approved-by:` carries `<name> (<YYYY-MM-DD>) sha256:<12 hex>` matching `ateam state spec-queue` and `Hold: OPEN-Q proposal awaits owner approval` is removed in the same commit. Gate files this change will modify: `Taskfile.yml`.

## Implementation and verification

- [x] 2.1 Upgrade workstation `ateam` to `v0.7.0`, bump `.agents/ateam.json` `ateam_version` to `"v0.7.0"`, and sync `.agents/contracts/{coordinator,developer,judge}.md` to `C360Studio/ateam` `v0.7.0` (`10189c915957c8b76cc56c43c6f37f22ce745014`), preserving `bbops adaptation` § 4 gate-file and Clarify rules in `developer.md` and `judge.md`.
  Premises: `.agents/ateam.json:1`, `.agents/contracts/coordinator.md:1-15`, `.agents/contracts/developer.md:1-29`, `.agents/contracts/judge.md:1-23`. Acceptance: `ateam doctor --check` under `ateam v0.7.0` reports zero pin or contract drift violations; `developer.md` and `judge.md` retain their `bbops adaptation` paragraphs.
- [x] 2.2 Sync `.agents/skills/{coordinate,preflight,review-pr}/SKILL.md` to `v0.7.0` (`10189c915957c8b76cc56c43c6f37f22ce745014`), adding fresh-worktree `npm --prefix ui ci` guidance for `bbops`'s `ui/` package while preserving `coordinate/SKILL.md`'s `bbops` § 4 gate-file note and `preflight/SKILL.md`'s Svelte/JS/TS mutation pointer.
  Premises: `.agents/skills/coordinate/SKILL.md:1-88`, `.agents/skills/preflight/SKILL.md:1-22`, `.agents/skills/review-pr/SKILL.md:1-55`. Acceptance: `ateam doctor --check` passes skill parity; `coordinate/SKILL.md` carries `v0.7.0` `ateam usage` holds, milestone progress block, and `#799` open-judge rules; `preflight` and `review-pr` name `npm --prefix ui ci` for fresh checkouts.
- [x] 2.3 Forward `{{.CLI_ARGS}}` in `Taskfile.yml` `spec:check`, `test:spec`, and `doctor` targets while keeping `openspec validate --all --strict --no-interactive` and `verify` working-tree invariance intact.
  Premises: `Taskfile.yml:86-130`. Acceptance: `task spec:check -- --base origin/main`, `task test:spec -- --base origin/main`, and `task doctor` exit 0 cleanly and `task verify` remains unchanged with empty `CLI_ARGS`.
- [x] 2.4 Align `.agents/protocol.md`, `AGENTS.md` (adding `## Four inline workflow gates` and updating the `#800` hook-latency row), and `.agents/rules-index.md` (`#800` hook-latency row) with `v0.7.0`, preserving `PROVENANCE.md` / `.agents/rules/ip-cleanroom.md` authority, Svelte/JS/TS test gates, `<24,000`-byte `AGENTS.md` cap, and `8 / 5 / 12` rule row parity.
  Premises: `.agents/protocol.md:1-77`, `AGENTS.md:1-81`, `CLAUDE.md:1-3`, `.agents/rules-index.md:1-47`. Acceptance: `AGENTS.md` stays strictly `<24,000` bytes with matching `8 / 5 / 12` rule row counts in `.agents/rules-index.md` and `CLAUDE.md` importing only `@AGENTS.md`.
- [x] 2.5 Update `40`-char commit SHA provenance headers on modified files and `THIRD_PARTY_NOTICES` to `10189c915957c8b76cc56c43c6f37f22ce745014`, keeping unmodified upstream files on their existing SHAs, and pass full `task verify`.
  Premises: `THIRD_PARTY_NOTICES:5-9`. Acceptance: modified files and `THIRD_PARTY_NOTICES` cite `10189c915957c8b76cc56c43c6f37f22ce745014` (`v0.7.0`), unmodified files retain prior SHAs, and `task verify` + `ateam doctor --check` pass on a clean tree with zero violations and zero model-tier warnings.
- [x] 2.6 Add MIT SPDX and copyright provenance header to `Taskfile.yml` matching `THIRD_PARTY_NOTICES` (`C360Studio/ateam` `Taskfile.yml:47` @ `10189c915957c8b76cc56c43c6f37f22ce745014` applied locally to `test:spec` and `doctor`, preserving `4f2e32488e37c788b3aaa726339f2d57aa3ac45e` and `boxbotix/bbstack @ 4bdd0e4caf1ae78b9ac880c72a500dfe964359d0` `merge:check` credits) per round-1 review finding.
  Premises: `Taskfile.yml:1-9,90,100,105`, `THIRD_PARTY_NOTICES:7,15-16`, `PROVENANCE.md:33`. Acceptance: `Taskfile.yml` carries the matching SPDX/SHA provenance header, `task spec:check -- --base origin/main`, `task test:spec -- --base origin/main`, `task doctor -- --models=false`, and `task verify` exit 0.

## Close

- [ ] 3.1 Obtain cross-provider `Verdict: APPROVE`, promote `specs/review-workflow/spec.md` and archive this change in one docs-only commit, wait for green `Required` + `Merge check`, obtain owner live-head `gate-change-approved: <sha>`, and squash-merge with `--match-head-commit`.
  Premises: `.agents/protocol.md:29`, `.agents/protocol.md:61-67`. Acceptance: PR squash-merged with `--match-head-commit <owner-approved-sha>` and worktree/remote branch removed.
