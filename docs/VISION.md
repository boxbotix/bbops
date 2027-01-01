<!-- SPDX-License-Identifier: MIT
Copyright (c) 2027 boxbotix -->

# `bbops` Product Intent

Status: **draft, awaiting owner approval** (2027-01-01). This page states what `bbops` is for. It adds no requirements; those arrive through OpenSpec changes when a pillar gets a milestone.

## Intent

`bbops` is the ground station a robot operator uses to set up, plan, run, and review missions for air, ground, and surface vehicles, on a map that already carries the outside picture they need to do that well. BoxBotix vehicles get the full depth; other MAVLink vehicles in a mixed fleet get a basic, honest level of operation.

## Who it is for

The **robot operator**: one person at one station, responsible for one or a few vehicles. The operating picture exists because an operator cannot operate properly without knowing what else is out there. A feature that serves an observer or commander but not the operator waits.

## Pillars

| Pillar | Have today | Intend | Not now |
| --- | --- | --- | --- |
| **Vehicle operations** | Telemetry, arm and mode, teleop, 2D missions and survey for Rover and Surface Boat, live video | Setup, calibration, firmware update, parameters, preflight checks, air missions with altitude, geofence and rally points, log retrieval; basic operation of other MAVLink vehicles (see below) | Vendor-specific features of other autopilots |
| **Operator's picture** | Offline basemap and terrain, standard map services, cooperative feeds (ADS-B, AIS, weather, TAK, OGC CS API) as contacts, annotations | External services as layers for planning and for operating, including satellite imagery and data derived from it | Merging the same object from several sources into one track; raw sensor detections (radar, RF, camera) |
| **Space and time** | 3D view with terrain and height above ground | Altitude in plans; a time slider the operator drags to see the picture as it was, during a mission and after it; every layer showing when it is from | Predicting or deconflicting future positions |
| **Interoperability** | TAK client: receive, and opt-in sharing of own vehicles | Own vehicles visible to other systems by open standards; more sources through `semconnect` and OGC CS API | Acting as a TAK server |

## Rules that keep external services from becoming debt

1. **One way in.** External services are called by the host, never by the browser, through one adapter pattern with server-side credentials and allowlisted hosts.
2. **Two shapes out.** What an adapter produces is either a *thing* (a contact in the graph) or a *map layer* (tiles or features). A new service fits one of these; it does not get its own display path.
3. **Translate at the edge.** An adapter converts to `bbops` vocabulary on arrival. Nothing downstream knows which provider the data came from, so a bespoke adapter can later be replaced by `semconnect` or OGC CS API without touching the display.
4. **Source, time, freshness on everything.** Every external item states where it came from, when it was observed, and whether it is stale, so an operator never mistakes an old picture for a live one. Contacts do this today. Map layers carry only an attribution string, which must be fixed before dated imagery such as satellite passes is added.
5. **Optional, always.** The station operates fully with every external service absent or unreachable.

## Mixed fleets

A vehicle that does not speak the `bbstack` contract is invisible today. The intent is two levels:

- **BoxBotix vehicles:** everything in the pillars above, including teleop, which depends on the vehicle's own deadman and authority reporting.
- **Other MAVLink vehicles:** see it, arm and disarm it, switch the modes it declares, fly missions, read and write parameters, using standard `common.xml` messages only. What a vehicle does not declare through standard messages is shown as unknown, never guessed. No teleop, because the safety model behind it is BoxBotix-specific.

This stays inside the clean-room policy: standard messages come from the MIT MAVLink definitions, and no vendor source or vendor dialect is read. [PROVENANCE.md](../PROVENANCE.md) rule 2 admits this standard-only profile beside the `bbstack` contract, amended together with this page on the owner's agreement (2027-01-01).

## Looking at the past

When the time slider is anywhere but "now", the screen says so unmistakably and commands act only on live state. An operator must never command a vehicle from a picture of where it used to be.

Likely shape, to be confirmed (#59): the station records what it saw as MCAP, a file format indexed by time. At "now" the screen reads live state as it does today; when the operator drags back, it reads the recording instead. The graph stays the latest-state picture and never becomes a history store.

## Non-goals

- A watch-floor or command-center product.
- Vendor dialects, vendor mode tables, and vendor-specific setup or firmware tooling for third-party autopilots.

## Open items

1. **`bbstack` services.** The setup, calibration, firmware, and parameter needs are filed as boxbotix/bbstack#227, which links this page so the intent travels with the ask. Sequencing waits on their answer.
2. **Time slider spike (#59).** Confirm that a recording still being written can be scrubbed mid-mission, and whether the entity stream the host already keeps can cover the most recent stretch.
