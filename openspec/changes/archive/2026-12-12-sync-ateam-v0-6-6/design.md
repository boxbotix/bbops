## Context

- `.agents/ateam.json:1` pins `"v0.6.2"`. `.github/workflows/ci.yml:56` installs that pin on head, while `.github/workflows/merge-check.yml:48-60` and `:86-98` check out `${{ github.event.pull_request.base.sha }}` (`main` @ `49580ec`, now `v0.6.2`) and run `ATEAM_REQUIRED_CHECKS: Required,Merge check` + `ateam review gate "$PR_NUMBER"` at `:99-105` (with `:12-16` documenting `pull_request` gate-file review). `Taskfile.yml:102-111` runs `ateam doctor --check` (`doctor`) and `ateam review gate --required-checks 'Required,Merge check' {{.CLI_ARGS}}` (`merge:check`).
- Running `ateam v0.6.6` against `49580ec` fails `ateam doctor --check` with 4 violations (`.agents/contracts/coordinator.md`, `.agents/contracts/judge.md`, and the two `v0.6.2` pin checks) and 1 model-tier warning (`model_tiers` lacks `claude:claude-fable-5-2`, `codex:gpt-6.3-astra`, and `claude:claude-haiku-5-5`).
- `.agents/review-policy.json:4-42` already lists `codex:gpt-6.2-sol` in `workhorse` (`:19`) alongside `bbops`/`bbstack` model IDs and `:44-59` effort bands, with `cross_provider: true`, `review_launch: "agent"`, `hold_my_beer: true`, and no `judge_gate_proposals` at `:61-63`.
- `.agents/contracts/coordinator.md:13` lacks `v0.6.6`'s third-rejection judge provider/model separation and fourth-rejection owner cap (`C360Studio/ateam#783`). `.agents/contracts/judge.md:11` still carries `ateam`'s internal `Until v1 ... Under consideration` freeze removed from adopter templates in `#782` (`TestAteamFreezeIsNotShipped`), `:17` lacks `#783`'s trajectory/mechanism-cut and `review-rounds-continue: 3` outside-read rules, and `:23` holds `bbops`'s § 4 gate-file adaptation (`.agents/contracts/{architect,developer,reviewer}.md` are unchanged upstream between `v0.6.2` and `v0.6.6`).
- Canonical skills `.agents/skills/cleanup/SKILL.md:18`, `coordinate/SKILL.md:20,34,38,44,52,58`, `design/SKILL.md:18`, `handoff/SKILL.md:18,26,32,44`, `pickup/SKILL.md:14,18,29,31,42`, `ponytail/SKILL.md:28`, `preflight/SKILL.md:18,22`, `prepare/SKILL.md:31,43,49`, and `review-pr/SKILL.md:18,26,39` carry `v0.6.2` wording (`4f2e32488e37c788b3aaa726339f2d57aa3ac45e`) prior to `#779`, `#781`, `#783`, and `#784` (`ponytail:28`, `preflight:18`, and `coordinate:58` carry `bbops` UI-mutation and § 4 adaptations).
- `.agents/protocol.md:3,7,75-77` carries `(ateam v0.6.2)` and `### Text read during work`, while `AGENTS.md:1-80` (`13,911` bytes `< 24,000`; `8/5/11` rule rows; `:22` `@[PROVENANCE](PROVENANCE.md)`; `:49-52` Svelte/JS/TS mutation, `test-spec`, and `.svelte` shortcut rules), `CLAUDE.md:1-3` (`@AGENTS.md`), `.agents/rules-index.md:1-46` (`8/5/11` rows), `openspec/specs/review-workflow/spec.md:19-37`, and `THIRD_PARTY_NOTICES:5-9` complete the touched surface (`.agents/README.md:1-20` and `openspec/config.yaml:1-16` are unchanged upstream in `v0.6.6`).

## Goals / Non-Goals

Clear all `ateam doctor --check` violations and model-tier warnings under `ateam v0.6.6`, sync `coordinator.md`, `judge.md`, all nine canonical skills, protocol/rule tables, `review-workflow` spec, `.github/workflows/merge-check.yml`, and `579e7ef5f6899730d4d20e67ccfb70eb9132208a` provenance headers while preserving `bbops` clean-room, § 4 gate-file, and `#80` Svelte/JS/TS test-gate adaptations. Non-goals: product runtime or UI source (`cmd/`, `internal/`, `ui/`), host manifests (`.agents/hosts/`), or enabling `judge_gate_proposals`.

## Decisions

1. **Full `v0.6.6` harness, contract, skill, and rule-table sync excluding `ateam`'s internal `#705` freeze (recommended) vs minimal doctor-only pin and contract patch.**
   - *Option A (recommended):* Bump `.agents/ateam.json` to `"v0.6.6"`, sync `.agents/contracts/{coordinator,judge}.md` (`#782`, `#783`, preserving `judge.md:23`), sync all 9 canonical skills (`#779`, `#781`, `#783`, `#784`, preserving `coordinate:58`, `ponytail:28`, `preflight:18`), bump `.agents/protocol.md:3,7` to `v0.6.6`, add the matching *Text read during work* rule row to `AGENTS.md` and `.agents/rules-index.md` (`8/5/12` rows, omitting `ateam`'s internal `Until v1 (#705) Under consideration` freeze per `#782`), update `openspec/specs/review-workflow/spec.md`, and bump `40`-char SHAs only on modified files + `THIRD_PARTY_NOTICES`. Cost: ~18 files. Blast radius: harness docs/contracts/skills. Forecloses: inheriting `ateam`'s internal milestone freeze.
   - *Option B:* Patch only `.agents/ateam.json` and `.agents/contracts/{coordinator,judge}.md`. Cost: 3 files, but leaves `coordinate/SKILL.md` inconsistent with `coordinator.md`/`judge.md` on third-rejection judge continuation and drops `#779`/`#781`/`#784` skill fixes.
   - *Adopter seam:* Contributors run `ateam v0.6.6` locally (CI installs it automatically from `.agents/ateam.json`); doing nothing to existing workflow commands keeps `task verify` unchanged.

2. **Add missing `v0.6.6` reference models as an additive superset in `.agents/review-policy.json` without `judge_gate_proposals` (recommended) vs replacing `model_tiers` and `effort_bands` verbatim with `ateam`'s minimal table.**
   - *Option A (recommended):* Add `"claude:claude-fable-5-2"` and `"codex:gpt-6.3-astra"` to `frontier` and `"claude:claude-haiku-5-5"` to `light` (`codex:gpt-6.2-sol` is already in `workhorse`), preserve existing `bbops`/`bbstack` model aliases, `effort_bands`, `cross_provider: true`, `review_launch: "agent"`, and `hold_my_beer: true`, and omit `judge_gate_proposals`. Cost: 3 lines in `.agents/review-policy.json` (gate file). Blast radius: zero `ateam doctor` model-tier warnings while keeping historical model/effort strings rankable. Forecloses: judge approval of gate-file proposals.
   - *Option B:* Overwrite `model_tiers` and `effort_bands` with `ateam`'s minimal `reference-tiers.json`. Cost: ~20 deleted aliases, unmapping `gemini-3.1-pro`, `claude-opus-4-*`, `ultracode`, `ultra`, and `default`.
   - *Adopter seam:* `ateam review compare` and `ateam review request` immediately recognize `gpt-6.3-astra`, `claude-fable-5-2`, and `claude-haiku-5-5`; contributors need no flag changes.

3. **Switch `.github/workflows/merge-check.yml` to `--required-checks 'Required,Merge check'` (recommended) vs keeping `ATEAM_REQUIRED_CHECKS` in workflow `env:`.**
   - *Option A (recommended):* Replace `ATEAM_REQUIRED_CHECKS: Required,Merge check` + `ateam review gate "$PR_NUMBER"` at `.github/workflows/merge-check.yml:101-105` with `ateam review gate --required-checks 'Required,Merge check' "$PR_NUMBER"` (matching `Taskfile.yml:110`, `C360Studio/ateam#721`). Safe on this PR because `base.sha` (`main` @ `49580ec`) already pins `v0.6.2`, which supports `--required-checks`. Cost: 2 lines in `merge-check.yml` (gate file, already gated by `.agents/review-policy.json`). Blast radius: CI `Merge check` job invocation only. Forecloses: running `merge-check.yml` against a pre-`v0.6.2` base branch.
   - *Option B:* Keep `ATEAM_REQUIRED_CHECKS` in `merge-check.yml:101`. Cost: 0 lines, but preserves unnecessary divergence from `Taskfile.yml:110`.
   - *Adopter seam:* Transparent to contributors and reviewers; both `task merge:check` and GitHub's `Merge check` invoke identical flags.

## Risks / Trade-offs

- Modifies gate files `.agents/review-policy.json` and `.github/workflows/merge-check.yml`, requiring direct owner proposal approval (`Approved-by:`) and post-review live-head `gate-change-approved: <sha>` confirmation before `--match-head-commit` squash merge.
- On `pull_request`, GitHub loads `merge-check.yml` from the PR branch (`merge-check.yml:12-16`) while executing `base.sha`'s `v0.6.2` `ateam` binary; cross-provider review and owner live-head approval guard the workflow diff.

## Migration Plan

1. Stop at `Hold: OPEN-Q proposal awaits owner approval` for direct owner `Approved-by:` digest covering `proposal.md`, `design.md`, and `specs/review-workflow/spec.md`.
2. Apply pin, contracts, skills, `.agents/review-policy.json`, `.github/workflows/merge-check.yml`, protocol/rule tables, and `579e7ef5f6899730d4d20e67ccfb70eb9132208a` provenance updates; verify `ateam doctor --check` (0 violations, 0 tier warnings) and full `task verify`.
3. Obtain cross-provider `Verdict: APPROVE`, promote `specs/review-workflow/spec.md` and archive this change in one docs-only commit, wait for coordinator release and green `Required` + `Merge check`, obtain owner live-head `gate-change-approved: <sha>`, and merge with `--match-head-commit`.

## Open Questions

None beyond proposal approval (`Architect/Developer: gemini (gemini-4-carbon, medium)`).
