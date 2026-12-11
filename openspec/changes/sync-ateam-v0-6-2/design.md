## Context

- `.agents/ateam.json:1` pins `"v0.4.14"`. CI installs that pin at `.github/workflows/ci.yml:55`, while both `Merge check` jobs check out `${{ github.event.pull_request.base.sha }}` and install the base pin at `.github/workflows/merge-check.yml:48-60` and `:86-98`. Local `task doctor` (`Taskfile.yml:104-107`) runs the workstation `v0.6.2` binary and fails with 10 violations and 3 Gemini model-tier warnings.
- `.agents/review-policy.json:16-19` places `gemini:gemini-4-{hydrogen,neon,argon,carbon}` all in `frontier`; `:55-59` maps Gemini effort bands (including `"default"` in `mid`); `:61-63` sets `cross_provider: true`, `review_launch: "agent"`, and `hold_my_beer: true` with no `judge_gate_proposals` field.
- `.agents/hosts/t3code.toml:1-27` and `.agents/skills/handoff/t3-card.html:1-28` (`git log -S t3code` → `6a145a5`, `7757113`; `git log -S t3-card.html` → `6a145a5`) were retired upstream (`C360Studio/ateam#575`) and are referenced only at `.agents/skills/handoff/SKILL.md:42`, `.agents/skills/pickup/SKILL.md:30`, `.agents/skills/review-pr/SKILL.md:39`, `.agents/skills/coordinate/SKILL.md:22`, `.agents/protocol.md:24`, `openspec/specs/review-workflow/spec.md:47`, and `THIRD_PARTY_NOTICES:8,13-14`.
- `.agents/contracts/architect.md:1-7`, `coordinator.md:1-15`, `developer.md:1-29` (`bbops` § 4 adaptation at `:29`), `judge.md:1-23` (`bbops` § 4 adaptation at `:23`), and `reviewer.md:1-36` lack `v0.6.2` paragraphs: `Round-limit read` (`#639`), *Text read during work* data-vs-orders rules, fix-or-disclose owner gate, third-judge-No limit, `Host Capacity` (`#656`), `judge_gate_proposals` default-branch guard, wake-up-prefixed handoff `Goal`, and macOS browser-sandbox CI fallback.
- `.agents/skills/{coordinate,design,handoff,pickup,ponytail,preflight,prepare,review-pr}/SKILL.md` predate `v0.6.2` (`coordinate/SKILL.md:1-44` carries `bbops`'s § 4 pointer at `:44` and lacks takeover/ff-only checks, prefix-clean `ateam`/`gh`/`hc` commands `#719`, `Host Capacity` `#656`, cross-host `ATEAM_AGY_UNATTENDED=1` `#641`/`#704`, 4-part owner messages, and judge diff verification). `.agents/skills/cleanup/SKILL.md`, `.claude/skills/cleanup/SKILL.md`, and `.gemini/commands/cleanup.toml` are absent.
- `.agents/hosts/enjoy.toml:9-30` holds `bbops`'s `high` effort floor, `antigravity` mapping, `--from`, and `permissionMode` omission, and lacks upstream's `#516` `{notify}` host-resolution comment and `#703` `antigravity` provider note. `.agents/hosts/herdr.toml:1-38` and `herdr-cli.toml:1-43` need no edits.
- `Taskfile.yml:109-112` runs `ATEAM_REQUIRED_CHECKS='Required,Merge check' ateam review gate {{.CLI_ARGS}}`; `ateam v0.6.2` supports `--required-checks 'Required,Merge check'` (`#721`).
- `Taskfile.yml:97-103` runs `ateam test-spec` and `node ui/e2e/check-spec-attribution.mjs`. `ateam v0.6.2` adds Playwright AST scanning (`#351`) only for `.test.*`/`.spec.*` filenames (`protocol.md` template), whereas `ui/playwright.config.ts:9` and `ui/e2e/check-spec-attribution.mjs:795` scan `**/*.e2e.ts` (`ui/e2e/cop-workspace.e2e.ts`).
- `.agents/protocol.md:1-72`, `AGENTS.md:1-80` (`13,256` bytes vs `24,000`-byte cap; clean-room rules at `:18-22`; `8/5/11` rule rows), `CLAUDE.md:1-3`, `.agents/rules-index.md:1-46` (`8/5/11` rows), `.agents/README.md:1-16`, `openspec/config.yaml:1-13`, `openspec/specs/review-workflow/spec.md:19-48`, and `THIRD_PARTY_NOTICES:5-16` round out the sync surface.

## Goals / Non-Goals

Clear all 10 `ateam doctor --check` violations and all 3 Gemini tier warnings under `ateam v0.6.2`, add `cleanup`, remove retired T3 Code artifacts, sync contracts/skills/docs/Enjoy manifest/`Taskfile.yml` `merge:check`, and preserve `bbops` clean-room, GitHub-only § 4 gate-file, and `high` review-effort adaptations. Non-goals: product Go/UI code, `.github/workflows/{ci,merge-check}.yml`, enabling `judge_gate_proposals`, or renaming `ui/e2e/*.e2e.ts`.

## Decisions

1. **Full `v0.6.2` harness sync preserving `bbops` adaptations (recommended) vs minimal doctor-only patch.**
   - *Option A (recommended):* Port pin, `cleanup` skill + adapters, T3 Code removal, all 5 contracts, all 8 existing skills (`ATEAM_AGY_UNATTENDED=1`, `Host Capacity`, prefix-clean invocations), `enjoy.toml`, `protocol.md` (including `#602` spec-delta digests, `#351` Playwright notes, and *Text read during work*), `AGENTS.md`/`.agents/rules-index.md`/`.agents/README.md`/`openspec/config.yaml`, `review-workflow` spec, and `4f2e3248` provenance headers on modified files only. Cost: ~28 harness files touched; stops at owner proposal and live-head gates. Blast radius: `.agents/`, `.claude/`, `.gemini/`, `AGENTS.md`, `Taskfile.yml`, `THIRD_PARTY_NOTICES`, `openspec/`. Forecloses: T3 Code host launch/cards.
   - *Option B:* Patch only `.agents/ateam.json`, `cleanup`, and the 5 contracts. Cost: ~10 files. Blast radius: smaller diff, but leaves skills referencing deleted/retired T3 Code cards, omits unattended `agy` and `Host Capacity` safeguards, and forecloses `v0.6.2` coordinator parity.
   - *Adopter seam:* Contributors upgrade local `ateam` to `v0.6.2` (and set `ATEAM_AGY_UNATTENDED=1` per machine only if launching unattended `agy` sessions); doing nothing leaves unattended `agy` launches safely manual and CI auto-installs `v0.6.2` from `.agents/ateam.json`.

2. **Align `.agents/review-policy.json` Gemini tiers with `v0.6.2` and omit `judge_gate_proposals` (recommended) vs keeping all four Gemini 4 models in `frontier`.**
   - *Option A (recommended):* Keep `gemini:gemini-4-carbon` in `frontier`, move `gemini:gemini-4-argon` and `gemini:gemini-4-neon` to `workhorse`, move `gemini:gemini-4-hydrogen` to `light`, preserve existing Claude/Codex models, effort bands (`"default"` in Gemini `mid`), `cross_provider: true`, `review_launch: "agent"`, and `hold_my_beer: true`, and omit `judge_gate_proposals`. Cost: gate-file edit requiring owner live-head approval. Blast radius: a `frontier` implementer can no longer be reviewed by `argon`/`neon`/`hydrogen`. Forecloses: automated judge approval of gate-file proposals.
   - *Option B:* Leave `.agents/review-policy.json` unchanged. Cost: zero lines, but `ateam doctor` emits 3 permanent tier warnings and `hydrogen`/`neon`/`argon` remain ranked equal to `opus`/`gpt-6.2-astra`/`gemini-4-carbon`, foreclosing clean doctor output and reference tier parity.
   - *Adopter seam:* `frontier` PRs needing a Gemini reviewer use `gemini-4-carbon` (or cross-provider `opus`/`gpt-6.2-astra`); doing nothing works automatically because `ateam review request` filters candidates from the policy.

3. **Switch `Taskfile.yml` `merge:check` to `--required-checks` while keeping `.github/workflows/merge-check.yml` on `ATEAM_REQUIRED_CHECKS` (recommended) vs changing both or neither.**
   - *Option A (recommended):* Update `Taskfile.yml:112` to `ateam review gate --required-checks 'Required,Merge check' {{.CLI_ARGS}}` (`#721`) and leave `.github/workflows/merge-check.yml:101-105` untouched. Cost: 1 line in `Taskfile.yml` (already a gate file). Blast radius: local `task merge:check` requires `ateam v0.6.2`. Forecloses: running `task merge:check` with `ateam v0.4.14`.
   - *Option B:* Update `.github/workflows/merge-check.yml` too, or update neither. Updating `merge-check.yml` now breaks this PR's `Merge check` because `merge-check.yml:87-97` installs `v0.4.14` from `base.sha` while running the PR's workflow YAML; updating neither keeps an inline `ENV=val` prefix in `Taskfile.yml` that defeats prefix-based command allowlists.
   - *Adopter seam:* Local `task merge:check -- <pr>` works identically once `ateam v0.6.2` is installed; CI `Merge check` needs no developer action.

4. **Retain `node ui/e2e/check-spec-attribution.mjs` in `Taskfile.yml` `test:spec` alongside `ateam test-spec` (recommended) vs relying on `ateam test-spec` alone.**
   - *Option A (recommended):* Keep `Taskfile.yml:100-102` running both `ateam test-spec` and `node ui/e2e/check-spec-attribution.mjs` (`--self-test` and repo scan), and document why in `.agents/protocol.md`: `ateam test-spec` (`#351`) scans only `.test.*`/`.spec.*`, whereas `bbops` Playwright suites use `*.e2e.ts` (`ui/playwright.config.ts:9`). Cost: ~0.2s Node check in `task test:spec`. Blast radius: none. Forecloses: nothing.
   - *Option B:* Drop `node ui/e2e/check-spec-attribution.mjs` from `Taskfile.yml`. Cost: -2 lines, but silently stops checking all Playwright tests in `ui/e2e/cop-workspace.e2e.ts`, foreclosing E2E spec-citation enforcement unless E2E files are renamed.
   - *Adopter seam:* Authors of `ui/e2e/*.e2e.ts` keep attaching `// spec:` or `//aip:verifies` comments as today; doing nothing keeps full Go, Vitest, and Playwright coverage.

## Risks / Trade-offs

- Modifies gate files (`.agents/review-policy.json`, `.agents/hosts/enjoy.toml`, `Taskfile.yml`, and removes `.agents/hosts/t3code.toml`), requiring both owner proposal approval and post-review live-head `gate-change-approved: <sha>` confirmation.
- `Merge check` runs `base.sha`'s `v0.4.14` binary on this PR and switches to `v0.6.2` after merge; keeping `merge-check.yml` on `ATEAM_REQUIRED_CHECKS` ensures compatibility across both versions.

## Migration Plan

1. Stop at `Hold: OPEN-Q proposal awaits owner approval` for direct owner `Approved-by:` digest on `proposal.md`, `design.md`, and `specs/review-workflow/spec.md`.
2. Port `v0.6.2` pin, `cleanup` skill + adapters, T3 Code removal, contracts, skills, `enjoy.toml`, `Taskfile.yml`, `review-policy.json`, protocol/docs, and `4f2e3248` provenance notices; run `ateam doctor --check` and `task verify`.
3. Obtain cross-provider `Verdict: APPROVE`, land docs-only OpenSpec archive commit, pass `Required` and `Merge check`, obtain owner live-head `gate-change-approved: <sha>`, and merge with `--match-head-commit`.

## Open Questions

None beyond proposal approval (`Architect: gemini (gemini-4-carbon, high)`): issue #80 fixes the `v0.6.2` commit, tier rankings, gate-file rules, and Playwright attribution check.
