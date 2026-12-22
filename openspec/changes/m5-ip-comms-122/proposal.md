# Align comms topology and provenance with pure-IP Gateworks router boundary, mark outbound MAVLink UDP DSCP EF, and rename Supervisory HUD badge

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When documenting how the ground station connects to vehicles and peers, describe the application as a plain network client behind the node router across primary wireless mesh, cellular failover with deadman-clamped velocity control, local wireless direct access, and future peer situational sharing, record that the repository contains no retired inter-process sync client code, and add the provenance boundary note stating that router operating-system packages are deployed unmodified outside this workspace, rather than keeping retired mesh-daemon and sub-gigahertz radio diagrams.
- When the ground station opens its vehicle telemetry and command datagram socket, attempt each applicable address-family priority socket option once at startup, log a warning naming each option that the host operating system declines, and continue startup and outbound traffic normally, rather than suppressing partial dual-stack refusals, adding per-packet system calls or configuration flags, or failing startup when priority marking is unavailable.
- When a vehicle reports the low-rate supervisory link tier on the heads-up display and authority banner, display a generic supervisory link label while keeping all four underlying wire tier values, silence timeouts, and velocity-pad collapse rules unchanged, rather than showing the retired radio name or changing the wire contract.

Track: design (updates two capabilities under `openspec/specs/` — `uxs-control` and `cop-ui` — and configures `internal/mavlink` UDP listener startup socket marking).
Issue: #122
Author: gemini (gemini-4-carbon, medium)
Approved-by:
Judged-by: codex (gpt-6.3-astra, medium) sha256:9188b0ae4aea

## Why

In `boxbotix/bbstack#208` (owner decision 2026-12-21), MVP vehicle and ground communications pivoted to a pure-IP network handled by each node's Gateworks router (`GW7200` + `GW16167` HaLow primary, 5G failover, local-only Wi-Fi direct connect), retiring `bblink` Channel 1 (`cop-sync`), Reticulum, and LoRa. While `bbops` already has zero `bblink` or Channel 1 client code, `docs/architecture/comms-topology.md` still describes a dual-stack Reticulum + LoRa target architecture, `PROVENANCE.md` lacks the unmodified router-package boundary note from `bbstack#208`, outbound MAVLink v2 UDP C2 and heartbeat traffic does not set `DSCP EF` (`0x2E` / TOS `0xB8`) for router `tc` / CAKE prioritization ahead of video (`AF41`) and background HTTP/COP traffic, and the HUD still labels `"mesh-supervisory"` as `"LoRa 1Hz"`.

## What changes

- Record the verified zero-`bblink` / zero-Channel-1 inventory, rewrite `docs/architecture/comms-topology.md` around `bbops`'s pure-IP device boundary behind the Gateworks router (`bbrouter`: HaLow primary, 5G failover with continuous `300 ms`-deadman velocity teleop, local-only Wi-Fi direct connect, router `tc` / CAKE QoS tiers, and post-MVP `#65` IP / OGC CS API peer sync), add the unmodified node-router OS package boundary note to `PROVENANCE.md` matching `bbstack#208`, and clean up stale LoRa wording in `internal/mavlink/config.go` and `internal/uxsvocab/pack.go` comments.
- Attempt each applicable IP `DSCP EF` (`0x2E` / 8-bit TOS & Traffic Class `0xB8`) option once on `internal/mavlink.Component`'s bound UDP socket at `Start` (`IP_TOS` on IPv4, `IPV6_TCLASS` on IPv6, and both `IPV6_TCLASS` and `IP_TOS` on unspecified `::` dual-stack sockets) using `golang.org/x/sys/unix`, warning on each refusal (identifying the option) while continuing startup and outbound `#0 HEARTBEAT`, `#76 COMMAND_LONG`, and `#84 SET_POSITION_TARGET_LOCAL_NED` egress.
- Rename the `"mesh-supervisory"` `LinkTier` HUD badge label in `ui/src/lib/hud/view-model.ts`, `ui/src/lib/hud/view-model.test.ts`, and `openspec/specs/cop-ui/spec.md` from `"LoRa 1Hz"` to `"Supervisory"` while keeping all four `0xB1` `LinkTier` wire enum values (`0..3` / `sitl-local`, `direct-bench`, `mesh-high-rate`, `mesh-supervisory`) unchanged, and verify Go and UI mutation `detection` plus `task verify`.

## Capabilities and impact

Modifies `openspec/specs/uxs-control/spec.md` (outbound MAVLink v2 UDP `DSCP EF` socket marking) and `openspec/specs/cop-ui/spec.md` (`"Supervisory"` `LinkTier` badge label), updates `docs/architecture/comms-topology.md` and `PROVENANCE.md`, adds zero dependencies or CLI flags, touches zero gate files, and preserves full `0xB1` `common.xml` wire compatibility.
