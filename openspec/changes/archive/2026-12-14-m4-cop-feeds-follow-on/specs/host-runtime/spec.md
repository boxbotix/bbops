## ADDED Requirements

### Requirement: Host COP feed secret redaction and fault isolation from GCS and TAK
`internal/host` SHALL wire `copfeeds.Config.SecretStrings()` into the runtime redacting logger and SHALL isolate offline, erroring, malformed, or oversized optional `-cop-feeds` adapters so they never block readiness (`200`), impair `20 Hz` `0xB1` MAVLink GCS telemetry (`WS #1`/`WS #2`), or disrupt mTLS TAK receive and opt-in vehicle sharing.

#### Scenario: Offline and failing optional COP feeds redact secrets and leave live GCS telemetry and TAK receive/sharing unimpaired
- **WHEN** `host.StartEphemeral` boots with failing optional COP feeds (unreachable loopback port, HTTP `500`, malformed JSON, oversized body, and `header_env` credentials) alongside a live synthetic `0xB1` MAVLink v2 vehicle and a live loopback mTLS TAK mock server with opt-in sharing enabled
- **THEN** readiness reaches `200`, `WS #1` delivers `0xB1` telemetry with zero COP frames, `ENTITY_STATES` / GraphQL materialize the vehicle and inbound TAK responder while outbound TAK sharing emits CoT XML, `FeedStatuses` reports honest `offline`/`stale` status with zero leaked secrets, and `Runtime.Stop` exits cleanly
