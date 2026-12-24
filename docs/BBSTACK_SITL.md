# Side-by-Side `boxbotix/bbstack` SITL & Mock-SITL Operator Runbook

This runbook connects `bbops` (standalone Go SKG host + Svelte 5 COP/GCS UI) to either:

1. **Live `boxbotix/bbstack` SITL** pinned to upstream commit `327a2f1549f6e274d1e0d1c8db49c453cfb7ab5b` (`bbnav sitl`, which embeds `bbsim` physics and virtual reflex nodes behind one MAVLink v2 UDP socket), or
2. **Standalone pure-Go `bbops-mock-sitl`** (`cmd/bbops-mock-sitl`, `1..=25` synthetic `0xB1` vehicles implementing the exact `bbstack @ 327a2f1549f6e274d1e0d1c8db49c453cfb7ab5b` command contract, zero Rust toolchain required),

with `#114` endpoint-keyed `(endpoint, sysid)` `<vkey>` vehicle identity, station and per-vehicle MAVLink v2 SHA-256 signing `link_id` rules, and `#123` `-video-config` per-vehicle WHEP WebRTC live video streaming.

---

## 1. Prerequisites

- **`bbops` built locally:**
  ```sh
  task build
  ```
  Produces static Svelte 5 UI assets in `ui/build` and `./bin/bbops`.
- **For live `bbstack` SITL only:** a local checkout of `boxbotix/bbstack` (at or compatible with `327a2f1549f6e274d1e0d1c8db49c453cfb7ab5b`) with Rust/Cargo installed (`export BBSTACK_DIR=/path/to/bbstack`).

---

## 2. Demonstrated Loopback Socket Topology & Cold-Start Discovery

Both `bbops` and `bbnav sitl` bind their own MAVLink v2 UDP sockets, and `bbnav sitl` waits to learn its GCS peer address from the first decoded inbound MAVLink v2 frame before emitting telemetry (`crates/bbnav/src/sitl.rs:698-731`). Keeping the production `bbops` host binary and its idle-heartbeat contract untouched, cold-start discovery runs in **`bbops-mock-sitl -bridge-sitl`** across three distinct loopback sockets:

- **`bbops` (unmodified)** binds **`127.0.0.1:14550`** (`-mavlink-udp-port 14550`) and remains passive until vehicle telemetry arrives.
- **`bbnav sitl`** binds **`127.0.0.1:14551`** (`--mavlink-udp 127.0.0.1:14551`).
- **`bbops-mock-sitl -bridge-sitl 127.0.0.1:14551 -target 127.0.0.1:14550`** binds an ephemeral loopback UDP port, probes `127.0.0.1:14551` with standard GCS `#0 HEARTBEAT` frames (`sysid = 255`, `MAV_TYPE_GCS = 6`) until `bbnav sitl` responds (pausing discovery probes automatically once telemetry flows), and forwards MAVLink v2 datagrams bidirectionally between `bbnav sitl` (`:14551`) and `bbops` (`:14550`).

### Option A — Single-Command Live Launch (`task demo:sitl`)

```sh
BBSTACK_DIR=/path/to/bbstack task demo:sitl
```

`task demo:sitl` delegates to POSIX `scripts/demo-sitl.sh`, which builds `ui/build`, `./bin/bbops`, `./bin/bbops-mock-sitl`, and `bbnav` (or uses `BBNAV_BIN` if set), starts `bbnav sitl --vehicles quad,rover,boat --sysid-base 1 --mavlink-udp 127.0.0.1:14551` and `./bin/bbops-mock-sitl -bridge-sitl 127.0.0.1:14551 -target 127.0.0.1:14550` in the background (with `EXIT`/`INT`/`TERM` cleanup), and launches unmodified `./bin/bbops -ui-dir ui/build -data-dir .bbops/sitl-data -mavlink-udp-port 14550`.

### Option B — Manual Three-Terminal Bring-Up

1. **Terminal 1 — Start `bbnav sitl` (all three domains on `:14551`):**
   ```sh
   cd "$BBSTACK_DIR"
   cargo run --release -p bbnav -- sitl --vehicles quad,rover,boat --sysid-base 1 --mavlink-udp 127.0.0.1:14551
   ```
   *(Single-domain bench runs accept `--vehicles quad`, `--vehicles rover`, or `--vehicles boat`.)*

2. **Terminal 2 — Start the discovery/forwarding bridge (`:14551` ↔ `:14550`):**
   ```sh
   GOTOOLCHAIN=auto go run ./cmd/bbops-mock-sitl -bridge-sitl 127.0.0.1:14551 -target 127.0.0.1:14550
   ```

3. **Terminal 3 — Start unmodified `bbops` on `:14550`:**
   ```sh
   ./bin/bbops -ui-dir ui/build -data-dir .bbops/sitl-data -mavlink-udp-port 14550
   ```
   Wait for `bbops host ready` (`http://127.0.0.1:8080`), then open `http://127.0.0.1:8080` and confirm `Quadcopter` (`#1`), `Rover` (`#2`), and `SurfaceBoat` (`#3`) appear from a cold start.

---

## 3. Standalone Pure-Go Swarm (`bbops-mock-sitl`, No Rust)

Unlike `bbnav sitl`, `bbops-mock-sitl` initiates outbound telemetry directly toward `127.0.0.1:14550` from per-vehicle ephemeral loopback sockets (`1..=25` vehicles):

1. **Terminal 1 — Start `bbops` host:**
   ```sh
   task build && ./bin/bbops -ui-dir ui/build -data-dir .bbops/mock-data
   ```
2. **Terminal 2 — Start `bbops-mock-sitl`:**
   ```sh
   task demo:mock-sitl
   # Custom swarm size / rate:
   VEHICLES=20 HZ=20 task demo:mock-sitl
   ```

---

## 4. Multi-Endpoint Vehicle Identity (`<vkey>`), Port-Reconnect `409` Notes & Signing `link_id` Rules (`#113`, `#114`)

### Canonical `(endpoint, sysid)` `<vkey>` Identity

`bbops` keys every admitted `0xB1` vehicle session (`sysid 1..=254`, `compid = 1`, up to `MaxVehicleSessions = 512`) bijectively by `(UDP peer endpoint, sysid)`:

- **IPv4 / IPv4-mapped IPv6:** `v4-<a>-<b>-<c>-<d>-p<port>-s<sysid>` (for example `v4-127-0-0-1-p54321-s1`)
- **Pure IPv6:** `v6-<32hex>[-z<zonehex>]-p<port>-s<sysid>`
- **6-part SKG entity ID:** `<org>.<platform>.robotics.uxs.vehicle.<vkey>` (default `boxbotix.bbops.robotics.uxs.vehicle.<vkey>`)
- **NATS / WebSocket #1 subjects:** `bbops.telemetry.<vkey>` and `bbops.telemetry.events.<vkey>`

Because sessions are isolated by `<vkey>`, multiple `bbnav sitl` bridges, `bbops-mock-sitl` swarms, or physical vehicles behind `bbrouter` ([docs/architecture/comms-topology.md](architecture/comms-topology.md)) may connect concurrently **even when they share `sysid = 1`**:

```sh
# Terminal 2A: vehicle A claiming sysid=1 on its own ephemeral UDP port
GOTOOLCHAIN=auto go run ./cmd/bbops-mock-sitl -vehicles 1 -start-sysid 1 -hz 20 -target 127.0.0.1:14550

# Terminal 2B: vehicle B also claiming sysid=1 on a second ephemeral UDP port
GOTOOLCHAIN=auto go run ./cmd/bbops-mock-sitl -vehicles 1 -start-sysid 1 -hz 20 -target 127.0.0.1:14550
```

In the `bbops` UI, both `UXS #1` vehicles appear independently in `FleetFilmstrip` (disambiguated by their `127.0.0.1:<port>` secondary labels), `ControlPanel`, and `Diagnostics` without cross-talk.

### Bare-`sysid` `/control/*` `409 ambiguous_vehicle_sysid` After Ephemeral UDP Port Reconnects

`internal/mavlink.Tracker` intentionally retains silent `link_lost` `(endpoint, sysid)` sessions (up to `512` total sessions) so last-known positions and safety faults remain visible in `ENTITY_STATES` and the COP UI. Consequently:

- When you stop and restart `bbops-mock-sitl`, `-bridge-sitl`, or a vehicle process that binds an **ephemeral** UDP source port (`:0`) while `bbops` stays running, the restarted process admits under a **new** `<vkey>` alongside the retained `LINK LOST` `<vkey>` from the previous port.
- The `bbops` browser UI always sends canonical `vehicle_id` (`<vkey>` / 6-part entity ID) on `POST /control/command` and `POST /control/teleop`, so UI actuation on the newly connected vehicle works immediately.
- **Direct HTTP API callers (`curl` / scripts) sending bare `{"sysid": 1, ...}` without `vehicle_id`** (or querying `GET /control/status?sysid=1` without `vehicle_id`) will receive **`HTTP 409 Conflict`** (`{"ok":false,"error":{"code":"ambiguous_vehicle_sysid","message":"multiple admitted vehicles share sysid 1; specify vehicle_id"}}`) with zero outbound UDP packets transmitted.
- **Operator guidance:**
  1. Discover active `<vkey>` / `entity_id` values from `GET /control/status` (`curl -s http://127.0.0.1:8080/control/status`) and pass `"vehicle_id": "<vkey>"` (or `"boxbotix.bbops.robotics.uxs.vehicle.<vkey>"`) in `/control/command`, `/control/teleop`, and `-video-config`.
  2. Bind physical or SITL vehicles to a fixed UDP source port (`--mavlink-udp <ip>:<fixed-port>`) so restarts reuse the same `(endpoint, sysid)` `<vkey>` (`link_restored` rather than a second session).
  3. Restart `bbops` (with a fresh `-data-dir` when clearing persisted `ENTITY_STATES` bench history) after ephemeral-port swarm churn if you specifically want bare-`sysid` API convenience.

### Station & Per-Vehicle MAVLink v2 SHA-256 Signing `link_id` Rules (`#113`, `#114`)

To run authenticated MAVLink v2 (`0xFD`, `incompat_flags = 0x01`, stdlib SHA-256 48-bit signature, `2015-01-01T00:00:00Z` `10 µs` epoch) across bench LANs or `bbrouter`:

1. **Provision an owner-only (`0600`) 32-byte raw key file:**
   ```sh
   umask 077
   mkdir -p ~/.bbops
   openssl rand 32 > ~/.bbops/mavlink.key
   chmod 0600 ~/.bbops/mavlink.key
   ```
   *(Files other than regular `32`-byte `0600` files fail closed during `-validate` and startup; key bytes are never written to NATS KV or logs.)*
2. **Configure station identity and signing flags on `bbops`:**
   ```sh
   ./bin/bbops -validate \
     -mavlink-bind-host 192.168.50.10 \
     -mavlink-allow-peer 192.168.50.11 \
     -mavlink-allow-peer 192.168.50.12 \
     -mavlink-signing-key-file ~/.bbops/mavlink.key \
     -mavlink-gcs-sysid 255 \
     -mavlink-signing-link-id 1
   ```
   - **`-mavlink-gcs-sysid <1..255>` (default `255`):** Stamps `bbops`'s outbound `SystemID` on `#0 HEARTBEAT`, `#76 COMMAND_LONG`, and `#84` velocity frames and matches inbound `#77 COMMAND_ACK` `TargetSystem`.
   - **`-mavlink-signing-link-id <0..255>` (default `1`):** Stamps `bbops`'s outbound MAVLink v2 signing `link_id` and persists forward-reserved (`200 ms`) monotonic upper bounds in `<data-dir>/mavlink-signing-watermark.json` (`0600`) under `<key_fingerprint>:<link_id>` (or `<key_fingerprint>:<link_id>:sys<gcs_sysid>` when `gcs_sysid != 255`). Multiple `bbops` stations sharing a signing key on the same network MUST choose distinct `(-mavlink-gcs-sysid, -mavlink-signing-link-id)` values so vehicles do not reject one station's frames against the other's replay watermark.
   - **Distinct per-vehicle signing `link_id` rule when vehicles share `sysid`:** Inbound replay protection in `bbops` is keyed by **`(link_id, sysid, compid)`** (`link_id 0..=255, sysid 1..=254, compid 1`)—not by UDP source port—so NAT rebinding or carrier failover never resets replay state. Therefore, whenever **two or more signed vehicles share the same `sysid`** (`compid = 1`) across distinct endpoints, each vehicle **MUST** be configured with a **distinct MAVLink v2 signing `link_id`**. Sharing both `sysid` and `link_id` collides on the same `(link_id, sysid, compid)` watermark and drops frames from whichever vehicle's clock lags behind.
   - **`5 s` post-connect warmup & `clock_sync_locked` holdoff:** On signed links, `bbops` gates `arm`, `mode-teleop`, `mode-autonomous`, and non-zero `#84` velocity nudges (`409 signing_holdoff_active` / `409 clock_sync_unlocked`, visible in `ControlPanel` via `GET /control/status`) until `5 s` after admission/`link_restored` and `clock_sync_locked == true`, while keeping eligible `disarm`, `hold-position`, and zero-velocity lease release (`stop`) immediate with zero warmup delay.

---

## 5. Per-Vehicle WHEP WebRTC Live Video & Bandwidth Shedding (`#123` `-video-config`)

`bbops` discovers per-vehicle WHEP WebRTC streams via `-video-config <path>` (`GET /video/streams`) and negotiates `RTCPeerConnection` (`recvonly`) playback directly in the browser—keeping video completely off MAVLink, NATS/JetStream, and the Go host CPU.

### Example `-video-config` JSON

Create `/tmp/sitl-video.json`:

```json
{
  "allowed_origins": [
    "http://192.168.50.11:8889"
  ],
  "streams": [
    {
      "vehicle_id": "1",
      "name": "Quad-1 Gimbal EO",
      "whep_url": "http://127.0.0.1:8889/quad1/whep"
    },
    {
      "vehicle_id": "v4-192-168-50-11-p14550-s2",
      "name": "Rover-2 Mast Cam",
      "whep_url": "http://192.168.50.11:8889/rover2/whep"
    }
  ]
}
```

- **`vehicle_id`:** Accepts a canonical `<vkey>` (`"v4-..."` / `"v6-..."`), a local 6-part entity ID (`"boxbotix.bbops.robotics.uxs.vehicle.<vkey>"`), or an unambiguous bare `"<sysid>"` (`"1"`..`"254"`). Each entry must resolve to a unique vehicle target; bare-`<sysid>` streams automatically report `Video: Unavailable` whenever `>= 2` admitted endpoints share that `sysid`.
- **`whep_url` & `allowed_origins`:** Must be a printable-ASCII `http://` or `https://` URL with an explicit `/` path and **zero** embedded userinfo (`user:pass@`), query parameters (`?`), fragments (`#`), or unspecified/multicast/link-local IPs. Non-loopback signaling origins MUST appear in `allowed_origins` (`http(s)://host[:port]` with no path). During signaling, the browser rejects HTTP redirects on `POST` and `DELETE` and requires a readable, credential-free, same-origin `Location` response header before accepting the SDP answer.

### Validate & Launch with SITL / Mock-SITL

```sh
./bin/bbops -validate -video-config /tmp/sitl-video.json
./bin/bbops -ui-dir ui/build -data-dir .bbops/mock-data -video-config /tmp/sitl-video.json
```

With `task demo:mock-sitl` (or `bbnav sitl` + `-bridge-sitl`) running and a WHEP server (such as MediaMTX) publishing on `127.0.0.1:8889/quad1/whep`:

1. Open `http://127.0.0.1:8080` and select `UXS #1`:
   - In **Fleet (`G`)**, live video plays inside the inset PiP surface with status and **Pause Video** in the `Summary` tab.
   - In **Vehicle (`D`)**, aspect-preserved letterboxed video mounts on the stage (filtered by `Normal`, `NVG`, `FLIR`, and `Noir` WebGL2 sensor optics while `.safety-hud-canvas` `#22c55e`/`#f59e0b`/`#ef4444` safety colors remain invariant) with status and **Pause Video** in `.pilot-toolbar`.
   - Switching to **Diagnostics (`B`)** or **Analysis (`K`)** automatically suspends active WebRTC peer connections.
2. **Radio bandwidth shedding (`Pause Video` / `Resume Video`):** Clicking **Pause Video** closes the local `RTCPeerConnection` and media tracks immediately (`Video: Paused`) and sends a single best-effort redirect-free `DELETE` to the validated WHEP session `Location` URL so the vehicle/router stops transmitting RTP/WebRTC video over HaLow or 5G without disturbing `0xB1` telemetry or `/control/*` actuation. Clicking **Resume Video** initiates a fresh WHEP handshake (`Connecting` → `Live`).

---

## 6. Supported Scenarios & Recorded Interoperability Gaps (`bbstack @ 327a2f15`)

### End-to-End Supported Today (`bbops` ↔ `bbnav sitl` & `bbops-mock-sitl`)

| Scenario | Trigger | Expected Observation |
| :--- | :--- | :--- |
| **Cold-start 3-domain telemetry** | `BBSTACK_DIR=... task demo:sitl` (or `task demo:mock-sitl`) | `Quadcopter (#1)`, `Rover (#2)`, and `SurfaceBoat (#3)` materialize as `.<vkey>` entities in COP canvas, `/ws/telemetry` (`bbops.telemetry.<vkey>`), `/ws/graph`, and `POST /graph-gateway/graphql` with `23` `signal`-profile triples (`22` producer predicates + `entity.indexing.profile`). |
| **Velocity teleop + deadman (`#84`)** | Engage teleop (`POST /control/teleop` with `vehicle_id`, `LOCAL_NED` or `BODY_NED`, `type_mask = 0x07C7`), then stop nudges *(on live `bbnav sitl`, arm the vehicle first — see arming prerequisite below)* | Once armed, vehicle tracks velocity while nudges stream (`sitl-local`); `bbops` expires lease `< 250 ms` ahead of `bbnav`'s `300 ms` deadman and velocity clamps to `0` (`bbops-mock-sitl` boots armed for out-of-the-box teleop). |
| **Mode switch (`#76 DO_SET_MODE`)** | `POST /control/command` (`vehicle_id`) `action: "mode-autonomous"` or `"mode-teleop"` | `bbops` sends `Param1 = 1` (`MAV_MODE_FLAG_CUSTOM_MODE_ENABLED`) + f32-exact `0xB1` custom-mode word (`0xB1001200` Rover auto, etc.); receives `MAV_RESULT_ACCEPTED`, clears stale teleop velocity, and transitions command entity to `confirmed`. |
| **Hold position (`#76 NAV_LOITER_UNLIM`)** | `POST /control/command` (`vehicle_id`) `action: "hold-position"` | Receives `MAV_RESULT_ACCEPTED`, clears teleop motion, and stages `hold-position`. |

### Known Pre-Existing Interoperability Gaps (Pinned to `bbstack @ 327a2f1549f6e274d1e0d1c8db49c453cfb7ab5b`)

1. **`MAV_CMD_COMPONENT_ARM_DISARM (400)` & Cold-Start Arming Prerequisite:** At `327a2f15`, live `bbnav sitl` boots all three vehicles **disarmed** and `bbnav` (`crates/bbnav/src/mavlink.rs:2793-2796`) intentionally returns `MAV_RESULT_DENIED` for both arm and disarm over MAVLink until `boxbotix/bbstack#90` lands; therefore live `bbnav sitl` rejects or ignores motion teleop from a cold start until the vehicle is armed via the synthetic CRSF arm switch (`MAV_CMD_USER_1` `param5 = 1.0`). `bbops-mock-sitl` mirrors `ARM_DISARM` denial faithfully while booting armed so standalone `task demo:mock-sitl` teleop works without a separate CRSF arm step.
2. **`MAV_CMD_USER_1 (31010)` SITL Fault Injection Encoding:** At `327a2f15`, `bbnav` (`crates/bbnav/src/mavlink.rs:2822-2863`) expects **positional** parameters:
   - `param1 = trunk_blackout_ms` (exact integer `0..=16_777_216`, `0` unchanged),
   - `param2 = crsf_override_active` (`< 0` unchanged, `0.0` off, `1.0` on),
   - `param3, param4 = drift_ned_m_s` (`[north, east]` m/s; water current on boat, wind on quad, ignored on rover),
   - `param5 = arm_switch_high` (`< 0` unchanged, `0.0` disarmed, `1.0` armed).
   Pre-existing `bbops` M3.1 control code (`internal/control/service.go:1054-1073`) instead emits selector-based `param1 = 1|2|3` payloads (for example, blackout sends `param1 = 1, param2 = 350`, which `bbnav` and `bbops-mock-sitl` reject with `MAV_RESULT_DENIED` because `param2 = 350` is not a valid switch value). Reconciling `internal/control/service.go` + `internal/e2eharness` + UI fault buttons onto `bbstack`'s positional `MAV_CMD_USER_1` schema is tracked separately so M3.1's existing E2E contract stays undisturbed in `#12`.

---

## 7. Reproducing the 65-Second 20-Vehicle Throughput Soak

```sh
task soak
# Optional: write structured JSON metrics and CPU profile
BBOPS_SOAK_REPORT_PATH=/tmp/bbops-soak.json \
  BBOPS_SOAK_DURATION=65s GOTOOLCHAIN=auto go test -v -count=1 -timeout 5m \
  -cpuprofile=/tmp/bbops-soak.cpu.prof \
  -run TestSwarm20VehicleThroughputAndSoakQualification ./internal/host
go tool pprof -top -cum /tmp/bbops-soak.cpu.prof
```

Baseline qualification numbers and CPU-profile attribution are recorded in [docs/perf/m3-2-swarm-soak-2026-12-05.md](perf/m3-2-swarm-soak-2026-12-05.md).
