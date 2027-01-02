# Side-by-Side `boxbotix/bbstack` SITL & Mock-SITL Operator Runbook

This runbook connects `bbops` (standalone Go SKG host + Svelte 5 COP/GCS UI) to either:

1. **Live `boxbotix/bbstack` SITL** pinned to upstream commit `c3227154686a562c3871e92086ff9cd938d947a9` (`bbnav sitl`, which embeds `bbsim` physics and virtual reflex nodes behind one MAVLink v2 UDP socket), or
2. **Standalone pure-Go `bbops-mock-sitl`** (`cmd/bbops-mock-sitl`, `1..=25` synthetic `0xB1` vehicles implementing the exact `bbstack @ c3227154686a562c3871e92086ff9cd938d947a9` command and `0xB1` integer mission contract, zero Rust toolchain required),

with `#114` endpoint-keyed `(endpoint, sysid)` `<vkey>` vehicle identity, station and per-vehicle MAVLink v2 SHA-256 signing `link_id` rules, and `#123` `-video-config` per-vehicle WHEP WebRTC live video streaming.

---

## 1. Prerequisites

- **`bbops` built locally:**
  ```sh
  task build
  ```
  Produces static Svelte 5 UI assets in `ui/build` and `./bin/bbops`.
- **For live `bbstack` SITL only:** a local checkout of `boxbotix/bbstack` (at or compatible with `c3227154686a562c3871e92086ff9cd938d947a9`) with Rust/Cargo installed (`export BBSTACK_DIR=/path/to/bbstack`).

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

`task demo:sitl` delegates to POSIX `scripts/demo-sitl.sh`, which extracts `mocksitl.UpstreamBBStackCommit` dynamically from `internal/mocksitl/swarm.go` (naming that current pin when `BBSTACK_DIR` is missing and warning on stderr naming both revisions when `BBSTACK_DIR`'s `HEAD` differs or cannot be resolved before continuing), builds `ui/build`, `./bin/bbops`, `./bin/bbops-mock-sitl`, and `bbnav` (or uses `BBNAV_BIN` if set), starts `bbnav sitl --vehicles quad,rover,boat --sysid-base 1 --mavlink-udp 127.0.0.1:14551` and `./bin/bbops-mock-sitl -bridge-sitl 127.0.0.1:14551 -target 127.0.0.1:14550` in the background (with `EXIT`/`INT`/`TERM` cleanup), and launches unmodified `./bin/bbops -ui-dir ui/build -data-dir .bbops/sitl-data -mavlink-udp-port 14550` (automatically appending `-tiles-dir .bbops/tiles` whenever `.bbops/tiles` exists; run `task tiles:fetch` first per [docs/TILES.md](TILES.md) for regional street-level basemap and `terrarium` DEM elevation).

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

3. **Terminal 3 — Start unmodified `bbops` on `:14550` (adding `-tiles-dir .bbops/tiles` if fetched via `task tiles:fetch`):**
   ```sh
   ./bin/bbops -ui-dir ui/build -data-dir .bbops/sitl-data -mavlink-udp-port 14550
   ```
   Wait for `bbops host ready` (`http://127.0.0.1:8080`), then open `http://127.0.0.1:8080` and confirm `Quadcopter` (`#1`), `Rover` (`#2`), and `SurfaceBoat` (`#3`) appear from a cold start.

### Option C — Automated Headless Closed-Loop Qualification & Scheduled CI Drift Workflow (`#157`)

`internal/sitldrift` (`TestLiveBBStackSITLContractQualification`) launches compiled `bbnav sitl`, `bbops-mock-sitl -bridge-sitl`, and `bbops` subprocesses on dynamically allocated loopback ports and verifies cold-start 3-domain (`Quadcopter`, `Rover`, `SurfaceBoat`) `0xB1` telemetry/SKG admission (`27` `signal` triples), neutral `hold-position` (`hold-position / companion-autonomous`) pre-arm and re-arm staging out of cold-start `P4` (`mcu-failsafe`), Option-B positional `MAV_CMD_USER_1 (31010)` arming/disarming, post-recovery `observation_rev` teleop engagement, `SurfaceBoat` launch-dwell motion + `[1.8, -2.4]` cross-current + `350 ms` companion blackout (real failsafe counter increase and ordered recovery preserving drift) + `P1`/`P2` CRSF directives, `#84` `Quadcopter` velocity teleop + post-stream unclamped-to-clamped `teleop_deadman_clamped` transition, `#76` `DO_SET_MODE` / `NAV_LOITER_UNLIM` transitions, and 17-message `0xB1` 2D `Rover`/`SurfaceBoat` integer waypoint mission upload/download/start/pause/active-run-teleop-takeover/resume/complete/set-current/clear lifecycles:

```sh
(cd "$BBSTACK_DIR" && cargo build --release -p bbnav)
mkdir -p bin
GOTOOLCHAIN=auto go build -o bin/bbops ./cmd/bbops
GOTOOLCHAIN=auto go build -o bin/bbops-mock-sitl ./cmd/bbops-mock-sitl

BBOPS_REQUIRE_LIVE_SITL=1 \
  BBNAV_BIN="$BBSTACK_DIR/target/release/bbnav" \
  BBOPS_BIN="$PWD/bin/bbops" \
  BRIDGE_BIN="$PWD/bin/bbops-mock-sitl" \
  GOTOOLCHAIN=auto go test -v -count=1 -timeout 5m -run '^TestLiveBBStackSITLContractQualification$' ./internal/sitldrift
```

In GitHub Actions, required pull-request and `main` `CI` (`task verify`) always runs `internal/sitldrift` against the in-process passive `mocksitl` peer plus workflow and `scripts/demo-sitl.sh` contract checks while `TestLiveBBStackSITLContractQualification` skips when live binaries are unset. Separately, `.github/workflows/bbstack-sitl-drift.yml` runs `TestLiveBBStackSITLContractQualification` (`BBOPS_REQUIRE_LIVE_SITL=1`) on daily `schedule` and manual `workflow_dispatch` (never `pull_request` or `push`, and never gating PR merges) across independent `fail-fast: false` legs for `pinned` (`mocksitl.UpstreamBBStackCommit`) and public `boxbotix/bbstack` `main` (`persist-credentials: false`, zero custom PAT secrets), with `if: ${{ always() }}` per-leg stage summaries (recording `checkout-bbops` through `qualify-test` and distinguishing explicit failures from `cancelled`/`skipped`/`missing` outcomes) and a cross-leg `compare` job (`permissions: { contents: read, issues: write }`) that attributes `upstream-main-drift` strictly when `pinned` passes and `main` fails `qualify-test` and opens or updates in place one single open `bug`-labeled tracking issue (`<!-- bbops-sitl-drift-tracker -->`) whenever `compare` fails.

---

## 3. Standalone Pure-Go Swarm (`bbops-mock-sitl`, No Rust)

Unlike `bbnav sitl`, `bbops-mock-sitl` initiates outbound telemetry directly toward `127.0.0.1:14550` from per-vehicle ephemeral loopback sockets (`1..=25` vehicles).

- **Single-command launch (`task demo:mock-sitl`, auto-passing `-tiles-dir .bbops/tiles` when present; see [docs/TILES.md](TILES.md)):**
  ```sh
  task demo:mock-sitl
  # Custom swarm size / rate:
  VEHICLES=20 HZ=20 task demo:mock-sitl
  ```
- **Manual two-terminal launch (for custom `bbops` flags such as `-video-config`):**
  1. **Terminal 1 — Start `bbops` host (add `-tiles-dir .bbops/tiles` if fetched):**
     ```sh
     task build && ./bin/bbops -ui-dir ui/build -data-dir .bbops/mock-data
     ```
  2. **Terminal 2 — Start `bbops-mock-sitl` sender:**
     ```sh
     GOTOOLCHAIN=auto go run ./cmd/bbops-mock-sitl -vehicles 3 -hz 20 -target 127.0.0.1:14550
     ```

---

## 4. Multi-Endpoint Vehicle Identity (`<vkey>`), Port-Reconnect `409` Notes & Signing `link_id` Rules (`#113`, `#114`)

### Canonical `(endpoint, sysid)` `<vkey>` Identity

`bbops` keys every admitted `0xB1` vehicle session (`sysid 1..=254`, `compid = 1`, up to `MaxVehicleSessions = 512`) bijectively by `(UDP peer endpoint, sysid)`:

- **IPv4 / IPv4-mapped IPv6:** `v4-<a>-<b>-<c>-<d>-p<port>-s<sysid>` (for example `v4-127-0-0-1-p54321-s1`)
- **Pure IPv6:** `v6-<32hex>[-z<zonehex>]-p<port>-s<sysid>`
- **6-part SKG entity ID:** `<org>.<platform>.robotics.uxs.vehicle.<vkey>` (on default embedded NATS, `ConfigManager` suffixes `configs/bbops.json`'s `platform.id` to `bbops-<suffix>`, producing runtime entity IDs such as `boxbotix.bbops-8cfb57.robotics.uxs.vehicle.<vkey>`, exposed as `entity_id` in `GET /control/status`)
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

- When you stop and restart `bbops-mock-sitl`, `-bridge-sitl`, or any direct vehicle sender that binds an **ephemeral** UDP source port (`:0`) while `bbops` stays running, the restarted sender admits under a **new** `<vkey>` alongside the retained `LINK LOST` `<vkey>` from the previous port.
- The `bbops` browser UI always sends canonical `vehicle_id` (`<vkey>`) on `POST /control/command` and `POST /control/teleop`, so UI actuation on the newly connected vehicle works immediately.
- **Direct HTTP API callers (`curl` / scripts) sending bare `{"sysid": 1, ...}` without `vehicle_id`** (or querying `GET /control/status?sysid=1` without `vehicle_id`) will receive **`HTTP 409 Conflict`** (`{"ok":false,"error":{"code":"ambiguous_vehicle_sysid","message":"multiple admitted vehicles share sysid 1; specify vehicle_id"}}`) with zero outbound UDP packets transmitted.
- **Operator guidance:**
  1. **Copy canonical `vehicle_id` (`<vkey>`) from `GET /control/status` (`curl -s http://127.0.0.1:8080/control/status`):** Pass `"vehicle_id": "<vkey>"` (for example `"v4-127-0-0-1-p54321-s1"`) in **both** `/control/*` (`GET /control/status?vehicle_id=<vkey>`, `POST /control/command`, `POST /control/teleop`) and `-video-config`. For `/control/*` only, you may alternatively pass the **exact runtime `entity_id`** returned by `GET /control/status` (including its `bbops-<suffix>` runtime platform segment; an unsuffixed `boxbotix.bbops.robotics.uxs.vehicle.<vkey>` fails `/control/*` with `400 invalid_vehicle_id`). Do not use 6-part entity IDs in `-video-config`: `bbops` checks 6-part `vehicle_id` authorities against both the declared `platform.id` before `ConfigManager` arbitration and the suffixed runtime `platform.id` after `ConfigManager` arbitration (`internal/host/runtime.go:145,264`), and `ConfigManager` either rejects reusing a stored minted ID or appends a fresh suffix, so those two `platform.id` checks never match at startup.
  2. **Scope fixed-port binding to the sender socket directly visible to `bbops` (`:14550`):** A fixed local UDP port (`bbnav trunk --mavlink-udp <ip>:<fixed-port> --mavlink-peer <bbops_ip>:14550`, adding `--mavlink-allow-network-bind` on non-loopback LAN binds per [docs/BENCH_GATE4_RUNBOOK.md](BENCH_GATE4_RUNBOOK.md)) preserves `<vkey>` across restarts (`link_restored` instead of a second session) **only** when that process transmits directly to `bbops`. In bridged `bbnav sitl` (Section 2), `bbnav sitl` is already fixed at `:14551`, while the sender socket visible to `bbops` belongs to `bbops-mock-sitl -bridge-sitl`, which always binds ephemeral port `0` (`internal/mocksitl/bridge.go:115`; standalone `bbops-mock-sitl` swarm likewise binds port `0` per vehicle in `internal/mocksitl/swarm.go:314`). Keep `-bridge-sitl` running across `bbnav sitl` restarts so the bridge's logged `local` endpoint and `<vkey>` remain unchanged; whenever you restart `-bridge-sitl` or `bbops-mock-sitl`, rediscover the new `vehicle_id` (`<vkey>`) from `GET /control/status`.
  3. **Reset bench session table when bare-`sysid` convenience is wanted:** Restart `bbops` (with a fresh `-data-dir` when clearing persisted `ENTITY_STATES` bench history) after ephemeral-port bridge or swarm restarts.

### Station & Per-Vehicle MAVLink v2 SHA-256 Signing `link_id` Rules (`#113`, `#114`)

To run authenticated MAVLink v2 (`0xFD`, `incompat_flags = 0x01`, stdlib SHA-256 48-bit signature, `2015-01-01T00:00:00Z` `10 µs` epoch) across bench LANs or `bbrouter`:

1. **Provision or reuse an owner-only 32-byte raw key file:**
   - **First-time generation (atomic; refuses to overwrite an existing key):**
     ```sh
     (
       umask 077
       mkdir -p ~/.bbops && chmod 0700 ~/.bbops
       if [ -e ~/.bbops/mavlink.key ] || [ -L ~/.bbops/mavlink.key ]; then
         echo "Refusing to overwrite existing ~/.bbops/mavlink.key" >&2
         exit 1
       fi
       tmp=$(mktemp ~/.bbops/.mavlink.key.XXXXXX) || exit 1
       trap 'rm -f "$tmp"' EXIT INT TERM
       openssl rand 32 > "$tmp" && chmod 0600 "$tmp" && ln "$tmp" ~/.bbops/mavlink.key
     )
     ```
     *(Never run bare `> ~/.bbops/mavlink.key` against an active station key: shell `>` truncates the target file before the command runs and would destroy an already-provisioned key.)*
   - **Reuse an existing provisioned key (leaves bytes untouched):**
     ```sh
     # Recommended owner-only permissions are 0600 (read-only 0400 is also accepted):
     chmod 0600 ~/.bbops/mavlink.key
     ./bin/bbops -validate -mavlink-signing-key-file ~/.bbops/mavlink.key
     ```
   *(Files other than regular `32`-byte files with zero group/other permission bits, `mode & 0o077 == 0`, fail closed during `-validate` and startup; key bytes are never written to NATS KV or logs.)*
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
   - **`5 s` post-connect warmup & `clock_sync_locked` holdoff:** On signed links, `bbops` gates `arm`, `mode-teleop`, `mode-autonomous`, `mission-start`, `mission-continue`, `mission-set-current`, `/control/mission/{upload,download,clear}`, and non-zero `#84` velocity nudges (`409 signing_holdoff_active` / `409 clock_sync_unlocked`, visible in `ControlPanel` via `GET /control/status`) until `5 s` after admission/`link_restored` and `clock_sync_locked == true`, while keeping eligible `disarm`, `hold-position`, `mission-pause`, and zero-velocity lease release (`stop`) immediate with zero warmup delay.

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

- **`vehicle_id`:** Copy the canonical `<vkey>` (`"v4-..."` / `"v6-..."`, reported as `vehicle_id` by `GET /control/status`) or use an unambiguous bare `"<sysid>"` (`"1"`..`"254"`). Each entry must resolve to a unique vehicle target; bare-`<sysid>` streams automatically close and report `Video: Unavailable` whenever `>= 2` admitted endpoints share that `sysid` (including across duplicate `bbops-mock-sitl` or `-bridge-sitl` runs or retained `link_lost` keys). Do not put 6-part entity IDs in `-video-config`: `bbops` checks 6-part `vehicle_id` authorities against both the pre-arbitration declared `platform.id` and `ConfigManager`'s post-arbitration suffixed `platform.id` (`internal/host/runtime.go:145,264`), so 6-part entries fail either offline `-validate` or live startup even under custom `-config` files, whereas canonical `<vkey>` passes `-validate`, live startup, and `/control/*`. Because `-video-config` is loaded at `bbops` startup and `GET /video/streams` on browser page load, updating `/tmp/sitl-video.json` to an ephemeral-port simulator's live `<vkey>` requires keeping that simulator/bridge running, restarting `bbops` with `-video-config`, and reloading the browser page.
- **`whep_url` & `allowed_origins`:** Must be a printable-ASCII `http://` or `https://` URL with an explicit `/` path and **zero** embedded userinfo (`user:pass@`), query parameters (`?`), fragments (`#`), or unspecified/multicast/link-local IPs. Non-loopback signaling origins MUST appear in `allowed_origins` (`http(s)://host[:port]` with no path). During signaling, the browser rejects HTTP redirects on `POST` and `DELETE` and requires a readable, credential-free, same-origin `Location` response header before accepting the SDP answer.

### Validate & Launch with SITL / Mock-SITL

```sh
./bin/bbops -validate -video-config /tmp/sitl-video.json
./bin/bbops -ui-dir ui/build -data-dir .bbops/mock-data -video-config /tmp/sitl-video.json
```

With `GOTOOLCHAIN=auto go run ./cmd/bbops-mock-sitl -vehicles 3 -hz 20 -target 127.0.0.1:14550` (or `bbnav sitl` + `-bridge-sitl`) running against that `-video-config` host and a WHEP server (such as MediaMTX) publishing on `127.0.0.1:8889/quad1/whep`:

1. Open `http://127.0.0.1:8080` and select `UXS #1`:
   - In **Fleet (`G`)**, live video plays inside the inset PiP surface with status and **Pause Video** in the `Summary` tab.
   - In **Vehicle (`D`)**, aspect-preserved letterboxed video mounts on the stage (filtered by `Normal`, `NVG`, `FLIR`, and `Noir` WebGL2 sensor optics while `.safety-hud-canvas` `#22c55e`/`#f59e0b`/`#ef4444` safety colors remain invariant) with status and **Pause Video** in `.pilot-toolbar`.
   - Switching to **Diagnostics (`B`)** or **Analysis (`K`)** automatically suspends active WebRTC peer connections, and switching selected vehicles (`1`–`9` in `FleetFilmstrip`) tears down and `DELETE`s the outgoing vehicle's WHEP session before negotiating the newly selected vehicle's stream (preserving any active operator **Pause Video** latch across vehicle switches).
2. **Radio bandwidth shedding (`Pause Video` / `Resume Video`):** Clicking **Pause Video** closes the local `RTCPeerConnection` and media tracks immediately (`Video: Paused`) and sends a single best-effort redirect-free `DELETE` to the validated WHEP session `Location` URL so the vehicle/router stops transmitting RTP/WebRTC video over HaLow or 5G without disturbing `0xB1` telemetry or `/control/*` actuation. Clicking **Resume Video** initiates a fresh WHEP handshake (`Connecting` → `Live`).

---

## 6. Supported Scenarios & Recorded Interoperability Gaps (`bbstack @ c3227154`)

### End-to-End Supported Today (`bbops` ↔ `bbnav sitl` & `bbops-mock-sitl`)

| Scenario | Trigger | Expected Observation |
| :--- | :--- | :--- |
| **Cold-start 3-domain telemetry** | `BBSTACK_DIR=... task demo:sitl` (or `task demo:mock-sitl`) | `Quadcopter (#1)`, `Rover (#2)`, and `SurfaceBoat (#3)` materialize as `.<vkey>` entities in COP canvas, `/ws/telemetry` (`bbops.telemetry.<vkey>`), `/ws/graph`, and `POST /graph-gateway/graphql` with `27` `signal`-profile triples (`26` producer predicates + `entity.indexing.profile`, including `uxs.mission.{state,seq,total,reachedseq}`); `bbops-mock-sitl` boots cruising vehicles armed in `ModeAutonomousVelocity` (`AuthorityCompanionAutonomous`). |
| **Velocity teleop + deadman (`#84`)** | Switch to `Teleop Mode` (`mode-teleop`) or `Hold Position` (`hold-position`), then engage teleop (`POST /control/teleop` with `vehicle_id`, `LOCAL_NED` or `BODY_NED`, `type_mask = 0x07C7`) and stop nudges *(on live `bbnav sitl`, arm first via `Hold to Arm` or `POST /control/command` `action: "arm"`)* | Once armed in `AuthorityCompanionTeleop`, vehicle tracks velocity while nudges stream (`sitl-local`); `bbops` expires lease `< 250 ms` ahead of `bbnav`'s `300 ms` deadman and velocity clamps to `0`. |
| **Option-B SITL Arm / Disarm (`#76 MAV_CMD_USER_1`)** | `600 ms` `Hold to Arm <targetTag>` / state-aware `Disarm` in `ControlPanel.svelte`, or `POST /control/command` (`vehicle_id`) `action: "arm"` / `"disarm"` (`sitl-local` only) | `bbops` routes `sitl-local` `arm` (`param5 = 1`) and `disarm` (`param5 = 0`) over positional `MAV_CMD_USER_1 (31010)` (`param1 = 0, param2 = -1`, resending tracked session drift in `[param3, param4]`), preserving operator `P1`/`P4` preemption and signing warmup/clock-lock gates; non-`sitl-local` links disable `Arm`/`Disarm` (`"Use RC hardware arm switch"`) and reject direct HTTP `arm`/`disarm` with `403 sitl_only_action` (`0` UDP frames). |
| **Positional SITL Fault & Current Lab (`#76 MAV_CMD_USER_1`)** | `SITL Fault & Current Lab` in `ControlPanel.svelte`, or `POST /control/command` (`vehicle_id`, `sitl-local` only) `action: "sitl-companion-blackout"` (`param1 = durMs`, default `350` in `1..=16_777_216`), `"sitl-crsf-override"` (`param1 = 1` inject `P1` / `0` restore `P2`), `"sitl-cross-current"` (`param1 = north`, `param2 = east` m/s) | `bbops` sends `bbstack`'s positional `MAV_CMD_USER_1 (31010)` (`-1` on untouched `param2`/`param5`) and preserves `[0, 0]`-initialized `bbops`-commanded `[north, east]` drift (including explicit `[0, 0]` resets) across subsequent blackout, CRSF, arm, and disarm commands within the session. |
| **Mode switch (`#76 DO_SET_MODE`)** | `POST /control/command` (`vehicle_id`) `action: "mode-autonomous"` or `"mode-teleop"` | `bbops` sends `Param1 = 1` (`MAV_MODE_FLAG_CUSTOM_MODE_ENABLED`) + f32-exact `0xB1` custom-mode word (`0xB1001200` Rover auto, etc.); receives `MAV_RESULT_ACCEPTED`, clears stale teleop velocity, and transitions command entity to `confirmed`; on `mode-autonomous`, `bbops-mock-sitl` smoothly resumes closed-form orbit from the vehicle's current `NED` position without jumping back to startup `homeNED`. |
| **Hold position (`#76 NAV_LOITER_UNLIM`)** | `POST /control/command` (`vehicle_id`) `action: "hold-position"` | Receives `MAV_RESULT_ACCEPTED` and transitions command entity to `confirmed`; `bbops-mock-sitl` stops both commanded and cruise motion cleanly (`vel == [0, 0, 0]` while retaining configured `crossCurrentNED` for subsequent `Teleop`/`Auto` motion), releases non-`P1`/`P4` autonomous authority to `AuthorityCompanionTeleop`, and stages `hold-position`. |
| **`0xB1` 2D integer mission transfer (`/control/mission/*`)** | `POST /control/mission/upload` (`1..=128` `degE7` waypoints, `<= 64 KiB`), `POST /control/mission/download`, `POST /control/mission/clear` (loopback or signed link, non-`mesh-supervisory`, non-`P1`/`P4`) | Upload pre-validates `bbstack` § 2 rules (`400` naming `MAV_MISSION_RESULT`, `0` UDP packets), streams `#44 -> #51/#73 -> #47` with vehicle-driven intermediate `#51` retries, and confirms every `upload` and `clear` via same-slot read-back (`#43 -> #44 [-> #51/#73] -> #47`, preserving `nil` <-> `NaN` `yaw_deg`); `#42 MISSION_CURRENT` projects `not-started` / `no-mission` (`total = 65535`). |
| **`0xB1` 2D mission execution (`#76` `300`/`193`/`224`)** | `POST /control/command` (`vehicle_id`) `action: "mission-start"` (`300`), `"mission-pause"` / `"mission-continue"` (`193`), `"mission-set-current"` (`224`, `param1 = -1..=127`, `param2 = 0|1`) on armed `Rover` / `SurfaceBoat` | Non-retrying `#76` (`Confirmation = 0`); `Rover` and `SurfaceBoat` execute 2D Pure Pursuit across `#42` (`active -> paused -> complete`) and `#46` (`uxs.mission.reachedseq`), deny `Quadcopter` `300` (`MAV_RESULT_DENIED`) and `Running` `#45` clear (`409 mission_denied`), allow immediate stop-exempt `mission-pause` superseding pending `mission-continue`, and hold stationary `hold-position / companion-autonomous` (`paused`, no auto-resume) after `> 300 ms` active-run teleop takeover release. |

### Known Pre-Existing Interoperability Gaps (Pinned to `bbstack @ c3227154686a562c3871e92086ff9cd938d947a9`)

1. **Physical / Bench `MAV_CMD_COMPONENT_ARM_DISARM (400)` (`boxbotix/bbstack#90`):** At `327a2f15`, `bbnav` (`crates/bbnav/src/mavlink.rs:2793-2796`) intentionally returns `MAV_RESULT_DENIED` for `MAV_CMD_COMPONENT_ARM_DISARM (400)` until companion arm-request framing and MCU-side checks land (`boxbotix/bbstack#90`). On `sitl-local`, `bbops` arms and disarms end-to-end via Option-B positional `MAV_CMD_USER_1 (31010)` (`param5 = 1.0 | 0.0`); on physical and mesh links (`direct-bench`, `mesh-high-rate`, `mesh-supervisory`), `bbops` disables `Arm` and `Disarm` in `ControlPanel.svelte` (`"Use RC hardware arm switch"`) and rejects direct `POST /control/command` `arm`/`disarm` calls locally (`403 sitl_only_action`, `0` UDP packets).
2. **Uncommanded Startup / Pre-Restart SITL Drift Reset (`#160`):** At `327a2f15`, `bbnav` (`crates/bbnav/src/mavlink.rs:2822-2863`) and `bbops-mock-sitl` (`internal/mocksitl/swarm.go:1104-1109`) overwrite `[param3, param4]` (`drift_ned_m_s`) on every accepted `MAV_CMD_USER_1 (31010)` directive for non-`Rover` vehicles with no wire unchanged-drift sentinel, and none of the 9 `0xB1` wire messages reports ambient drift separately from total velocity. `bbops` initializes tracked per-vehicle drift to `[0, 0]` on admission (matching cold-start `bbnav sitl`) and updates it after each successful `sitl-cross-current` send; therefore, sending `350 ms Blackout`, `Inject P1 CRSF Override`, or `Disarm` before `Apply Current` resets uncommanded `bbops-mock-sitl` startup current (`SurfaceBoat #3` `[0.5, 0]` m/s) or pre-restart simulator drift to `[0, 0]`. Issue `Apply Current` (`sitl-cross-current`) first when testing non-zero drift; upstream `bbstack` unchanged-drift sentinel support and `bbops` adoption are tracked in `#160`.
3. **Unsigned Loopback-Only `/control/mission/*` Transport Boundary & `bbnav sitl` Signing CLI (`#170`):** In MIT `common.xml` (`b864fb4d6da1ca9edf41ca23669e9a1b5543329c`) and `bbstack @ c3227154686a562c3871e92086ff9cd938d947a9`, `#43` (`3 B`), `#51` (`5 B`), and `#73` (`38 B`) carry no `opaque_id` correlation nonce and `bbnav` answers unsigned `LoopbackTrusted` `#43/#51` statelessly (`opaque_id = 0`, `u8` wrapping `sequence`) while dropping unsigned non-loopback `MISSION_*` under `UntrustedNetworkTelemetryOnly` (`crates/bbnav/src/mavlink.rs:3369-3416`), and `bbnav sitl` (`crates/bbnav/src/sitl.rs:95-150`) does not yet expose `--mavlink-signing-key-file`. Accordingly, `bbops` requires MAVLink v2 signing (`-mavlink-signing-key-file`, `SigningActive == true`) for all non-loopback `/control/mission/{upload,download,clear}` calls (rejecting unsigned non-loopback peers with `403 unsigned_network_mission_unsupported` and `0` UDP datagrams) and enforces 48-bit SHA-256 replay watermarks on signed mission transfers; unsigned `/control/mission/*` is restricted strictly to direct local OS loopback (`127.0.0.1` / `::1`) under OS loopback's non-duplicating `< 256`-packet delivery bound (returning `504 mission_commit_unknown` on any unresolved prior GCS `#43`/`#51` retry across a sequence gap or `>= 256`-packet wrap). Do **not** tunnel or forward remote/network vehicle UDP sockets onto a local loopback bridge without `-mavlink-signing-key-file`; upstream `bbnav sitl` signing-key CLI support and signed loopback mission qualification are tracked in `#170`.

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
