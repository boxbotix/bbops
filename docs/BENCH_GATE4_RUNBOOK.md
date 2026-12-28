# Physical Bench Gate 4 Operator Runbook (`bbops` ↔ CM5 `bbnav`)

This runbook documents the exact workstation and CM5 invocations and verification steps for `bbstack` M1b **Bench Gate 4** (pre-EKF passive LAN UDP telemetry, instant hardware transition bursts, attitude-gated `Local NED` frame selection, and keyless-LAN unsigned `#76 COMMAND_LONG` → wire `#77 COMMAND_ACK (MAV_RESULT_DENIED)` verification).

---

## 1. Prerequisites & Network Topology

- **Workstation (`bbops`):**
  - Built static UI + standalone Go binary:
    ```sh
    task build
    ```
  - Static or DHCP bench LAN IP `<WORKSTATION_IP>` (for example `192.168.50.10`) reachable from the CM5 on UDP `:14550`.
- **Companion Computer (CM5 running `bbnav` attached to ARK FPV MCU trunk):**
  - Bench LAN IP `<CM5_IP>` (for example `192.168.50.2`).
  - No MAVLink v2 signing key configured yet (keyless-LAN Bench Gate 4; authenticated LAN C2 signing ships in `#113`).

---

## 2. Exact Invocation Commands

### Terminal 1 — Workstation (`bbops`)

Bind **only** `mavlink-ingest` UDP `:14550` to the bench LAN interface pinned explicitly to the CM5 IP, keeping the HTTP front door (`127.0.0.1:8080`) and both internal UI WebSockets (`127.0.0.1:8081`, `127.0.0.1:8082`) local-only:

```sh
./bin/bbops \
  -ui-dir ui/build \
  -data-dir .bbops/bench-gate4-data \
  -mavlink-bind-host <WORKSTATION_IP> \
  -mavlink-allow-peer <CM5_IP>
```

*Repeat `-mavlink-allow-peer <ip-or-cidr>` once per additional authorized bench peer (one IP or CIDR per occurrence). Non-loopback binds without `-mavlink-allow-peer`—or with catch-all prefixes such as `0.0.0.0/0`, `::/0`, or `::ffff:0.0.0.0/96`—fail closed before opening sockets.*

Validate configuration offline before binding sockets:

```sh
./bin/bbops -validate \
  -mavlink-bind-host <WORKSTATION_IP> \
  -mavlink-allow-peer <CM5_IP>
```

Open `http://127.0.0.1:8080` in the workstation browser.

### Terminal 2 — CM5 (`bbnav`)

Push passive pre-EKF `0xB1` MAVLink v2 UDP telemetry (`1 Hz` `#0 HEARTBEAT`, `2 Hz` `#1 SYS_STATUS`, `#253 STATUSTEXT`) to the workstation using the `bbnav trunk` subcommand with explicit LAN UDP bind opt-in:

```sh
bbnav trunk \
  --mavlink-udp 0.0.0.0:14550 \
  --mavlink-allow-network-bind \
  --mavlink-peer <WORKSTATION_IP>:14550
```

*You may also bind a specific CM5 LAN interface IP with `--mavlink-udp <CM5_IP>:14550` alongside `--mavlink-allow-network-bind`; both `--mavlink-udp` and `--mavlink-peer` require literal IP:port socket addresses (hostnames are rejected by `bbnav`).*

---

## 3. Bench Gate 4 Verification Checklist

1. **Pose-less pre-EKF health & freshness (no `#31/#32/#33`):**
   - Confirm `Telemetry` (`WS #1`) reports `Live` (`connected`) and `Fleet data` (`WS #2`) reports `Live · synced`.
   - Select `UXS #1` from the filmstrip and check the topbar authority banner plus the **Diagnostics** (`B`) and **Analysis** (`K`) workspaces:
     - Link tier badge: **`Bench`** (`direct-bench`),
     - Vehicle domain (`quadcopter`, `rover`, or `surface-boat`),
     - **`Clock: LOCKED`** and **`Trunk: OK`** in **Diagnostics**,
     - Active `ControlAuthority` led in plain English (for example **`Manual mode selected · disarmed`** while disarmed in `Vehicle`, or **`Manual mode selected`** / **`Manual control ready`** when armed and eligible, with **`P2 CompanionTeleop · companion-teleop`** in the badge tooltip),
     - **`DISARMED`**, and companion mode in **Analysis → Grounded Provenance** (`uxs.mode.companion`).
   - Wait at least `10 s` with zero `#31`/`#32`/`#33` pose frames and confirm the vehicle stays live (never `STALE` or `LINK LOST`).

2. **Attitude-gated frame selection (`Local NED` default, `Body NED` disabled):**
   - In **Vehicle → Guarded Actuation**, verify the frame selector defaults to **`Local NED`** and the **`Body NED (requires attitude)`** option is disabled while the vehicle lacks `#31 ATTITUDE_QUATERNION`.
   - Confirm the `SITL Fault & Current Lab` drawer is hidden on `direct-bench`.

3. **Instant RC-override transition burst (`P1 DirectCrsfOverride`):**
   - Flip the physical RC transmitter override switch on, then off.
   - Verify the authority banner transitions immediately to **`RC pilot override · ground station locked`** (tooltip **`P1 DirectCrsfOverride · direct-crsf-override`**, recording the Lane 3 `heartbeat_edge` in the **Diagnostics** transition timeline), then returns to **`Manual mode selected · disarmed`** (**`P2 CompanionTeleop`**).

4. **Instant companion trunk-pull transition burst (`P4 McuFailsafe`):**
   - Pull (or interrupt) the CM5↔ARK FPV UART trunk link, then reconnect it.
   - Verify **`Trunk: FAULT`** and **`Vehicle failsafe active · manual control unavailable`** (tooltip **`P4 McuFailsafe · mcu-failsafe`**, keeping `Telemetry` **`Live`** while the burst datagrams arrive) surface immediately in the **Vehicle** abnormal strip, authority banner, and **Diagnostics** transition timeline without waiting for the periodic SKG tick, then recover to **`Trunk: OK`** once reconnected.

5. **Keyless-LAN unsigned `#76 COMMAND_LONG` → wire `#77 COMMAND_ACK (MAV_RESULT_DENIED)`:**
   - Ensure the vehicle is in an authority state that transmits `#76` on the wire (see Section 4 below; **`P2 CompanionTeleop`, disarmed** — shown as **`Manual mode selected · disarmed`** — is the standard Bench Gate 4 state).
   - Click **`Hold Position`** in **Vehicle → Guarded Actuation**.
   - Verify the command status badge transitions `PENDING` → **`REJECTED`** with `Denied by vehicle` (`MAV_RESULT_DENIED`) detail, while vehicle state (`DISARMED`, `Manual mode selected · disarmed` / `P2 CompanionTeleop`, `Bench`, selection, and `Local NED`) remains completely unmutated.

---

## 4. Local Safety Gate vs. Wire `MAV_RESULT_DENIED` Authority Matrix

Before running step 5, check the vehicle's current `ControlAuthority` and arming state. `bbops` locally refuses certain states before UDP serialization (`0` packets transmitted), whereas other states transmit unsigned `#76 COMMAND_LONG` over the LAN so `bbnav` returns wire `#77 COMMAND_ACK (MAV_RESULT_DENIED)`:

| Vehicle State (`ControlAuthority` / `armed`) | Standard Mode / Stop Commands (`Hold Position`, `Teleop Mode`, `Auto Mode`) | `Arm` & `Disarm` (`direct-bench`) | `SITL Fault Lab` (`MAV_CMD_USER_1`) |
| :--- | :--- | :--- | :--- |
| **`P1 DirectCrsfOverride`** (armed or disarmed) | **Locally gated** (`409 authority_preempted`; UI disabled; `0` UDP frames) | **Locally gated** (`403 sitl_only_action: Use RC hardware arm switch`; `Arm` hidden on `P1`, `Disarm` disabled with `"Use RC hardware arm switch"`; `0` UDP frames) | **Locally gated** (`403 sitl_only_action`; hidden on `direct-bench`) |
| **`P4 McuFailsafe` + `ARMED`** | **Locally gated** (`409 authority_preempted`; UI disabled; `0` UDP frames) | **Locally gated** (`403 sitl_only_action: Use RC hardware arm switch`; `Arm` hidden on `P4`, `Disarm` disabled with `"Use RC hardware arm switch"`; `0` UDP frames) | **Locally gated** |
| **`P4 McuFailsafe` + `DISARMED`** | **Transmits `#76`** (`Hold Position`, `Teleop Mode`, `Auto Mode`) → wire `#77 COMMAND_ACK (MAV_RESULT_DENIED)` | **Locally gated** (`403 sitl_only_action: Use RC hardware arm switch`; `Arm` hidden on `P4`, `Disarm` disabled; `0` UDP frames) | **Locally gated** |
| **`P2 CompanionTeleop` or `P3 CompanionAutonomous` + `DISARMED`** *(recommended for Gate 4 step 5)* | **Transmits `#76`** (`Hold Position`, `Teleop Mode`, `Auto Mode` on single click) → wire `#77 COMMAND_ACK (MAV_RESULT_DENIED)` | **Locally gated** (`403 sitl_only_action: Use RC hardware arm switch`; `Hold to Arm` and `Disarm` disabled in UI with `"Use RC hardware arm switch"`; `0` UDP frames) | **Locally gated** |
| **`P2 CompanionTeleop` or `P3 CompanionAutonomous` + `ARMED`** | **Transmits `#76`** (`Hold Position`, `Teleop Mode`, `Auto Mode`) → wire `#77 COMMAND_ACK (MAV_RESULT_DENIED)` | **Locally gated** (`403 sitl_only_action: Use RC hardware arm switch`; `Hold to Arm` and `Disarm` disabled in UI with `"Use RC hardware arm switch"`; `0` UDP frames) | **Locally gated** |

> **Tip:** If clicking **`Hold Position`** appears disabled on the bench, check whether the RC transmitter switch is holding **`P1 DirectCrsfOverride`** (which `bbops` intentionally gates locally). Move the RC switch to companion mode (**`P2 CompanionTeleop`**, disarmed) so `bbops` transmits the unsigned `#76` frame on the wire and exercises `bbnav`'s wire `MAV_RESULT_DENIED` path.
