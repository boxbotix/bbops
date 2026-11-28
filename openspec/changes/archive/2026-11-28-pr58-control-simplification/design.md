# Design: pr58-control-simplification

## Context
All file references below were opened at PR #58 `6cddcdf151f8544ec782b73e1d42e843e16973fa`:
- `internal/control/service.go:68-86`: `RecoverableCommandStore` includes atomic displacement; `LifecycleStore` implements it. `:290,600` still type `Store` as `CommandStore`, `:692` misses typed-nil pointers, and `:773-832` probes methods and admits write-only stores (`internal/control/control_test.go:12565-12580`).
- `internal/host/runtime.go:254-268,279`: shipped host wires `LifecycleStore` and tracker callbacks; no external write-only adopter exists in-repo.
- `internal/control/service.go:1133-1161,1206-1218,1579-1587`: `isNewerRecoveredEntity` mixes per-boot sequence, `IssuedMs`, and parsed `nano`, forming cycles across clock rollback (`#issuecomment-7239245010` Finding #1).
- `internal/control/service.go:1234-1319,1345-1361`: reverse displacement scan includes terminal rows and schedules `RecordDisplaced` on settled `confirmed` rows (`Finding #3`), propagates simulator-only displacement only to simulator-only rows (`:1254`) and relies on newest-first write success (`:1579`, `Finding #1`), and checks `ce.Displaced == 0` for ambiguous bit-27 rows (`:1246,1279`), missing `7d21c4b`'s `Displaced=-1` fallback output (`Finding #2`).
- `internal/control/service.go:3174,3303-3321,3469-3503`: `OnCommandAckFrame` resolves `pending` or `commit_unknown` on an unambiguous `#77 COMMAND_ACK`, while `:3304-3316` lets matching heartbeat release wrap ambiguity and `:3721-3763,3963-4000` promote `commit_unknown` to `confirmed` on matching heartbeat state.
- `internal/control/vocab.go:46-89,132-138`, `ui/src/lib/control/actuation.svelte.ts:36-45,439-455`, and `ui/src/lib/components/ControlPanel.svelte:160-173,543-560`: five phases (`commit_unknown -> confirmed | rejected | preempted`), heartbeat-promising unknown banner, and phase-only `CONFIRMED` badge.
- `openspec/specs/uxs-control/spec.md:28-34` and `openspec/specs/cop-ui/spec.md:244-246` require compatible wording updates. `git log -S DisplacedCommandStore`, `-S missingRecoverableStoreMethods`, and `-S isNewerRecoveredEntity` confirm active PR #58 compatibility/recovery code rather than dead paths.

## Goals / Non-Goals
Enforce a single recovery-capable store contract; separate `#77` command acceptance from `#0` state observation; preserve stored history without mutating settled rows; close all three `#7239245010` recovery defects.
Do not bump `semengine`, fold `#60` (`DO_SET_MODE` word), add retries or new phases, prune history, or redesign MAVLink framing.

## Decisions
### D1 — One storage contract (owner direction: A)
**A (selected):** Type `Options.Store` and `Service.store` as `RecoverableCommandStore`, reject `nil` and typed-nil pointers in `NewService`, delete `CommandStore` write-only admission and `missingRecoverableStoreMethods`, and update test doubles. Small compile-time seam; `LifecycleStore` works unchanged; forecloses incomplete/write-only custom stores.
**B:** Keep `CommandStore` plus runtime method probing. Preserves `writeOnlyCommandStore` tests (`control_test.go:12565`) at the cost of a second non-recovering service mode; forecloses a single compile-time contract.
**Adopter seam:** every `NewService` caller supplies a non-nil `RecoverableCommandStore`; incomplete adapters fail to compile and typed-nil stores fail `NewService` before any egress starts. Doing nothing with `internal/host` continues working.

### D2 — Separate command acceptance from vehicle observation (owner direction: A)
**A (selected):** Keep the five phases (`vocab.go:132-138`). For new transitions, `confirmed` (`COMMAND ACCEPTED`) and `rejected` come only from a `#77 COMMAND_ACK` attributable under conservative peer/order/pool fences — including a late `#77` arriving after `ackDeadline` while in `commit_unknown` when all attribution fences remain unambiguous. Remove heartbeat-only promotions (`service.go:3730-3761,3967-3998`) and heartbeat-assisted wrap release (`:3304-3316`), while keeping continuity/displacement tracking on `commit_unknown` rows and keeping 1 Hz GCS heartbeat gating on `PhasePending` before `ackDeadline` (`:3832-3836`). Forecloses confirming commands from telemetry alone.
**B:** Keep heartbeat state promotion and relabel `confirmed` as observed-or-accepted. Smaller test delta now, but conflates causality with observation and retains heartbeat/ACK cross-coupling; forecloses an unambiguous acceptance status.
**Adopter seam:** live vehicle state (`armed`, `mode`, `authority`) updates immediately from telemetry while an unacknowledged command stays `commit_unknown` (`Command acceptance unknown. Vehicle state is shown separately.`) with zero auto-retry, unless an unambiguous late `#77` arrives.

| Evidence / event | Command phase & UI label | Vehicle / control behavior |
| --- | --- | --- |
| Unambiguous accepted `#77` (on-time or late after timeout) | `confirmed`; `COMMAND ACCEPTED` (`ackResult == 0`) | No claim of physical motion/disarm completion |
| Unambiguous negative `#77` (on-time or late after timeout) | `rejected`; `REJECTED` | Live telemetry remains source of vehicle state |
| Timeout without `#77` | `commit_unknown` | Remains eligible only for unambiguous late `#77`; zero retry |
| Ambiguous, duplicate, wrapped, or displaced `#77` | `commit_unknown` (`ackAmbiguous` latched) | Heartbeat never clears ambiguity; zero retry |
| Fresh matching `#0 HEARTBEAT` without attributable `#77` | Remains `commit_unknown` | Vehicle telemetry display updates normally |
| Hardware preemption (`P0`/`P1`) or `link_lost` | `preempted` (from `pending`) | Revokes `#84` teleop immediately; requires explicit re-engage |

### D3 — Preserve stored history, fix recovery order/displacement, and freeze terminal rows (owner direction: A)
**A (selected):** Keep existing persisted-row readers, legacy fixtures, and current predicate schema while fixing the three `#7239245010` recovery invariants: (1) use a strict total comparator (`IssuedMs`, `nano`, `nonce`, `seq`, `UpdatedMs`, `ID` — never mixing in-boot `seq` ahead of `IssuedMs` across boots) so `slices.SortFunc` cannot cycle under clock rollback; (2) restrict inferred displacement and `RecordDisplaced` writes strictly to non-terminal rows (`!IsTerminal(PhaseState)`), leaving settled `confirmed`/`rejected`/`preempted` rows untouched across restarts; and (3) propagate peer-continuity displacement across all open non-terminal commands sharing `(sysid, peer)` regardless of `sitlOnly` or newest-first write failure (recording peer displacement across open siblings before or regardless of single-row failure), and treat unacknowledged rows carrying `ackPoolFormatV2Bit|legacyAckPoolDisplacedBit` (`AckResult < 0`, any `Displaced <= 0`, including `7d21c4b`'s `Displaced=-1` fallback output) as conservative ambiguous/detached history while preserving genuine terminal receipts. In UI, show `COMMAND ACCEPTED` only when `phase === "confirmed" && ackResult === 0`, preserving `CONFIRMED` + stored `detail` for historical `ackResult < 0` rows. Forecloses deleting legacy readers in this PR.
**B:** Reset or rewrite stored history into a new schema version and drop legacy bit-27/unpeered readers. Simplifies recovery branches, but mutates/drops existing `ENTITY_STATES` history without a deployed-data inventory; forecloses transparent upgrade.
**Adopter seam:** existing `ENTITY_STATES` command rows load without migration or rewrite; settled terminal rows stay byte-for-byte stable across restarts; historical heartbeat-confirmed rows (`ackResult == -1`) render as historical `CONFIRMED` with their stored detail rather than `COMMAND ACCEPTED`.

## Risks / Trade-offs
- Dropped or ambiguous `#77` packets leave commands in `commit_unknown` permanently; operators rely on the live vehicle state readout rather than inferred command completion.
- Retaining `commit_unknown` tracking in `inFlight` until unambiguous `#77`, supersession, or displacement must remain bounded and must not keep 1 Hz GCS heartbeats active past `ackDeadline`.
- Non-terminal peer-displacement propagation must not taint unrelated peers or rewrite terminal commands; snapshot-by-snapshot tests on both `fakeCommandStore` and `LifecycleStore` remain required.

## Migration Plan
1. Update `uxs-control` and `cop-ui` delta specs to D1–D3 and validate `task spec:check`.
2. Require non-nil `RecoverableCommandStore` at `NewService`, delete `missingRecoverableStoreMethods` and write-only branches, and update test doubles.
3. Implement D2 (`#77`-only confirmation/rejection, no heartbeat wrap release or heartbeat promotion) and D3 (`#7239245010` total order, non-terminal-only displacement, open sibling peer-displacement across partial writes, conservative bit-27 unacknowledged handling).
4. Align Go/Svelte unknown banner and `COMMAND ACCEPTED` vs. legacy `CONFIRMED` rendering, prove failing-first regressions + mutation detection, pass `task verify` / `ateam doctor --check` / `ateam bench --selftest`, archive this change, and request cross-provider review.

## Open Questions
- **Owner sign-off required — D1 / D2 / D3 (`A / A / A` selected in review conversation):** stamp `Approved-by: <name> (<YYYY-MM-DD>) sha256:<12 hex>` in `proposal.md` with the current `ateam state spec-queue` digest and remove task `1.1`'s `Hold: OPEN-Q proposal awaits owner approval` in the same edit before implementation begins.
