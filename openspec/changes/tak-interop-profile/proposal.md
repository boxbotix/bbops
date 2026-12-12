# Qualify TAK client interoperability profile and COP integration

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When an operator connects the ground station to an external tactical server, it acts strictly as an outbound encrypted client speaking standard Cursor on Target text messages using system certificate files verified against the server identity, without hosting any server ports, enrollment services, or binary protocol upgrades derived from copyleft sources.
- When external responder tracks or map markers arrive, the host mints local-authority graph identifiers tagged with their originating network while keeping raw sender identifiers as metadata, formats shared ownship vehicle identifiers deterministically from local authority, drops inbound echoes of its own prefix, and never re-exports imported contacts.
- When incoming events carry skewed sender clocks, bursts, or expiring timestamps, the host preserves raw observation times, bounds local retention and queue sizes so noisy or failing feeds never stall vehicle control, evicts expired or overflow contacts cleanly from the graph, and displays responders at their last reported position without motion extrapolation.
- When tactical interoperability ships across upcoming slices, it stays disabled by default inside this repository without altering core graph dependencies, separating the shared contact vocabulary foundation from the receive-only client slice and the later opt-in vehicle position sharing slice.

Track: design (adds the `tak-interop` capability and extends `host-runtime` and `cop-ui` specifications).
Issue: #20
Author: gemini (gemini-4-carbon, medium)
Approved-by:

## Why

Before `M4.2` (`#17`), `M4.2b` (`#21`), and `M4.2c` (`#22`) implement external Common Operating Picture (COP) ingestion and Team Awareness Kit (TAK) connectivity, `bbops` needs an owner-approved interoperability profile selecting concrete TAK peer versions, clean-room Cursor on Target (CoT) protocol/provenance rules, mutual TLS (mTLS) credential boundaries, clock-skew and retention limits, and forward-compatible `M5` (`#65`) provenance and echo-suppression invariants.

## What changes

- Qualify outbound mTLS 1.2+ TCP (`:8089` `stdssl`) CoT v2.0 XML streaming (TAK Protocol v0, ignoring `t-x-takp-v` protobuf upgrade offers and exchanging `30 s` `t-x-c-t` XML keepalives) against off-the-shelf **TAK Server Docker `5.2`–`5.5`** and black-box **ATAK-CIV `5.2`–`5.5`**, **iTAK `2.2+`**, and **WinTAK-CIV `5.2`–`5.5`** peers using Go stdlib `crypto/tls` + `encoding/xml` and public-release MITRE CoT v2.0 / MIL-STD-2525 specifications (zero GPLv3 `ATAK-CIV`, `GoATAK`, `semlink`, or `semops` code/schema reuse).
- Specify host-only PEM certificate provisioning (`ca_file`, `cert_file`, `key_file`, offline `openssl pkcs12` conversion, strict CA + SAN `ServerName` verification), `64 KiB` event / `256`-item queue / `<= 4 Hz` batch / `512`-contact bounds, `5 m` clock-skew degradation with bounded local TTL, and `graph.mutation.delete` expiry/LRU eviction.
- Lock shared `bbops-cop` 6-part local-authority IDs (`<org>.<platform>.situational.cop.<kind>.<slug>`), `cop.provenance.network = "tak:<server-slug>"`, deterministic `bbops.<org>.<platform>.uxs.<sysid>` outbound CoT `uid`s, `bbops.` inbound echo drop, split-horizon re-export refusal, and separated `#17` -> `#21` -> `#22` dependencies.

## Capabilities and impact

Adds `tak-interop` and extends `host-runtime` and `cop-ui` deltas under `openspec/changes/tak-interop-profile/specs/` covering `internal/copvocab`, `internal/tak`, `internal/host`, `cmd/bbops`, `configs/bbops.json`, and `ui/src/lib/stores/skg.svelte.ts`. Zero TAK serving, zero new `sem*` services, zero gate-file edits, and zero changes to `M0`–`M3` `20 Hz` telemetry or actuation commitments.
