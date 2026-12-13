## ADDED Requirements

### Requirement: Optional host COP feed configuration validation, vocabulary registration, and lifecycle management
`cmd/bbops` and `internal/host` SHALL register `copvocab.Register` and `copvocab.RegisterPayloads` on every offline validation and runtime boot, support an optional `-cop-feeds <path>` CLI flag validated before listener startup to run `internal/copfeeds` inside `host.Runtime` (`Start`/`Stop`) with zero outbound pollers when omitted and zero feed credentials persisted in `ConfigManager` KV, and isolate `bbops.telemetry.>` and `/control/*` from external COP feeds.

#### Scenario: Offline validation and zero-flag boot register cop vocabularies with zero outbound pollers while valid cop-feeds ingests into ENTITY_STATES
- **WHEN** `bbops -validate` runs without `-cop-feeds` and with an invalid `-cop-feeds` file, and `host.StartEphemeral` boots with a loopback mock OGC CS API and static GeoJSON `-cop-feeds` config
- **THEN** zero-flag validation and boot start zero pollers while accepting `cop.contact.v1` upserts, invalid `-cop-feeds` files fail closed before binding listeners, and configured feeds materialize `cop.*` entities in `ENTITY_STATES` and GraphQL with `IndexingProfileSignal` and clean shutdown on `Stop`
