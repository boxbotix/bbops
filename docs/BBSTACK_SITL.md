# Side-by-Side `boxbotix/bbstack` SITL & Mock-SITL Operator Runbook

This runbook connects `bbops` (standalone Go SKG host + Svelte 5 COP/GCS UI) to either:

1. **Live `boxbotix/bbstack` SITL** (`bbsim` physics + `bbnav --mavlink-udp 127.0.0.1:14550`), or
2. **Standalone pure-Go `bbops-mock-sitl`** (`cmd/bbops-mock-sitl`, `1..=25` synthetic `0xB1` vehicles, zero Rust toolchain required).

Both speak the exact clean-room `common.xml` `0xB1` Edge Contract (`#0`, `#1`, `#31`, `#32`, `#33`, `#76`, `#77`, `#84`, `#253`) on local UDP `127.0.0.1:14550`.

---

## 1. Prerequisites

- **`bbops` built locally:**
  ```sh
  task build
  ```
  Produces static Svelte 5 UI assets in `ui/build` and `./bin/bbops`.
- **For live `bbstack` SITL only:** a local checkout of `boxbotix/bbstack` with Rust/Cargo installed (`export BBSTACK_DIR=/path/to/bbstack`).

---

## 2. Option A — Live `boxbotix/bbstack` SITL (`bbsim` + `bbnav`)

### Quick Start via `task demo:sitl`

```sh
BBSTACK_DIR=/path/to/bbstack task demo:sitl
```

`task demo:sitl` verifies `ui/build`, builds `./bin/bbops` if absent, boots `bbops` listening on `http://127.0.0.1:8080` and MAVLink UDP `127.0.0.1:14550`, and prints the exact side-by-side `bbstack` launch commands (or runs them automatically when `BBSTACK_DIR` is set and `cargo` is on `PATH`).

### Manual Multi-Terminal Bring-Up (Recommended for Fault Injection)

1. **Terminal 1 — Start `bbops` host:**
   ```sh
   ./bin/bbops -ui-dir ui/build -data-dir .bbops/sitl-data
   ```
   Wait for `bbops host ready` (`http://127.0.0.1:8080`, `mavlink_udp=127.0.0.1:14550`, loopback-only `:8081`/`:8082`).

2. **Terminal 2 — Start `bbstack` SITL (`bbsim` + `bbnav`) for a domain:**
   - **Quadcopter (`sysid 1`):**
     ```sh
     cd "$BBSTACK_DIR"
     cargo run --release -p bbsim -- --domain quadcopter --sysid 1 &
     cargo run --release -p bbnav -- --sitl --domain quadcopter --sysid 1 --mavlink-udp 127.0.0.1:14550
     ```
   - **Rover (`sysid 2`):**
     ```sh
     cd "$BBSTACK_DIR"
     cargo run --release -p bbsim -- --domain rover --sysid 2 &
     cargo run --release -p bbnav -- --sitl --domain rover --sysid 2 --mavlink-udp 127.0.0.1:14550
     ```
   - **USV SurfaceBoat (`sysid 3` with cross-current crabbing):**
     ```sh
     cd "$BBSTACK_DIR"
     cargo run --release -p bbsim -- --domain surface-boat --sysid 3 &
     cargo run --release -p bbnav -- --sitl --domain surface-boat --sysid 3 --mavlink-udp 127.0.0.1:14550
     ```

3. **Browser — Open COP/GCS UI:**
   Navigate to `http://127.0.0.1:8080`. Confirm all connected vehicles render in the COP canvas with `sitl-local` link tier and live 20 Hz kinematics on `/ws/telemetry` plus 4 Hz `ENTITY_STATES` updates on `/ws/graph`.

---

## 3. Option B — Standalone Pure-Go Swarm (`bbops-mock-sitl`, No Rust)

1. **Terminal 1 — Start `bbops` host:**
   ```sh
   task build && ./bin/bbops -ui-dir ui/build -data-dir .bbops/mock-data
   ```
2. **Terminal 2 — Start `bbops-mock-sitl` (default 3 vehicles: Quadcopter #1, Rover #2, crabbing SurfaceBoat #3; supports `1..=25`):**
   ```sh
   task demo:mock-sitl
   # Or custom swarm size / rate:
   VEHICLES=20 HZ=20 task demo:mock-sitl
   ```

---

## 4. Operator Qualification & Fault-Injection Scenarios

All scenarios below work identically against live `bbstack` SITL (`sitl-local`) and `bbops-mock-sitl` (all fault injections use standard `common.xml` `#76 COMMAND_LONG` with `MAV_CMD_USER_1 = 31010`, refused outside `sitl-local`):

| Scenario | Target Domain | Trigger in `bbops` UI / `POST /control/*` | Expected Observation |
| :--- | :--- | :--- | :--- |
| **Velocity teleop + deadman** | Quadcopter (`#1`) | Engage teleop (`Space` / `POST /control/teleop` at 20 Hz), then release keys without clicking Stop | Vehicle accelerates along commanded NED/Body vector; `bbops` expires lease `< 250 ms` (ahead of `bbnav`'s `300 ms` deadman), emits zero `#84`, and clamps velocity to `0`. |
| **Mode switch (`0xB1` word)** | Rover (`#2`) | Click **Autonomous** (`POST /control/command` `action: "mode-autonomous"`) | `bbops` sends f32-exact `0xB1` `DO_SET_MODE` (`0xB1001200`), receives `#77 COMMAND_ACK` (`ACCEPTED`), transitions command entity to `confirmed`, and updates authority to `companion-autonomous`. |
| **Companion trunk blackout** | Quadcopter (`#1`) | Trigger **SITL Blackout** (`action: "sitl-companion-blackout"`, `param1: 350`) | `MAV_CMD_USER_1 (1, 350)` flips authority to `mcu-failsafe` (`P4`), increments `failsafes`, emits instant Lane 3 `heartbeat_edge` + `failsafe_increment`, revokes teleop, and recovers to `hold-position` after `350 ms`. |
| **P1 RC / CRSF override preemption** | SurfaceBoat (`#3`) | Trigger **SITL CRSF Override** (`action: "sitl-crsf-override"`, `param1: 1`) during active teleop | Authority flips to `direct-crsf-override` (`P1`), UI teleop disengages synchronously with latched `PREEMPTED` banner, further `#84` nudges are refused until restored (`param1: -1`) and re-engaged. |
| **USV cross-current crabbing** | SurfaceBoat (`#3`) | Trigger **SITL Cross-Current** (`action: "sitl-cross-current"`, `param1: 2.5, param2: 0.5`) | Boat bow heading remains distinct from velocity track vector; COP canvas displays crab-angle drift arrow matching Fossen kinematic drift. |

---

## 5. Reproducing the 65-Second 20-Vehicle Throughput Soak

```sh
task soak
# Optional: write structured JSON metrics to a file
BBOPS_SOAK_REPORT_PATH=/tmp/bbops-soak.json task soak
```

Baseline qualification numbers are recorded in [docs/perf/m3-2-swarm-soak-2026-12-05.md](perf/m3-2-swarm-soak-2026-12-05.md).
