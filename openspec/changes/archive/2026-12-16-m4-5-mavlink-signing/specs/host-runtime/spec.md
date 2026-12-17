## ADDED Requirements

### Requirement: Local-only MAVLink signing key file provisioning, offline validation, and runtime secret redaction
`cmd/bbops` and `internal/host` SHALL provide CLI-only `-mavlink-signing-key-file <path>` (`host.Options.MAVLinkSigningKeyFile`) validating a regular 32-byte key file with owner-only permissions (`mode & 0o077 == 0`) offline before socket bind, keeping key bytes/paths out of `ConfigManager` KV, redacting key tokens in `host.Runtime` logs, wiring `DataDir` watermark persistence, and serving same-origin `GET /control/status`.

#### Scenario: Invalid signing key files fail offline validation before socket bind and valid keys stay redacted across logs and KV
- **WHEN** `bbops -validate` and `host.Start` evaluate missing, non-regular, 31-byte, 33-byte, and group/world-readable (`0o644`) signing key files versus a valid 32-byte `0o600` key file, and inspect runtime logs, formatted errors, `ConfigManager` KV, and `GET /control/status` Host/Origin checks
- **THEN** every invalid or overly permissive key file fails closed before binding any listener, the valid 32-byte `0o600` key enables signed `mavlink-ingest` with durable outbound watermark persistence under `DataDir`, zero key bytes appear in logs or KV, and `GET /control/status` enforces same-origin allowlist checks
