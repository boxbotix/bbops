# Tasks: Lower default mock-SITL SurfaceBoat startup current below 2D mission cruise speed (#173)

## 1. Proposal Approval Gate

- [ ] 1.1 Hold: OPEN-Q proposal awaits owner approval (premise: `.agents/protocol.md:23`, `openspec/config.yaml:4-16`; check: `Approved-by:` or `Judged-by:` records the `ateam state spec-queue` digest and removes this hold in the same commit; touches zero gate files).

## 2. Default `SurfaceBoat` Startup Current, Default-Current Survey Completion Test & Mutation Check

- [ ] 2.1 Lower default `SurfaceBoat` `crossCurrentNED` in `internal/mocksitl/swarm.go:683` from `[1.8, 0.0]` to `[0.5, 0.0]` m/s (`< 1.5 m/s` `BoatDefaultCruiseSpeedMPS`), remove the manual `[0.5, 0.0]` `MAV_CMD_USER_1` override in `internal/mocksitl/swarm_test.go:6158-6167`, update startup-current literal fixtures in `internal/mocksitl/swarm_test.go:1547-1567,2786,7157-7301`, add a multi-leg default-current `SurfaceBoat` 2D survey test in `internal/mocksitl/swarm_test.go` (covering cross-current East/West and head-current Southbound legs through `#46 MISSION_ITEM_REACHED` and `#42 MISSION_STATE_COMPLETE -> P3 ModeHoldPosition` with zero current override and an independent travel-time/crab-angle oracle), and prove `detection` via `task mutate` (`ateam mutate` reverting `internal/mocksitl/swarm.go:683` `0.5` -> `1.8`) (premise: `internal/mocksitl/swarm.go:681-704,1690-1827`, `internal/mocksitl/mission.go:37-38,654-706`, `internal/mocksitl/swarm_test.go:1547-1567,2786,6158-6295,7157-7301`; check: `GOTOOLCHAIN=auto go test -race -count=1 ./internal/mocksitl`, `task mutate`, and `ateam test-spec` exit 0; touches zero gate files).

## 3. Host, E2E Harness, Playwright Crab Fixture & Documentation Alignment

- [ ] 3.1 Update the autonomous-orbit `SurfaceBoat #3` GraphQL `vx` fixture in `internal/host/soak_integration_test.go:519` (`[0.5, 3.2, 0.0]` m/s), verify end-to-end default-current `SurfaceBoat #3` 2D survey upload, start, and `uxs.mission.state == "complete"` completion on `e2eharness.StartStack` in `internal/e2eharness/harness_test.go:650-674`, update the autonomous-orbit `SurfaceBoat #3` HUD signed crab-angle readout fixture in `ui/e2e/cop-workspace.spec.ts:645,656` from `"-29.4°"` to `"-8.9°"`, sync `docs/BBSTACK_SITL.md:242`, and run full verification (premise: `internal/host/soak_integration_test.go:504-520`, `internal/e2eharness/harness.go:447-465`, `internal/e2eharness/harness_test.go:118-145,650-674`, `ui/src/lib/hud/view-model.ts:2143-2166`, `ui/e2e/cop-workspace.spec.ts:645-665`, `docs/BBSTACK_SITL.md:242`; check: `task verify`, `ateam doctor --check`, `ateam state spec-check`, and `ateam state queue-check` exit 0 on a clean tree; touches zero gate files).

## 4. Post-Approval OpenSpec Archive

- [ ] 4.1 After independent cross-provider `Verdict: APPROVE`, promote `specs/host-runtime/spec.md` to `openspec/specs/host-runtime/spec.md` and archive `openspec/changes/m5-4-surfaceboat-default-current-173` to `openspec/changes/archive/<YYYY-MM-DD>-m5-4-surfaceboat-default-current-173/` in one document-only commit before arming auto-merge on the coordinator's release message (premise: `.agents/protocol.md:29`, `.agents/contracts/developer.md:19,25`; check: `ateam state spec-check` and `task merge:check -- <pr>` exit 0; touches zero gate files).
