## MODIFIED Requirements

### Requirement: Pin-on-admission MAVLink v2 UDP command egress and 1 Hz GCS liveness
`internal/mavlink` and `internal/control` SHALL pin each `allowed_peers`-gated `0xB1` `(endpoint, sysid)` session (`<vkey>`, `sysid 1..=254`, `compid = 1`) to its `netip.AddrPort` over `DatagramTransport`, mark `UDPDatagramTransport` `DSCP EF` (`0x2E`/TOS `0xB8`) once at startup (warning per refusal), target `/control/*` via `vehicle_id` (refusing bare `sysid` with `409` when `>= 2` peers share it), send `#0/#76/#84` (`1 Hz` GCS `#0` while active) with `gcs_sysid`, and match `#77` per session.

#### Scenario: Spoofed UDP sender claiming an admitted sysid cannot redirect outbound actuation
- **WHEN** `(A, sysid = 1)` is admitted from peer `A` (`0xB1` `#0 HEARTBEAT`), an unlisted peer or unadmitted non-`#0` datagram arrives, and a second allowed peer `B != A` sends a `0xB1` `#0 HEARTBEAT` claiming `sysid = 1`
- **THEN** unlisted and unadmitted non-`#0` datagrams are rejected, and `(B, 1)` admits as a separate session without mutating `(A, 1)`'s `VehicleSnapshot` or freshness, redirecting `(A, 1)`'s TX target, or confirming `(A, 1)`'s `#76` commands
- **AND** bare-`sysid` `/control/*` calls fail closed with `409 ambiguous_vehicle_sysid` and zero outbound datagrams while `vehicle_id`-targeted `#76`/`#84` frames transmit strictly to their pinned `A` or `B` peer

#### Scenario: Active operator control emits 1 Hz GCS HEARTBEAT and stops when idle
- **WHEN** an operator engages teleop or dispatches a discrete `#76` command for an admitted `(endpoint, sysid)` vehicle across multiple `1 s` ticks and subsequently disengages/completes with zero active sessions
- **THEN** `bbops` transmits `1 Hz` MAVLink v2 `#0 HEARTBEAT` frames (`MAV_TYPE_GCS = 6`, `custom_mode = 0`, `SystemID = gcs_sysid` defaulting to `255`) to active peer(s) while engaged and halts outbound GCS heartbeats once idle

#### Scenario: MAVLink UDP egress socket applies best-effort DSCP EF marking and warns on each refused option without blocking startup
- **WHEN** `internal/mavlink.Component` binds its `UDPDatagramTransport` socket (across IPv4, IPv6, and unspecified `::` dual-stack endpoints where supported) and transmits outbound `#0 HEARTBEAT`, `#76 COMMAND_LONG`, and `#84 SET_POSITION_TARGET_LOCAL_NED` datagrams, and separately when a dual-stack partial refusal or a total refusal occurs on the socket QoS setter
- **THEN** the bound socket attempts each applicable 8-bit TOS / Traffic Class `0xB8` (`DSCP EF` `0x2E`, ECN `0b00`) option once at startup, logs a warning identifying each refused option (both on partial dual-stack refusal and total refusal), and allows `Component.Start` and `SendFrame` egress to succeed normally

### Requirement: Signing 5-second post-connect and link-restoration holdoff and clock_sync_locked actuation gate
When `target.SigningActive` is true, `internal/control` SHALL reject `arm`, `mode-teleop`, `mode-autonomous`, and non-zero `#84` setpoints with `409` (`signing_holdoff_active` during `< 5 s` warmup or `clock_sync_unlocked` when `!ClockSyncLocked`) and zero UDP packets, add zero delay to eligible `disarm`, `hold-position`, or `stop` requests (preserving lease/peer/authority/ACK rules), serve `GET /control/status` (`?vehicle_id`/`?sysid`), and keep unsigned links unchanged.

#### Scenario: Signed link gates start/mode/non-zero teleop during 5-second warmup or unlocked clock while preserving immediate eligible disarm, hold-position, and stop semantics
- **WHEN** a signed vehicle connects (or recovers via `link_restored`) and `internal/control` receives `arm`, `mode-teleop`, `mode-autonomous`, non-zero `#84` setpoints, `disarm`, `hold-position`, a no-lease stop, and an eligible lease-release stop across `< 5 s` warmup, the `5 s` boundary with `clock_sync_locked == false`, and `>= 5 s` with `clock_sync_locked == true`
- **THEN** eligible `disarm`, `hold-position`, and stop requests incur zero warmup or clock-lock delay (signing and sending a zero frame immediately on lease release, and completing locally with no active lease)
- **AND** start/mode/non-zero `#84` fail closed with `409` and zero UDP packets until `>= 5 s` and `clock_sync_locked`, `GET /control/status` reports remaining holdoff per `(endpoint, sysid)` vehicle (`vehicle_id`, `entity_id`, `endpoint`, `sysid`), and afterward all actuation succeeds
