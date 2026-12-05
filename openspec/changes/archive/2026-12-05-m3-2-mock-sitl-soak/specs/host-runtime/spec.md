## ADDED Requirements

### Requirement: Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
`internal/mocksitl` and `cmd/bbops-mock-sitl` SHALL provide a deterministic pure-Go `1..=25` vehicle `0xB1` MAVLink v2 (`0xFD`) UDP swarm generator (`Quadcopter`, `Rover`, crabbing `SurfaceBoat`) covering `#0/#1/#31/#32/#33/#253`, `#84` (`300 ms` deadman), and `#76/#77` (`MAV_CMD_USER_1` faults); `go test -race` integration and `20`-vehicle `20 Hz` soak tests SHALL verify loopback actuation, `1->5 Hz` SKG compaction, zero steady-state `PREDICATE_INDEX` rewrites, and zero passive WS `1006` drops.

#### Scenario: Synthetic swarm generator validates flags and runs closed-loop telemetry and actuation with bbops
- **WHEN** `internal/mocksitl` / `cmd/bbops-mock-sitl` spawns `1..=25` deterministic `Quadcopter`, `Rover`, and crabbing `SurfaceBoat` peers against a running `bbops` host and exercises WS #1 telemetry, WS #2 `ENTITY_STATES`, GraphQL entity queries, `#84` velocity teleop + `300 ms` deadman clamp, and `#76` commands (`ARM_DISARM`, `NAV_LOITER_UNLIM`, f32-exact `0xB1` `DO_SET_MODE`, and `sitl-local` `MAV_CMD_USER_1` blackout, CRSF override, and cross-current injection)
- **THEN** invalid vehicle counts (`< 1` or `> 25`) or malformed flags fail closed without panicking, all spawned vehicles materialize with canonical `uxs.*` triples in `ENTITY_STATES` and GraphQL, `#84` velocity commands move the target vehicle and clamp after `300 ms` silence, and `#76` commands return attributable `#77 COMMAND_ACK` transitions

#### Scenario: Twenty-vehicle 20 Hz soak across 1 Hz to 5 Hz SKG dial holds bounded KV state and zero WebSocket drops
- **WHEN** `20` synthetic `0xB1` vehicles stream `20 Hz` kinematics into `bbops` while `mavlink-ingest` dials `skg_hz` live from `1 Hz` to `5 Hz` alongside passive receive-only WebSocket #1 and WebSocket #2 clients (including a `>= 65 s` qualification run recorded in `docs/perf/`)
- **THEN** `ENTITY_STATES` key count stays bounded at the active entity set (`History: 1`), `PREDICATE_INDEX` key revisions remain unchanged after initial creation, passive WebSocket clients sustain zero `1006` disconnects across `ping_interval` cycles, and the harness reports Lane 1 msg/s (per vehicle and total), read-loop CPU, kernel and loopback UDP drops, and WebSocket #1 bytes/s
