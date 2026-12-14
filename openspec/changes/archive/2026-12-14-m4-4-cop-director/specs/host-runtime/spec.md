## ADDED Requirements

### Requirement: Optional Copilot configuration validation, annotation projection wiring, and COP director HTTP routes
`cmd/bbops` and `internal/host` SHALL wire `copvocab.AnnotationProjectionContract` on every boot, validate optional `-copilot-config <path>` offline in `-validate` and `host.Start` (scrubbing secrets and storing zero credentials in KV), reserve `/cop` and `/cop/` ahead of SPA fallback (`503` pre-ready), and mount same-origin `/cop/{annotations,director/events,mcp,copilot/*}` routes isolated from `/control/*` and `bbops.telemetry.>`.

#### Scenario: Zero-flag offline boot and configured copilot validation enforce readiness gating, route reservation, and clean shutdown
- **WHEN** `bbops -validate` checks absent and invalid `-copilot-config` files, and `host.StartEphemeral` boots without `-copilot-config` while clients probe `/cop/mcp`, `/cop/annotations`, `/cop/director/events`, and `/cop/copilot/status` before readiness, after readiness, and across `Runtime.Stop`
- **THEN** invalid `-copilot-config` fails closed before listener bind, zero-flag boot starts zero outbound copilot traffic, pre-ready `/cop/*` probes return `503` without SPA fallback, post-ready routes serve annotations/MCP/SSE while copilot reports disabled, and active SSE clients disconnect cleanly on `Runtime.Stop`
