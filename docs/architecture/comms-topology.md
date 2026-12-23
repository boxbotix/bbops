# `bbops` Pure-IP Comms Topology: MAVLink v2 (`0xB1`) UDP & Gateworks Router Boundary

`bbops` serves as both the **Engineering / Tactical Ground Control Station (GCS)** and **Multi-Domain Common Operating Picture (COP)** for `Quadcopter`, `Rover`, and `SurfaceBoat` vehicles. Following `boxbotix/bbstack#208` (owner decision 2026-12-21), MVP vehicle and ground communications operate over a **pure-IP network** handled by each node's router tier (`bbrouter`), so `bbops` runs strictly as a plain IP/UDP and HTTP application with zero Reticulum, LoRa, or mesh-routing logic.

> [!IMPORTANT]
> **Verified `bblink` Inventory & Pure-IP Boundary (`M5` / `#122`)**
> - **Zero retired `bblink` / Channel 1 client code:** Repository and git-history inspection across `cmd/`, `internal/`, and `ui/` confirms `bbops` contains **zero** `bblink` IPC or retired Channel 1 (`ch=0x01`, `cop-sync` / `CopEnvelope`) client code, zero Reticulum or sub-GHz LoRa adapters, and zero multi-link `Ed25519 <-> sysid` transport-arbitrator layers.
> - **Router-tier IP boundary (`bbrouter`, configured outside `bbops`):** Field IP connectivity—planned around a Gateworks `GW7200` SBC + `GW16167` HaLow primary wireless mesh, 5G cellular failover, and local-only Wi-Fi direct connect—is owned entirely by the node/ground router. `bbops` binds only standard IP sockets: MAVLink v2 (`0xFD` / `0xB1`) UDP (`:14550`, optional SHA-256 signing `#113`, outbound `DSCP EF`), local HTTP/WebSocket COP surfaces (`127.0.0.1:8080` default), optional read-only IP situational feeds (`-cop-feeds`, including OGC CS API Parts 1 & 2), and optional mTLS TAK (`internal/tak`).

---

## 1. Pure-IP Dataflow (`bbnav` ↔ `bbrouter` IP Network ↔ `bbops`)

```mermaid
flowchart TB
    subgraph Vehicle ["Vehicle Companion (CM5 bbnav or Local bbsim SITL)"]
        STATE["Canonical Vehicle State & 4-State CommandMux"]
        MAV_V["MAVLink v2 (0xFD / 0xB1) UDP Endpoint (:14550, Optional SHA-256 Signing)"]
        VID_V["Live Video Stream (RTP / H.265 / WHEP, DSCP AF41 — Bypasses SKG)"]

        STATE <--> MAV_V
    end

    subgraph Router ["Node & Ground IP Router Tier (bbrouter — Planned GW7200 + GW16167, Outside Workspace)"]
        CARRIERS["IP Carriers: HaLow Mesh Primary | 5G Failover | Local-Only Wi-Fi Direct Connect"]
        QOS["Linux tc / CAKE Priority Queues: DSCP EF (C2) > DSCP AF41 (Video) > Default (COP / HTTP)"]

        CARRIERS --- QOS
    end

    subgraph Ground ["Ground Tier: bbops Host, Peer Feeds & Black-Box Bench Tooling"]
        QGC["External MAVLink Bench Peers (QGC / MAVSDK on Separate UDP Fan-Out Port)"]

        subgraph BBOPS ["bbops Standalone Go Host & Svelte 5 COP/GCS"]
            MAV_G["internal/mavlink (:14550 UDP, Pinned allowed_peers, Outbound DSCP EF 0x2E / TOS 0xB8)"]
            CTRL["internal/control (< 250 ms #84 Velocity Lease, ADR-111 Non-Retrying #76 -> #77, 1 Hz GCS #0)"]
            LANES["3-Lane Hybrid SKG Split: Lane 1 20 Hz WS #1 | Lane 2 1-5 Hz ENTITY_STATES WS #2 | Lane 3 Instant Edges"]
            FEEDS["IP Situational & Peer Sharing: -cop-feeds (OGC CS API / ADS-B / AIS / GeoJSON), Opt-In mTLS TAK, Post-MVP #65 Peer Sync"]
            COP_UI["Svelte 5 COP/GCS Workspaces, P1-P4 Authority Banner, Supervisory Collapse & Video Surface"]

            MAV_G <--> CTRL
            MAV_G --> LANES
            FEEDS --> LANES
            CTRL <--> COP_UI
            LANES <--> COP_UI
        end
    end

    MAV_V <===>|"Bench Fan-Out UDP (common.xml)"| QGC
    MAV_V <===>|"IP/UDP :14550 (Loopback SITL, Wired Bench, or via bbrouter)"| Router
    Router <===>|"DSCP EF Outbound C2 & 0xB1 Telemetry"| MAV_G
    VID_V -.->|"DSCP AF41 Direct IP Video (#123)"| Router
    Router -.->|"WHEP / Browser Media Stream"| COP_UI
```

---

## 2. Traffic Classes, Router Carriers & QoS Rules

| Traffic Class | `bbops` IP Boundary & Protocol | Router Carrier & QoS Behavior (`bbrouter`) | Operational Invariant |
| :--- | :--- | :--- | :--- |
| **Environment & `0xB1` `LinkTier` (`0..3`)** | Single clean-room MAVLink v2 (`0xFD` / `0xB1`) `DatagramTransport` UDP socket (`127.0.0.1:14550` default; `-mavlink-bind-host` + repeatable `-mavlink-allow-peer` for LAN/router interfaces). All four `0xB1` `LinkTier` wire enum values remain intact: `sitl-local` (`SITL`), `direct-bench` (`Bench`), `mesh-high-rate` (`HaLow 30Hz`), and `mesh-supervisory` (`Supervisory`). | Local loopback (`bbsim`), wired bench / local-only Wi-Fi direct connect, planned `GW7200` + `GW16167` HaLow primary mesh, and 5G cellular failover. | `bbops` sees only standard IP/UDP endpoints (`netip.AddrPort` + `sysid 1..=254`, `compid = 1`) materialized per canonical bijective `(endpoint, sysid)` key `<vkey>` as `<org>.<platform>.robotics.uxs.vehicle.<vkey>` (`#114`). |
| **High-Rate Attitude & Kinematics** | `20–50 Hz` `#31 ATTITUDE_QUATERNION`, `#32 LOCAL_POSITION_NED`, `#33 GLOBAL_POSITION_INT`, `#0 HEARTBEAT`, `#1 SYS_STATUS`, and `#253 STATUSTEXT` split across Lane 1 (`20 Hz` WS #1), Lane 2 (`1–5 Hz` `ENTITY_STATES` WS #2), and Lane 3 (instant edge events + urgent SKG flush). | Forwarded transparently as IP/UDP datagrams across bench Ethernet, local Wi-Fi, HaLow mesh, or 5G failover (`3 s` default silence timeout; `10 s` on `mesh-supervisory`). | Keeps body-to-NED quaternion and 22-predicate `uxs.vehicle.v1` semantics identical across SITL, bench, HaLow, and 5G without secondary mesh daemons. |
| **Velocity Teleop Leases & Discrete C2** | `10–30 Hz` `#84 SET_POSITION_TARGET_LOCAL_NED` velocity + `yaw_rate` (`< 250 ms` `bbops` server lease ahead of `bbnav`'s `300 ms` deadman), ADR-111 non-retrying `#76 COMMAND_LONG` -> `#77 COMMAND_ACK`, and `1 Hz` GCS `#0 HEARTBEAT` (`MAV_TYPE_GCS = 6`, configurable `-mavlink-gcs-sysid` defaulting to `255` and `-mavlink-signing-link-id` defaulting to `1`), marked best-effort **`DSCP EF` (`0x2E` / TOS `0xB8`)** at UDP socket startup. | Intended for the planned router's highest `tc` / CAKE latency queue ahead of video and bulk IP traffic when the host OS honors `DSCP EF` socket marking and `bbrouter` queueing is configured. Continuous `300 ms`-deadman velocity teleop runs across bench, HaLow primary, and 5G failover; on `mesh-supervisory`, `ControlPanel.svelte` collapses the velocity pad to discrete `#76` supervisory actions. | Spring-centered controller sticks always command **velocity** (`0,0` = active hover/station-keep). When `DSCP EF` marking is refused by the host OS or router queueing is unconfigured, traffic shares best-effort IP forwarding safely: any congestion, mesh reroute, or 5G handover gap exceeding `300 ms` trips `bbnav`'s zero-velocity deadman clamp (`teleop_deadman_clamped = true`). |
| **Real-Time Video (`#123`)** | Never inside MAVLink or JetStream/`ENTITY_STATES`; delivered over IP via WHEP / WebRTC directly to the browser video surface (`#18` optics shaders). | Intended to carry `DSCP AF41` at the video sender so configured `bbrouter` `tc` / CAKE queues schedule video below `DSCP EF` vehicle C2 and above best-effort background HTTP/COP traffic. | Targets low-jitter C2 priority under video load when marks are honored and router queues are configured; if unmarked or unqueued, `bbnav`'s `300 ms` deadman clamp remains the safety boundary. |
| **Situational Feeds & Peer COP Sync** | Read-only external contacts and viewsheds ingest over HTTP/HTTPS via `-cop-feeds` (`internal/copfeeds`, including OGC CS API Parts 1 & 2, ADS-B, AIS, weather, and static GeoJSON) plus opt-in mTLS TAK (`internal/tak`). Bilateral `bbops` peer sync runs over IP in post-MVP `#65` (never retired `bblink` Channel 1). | Unmarked best-effort TCP/HTTP (`DSCP CS0` / `0x00`) on separate host sockets, rate-bounded (`>= 250 ms` poll floor, `<= 4 MiB` HTTP cap) and fault-isolated from `:14550` UDP. | Separate TCP/HTTP sockets, poll/body bounds, and strict entity-type guards keep external contacts out of `/control/*` actuation selectors, and configured `bbrouter` `tc` / CAKE queues schedule unmarked COP/HTTP traffic behind `DSCP EF`-marked vehicle C2 when host socket marks are honored. |

---

## 3. `bbops` Architectural Guardrails & Spec Invariants

1. **Sealed 9-Message `0xB1` `common.xml` Contract & SHA-256 Signing (`internal/mavcodec`, `internal/mavlink`, `PROVENANCE.md`):**
   `bbops` restricts its MAVLink v2 (`0xFD`) wire surface strictly to MIT `minimal.xml` + `common.xml` message IDs `#0 HEARTBEAT` (`[31:24] = 0xB1`, `MAV_AUTOPILOT_GENERIC = 0`), `#1 SYS_STATUS`, `#31 ATTITUDE_QUATERNION`, `#32 LOCAL_POSITION_NED`, `#33 GLOBAL_POSITION_INT`, `#76 COMMAND_LONG`, `#77 COMMAND_ACK`, `#84 SET_POSITION_TARGET_LOCAL_NED`, and `#253 STATUSTEXT`, with clean-room stdlib SHA-256 message signing (`-mavlink-signing-key-file`, `5 s` warmup holdoff, and `clock_sync_locked` gating) for authenticated LAN/router links (`#113`). Legacy Euler `#30 ATTITUDE`, `#69 MANUAL_CONTROL`, `ardupilotmega.xml`, and all Tier-3 GPLv3 flight-stack sources remain strictly prohibited.
2. **Loopback Default, Endpoint-Keyed Sessions & Best-Effort `DSCP EF` Egress (`configs/bbops.json`, `internal/mavlink`):**
   `bbops` binds `127.0.0.1:14550` by default via its internal 4-method `DatagramTransport` seam (keeping `service-manager` HTTP `:8080` and internal WebSockets `:8081`/`:8082` on loopback even when `-mavlink-bind-host` and repeatable `-mavlink-allow-peer` bind `:14550` to a bench or router interface), drops `MAV_TYPE_GCS = 6` / `custom_mode = 0` peer heartbeats, keys each admitted `(endpoint, sysid)` vehicle session by canonical `<vkey>` (`v4-...` / `v6-...`, `MaxVehicleSessions = 512`), and attempts each applicable `DSCP EF` (`0x2E` / 8-bit TOS & Traffic Class `0xB8`) socket option once at UDP socket startup (warning per refused option without failing startup or egress). Co-running QGroundControl or MAVSDK on the same workstation uses a separate UDP fan-out port as a black-box `common.xml` peer.
3. **Constant 22-Predicate SKG Profile & Preserved `LinkTier` Wire Enum (`openspec/specs/mavlink-ingest/spec.md`, `openspec/specs/cop-ui/spec.md`):**
   `uxs.vehicle.v1` (`VehicleSnapshot`) emits a locked constant 22-predicate `signal` triple set (`IndexingProfileSignal`) so `graph-index` skips `PREDICATE_INDEX` rewrites after entity creation, and `ui/src/lib/hud/view-model.ts` maps the four `0xB1` `LinkTier` wire enum values (`sitl-local`, `direct-bench`, `mesh-high-rate`, `mesh-supervisory`) to `SITL`, `Bench`, `HaLow 30Hz`, and `Supervisory` without changing any wire nibble or `11 s` supervisory freshness threshold.
4. **Clean-Room & Unmodified Node-Router Package Provenance (`PROVENANCE.md`):**
   `C360Studio/semlink` and `C360Studio/semops` remain retired Tier-2 repositories and MUST NOT be imported. Router operating-system packages on `bbrouter` (including the GPL-2.0 `batman-adv` kernel module, OpenWrt `tc`/CAKE scripts, and modem drivers) are deployed unmodified on the node mesh router and are never read into, copied into, or linked with `bbops`.
