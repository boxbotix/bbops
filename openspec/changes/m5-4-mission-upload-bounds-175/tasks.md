# Tasks: Bound exact JSON integer tokens and pre-decode mission upload item count (#175)

## 1. Proposal Approval Gate

- [ ] 1.1 Hold: OPEN-Q proposal awaits owner approval (premise: `.agents/protocol.md:23`, `openspec/config.yaml:4-16`; check: `Approved-by:` or `Judged-by:` records the `ateam state spec-queue` digest and removes this hold in the same commit; touches zero gate files).

## 2. Target-Width JSON Token Bounds & Pre-Decode Mission Upload Item Cap

- [ ] 2.1 Bound `parseExactJSONUint32Token` (`internal/control/http.go:106-112`, `uint32` token length `<= 24` and `|exp| <= 10`) and `parseExactJSONInt64Token` (`internal/control/mission.go:181-191`, `int64` token length `<= 32` and `|exp| <= 19`) with an unexported strict RFC 8259 numeric token pre-check before `new(big.Rat).SetString`, and update `ServeMissionUpload` (`internal/control/mission.go:2249-2265`) to decode `items` as `[]json.RawMessage` and reject `len(items) > MaxMissionWaypoints` with `400 mission_no_space` (`MAV_MISSION_NO_SPACE`) before per-item `MissionWaypoint` unmarshaling while preserving `MissionUploadRequest`, `UploadMission`, and `bbstack` § 2 validation semantics (premise: `internal/control/http.go:49-112,238-274`, `internal/control/mission.go:24-35,90-198,395-545,1645-1665,2249-2265`, `internal/control/service.go:1579-1590,1678-1805`; check: `GOTOOLCHAIN=auto go test -race -count=1 ./internal/control` exits 0; touches zero gate files).

## 3. Size-Cap Oversized-Exponent Latency Tests, Boundary Tests & Mutation Verification

- [ ] 3.1 Add unit and `ServeMissionUpload` / `ServeCommand` tests in `internal/control/mission_test.go` and `internal/control/control_test.go` covering exact accepted/rejected token-length and exponent boundaries in both helpers, pre-decode `> 128` item rejection (verifying malformed items are not decoded when `len(items) > 128`), and `64 KiB`-cap (`MaxMissionUploadBodyBytes`) oversized-exponent upload bodies (`> 128` and `<= 128` items) returning `400` in `< 50 ms` with zero outbound UDP frames, prove `detection` via `task mutate` (`ateam mutate`), and run full repository verification (premise: `internal/control/mission_test.go:25-155,3220-3236`, `internal/control/control_test.go:1234-1415`, `openspec/specs/uxs-control/spec.md:108-123`; check: `GOTOOLCHAIN=auto go test -race -count=1 ./internal/control`, `task mutate`, `task verify`, `ateam doctor --check`, `ateam state spec-check`, and `ateam state queue-check` exit 0 on a clean tree; touches zero gate files).

## 4. Post-Approval OpenSpec Archive

- [ ] 4.1 After independent cross-provider `Verdict: APPROVE`, promote `specs/uxs-control/spec.md` to `openspec/specs/uxs-control/spec.md` and archive `openspec/changes/m5-4-mission-upload-bounds-175` to `openspec/changes/archive/<YYYY-MM-DD>-m5-4-mission-upload-bounds-175/` in one document-only commit before arming auto-merge on the coordinator's release message (premise: `.agents/protocol.md:29`, `.agents/contracts/developer.md:19,25`; check: `ateam state spec-check` and `task merge:check -- <pr>` exit 0; touches zero gate files).
