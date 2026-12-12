---
name: preflight
description: >-
  Select and execute Taskfile verification gates for the current diff and record reproducible evidence.
  Use before implementation pushes, handoffs, or concluding a task.
---

<!-- SPDX-License-Identifier: MIT
Copyright (c) 2026 C360Studio
Adapted from C360Studio/ateam .agents/skills/preflight/SKILL.md @ 579e7ef5f6899730d4d20e67ccfb70eb9132208a. -->

# Verify Changes (Preflight)

From [the shared protocol](../../protocol.md), read § 2 step 4 (Verify), § 3 and *Test-to-spec attribution*. If your protocol has no such numbered sections, read all of it. One `Taskfile.yml` entrypoint serves local verification, MCP (`ateam_task`), and CI.

## 1. Select Gates by Diff Scope

Inspect `git status --short` and `git diff --stat`. For test/spec changes, run `ateam test-spec` (it checks syntax and reference existence, not semantic coverage). For non-trivial Go refusals/branches, run `ateam mutate` (or the protocol § 3 `mktemp`-typecheck-test-restore gate for `ui/` `.ts`/`.js`/`.svelte`). Before any push or completion, run `task verify` (via `ateam_task` or CLI). Before a handoff, run `ateam state queue-check` (advice that never fails) and name any queue finding your work caused or can fix.

## 2. Record Evidence

Record the exact command, exit status and tested `HEAD` SHA. When the change touches parsers/laws/histories, also record the 6-line testing block (`Decision`, `Rule`, `Inputs`, `Run`, `Mutation`, `Not covered`). End with Ponytail's 1–2 line skipped/risk summary.
