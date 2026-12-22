## Context

- **Zero `bblink` / Channel 1 (`cop-sync`) client inventory:** `git grep -n -i -E 'bblink|cop-sync|copenvelope'` and `git log --all -S 'bblink'`, `git log --all -S 'CopEnvelope'`, and `git log --all -S 'cop-sync'` return empty across `bbops`, confirming zero `bblink` IPC or retired Channel 1 client code exists or has ever landed.
- **Comms topology, provenance & Go doc comments (`docs/architecture/comms-topology.md:1-85`, `PROVENANCE.md:1-34`, `internal/mavlink/config.go:38-39`, `internal/uxsvocab/pack.go:99-100`):** `comms-topology.md:1-85` still specifies an `M4+` embedded Reticulum (`RNS` `:4242` / `RNode` 915 MHz LoRa) dual-stack transport and `Ed25519 <-> sysid` arbitrator. `PROVENANCE.md:21-27` lists Tier-3 prohibited sources without `boxbotix/bbstack#208`'s unmodified node-router package boundary note. `config.go:38` and `pack.go:99` still describe `mesh-supervisory` in Go comments as `0.2 Hz LoRa` / `US915 LoRa 1 Hz`.
- **Outbound MAVLink v2 UDP egress (`internal/mavlink/component.go:392-440`, `internal/mavlink/mavlink_test.go:2896-2945`, `internal/host/runtime.go:1035-1044`, `internal/copfeeds/open_nofollow_unix.go:1-67`, `internal/copfeeds/open_nofollow_other.go:1-15`, `go.mod:1-12`, `openspec/specs/uxs-control/spec.md:8-21`):** Every outbound `bbops` MAVLink v2 UDP packet (`1 Hz` GCS `#0 HEARTBEAT`, `#76 COMMAND_LONG`, `#84 SET_POSITION_TARGET_LOCAL_NED`) flows through `runtimeMAVLinkBridge.SendFrame` into `mavlink.Component.SendFrame`, which writes onto the single `*net.UDPConn` bound by `net.ListenUDP("udp", udpAddr)` in `Component.start` (`component.go:434`). No `IP_TOS` or `IPV6_TCLASS` option is set today. `golang.org/x/sys v0.50.0` is already a direct dependency (`go.mod:10`) with `//go:build unix` + `!unix` split established in `open_nofollow_{unix,other}.go`.
- **HUD `LinkTier` badge & wire contract (`ui/src/lib/uxs.ts:31-37`, `ui/src/lib/hud/view-model.ts:73-76,240-251,338-341`, `ui/src/lib/hud/view-model.test.ts:234-238`, `ui/e2e/cop-workspace.spec.ts:2907-2916`, `openspec/specs/cop-ui/spec.md:68-78`):** `uxs.ts:31-37` defines the four `0xB1` `LinkTier` tokens (`sitl-local`, `direct-bench`, `mesh-high-rate`, `mesh-supervisory`). `view-model.ts:75,249` and `cop-ui/spec.md:69,73` still map `"mesh-supervisory"` to `"LoRa 1Hz"` (`view-model.test.ts:237`), while `ControlPanel.svelte` (`cop-workspace.spec.ts:2914`) already renders `"SUPERVISORY LINK TIER (1 Hz)"`.

## Goals / Non-Goals

- **Goals:** Record zero `bblink`/Channel 1 client presence; rewrite `docs/architecture/comms-topology.md` around `bbops`'s pure-IP boundary behind the Gateworks router (`bbrouter`) and post-MVP `#65` IP / OGC CS API peer sync; add `bbstack#208`'s unmodified router-package provenance note to `PROVENANCE.md`; mark outbound MAVLink v2 UDP traffic best-effort `DSCP EF` (`0x2E` / TOS `0xB8`); rename `"LoRa 1Hz"` to `"Supervisory"` in `view-model.ts`, `view-model.test.ts`, and `cop-ui/spec.md` without changing wire `LinkTier` values; prove Go and UI mutation `detection` and green `task verify`.
- **Non-Goals:** Implementing post-MVP `#65` peer COP sync or `#123` WHEP video, changing any `0xB1` `LinkTier` wire enum value (`0..3`) or `uxs.link.tier` token, adding CLI/config DSCP flags or new dependencies, or touching gate files.

## Decisions

### Decision 1: Pure-IP Comms Topology Rewrite & Router Provenance Boundary (`docs/architecture/comms-topology.md`, `PROVENANCE.md`, `internal/mavlink/config.go`, `internal/uxsvocab/pack.go`)

- **Option 1A (Full pure-IP Gateworks router topology rewrite, `bbstack#208` provenance note, and LoRa comment cleanup — Recommended):** Document the verified zero-`bblink`/Channel-1 inventory and rewrite `docs/architecture/comms-topology.md` around `bbops` as a pure-IP endpoint behind the Gateworks node/ground router (`bbrouter`, planned `GW7200` + `GW16167` HaLow mesh primary, 5G failover sustaining `10–30 Hz` `#84` velocity teleop under `bbnav`'s `300 ms` deadman / `bbops`'s `< 250 ms` lease, local-only Wi-Fi direct connect, router `tc`/CAKE queueing across `DSCP EF` C2, `AF41` video, and best-effort HTTP / post-MVP `#65` IP + OGC CS API `-cop-feeds`, with zero Reticulum, LoRa, or multi-link arbitrator). Append `bbstack#208`'s unmodified node-router OS package boundary note to `PROVENANCE.md` Tier 3 and replace stale LoRa mentions in `config.go:38` and `pack.go:99` comments without altering identifiers, timeouts, or wire values.
  - *Cost & Blast Radius:* 2 Markdown docs + 2 Go doc-comment lines; zero runtime or wire change. *Forecloses:* Treating Reticulum/LoRa as an active `bbops` target without a new decision.
- **Option 1B (Append `PROVENANCE.md` note only, leaving `comms-topology.md` and Go comments unchanged):** Leaves `comms-topology.md` instructing contributors to build a retired Reticulum/LoRa arbitrator.
  - *Cost & Blast Radius:* 1 doc line, stale architecture docs. *Forecloses:* Aligned `M5` IP architecture documentation.
- **Adopter Seam:** Contributors treat `bbops` strictly as a plain IP/UDP + HTTP endpoint behind the router and never copy router OS packages (such as GPL-2.0 `batman-adv`) into the workspace; existing CLI invocations behave identically if operators do nothing.

### Decision 2: Best-Effort Socket-Level `DSCP EF` (`0x2E` / TOS `0xB8`) Marking on Outbound MAVLink UDP (`internal/mavlink`, `openspec/specs/uxs-control/spec.md`)

- **Option 2A (One-time best-effort socket option at `Component.start` via `SyscallConn` + `golang.org/x/sys/unix` — Recommended):** Define `DSCPEF = 0x2E` and `TOSEF = DSCPEF << 2` (`0xB8`) in `internal/mavlink` and apply best-effort socket marking on `conn` immediately after `net.ListenUDP` in `Component.start` (`dscp_unix.go` / `dscp_other.go` matching `open_nofollow_{unix,other}.go`): set `IPPROTO_IP`/`IP_TOS = 0xB8` on IPv4 sockets (`addr.Is4()`), set `IPPROTO_IPV6`/`IPV6_TCLASS = 0xB8` on IPv6 sockets (`addr.Is6()`), and also best-effort attempt `IPPROTO_IP`/`IP_TOS = 0xB8` on unspecified `::` dual-stack IPv6 sockets for IPv4-mapped peers. If no applicable family option succeeds, log a warning via `c.logger.Warn` and continue starting without error so a restricted OS/sandbox never blocks vehicle C2 or telemetry. Background HTTP, WebSocket, COP feed, and TAK sockets stay on separate unmarked TCP listeners/dialers.
  - *Cost & Blast Radius:* ~65 LOC in `internal/mavlink` + unit tests (`IP_TOS`/`IPV6_TCLASS` kernel readback + error-injection best-effort check); zero `go.mod` changes, zero new flags, zero per-packet syscalls. *Forecloses:* Per-packet DSCP variation on `:14550` (unneeded because `SendFrame` sends only `#0`, `#76`, and `#84`).
- **Option 2B (Per-packet `WriteMsgUDPAddrPort` control messages or hard-failing `Start` on `SetsockoptInt` error):** Adds per-datagram `sendmsg` cmsg overhead on `20–30 Hz` teleop or turns a container QoS permission denial into a total C2 outage.
  - *Cost & Blast Radius:* Hot-path complexity or availability hazard. *Forecloses:* Allocation-free `WriteToUDPAddrPort` egress and sandbox resilience.
- **Adopter Seam:** Outbound `#0`/`#76`/`#84` UDP packets carry `TOS / TCLASS = 0xB8` (`DSCP EF`) automatically for Gateworks `tc`/CAKE queues; hosts without `tc` or refusing `SetsockoptInt` continue operating unchanged.

### Decision 3: Rename `"LoRa 1Hz"` HUD Badge to `"Supervisory"` Preserving `0xB1` Wire Values (`ui/src/lib/hud/`, `openspec/specs/cop-ui/spec.md`)

- **Option 3A (Rename display badge label to `"Supervisory"` only — Recommended):** Change `LinkTierBadgeView["label"]` and `formatLinkTierBadge("mesh-supervisory")` in `ui/src/lib/hud/view-model.ts:75,249` (plus `view-model.test.ts:237` and `openspec/specs/cop-ui/spec.md:69,73`) from `"LoRa 1Hz"` to `"Supervisory"`, leaving all four `0xB1` `LinkTier` wire enum values (`0..3` and `"sitl-local"`, `"direct-bench"`, `"mesh-high-rate"`, `"mesh-supervisory"`), the `11_000 ms` supervisory freshness threshold, and `ControlPanel.svelte` velocity-pad collapse untouched.
  - *Cost & Blast Radius:* 2 lines in `view-model.ts`, Vitest assertions in `view-model.test.ts`, and 2 lines in `cop-ui/spec.md`. *Forecloses:* Showing `"LoRa 1Hz"` in `VehicleHud` or `AuthorityBanner`.
- **Option 3B (Rename `"mesh-supervisory"` wire/SKG enum string):** Breaks `0xB1` wire and SKG compatibility with `bbstack` `crates/bbnav/src/mavlink.rs` and violates `#122`.
  - *Cost & Blast Radius:* Cross-repo breaking schema change. *Forecloses:* Drop-in compatibility with `bbstack#208`.
- **Adopter Seam:** `VehicleHud`, `AuthorityBanner`, and `CopWorkspace` automatically render `"Supervisory"` via `formatLinkTierBadge`; wire packets and SKG triples require zero migration.

## Risks / Trade-offs

- **Router reroute / 5G failover gaps > `300 ms`:** As noted in `bbstack#208`, mesh reroutes or WAN handovers exceeding `300 ms` trip `bbnav`'s zero-velocity deadman clamp (`teleop_deadman_clamped = true`), which `comms-topology.md` documents explicitly as the safe failover behavior.
- **Unprivileged or dual-stack `IP_TOS` / `IPV6_TCLASS` differences across kernels:** macOS rejects `IP_TOS` on `AF_INET6` sockets while accepting `IPV6_TCLASS`, whereas Linux dual-stack `AF_INET6` uses `IP_TOS` for IPv4-mapped peers; Option 2A handles both cleanly under best-effort semantics.

## Migration Plan

1. Obtain approval on `proposal.md`, `design.md`, and `specs/{uxs-control,cop-ui}/spec.md` at `Hold: OPEN-Q proposal awaits owner approval`.
2. Implement Tasks 2–4, run Go (`ateam mutate`) and UI copy-typecheck-test-restore mutation checks (`detection`), `ateam test-spec`, and full `task verify`, obtain cross-provider review `APPROVE`, and archive `openspec/changes/m5-ip-comms-122` before auto-merge.

## Open Questions

None beyond proposal approval (`Author: gemini (gemini-4-carbon, medium)`).
