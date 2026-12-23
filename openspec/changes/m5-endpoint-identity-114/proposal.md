# Re-key vehicle identity by endpoint and sysid, configure station signing link_id and GCS sysid, and extract DatagramTransport seam

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When multiple simulated or network-routed vehicles report the same numeric system identifier from different network addresses and ports, identify each vehicle across telemetry streams, graph storage, operator control requests, and workspace views by a reversible combination of its network endpoint and system identifier while still accepting legacy single-number identifiers when only one vehicle uses that number and refusing ambiguous single-number control requests when more than one vehicle shares it, rather than letting same-number vehicles overwrite each other or adding extra graph schema fields.
- When an operator configures a ground station for multi-operator use, allow setting the outbound ground-station system identifier and message-signing link identifier from command-line flags or configuration with offline startup bounds checks and unchanged defaults, stamping all outbound heartbeats and commands and matching command acknowledgements and durable signing watermarks accordingly, rather than keeping fixed station identifiers or deferring range checks until network startup.
- When the vehicle ingest and control services read and send datagrams, route packet traffic through a small in-process datagram transport interface backed by the existing priority-marked network socket implementation with an injectable transport hook for deterministic testing and no inter-process local socket client, rather than coupling vehicle tracking directly to raw network socket handles or adding unused local socket transports.

Track: design (updates four capabilities under `openspec/specs/` — `mavlink-ingest`, `uxs-control`, `host-runtime`, and `cop-ui` — and touches `cmd/bbops` / `internal/host` startup and `-validate` configuration paths).
Issue: #114
Author: gemini (gemini-4-carbon, medium)
Approved-by:

## Why

`bbops` currently keys vehicle sessions, mutexes, NATS telemetry subjects (`bbops.telemetry.<sysid>`), SKG entity IDs (`<org>.<platform>.robotics.uxs.vehicle.<sysid>`), `/control/*` request payloads, and UI stores solely by 8-bit MAVLink `sysid`, so multi-vehicle `bbnav` SITL instances or IP-routed vehicles sharing `sysid = 1` on distinct `(IP, port)` peers collide. In addition, `internal/host/runtime.go` hardcodes outbound MAVLink v2 signing `LinkID = 1` and `control.Service` / `Tracker` hardcode `GCSSystemID = 255`, risking signing replay-watermark collisions across future multi-operator stations, while `mavlink.Component` couples datagram I/O directly to raw `*net.UDPConn` handles instead of a clean Go `DatagramTransport` seam.

## What changes

- Introduce canonical bijective `(endpoint, sysid)` vehicle keys (`v4-<a>-<b>-<c>-<d>-p<port>-s<sysid>` for IPv4 / unmapped IPv4-in-IPv6 and `v6-<32hex>[-z<zonehex>]-p<port>-s<sysid>` for pure IPv6) in `internal/uxsvocab` and `ui/src/lib/uxs.ts`, re-keying `Tracker`, `Publisher`, `Component` striped mutexes, NATS subjects (`bbops.telemetry.<vkey>`, `bbops.telemetry.events.<vkey>`), SKG `uxs.vehicle.v1` entity IDs, `internal/control` (`/control/command`, `/control/teleop`, `GET /control/status` via `vehicle_id`, failing closed with `409 ambiguous_vehicle_sysid` on bare-`sysid` requests when `>= 2` admitted peers share that `sysid`), `internal/tak` candidate validation, `internal/e2eharness`, and `ui/` stores/components while preserving the constant 22-predicate `uxs.vehicle.v1` contract.
- Expose configurable station signing `link_id` (`0..=255`, default `1`, `-mavlink-signing-link-id` / `signing_link_id`) and outbound `gcs_sysid` (`1..=255`, default `255`, `-mavlink-gcs-sysid` / `gcs_sysid`) in `cmd/bbops`, `internal/host`, `internal/mavlink`, and `internal/control` with offline `-validate` bounds checks, `#77 COMMAND_ACK` target matching, and non-colliding durable watermark keys.
- Extract a zero-allocation `DatagramTransport` interface (`ReadDatagram`, `WriteDatagram`, `LocalAddr`, `Close`) in `internal/mavlink` backed by `UDPDatagramTransport` (`:14550`, preserving `#122` best-effort `DSCP EF` marking, `< 250 ms` lease / `300 ms` deadman behavior, and `#113` SHA-256 signing, with zero `bblink` Unix-socket IPC client), plus end-to-end multi-vehicle same-`sysid` integration tests and Go/UI mutation `detection`.

## Capabilities and impact

Modifies `openspec/specs/{mavlink-ingest,uxs-control,host-runtime,cop-ui}/spec.md` and updates `docs/architecture/comms-topology.md`, adds zero third-party dependencies, touches zero gate files, and preserves full `0xB1` `common.xml` wire compatibility.
