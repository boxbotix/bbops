## MODIFIED Requirements

### Requirement: Pin-on-admission MAVLink v2 UDP command egress and 1 Hz GCS liveness
`internal/mavlink` and `internal/control` SHALL pin each `0xB1` peer `netip.AddrPort` (`sysid 1..=254`, `compid = 1`, `allowed_peers`-gated) on `#0 HEARTBEAT` until `link_lost`, attempt each applicable `DSCP EF` (`0x2E` / TOS `0xB8`) option once at UDP startup (warning per refusal without failing), send `#0`, `#76`, and `#84` frames strictly to that pinned peer, emit `1 Hz` GCS `#0 HEARTBEAT` (`MAV_TYPE_GCS = 6`, `sysid = 255`) while active, and decode `#77 COMMAND_ACK` from the pinned peer.

#### Scenario: Spoofed UDP sender claiming an admitted sysid cannot redirect outbound actuation
- **WHEN** `sysid = 1` is admitted from peer endpoint `A` (`0xB1` `#0 HEARTBEAT`) and while `sysid = 1` remains live (`!linkLost`), a second UDP socket `B != A` sends a valid `0xB1` packet claiming `sysid = 1`, followed by an operator `#76` or `#84` transmission
- **THEN** `bbops` rejects socket `B`'s datagram without mutating `VehicleSnapshot`, refreshing freshness, or redirecting `sysid = 1`'s TX target, and transmits outbound MAVLink v2 frames strictly to `A` (allowing peer re-binding only on a valid `0xB1` `#0 HEARTBEAT` after `link_lost`)

#### Scenario: Active operator control emits 1 Hz GCS HEARTBEAT and stops when idle
- **WHEN** an operator engages teleop or dispatches a discrete `#76` command for an admitted `sysid` across multiple `1 s` ticks and subsequently disengages/completes with zero active sessions
- **THEN** `bbops` transmits `1 Hz` MAVLink v2 `#0 HEARTBEAT` frames (`MAV_TYPE_GCS = 6`, `custom_mode = 0`, `sysid = 255`) to active peer(s) while engaged and halts outbound GCS heartbeats once idle

#### Scenario: MAVLink UDP egress socket applies best-effort DSCP EF marking and warns on each refused option without blocking startup
- **WHEN** `internal/mavlink.Component` binds its MAVLink v2 UDP socket (across IPv4, IPv6, and unspecified `::` dual-stack endpoints where supported) and transmits outbound `#0 HEARTBEAT`, `#76 COMMAND_LONG`, and `#84 SET_POSITION_TARGET_LOCAL_NED` datagrams, and separately when a dual-stack partial refusal or a total refusal occurs on the socket QoS setter
- **THEN** the bound socket attempts each applicable 8-bit TOS / Traffic Class `0xB8` (`DSCP EF` `0x2E`, ECN `0b00`) option once at startup, logs a warning identifying each refused option (both on partial dual-stack refusal and total refusal), and allows `Component.Start` and `SendFrame` egress to succeed normally
