## ADDED Requirements

### Requirement: Disabled-by-default TAK client host composition and offline validation
The `bbops` host runtime (`configs/bbops.json`, `cmd/bbops`, `internal/host`) SHALL keep `internal/tak` disabled by default (`enabled: false`) with zero sockets or required certs, validate enabled TAK settings offline under `bbops -validate` without dialing TCP, decouple TAK reconnect/outage lifecycles from local HTTP/WebSocket readiness and `StartEphemeral`, and cancel active TAK sessions cleanly within `-shutdown-timeout` on shutdown.

#### Scenario: Default host boot and offline validate preserve zero-TAK baseline while enabled TAK config validates offline and shuts down cleanly
- **WHEN** `bbops` runs with default configuration (and `StartEphemeral`), runs `bbops -validate` against both disabled and valid/invalid enabled TAK configurations, and boots with TAK enabled against an unreachable `:8089` peer before context cancellation
- **THEN** default boot opens zero outbound `:8089` sockets, `-validate` accepts valid TAK settings and rejects malformed bounds/endpoints offline without dialing TCP, host readiness (`200`) and GCS WebSockets come up without waiting on the unreachable TAK Server, and context cancellation stops the TAK client loop cleanly within `-shutdown-timeout`
