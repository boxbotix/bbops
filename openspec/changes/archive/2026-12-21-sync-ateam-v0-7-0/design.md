## Context

- `.agents/ateam.json:1` pins `"v0.6.6"`. `.github/workflows/ci.yml:56` and `.github/workflows/merge-check.yml:60,98` install `.ateam_version` dynamically and already invoke `--required-checks 'Required,Merge check'` (`merge-check.yml:105`, matching `Taskfile.yml:110`). `.agents/review-policy.json:1-67` and `.agents/hosts/{enjoy,herdr,herdr-cli}.toml` produce zero model-tier or host warnings under `ateam v0.7.0`.
- Running `ateam v0.7.0` against `848414a` fails `ateam doctor --check` with 4 violations: `.agents/contracts/coordinator.md:11`, `.agents/contracts/developer.md:15`, `.agents/contracts/judge.md:11-14`, and `.agents/ateam.json:1`.
- `.agents/contracts/coordinator.md:11` lacks `C360Studio/ateam#799`'s `Ruling: Yes, with these edits` count rule; `.agents/contracts/developer.md:15,29` (`4f2e32488e37c788b3aaa726339f2d57aa3ac45e`) lacks `#799` pair application and pre-hold `ateam state spec-check` zero-warning gating while carrying `bbops adaptation`; `.agents/contracts/judge.md:11,13,23` still mentions `ateam serve`'s retired board (`#807`) and lacks `#799` `Ruling: Yes, with these edits` and later-round non-blocking simplicity qualification while carrying `bbops adaptation` (`.agents/contracts/{architect,reviewer}.md` are unchanged upstream in `v0.7.0`).
- `.agents/skills/coordinate/SKILL.md:30-32,50,62,70,76,80,82,88` lacks `#799` open-judge pair checking and pre-judge `spec-check` gating plus `#806`/`#808`/`#825` `ateam usage --json` capacity holds, reviewer `--dry-run` / `same-session` `--reviewer` pinning, and verbatim `ateam usage` + `ateam state next` milestone progress blocks (`:88` carries `bbops`'s § 4 note). `.agents/skills/preflight/SKILL.md:18` lacks a fresh-worktree `npm --prefix ui ci` pointer for `ui/node_modules/typescript`, and `.agents/skills/review-pr/SKILL.md:26` still cites `(`npm ci --prefix ui` in ateam)` removed by `#807` (`.agents/skills/{cleanup,design,handoff,pickup,ponytail,prepare}/SKILL.md`, `.agents/README.md:1-20`, and `openspec/config.yaml:1-16` are unchanged upstream in `v0.7.0`).
- `Taskfile.yml:86-106` runs `ateam state spec-check`, `ateam test-spec`, and `ateam doctor --check` without `{{.CLI_ARGS}}` forwarding (`--base <ref>`, `--models`), while `:112-130` enforces working-tree invariance across `verify`.
- `.agents/protocol.md:3,7,9`, `AGENTS.md:1-81` (`8/5/12` rule rows; `:64` still says `fails --check >100ms` instead of `#800`'s warning-only `--check`, and `:41` references the four workflow gates without inlining them), `CLAUDE.md:1-3`, `.agents/rules-index.md:1-47` (`:30` `fails --check >100ms`), `openspec/specs/review-workflow/spec.md:19-45`, and `THIRD_PARTY_NOTICES:5-9` complete the touched surface.

## Goals / Non-Goals

Clear all `ateam doctor --check` violations under `ateam v0.7.0`, sync modified contracts, skills, protocol, rule tables, `review-workflow` spec, `Taskfile.yml` `{{.CLI_ARGS}}` forwarding, and `10189c915957c8b76cc56c43c6f37f22ce745014` provenance while preserving `bbops` clean-room, § 4 gate-file, and Svelte/JS/TS mutation rules. Non-goals: product Go/UI source (`cmd/`, `internal/`, `ui/`), `.agents/review-policy.json`, `.github/workflows/`, or `.agents/hosts/`.

## Decisions

1. **Full `v0.7.0` harness, contract, skill, protocol, and rule-table sync (recommended) vs minimal doctor-only pin and contract patch.**
   - *Option A (recommended):* Bump `.agents/ateam.json` to `"v0.7.0"`, sync `.agents/contracts/{coordinator,developer,judge}.md` (preserving `developer.md:29` and `judge.md:23`), sync `.agents/skills/{coordinate,preflight,review-pr}/SKILL.md` (`#799`, `#806`–`#808`, `#825`, plus fresh-worktree `npm --prefix ui ci` guidance and `bbops` § 4 / UI-mutation notes), update `.agents/protocol.md:3,7`, update `AGENTS.md:64` + `.agents/rules-index.md:30` for `#800` warning-only hook latency and inline `## Four inline workflow gates` in `AGENTS.md` (`8/5/12` rows preserved, `<24,000` B), update `openspec/specs/review-workflow/spec.md`, and bump `40`-char SHAs on modified files + `THIRD_PARTY_NOTICES`. Cost: 12 harness/doc files. Blast radius: agent instructions and OpenSpec spec. Forecloses: stale `v0.6.6` board/hook-latency rules.
   - *Option B:* Patch only `.agents/ateam.json` and the 3 contracts (`coordinator.md`, `developer.md`, `judge.md`). Cost: 4 files, but leaves `coordinate/SKILL.md` out of step with `v0.7.0` usage holds and `#799` open-judge flows and leaves `AGENTS.md:64` / `review-pr/SKILL.md:26` inaccurate.
   - *Adopter seam:* Contributors upgrade workstation `ateam` to `v0.7.0` (CI installs it automatically from `.agents/ateam.json`); doing nothing to existing commands keeps `task verify` unchanged.

2. **Forward `{{.CLI_ARGS}}` in `Taskfile.yml` `spec:check`, `test:spec`, and `doctor` targets while keeping `verify` intact (recommended) vs leaving `Taskfile.yml` untouched.**
   - *Option A (recommended):* Update `Taskfile.yml:90,100,105` to `ateam state spec-check {{.CLI_ARGS}}`, `ateam test-spec {{.CLI_ARGS}}`, and `ateam doctor --check {{.CLI_ARGS}}` (matching `ateam` `Taskfile.yml:48`, `mutate:84`, and `merge:check:110`) while keeping `openspec validate --all --strict --no-interactive` and `verify:112-130` unchanged. Cost: 3 lines in `Taskfile.yml` (gate file). Blast radius: CLI/MCP `ateam_task` argument forwarding only (`{{.CLI_ARGS}}` expands empty during `task verify`). Forecloses: merging without § 4 owner gate-file confirmation.
   - *Option B:* Leave `Taskfile.yml` untouched. Cost: 0 lines and avoids touching a gate file, but `task spec:check -- --base origin/main`, `task test:spec -- --base origin/main`, and `task doctor -- --models` drop arguments silently.
   - *Adopter seam:* `task spec:check`, `task test:spec`, `task doctor`, and `task verify` behave identically with no arguments and now forward `-- <flags>` cleanly.

## Risks / Trade-offs

- Modifies gate file `Taskfile.yml`, requiring direct owner `Approved-by:` digest approval at Clarify and post-review live-head `gate-change-approved: <sha>` confirmation before `--match-head-commit` squash merge.
- `merge-check.yml` runs `base.sha`'s `v0.6.6` `ateam` binary during this PR (`merge-check.yml:49-60,87-98`), while `ci.yml` runs `v0.7.0` from `.agents/ateam.json`; both releases share identical `ateam review gate --required-checks` flags on GitHub.

## Migration Plan

1. Stop at `Hold: OPEN-Q proposal awaits owner approval` for direct owner `Approved-by:` digest covering `proposal.md`, `design.md`, and `specs/review-workflow/spec.md`.
2. Upgrade workstation `ateam` to `v0.7.0`, apply pin, `Taskfile.yml`, contracts, skills, protocol/rule tables, and `10189c915957c8b76cc56c43c6f37f22ce745014` provenance updates, and pass full `task verify`.
3. Obtain cross-provider `Verdict: APPROVE`, promote `specs/review-workflow/spec.md` and archive this change in one docs-only commit, wait for green `Required` + `Merge check`, obtain owner live-head `gate-change-approved: <sha>`, and squash-merge with `--match-head-commit`.

## Open Questions

None beyond proposal approval (`Architect/Developer: gemini (gemini-4-carbon, medium)`).
