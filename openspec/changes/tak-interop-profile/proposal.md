# Qualify TAK client interoperability profile and COP integration

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When an operator connects the ground station to an external tactical server, it acts strictly as an outbound encrypted client reading complete Cursor on Target text elements by markup structure from cited public specifications using local certificate files verified against the server identity, without hosting server ports, sending unestablished application heartbeats, or reusing copyleft code, records passed, failed with the observed result, or untested separately for each exact client and server build pair and direction, and defers external live server and client lab qualification to a tracked follow-up issue while disclosing every unexecuted pair as untested so delivery slices close on full loopback encrypted verification.
- When external positional messages arrive, the host mints one stable source-scoped local-authority graph contact identifier per sender while storing the raw sender identifier in external-identifier metadata and current responder or generic-marker classification in a contact-type attribute, omits only values matching the documented unknown sentinel by exact numeric equality independently for altitude, horizontal error, and vertical error so smaller and larger valid values are kept, drops control payloads, formats shared ownship vehicle identifiers deterministically from local authority, drops inbound echoes of its own prefix, and never re-exports imported contacts.
- When incoming events carry skewed sender clocks, clock corrections, bursts, or expiring timestamps, the host preserves raw observation times, separates accepting a corrected timestamp from whether that observation is currently unexpired or already stale on arrival, bounds local retention and queue sizes under a fixed contact cap that deletes expired and earliest-expiring overflow contacts through the public revision-fenced graph deletion interface so noisy feeds never stall vehicle control, and displays responders at their last reported position without motion extrapolation.
- When tactical interoperability ships across upcoming slices, it stays disabled by default inside this repository without altering core graph dependencies, separating the shared contact vocabulary foundation from the receive-only client slice and the later opt-in vehicle position sharing slice.

Track: design (adds the `tak-interop` capability and extends `host-runtime` and `cop-ui` specifications).
Issue: #20
Author: gemini (gemini-4-carbon, medium)
Approved-by:
Judged-by: claude (claude-opus-5-5, medium) sha256:ebe50399d393

## Why

Before `M4.2` (`#17`), `M4.2b` (`#21`), and `M4.2c` (`#22`) implement external Common Operating Picture (COP) ingestion and Team Awareness Kit (TAK) connectivity, `bbops` needs an approved candidate interoperability profile naming exact target builds, clean-room Cursor on Target (CoT) specification revisions, mutual TLS (mTLS) credential boundaries, clock-skew and retention limits, and forward-compatible `M5` (`#65`) provenance and echo-suppression invariants.

## What changes

- Select candidate CoT v2.0 UTF-8 XML over outbound mTLS 1.2+ TCP (`:8089` `stdssl`) derived from MITRE Case `#06-0249` / DTIC `ADA637348` (`event.xsd` v2.0, `_contact.xsd`, `_track.xsd`), MIL-STD-2525C/D atoms, and Go `1.26` stdlib `crypto/tls` + `encoding/xml` (recognizing complete `<event>` elements by XML element boundaries under a streaming `64 KiB` cap; zero GPLv3/AGPLv3 `ATAK-CIV`, `GoATAK`, `semlink`, or `semops` source read or reuse; zero unestablished CoT heartbeats), targeting candidate builds **TAK Server Docker `5.3-RELEASE-24`**, **ATAK-CIV `5.3.0`**, **WinTAK-CIV `5.3.0`**, and **iTAK `2.2.0`**, recording `passed`, `failed` (with the observed result), or `untested` per exact pair and direction in `docs/TAK_LAB_QUALIFICATION.md`; per owner decision, live OTS lab qualification for both `#21` (`receive`) and `#22` (`outbound sharing`) is deferred to tracked follow-up issue `#98` with all unexecuted pairs disclosed as `untested`, allowing `#21` and `#22` to close on full loopback mTLS, fuzz, reference-model, mutation, and `task verify` evidence.
- Specify host-only PEM certificate provisioning (`ca_file`, `cert_file`, `key_file`, offline `openssl pkcs12` conversion, strict CA + SAN `ServerName` verification), `64 KiB` event / `256`-item queue / `<= 4 Hz` batch / fixed `512`-contact bounds, `5 m` clock-skew `degraded` clamping with timely clock-correction acceptance that sets `live` only when `received < expires` and `stale` when `received >= expires`, independent exact-equality MITRE `9999999.0` unknown-sentinel omission per `<point>` field (`hae`, `ce`, `le`), and revision-fenced `projection.MutationClient.Delete` expiry and earliest-expiry overflow eviction.
- Lock shared `bbops-cop` 6-part local-authority IDs (`<org>.<platform>.situational.cop.contact.<slug>`), `cop.contact.type` (`"responder"` vs generic `"marker"`) updates on that fixed contact identity, `cop.provenance.network = "tak:<server-slug>"`, `cop.provenance.external-id = <raw CoT uid>`, deterministic `bbops.<org>.<platform>.uxs.<sysid>` outbound CoT `uid`s, `bbops.` inbound echo drop, split-horizon re-export refusal, and separated `#17` -> `#21` -> `#22` dependencies.

## Capabilities and impact

Adds `tak-interop` and extends `host-runtime` and `cop-ui` deltas under `openspec/changes/tak-interop-profile/specs/` covering `internal/copvocab`, `internal/tak`, `internal/host`, `cmd/bbops`, `configs/bbops.json`, and `ui/src/lib/stores/skg.svelte.ts`. Zero TAK serving, zero new `sem*` services, zero gate-file edits, and zero changes to `M0`–`M3` `20 Hz` telemetry or actuation commitments.
