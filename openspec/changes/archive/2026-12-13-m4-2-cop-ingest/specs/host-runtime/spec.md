## ADDED Requirements

### Requirement: Optional host COP feed configuration validation, vocabulary registration, and lifecycle management
`cmd/bbops` and `internal/host` SHALL register `copvocab.Register` and `copvocab.RegisterPayloads` on every offline validation and runtime boot, support an optional `-cop-feeds <path>` CLI flag validated before listener startup to run `internal/copfeeds` inside `host.Runtime` (`Start`/`Stop`) with zero outbound pollers when omitted and zero feed credentials persisted in `ConfigManager` KV, and isolate `bbops.telemetry.>` and `/control/*` from external COP feeds.

#### Scenario: Offline validation, zero-flag boot, and configured cop-feeds lifecycle enforce clean isolation and ENTITY_STATES materialization
- **WHEN** `bbops -validate` runs without `-cop-feeds` and with an invalid `-cop-feeds` file, `host.StartEphemeral` performs a zero-flag boot (with no `-cop-feeds`) and receives a direct `cop.contact.v1` upsert, and `host.StartEphemeral` boots with a loopback mock OGC CS API and static GeoJSON `-cop-feeds` config
- **THEN** zero-flag `-validate` and zero-flag boot succeed with zero outbound pollers while materializing direct `cop.contact.v1` upserts, invalid `-cop-feeds` files fail closed before binding listeners, and configured feeds materialize `cop.*` entities in `ENTITY_STATES` and GraphQL with `IndexingProfileSignal` and clean shutdown on `Stop`
