# Re-key vehicle identity by endpoint and sysid, configure station signing link_id and GCS sysid, and extract DatagramTransport seam

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When multiple simulated or network-routed vehicles report the same numeric system identifier from different network addresses and ports, identify each vehicle across telemetry streams, graph storage, operator control requests, and workspace views by a reversible combination of its network endpoint and system identifier while retiring transient session state upon eviction, keeping pending commands strictly bound to their recorded vehicle and endpoint across silence or restart without another vehicle breaking or acknowledging them, accepting legacy single-number requests only for new actions when unambiguous, and refusing ambiguous single-number control requests, rather than letting same-number vehicles overwrite or displace each other or adding extra graph schema fields.
- When an operator configures a ground station for multi-operator use, allow setting the outbound ground-station system identifier and message-signing link identifier from command-line flags or configuration with offline startup bounds checks and unchanged defaults, stamping all outbound heartbeats and commands and matching command acknowledgements to the active station identifier while isolating durable signing watermarks, rather than keeping fixed station identifiers or deferring range checks until network startup.
- When the vehicle ingest and control services read and send datagrams, route packet traffic internally through a four-method datagram transport interface that binds the priority-marked network socket at startup unless a package test injects an in-memory transport directly, with no extra factory surface or inter-process local socket client, rather than coupling vehicle tracking directly to raw socket handles or adding unused transport wrappers.

Track: design (updates four capabilities under `openspec/specs/` — `mavlink-ingest`, `uxs-control`, `host-runtime`, and `cop-ui` — and touches `cmd/bbops` / `internal/host` startup and `-validate` configuration paths).
Issue: #114
Author: gemini (gemini-4-carbon, medium)
Approved-by:
Judged-by: codex (gpt-6.3-astra, medium) sha256:ad491a69f17c

## Why

`bbops` currently keys vehicle sessions, mutexes, NATS telemetry subjects (`bbops.telemetry.<sysid>`), SKG entity IDs (`<org>.<platform>.robotics.uxs.vehicle.<sysid>`), `/control/*` request payloads, and UI stores solely by 8-bit MAVLink `sysid`, so multi-vehicle `bbnav` SITL instances or IP-routed vehicles sharing `sysid = 1` on distinct `(IP, port)` peers collide or cross-displace open commands. In addition, `internal/host/runtime.go` hardcodes outbound MAVLink v2 signing `LinkID = 1` and `control.Service` / `Tracker` hardcode `GCSSystemID = 255`, risking signing replay-watermark collisions across future multi-operator stations, while `mavlink.Component` couples datagram I/O directly to raw `*net.UDPConn` handles instead of a clean internal `DatagramTransport` seam.

## What changes

- Introduce canonical bijective `(endpoint, sysid)` vehicle keys (`v4-<a>-<b>-<c>-<d>-p<port>-s<sysid>` for IPv4 / unmapped IPv4-in-IPv6 and `v6-<32hex>[-z<zonehex>]-p<port>-s<sysid>` for pure IPv6) in `internal/uxsvocab` and `ui/src/lib/uxs.ts`, re-keying `Tracker` (`MaxVehicleSessions = 512`), `Publisher`, `Component` striped mutexes, NATS subjects (`bbops.telemetry.<vkey>`, `bbops.telemetry.events.<vkey>`), SKG `uxs.vehicle.v1` entity IDs, `internal/control` (`vehicle_id` targeting, retiring transient per-session publish/control state on eviction with generation fencing, keeping open commands isolated per vehicle key across silence/restart, and failing closed with `409 ambiguous_vehicle_sysid` on ambiguous bare-`sysid` requests), `internal/tak` candidate validation, `internal/e2eharness`, and `ui/` stores/components while preserving the constant 22-predicate `uxs.vehicle.v1` contract.
- Expose configurable station signing `link_id` (`0..=255`, default `1`, `-mavlink-signing-link-id` / `signing_link_id`) and outbound `gcs_sysid` (`1..=255`, default `255`, `-mavlink-gcs-sysid` / `gcs_sysid`) in `cmd/bbops`, `internal/host`, `internal/mavlink`, and `internal/control` with offline `-validate` bounds checks, `#77 COMMAND_ACK` effective-station target matching across `(255, 1)`, `(255, 0)`, and `(250, 7)` configurations, and non-colliding durable watermark keys.
- Use a zero-allocation 4-method `DatagramTransport` interface (`ReadDatagram`, `WriteDatagram`, `LocalAddr`, `Close`) internally in `internal/mavlink`, binding `UDPDatagramTransport` (`:14550`, preserving `#122` best-effort `DSCP EF` marking, `< 250 ms` lease / `300 ms` deadman behavior, and `#113` SHA-256 signing, with direct in-memory transport injection in package tests and zero `bblink` Unix-socket IPC client), plus end-to-end multi-vehicle same-`sysid` integration tests and Go/UI mutation `detection`.

## Capabilities and impact

Modifies `openspec/specs/{mavlink-ingest,uxs-control,host-runtime,cop-ui}/spec.md` and updates `docs/architecture/comms-topology.md`, adds zero third-party dependencies, touches zero gate files, and preserves full `0xB1` `common.xml` wire compatibility.
