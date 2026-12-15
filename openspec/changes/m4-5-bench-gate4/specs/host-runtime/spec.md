## ADDED Requirements

### Requirement: Decoupled MAVLink UDP LAN bind host, loopback HTTP default, and repeatable peer allowlist CLI overrides
`cmd/bbops` and `internal/host` SHALL provide `-mavlink-bind-host` (`PortOverrides.MAVLinkBindHost`) and repeatable single-entry `-mavlink-allow-peer` (`PortOverrides.MAVLinkAllowedPeers`, one IP or CIDR per occurrence) flags so `mavlink-ingest` binds a pinned bench LAN interface while `service-manager` HTTP and both UI WebSockets remain bound strictly to `127.0.0.1` by default (verified via actual bound socket addresses), failing closed on unpinned or normalized `/0` non-loopback UDP binds.

#### Scenario: MAVLink LAN bind flags isolate loopback HTTP and WebSocket sockets while enforcing explicit peer pinning
- **WHEN** `bbops` validates or boots with `-mavlink-bind-host 192.168.50.10 -mavlink-allow-peer 192.168.50.2` (repeating `-mavlink-allow-peer` for additional peers) versus omitting `-mavlink-allow-peer` or passing `0.0.0.0/0` or `::ffff:0.0.0.0/96`
- **THEN** the pinned invocation binds `mavlink-ingest` to `192.168.50.10` with explicit `allowed_peers` while actual bound addresses of `service-manager` HTTP, `telemetry-websocket`, and `graph-websocket` remain loopback (`127.0.0.1`), and unpinned or normalized `/0` invocations fail closed before binding listeners
