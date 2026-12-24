## ADDED Requirements

### Requirement: Configurable station MAVLink signing link_id and outbound GCS sysid offline validation
`cmd/bbops`, `internal/host`, `internal/mavlink`, and `internal/control` SHALL support configurable station MAVLink v2 signing `link_id` (`-mavlink-signing-link-id <0..255>` and `mavlink-ingest` `signing_link_id`, default `1`) and outbound GCS `sysid` (`-mavlink-gcs-sysid <1..255>` and `mavlink-ingest` `gcs_sysid`, default `255`), validating bounds offline in `-validate` and `host.Start`, stamping outbound `#0/#76/#84` frames, matching `#77` `TargetSystem`, and isolating watermark keys.

#### Scenario: Station signing link_id and outbound gcs_sysid flags validate bounds offline and stamp outbound signed C2 without watermark collisions
- **WHEN** `bbops -validate` and `host.Start` evaluate default omission, link-only `-mavlink-signing-link-id 0`, paired `-mavlink-gcs-sysid 250 -mavlink-signing-link-id 7` (plus `-config` JSON equivalents), and out-of-range `-mavlink-gcs-sysid 0`/`256` or `-mavlink-signing-link-id -1`/`256`, then send signed `#0`/`#76`/`#84` frames answered by `#77 COMMAND_ACK`
- **THEN** out-of-range or malformed flags and config values fail closed offline before binding listeners, while default `gcs_sysid = 255` preserves `<fingerprint>:<link_id>` watermark keys and non-default `gcs_sysid` isolates `<fingerprint>:<link_id>:sys<gcs_sysid>`
- **AND** outbound frames stamp `(SystemID, LinkID)` of `(255, 1)` for omission, `(255, 0)` for link-only zero, and `(250, 7)` for the paired override, correlating `#77 COMMAND_ACK` targeting the effective station `SystemID` (`255`, `255`, and `250` respectively) to `confirmed` or `rejected` in each case
