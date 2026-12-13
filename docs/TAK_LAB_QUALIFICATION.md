<!-- SPDX-License-Identifier: MIT
Copyright (c) 2026 boxbotix -->

# TAK Client Lab Qualification Runbook (`M4.2b` Receive / `#21`)

This runbook records the clean-room certificate provisioning steps, host configuration, and per-pair OTS lab qualification matrix required by [`openspec/changes/tak-interop-profile/`](../openspec/changes/tak-interop-profile/design.md) for `#21` (receive-only outbound mTLS TAK client).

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

Run `bbops` with TAK receive enabled:

```sh
./bin/bbops -tak-config ~/.bbops/tak.json
```

## 3. Per-Pair Receive-Direction Qualification Matrix (`#21`)

Per [`openspec/changes/tak-interop-profile/proposal.md`](../openspec/changes/tak-interop-profile/proposal.md), record `passed`, `failed` (with the observed result), or `untested` separately for each exact `(EUD build, TAK Server build)` pair in the `receive` direction (`EUD -> TAK Server :8089 stdssl -> bbops COP`). At least one observed `passed` pair in the `receive` direction is required to close `#21`.

| EUD Client Build | OTS TAK Server Build (`:8089` `stdssl`) | Server Image Digest | Direction | Status | Observed Result / Notes |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **ATAK-CIV `5.3.0`** | **TAK Server Docker `5.3-RELEASE-24`** | *(record `sha256:...` when run)* | `receive` | `untested` | Pending owner OTS TAK Server lab run (`#21` Task 3.3). |
| **WinTAK-CIV `5.3.0`** | **TAK Server Docker `5.3-RELEASE-24`** | *(record `sha256:...` when run)* | `receive` | `untested` | Pending owner OTS TAK Server lab run (`#21` Task 3.3). |
| **iTAK `2.2.0`** | **TAK Server Docker `5.3-RELEASE-24`** | *(record `sha256:...` when run)* | `receive` | `untested` | Pending owner OTS TAK Server lab run (`#21` Task 3.3). |

### Receive-Direction Verification Checklist (Per Lab Pair)

1. Confirm `bbops` connects outbound to `:8089` (`stdssl`) with mutual TLS + strict SAN `ServerName` verification and stays in CoT v2.0 XML past any `t-x-takp-v` offer without emitting `0xbf` bytes or unestablished heartbeats.
2. Confirm EUD responder PLI (`a-f-G-*`) renders on the `bbops` COP map at last-known coordinates (zero dead reckoning) with callsign, `cop.contact.type = "responder"`, `cop.provenance.source = "tak:<server-slug>"`, raw `uid` in `cop.provenance.external-id`, and `live` -> `stale` expiry transition.
3. Confirm an EUD dropped point marker (`b-m-p-*`) renders as `cop.contact.type = "marker"`, never enters `commandableVehicles` / actuation selectors, and is evicted from `ENTITY_STATES` after `expires + 60s`.
4. Confirm temporary TAK Server stop/restart reconnects cleanly with bounded backoff without disturbing local UXS telemetry or `/control/*` actuation.
