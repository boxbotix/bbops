# Sync the agent harness with ateam v0.6.2

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When the repository moves to the new harness release, bring the new worktree cleanup workflow, updated role contracts, unattended launch and host capacity rules, and retired host removal along together while keeping this project's clean-room, single-forge, and review-effort safeguards.
- When a pull request compares implementer and reviewer model strength, rank only the top Gemini model in the highest tier and place the mid-tier and lightweight Gemini models in the middle and light tiers, while keeping gate-affecting proposals with you rather than delegating them to an automated judge.
- When contributors run the local merge-readiness check, pass the required status names through a command flag instead of an inline environment prefix so command allowlists match cleanly, without breaking the pull request workflow that still runs the previous release from the base branch.
- When verification checks that every automated test cites a specification requirement, keep running the project's browser end-to-end attribution script alongside the harness checker so browser suite files outside the harness filename convention are still checked.

Track: design (touches gate files `.agents/review-policy.json`, `.agents/hosts/enjoy.toml`, `.agents/hosts/t3code.toml`, and `Taskfile.yml`, and updates `openspec/specs/review-workflow/spec.md`).
Issue: #80
Author: gemini (gemini-4-carbon, high)
Approved-by:

## Why

The workstation runs `ateam v0.6.2` while `.agents/ateam.json` and checked-in harness documents pin `v0.4.14` (`4816b3ad5ac97c32ca1bf6f5f4c265d41587952e`). `ateam doctor --check` currently fails on ten violations (version pin mismatch, missing `cleanup` skill and its Claude/Gemini adapters, and drifted instructions across all five `.agents/contracts/*.md` files) and warns on three `.agents/review-policy.json` Gemini model-tier rankings. `bbops` also lacks `v0.6.2`'s unattended `agy` coordinator opt-in (`ATEAM_AGY_UNATTENDED=1`), `herdr` host capacity gating, and prefix-clean `ateam`/`gh`/`hc` invocation rules.

## What changes

Sync `bbops` with `C360Studio/ateam` `v0.6.2` (`4f2e32488e37c788b3aaa726339f2d57aa3ac45e`): bump `.agents/ateam.json` to `v0.6.2`; add `.agents/skills/cleanup/SKILL.md` and its `.claude`/`.gemini` adapters; delete retired `.agents/hosts/t3code.toml` and `.agents/skills/handoff/t3-card.html`; sync all five contracts, all eight existing skills, `.agents/hosts/enjoy.toml`, `Taskfile.yml` `merge:check`, `.agents/review-policy.json` Gemini tiers, `.agents/protocol.md`, `AGENTS.md`, `.agents/rules-index.md`, `.agents/README.md`, `openspec/config.yaml`, and `openspec/specs/review-workflow/spec.md`; and update `40`-char provenance headers and `THIRD_PARTY_NOTICES` on modified files.

## Capabilities and impact

Updates `review-workflow` for spec-delta approval digests (`proposal.md`, `design.md`, and `specs/*/spec.md`), owner-only gate-file proposals without `judge_gate_proposals`, and retired T3 Code host removal. Product runtime (`cmd/`, `internal/`, `ui/`), clean-room rules (`PROVENANCE.md`, `.agents/rules/ip-cleanroom.md`), and `.github/workflows/` are untouched.
