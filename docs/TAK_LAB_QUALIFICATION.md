<!-- SPDX-License-Identifier: MIT
Copyright (c) 2026 boxbotix -->

# TAK Client Lab Qualification Runbook (`M4.2b` Receive `#21` & `M4.2c` Outbound Sharing `#22`)

This runbook records the clean-room certificate provisioning steps, host configuration, and per-pair OTS lab qualification matrix for [`openspec/changes/tak-interop-profile/`](../openspec/changes/tak-interop-profile/design.md).

> **Owner-approved deferral disclosure (`#98`):** Live external lab qualification against OTS **TAK Server Docker `5.3-RELEASE-24`** + EUD builds (**ATAK-CIV `5.3.0`**, **WinTAK-CIV `5.3.0`**, **iTAK `2.2.0`**) is deferred for both `#21` (`receive`) and `#22` (`outbound sharing`) to tracked follow-up issue **`#98`**. Every unexecuted pair below is explicitly disclosed as **`untested`** until observed lab measurements are recorded under `#98`; `#21` and `#22` ship verified against clean-room loopback mTLS, fuzzing, reference-model history, mutation, and `task verify` gates.

## 1. Offline `.p12` to `0600` PEM Conversion

`bbops` intentionally avoids in-process PKCS#12 parsing and keeps TLS credentials strictly on the Go host filesystem (never in `ConfigManager` KV, HTTP/WS payloads, or logs). Convert provisioned TAK Server client and truststore `.p12` bundles once offline with `openssl pkcs12`:

```sh
umask 077
mkdir -p ~/.bbops/tak-certs

# Extract trusted CA certificate(s) from the TAK Server truststore
openssl pkcs12 -in truststore-root.p12 -cacerts -nokeys -out ~/.bbops/tak-certs/ca.pem

# Extract client certificate and unencrypted host-local private key
openssl pkcs12 -in bbops-client.p12 -clcerts -nokeys -out ~/.bbops/tak-certs/client.pem
openssl pkcs12 -in bbops-client.p12 -nocerts -nodes -out ~/.bbops/tak-certs/client.key

chmod 0600 ~/.bbops/tak-certs/ca.pem ~/.bbops/tak-certs/client.pem ~/.bbops/tak-certs/client.key
```

## 2. Host Configuration & Offline Validation

Create a receive-only TAK configuration file (for example `~/.bbops/tak.json`):

```json
{
  "enabled": true,
  "server_slug": "lab-tak",
  "address": "tak.lab.internal:8089",
  "server_name": "tak.lab.internal",
  "ca_file": "/path/to/ca.pem",
  "cert_file": "/path/to/client.pem",
  "key_file": "/path/to/client.key"
}
```

Validate offline (verifies syntax, bounds, and PEM parsing without dialing TCP):

```sh
./bin/bbops -validate -tak-config ~/.bbops/tak.json
```

Run `bbops` with TAK receive enabled (outbound vehicle sharing remains **off by default**):

```sh
./bin/bbops -tak-config ~/.bbops/tak.json
```

### Optional Opt-In Vehicle Position Sharing (`#22`)

Outbound sharing defaults to `sharing.enabled: false` with an empty `allow_sysids` list. To opt in selected local UXS vehicles (`1..=254`), add a `sharing` block to `~/.bbops/tak.json`:

```json
{
  "enabled": true,
  "server_slug": "lab-tak",
  "address": "tak.lab.internal:8089",
  "server_name": "tak.lab.internal",
  "ca_file": "/path/to/ca.pem",
  "cert_file": "/path/to/client.pem",
  "key_file": "/path/to/client.key",
  "sharing": {
    "enabled": true,
    "allow_sysids": [1],
    "min_interval_ms": 1000,
    "stale_sec": 15
  }
}
```

- `allow_sysids` explicitly selects controllable ownship vehicle sysids (`1..=254`); unlisted vehicles and imported `cop.provenance.network` contacts never export.
- `min_interval_ms` enforces `>= 1000` (`<= 1 Hz` per vehicle).
- `max_export_age_ms` is optional (`0` uses each vehicle's active `mavlink` link-tier freshness timeout: `3 s` on `sitl-local`/`direct-bench`/`mesh-high-rate`, `10 s` on `mesh-supervisory`). Fixes without measured `hasGlobalPos` or with age `>= max_export_age` are suppressed.
- Validate offline with `./bin/bbops -validate -tak-config ~/.bbops/tak.json` before starting.

## 3. Per-Pair OTS Qualification Matrix (Tracked in `#98`)

Per [`openspec/changes/tak-interop-profile/proposal.md`](../openspec/changes/tak-interop-profile/proposal.md), record `passed`, `failed` (with the observed result), or `untested` separately for each exact `(EUD build, server build)` pair and direction. Live lab execution for both `#21` (`receive`) and `#22` (`outbound sharing`) is tracked in **`#98`**.

| EUD Client Build | Server Peer (`:8089` `stdssl`) | Server Image Digest | Direction | Status | Observed Result / Notes |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **ATAK-CIV `5.3.0`** | **TAK Server Docker `5.3-RELEASE-24`** | *(record `sha256:...` in `#98`)* | `receive` (`#21`) | `untested` | Deferred to `#98`; verified via loopback mTLS only. |
| **WinTAK-CIV `5.3.0`** | **TAK Server Docker `5.3-RELEASE-24`** | *(record `sha256:...` in `#98`)* | `receive` (`#21`) | `untested` | Deferred to `#98`; verified via loopback mTLS only. |
| **iTAK `2.2.0`** | **TAK Server Docker `5.3-RELEASE-24`** | *(record `sha256:...` in `#98`)* | `receive` (`#21`) | `untested` | Deferred to `#98`; verified via loopback mTLS only. |
| **ATAK-CIV `5.3.0`** | **TAK Server Docker `5.3-RELEASE-24`** | *(record `sha256:...` in `#98`)* | `outbound sharing` (`#22`) | `untested` | Deferred to `#98`; verified via loopback mTLS, fuzz, reference-model, and mutation checks only. |
| **WinTAK-CIV `5.3.0`** | **TAK Server Docker `5.3-RELEASE-24`** | *(record `sha256:...` in `#98`)* | `outbound sharing` (`#22`) | `untested` | Deferred to `#98`; verified via loopback mTLS, fuzz, reference-model, and mutation checks only. |
| **iTAK `2.2.0`** | **TAK Server Docker `5.3-RELEASE-24`** | *(record `sha256:...` in `#98`)* | `outbound sharing` (`#22`) | `untested` | Deferred to `#98`; verified via loopback mTLS, fuzz, reference-model, and mutation checks only. |

### Receive-Direction Verification Checklist (`#21`, executed under `#98`)

1. Confirm `bbops` connects outbound to `:8089` (`stdssl`) with mutual TLS + strict SAN `ServerName` verification and stays in CoT v2.0 XML past any `t-x-takp-v` offer without emitting `0xbf` bytes or unestablished heartbeats.
2. Confirm EUD responder PLI (`a-f-G-*`) renders on the `bbops` COP map at last-known coordinates (zero dead reckoning) with callsign, `cop.contact.type = "responder"`, `cop.provenance.source = "tak:<server-slug>"`, raw `uid` in `cop.provenance.external-id`, and `live` -> `stale` expiry transition.
3. Confirm an EUD dropped point marker (`b-m-p-*`) renders as `cop.contact.type = "marker"`, never enters `commandableVehicles` / actuation selectors, and is evicted from `ENTITY_STATES` after `expires + 60s`.
4. Confirm temporary server stop/restart reconnects cleanly with bounded backoff without disturbing local UXS telemetry or `/control/*` actuation.

### Outbound-Sharing Verification Checklist (`#22`, executed under `#98`)

1. Confirm default config (`sharing` omitted or `sharing.enabled: false`) emits zero vehicle CoT events on `:8089`.
2. Enable `sharing.enabled: true` with `allow_sysids: [1]` alongside active UXS `#1` (quadcopter), unlisted UXS `#2`, and an imported `tak:<server-slug>` responder; confirm only UXS `#1` appears on the named TAK EUD (`uid="bbops.<org>.<platform>.uxs.1"`, `type="a-f-A-M-F-Q"`, `hae="9999999.0"` for MSL-only MAVLink sources, `ce="9999999.0"`, `le="9999999.0"`, callsign `UXS-1`, optional `<track>` only on fresh moving ground velocity) at `<= 1 Hz` while UXS `#2` and imported contacts never export.
3. Confirm server echoes of `bbops.<org>.<platform>.uxs.1` are dropped by `bbops` (`EchoDropped` increments) without creating a duplicate COP contact in `ENTITY_STATES`.
4. Stop UXS `#1` global position updates past `3 s` (`10 s` on `mesh-supervisory`) and confirm outbound sharing suppresses stale fixes; interrupt and restore `:8089` connectivity across multiple position updates and confirm reconnect sends current eligible state only (zero backlog replay) while local `20 Hz` telemetry and `/control/*` actuation remain unimpaired.
