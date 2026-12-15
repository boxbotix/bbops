## ADDED Requirements

### Requirement: Decoupled MAVLink UDP LAN bind host and explicit peer allowlist CLI overrides
`cmd/bbops` and `internal/host` SHALL provide `-mavlink-bind-host` (`PortOverrides.MAVLinkBindHost`) and repeatable/comma-separated `-mavlink-allow-peer` (`PortOverrides.MAVLinkAllowedPeers`) flags so `mavlink-ingest` can bind a bench LAN interface pinned to explicit peer IPs/CIDRs while HTTP and both UI WebSockets stay on `127.0.0.1` by default, failing closed before bind when a non-loopback UDP bind omits explicit non-`/0` `allowed_peers`.

#### Scenario: MAVLink LAN bind flags isolate loopback UI listeners while enforcing explicit peer pinning
- **WHEN** `bbops` validates or boots with `-mavlink-bind-host 192.168.50.10 -mavlink-allow-peer 192.168.50.2` versus `-mavlink-bind-host 192.168.50.10` with no `-mavlink-allow-peer` or with `0.0.0.0/0`
- **THEN** the pinned invocation binds `mavlink-ingest` to `192.168.50.10` with `allowed_peers: ["192.168.50.2"]` while keeping HTTP and both UI WebSockets on `127.0.0.1`, and the unpinned or `/0` invocations fail closed before binding listeners
