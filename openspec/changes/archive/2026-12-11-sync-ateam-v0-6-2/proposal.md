# Sync the agent harness and Svelte/JS/TS test gates with ateam v0.6.2

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When the repository moves to the new harness release, bring the new worktree cleanup workflow, updated role contracts, unattended launch and host capacity rules, and retired host removal along together while keeping this project's clean-room, single-forge, and review-effort safeguards.
- When a pull request compares implementer and reviewer model strength, rank only the top Gemini model in the highest tier and place the mid-tier and lightweight Gemini models in the middle and light tiers, while keeping gate-affecting proposals with you rather than delegating them to an automated judge.
- When contributors run the local merge-readiness check, pass the required status names through a command flag instead of an inline environment prefix so command allowlists match cleanly, without breaking the pull request workflow that still runs the previous release from the base branch.
- When verification checks that every automated test cites a specification requirement, switch the browser end-to-end suite to the standard specification filename convention, separate unit and browser test discovery so they never collide, and retire the custom browser attribution script in favor of the built-in harness checker.
- When contributors change frontend code or run browser tests in continuous integration, reject accidentally focused browser tests, save traces and screenshots on failed browser runs, and require frontend mutation checks to pass typechecking and building before a failing test counts as behavioral detection.

Track: design (touches gate files `.agents/review-policy.json`, `.agents/hosts/enjoy.toml`, `.agents/hosts/t3code.toml`, `.github/workflows/ci.yml`, and `Taskfile.yml`, and updates `openspec/specs/review-workflow/spec.md`).
Issue: #80
Author: gemini (gemini-4-carbon, high)
Approved-by: cglusky (2026-12-11) sha256:dee82269da40

## Why

The workstation runs `ateam v0.6.2` while `.agents/ateam.json` and checked-in harness documents pin `v0.4.14` (`4816b3ad5ac97c32ca1bf6f5f4c265d41587952e`). `ateam doctor --check` fails on ten violations and warns on three `.agents/review-policy.json` Gemini model-tier rankings. `bbops` also predates `ateam`'s `v0.5.0`–`v0.6.2` Svelte/JS/TS test gates (`#349`–`#354`): `ui/e2e/cop-workspace.e2e.ts` bypasses native `ateam test-spec` Playwright scanning, `ui/vite.config.ts` collides with `ui/e2e/*.spec.ts`, `ui/playwright.config.ts` lacks `forbidOnly` and failure trace/screenshot retention, and `.agents/protocol.md` / `AGENTS.md` lack the Svelte/JS/TS typecheck-before-test mutation and `.svelte` shortcut rules, alongside `v0.6.2`'s unattended `agy` opt-in (`ATEAM_AGY_UNATTENDED=1`), `Host Capacity`, and prefix-clean invocation rules.

## What changes

Sync `bbops` with `C360Studio/ateam` `v0.6.2` (`4f2e32488e37c788b3aaa726339f2d57aa3ac45e`): bump `.agents/ateam.json` to `v0.6.2`; add `cleanup` skill + Claude/Gemini adapters; delete retired `.agents/hosts/t3code.toml` and `.agents/skills/handoff/t3-card.html`; sync all five contracts, all eight existing skills, `.agents/hosts/enjoy.toml`, `Taskfile.yml` `merge:check`, and `.agents/review-policy.json` Gemini tiers; migrate `ui/e2e/cop-workspace.e2e.ts` to `cop-workspace.spec.ts` under native `ateam test-spec` (retiring `ui/e2e/check-spec-attribution.mjs` and narrowing `ui/vite.config.ts` `test.include`); enable Playwright `forbidOnly`, failure trace/screenshot retention, and CI failure artifact upload; codify the 6-step Svelte/JS/TS mutation and `.svelte` shortcut rules across `.agents/protocol.md`, `AGENTS.md`, and `.agents/rules-index.md`; sync `.agents/README.md`, `openspec/config.yaml`, and `openspec/specs/review-workflow/spec.md`; and update `40`-char provenance notices.

## Capabilities and impact

Updates `review-workflow` for spec-delta approval digests (`proposal.md`, `design.md`, and `specs/*/spec.md`), owner-only gate-file proposals without `judge_gate_proposals`, and retired T3 Code host removal, and brings `ui/` Vitest, Playwright, and Svelte mutation gates onto `ateam v0.6.2`. Product runtime behavior (`cmd/`, `internal/`, `ui/src/`) and clean-room rules (`PROVENANCE.md`, `.agents/rules/ip-cleanroom.md`) are untouched.
