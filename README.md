# `bbops` — BoxBotix Multi-Domain Ground Control Station & Common Operating Picture

`bbops` is the clean-room, MIT-licensed **Multi-Domain Ground Control Station (GCS) and Common Operating Picture (COP)** for `Quadcopter`, `Rover`, and `SurfaceBoat` vehicles. It compiles into a single standalone Go host binary (`cmd/bbops`, embedding NATS/JetStream and [`C360Studio/semengine`](https://github.com/C360Studio/semengine) `v0.1.0-alpha.17.1` Semantic Knowledge Graph surfaces) paired with a static **SvelteKit 2 + Svelte 5 Runes + TypeScript** frontend (`ui/`).

---

## 1. Architecture & Clean-Room MIT Boundaries

### Pure-IP Comms & 3-Lane Hybrid SKG Architecture

Following the pure-IP router boundary (`#122`, [docs/architecture/comms-topology.md](docs/architecture/comms-topology.md)), field mesh and carrier failover (planned Gateworks `GW7200` + `GW16167` HaLow primary mesh, 5G failover, and local Wi-Fi direct connect) live outside `bbops` in the node/ground IP router tier (`bbrouter`). `bbops` operates strictly over standard IP/UDP and HTTP sockets with zero Reticulum, sub-GHz LoRa, or retired `bblink` IPC code:

- **Endpoint-Keyed MAVLink v2 (`0xFD` / `0xB1`) UDP Edge (`internal/mavcodec`, `internal/mavlink`):**
  - Binds `127.0.0.1:14550` by default (or a pinned bench/router interface via `-mavlink-bind-host` + repeatable `-mavlink-allow-peer`) and speaks the sealed 9-message MIT `minimal.xml` + `common.xml` `0xB1` contract (`#0 HEARTBEAT`, `#1 SYS_STATUS`, `#31 ATTITUDE_QUATERNION`, `#32 LOCAL_POSITION_NED`, `#33 GLOBAL_POSITION_INT`, `#76 COMMAND_LONG`, `#77 COMMAND_ACK`, `#84 SET_POSITION_TARGET_LOCAL_NED`, `#253 STATUSTEXT`).
  - Admits up to `512` concurrent vehicle sessions keyed bijectively by `(endpoint, sysid)` into canonical `<vkey>` tokens (`v4-<a>-<b>-<c>-<d>-p<port>-s<sysid>` or `v6-<32hex>[-z<zonehex>]-p<port>-s<sysid>`), materialized in `ENTITY_STATES` as `<org>.<platform>.robotics.uxs.vehicle.<vkey>` (`#114`; on default embedded NATS, `ConfigManager` suffixes `platform.id` to `bbops-<suffix>`).
  - Supports optional stdlib SHA-256 MAVLink v2 frame signing (`-mavlink-signing-key-file`, `-mavlink-gcs-sysid`, `-mavlink-signing-link-id`) with durable monotonic outbound watermarks, per-`(link_id, sysid, compid)` replay protection, and a `5 s` post-connect + `clock_sync_locked` motion holdoff (`#113`, `#114`), and marks outbound C2 UDP sockets best-effort `DSCP EF` (`0x2E` / TOS `0xB8`).
- **3-Lane Telemetry & SKG Split (`configs/bbops.json`, `internal/host`):**
  - **Lane 1 (`20 Hz` Kinematics):** Uncoalesced Core NATS frames on `bbops.telemetry.<vkey>` streamed over WebSocket #1 (`/ws/telemetry`, `:8081` loopback) into a latest-wins UI store with zero `20 Hz` Svelte DOM thrash.
  - **Lane 2 (`1–5 Hz` SKG State):** Constant 22-predicate `uxs.vehicle.v1` (`IndexingProfileSignal`) batches published to JetStream `entity.uxs.upsert` (`ENTITY` stream → `graph-ingest` → `ENTITY_STATES` KV `History: 1`), served via `4 Hz`-coalesced WebSocket #2 (`/ws/graph`, `:8082` loopback), `POST /graph-gateway/graphql`, and `POST /graph-gateway/search`.
  - **Lane 3 (Instant Edges):** Immediate `ControlAuthority` (`P1`–`P4`), failsafe, deadman-clamp, `STATUSTEXT`, and `link_lost`/`link_restored` events on `bbops.telemetry.events.<vkey>` paired with out-of-band SKG flushes on `#0`/`#1` state edges.
- **Guarded Non-Retrying Actuation (`internal/control`):**
  - Same-origin `POST /control/teleop` streams `< 250 ms` lease-bound `#84` velocity nudges (`LOCAL_NED` or attitude-gated `BODY_NED`) ahead of `bbnav`'s `300 ms` zero-velocity deadman clamp.
  - Same-origin `POST /control/command` executes ADR-111 non-retrying `#76 COMMAND_LONG` → `#77 COMMAND_ACK` transitions (`pending -> confirmed | rejected | commit_unknown | preempted`) with synchronous revocation on `P1 DirectCrsfOverride` or `P4 McuFailsafe`.
- **Direct Browser WHEP WebRTC Video & Situational Feeds (`#123`, `-cop-feeds`, `-tak-config`):**
  - Optional `-video-config` exposes read-only `GET /video/streams` discovery so the browser negotiates zero-dependency `RTCPeerConnection` (`recvonly`) WHEP video directly against configured gateways (zero Go media transcoding/relay and zero JetStream video traffic), filtered inside `.viewport-surface` by WebGL2 sensor optics (`normal`, `nvg`, `flir`, `noir`) beneath invariant safety HUD colors.
  - Optional `-cop-feeds` (OGC CS API Parts 1 & 2, ADS-B, AIS, weather, static GeoJSON) and `-tak-config` (outbound mTLS CoT v2.0 XML on `:8089`) ingest `cop.*` contacts into `ENTITY_STATES` strictly isolated from `commandableVehicles` and `/control/*`.

### Clean-Room MIT Provenance ([PROVENANCE.md](PROVENANCE.md))

`bbops` is licensed under the [MIT License](LICENSE). All contributors and coding agents enforce strict clean-room rules ([PROVENANCE.md](PROVENANCE.md), [THIRD_PARTY_NOTICES](THIRD_PARTY_NOTICES)):

- **Tier 1 (Permitted Permissive Sources):** `C360Studio/semengine` (MIT), `C360Studio/semboids` (MIT), `C360Studio/semstreams-ui` (MIT), `C360Studio/ateam` (MIT), `boxbotix/bbstack` (Apache-2.0 OR MIT), MIT `mavlink/mavlink` (`minimal.xml` + `common.xml` only), and `bluenviron/gomavlib/v3` (MIT, restricted strictly to `common`).
- **Tier 2 (Retired — Do Not Import):** Zero imports or migrations from `C360Studio/semlink` or legacy `C360Studio/semops`.
- **Tier 3 (Strictly Prohibited — Zero-Read / Zero-Context):** Zero reads, searches, imports, or translations from GPLv3 flight-stack repositories (`ArduPilot/ardupilot`, `betaflight/betaflight`, `iNavFlight/inav`, `cleanflight/cleanflight`) or vendor `ardupilotmega.xml`. Automated dependency tests in `internal/mavcodec` fail closed on any prohibited module or dialect import. Node-router OS packages on `bbrouter` (such as `batman-adv` and OpenWrt `tc`/CAKE) run unmodified outside this workspace.

---

## 2. Build & Test Prerequisites

### Required Toolchain

- **Go `1.26.12+`** (`go.mod`; `GOTOOLCHAIN=auto` downloads matching point releases automatically)
- **Node.js `22.13+` LTS (or `24+`) and `npm`** (satisfies locked Vite `>=22.12.0` and ESLint `^22.13.0 || >=24` engines; installs `ui/` dependencies via `npm --prefix ui ci`)
- **`task` (`go-task` v3, e.g. `v3.51.1`):**
  ```sh
  GOTOOLCHAIN=auto go install github.com/go-task/task/v3/cmd/task@v3.51.1
  ```

### Additional Tooling for Full `task verify` Gates

To run the complete local CI gate (`task verify`), also install:

```sh
npm --prefix ui ci
npx --prefix ui playwright install chromium
GOTOOLCHAIN=auto go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0
GOTOOLCHAIN=auto go install github.com/c360studio/ateam/cmd/ateam@v0.7.0
npm install --global @fission-ai/openspec@1.7.0
```

### Common `task` Targets

| Command | Description |
| :--- | :--- |
| `task build` | Build static Svelte 5 UI (`ui/build`) and standalone `./bin/bbops` host binary. |
| `task test` | Run Go unit/integration tests (`-race`) and Vitest UI unit tests. |
| `task test:e2e` | Build `ui/build` + ephemeral Go E2E harness and run headless Chromium Playwright suite. |
| `task lint` | Run `go vet`, `golangci-lint`, `svelte-check`, and `eslint --max-warnings 0`. |
| `task fmt:check` | Check `gofmt`, `go mod tidy -diff`, and Prettier formatting. |
| `task verify` | Run every Definition of Done gate (`fmt:check`, `lint`, `test`, `test:e2e`, `spec:check`, `test:spec`, `doctor`) on a clean tree. |
| `task tiles:fetch` | Fetch regional street-level vector basemap and `terrarium` DEM `.pmtiles` extracts into `.bbops/tiles` via external `pmtiles` CLI ([docs/TILES.md](docs/TILES.md)). |
| `task demo:mock-sitl` | Launch unmodified `bbops` (passing `-tiles-dir .bbops/tiles` when present) and pure-Go synthetic `0xB1` MAVLink v2 swarm (`VEHICLES=3 HZ=20`). |
| `task demo:sitl` | Launch unmodified `bbops` (passing `-tiles-dir .bbops/tiles` when present), discovery bridge, and live `boxbotix/bbstack` `bbnav sitl` (`BBSTACK_DIR=/path/to/bbstack`). |
| `task soak` | Run 65-second 20-vehicle × 20 Hz SKG/WebSocket soak qualification (`1 Hz -> 5 Hz` live SKG dial). |

---

## 3. `bbops` CLI Flag Summary

Validate any combination of flags and config files offline (without opening NATS, HTTP, or UDP sockets) by passing `-validate`:

```sh
./bin/bbops -validate
```

| Flag | Default | Purpose |
| :--- | :--- | :--- |
| `-version` | `false` | Print `bbops <version> (<commit>)` to stdout and exit `0`. |
| `-validate` | `false` | Validate SemEngine composition and all supplied config/key/tile paths offline without binding listeners. |
| `-config <path>` | *(embedded `configs/bbops.json`)* | Path to custom SemEngine flow JSON configuration. |
| `-data-dir <dir>` | `.bbops/data` | Embedded NATS JetStream storage directory (also stores `mavlink-signing-watermark.json` when signing is enabled). |
| `-nats-url <url>` | *(empty — embedded NATS)* | Connect to an external NATS + JetStream server instead of starting embedded NATS. |
| `-ui-dir <dir>` | `ui/build` | Compiled SvelteKit static UI asset directory served at `/`. |
| `-http-port <port>` | `8080` (`0` keeps config) | Override `service-manager` HTTP front-door port (`1024..65535`; serves UI, `/ws/*`, `/control/*`, `/cop/*`, `/video/streams`, `/tiles/*`, `/graph-gateway/*`). |
| `-telemetry-ws-port <port>` | `8081` (`0` keeps config) | Override internal Lane 1 `output/websocket` port (`1024..65535`, loopback by default). |
| `-graph-ws-port <port>` | `8082` (`0` keeps config) | Override internal Lane 2 `ENTITY_STATES` `output/websocket` port (`1024..65535`, loopback by default). |
| `-metrics-port <port>` | *(disabled; `<0` disables)* | Enable and bind Prometheus `/metrics` on `<port>` (`1024..65535`). |
| `-bind-host <host>` | *(config `127.0.0.1`)* | Override bind host across `telemetry-websocket`, `graph-websocket`, and `mavlink-ingest` UDP. |
| `-allowed-host <host>` | *(loopback + WS hosts)* | Repeatable hostname or IP (no `:port`) added to the DNS-rebinding `Host`/`Origin` allowlist for `/control/*`, `/cop/*`, `/video/*`, and `/ws/*`. |
| `-mavlink-udp-port <port>` | `14550` (`<0` disables) | Override `mavlink-ingest` MAVLink v2 UDP port (`1024..65535`). |
| `-mavlink-bind-host <host>` | *(config `127.0.0.1`)* | Override **only** the MAVLink v2 UDP bind host while keeping HTTP (`:8080`) and WebSockets (`:8081`, `:8082`) on `127.0.0.1`. Requires `-mavlink-allow-peer` on non-loopback binds. |
| `-mavlink-allow-peer <ip\|cidr>` | *(loopback on `127.0.0.1`)* | Repeatable allowed MAVLink UDP peer IP or non-`/0` CIDR (one entry per flag; catch-all `0.0.0.0/0`, `::/0`, and `::ffff:0.0.0.0/96` fail closed). |
| `-mavlink-gcs-sysid <1..255>` | `255` | Station outbound MAVLink `SystemID` stamped on `#0 HEARTBEAT`, `#76 COMMAND_LONG`, and `#84` teleop frames (and matched on inbound `#77 COMMAND_ACK`). |
| `-mavlink-signing-link-id <0..255>` | `1` | Station outbound MAVLink v2 SHA-256 signing `link_id` (`#114`). |
| `-mavlink-signing-key-file <path>` | *(unsigned)* | Path to regular 32-byte owner-only (`mode & 0o077 == 0`; `0600` recommended, `0400` also accepted) raw MAVLink v2 SHA-256 signing key file (`#113`; never persisted in KV or echoed in logs). |
| `-video-config <path>` | *(empty — `{"streams":[]}`)* | Optional JSON config (`<= 1 MiB`) mapping unique canonical `<vkey>` (`vehicle_id` from `GET /control/status`) or unambiguous bare `<sysid>` vehicle targets to credential/query/fragment-free `http(s)://` `whep_url` endpoints (`allowed_origins` required for non-loopback origins; do not use 6-part entity IDs in `-video-config`, because startup compares declared and `ConfigManager`-suffixed `platform.id` authorities; `#123`). |
| `-cop-feeds <path>` | *(disabled)* | Optional JSON config for external OGC CS API, ADS-B (`dump1090`/OpenSky), AIS, weather, and static GeoJSON feeds ([docs/COP_FEEDS.md](docs/COP_FEEDS.md)). |
| `-tak-config <path>` | *(disabled)* | Optional JSON config for outbound `:8089` mTLS CoT v2.0 XML TAK receive and opt-in vehicle position sharing ([docs/TAK_LAB_QUALIFICATION.md](docs/TAK_LAB_QUALIFICATION.md)). |
| `-tiles-dir <dir>` | *(bundled coastline `.pmtiles`)* | Optional directory of regular local `.pmtiles` basemap/DEM archives and `EPSG:3857` OGC `sources.json` served via HTTP `206` byte ranges at `/tiles/*` ([docs/TILES.md](docs/TILES.md)). |
| `-copilot-config <path>` | *(disabled)* | Optional JSON config for the loopback-brokered COP Director Copilot adapter (`/cop/copilot/*`, `/cop/mcp`, `/cop/annotations`). |
| `-shutdown-timeout <dur>` | `10s` | Graceful host shutdown timeout on `SIGINT`/`SIGTERM`. |

---

## 4. Quickstart: Local SITL, Multi-Endpoint Identity & WHEP Live Video

### Step 1 — Build `bbops`

```sh
npm --prefix ui ci
task build
```

### Step 2 — Prepare an Optional WHEP Live Video Config (`-video-config`)

Create `/tmp/bbops-video.json` pointing vehicle `#1` at a local WHEP endpoint (for example MediaMTX or LiveKit WHEP on loopback, or a LAN gateway allowlisted under `allowed_origins`):

```json
{
  "allowed_origins": [
    "https://video.bench.local:8889"
  ],
  "streams": [
    {
      "vehicle_id": "1",
      "name": "Quad-1 Forward EO",
      "whep_url": "http://127.0.0.1:8889/quad1/whep"
    }
  ]
}
```

> **Note:** `whep_url` must be a credential-, query-, and fragment-free `http://` or `https://` URL with an explicit path. Bare `"vehicle_id": "1"` resolves automatically while at most one admitted endpoint claims `sysid = 1`; once multiple endpoints share `sysid = 1` (including a retained `link_lost` key from an earlier ephemeral port), bare `"1"` closes and reports `Video: Unavailable`, so bind each stream to its canonical `<vkey>` (`vehicle_id` from `GET /control/status`, for example `"v4-192-168-50-11-p14550-s1"`). Because `-video-config` is loaded once at `bbops` startup and `GET /video/streams` on browser page load, editing `/tmp/bbops-video.json` requires keeping an ephemeral-port simulator/bridge running, restarting `bbops`, and reloading the browser page. If no WHEP media server is running on `:8889`, `bbops` safely latches `Video: Unavailable` without affecting `0xB1` telemetry or `/control/*` C2.

Validate offline before starting:

```sh
./bin/bbops -validate -video-config /tmp/bbops-video.json
```

### Step 3 — (Optional) Fetch Regional Map & Terrain Tiles, Then Start `bbops` + SITL

If the external `pmtiles` CLI is installed (`brew install pmtiles` or `go install github.com/protomaps/go-pmtiles@latest`), optionally fetch street-level OpenStreetMap vector tiles and Mapterhorn `terrarium` DEM elevation around the default San Francisco Bay SITL origin into gitignored `.bbops/tiles/` (see [docs/TILES.md](docs/TILES.md) for custom `BBOX`, licenses, and attribution; omit to run 100% offline on the bundled coastline fallback):

```sh
task tiles:fetch
```

**Option A — Pure-Go `bbops-mock-sitl` (zero Rust toolchain required):**

```sh
# Single-command launch (without -video-config; auto-passes -tiles-dir .bbops/tiles when present):
task demo:mock-sitl

# Or 2-terminal launch with -video-config (add -tiles-dir .bbops/tiles if fetched):
# Terminal 1: start bbops host with WHEP config
./bin/bbops -ui-dir ui/build -data-dir .bbops/quickstart-data -video-config /tmp/bbops-video.json
# Terminal 2: stream Quadcopter (#1), Rover (#2), and crabbing SurfaceBoat (#3) at 20 Hz
GOTOOLCHAIN=auto go run ./cmd/bbops-mock-sitl -vehicles 3 -hz 20 -target 127.0.0.1:14550
```

**Option B — Live `boxbotix/bbstack` `bbnav sitl` (embeds `bbsim` physics):**

```sh
# Single-command launch (without -video-config; auto-passes -tiles-dir .bbops/tiles when present):
BBSTACK_DIR=/path/to/bbstack task demo:sitl

# Or 3-terminal launch with -video-config (add -tiles-dir .bbops/tiles if fetched):
# Terminal 1 (bbstack checkout):
cd /path/to/bbstack && cargo run --release -p bbnav -- sitl --vehicles quad,rover,boat --sysid-base 1 --mavlink-udp 127.0.0.1:14551
# Terminal 2 (discovery & UDP bridge :14551 <-> :14550):
GOTOOLCHAIN=auto go run ./cmd/bbops-mock-sitl -bridge-sitl 127.0.0.1:14551 -target 127.0.0.1:14550
# Terminal 3 (bbops host on :14550):
./bin/bbops -ui-dir ui/build -data-dir .bbops/sitl-data -mavlink-udp-port 14550 -video-config /tmp/bbops-video.json
```

Open `http://127.0.0.1:8080` once `bbops host ready` logs. Confirm `Telemetry: Live`, `Fleet data: Live · synced`, and `FLEET NOMINAL (3)`.

### Step 4 — WHEP Live Video, Bandwidth Shedding & Multi-Endpoint Duplicate-`sysid` Tour

1. **Inspect WHEP Live Video, WebGL2 Optics & Radio Bandwidth Shedding (while `sysid = 1` is unambiguous):**
   With a single `-video-config` simulator launch (the 2-terminal `bbops-mock-sitl` or 3-terminal bridged `bbnav sitl` setup from Step 3) and a WHEP publisher serving `http://127.0.0.1:8889/quad1/whep`, select `UXS #1` (bare `"vehicle_id": "1"` resolves because only one endpoint claims `sysid = 1`). Switch between **Fleet** (`G`, inset video PiP + `Summary` controls) and **Vehicle** (`D`, aspect-preserved stage video + `.pilot-toolbar` controls), cycle WebGL2 sensor optics (`O` or `Shift+1..4` across `Normal`, `NVG`, `FLIR`, `Noir`), and click **Pause Video** to immediately tear down the browser `RTCPeerConnection` and `DELETE` the WHEP session—shedding radio/link video bandwidth while `0xB1` telemetry and `/control/*` C2 continue uninterrupted (**Resume Video** renegotiates live playback).
2. **Spawn an overlapping `sysid = 1` vehicle on a second UDP endpoint:**
   With `task demo:mock-sitl` (or bridged `bbnav sitl`) still running, open another terminal and start a second `sysid = 1` peer from its own ephemeral loopback port:
   ```sh
   GOTOOLCHAIN=auto go run ./cmd/bbops-mock-sitl -vehicles 1 -start-sysid 1 -hz 20 -target 127.0.0.1:14550
   ```
   `bbops` admits both peers concurrently under distinct canonical keys (`v4-127-0-0-1-p<portA>-s1` and `v4-127-0-0-1-p<portB>-s1`), disambiguates their `127.0.0.1:<port>` secondary labels in the bottom Fleet Filmstrip, isolates their `vehicle_id`-targeted `/control/*` actuation, refuses ambiguous bare-`sysid` `/control/*` calls (`GET /control/status?sysid=1`, `POST /control/command`, `POST /control/teleop` without `vehicle_id`) with `409 ambiguous_vehicle_sysid`, and closes the bare `"vehicle_id": "1"` WHEP stream to `Video: Unavailable` (the same rule applies if a second `-bridge-sitl` forwarder connects). Because `bbops` retains silent `link_lost` sessions up to `512` peers, stopping the second peer leaves two `sysid = 1` keys in `GET /control/status`, so bare-`sysid` `/control/*` stays `409` and bare `"1"` video stays `Unavailable`. To bind WHEP video to a specific peer under duplicate `sysid`, keep the chosen simulator (or `-bridge-sitl`) running so its ephemeral UDP port stays constant, copy its live `vehicle_id` (`<vkey>`) from `curl -s http://127.0.0.1:8080/control/status` into `/tmp/bbops-video.json`, restart `bbops` with `-video-config /tmp/bbops-video.json`, and reload `http://127.0.0.1:8080`.

---

## 5. Tour of the Four Task Workspaces

Across every workspace, the sticky **Invariant Safety Topbar** displays `Telemetry` (WS #1) and `Fleet data` (WS #2) connection pills, honest fleet health (`FLEET NOMINAL (N)`, active fault jump button, stale/last-known status, or `Connected · waiting for vehicles`), the selected entity's `P1`–`P4` `ControlAuthority` + `LinkTier` (`SITL`, `Bench`, `HaLow 30Hz`, `Supervisory`) + `ARMED`/`DISARMED` banner (withholding all vehicle authority chrome on external contacts), **Daylight** (in-session outdoor high-contrast theme toggle defaulting to OS `prefers-contrast: more`), **Lights-Out** (`L`), and **Shortcuts: On/Off**, while the bottom **Fleet Filmstrip** (`1`–`9`) switches vehicles without dropping the `Telemetry` / `Fleet data` WebSockets or session drafts (tearing down and `DELETE`-ing the outgoing vehicle's WHEP WebRTC video session before negotiating the newly selected vehicle's stream, while preserving any active operator **Pause Video** latch):

- **Fleet (`G`):** Multi-domain Common Operating Picture combining the offline PMTiles / MapLibre GL tactical map (`NedGridAdapter` fallback when WebGL2 is absent), `Quadcopter`/`Rover`/crabbing-`SurfaceBoat` reticles (`< 3 km` articulated vs compact LOD, `0–100%` density declutter `H`, tether `T`, Chase `C`), external `-cop-feeds` and TAK contacts with bounded dead reckoning and viewsheds, `Layers & View`, `Map Annotations & Measure`, `Map Assistant (Read-Only)`, and `Camera & Map Optics` (`Normal`/`NVG`/`FLIR`/`Noir`) drawers, and a Solo-Mode right-rail tablist (`Summary` with ownship WHEP video PiP + **Pause Video** / **Resume Video**, `Exceptions`, and `Details`; switching one task pane at a time across `Map` / `Inspector` / `Fleet (N)` on `<= 480 px` screens).
- **Vehicle (`D`):** Single-vehicle flight and helm deck (`Map + Horizon Inset` / `Live Video + Horizon Inset` ↔ `Split Horizon + Map` / `Split Horizon + Live Video` via `M`, or single-task `Map / Video` ↔ `Controls` labeled `Vehicle · Map` / `Vehicle · Live Video` on `<= 480 px` screens) pairing the `60 fps` ZYX artificial-horizon `VehicleHud` (`4 Hz` digital strip with signed `SurfaceBoat` crab-angle readout) and aspect-preserved WHEP live video surface (`.pilot-toolbar` status + **Pause Video** / **Resume Video**) with the guarded `Vehicle Commands` panel (`Engage Teleop` gate, `< 250 ms` velocity lease, attitude-gated `Map (North-East)` / `Vehicle-Relative (Body)` frames, signed `5 s` warmup + `clock_sync_locked` holdoff, automatic `Supervisory` discrete-button collapse, `< 2 ms` UI stick zeroing on `P1`/`P4` hardware preemption, and `sitl-local`-only Fault Lab).
- **Analysis (`K`):** Read-only Semantic Knowledge Graph workbench (`Search` and `Related Entities (2-Hop)`) querying `POST /graph-gateway/search` (`globalSearch`, `localSearch`, `semantic`, `similar`) and `POST /graph-gateway/graphql` 2-hop `pathSearch` neighborhoods into `Search Matches`, a Sigma/ForceAtlas2 `Relationship Graph` styled exclusively in non-safety hues, and `Recorded State Fields` (`SkgTriple` revision/provenance citations), with session persistence across workspace switches, automatic WHEP video suspension, and zero actuation controls.
- **Diagnostics (`B`):** Engineering bench workspace leading with `Controller & Link Health`, full-width `Live Telemetry Charts` (`300`-sample `20 Hz` `rAF` kinematic stripcharts over a `15 s` timestamp window with `-15s..0s` time and visible amplitude scale marks), and `Vehicle Event & Status Log` above a default-collapsed operator-controlled `Parameter Drafts (Local Sample Only)` disclosure (distinguishing `"domain-default"` sample baselines from `"vehicle-reported"` fixtures, pairing sliders with exact step-validated numeric inputs, suspending WHEP video, and transmitting zero unconfirmed outbound packets).

---

## 6. Operator & Architecture Runbooks (`docs/`)

- [docs/architecture/comms-topology.md](docs/architecture/comms-topology.md) — Pure-IP `0xB1` MAVLink v2 UDP dataflow, `DSCP EF` / `AF41` QoS boundary behind `bbrouter` (Gateworks `GW7200` + `GW16167`), and architectural guardrails.
- [docs/BBSTACK_SITL.md](docs/BBSTACK_SITL.md) — Live `boxbotix/bbstack` `bbnav sitl` and pure-Go `bbops-mock-sitl` runbook, `#114` multi-endpoint `<vkey>` & signing `link_id` rules, bare-`sysid` `409` reconnect notes, and `#123` `-video-config` WHEP setup.
- [docs/BENCH_GATE4_RUNBOOK.md](docs/BENCH_GATE4_RUNBOOK.md) — Physical CM5 `bbnav` ↔ workstation `bbops` Bench Gate 4 runbook (pinned LAN UDP bind, pre-EKF health, RC/trunk transition bursts, and local safety gate vs wire `MAV_RESULT_DENIED` matrix).
- [docs/COP_FEEDS.md](docs/COP_FEEDS.md) — External situational-awareness feeds (`-cop-feeds`: ADS-B `dump1090`/OpenSky, AIS, weather GeoJSON, static geofence/viewshed packs, OGC CS API Parts 1 & 2, SSRF/secret scrubbing, and UI dead-reckoning horizons).
- [docs/TILES.md](docs/TILES.md) — Regional street-level Protomaps OpenStreetMap vector basemap and Mapterhorn `terrarium` DEM `.pmtiles` recipe (`task tiles:fetch`), data licenses/attribution, and `-tiles-dir` / `sources.json` usage.
- [docs/TAK_LAB_QUALIFICATION.md](docs/TAK_LAB_QUALIFICATION.md) — Clean-room offline `.p12` → `0600` PEM provisioning, `-tak-config` outbound `:8089` mTLS CoT v2.0 receive & opt-in vehicle sharing, and OTS qualification matrix (`#98`).
- [docs/perf/m3-2-swarm-soak-2026-12-05.md](docs/perf/m3-2-swarm-soak-2026-12-05.md) — 65-second 20-vehicle × 20 Hz throughput, `ENTITY_STATES` single-revision compaction, zero `PREDICATE_INDEX` rewrite, and CPU-profile qualification report.
- [PROVENANCE.md](PROVENANCE.md) & [THIRD_PARTY_NOTICES](THIRD_PARTY_NOTICES) — Authoritative clean-room MIT / zero-GPLv3 reference repository policy and upstream notices.
