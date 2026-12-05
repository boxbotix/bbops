# Side-by-Side `boxbotix/bbstack` SITL & Mock-SITL Operator Runbook

This runbook connects `bbops` (standalone Go SKG host + Svelte 5 COP/GCS UI) to either:

1. **Live `boxbotix/bbstack` SITL** pinned to upstream commit `327a2f1549f6e274d1e0d1c8db49c453cfb7ab5b` (`bbnav sitl`, which embeds `bbsim` physics and virtual reflex nodes behind one MAVLink v2 UDP socket), or
2. **Standalone pure-Go `bbops-mock-sitl`** (`cmd/bbops-mock-sitl`, `1..=25` synthetic `0xB1` vehicles implementing the exact `bbstack @ 327a2f1549f6e274d1e0d1c8db49c453cfb7ab5b` command contract, zero Rust toolchain required).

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

Both `bbops` and `bbnav sitl` bind their own MAVLink v2 UDP sockets, and `bbnav sitl` waits to learn its GCS peer address from the first decoded inbound MAVLink v2 frame before emitting telemetry (`crates/bbnav/src/sitl.rs:698-731`). To avoid port collisions and establish cold-start discovery regardless of startup order, use **distinct loopback ports** with `-mavlink-peer`:

- **`bbops`** binds **`127.0.0.1:14550`** (`-mavlink-udp-port 14550`) and passes **`-mavlink-peer 127.0.0.1:14551`**, which sends standard GCS `#0 HEARTBEAT` frames (`sysid = 255`, `MAV_TYPE_GCS = 6`) from `127.0.0.1:14550` until `bbnav sitl` replies and at least one vehicle is admitted (halting discovery probes automatically once live).
- **`bbnav sitl`** binds **`127.0.0.1:14551`** (`--mavlink-udp 127.0.0.1:14551`), learns `last_peer = 127.0.0.1:14550` on the first GCS `#0 HEARTBEAT`, and immediately streams `quad` (`sysid 1`), `rover` (`sysid 2`), and `boat` (`sysid 3`) telemetry back to `127.0.0.1:14550`.

### Option A — Single-Command Live Launch (`task demo:sitl`)

```sh
BBSTACK_DIR=/path/to/bbstack task demo:sitl
```

`task demo:sitl` builds `ui/build` and `./bin/bbops` if needed, starts `bbnav sitl --vehicles quad,rover,boat --sysid-base 1 --mavlink-udp 127.0.0.1:14551` in the background (with cleanup trap on exit), and launches `./bin/bbops -ui-dir ui/build -data-dir .bbops/sitl-data -mavlink-udp-port 14550 -mavlink-peer 127.0.0.1:14551`.

### Option B — Manual Two-Terminal Bring-Up

1. **Terminal 1 — Start `bbnav sitl` (all three domains on `:14551`):**
   ```sh
   cd "$BBSTACK_DIR"
   cargo run --release -p bbnav -- sitl --vehicles quad,rover,boat --sysid-base 1 --mavlink-udp 127.0.0.1:14551
   ```
   *(Single-domain bench runs accept `--vehicles quad`, `--vehicles rover`, or `--vehicles boat`.)*

2. **Terminal 2 — Start `bbops` on `:14550` probing `:14551`:**
   ```sh
   ./bin/bbops -ui-dir ui/build -data-dir .bbops/sitl-data -mavlink-udp-port 14550 -mavlink-peer 127.0.0.1:14551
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

## 4. Supported Scenarios & Recorded Interoperability Gaps (`bbstack @ 327a2f15`)

### End-to-End Supported Today (`bbops` ↔ `bbnav sitl` & `bbops-mock-sitl`)

| Scenario | Trigger | Expected Observation |
| :--- | :--- | :--- |
| **Cold-start 3-domain telemetry** | `BBSTACK_DIR=... task demo:sitl` (or `task demo:mock-sitl`) | `Quadcopter (#1)`, `Rover (#2)`, and `SurfaceBoat (#3)` appear in COP canvas, `/ws/telemetry`, `/ws/graph`, and `POST /graph-gateway/graphql` with `23` `signal`-profile predicates. |
| **Velocity teleop + deadman (`#84`)** | Engage teleop (`POST /control/teleop`, `LOCAL_NED` or `BODY_NED`, `type_mask = 0x07C7`), then stop nudges | Vehicle tracks velocity while nudges stream (`sitl-local`); `bbops` expires lease `< 250 ms` ahead of `bbnav`'s `300 ms` deadman and velocity clamps to `0`. |
| **Mode switch (`#76 DO_SET_MODE`)** | `POST /control/command` `action: "mode-autonomous"` or `"mode-teleop"` | `bbops` sends `Param1 = 1` (`MAV_MODE_FLAG_CUSTOM_MODE_ENABLED`) + f32-exact `0xB1` custom-mode word (`0xB1001200` Rover auto, etc.); receives `MAV_RESULT_ACCEPTED`, clears stale teleop velocity, and transitions command entity to `confirmed`. |
| **Hold position (`#76 NAV_LOITER_UNLIM`)** | `POST /control/command` `action: "hold-position"` | Receives `MAV_RESULT_ACCEPTED`, clears teleop motion, and stages `hold-position`. |

### Known Pre-Existing Interoperability Gaps (Pinned to `bbstack @ 327a2f1549f6e274d1e0d1c8db49c453cfb7ab5b`)

1. **`MAV_CMD_COMPONENT_ARM_DISARM (400)`:** At `327a2f15`, `bbnav` (`crates/bbnav/src/mavlink.rs:2793-2796`) intentionally returns `MAV_RESULT_DENIED` for both arm and disarm over MAVLink until `boxbotix/bbstack#90` lands; SITL arming is controlled via the synthetic CRSF arm switch (`MAV_CMD_USER_1` `param5`). `bbops-mock-sitl` mirrors this denial faithfully.
2. **`MAV_CMD_USER_1 (31010)` SITL Fault Injection Encoding:** At `327a2f15`, `bbnav` (`crates/bbnav/src/mavlink.rs:2822-2863`) expects **positional** parameters:
   - `param1 = trunk_blackout_ms` (exact integer `0..=16_777_216`, `0` unchanged),
   - `param2 = crsf_override_active` (`< 0` unchanged, `0.0` off, `1.0` on),
   - `param3, param4 = drift_ned_m_s` (`[north, east]` m/s; water current on boat, wind on quad, ignored on rover),
   - `param5 = arm_switch_high` (`< 0` unchanged, `0.0` disarmed, `1.0` armed).
   Pre-existing `bbops` M3.1 control code (`internal/control/service.go:1054-1073`) instead emits selector-based `param1 = 1|2|3` payloads (for example, blackout sends `param1 = 1, param2 = 350`, which `bbnav` and `bbops-mock-sitl` reject with `MAV_RESULT_DENIED` because `param2 = 350` is not a valid switch value). Reconciling `internal/control/service.go` + `internal/e2eharness` + UI fault buttons onto `bbstack`'s positional `MAV_CMD_USER_1` schema is tracked separately so M3.1's existing E2E contract stays undisturbed in `#12`.

---

## 5. Reproducing the 65-Second 20-Vehicle Throughput Soak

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
