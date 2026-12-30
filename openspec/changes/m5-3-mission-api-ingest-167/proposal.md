# Add GCS 0xB1 mission upload/download/clear, non-retrying 300/193/224 execution API, SKG progress projection, and live bbnav sitl mission qualification

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When an admitted vehicle reports waypoint mission progress or waypoint arrival over the telemetry link, project its mission execution state, active item index, stored item total, and latest reached item onto the vehicle's constant-shape knowledge-graph record, emit immediate event notifications only when mission progress actually changes or an item is reached so steady periodic progress packets add no extra database writes, and forward inbound vehicle mission transfer replies to the control service.
- When an operator or client uploads, downloads, or clears a vehicle's waypoint list or issues start, pause, continue, or current-item commands over the local web interface, expose guarded transfer routes that validate waypoint bounds up front, retry lost transfer packets, and report clear vehicle rejection reasons without blocking emergency stop actions, alongside single-shot non-retrying execution commands where pause remains exempt from signed-link warmup holds and can immediately supersede an unacknowledged resume command.
- When automated simulator qualification runs against either the in-repository synthetic simulator or a live compiled upstream simulator stack, verify end-to-end ground-rover and surface-boat waypoint upload, read-back download, start, waypoint progress, manual pause, velocity-teleop takeover into stationary hold without automatic resume, continuation to completion, completed-run reset, clear, and aerial-vehicle execution denial.

Track: design (adds a new Requirement under `openspec/specs/uxs-control/spec.md`, modifies requirements across three capabilities under `openspec/specs/`: `mavlink-ingest`, `uxs-control`, and `host-runtime`, and adds exported `internal/uxsvocab`, `internal/mavlink`, `internal/control`, and `internal/sitldrift` surface).
Issue: #167
Author: gemini (gemini-4-carbon, medium)
Approved-by:

## Why

`#166` landed the 17-message MIT `common.xml` `0xB1` integer mission wire codecs in `internal/mavcodec` and candidate-staged 2D Pure Pursuit `Rover`/`SurfaceBoat` mission execution in `internal/mocksitl` pinned to `boxbotix/bbstack` M2.5 (`c3227154686a562c3871e92086ff9cd938d947a9`), but `internal/mavlink` still drops `#42 MISSION_CURRENT`, `#46 MISSION_ITEM_REACHED`, and `#44/#47/#51/#73` transfer replies, `internal/control` exposes neither HTTP mission upload/download/clear nor ADR-111 non-retrying `300`/`193`/`224` commands, and `internal/sitldrift` does not yet qualify mission upload and execution against live `bbnav sitl`. Without GCS mission ingest, transfer/execution APIs, and live SITL qualification, `bbops` cannot drive `0xB1` missions or support `#165`'s 2D survey planner.

## What changes

- Extend `internal/uxsvocab` (`uxs_pack.json`, `pack.go`, `snapshot.go`) from 18 to 22 `uxs.*` predicates (`26` constant `VehicleSnapshot` producer predicates; `27` triples with `entity.indexing.profile`) by adding `uxs.mission.{state,seq,total,reachedseq}` with measured-domain confidence/timestamp metadata and pre-upgrade JSON compatibility, and extend `internal/mavlink` (`tracker.go`, `component.go`) to ingest `#42 MISSION_CURRENT` (`NO_MISSION` `total = 65535`, `NOT_STARTED`, `ACTIVE`, `PAUSED`, `COMPLETE`; edge-only Lane 3 events and urgent SKG flushes so steady `1 Hz` `#42` adds zero KV re-upserts) and `#46 MISSION_ITEM_REACHED`, while routing addressed `#44/#47/#51/#73` vehicle replies to `internal/control`.
- Add guarded same-origin `POST /control/mission/{upload,download,clear}` endpoints and `UploadMission`/`DownloadMission`/`ClearMission` transfer handlers in `internal/control` and `internal/host/ui.go` (`1..=128` § 2 pre-validation, retrying `#44 -> #51/#73 -> #47` candidate upload with repeat-final-item lost-ACK recovery, read-only `#43 -> #44 -> #51/#73 -> #47` download with `NaN` `Param4` yaw handling, `#45 -> #47` clear, structured `MAV_MISSION_RESULT` `0..=15` errors, `mesh-supervisory`/`P1`/`P4`/signing gates, and non-blocking per-`<vkey>` transfer serialization) alongside ADR-111 non-retrying `POST /control/command` actions `mission-start` (`300`), `mission-pause`/`mission-continue` (`193`, with stop-exempt `mission-pause` superseding pending `mission-continue`), and `mission-set-current` (`224`), backed by `control.Service -> mocksitl.Swarm` wire-parity tests and `ateam mutate` detections.
- Extend `internal/sitldrift` (`qualify.go`, `qualify_test.go`) and `docs/BBSTACK_SITL.md` to qualify `Quadcopter` `mission-start` denial and closed-loop `Rover` / `SurfaceBoat` mission upload, download round-trip, `Running` transfer denial, start, `#42/#46` progress, pause, teleop-takeover hold without auto-resume, continue to completion, `224` completed-run reset, and clear against both the passive fixture and live `bbnav sitl` (`c3227154686a562c3871e92086ff9cd938d947a9`).

## Capabilities and impact

Modifies `openspec/specs/mavlink-ingest/spec.md`, `openspec/specs/uxs-control/spec.md`, and `openspec/specs/host-runtime/spec.md`; adds zero external dependencies and touches zero gate files.
