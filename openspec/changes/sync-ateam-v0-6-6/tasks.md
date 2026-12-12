## Approval

- [ ] 1.1 Owner approves the proposal, design, and spec delta at the current digest.
  Hold: OPEN-Q proposal awaits owner approval
  Premises: `.agents/protocol.md:23`, `.agents/protocol.md:61-67`. Acceptance: `Approved-by:` carries `<name> (<YYYY-MM-DD>) sha256:<12 hex>` matching `ateam state spec-queue` and `Hold: OPEN-Q proposal awaits owner approval` is removed in the same commit. Gate files this change will modify: `.agents/review-policy.json`, `.github/workflows/merge-check.yml`.

## Implementation and verification

- [ ] 2.1 Bump `.agents/ateam.json` `ateam_version` to `"v0.6.6"` and sync `.agents/contracts/{coordinator,judge}.md` to `C360Studio/ateam` `v0.6.6` (`579e7ef5f6899730d4d20e67ccfb70eb9132208a`), removing upstream's internal `Under consideration` freeze from `judge.md` while preserving `bbops`'s GitHub-only § 4 gate-file adaptation and owner-only gate-file proposals.
  Premises: `.agents/ateam.json:1`, `.agents/contracts/coordinator.md:1-15`, `.agents/contracts/judge.md:1-23`. Acceptance: `ateam doctor --check` reports zero pin or contract drift violations; `judge.md` contains no `Under consideration` reference and retains its `bbops adaptation` § 4 pathspec paragraph.
- [ ] 2.2 Sync `.agents/skills/{cleanup,coordinate,design,handoff,pickup,ponytail,preflight,prepare,review-pr}/SKILL.md` to `v0.6.6` (`579e7ef5f6899730d4d20e67ccfb70eb9132208a`), preserving `coordinate/SKILL.md`'s `bbops` § 4 gate-file note and `ponytail`/`preflight`'s Svelte/JS/TS mutation and `.svelte` shortcut pointers.
  Premises: `.agents/skills/cleanup/SKILL.md:1-38`, `.agents/skills/coordinate/SKILL.md:1-58`, `.agents/skills/design/SKILL.md:1-34`, `.agents/skills/handoff/SKILL.md:1-44`, `.agents/skills/pickup/SKILL.md:1-42`, `.agents/skills/ponytail/SKILL.md:1-30`, `.agents/skills/preflight/SKILL.md:1-22`, `.agents/skills/prepare/SKILL.md:1-49`, `.agents/skills/review-pr/SKILL.md:1-49`. Acceptance: `ateam doctor --check` passes skill parity; `prepare/SKILL.md` carries cross-repo `Depends on: <owner>/<repo>#n` and `placed in <milestone title>` guidance; `coordinate/SKILL.md` carries `v0.6.6` third-rejection judge rules and `bbops` § 4 gate-file note.
- [ ] 2.3 Align `.agents/review-policy.json` with `ateam v0.6.6` reference model tiers by adding `claude:claude-fable-5-2`, `codex:gpt-6.3-astra`, and `claude:claude-haiku-5-5` while keeping existing `bbops` model/effort entries, `cross_provider: true`, `review_launch: "agent"`, `hold_my_beer: true`, and `judge_gate_proposals` omitted.
  Premises: `.agents/review-policy.json:1-64`. Acceptance: `ateam doctor --check` reports zero model-tier warnings and zero violations; `judge_gate_proposals` remains absent.
- [ ] 2.4 Switch `.github/workflows/merge-check.yml` `ateam review gate` step from `ATEAM_REQUIRED_CHECKS` env to `--required-checks 'Required,Merge check'`, matching `Taskfile.yml` `merge:check`.
  Premises: `.github/workflows/merge-check.yml:99-105`, `Taskfile.yml:107-111`. Acceptance: `.github/workflows/merge-check.yml` invokes `ateam review gate --required-checks 'Required,Merge check' "$PR_NUMBER"` with `40`-char provenance updated.
- [ ] 2.5 Sync `.agents/protocol.md`, `AGENTS.md`, and `.agents/rules-index.md` to `v0.6.6` (adding the *Text read during work* rule row, excluding `ateam`'s internal `#705` freeze, and preserving `PROVENANCE.md` / `.agents/rules/ip-cleanroom.md` authority, `#80` Svelte/JS/TS mutation & test-spec rules, `<24,000`-byte `AGENTS.md` cap, and `CLAUDE.md` `@AGENTS.md` import parity).
  Premises: `.agents/protocol.md:1-77`, `AGENTS.md:1-80`, `CLAUDE.md:1-3`, `.agents/rules-index.md:1-46`. Acceptance: `AGENTS.md` stays strictly `<24,000` bytes with matching `8 / 5 / 12` rule row counts in `.agents/rules-index.md` and `CLAUDE.md` importing only `@AGENTS.md`.
- [ ] 2.6 Update `40`-char commit SHA provenance headers on modified files and `THIRD_PARTY_NOTICES` to `579e7ef5f6899730d4d20e67ccfb70eb9132208a`, keeping unmodified upstream files on their existing SHAs, and run full `task verify`.
  Premises: `THIRD_PARTY_NOTICES:5-9`. Acceptance: modified files and `THIRD_PARTY_NOTICES` cite `579e7ef5f6899730d4d20e67ccfb70eb9132208a`, unmodified files keep their prior SHAs, and `task verify` + `ateam doctor --check` pass on a clean tree with zero violations and zero model-tier warnings.

## Close

- [ ] 3.1 Obtain cross-provider `Verdict: APPROVE`, promote `specs/review-workflow/spec.md` and archive this change in one docs-only commit, wait for coordinator release and green `Required` + `Merge check`, obtain owner live-head `gate-change-approved: <sha>`, and squash-merge with `--match-head-commit`.
  Premises: `.agents/protocol.md:29`, `.agents/protocol.md:61-67`. Acceptance: PR squash-merged with `--match-head-commit <owner-approved-sha>` and worktree/remote branch removed.
