# Sync the agent harness, contracts, skills, and reference model tiers with ateam v0.6.6

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When the repository moves to the latest harness release, update the version pin, role contracts, canonical skills, shared protocol, rule tables, and review-workflow specification together—adopting third-rejection judge separation, single judged continuation caps, and cross-repository blocker guidance while omitting upstream's internal feature-freeze milestone rule and preserving this project's clean-room, single-forge, and frontend test-gate safeguards.
- When a pull request compares implementer, reviewer, and judge model strength, add the newly released frontier and light models to the existing policy table without removing previously recognized models or effort aliases, and keep gate-affecting proposals reserved for your direct approval.
- When continuous integration runs the pull request merge-readiness gate, pass the required status names through the command flag so the remote workflow matches the local check now that the default branch already pins a release supporting that flag.

Track: design (modifies gate files `.agents/review-policy.json` and `.github/workflows/merge-check.yml`, and updates `openspec/specs/review-workflow/spec.md`).
Issue: #82
Author: gemini (gemini-4-carbon, medium)
Approved-by: cglusky (2026-12-12) sha256:a6b3deddc6b6

## Why

The workstation runs `ateam v0.6.6` while `.agents/ateam.json` and checked-in harness documents pin `v0.6.2` (`4f2e32488e37c788b3aaa726339f2d57aa3ac45e`). `ateam doctor --check` fails on four violations (pin drift on `.agents/ateam.json` plus contract drift on `.agents/contracts/{coordinator,judge}.md`) and warns on three missing `v0.6.6` reference model-tier entries in `.agents/review-policy.json`. Between `v0.6.2` and `v0.6.6` (`579e7ef5f6899730d4d20e67ccfb70eb9132208a`), upstream shipped refreshed reference model tiers (`C360Studio/ateam#797`), third-rejection judge model separation and single continuation caps (`#783`), removal of `ateam`'s internal `Under consideration` feature-freeze paragraph from shipped `judge.md` (`#782`), skill wording and cross-repo `Depends on:` / milestone placement clarifications (`#779`, `#781`, `#784`), and `.github/workflows/merge-check.yml` can now adopt `--required-checks` because `main` runs `v0.6.2+`.

## What changes

Sync `bbops` with `C360Studio/ateam` `v0.6.6` (`579e7ef5f6899730d4d20e67ccfb70eb9132208a`): bump `.agents/ateam.json` to `"v0.6.6"`; sync `.agents/contracts/{coordinator,judge}.md` and `.agents/skills/{cleanup,coordinate,design,handoff,pickup,ponytail,preflight,prepare,review-pr}/SKILL.md` while preserving `bbops` § 4 gate-file and Svelte/JS/TS mutation adaptations; add `claude:claude-fable-5-2`, `codex:gpt-6.3-astra`, and `claude:claude-haiku-5-5` to `.agents/review-policy.json` (keeping `judge_gate_proposals` unset); switch `.github/workflows/merge-check.yml` to `--required-checks 'Required,Merge check'`; align `.agents/protocol.md`, `AGENTS.md`, and `.agents/rules-index.md` (`Text read during work` rule parity, excluding `ateam`'s internal `#705` freeze); update `openspec/specs/review-workflow/spec.md`; and bump `40`-char provenance notices on modified files.

## Capabilities and impact

Updates `review-workflow` to record third-rejection judge model separation against both implementer and reviewer plus the single judged continuation cap per pull request, clears all `ateam doctor --check` violations and model-tier warnings on `v0.6.6`, and unifies local and CI `ateam review gate --required-checks` invocations. Product runtime behavior (`cmd/`, `internal/`, `ui/`) and clean-room boundaries (`PROVENANCE.md`, `.agents/rules/ip-cleanroom.md`) are untouched.
