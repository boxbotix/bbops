// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { flushSync, mount, tick, unmount } from "svelte";
import { describe, expect, it, vi } from "vitest";
import {
  TelemetryTraceBook,
  lookupMeasuredSysStatus,
} from "../bench/ring-buffer";
import { createDiagnosticsDraftStore } from "../bench/tuning-rack";
import ControlPanel from "../components/ControlPanel.svelte";
import WorkspaceShell from "../components/WorkspaceShell.svelte";
import { buildStoreVehicleCollisionIndex } from "../hud/store-bindings";
import {
  buildFilmstripItems,
  type FleetFreshnessContext,
} from "../hud/view-model";
import { createSkgStore, type VehicleEntityState } from "../stores/skg.svelte";
import { createTelemetryStore } from "../stores/telemetry.svelte";
import {
  MockWebSocketRig,
  buildVehicleStoredPayload,
  createSeededRng,
  makeTriple,
} from "../stores/test-helpers";
import { createViewportStore } from "../stores/viewport.svelte";
import {
  type ControlAuthority,
  type LinkTier,
  MAX_TRACKED_VEHICLE_KEYS,
  resolveVehicleKey,
} from "../uxs";
import { handleViewportHotkey } from "../viewport/hotkeys";
import {
  COMMIT_UNKNOWN_BANNER_TEXT,
  CONTROL_MISSION_DOWNLOAD_PATH,
  MAX_MISSION_LAT_E7,
  MAX_MISSION_LON_E7,
  MIN_MISSION_LAT_E7,
  MIN_MISSION_LON_E7,
  type ControlClient,
  type ControlCommandRequest,
  type ControlCommandWireResult,
  type ControlResponse,
  type ControlStatusWireResult,
  type ControlTeleopRequest,
  type DiscreteCommandAction,
  type DiscreteCommandPhase,
  buildRestoredMissionEntry,
  createActuationController,
  createControlClient,
  createMissionPlanStore,
  evaluateCommittedMissionEntry,
  evaluateMissionFloorAttribution,
  extractLatestVehicleCommand,
  isDefinitelyNonMutatingMissionRefusal,
  parseMissionTimestampNs,
  resolveLiveActuationSafety,
  validateMissionDownloadResponse,
} from "./actuation.svelte";

const realPerfNow = performance.now.bind(performance);

function buildTransitionFrame(
  sysid: number,
  opts: {
    seq?: number;
    kind?:
      "heartbeat_edge" | "failsafe_increment" | "link_lost" | "link_restored";
    armed?: boolean;
    authority?: ControlAuthority;
    authorityIncarnation?: string;
    authorityEpoch?: number;
    observationRev?: number;
    companionMode?:
      "disarmed" | "hold-position" | "teleop-velocity" | "autonomous-velocity";
    linkTier?: LinkTier;
    timestamp?: number;
    endpoint?: string;
    vehicleKey?: string;
    entityId?: string;
  } = {},
): string {
  return JSON.stringify({
    type: "data",
    subject: `bbops.telemetry.events.${opts.vehicleKey ?? sysid}`,
    payload: {
      sysid,
      ...(opts.vehicleKey !== undefined
        ? { vehicle_key: opts.vehicleKey }
        : {}),
      ...(opts.endpoint !== undefined ? { endpoint: opts.endpoint } : {}),
      entity_id:
        opts.entityId ??
        `boxbotix.local.robotics.uxs.vehicle.${opts.vehicleKey ?? sysid}`,
      domain: "quadcopter",
      seq: opts.seq ?? 1,
      msg_id: 0,
      kind: opts.kind ?? "heartbeat_edge",
      reasons: ["authority"],
      armed: opts.armed ?? true,
      authority: opts.authority ?? "companion-teleop",
      ...(opts.authorityIncarnation !== undefined
        ? { authority_incarnation: opts.authorityIncarnation }
        : {}),
      ...(opts.authorityEpoch !== undefined
        ? { authority_epoch: opts.authorityEpoch }
        : {}),
      ...(opts.observationRev !== undefined
        ? { observation_rev: opts.observationRev }
        : {}),
      companion_mode: opts.companionMode ?? "teleop-velocity",
      link_tier: opts.linkTier ?? "mesh-high-rate",
      flags: {
        clock_sync_locked: true,
        teleop_deadman_clamped: false,
        crsf_link_healthy: true,
        companion_trunk_healthy: true,
      },
      failsafes: 0,
      timestamp: opts.timestamp ?? Date.parse("2026-11-24T11:00:05.000Z"),
    },
  });
}

function buildCommandEntityFrame(opts: {
  id: string;
  revision: number;
  sysid: number;
  target?: string;
  peer?: string;
  cmdId?: number;
  action: string;
  phase: DiscreteCommandPhase;
  ackResult?: number;
  detail?: string;
  issuedMs: number;
  updatedMs: number;
}): string {
  const ts = new Date(opts.updatedMs).toISOString();
  return JSON.stringify({
    type: "put",
    bucket: "ENTITY_STATES",
    key: opts.id,
    revision: opts.revision,
    payload: {
      id: opts.id,
      updated_at: ts,
      triples: [
        makeTriple(opts.id, "uxs.command.sysid", opts.sysid, {
          source: "control_0xb1",
          timestamp: ts,
        }),
        ...(opts.target !== undefined
          ? [
              makeTriple(opts.id, "uxs.command.target", opts.target, {
                source: "control_0xb1",
                timestamp: ts,
              }),
            ]
          : []),
        ...(opts.peer !== undefined
          ? [
              makeTriple(opts.id, "uxs.command.peer", opts.peer, {
                source: "control_0xb1",
                timestamp: ts,
              }),
            ]
          : []),
        makeTriple(opts.id, "uxs.command.cmdid", opts.cmdId ?? 400, {
          source: "control_0xb1",
          timestamp: ts,
        }),
        makeTriple(opts.id, "uxs.command.action", opts.action, {
          source: "control_0xb1",
          timestamp: ts,
        }),
        makeTriple(opts.id, "uxs.command.phase", opts.phase, {
          source: "control_0xb1",
          timestamp: ts,
        }),
        makeTriple(opts.id, "uxs.command.ackresult", opts.ackResult ?? -1, {
          source: "control_0xb1",
          timestamp: ts,
        }),
        makeTriple(
          opts.id,
          "uxs.command.detail",
          opts.detail ??
            (opts.phase === "commit_unknown"
              ? COMMIT_UNKNOWN_BANNER_TEXT
              : "Awaiting COMMAND_ACK"),
          {
            source: "control_0xb1",
            timestamp: ts,
          },
        ),
        makeTriple(opts.id, "uxs.command.issuedms", opts.issuedMs, {
          source: "control_0xb1",
          timestamp: ts,
        }),
        makeTriple(opts.id, "uxs.command.updatedms", opts.updatedMs, {
          source: "control_0xb1",
          timestamp: ts,
        }),
      ],
    },
  });
}

describe("M3.1 Actuation Client, Controller & ControlPanel (OQ2 + OQ3 Option A)", () => {
  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  it("posts non-retrying /control/command and /control/teleop envelopes and extracts latest SKG command entity per sysid", async () => {
    const fetchCalls: Array<{ url: string; body: unknown }> = [];
    let failNext = false;
    const client = createControlClient({
      baseUrl: "http://127.0.0.1:8080/",
      fetchImpl: (async (input, init) => {
        fetchCalls.push({
          url: String(input),
          body: JSON.parse(String(init?.body ?? "{}")),
        });
        if (failNext) {
          throw new Error("simulated socket reset");
        }
        return new Response(
          JSON.stringify({
            ok: true,
            result: {
              command_id: "boxbotix.local.robotics.uxs.command.s1c1",
              sysid: 1,
              cmd_id: 17,
              action: "hold-position",
              phase: "pending",
              detail: "Awaiting COMMAND_ACK",
              issued_ms: 1700000000100,
            },
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }) as typeof fetch,
    });

    const okRes = await client.submitCommand({
      sysid: 1,
      action: "hold-position",
    });
    expect(okRes.ok).toBe(true);
    expect(fetchCalls).toHaveLength(1);
    expect(fetchCalls[0]).toEqual({
      url: "http://127.0.0.1:8080/control/command",
      body: { sysid: 1, action: "hold-position" },
    });

    // Network failure never auto-retries (strictly 1 fetch attempt).
    failNext = true;
    const netErr = await client.submitTeleop({
      sysid: 1,
      frame: "local-ned",
      vx: 1.5,
      vy: 0,
      vz: 0,
      yaw_rate: 0,
      engage: true,
    });
    expect(netErr).toEqual({
      ok: false,
      error: {
        code: "network_error",
        message: "simulated socket reset",
        status: 0,
      },
    });
    expect(fetchCalls).toHaveLength(2);

    const skgStore = createSkgStore();
    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: 1,
      }),
    );
    skgStore.ingestRawFrame(
      buildCommandEntityFrame({
        id: "boxbotix.local.robotics.uxs.command.s1c1",
        revision: 2,
        sysid: 1,
        cmdId: 17,
        action: "hold-position",
        phase: "commit_unknown",
        issuedMs: 1000,
        updatedMs: 2500,
      }),
    );
    skgStore.ingestRawFrame(
      buildCommandEntityFrame({
        id: "boxbotix.local.robotics.uxs.command.s1c2",
        revision: 3,
        sysid: 1,
        cmdId: 400,
        action: "disarm",
        phase: "confirmed",
        ackResult: 0,
        detail: "Accepted by vehicle",
        issuedMs: 3000,
        updatedMs: 3050,
      }),
    );
    skgStore.ingestRawFrame(
      buildCommandEntityFrame({
        id: "boxbotix.local.robotics.uxs.command.s2c1",
        revision: 4,
        sysid: 2,
        cmdId: 400,
        action: "arm",
        phase: "pending",
        issuedMs: 9000,
        updatedMs: 9000,
      }),
    );

    const latestSys1 = extractLatestVehicleCommand(
      skgStore.entities.values(),
      1,
    );
    expect(latestSys1?.id).toBe("boxbotix.local.robotics.uxs.command.s1c2");
    expect(latestSys1?.phase).toBe("confirmed");
    expect(
      extractLatestVehicleCommand(skgStore.entities.values(), 2)?.action,
    ).toBe("arm");
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  it("enforces Engage Teleop gate, synchronous CRSF preemption latch, mesh-supervisory collapse, commit_unknown zero-retry UX, sitl-local lab gating, and #41/#43 non-actuating boundaries", async () => {
    vi.useFakeTimers();
    try {
      const nowMs = Date.parse("2026-11-24T11:00:01.000Z");
      const ws1Rig = new MockWebSocketRig();
      const ws2Rig = new MockWebSocketRig();
      const skgStore = createSkgStore({
        url: "ws://127.0.0.1:8082/ws",
        createSocket: ws2Rig.createSocket,
        now: () => nowMs,
      });
      const telemetryStore = createTelemetryStore({
        url: "ws://127.0.0.1:8081/ws",
        createSocket: ws1Rig.createSocket,
        now: () => nowMs,
      });
      telemetryStore.connect();
      skgStore.connect();
      ws1Rig.latest.serverOpen();
      ws2Rig.latest.serverOpen();
      const viewportStore = createViewportStore({ skgStore });
      const diagnosticsDraftStore = createDiagnosticsDraftStore();

      const commandCalls: ControlCommandRequest[] = [];
      const teleopCalls: ControlTeleopRequest[] = [];
      let nextCmdSeq = 0;

      const controlClient: ControlClient = {
        async submitCommand(req) {
          commandCalls.push(req);
          nextCmdSeq += 1;
          return {
            ok: true,
            result: {
              command_id: `boxbotix.local.robotics.uxs.command.s${req.sysid}c${nextCmdSeq}`,
              sysid: req.sysid,
              cmd_id: req.action === "hold-position" ? 17 : 400,
              action: req.action,
              phase: "pending",
              detail: "Awaiting COMMAND_ACK",
              issued_ms: nowMs,
            },
          };
        },
        async submitTeleop(req) {
          teleopCalls.push(req);
          return {
            ok: true,
            result: {
              sysid: req.sysid,
              lease_active: !req.stop,
              expires_ms: nowMs + 240,
            },
          };
        },
      };

      const quadSitl = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
        },
        { observedAt: "2026-11-24T11:00:00.900Z" },
      );
      const roverMesh = buildVehicleStoredPayload(
        2,
        {
          "uxs.domain.kind": "rover",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "mesh-high-rate",
          "uxs.health.armed": true,
        },
        { observedAt: "2026-11-24T11:00:00.900Z" },
      );

      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: quadSitl.id,
          revision: 1,
          payload: quadSitl,
        }),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: roverMesh.id,
          revision: 2,
          payload: roverMesh,
        }),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 2,
        }),
      );

      viewportStore.selectEntity(quadSitl.id);
      viewportStore.setWorkspace("pilot");

      const hostEl = document.createElement("div");
      document.body.appendChild(hostEl);
      const app = mount(WorkspaceShell, {
        target: hostEl,
        props: {
          telemetryStore,
          skgStore,
          viewportStore,
          controlClient,
          diagnosticsDraftStore,
          now: () => nowMs,
        },
      });
      flushSync();

      // 1. SITL Fault & Current Lab is visible on sitl-local Quadcopter (#1).
      expect(
        hostEl.querySelector('[data-testid="control-panel"]'),
      ).not.toBeNull();
      expect(
        hostEl.querySelector('[data-testid="sitl-lab-toggle"]'),
      ).not.toBeNull();

      // Pad keys do nothing BEFORE Engage Teleop is clicked.
      const padEl = hostEl.querySelector(
        '[data-testid="teleop-velocity-pad"]',
      ) as HTMLDivElement;
      padEl.dispatchEvent(
        new KeyboardEvent("keydown", { key: "w", bubbles: true }),
      );
      flushSync();
      expect(teleopCalls).toHaveLength(0);

      // 2. Click Engage Teleop -> sends initial #84 with engage=true, then hold 'd' on focused pad.
      const engageBtn = hostEl.querySelector(
        '[data-testid="teleop-engage-btn"]',
      ) as HTMLButtonElement;
      engageBtn.click();
      await Promise.resolve();
      flushSync();

      expect(teleopCalls).toHaveLength(1);
      expect(teleopCalls[0]).toMatchObject({
        sysid: 1,
        vx: 0,
        vy: 0,
        engage: true,
      });

      const keyDEvent = new KeyboardEvent("keydown", {
        key: "d",
        bubbles: true,
        cancelable: true,
      });
      padEl.dispatchEvent(keyDEvent);
      await Promise.resolve();
      flushSync();
      expect(keyDEvent.defaultPrevented).toBe(true);
      expect(
        hostEl.querySelector('[data-testid="teleop-axes-readout"]')
          ?.textContent,
      ).toContain("vy: 4.0 m/s");

      // Advance 100ms -> 20 Hz timer emits two more #84 nudges.
      await vi.advanceTimersByTimeAsync(100);
      flushSync();
      const countBeforePreempt = teleopCalls.length;
      expect(countBeforePreempt).toBeGreaterThanOrEqual(4);

      // 3. Inject P1 direct-crsf-override on WS1 -> teleop disengages and timer clears synchronously inside
      // ingestRawFrame (before any flushSync, microtask, or timer tick), preemption banner latches,
      // and restoring P2 companion-teleop does NOT resume #84 nudges until explicit re-engage!
      const controlPanelEl = hostEl.querySelector(
        '[data-testid="control-panel"]',
      ) as HTMLElement;
      expect(controlPanelEl.dataset.engaged).toBe("true");
      // Movement key remains actively held with nonzero axes immediately before the independent P1 WS #1 edge.
      expect(
        hostEl.querySelector('[data-testid="teleop-axes-readout"]')
          ?.textContent,
      ).toContain("vy: 4.0 m/s");
      const timersBeforePreempt = vi.getTimerCount();
      const preemptFrame = buildTransitionFrame(1, {
        seq: 2,
        kind: "heartbeat_edge",
        authority: "direct-crsf-override",
        companionMode: "hold-position",
        linkTier: "sitl-local",
        timestamp: nowMs + 100,
      });
      telemetryStore.ingestRawFrame(preemptFrame);
      // Synchronous transition-callback checks before flushSync(), microtasks, or timer ticks:
      // both the 20 Hz teleop interval and lease-expiry timer clear synchronously on ingest.
      expect(vi.getTimerCount()).toBe(timersBeforePreempt - 2);
      const keyAfterPreempt = new KeyboardEvent("keydown", {
        key: "w",
        bubbles: true,
        cancelable: true,
      });
      padEl.dispatchEvent(keyAfterPreempt);
      expect(keyAfterPreempt.defaultPrevented).toBe(false);
      flushSync();

      expect(controlPanelEl.dataset.engaged).toBe("false");
      const preemptBannerText =
        hostEl.querySelector('[data-testid="control-preemption-banner"]')
          ?.textContent ?? "";
      expect(preemptBannerText).toContain("PREEMPTED");
      expect(preemptBannerText).toContain(
        "RC pilot override · ground station locked",
      );
      expect(
        hostEl.querySelector('[data-testid="teleop-axes-readout"]')
          ?.textContent,
      ).toContain("vy: 0.0 m/s");

      await vi.advanceTimersByTimeAsync(200);
      expect(teleopCalls).toHaveLength(countBeforePreempt);

      // Restore P2 companion-teleop -> preemption banner remains latched and zero #84 packets fire!
      telemetryStore.ingestRawFrame(
        buildTransitionFrame(1, {
          seq: 3,
          kind: "heartbeat_edge",
          authority: "companion-teleop",
          companionMode: "teleop-velocity",
          linkTier: "sitl-local",
          timestamp: nowMs + 300,
        }),
      );
      flushSync();
      await vi.advanceTimersByTimeAsync(200);
      expect(teleopCalls).toHaveLength(countBeforePreempt);
      expect(
        hostEl.querySelector('[data-testid="control-preemption-banner"]'),
      ).not.toBeNull();

      // Explicit re-engage clears preemption banner, and subsequent real-browser pointerdown -> pad blur -> click on Disengage Teleop disengages cleanly!
      engageBtn.click();
      await Promise.resolve();
      flushSync();
      expect(
        (hostEl.querySelector('[data-testid="control-panel"]') as HTMLElement)
          .dataset.engaged,
      ).toBe("true");
      expect(
        hostEl.querySelector('[data-testid="control-preemption-banner"]'),
      ).toBeNull();

      engageBtn.dispatchEvent(new Event("pointerdown", { bubbles: true }));
      padEl.dispatchEvent(new FocusEvent("blur", { relatedTarget: engageBtn }));
      engageBtn.click();
      await Promise.resolve();
      flushSync();
      expect(
        (hostEl.querySelector('[data-testid="control-panel"]') as HTMLElement)
          .dataset.engaged,
      ).toBe("false");
      expect(teleopCalls.at(-1)).toMatchObject({
        sysid: 1,
        vx: 0,
        stop: true,
      });

      // 4. Discrete Hold Position command -> commit_unknown -> zero UI retries!
      const holdBtn = hostEl.querySelector(
        '[data-testid="cmd-hold-position"]',
      ) as HTMLButtonElement;
      holdBtn.click();
      await Promise.resolve();
      flushSync();
      expect(commandCalls).toHaveLength(1);
      expect(commandCalls[0]).toEqual({ sysid: 1, action: "hold-position" });

      skgStore.ingestRawFrame(
        buildCommandEntityFrame({
          id: "boxbotix.local.robotics.uxs.command.s1c1",
          revision: 3,
          sysid: 1,
          cmdId: 17,
          action: "hold-position",
          phase: "commit_unknown",
          issuedMs: nowMs,
          updatedMs: nowMs + 1600,
        }),
      );
      flushSync();

      const statusBadge = hostEl.querySelector(
        '[data-testid="control-command-status"]',
      ) as HTMLElement;
      expect(statusBadge.dataset.phase).toBe("commit_unknown");
      expect(statusBadge.textContent).toContain(COMMIT_UNKNOWN_BANNER_TEXT);
      await vi.advanceTimersByTimeAsync(3000);
      expect(commandCalls).toHaveLength(1);

      // 5. Select non-SITL Rover (#2): SITL lab is absent; transition Rover (#2) to mesh-supervisory -> pad collapses!
      viewportStore.selectEntity(roverMesh.id);
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="sitl-lab-toggle"]'),
      ).toBeNull();

      const roverEngage = hostEl.querySelector(
        '[data-testid="teleop-engage-btn"]',
      ) as HTMLButtonElement;
      roverEngage.click();
      await Promise.resolve();
      flushSync();
      const roverTeleopBeforeCollapse = teleopCalls.length;

      telemetryStore.ingestRawFrame(
        buildTransitionFrame(2, {
          seq: 4,
          kind: "heartbeat_edge",
          authority: "companion-teleop",
          companionMode: "teleop-velocity",
          linkTier: "mesh-supervisory",
          timestamp: nowMs + 500,
        }),
      );
      flushSync();

      expect(
        hostEl.querySelector('[data-testid="control-supervisory-only"]'),
      ).not.toBeNull();
      expect(
        hostEl.querySelector('[data-testid="teleop-velocity-pad"]'),
      ).toBeNull();
      await vi.advanceTimersByTimeAsync(250);
      expect(teleopCalls).toHaveLength(roverTeleopBeforeCollapse);

      // 6. Global #41 workspace hotkeys and #43 Diagnostics draft edits fire ZERO control requests!
      const cmdBeforeHotkeys = commandCalls.length;
      const teleopBeforeHotkeys = teleopCalls.length;
      for (const key of ["g", "d", "b", "k", "l", "h", "Escape"]) {
        handleViewportHotkey({ key }, viewportStore);
      }
      viewportStore.setWorkspace("bench");
      flushSync();

      const stagedView = diagnosticsDraftStore.stageParam(
        skgStore.getCommandableVehicle(roverMesh.id),
        "uxs.limits.max_groundspeed_mps",
        8.5,
      );
      expect(stagedView).not.toBeNull();
      flushSync();

      expect(commandCalls).toHaveLength(cmdBeforeHotkeys);
      expect(teleopCalls).toHaveLength(teleopBeforeHotkeys);

      unmount(app);
      hostEl.remove();
      telemetryStore.disconnect();
      skgStore.disconnect();
    } finally {
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  it("matches reference model across 40 seeded interaction histories (engage, hold keys, supervisory collapse, P1/P4 preemption, P2 recovery latch, commit_unknown)", async () => {
    let engagedBoundaries = 0;
    let supervisoryCollapses = 0;
    let crsfPreemptions = 0;
    let failsafePreemptions = 0;
    let p2RecoveryStayedDisengaged = 0;
    let commitUnknownTransitions = 0;
    let focusLossReleases = 0;

    for (let seed = 1; seed <= 40; seed += 1) {
      const rng = createSeededRng(seed * 7919);
      let clockMs = 1_700_000_000_000;
      let perfClockMs = 100;

      const ws1Rig = new MockWebSocketRig();
      const ws2Rig = new MockWebSocketRig();
      const skgStore = createSkgStore({
        url: "ws://127.0.0.1:8082/ws",
        createSocket: ws2Rig.createSocket,
        now: () => clockMs,
      });
      const telemetryStore = createTelemetryStore({
        url: "ws://127.0.0.1:8081/ws",
        createSocket: ws1Rig.createSocket,
        now: () => clockMs,
      });
      telemetryStore.connect();
      skgStore.connect();
      ws1Rig.latest.serverOpen();
      ws2Rig.latest.serverOpen();

      let cmdCounter = 0;
      let kvRev = 1;
      const sentCommands: ControlCommandRequest[] = [];
      const sentTeleops: ControlTeleopRequest[] = [];

      // Manual deterministic timer harness for controller.
      const timerState: { cb: (() => void) | null } = { cb: null };
      const controller = createActuationController({
        telemetryStore,
        skgStore,
        now: () => clockMs,
        perfNow: () => {
          perfClockMs += 0.05;
          return perfClockMs;
        },
        setIntervalFn: (cb) => {
          timerState.cb = cb;
          return 1 as unknown as ReturnType<typeof setInterval>;
        },
        clearIntervalFn: () => {
          timerState.cb = null;
        },
        client: {
          async submitCommand(req) {
            sentCommands.push(req);
            cmdCounter += 1;
            return {
              ok: true,
              result: {
                command_id: `boxbotix.local.robotics.uxs.command.s1c${cmdCounter}`,
                sysid: req.sysid,
                cmd_id: 17,
                action: req.action,
                phase: "pending",
                detail: "Awaiting COMMAND_ACK",
                issued_ms: clockMs,
              },
            };
          },
          async submitTeleop(req) {
            sentTeleops.push(req);
            return {
              ok: true,
              result: {
                sysid: req.sysid,
                lease_active: !req.stop,
                expires_ms: clockMs + 240,
              },
            };
          },
        },
      });

      const initialVehicle = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
        },
        { observedAt: new Date(clockMs).toISOString() },
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: initialVehicle.id,
          revision: kvRev++,
          payload: initialVehicle,
        }),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: kvRev++,
        }),
      );

      // Independent reference model state for vehicle #1:
      let refArmed = true;
      let refAuthority: ControlAuthority = "companion-teleop";
      let refLinkTier: LinkTier = "sitl-local";
      let refEngaged = false;
      let refLatched = false;
      const cmdModel: {
        phase: DiscreteCommandPhase | null;
        id: string | null;
      } = { phase: null, id: null };
      let seq = 1;

      controller.reconcileVehicle(skgStore.getVehicle(initialVehicle.id));

      for (let step = 0; step < 55; step += 1) {
        clockMs += 50;
        const vehicle = skgStore.getVehicle(initialVehicle.id)!;
        const op = Math.floor(rng() * 8);

        if (op === 0) {
          // Attempt Engage Teleop
          const canEngage =
            refArmed &&
            refAuthority === "companion-teleop" &&
            refLinkTier !== "mesh-supervisory";
          const ok = await controller.engageTeleop(vehicle);
          expect(ok).toBe(canEngage);
          if (canEngage) {
            refEngaged = true;
            refLatched = false;
            engagedBoundaries += 1;
          }
        } else if (op === 1) {
          // Hold key W / release W on pad
          const handled = controller.handlePadKeyDown({ key: "w" });
          expect(handled).toBe(refEngaged);
          if (refEngaged) {
            expect(controller.axes.vx).toBeGreaterThan(0);
            controller.handlePadKeyUp({ key: "w" });
            expect(controller.axes.vx).toBe(0);
          } else {
            expect(controller.axes.vx).toBe(0);
          }
        } else if (op === 2) {
          // Timer tick
          const before = sentTeleops.length;
          timerState.cb?.();
          await Promise.resolve();
          if (refEngaged) {
            expect(sentTeleops.length).toBe(before + 1);
          } else {
            expect(sentTeleops.length).toBe(before);
          }
        } else if (op === 3) {
          // P1 CRSF Override or P4 MCU Failsafe transition
          const nextAuth: ControlAuthority =
            rng() < 0.5 ? "direct-crsf-override" : "mcu-failsafe";
          refAuthority = nextAuth;
          refEngaged = false;
          refLatched = true;
          if (cmdModel.phase === "pending") {
            cmdModel.phase = "preempted";
          }
          seq = (seq + 1) % 256;
          telemetryStore.ingestRawFrame(
            buildTransitionFrame(1, {
              seq,
              kind: "heartbeat_edge",
              armed: refArmed,
              authority: refAuthority,
              companionMode: "hold-position",
              linkTier: refLinkTier,
              timestamp: clockMs,
            }),
          );
          if (nextAuth === "direct-crsf-override") {
            crsfPreemptions += 1;
          } else {
            failsafePreemptions += 1;
          }
          expect(controller.lastPreemptLatencyMs).not.toBeNull();
          expect(controller.lastPreemptLatencyMs!).toBeLessThan(2);
        } else if (op === 4) {
          // Restore P2 companion-teleop (must NOT auto-re-engage!)
          const wasLatched = refLatched;
          refAuthority = "companion-teleop";
          refArmed = true;
          seq = (seq + 1) % 256;
          telemetryStore.ingestRawFrame(
            buildTransitionFrame(1, {
              seq,
              kind: "heartbeat_edge",
              armed: true,
              authority: "companion-teleop",
              companionMode: "teleop-velocity",
              linkTier: refLinkTier,
              timestamp: clockMs,
            }),
          );
          if (wasLatched) {
            p2RecoveryStayedDisengaged += 1;
            expect(controller.engaged).toBe(false);
            expect(controller.preemptionLatch).not.toBeNull();
          }
        } else if (op === 5) {
          // Switch LinkTier between sitl-local and mesh-supervisory
          refLinkTier =
            refLinkTier === "mesh-supervisory"
              ? "sitl-local"
              : "mesh-supervisory";
          if (refLinkTier === "mesh-supervisory" && refEngaged) {
            refEngaged = false;
            supervisoryCollapses += 1;
          }
          seq = (seq + 1) % 256;
          telemetryStore.ingestRawFrame(
            buildTransitionFrame(1, {
              seq,
              kind: "heartbeat_edge",
              armed: refArmed,
              authority: refAuthority,
              companionMode: "teleop-velocity",
              linkTier: refLinkTier,
              timestamp: clockMs,
            }),
          );
        } else if (op === 6) {
          // Focus loss / blur
          if (refEngaged) {
            focusLossReleases += 1;
          }
          refEngaged = false;
          controller.handleFocusLoss();
          await Promise.resolve();
        } else {
          // Discrete Hold Position command -> commit_unknown -> confirmed on SKG
          if (refAuthority === "companion-teleop") {
            const cmdCountBefore = sentCommands.length;
            const res = await controller.sendDiscreteCommand(
              vehicle,
              "hold-position",
            );
            expect(res.ok).toBe(true);
            expect(sentCommands.length).toBe(cmdCountBefore + 1);
            refEngaged = false;
            if (res.ok) {
              cmdModel.id = res.result.command_id;
              cmdModel.phase = "commit_unknown";
              skgStore.ingestRawFrame(
                buildCommandEntityFrame({
                  id: cmdModel.id,
                  revision: kvRev++,
                  sysid: 1,
                  cmdId: 17,
                  action: "hold-position",
                  phase: "commit_unknown",
                  issuedMs: clockMs,
                  updatedMs: clockMs + 10,
                }),
              );
              commitUnknownTransitions += 1;
              expect(controller.latestCommand?.phase).toBe("commit_unknown");
              expect(sentCommands.length).toBe(cmdCountBefore + 1);
            }
          }
        }

        // Assert controller invariants match reference model after every step!
        expect(controller.engaged).toBe(refEngaged);
        expect(controller.preemptionLatch !== null).toBe(refLatched);
        expect(controller.axes).toEqual({
          vx: 0,
          vy: 0,
          vz: 0,
          yawRate: 0,
        });
        if (!refEngaged) {
          expect(timerState.cb).toBeNull();
        }
        if (cmdModel.phase !== null) {
          expect(controller.latestCommand?.phase).toBe(cmdModel.phase);
        }
      }

      controller.dispose();
    }

    expect(engagedBoundaries).toBeGreaterThan(20);
    expect(supervisoryCollapses).toBeGreaterThan(5);
    expect(crsfPreemptions).toBeGreaterThan(15);
    expect(failsafePreemptions).toBeGreaterThan(15);
    expect(p2RecoveryStayedDisengaged).toBeGreaterThan(15);
    expect(commitUnknownTransitions).toBeGreaterThan(15);
    expect(focusLossReleases).toBeGreaterThan(5);
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  it("releases engaged teleop synchronously on first override with finite unfaked performance.now() latency and checks <2ms vs >=2ms perfNow budget", async () => {
    const nowMs = Date.parse("2026-11-24T11:05:00.000Z");
    const ws1Rig = new MockWebSocketRig();
    const ws2Rig = new MockWebSocketRig();
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8082/ws",
      createSocket: ws2Rig.createSocket,
      now: () => nowMs,
    });
    const telemetryStore = createTelemetryStore({
      url: "ws://127.0.0.1:8081/ws",
      createSocket: ws1Rig.createSocket,
      now: () => nowMs,
    });
    telemetryStore.connect();
    skgStore.connect();
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();
    const veh = buildVehicleStoredPayload(
      1,
      {
        "uxs.domain.kind": "quadcopter",
        "uxs.authority.state": "companion-teleop",
        "uxs.mode.companion": "teleop-velocity",
        "uxs.link.tier": "sitl-local",
        "uxs.health.armed": true,
      },
      { observedAt: new Date(nowMs - 100).toISOString() },
    );
    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: veh.id,
        revision: 1,
        payload: veh,
      }),
    );
    skgStore.ingestRawFrame(
      JSON.stringify({ type: "synced", bucket: "ENTITY_STATES", revision: 1 }),
    );

    const assertWithinTwoMs = (latencyMs: number | null): void => {
      if (latencyMs === null || latencyMs >= 2) {
        throw new Error(
          `preemption release exceeded 2ms budget: ${String(latencyMs)}ms`,
        );
      }
    };

    const realController = createActuationController({
      telemetryStore,
      skgStore,
      now: () => nowMs,
      perfNow: realPerfNow,
      client: {
        async submitCommand() {
          throw new Error("unused");
        },
        async submitTeleop(req) {
          return {
            ok: true,
            result: {
              sysid: req.sysid,
              lease_active: !req.stop,
              expires_ms: nowMs + 240,
            },
          };
        },
      },
    });

    const engaged = await realController.engageTeleop(
      skgStore.getVehicle(veh.id),
    );
    expect(engaged).toBe(true);
    realController.handlePadKeyDown({ key: "w" });
    expect(realController.axes.vx).toBeGreaterThan(0);

    // First override: assert synchronous disengagement and zero sticks immediately when ingestRawFrame returns (before any await or flush), and verify unfaked performance.now() latency is finite.
    telemetryStore.ingestRawFrame(
      buildTransitionFrame(1, {
        seq: 10,
        kind: "heartbeat_edge",
        authority: "direct-crsf-override",
        companionMode: "hold-position",
        linkTier: "sitl-local",
        timestamp: nowMs + 50,
      }),
    );
    expect(realController.engaged).toBe(false);
    expect(realController.axes).toEqual({
      vx: 0,
      vy: 0,
      vz: 0,
      yawRate: 0,
    });
    expect(realController.lastPreemptLatencyMs).not.toBeNull();
    expect(Number.isFinite(realController.lastPreemptLatencyMs)).toBe(true);
    expect(realController.lastPreemptLatencyMs!).toBeGreaterThanOrEqual(0);
    realController.dispose();

    // Use injected perfNow to check reported latency and strict < 2 ms budget below 2 ms, at 2 ms, and above 2 ms.
    for (const [idx, sample] of (
      [
        { deltaMs: 1.25, passesBudget: true },
        { deltaMs: 2, passesBudget: false },
        { deltaMs: 2.75, passesBudget: false },
      ] as const
    ).entries()) {
      let simulatedPerfMs = 50;
      let firstRead = true;
      const injectedController = createActuationController({
        telemetryStore,
        skgStore,
        now: () => nowMs,
        perfNow: () => {
          if (firstRead) {
            firstRead = false;
            return simulatedPerfMs;
          }
          simulatedPerfMs += sample.deltaMs;
          return simulatedPerfMs;
        },
      });
      telemetryStore.ingestRawFrame(
        buildTransitionFrame(1, {
          seq: 11 + idx,
          kind: "heartbeat_edge",
          authority: "mcu-failsafe",
          companionMode: "hold-position",
          linkTier: "sitl-local",
          timestamp: nowMs + 100 + idx * 50,
        }),
      );
      expect(injectedController.lastPreemptLatencyMs).toBe(sample.deltaMs);
      if (sample.passesBudget) {
        expect(() =>
          assertWithinTwoMs(injectedController.lastPreemptLatencyMs),
        ).not.toThrow();
      } else {
        expect(() =>
          assertWithinTwoMs(injectedController.lastPreemptLatencyMs),
        ).toThrow(/exceeded 2ms budget/);
      }
      injectedController.dispose();
    }
    telemetryStore.disconnect();
    skgStore.disconnect();
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  it("blocks Engage Teleop and disengages active #84 teleop on stale SKG (feed_stale, observation_timeout, and unchanged reconnect replay), then re-enables without auto-engaging on genuine live recovery", async () => {
    vi.useFakeTimers();
    try {
      let clockMs = Date.parse("2026-11-24T11:10:01.000Z");
      const ws1Rig = new MockWebSocketRig();
      const ws2Rig = new MockWebSocketRig();
      const skgStore = createSkgStore({
        url: "ws://127.0.0.1:8082/ws",
        createSocket: ws2Rig.createSocket,
        now: () => clockMs,
      });
      const telemetryStore = createTelemetryStore({
        url: "ws://127.0.0.1:8081/ws",
        createSocket: ws1Rig.createSocket,
        now: () => clockMs,
      });
      telemetryStore.connect();
      skgStore.connect();
      ws1Rig.latest.serverOpen();
      ws2Rig.latest.serverOpen();

      const teleopCalls: ControlTeleopRequest[] = [];
      const controlClient: ControlClient = {
        async submitCommand() {
          throw new Error("unused");
        },
        async submitTeleop(req) {
          teleopCalls.push(req);
          return {
            ok: true,
            result: {
              sysid: req.sysid,
              lease_active: !req.stop,
              expires_ms: clockMs + 240,
            },
          };
        },
      };

      const viewportStore = createViewportStore({ skgStore });
      const freshVeh = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
        },
        { observedAt: new Date(clockMs - 100).toISOString() },
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: freshVeh.id,
          revision: 1,
          payload: freshVeh,
        }),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );
      viewportStore.selectEntity(freshVeh.id);
      viewportStore.setWorkspace("pilot");

      const hostEl = document.createElement("div");
      document.body.appendChild(hostEl);
      const app = mount(WorkspaceShell, {
        target: hostEl,
        props: {
          telemetryStore,
          skgStore,
          viewportStore,
          controlClient,
          now: () => clockMs,
        },
      });
      flushSync();

      const engageBtn = () =>
        hostEl.querySelector(
          '[data-testid="teleop-engage-btn"]',
        ) as HTMLButtonElement;
      expect(engageBtn().disabled).toBe(false);

      // Engage #84 teleop while fresh.
      engageBtn().click();
      await Promise.resolve();
      flushSync();
      expect(
        (hostEl.querySelector('[data-testid="control-panel"]') as HTMLElement)
          .dataset.engaged,
      ).toBe("true");
      expect(teleopCalls).toHaveLength(1);

      // 1) Advance clock past observation_timeout (> 5000ms without SKG update): 20 Hz timer disengages and sends stop=true, and HUD shows LAST KNOWN while Engage Teleop is disabled!
      clockMs += 6_000;
      await vi.advanceTimersByTimeAsync(1_050);
      flushSync();
      expect(
        (hostEl.querySelector('[data-testid="control-panel"]') as HTMLElement)
          .dataset.engaged,
      ).toBe("false");
      expect(engageBtn().disabled).toBe(true);
      expect(
        hostEl.querySelector('[data-testid="pilot-freshness-chip"]')
          ?.textContent,
      ).toContain("LAST KNOWN");
      expect(teleopCalls.at(-1)).toMatchObject({ sysid: 1, stop: true });
      const countAfterTimeout = teleopCalls.length;
      await vi.advanceTimersByTimeAsync(200);
      expect(teleopCalls).toHaveLength(countAfterTimeout);

      // 2) Simulate WS #2 disconnect + reconnect replaying the SAME unchanged pre-disconnect snapshot (`stateReplayedUnchanged === true`):
      // Engage Teleop MUST remain disabled despite skgStore.synced === true!
      ws2Rig.latest.serverDrop(1006, "dropped");
      await vi.advanceTimersByTimeAsync(600);
      ws2Rig.latest.serverOpen();
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: freshVeh.id,
          revision: 1,
          payload: freshVeh,
        }),
      );
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );
      flushSync();

      const replayedVeh = skgStore.getVehicle(freshVeh.id)!;
      expect(replayedVeh.stateReplayedUnchanged).toBe(true);
      const replaySafety = resolveLiveActuationSafety(
        replayedVeh,
        telemetryStore,
        skgStore,
        undefined,
        clockMs,
      );
      expect(replaySafety.fresh).toBe(false);
      expect(replaySafety.canEngageTeleop).toBe(false);
      expect(engageBtn().disabled).toBe(true);

      // 3) Explicit feed_stale triple also keeps Engage Teleop disabled even with fresh timestamp.
      const feedStaleVeh = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "cop.feed.status": "stale",
        },
        { observedAt: new Date(clockMs).toISOString() },
      );
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: feedStaleVeh.id,
          revision: 2,
          payload: feedStaleVeh,
        }),
      );
      flushSync();
      expect(engageBtn().disabled).toBe(true);

      // 4) Genuine live SKG recovery (`cop.feed.status: live`, new observedAt) re-enables Engage Teleop WITHOUT auto-engaging!
      clockMs += 100;
      const recoveredVeh = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "cop.feed.status": "live",
        },
        { observedAt: new Date(clockMs).toISOString() },
      );
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: recoveredVeh.id,
          revision: 3,
          payload: recoveredVeh,
        }),
      );
      flushSync();

      expect(engageBtn().disabled).toBe(false);
      expect(
        (hostEl.querySelector('[data-testid="control-panel"]') as HTMLElement)
          .dataset.engaged,
      ).toBe("false");
      await vi.advanceTimersByTimeAsync(200);
      expect(teleopCalls).toHaveLength(countAfterTimeout);

      unmount(app);
      hostEl.remove();
      telemetryStore.disconnect();
      skgStore.disconnect();
    } finally {
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  it("coalesces rapid pointer moves to 20 Hz with monotonic session/seq fencing and stops #84 traffic when selected vehicle is poisoned or removed without blur", async () => {
    vi.useFakeTimers();
    try {
      const clockMs = Date.parse("2026-11-24T11:20:01.000Z");
      const ws1Rig = new MockWebSocketRig();
      const ws2Rig = new MockWebSocketRig();
      const skgStore = createSkgStore({
        url: "ws://127.0.0.1:8082/ws",
        createSocket: ws2Rig.createSocket,
        now: () => clockMs,
      });
      const telemetryStore = createTelemetryStore({
        url: "ws://127.0.0.1:8081/ws",
        createSocket: ws1Rig.createSocket,
        now: () => clockMs,
      });
      telemetryStore.connect();
      skgStore.connect();
      ws1Rig.latest.serverOpen();
      ws2Rig.latest.serverOpen();

      const teleopCalls: ControlTeleopRequest[] = [];
      let holdNextNudgeResolver: (() => void) | null = null;
      let holdNextNudge = false;

      const controlClient: ControlClient = {
        async submitCommand() {
          throw new Error("unused");
        },
        async submitTeleop(req) {
          teleopCalls.push(req);
          if (holdNextNudge && !req.stop && !req.engage) {
            holdNextNudge = false;
            await new Promise<void>((resolve) => {
              holdNextNudgeResolver = resolve;
            });
            return {
              ok: false,
              error: {
                code: "teleop_session_stopped",
                message: "teleop session has already been stopped",
                status: 409,
              },
            };
          }
          return {
            ok: true,
            result: {
              sysid: req.sysid,
              lease_active: !req.stop,
              expires_ms: clockMs + 240,
            },
          };
        },
      };

      const viewportStore = createViewportStore({ skgStore });
      const veh = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
        },
        { observedAt: new Date(clockMs - 100).toISOString() },
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: veh.id,
          revision: 1,
          payload: veh,
        }),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );
      viewportStore.selectEntity(veh.id);
      viewportStore.setWorkspace("pilot");

      const hostEl = document.createElement("div");
      document.body.appendChild(hostEl);
      const app = mount(WorkspaceShell, {
        target: hostEl,
        props: {
          telemetryStore,
          skgStore,
          viewportStore,
          controlClient,
          now: () => clockMs,
        },
      });
      flushSync();

      // 1) Engage teleop -> session S1 minted with seq=1.
      const engageBtn = () =>
        hostEl.querySelector(
          '[data-testid="teleop-engage-btn"]',
        ) as HTMLButtonElement;
      engageBtn().click();
      await Promise.resolve();
      flushSync();
      expect(teleopCalls).toHaveLength(1);
      const session1 = teleopCalls[0]!.session;
      expect(session1).toBeTruthy();
      expect(teleopCalls[0]!.seq).toBe(1);

      // 2) 25 rapid pointerdown/pointermove updates within <50ms coalesce onto a single 20 Hz timer POST!
      const padEl = () =>
        hostEl.querySelector(
          '[data-testid="teleop-velocity-pad"]',
        ) as HTMLDivElement;
      vi.spyOn(padEl(), "getBoundingClientRect").mockReturnValue({
        left: 0,
        top: 0,
        width: 200,
        height: 200,
        right: 200,
        bottom: 200,
        x: 0,
        y: 0,
        toJSON: () => ({}),
      });
      padEl().dispatchEvent(
        new PointerEvent("pointerdown", {
          button: 0,
          pointerId: 7,
          clientX: 110,
          clientY: 90,
          bubbles: true,
        }),
      );
      for (let i = 1; i <= 25; i += 1) {
        padEl().dispatchEvent(
          new PointerEvent("pointermove", {
            pointerId: 7,
            clientX: 100 + i * 3,
            clientY: 100 - i * 2,
            bubbles: true,
          }),
        );
      }
      flushSync();
      // Zero unthrottled pointermove POSTs before the 50ms 20 Hz tick!
      expect(teleopCalls).toHaveLength(1);

      await vi.advanceTimersByTimeAsync(50);
      flushSync();
      expect(teleopCalls).toHaveLength(2);
      expect(teleopCalls[1]).toMatchObject({
        sysid: 1,
        session: session1,
        seq: 2,
      });
      expect(teleopCalls[1]!.vx).toBeGreaterThan(0);
      expect(teleopCalls[1]!.vy).toBeGreaterThan(0);

      // 3) Delay an in-flight nudge (seq=3), disengage (sending stop=true with seq=4), re-engage (new session S2),
      // then resolve the delayed S1 nudge -> S2 remains engaged and uncorrupted!
      holdNextNudge = true;
      await vi.advanceTimersByTimeAsync(50);
      expect(teleopCalls).toHaveLength(3);
      expect(teleopCalls[2]).toMatchObject({ session: session1, seq: 3 });

      engageBtn().dispatchEvent(new Event("pointerdown", { bubbles: true }));
      engageBtn().click();
      await Promise.resolve();
      flushSync();
      expect(teleopCalls[3]).toMatchObject({
        session: session1,
        seq: 4,
        stop: true,
      });

      engageBtn().click();
      await Promise.resolve();
      flushSync();
      const session2 = teleopCalls[4]!.session;
      expect(session2).toBeTruthy();
      expect(session2).not.toBe(session1);
      expect(teleopCalls[4]!.seq).toBe(1);

      holdNextNudgeResolver!();
      await Promise.resolve();
      flushSync();
      expect(
        (hostEl.querySelector('[data-testid="control-panel"]') as HTMLElement)
          .dataset.engaged,
      ).toBe("true");

      // 4) Hold key 'd' on pad, then POISON vehicle #1 in SKG WITHOUT firing any blur event ->
      // ControlPanel unmounts, PilotWorkspace reconciles null, sends stop=true, and stops all 20 Hz #84 POSTs!
      padEl().dispatchEvent(
        new KeyboardEvent("keydown", { key: "d", bubbles: true }),
      );
      await Promise.resolve();
      flushSync();

      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "poisoned",
          bucket: "ENTITY_STATES",
          key: veh.id,
          revision: 2,
          error: "corrupted uxs state",
        }),
      );
      flushSync();
      await Promise.resolve();

      expect(hostEl.querySelector('[data-testid="control-panel"]')).toBeNull();
      expect(
        hostEl.querySelector('[data-testid="pilot-poisoned-guard"]'),
      ).not.toBeNull();
      expect(teleopCalls.at(-1)).toMatchObject({
        sysid: 1,
        session: session2,
        stop: true,
      });
      const countAfterPoison = teleopCalls.length;
      await vi.advanceTimersByTimeAsync(250);
      expect(teleopCalls).toHaveLength(countAfterPoison);

      // 5) Restore valid vehicle #1, engage + hold 'w', then DELETE vehicle #1 from SKG WITHOUT blur ->
      // immediately sends stop=true and emits zero further #84 POSTs!
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: veh.id,
          revision: 3,
          payload: veh,
        }),
      );
      flushSync();
      engageBtn().click();
      await Promise.resolve();
      flushSync();
      padEl().dispatchEvent(
        new KeyboardEvent("keydown", { key: "w", bubbles: true }),
      );
      await Promise.resolve();
      flushSync();

      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "delete",
          bucket: "ENTITY_STATES",
          key: veh.id,
          revision: 4,
        }),
      );
      flushSync();
      await Promise.resolve();

      expect(hostEl.querySelector('[data-testid="control-panel"]')).toBeNull();
      expect(teleopCalls.at(-1)).toMatchObject({
        sysid: 1,
        stop: true,
      });
      const countAfterDelete = teleopCalls.length;
      await vi.advanceTimersByTimeAsync(250);
      expect(teleopCalls).toHaveLength(countAfterDelete);

      unmount(app);
      hostEl.remove();
      telemetryStore.disconnect();
      skgStore.disconnect();
    } finally {
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  it("ignores obsolete teleop_seq_superseded HTTP responses in the active session while still disengaging on genuine revocations", async () => {
    vi.useFakeTimers();
    try {
      const nowMs = Date.parse("2026-11-24T11:20:00.000Z");
      const ws1Rig = new MockWebSocketRig();
      const ws2Rig = new MockWebSocketRig();
      const skgStore = createSkgStore({
        url: "ws://127.0.0.1:8082/ws",
        createSocket: ws2Rig.createSocket,
        now: () => nowMs,
      });
      const telemetryStore = createTelemetryStore({
        url: "ws://127.0.0.1:8081/ws",
        createSocket: ws1Rig.createSocket,
        now: () => nowMs,
      });
      telemetryStore.connect();
      skgStore.connect();
      ws1Rig.latest.serverOpen();
      ws2Rig.latest.serverOpen();

      const veh = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
        },
        { observedAt: new Date(nowMs - 50).toISOString() },
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: veh.id,
          revision: 1,
          payload: veh,
        }),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );

      const sentTeleops: ControlTeleopRequest[] = [];
      let resolveDelayedSeq2:
        | ((value: Awaited<ReturnType<ControlClient["submitTeleop"]>>) => void)
        | null = null;
      let failNextWithPreemption = false;

      const controller = createActuationController({
        telemetryStore,
        skgStore,
        now: () => nowMs,
        client: {
          async submitCommand() {
            throw new Error("unused");
          },
          async submitTeleop(req) {
            sentTeleops.push(req);
            if (req.seq === 2) {
              return await new Promise((resolve) => {
                resolveDelayedSeq2 = resolve;
              });
            }
            if (failNextWithPreemption && !req.stop) {
              return {
                ok: false,
                error: {
                  code: "preemption_latched",
                  message: "vehicle sysid 1 teleop was preempted",
                  status: 409,
                },
              };
            }
            return {
              ok: true,
              result: {
                sysid: req.sysid,
                lease_active: !req.stop,
                expires_ms: nowMs + 200,
              },
            };
          },
        },
      });

      const engaged = await controller.engageTeleop(
        skgStore.getVehicle(veh.id),
      );
      expect(engaged).toBe(true);
      expect(sentTeleops).toHaveLength(1);
      expect(sentTeleops[0]?.seq).toBe(1);
      const activeSession = sentTeleops[0]?.session;

      // Hold 'w' -> fires immediate seq=2 nudge (delayed in flight).
      controller.handlePadKeyDown({ key: "w" });
      await Promise.resolve();
      expect(sentTeleops.at(-1)?.seq).toBe(2);
      expect(resolveDelayedSeq2).not.toBeNull();

      // Next 50ms timer tick sends seq=3 and succeeds ahead of seq=2!
      await vi.advanceTimersByTimeAsync(50);
      expect(sentTeleops.at(-1)).toMatchObject({
        sysid: 1,
        session: activeSession,
        seq: 3,
      });
      expect(controller.engaged).toBe(true);

      // Delayed seq=2 response arrives out of order with 409 teleop_seq_superseded:
      // MUST NOT disengage, clear axes, or record lastError!
      resolveDelayedSeq2!({
        ok: false,
        error: {
          code: "teleop_seq_superseded",
          message:
            "teleop sequence 2 is older than latest 3 on vehicle sysid 1",
          status: 409,
        },
      });
      await Promise.resolve();
      expect(controller.engaged).toBe(true);
      expect(controller.lastError).toBeNull();
      expect(controller.axes.vx).toBeGreaterThan(0);

      // Next 50ms tick continues streaming seq=4 normally in the same session!
      await vi.advanceTimersByTimeAsync(50);
      expect(sentTeleops.at(-1)).toMatchObject({
        sysid: 1,
        session: activeSession,
        seq: 4,
      });

      // Genuine preemption_latched rejection still disengages and latches immediately!
      failNextWithPreemption = true;
      await vi.advanceTimersByTimeAsync(50);
      expect(controller.engaged).toBe(false);
      expect(controller.axes.vx).toBe(0);
      expect(controller.preemptionLatch).not.toBeNull();
      expect(controller.lastError).toContain("preempted");

      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
    } finally {
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  it("never emits a second engage=true on slow (>50ms) Engage Teleop responses and stays disengaged when P1 override intervenes before WS1 delivery", async () => {
    vi.useFakeTimers();
    try {
      let nowMs = Date.parse("2026-11-24T11:30:00.000Z");
      const ws1Rig = new MockWebSocketRig();
      const ws2Rig = new MockWebSocketRig();
      const skgStore = createSkgStore({
        url: "ws://127.0.0.1:8082/ws",
        createSocket: ws2Rig.createSocket,
        now: () => nowMs,
      });
      const telemetryStore = createTelemetryStore({
        url: "ws://127.0.0.1:8081/ws",
        createSocket: ws1Rig.createSocket,
        now: () => nowMs,
      });
      telemetryStore.connect();
      skgStore.connect();
      ws1Rig.latest.serverOpen();
      ws2Rig.latest.serverOpen();

      const veh = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
        },
        { observedAt: new Date(nowMs - 20).toISOString() },
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: veh.id,
          revision: 1,
          payload: veh,
        }),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );

      // Server-side state mirroring control.Service:
      // 1) Initial engage (seq=1, engage=true) commits lease on server at t+10ms,
      // 2) Brief P1 CRSF override + P2 recovery happens at t+40ms BEFORE the slow HTTP response
      //    returns at t+75ms and BEFORE delayed WS1 transition delivery reaches the browser!
      let serverLeaseSession: string | null = null;
      let serverPreemptLatched = false;
      const serverRevokedSessions = new Set<string>();
      const sentTeleops: ControlTeleopRequest[] = [];

      const controller = createActuationController({
        telemetryStore,
        skgStore,
        now: () => nowMs,
        client: {
          async submitCommand() {
            throw new Error("unused");
          },
          async submitTeleop(req) {
            sentTeleops.push(req);
            if (req.stop) {
              if (req.session) {
                serverRevokedSessions.add(req.session);
              }
              serverLeaseSession = null;
              return {
                ok: true,
                result: { sysid: req.sysid, lease_active: false },
              };
            }
            if (sentTeleops.length === 1 && req.engage) {
              serverLeaseSession = req.session ?? null;
              serverPreemptLatched = false;
              // Simulate P1 override + P2 return on backend at t+30ms while HTTP response returns at t+75ms.
              setTimeout(() => {
                if (serverLeaseSession) {
                  serverRevokedSessions.add(serverLeaseSession);
                }
                serverLeaseSession = null;
                serverPreemptLatched = true;
              }, 30);
              await new Promise<void>((resolve) => {
                setTimeout(resolve, 75);
              });
              return {
                ok: true,
                result: {
                  sysid: req.sysid,
                  lease_active: true,
                  expires_ms: nowMs + 240,
                },
              };
            }
            if (
              (req.session && serverRevokedSessions.has(req.session)) ||
              (serverPreemptLatched && !req.engage)
            ) {
              return {
                ok: false,
                error: {
                  code: "preemption_latched",
                  message:
                    "vehicle sysid 1 teleop was preempted — explicit re-engage required",
                  status: 409,
                },
              };
            }
            if (req.engage) {
              serverPreemptLatched = false;
              serverLeaseSession = req.session ?? null;
            }
            return {
              ok: true,
              result: {
                sysid: req.sysid,
                lease_active: true,
                expires_ms: nowMs + 240,
              },
            };
          },
        },
      });

      const engagePromise = controller.engageTeleop(
        skgStore.getVehicle(veh.id),
      );
      nowMs += 30;
      await vi.advanceTimersByTimeAsync(30);
      nowMs += 20;
      await vi.advanceTimersByTimeAsync(20);
      // At t=50ms while initial engage=true (75ms) is still in-flight, no renewal tick may fire yet!
      expect(sentTeleops).toHaveLength(1);
      nowMs += 25;
      await vi.advanceTimersByTimeAsync(25);
      const firstEngageResult = await engagePromise;
      expect(firstEngageResult).toBe(true);

      // Next 50ms post-acceptance renewal tick (t=125ms) fires WITHOUT engage=true, hits preemption_latched,
      // and immediately disengages + latches PREEMPTED without emitting a second engage=true!
      nowMs += 50;
      await vi.advanceTimersByTimeAsync(50);

      expect(sentTeleops.filter((r) => r.engage === true)).toHaveLength(1);
      expect(sentTeleops).toHaveLength(2);
      expect(sentTeleops[0]?.engage).toBe(true);
      expect(sentTeleops[1]?.engage).toBeUndefined();

      expect(controller.engaged).toBe(false);
      expect(controller.preemptionLatch).not.toBeNull();
      expect(serverLeaseSession).toBeNull();

      // Subsequent timer ticks emit zero teleop packets until the operator explicitly clicks Engage Teleop again.
      const countAfterPreempt = sentTeleops.length;
      nowMs += 200;
      await vi.advanceTimersByTimeAsync(200);
      expect(sentTeleops).toHaveLength(countAfterPreempt);

      // Fresh explicit operator Engage Teleop click mints a brand-new session and succeeds cleanly.
      const secondSessionEngage = await controller.engageTeleop(
        skgStore.getVehicle(veh.id),
      );
      expect(secondSessionEngage).toBe(true);
      expect(serverLeaseSession).not.toBeNull();
      expect(serverLeaseSession).not.toBe(sentTeleops[0]?.session);

      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
    } finally {
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  it("waits for initial engage=true server acceptance before starting 50ms renewals so >50ms RTT handshake never leaves UI and server out of sync", async () => {
    vi.useFakeTimers();
    try {
      let nowMs = Date.parse("2026-11-27T16:50:00.000Z");
      const ws1Rig = new MockWebSocketRig();
      const ws2Rig = new MockWebSocketRig();
      const skgStore = createSkgStore({
        url: "ws://127.0.0.1:8082/ws",
        createSocket: ws2Rig.createSocket,
        now: () => nowMs,
      });
      const telemetryStore = createTelemetryStore({
        url: "ws://127.0.0.1:8081/ws",
        createSocket: ws1Rig.createSocket,
        now: () => nowMs,
      });
      telemetryStore.connect();
      skgStore.connect();
      ws1Rig.latest.serverOpen();
      ws2Rig.latest.serverOpen();

      const veh = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
        },
        { observedAt: new Date(nowMs - 20).toISOString() },
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: veh.id,
          revision: 1,
          payload: veh,
        }),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );

      // Stateful mock server where initial engage=true takes 75ms in flight BEFORE reaching the server!
      let serverLeaseSession: string | null = null;
      const serverStoppedSessions = new Set<string>();
      const sentTeleops: ControlTeleopRequest[] = [];

      const controller = createActuationController({
        telemetryStore,
        skgStore,
        now: () => nowMs,
        client: {
          async submitCommand() {
            throw new Error("unused");
          },
          async submitTeleop(req) {
            sentTeleops.push(req);
            if (req.stop) {
              if (req.session) {
                serverStoppedSessions.add(req.session);
              }
              if (
                serverLeaseSession !== null &&
                (!req.session || serverLeaseSession === req.session)
              ) {
                serverLeaseSession = null;
              }
              return {
                ok: true,
                result: { sysid: req.sysid, lease_active: false },
              };
            }
            if (req.engage) {
              await new Promise<void>((resolve) => {
                setTimeout(resolve, 75);
              });
              if (req.session && serverStoppedSessions.has(req.session)) {
                return {
                  ok: false,
                  error: {
                    code: "teleop_session_stopped",
                    message: `teleop session "${req.session}" has already disengaged`,
                    status: 409,
                  },
                };
              }
              serverLeaseSession = req.session ?? null;
              return {
                ok: true,
                result: {
                  sysid: req.sysid,
                  lease_active: true,
                  expires_ms: nowMs + 250,
                },
              };
            }
            if (serverLeaseSession === null) {
              return {
                ok: false,
                error: {
                  code: "teleop_not_engaged",
                  message: "vehicle sysid 1 has no active teleop lease",
                  status: 409,
                },
              };
            }
            return {
              ok: true,
              result: {
                sysid: req.sysid,
                lease_active: true,
                expires_ms: nowMs + 250,
              },
            };
          },
        },
      });

      // 1) Normal >50ms RTT engage=true: no premature 50ms renewal fires before server acceptance at t=75ms!
      const engagePromise = controller.engageTeleop(
        skgStore.getVehicle(veh.id),
      );
      nowMs += 55;
      await vi.advanceTimersByTimeAsync(55);
      expect(sentTeleops).toHaveLength(1);
      expect(serverLeaseSession).toBeNull();

      nowMs += 20;
      await vi.advanceTimersByTimeAsync(20);
      expect(await engagePromise).toBe(true);
      expect(controller.engaged).toBe(true);
      expect(serverLeaseSession).toBe(sentTeleops[0]?.session);
      expect(controller.lastError).toBeNull();

      // Renewal ticks begin strictly AFTER acceptance (at t=125ms -> seq=2 succeeds cleanly).
      nowMs += 50;
      await vi.advanceTimersByTimeAsync(50);
      expect(sentTeleops).toHaveLength(2);
      expect(sentTeleops[1]).toMatchObject({
        sysid: 1,
        session: sentTeleops[0]?.session,
        seq: 2,
      });
      expect(controller.engaged).toBe(true);
      expect(serverLeaseSession).toBe(sentTeleops[0]?.session);

      // Disengage cleanly before testing mid-flight abort.
      await controller.disengageTeleop({ sendZero: true });
      expect(controller.engaged).toBe(false);
      expect(serverLeaseSession).toBeNull();

      // 2) Mid-flight abort: operator disengages at t+30ms while 75ms engage=true is still in transit!
      const abortedEngage = controller.engageTeleop(
        skgStore.getVehicle(veh.id),
      );
      nowMs += 30;
      await vi.advanceTimersByTimeAsync(30);
      await controller.disengageTeleop({ sendZero: true });

      nowMs += 50;
      await vi.advanceTimersByTimeAsync(50);
      expect(await abortedEngage).toBe(false);
      expect(controller.engaged).toBe(false);
      expect(serverLeaseSession).toBeNull();

      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
    } finally {
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  it("attaches observed authority_epoch and observed_ms on Engage Teleop so a delayed pre-override request cannot clear preemption after P2 recovery", async () => {
    vi.useFakeTimers();
    try {
      let nowMs = Date.parse("2026-11-27T17:00:00.000Z");
      const ws1Rig = new MockWebSocketRig();
      const ws2Rig = new MockWebSocketRig();
      const skgStore = createSkgStore({
        url: "ws://127.0.0.1:8082/ws",
        createSocket: ws2Rig.createSocket,
        now: () => nowMs,
      });
      const telemetryStore = createTelemetryStore({
        url: "ws://127.0.0.1:8081/ws",
        createSocket: ws1Rig.createSocket,
        now: () => nowMs,
      });
      telemetryStore.connect();
      skgStore.connect();
      ws1Rig.latest.serverOpen();
      ws2Rig.latest.serverOpen();

      const veh = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
        },
        { observedAt: new Date(nowMs - 20).toISOString() },
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: veh.id,
          revision: 1,
          payload: veh,
        }),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );
      telemetryStore.ingestRawFrame(
        buildTransitionFrame(1, {
          seq: 1,
          kind: "heartbeat_edge",
          authority: "companion-teleop",
          authorityEpoch: 1,
          linkTier: "sitl-local",
          timestamp: nowMs - 10,
        }),
      );

      let serverPreemptLatched = false;
      let serverRecoveryEpoch = 0;
      let serverLeaseActive = false;
      const sentTeleops: ControlTeleopRequest[] = [];

      const controller = createActuationController({
        telemetryStore,
        skgStore,
        now: () => nowMs,
        client: {
          async submitCommand() {
            throw new Error("unused");
          },
          async submitTeleop(req) {
            sentTeleops.push(req);
            if (req.stop) {
              serverLeaseActive = false;
              return {
                ok: true,
                result: { sysid: req.sysid, lease_active: false },
              };
            }
            if (sentTeleops.length === 1 && req.engage) {
              // Delayed 80ms in network transit BEFORE reaching the server!
              await new Promise<void>((resolve) => {
                setTimeout(resolve, 80);
              });
            }
            if (
              serverPreemptLatched &&
              (!req.engage ||
                !req.authority_epoch ||
                req.authority_epoch < serverRecoveryEpoch)
            ) {
              return {
                ok: false,
                error: {
                  code: "preemption_latched",
                  message:
                    "vehicle sysid 1 teleop was preempted — re-engage requires current post-recovery authority observation",
                  status: 409,
                },
              };
            }
            serverPreemptLatched = false;
            serverLeaseActive = true;
            return {
              ok: true,
              result: {
                sysid: req.sysid,
                lease_active: true,
                expires_ms: nowMs + 250,
              },
            };
          },
        },
      });

      // Operator clicks Engage Teleop at t=0 observing authority_epoch=1; request takes 80ms to reach server.
      const preOverrideEngage = controller.engageTeleop(
        skgStore.getVehicle(veh.id),
      );
      expect(sentTeleops[0]).toMatchObject({
        sysid: 1,
        engage: true,
        authority_epoch: 1,
      });

      // At t=20ms: P1 direct-crsf-override (epoch=2) arrives -> server latches preemption & UI latches PREEMPTED.
      nowMs += 20;
      await vi.advanceTimersByTimeAsync(20);
      serverPreemptLatched = true;
      telemetryStore.ingestRawFrame(
        buildTransitionFrame(1, {
          seq: 2,
          kind: "heartbeat_edge",
          authority: "direct-crsf-override",
          authorityEpoch: 2,
          linkTier: "sitl-local",
          timestamp: nowMs,
        }),
      );

      // At t=40ms: P2 companion-teleop (epoch=3) recovers while pre-override request is STILL in flight!
      nowMs += 20;
      await vi.advanceTimersByTimeAsync(20);
      serverRecoveryEpoch = 3;
      telemetryStore.ingestRawFrame(
        buildTransitionFrame(1, {
          seq: 3,
          kind: "heartbeat_edge",
          authority: "companion-teleop",
          authorityEpoch: 3,
          linkTier: "sitl-local",
          timestamp: nowMs,
        }),
      );

      // At t=80ms: delayed pre-override request (authority_epoch=1 < 3) reaches server -> rejected with preemption_latched!
      nowMs += 40;
      await vi.advanceTimersByTimeAsync(40);
      expect(await preOverrideEngage).toBe(false);
      expect(serverLeaseActive).toBe(false);
      expect(controller.engaged).toBe(false);
      expect(controller.preemptionLatch).not.toBeNull();

      // Operator clicks Engage Teleop AFTER recovery -> carries authority_epoch=3 and succeeds!
      const postRecoveryEngage = await controller.engageTeleop(
        skgStore.getVehicle(veh.id),
      );
      expect(postRecoveryEngage).toBe(true);
      expect(sentTeleops.at(-1)).toMatchObject({
        sysid: 1,
        engage: true,
        authority_epoch: 3,
      });
      expect(serverLeaseActive).toBe(true);
      expect(controller.engaged).toBe(true);
      expect(controller.preemptionLatch).toBeNull();

      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
    } finally {
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  it("forwards authority_incarnation on Engage Teleop and protects an active post-recovery session when a delayed pre-override request rejects second", async () => {
    vi.useFakeTimers();
    try {
      let nowMs = Date.parse("2026-11-24T11:45:00.000Z");
      const ws1Rig = new MockWebSocketRig();
      const ws2Rig = new MockWebSocketRig();
      const skgStore = createSkgStore({
        url: "ws://127.0.0.1:8082/ws",
        createSocket: ws2Rig.createSocket,
        now: () => nowMs,
      });
      const telemetryStore = createTelemetryStore({
        url: "ws://127.0.0.1:8081/ws",
        createSocket: ws1Rig.createSocket,
        now: () => nowMs,
      });
      telemetryStore.connect();
      skgStore.connect();
      ws1Rig.latest.serverOpen();
      ws2Rig.latest.serverOpen();

      const veh = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
        },
        { observedAt: new Date(nowMs - 20).toISOString() },
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: veh.id,
          revision: 1,
          payload: veh,
        }),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );

      // Initial transition event under incarnation "inc-A" at epoch=9.
      telemetryStore.ingestRawFrame(
        buildTransitionFrame(1, {
          seq: 1,
          kind: "heartbeat_edge",
          authority: "companion-teleop",
          authorityIncarnation: "inc-A",
          authorityEpoch: 9,
          linkTier: "sitl-local",
          timestamp: nowMs,
        }),
      );

      const sentTeleops: ControlTeleopRequest[] = [];
      let resolveDelayedStaleEngage:
        | ((value: Awaited<ReturnType<ControlClient["submitTeleop"]>>) => void)
        | null = null;

      const controller = createActuationController({
        telemetryStore,
        skgStore,
        now: () => nowMs,
        client: {
          async submitCommand() {
            throw new Error("unused");
          },
          async submitTeleop(req) {
            sentTeleops.push(req);
            if (req.engage && req.authority_incarnation === "inc-A") {
              return await new Promise((resolve) => {
                resolveDelayedStaleEngage = resolve;
              });
            }
            return {
              ok: true,
              result: {
                sysid: req.sysid,
                lease_active: !req.stop,
                expires_ms: nowMs + 250,
              },
            };
          },
        },
      });

      // 1) Pre-override Engage under inc-A (epoch=9) is delayed in network transit.
      const staleEngagePromise = controller.engageTeleop(
        skgStore.getVehicle(veh.id),
      );
      expect(sentTeleops[0]).toMatchObject({
        sysid: 1,
        engage: true,
        authority_incarnation: "inc-A",
        authority_epoch: 9,
        observed_ms: nowMs,
      });

      // 2) Host restarts onto inc-B: P1 override at epoch=2, then P2 recovery at epoch=3.
      nowMs += 20;
      telemetryStore.ingestRawFrame(
        buildTransitionFrame(1, {
          seq: 2,
          kind: "heartbeat_edge",
          authority: "direct-crsf-override",
          authorityIncarnation: "inc-B",
          authorityEpoch: 2,
          linkTier: "sitl-local",
          timestamp: nowMs,
        }),
      );
      nowMs += 20;
      telemetryStore.ingestRawFrame(
        buildTransitionFrame(1, {
          seq: 3,
          kind: "heartbeat_edge",
          authority: "companion-teleop",
          authorityIncarnation: "inc-B",
          authorityEpoch: 3,
          linkTier: "sitl-local",
          timestamp: nowMs,
        }),
      );

      // 3) Operator clicks Engage Teleop AFTER recovery -> carries inc-B + epoch=3 and succeeds FIRST!
      const freshEngaged = await controller.engageTeleop(
        skgStore.getVehicle(veh.id),
      );
      expect(freshEngaged).toBe(true);
      const freshSession = sentTeleops[1]?.session;
      expect(sentTeleops[1]).toMatchObject({
        sysid: 1,
        engage: true,
        authority_incarnation: "inc-B",
        authority_epoch: 3,
        observed_ms: nowMs,
      });
      expect(controller.engaged).toBe(true);

      // 4) Delayed pre-override inc-A Engage resolves SECOND with 409 preemption_latched:
      // MUST NOT disengage or latch preemption over the active inc-B session!
      resolveDelayedStaleEngage!({
        ok: false,
        error: {
          code: "preemption_latched",
          message:
            'vehicle sysid 1 teleop authority incarnation mismatch ("inc-A" != "inc-B")',
          status: 409,
        },
      });
      expect(await staleEngagePromise).toBe(false);
      expect(controller.engaged).toBe(true);
      expect(controller.preemptionLatch).toBeNull();
      expect(controller.lastError).toBeNull();

      // 5) Active inc-B session continues sending 20 Hz renewal nudges normally!
      await vi.advanceTimersByTimeAsync(50);
      expect(sentTeleops.at(-1)).toMatchObject({
        sysid: 1,
        session: freshSession,
        seq: 2,
      });

      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
    } finally {
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  it("forwards observation_rev from TransitionEvent onto Engage and avoids bogus RC-override latch on teleop_not_engaged", async () => {
    const nowMs = Date.parse("2026-11-27T18:30:00.000Z");
    const ws1Rig = new MockWebSocketRig();
    const ws2Rig = new MockWebSocketRig();
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8082/ws",
      createSocket: ws2Rig.createSocket,
      now: () => nowMs,
    });
    const telemetryStore = createTelemetryStore({
      url: "ws://127.0.0.1:8081/ws",
      createSocket: ws1Rig.createSocket,
      now: () => nowMs,
    });
    telemetryStore.connect();
    skgStore.connect();
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();

    const veh = buildVehicleStoredPayload(
      1,
      {
        "uxs.domain.kind": "quadcopter",
        "uxs.authority.state": "companion-teleop",
        "uxs.mode.companion": "teleop-velocity",
        "uxs.link.tier": "sitl-local",
        "uxs.health.armed": true,
      },
      { observedAt: new Date(nowMs - 50).toISOString() },
    );
    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: veh.id,
        revision: 1,
        payload: veh,
      }),
    );
    skgStore.ingestRawFrame(
      JSON.stringify({ type: "synced", bucket: "ENTITY_STATES", revision: 1 }),
    );

    // Malformed negative observation_rev is rejected without poisoning valid events.
    telemetryStore.ingestRawFrame(
      JSON.stringify({
        type: "data",
        subject: "bbops.telemetry.events.1",
        payload: {
          sysid: 1,
          entity_id: veh.id,
          domain: "quadcopter",
          seq: 1,
          msg_id: 0,
          kind: "heartbeat_edge",
          reasons: ["authority"],
          armed: true,
          authority: "companion-teleop",
          observation_rev: -3,
          companion_mode: "teleop-velocity",
          link_tier: "sitl-local",
          flags: {
            clock_sync_locked: true,
            teleop_deadman_clamped: false,
            crsf_link_healthy: true,
            companion_trunk_healthy: true,
          },
          failsafes: 0,
          timestamp: nowMs,
        },
      }),
    );
    expect(telemetryStore.events).toHaveLength(0);
    expect(telemetryStore.malformedFrameCount).toBe(1);

    telemetryStore.ingestRawFrame(
      buildTransitionFrame(1, {
        seq: 2,
        kind: "heartbeat_edge",
        authority: "companion-teleop",
        authorityIncarnation: "inc-mono",
        authorityEpoch: 5,
        observationRev: 17,
        linkTier: "sitl-local",
        timestamp: nowMs,
      }),
    );
    expect(telemetryStore.events[0]?.observation_rev).toBe(17);

    const sentTeleops: ControlTeleopRequest[] = [];
    let failFirstWithStaleEpoch = true;
    const controller = createActuationController({
      telemetryStore,
      skgStore,
      now: () => nowMs,
      client: {
        async submitCommand() {
          throw new Error("unused");
        },
        async submitTeleop(req) {
          sentTeleops.push(req);
          if (failFirstWithStaleEpoch) {
            failFirstWithStaleEpoch = false;
            return {
              ok: false,
              error: {
                code: "teleop_not_engaged",
                message:
                  "vehicle sysid 1 teleop authority epoch 3 superseded by current epoch 5",
                status: 409,
              },
            };
          }
          return {
            ok: true,
            result: {
              sysid: req.sysid,
              lease_active: !req.stop,
              expires_ms: nowMs + 240,
            },
          };
        },
      },
    });

    // 1) Stale disarm/rearm epoch refusal (teleop_not_engaged) rejects cleanly without setting bogus RC-override banner.
    expect(await controller.engageTeleop(skgStore.getVehicle(veh.id))).toBe(
      false,
    );
    expect(sentTeleops[0]).toMatchObject({
      sysid: 1,
      engage: true,
      observed_ms: nowMs,
      observation_rev: 17,
      authority_incarnation: "inc-mono",
      authority_epoch: 5,
    });
    expect(controller.preemptionLatch).toBeNull();
    expect(controller.lastError).toContain("superseded by current epoch 5");

    // 2) Subsequent Engage succeeds and forwards observation_rev ONLY on the initial Engage request.
    expect(await controller.engageTeleop(skgStore.getVehicle(veh.id))).toBe(
      true,
    );
    expect(sentTeleops[1]?.observation_rev).toBe(17);
    controller.handlePadKeyDown({ key: "w" });
    await Promise.resolve();
    expect(sentTeleops[2]?.observation_rev).toBeUndefined();

    controller.dispose();
    telemetryStore.disconnect();
    skgStore.disconnect();
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  it("caps overlapping periodic teleop timer renewals at 2 in flight while keeping interactive pad nudges responsive", async () => {
    vi.useFakeTimers();
    try {
      let nowMs = Date.parse("2026-11-27T20:50:00.000Z");
      const ws1Rig = new MockWebSocketRig();
      const ws2Rig = new MockWebSocketRig();
      const skgStore = createSkgStore({
        url: "ws://127.0.0.1:8082/ws",
        createSocket: ws2Rig.createSocket,
        now: () => nowMs,
      });
      const telemetryStore = createTelemetryStore({
        url: "ws://127.0.0.1:8081/ws",
        createSocket: ws1Rig.createSocket,
        now: () => nowMs,
      });
      telemetryStore.connect();
      skgStore.connect();
      ws1Rig.latest.serverOpen();
      ws2Rig.latest.serverOpen();

      const veh = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
        },
        { observedAt: new Date(nowMs - 20).toISOString() },
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: veh.id,
          revision: 1,
          payload: veh,
        }),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );

      const sentTeleops: ControlTeleopRequest[] = [];
      const pendingRenewals: Array<
        (res: Awaited<ReturnType<ControlClient["submitTeleop"]>>) => void
      > = [];

      const controller = createActuationController({
        telemetryStore,
        skgStore,
        now: () => nowMs,
        client: {
          async submitCommand() {
            throw new Error("unused");
          },
          async submitTeleop(req) {
            sentTeleops.push(req);
            if (req.engage) {
              return {
                ok: true,
                result: {
                  sysid: req.sysid,
                  lease_active: true,
                  expires_ms: nowMs + 240,
                },
              };
            }
            return await new Promise((resolve) => {
              pendingRenewals.push(resolve);
            });
          },
        },
      });

      expect(await controller.engageTeleop(skgStore.getVehicle(veh.id))).toBe(
        true,
      );
      expect(sentTeleops).toHaveLength(1);

      // Advance 4 timer ticks (200ms < 240ms lease TTL) while transport responses stall:
      // periodic timer renewals must cap at 2 in-flight requests (not 4).
      for (let i = 0; i < 4; i++) {
        nowMs += 50;
        telemetryStore.ingestRawFrame(
          buildTransitionFrame(1, {
            seq: i + 1,
            kind: "heartbeat_edge",
            authority: "companion-teleop",
            linkTier: "sitl-local",
            timestamp: nowMs,
          }),
        );
        await vi.advanceTimersByTimeAsync(50);
      }
      expect(sentTeleops).toHaveLength(3); // 1 engage + 2 capped periodic renewals
      expect(controller.engaged).toBe(true);

      // Interactive pad keydown still dispatches immediately without waiting on timer slots!
      controller.handlePadKeyDown({ key: "w" });
      await Promise.resolve();
      expect(sentTeleops).toHaveLength(4);
      expect(sentTeleops[3]?.vx).toBeGreaterThan(0);

      // Once 1 periodic renewal resolves (extending conservative deadline to 50 + 240 = 290ms),
      // the next timer tick at 250ms is allowed to send again.
      pendingRenewals.shift()?.({
        ok: true,
        result: { sysid: 1, lease_active: true, expires_ms: nowMs + 240 },
      });
      await Promise.resolve();
      nowMs += 50;
      await vi.advanceTimersByTimeAsync(50);
      expect(sentTeleops).toHaveLength(5);

      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
    } finally {
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  // spec: uxs-control / Lease-bound at-most-once #84 velocity teleop with LinkTier and authority safety gates
  it("expires displayed engagement on conservative monotonic lease deadline when periodic renewals stall, ignores late responses, and requires fresh Engage", async () => {
    vi.useFakeTimers();
    try {
      let nowMs = Date.parse("2026-11-27T20:55:00.000Z");
      const ws1Rig = new MockWebSocketRig();
      const ws2Rig = new MockWebSocketRig();
      const skgStore = createSkgStore({
        url: "ws://127.0.0.1:8082/ws",
        createSocket: ws2Rig.createSocket,
        now: () => nowMs,
      });
      const telemetryStore = createTelemetryStore({
        url: "ws://127.0.0.1:8081/ws",
        createSocket: ws1Rig.createSocket,
        now: () => nowMs,
      });
      telemetryStore.connect();
      skgStore.connect();
      ws1Rig.latest.serverOpen();
      ws2Rig.latest.serverOpen();

      const veh = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
        },
        { observedAt: new Date(nowMs - 20).toISOString() },
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: veh.id,
          revision: 1,
          payload: veh,
        }),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );

      const sentTeleops: ControlTeleopRequest[] = [];
      let stallRenewals = true;
      const stalledResolvers: Array<
        (res: Awaited<ReturnType<ControlClient["submitTeleop"]>>) => void
      > = [];

      const controller = createActuationController({
        telemetryStore,
        skgStore,
        now: () => nowMs,
        client: {
          async submitCommand() {
            throw new Error("unused");
          },
          async submitTeleop(req) {
            sentTeleops.push(req);
            if (req.engage || req.stop || !stallRenewals) {
              return {
                ok: true,
                result: {
                  sysid: req.sysid,
                  lease_active: !req.stop,
                  expires_ms: nowMs + 240,
                },
              };
            }
            return await new Promise((resolve) => {
              stalledResolvers.push(resolve);
            });
          },
        },
      });

      const host = document.createElement("div");
      document.body.appendChild(host);
      const panel = mount(ControlPanel, {
        target: host,
        props: {
          vehicle: skgStore.getVehicle(veh.id)!,
          telemetryStore,
          skgStore,
          controller,
          now: () => nowMs,
        },
      });
      flushSync();
      const getPanelEl = (): HTMLElement =>
        host.querySelector('[data-testid="control-panel"]')!;
      const getEngageBtn = (): HTMLButtonElement =>
        host.querySelector('[data-testid="teleop-engage-btn"]')!;
      const getPadEl = (): HTMLElement =>
        host.querySelector('[data-testid="teleop-velocity-pad"]')!;

      // Case A: Engage confirmed at 0ms; periodic renewals at 50ms & 100ms stall under the 2-request cap.
      expect(await controller.engageTeleop(skgStore.getVehicle(veh.id))).toBe(
        true,
      );
      flushSync();
      expect(controller.engaged).toBe(true);
      expect(controller.engagedSysId).toBe(1);
      expect(getPanelEl().getAttribute("data-engaged")).toBe("true");
      expect(getEngageBtn().textContent?.trim()).toBe("Disengage Teleop");
      expect(getPadEl().classList.contains("engaged")).toBe(true);

      let hbSeq = 1;
      const stepHealthyMs = async (deltaMs: number): Promise<void> => {
        nowMs += deltaMs;
        hbSeq += 1;
        telemetryStore.ingestRawFrame(
          buildTransitionFrame(1, {
            seq: hbSeq,
            kind: "heartbeat_edge",
            authority: "companion-teleop",
            linkTier: "sitl-local",
            timestamp: nowMs,
          }),
        );
        await vi.advanceTimersByTimeAsync(deltaMs);
        flushSync();
      };

      // Advance to 200ms (4 ticks: renewals sent at 50ms & 100ms, capped at 150ms & 200ms).
      for (let i = 0; i < 4; i++) {
        await stepHealthyMs(50);
      }
      expect(sentTeleops).toHaveLength(3);
      expect(controller.engaged).toBe(true);
      expect(controller.leaseRenewalPending).toBe(false);

      await stepHealthyMs(39); // 239ms -> still within 240ms confirmed engage lease
      expect(controller.engaged).toBe(true);
      expect(controller.engagedSysId).toBe(1);
      expect(controller.leaseRenewalPending).toBe(false);
      expect(getPanelEl().getAttribute("data-engaged")).toBe("true");

      // At 240ms (confirmed deadline from 0ms engage when 50ms/100ms renewals are lost/unacknowledged,
      // with zero intervening 1 Hz vehicle heartbeats), controller.engaged and ControlPanel DOM MUST drop
      // to disengaged immediately via reactive leaseConfirmed while leaseRenewalPending tracks 340ms!
      nowMs += 1;
      await vi.advanceTimersByTimeAsync(1); // 240ms
      flushSync();
      expect(controller.engaged).toBe(false);
      expect(controller.engagedSysId).toBeNull();
      expect(controller.leaseRenewalPending).toBe(true);
      expect(getPanelEl().getAttribute("data-engaged")).toBe("false");
      expect(getEngageBtn().textContent?.trim()).toBe("Engage Teleop");
      expect(getPadEl().classList.contains("engaged")).toBe(false);
      expect(getPadEl().textContent).toContain(
        "Awaiting teleop lease renewal confirmation",
      );
      expect(controller.handlePadKeyDown({ key: "w" })).toBe(false);
      expect(sentTeleops).toHaveLength(3);

      await stepHealthyMs(10); // 250ms
      expect(controller.engaged).toBe(false);
      expect(controller.engagedSysId).toBeNull();
      expect(controller.leaseRenewalPending).toBe(true);
      expect(getPanelEl().getAttribute("data-engaged")).toBe("false");
      expect(sentTeleops).toHaveLength(3);

      await stepHealthyMs(89); // 339ms -> still unconfirmed, pending renewal grace still open
      expect(controller.engaged).toBe(false);
      expect(controller.leaseRenewalPending).toBe(true);

      await stepHealthyMs(1); // 340ms (100ms + 240ms server bound) -> pending session expires!
      expect(controller.engaged).toBe(false);
      expect(controller.engagedSysId).toBeNull();
      expect(controller.leaseRenewalPending).toBe(false);
      expect(getPanelEl().getAttribute("data-engaged")).toBe("false");
      expect(controller.lastError).toMatch(/teleop lease expired/i);
      expect(controller.handlePadKeyDown({ key: "w" })).toBe(false);

      // Remain disengaged through 800ms even while vehicle telemetry stays fresh and healthy.
      for (let i = 0; i < 9; i++) {
        await stepHealthyMs(50); // +450ms => 790ms
      }
      await stepHealthyMs(10); // 800ms
      expect(controller.engaged).toBe(false);
      expect(sentTeleops).toHaveLength(3);

      // Late responses from the stalled 50ms/100ms renewals arriving after lease loss MUST NOT revive engagement!
      while (stalledResolvers.length > 0) {
        stalledResolvers.shift()?.({
          ok: true,
          result: { sysid: 1, lease_active: true, expires_ms: nowMs + 240 },
        });
      }
      await vi.advanceTimersByTimeAsync(0);
      flushSync();
      expect(controller.engaged).toBe(false);
      await stepHealthyMs(100);
      expect(controller.engaged).toBe(false);
      expect(sentTeleops).toHaveLength(3);

      // Case B: Fresh explicit Engage Teleop resumes cleanly; confirm renewals at +50ms and +100ms
      // (confirmed deadline +340ms), then stall renewals at +150ms and +200ms (grace bound +440ms).
      stallRenewals = false;
      expect(await controller.engageTeleop(skgStore.getVehicle(veh.id))).toBe(
        true,
      );
      flushSync();
      expect(controller.engaged).toBe(true);
      await stepHealthyMs(50); // +50ms renewal confirmed -> deadline +290ms
      await stepHealthyMs(50); // +100ms renewal confirmed -> deadline +340ms
      expect(controller.engaged).toBe(true);

      stallRenewals = true;
      await stepHealthyMs(50); // +150ms renewal stalls (#1)
      await stepHealthyMs(50); // +200ms renewal stalls (#2, capped)
      await stepHealthyMs(139); // +339ms -> within +340ms confirmed lease
      expect(controller.engaged).toBe(true);
      expect(controller.leaseRenewalPending).toBe(false);
      await stepHealthyMs(1); // +340ms -> confirmed lease expires immediately; grace runs until +440ms!
      expect(controller.engaged).toBe(false);
      expect(controller.engagedSysId).toBeNull();
      expect(controller.leaseRenewalPending).toBe(true);
      expect(getPanelEl().getAttribute("data-engaged")).toBe("false");
      await stepHealthyMs(100); // +440ms -> grace window from +200ms expires!
      expect(controller.engaged).toBe(false);
      expect(controller.leaseRenewalPending).toBe(false);
      await stepHealthyMs(360); // +800ms -> still disengaged!
      expect(controller.engaged).toBe(false);

      // Late responses from +150ms/+200ms arriving at +800ms still cannot revive engagement without fresh Engage.
      while (stalledResolvers.length > 0) {
        stalledResolvers.shift()?.({
          ok: true,
          result: { sysid: 1, lease_active: true, expires_ms: nowMs + 240 },
        });
      }
      await vi.advanceTimersByTimeAsync(0);
      flushSync();
      expect(controller.engaged).toBe(false);

      // Case C: If a renewal sent at +100ms was accepted by the server and its HTTP response arrives
      // delayed at +260ms (> +240ms initial deadline, < +340ms renewal deadline), engaged and exposed axes
      // drop to false / 0 during [+240ms, +260ms) and restore cleanly with held keys intact at +260ms!
      stallRenewals = false;
      expect(await controller.engageTeleop(skgStore.getVehicle(veh.id))).toBe(
        true,
      );
      flushSync();
      stallRenewals = true;
      expect(controller.handlePadKeyDown({ key: "w" })).toBe(true);
      expect(controller.axes.vx).toBe(4);
      await stepHealthyMs(50); // +50ms stalled (#1)
      await stepHealthyMs(50); // +100ms stalled (#2)
      await stepHealthyMs(150); // +250ms (> +240ms initial, < +340ms in-flight bound)
      expect(controller.engaged).toBe(false);
      expect(controller.engagedSysId).toBeNull();
      expect(controller.leaseRenewalPending).toBe(true);
      expect(controller.axes.vx).toBe(0);
      expect(getPanelEl().getAttribute("data-engaged")).toBe("false");
      expect(getEngageBtn().textContent?.trim()).toBe("Engage Teleop");
      expect(getPadEl().classList.contains("engaged")).toBe(false);

      await stepHealthyMs(10); // +260ms: server-accepted +100ms renewal response arrives!
      stalledResolvers.pop()?.({
        ok: true,
        result: { sysid: 1, lease_active: true, expires_ms: nowMs + 80 },
      });
      stalledResolvers.length = 0;
      await vi.advanceTimersByTimeAsync(0);
      flushSync();
      expect(controller.engaged).toBe(true);
      expect(controller.engagedSysId).toBe(1);
      expect(controller.leaseRenewalPending).toBe(false);
      expect(controller.axes.vx).toBe(4);
      expect(getPanelEl().getAttribute("data-engaged")).toBe("true");
      expect(getEngageBtn().textContent?.trim()).toBe("Disengage Teleop");
      expect(getPadEl().classList.contains("engaged")).toBe(true);

      await stepHealthyMs(79); // +339ms -> still confirmed under +100ms + 240ms = +340ms
      expect(controller.engaged).toBe(true);
      expect(controller.axes.vx).toBe(4);
      expect(getPanelEl().getAttribute("data-engaged")).toBe("true");
      await stepHealthyMs(1); // +340ms (new renewal stalled -> drops engaged & axes to false / 0 at +340ms sharp!)
      expect(controller.engaged).toBe(false);
      expect(controller.axes.vx).toBe(0);
      expect(getPanelEl().getAttribute("data-engaged")).toBe("false");

      unmount(panel);
      host.remove();
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
    } finally {
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  // spec: uxs-control / Lease-bound at-most-once #84 velocity teleop with LinkTier and authority safety gates
  it("rejects over-TTL delayed initial engage response and preserves monotonic max deadline across out-of-order renewals", async () => {
    vi.useFakeTimers();
    try {
      let nowMs = Date.parse("2026-11-27T21:00:00.000Z");
      const ws1Rig = new MockWebSocketRig();
      const ws2Rig = new MockWebSocketRig();
      const skgStore = createSkgStore({
        url: "ws://127.0.0.1:8082/ws",
        createSocket: ws2Rig.createSocket,
        now: () => nowMs,
      });
      const telemetryStore = createTelemetryStore({
        url: "ws://127.0.0.1:8081/ws",
        createSocket: ws1Rig.createSocket,
        now: () => nowMs,
      });
      telemetryStore.connect();
      skgStore.connect();
      ws1Rig.latest.serverOpen();
      ws2Rig.latest.serverOpen();

      const veh = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
        },
        { observedAt: new Date(nowMs - 20).toISOString() },
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: veh.id,
          revision: 1,
          payload: veh,
        }),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );

      let mode: "slow-engage" | "reorder-renewals" | "stall-all" =
        "slow-engage";
      const seq2Resolvers: Array<
        (res: Awaited<ReturnType<ControlClient["submitTeleop"]>>) => void
      > = [];

      const controller = createActuationController({
        telemetryStore,
        skgStore,
        now: () => nowMs,
        client: {
          async submitCommand() {
            throw new Error("unused");
          },
          async submitTeleop(req) {
            if (mode === "stall-all" && !req.stop) {
              return await new Promise(() => {});
            }
            if (mode === "slow-engage" && req.engage) {
              return await new Promise((resolve) => {
                setTimeout(() => {
                  resolve({
                    ok: true,
                    result: {
                      sysid: req.sysid,
                      lease_active: true,
                      expires_ms: nowMs + 240,
                    },
                  });
                }, 250);
              });
            }
            if (mode === "reorder-renewals" && req.seq === 2) {
              return await new Promise((resolve) => {
                seq2Resolvers.push(resolve);
              });
            }
            return {
              ok: true,
              result: {
                sysid: req.sysid,
                lease_active: !req.stop,
                expires_ms: nowMs + 240,
              },
            };
          },
        },
      });

      // 1) Initial engage=true response delayed 250ms (>= 240ms lease TTL): conservatively rejected on arrival.
      const slowEngage = controller.engageTeleop(skgStore.getVehicle(veh.id));
      expect(controller.engaged).toBe(false);
      nowMs += 250;
      telemetryStore.ingestRawFrame(
        buildTransitionFrame(1, {
          seq: 1,
          kind: "heartbeat_edge",
          authority: "companion-teleop",
          linkTier: "sitl-local",
          timestamp: nowMs,
        }),
      );
      await vi.advanceTimersByTimeAsync(250);
      expect(await slowEngage).toBe(false);
      expect(controller.engaged).toBe(false);

      // 2) Out-of-order renewal: seq=2 sent at +50ms stalls while seq=3 sent at +100ms resolves immediately
      // (deadline = +340ms). Resolving seq=2 late at +160ms (candidate +290ms) must NOT shorten +340ms!
      mode = "reorder-renewals";
      expect(await controller.engageTeleop(skgStore.getVehicle(veh.id))).toBe(
        true,
      );
      nowMs += 50;
      await vi.advanceTimersByTimeAsync(50); // seq=2 sent at +50ms (stalled)
      nowMs += 50;
      await vi.advanceTimersByTimeAsync(50); // seq=3 sent at +100ms (resolved -> deadline +340ms)
      expect(seq2Resolvers).toHaveLength(1);

      // Now stall any subsequent renewals to isolate the +340ms deadline vs +290ms candidate!
      mode = "stall-all";
      nowMs += 60;
      telemetryStore.ingestRawFrame(
        buildTransitionFrame(1, {
          seq: 2,
          kind: "heartbeat_edge",
          authority: "companion-teleop",
          linkTier: "sitl-local",
          timestamp: nowMs,
        }),
      );
      await vi.advanceTimersByTimeAsync(60); // +160ms
      seq2Resolvers[0]!({
        ok: true,
        result: { sysid: 1, lease_active: true, expires_ms: nowMs + 240 },
      });
      await Promise.resolve();

      // At +310ms (past seq=2's +290ms candidate, before seq=3's +340ms deadline), still engaged!
      nowMs += 150;
      telemetryStore.ingestRawFrame(
        buildTransitionFrame(1, {
          seq: 3,
          kind: "heartbeat_edge",
          authority: "companion-teleop",
          linkTier: "sitl-local",
          timestamp: nowMs,
        }),
      );
      await vi.advanceTimersByTimeAsync(150); // +310ms
      expect(controller.engaged).toBe(true);

      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
    } finally {
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  // spec: uxs-control / Lease-bound at-most-once #84 velocity teleop with LinkTier and authority safety gates
  it("clears held movement keys when focus leaves the pad onto the toggle button and keyup occurs off-pad during renewal grace", async () => {
    vi.useFakeTimers();
    try {
      let nowMs = Date.parse("2026-11-27T21:15:00.000Z");
      const ws1Rig = new MockWebSocketRig();
      const ws2Rig = new MockWebSocketRig();
      const skgStore = createSkgStore({
        url: "ws://127.0.0.1:8082/ws",
        createSocket: ws2Rig.createSocket,
        now: () => nowMs,
      });
      const telemetryStore = createTelemetryStore({
        url: "ws://127.0.0.1:8081/ws",
        createSocket: ws1Rig.createSocket,
        now: () => nowMs,
      });
      telemetryStore.connect();
      skgStore.connect();
      ws1Rig.latest.serverOpen();
      ws2Rig.latest.serverOpen();

      const veh = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
        },
        { observedAt: new Date(nowMs - 20).toISOString() },
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: veh.id,
          revision: 1,
          payload: veh,
        }),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );

      let stallRenewals = false;
      const sentTeleops: ControlTeleopRequest[] = [];
      const stalledResolvers: Array<
        (res: Awaited<ReturnType<ControlClient["submitTeleop"]>>) => void
      > = [];

      const client: ControlClient = {
        async submitCommand() {
          throw new Error("unused");
        },
        async submitTeleop(req) {
          sentTeleops.push(req);
          if (stallRenewals && !req.engage && !req.stop) {
            return await new Promise((resolve) => {
              stalledResolvers.push(resolve);
            });
          }
          return {
            ok: true,
            result: {
              sysid: req.sysid,
              lease_active: !req.stop,
              expires_ms: nowMs + 240,
            },
          };
        },
      };

      const controller = createActuationController({
        telemetryStore,
        skgStore,
        client,
        now: () => nowMs,
      });

      const host = document.createElement("div");
      document.body.appendChild(host);
      const panel = mount(ControlPanel, {
        target: host,
        props: {
          get vehicle() {
            return skgStore.getVehicle(veh.id)!;
          },
          telemetryStore,
          skgStore,
          client,
          controller,
          now: () => nowMs,
        },
      });
      flushSync();

      const getPadEl = (): HTMLDivElement =>
        host.querySelector('[data-testid="teleop-velocity-pad"]')!;
      const getEngageBtn = (): HTMLButtonElement =>
        host.querySelector('[data-testid="teleop-engage-btn"]')!;

      let hbSeq = 0;
      const stepHealthyMs = async (deltaMs: number): Promise<void> => {
        nowMs += deltaMs;
        hbSeq += 1;
        telemetryStore.ingestRawFrame(
          buildTransitionFrame(1, {
            seq: hbSeq,
            kind: "heartbeat_edge",
            authority: "companion-teleop",
            linkTier: "sitl-local",
            timestamp: nowMs,
          }),
        );
        await vi.advanceTimersByTimeAsync(deltaMs);
        flushSync();
      };

      expect(await controller.engageTeleop(skgStore.getVehicle(veh.id))).toBe(
        true,
      );
      flushSync();
      getPadEl().focus();
      stallRenewals = true;

      // Hold W on the velocity pad -> immediate forward velocity request (vx: 4).
      getPadEl().dispatchEvent(
        new KeyboardEvent("keydown", { key: "w", bubbles: true }),
      );
      flushSync();
      expect(controller.axes.vx).toBe(4);
      expect(sentTeleops.at(-1)?.vx).toBe(4);

      // Advance into unconfirmed renewal grace (+250ms > +240ms initial deadline, < +340ms +100ms renewal bound).
      await stepHealthyMs(50);
      await stepHealthyMs(50);
      await stepHealthyMs(150);
      expect(controller.engaged).toBe(false);
      expect(controller.leaseRenewalPending).toBe(true);
      expect(controller.axes.vx).toBe(0);

      // Move focus from the velocity pad onto the toggle button and release W on the toggle button.
      getPadEl().dispatchEvent(
        new FocusEvent("blur", { relatedTarget: getEngageBtn() }),
      );
      getEngageBtn().focus();
      getEngageBtn().dispatchEvent(
        new KeyboardEvent("keyup", { key: "w", bubbles: true }),
      );
      flushSync();

      // Delayed +100ms renewal succeeds at +260ms; next teleop request MUST send vx: 0 (never stale vx: 4).
      stallRenewals = false;
      const countBeforeRecovery = sentTeleops.length;
      await stepHealthyMs(10);
      stalledResolvers.pop()?.({
        ok: true,
        result: { sysid: 1, lease_active: true, expires_ms: nowMs + 80 },
      });
      stalledResolvers.length = 0;
      await vi.advanceTimersByTimeAsync(0);
      flushSync();

      expect(controller.engaged).toBe(true);
      expect(controller.axes.vx).toBe(0);
      expect(sentTeleops.length).toBeGreaterThan(countBeforeRecovery);
      for (const pkt of sentTeleops.slice(countBeforeRecovery)) {
        expect(pkt.vx).toBe(0);
      }

      unmount(panel);
      host.remove();
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
    } finally {
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  // spec: uxs-control / Lease-bound at-most-once #84 velocity teleop with LinkTier and authority safety gates
  it("never opens a new teleop session when a click intended to disengage crosses lease expiry before release", async () => {
    vi.useFakeTimers();
    try {
      let nowMs = Date.parse("2026-11-27T21:30:00.000Z");
      const ws1Rig = new MockWebSocketRig();
      const ws2Rig = new MockWebSocketRig();
      const skgStore = createSkgStore({
        url: "ws://127.0.0.1:8082/ws",
        createSocket: ws2Rig.createSocket,
        now: () => nowMs,
      });
      const telemetryStore = createTelemetryStore({
        url: "ws://127.0.0.1:8081/ws",
        createSocket: ws1Rig.createSocket,
        now: () => nowMs,
      });
      telemetryStore.connect();
      skgStore.connect();
      ws1Rig.latest.serverOpen();
      ws2Rig.latest.serverOpen();

      const veh = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
        },
        { observedAt: new Date(nowMs - 20).toISOString() },
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: veh.id,
          revision: 1,
          payload: veh,
        }),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );

      let mode: "drop-renewals" | "stall-renewals" = "drop-renewals";
      const sentTeleops: ControlTeleopRequest[] = [];
      const stalledResolvers: Array<
        (res: Awaited<ReturnType<ControlClient["submitTeleop"]>>) => void
      > = [];

      const client: ControlClient = {
        async submitCommand() {
          throw new Error("unused");
        },
        async submitTeleop(req) {
          sentTeleops.push(req);
          if (!req.engage && !req.stop) {
            if (mode === "drop-renewals") {
              return {
                ok: false,
                error: {
                  code: "teleop_seq_superseded",
                  message: "simulated dropped renewal",
                  status: 409,
                },
              };
            }
            return await new Promise((resolve) => {
              stalledResolvers.push(resolve);
            });
          }
          return {
            ok: true,
            result: {
              sysid: req.sysid,
              lease_active: !req.stop,
              expires_ms: nowMs + 240,
            },
          };
        },
      };

      const controller = createActuationController({
        telemetryStore,
        skgStore,
        client,
        now: () => nowMs,
      });

      const host = document.createElement("div");
      document.body.appendChild(host);
      const panel = mount(ControlPanel, {
        target: host,
        props: {
          get vehicle() {
            return skgStore.getVehicle(veh.id)!;
          },
          telemetryStore,
          skgStore,
          client,
          controller,
          now: () => nowMs,
        },
      });
      flushSync();

      const getEngageBtn = (): HTMLButtonElement =>
        host.querySelector('[data-testid="teleop-engage-btn"]')!;

      let hbSeq = 0;
      const stepHealthyMs = async (deltaMs: number): Promise<void> => {
        nowMs += deltaMs;
        hbSeq += 1;
        telemetryStore.ingestRawFrame(
          buildTransitionFrame(1, {
            seq: hbSeq,
            kind: "heartbeat_edge",
            authority: "companion-teleop",
            linkTier: "sitl-local",
            timestamp: nowMs,
          }),
        );
        await vi.advanceTimersByTimeAsync(deltaMs);
        flushSync();
      };

      // Case A: Full lease expiry between pointerdown (239ms) and click release (241ms).
      expect(await controller.engageTeleop(skgStore.getVehicle(veh.id))).toBe(
        true,
      );
      flushSync();
      expect(sentTeleops.filter((r) => r.engage)).toHaveLength(1);

      await stepHealthyMs(239); // 239ms -> still engaged ("Disengage Teleop")
      expect(controller.engaged).toBe(true);
      expect(getEngageBtn().textContent?.trim()).toBe("Disengage Teleop");

      getEngageBtn().dispatchEvent(
        new PointerEvent("pointerdown", {
          button: 0,
          isPrimary: true,
          pointerId: 1,
          bubbles: true,
        }),
      );
      await stepHealthyMs(2); // 241ms -> confirmed lease expired at 240ms
      expect(controller.engaged).toBe(false);

      getEngageBtn().dispatchEvent(
        new PointerEvent("pointerup", {
          button: 0,
          isPrimary: true,
          pointerId: 1,
          bubbles: true,
        }),
      );
      getEngageBtn().dispatchEvent(
        new MouseEvent("click", {
          button: 0,
          detail: 1,
          bubbles: true,
          cancelable: true,
        }),
      );
      await vi.advanceTimersByTimeAsync(0);
      flushSync();

      expect(controller.engaged).toBe(false);
      expect(sentTeleops.filter((r) => r.engage)).toHaveLength(1);

      // Case B: Confirmed lease crosses into pending renewal grace between pointerdown (239ms) and click (241ms):
      // disengages the pending session (stop: true) and still sends zero new engage requests!
      mode = "stall-renewals";
      expect(await controller.engageTeleop(skgStore.getVehicle(veh.id))).toBe(
        true,
      );
      flushSync();
      expect(sentTeleops.filter((r) => r.engage)).toHaveLength(2);

      await stepHealthyMs(50);
      await stepHealthyMs(50);
      await stepHealthyMs(139); // +239ms -> still engaged ("Disengage Teleop")
      expect(controller.engaged).toBe(true);

      getEngageBtn().dispatchEvent(
        new PointerEvent("pointerdown", {
          button: 0,
          isPrimary: true,
          pointerId: 1,
          bubbles: true,
        }),
      );
      await stepHealthyMs(2); // +241ms -> crossed into leaseRenewalPending
      expect(controller.engaged).toBe(false);
      expect(controller.leaseRenewalPending).toBe(true);

      getEngageBtn().dispatchEvent(
        new PointerEvent("pointerup", {
          button: 0,
          isPrimary: true,
          pointerId: 1,
          bubbles: true,
        }),
      );
      getEngageBtn().dispatchEvent(
        new MouseEvent("click", {
          button: 0,
          detail: 1,
          bubbles: true,
          cancelable: true,
        }),
      );
      await vi.advanceTimersByTimeAsync(0);
      flushSync();

      expect(controller.engaged).toBe(false);
      expect(controller.leaseRenewalPending).toBe(false);
      expect(sentTeleops.filter((r) => r.engage)).toHaveLength(2);
      expect(sentTeleops.at(-1)?.stop).toBe(true);
      stalledResolvers.length = 0;

      unmount(panel);
      host.remove();
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
    } finally {
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  it("sends session-bound Stop when Disengage completes at 484ms after local expiry while server lease is still alive (preserving any replacement lease) and suppresses held Enter/Space repeat re-engagement", async () => {
    vi.useFakeTimers();
    try {
      const baseMs = Date.parse("2026-11-28T01:40:00.000Z");
      vi.setSystemTime(baseMs);
      const ws1Rig = new MockWebSocketRig();
      const ws2Rig = new MockWebSocketRig();
      const skgStore = createSkgStore({
        url: "ws://127.0.0.1:8082/ws",
        createSocket: ws2Rig.createSocket,
        now: () => Date.now(),
      });
      const telemetryStore = createTelemetryStore({
        url: "ws://127.0.0.1:8081/ws",
        createSocket: ws1Rig.createSocket,
        now: () => Date.now(),
      });
      telemetryStore.connect();
      skgStore.connect();
      ws1Rig.latest.serverOpen();
      ws2Rig.latest.serverOpen();

      const veh = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
        },
        { observedAt: new Date(Date.now() - 20).toISOString() },
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: veh.id,
          revision: 1,
          payload: veh,
        }),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );

      let serverLease = null as {
        session: string;
        expiresMs: number;
        vx: number;
      } | null;
      let delayRenewals = true;
      const sentTeleops: ControlTeleopRequest[] = [];
      const pendingRenewalResolvers: Array<() => void> = [];

      const client: ControlClient = {
        async submitCommand() {
          throw new Error("unused");
        },
        async submitTeleop(req) {
          sentTeleops.push(req);
          const reqSentOffsetMs = Date.now() - baseMs;
          if (req.stop) {
            if (
              serverLease !== null &&
              (!req.session || serverLease.session === req.session)
            ) {
              serverLease = null;
            }
            return {
              ok: true,
              result: { sysid: req.sysid, lease_active: false },
            };
          }
          if (req.engage) {
            serverLease = {
              session: req.session ?? "",
              expiresMs: Date.now() + 240,
              vx: req.vx,
            };
            return {
              ok: true,
              result: {
                sysid: req.sysid,
                lease_active: true,
                expires_ms: Date.now() + 240,
              },
            };
          }
          if (delayRenewals) {
            // Exact timeline:
            // - 0ms nonzero nudge lands on server at 230ms (extending serverLease to 470ms)
            // - 50ms nonzero timer renewal lands on server at 455ms (extending serverLease to 695ms)
            // while both HTTP responses stay pending past 484ms so client deadlines expire first!
            const serverArrivalDelayMs =
              reqSentOffsetMs === 0 ? 230 : reqSentOffsetMs === 50 ? 405 : 230;
            setTimeout(() => {
              const nowAtServer = Date.now();
              if (
                serverLease !== null &&
                serverLease.session === req.session &&
                nowAtServer < serverLease.expiresMs
              ) {
                serverLease = {
                  session: serverLease.session,
                  expiresMs: nowAtServer + 240,
                  vx: req.vx,
                };
              }
            }, serverArrivalDelayMs);
            await new Promise<void>((resolve) => {
              pendingRenewalResolvers.push(resolve);
            });
            return {
              ok: true,
              result: {
                sysid: req.sysid,
                lease_active: serverLease?.session === req.session,
                expires_ms: serverLease?.expiresMs ?? Date.now(),
              },
            };
          }
          if (serverLease !== null && serverLease.session === req.session) {
            serverLease = {
              session: serverLease.session,
              expiresMs: Date.now() + 240,
              vx: req.vx,
            };
          }
          return {
            ok: true,
            result: {
              sysid: req.sysid,
              lease_active: true,
              expires_ms: Date.now() + 240,
            },
          };
        },
      };

      const controller = createActuationController({
        telemetryStore,
        skgStore,
        client,
        now: () => Date.now(),
      });

      const host = document.createElement("div");
      document.body.appendChild(host);
      const panel = mount(ControlPanel, {
        target: host,
        props: {
          get vehicle() {
            return skgStore.getVehicle(veh.id)!;
          },
          telemetryStore,
          skgStore,
          client,
          controller,
          now: () => Date.now(),
        },
      });
      flushSync();

      const getEngageBtn = (): HTMLButtonElement =>
        host.querySelector('[data-testid="teleop-engage-btn"]')!;

      let hbSeq = 0;
      const stepMs = async (deltaMs: number): Promise<void> => {
        await vi.advanceTimersByTimeAsync(deltaMs);
        hbSeq += 1;
        telemetryStore.ingestRawFrame(
          buildTransitionFrame(1, {
            seq: hbSeq,
            kind: "heartbeat_edge",
            authority: "companion-teleop",
            linkTier: "sitl-local",
            timestamp: Date.now(),
          }),
        );
        flushSync();
      };

      // 1) Finding 7: Engage at 0ms, hold forward ('w'), nonzero renewals land on server at 230ms and 455ms
      // (extending serverLease to 695ms), press Disengage at 239ms, advance to 484ms (both local deadlines
      // expired -> controller.engaged === false), release Disengage at 484ms -> sends Stop for session1!
      expect(await controller.engageTeleop(skgStore.getVehicle(veh.id))).toBe(
        true,
      );
      const session1 = controller.engagedSession!;
      expect(session1).toBeTruthy();
      controller.handlePadKeyDown({ key: "w" });
      await Promise.resolve();

      await stepMs(239); // 230ms server renewal already landed; at 239ms client is still engaged!
      expect(controller.engaged).toBe(true);
      expect(getEngageBtn().textContent?.trim()).toBe("Disengage Teleop");

      getEngageBtn().dispatchEvent(
        new PointerEvent("pointerdown", {
          button: 0,
          isPrimary: true,
          pointerId: 1,
          bubbles: true,
        }),
      );

      // Advance to 484ms: 455ms server renewal extended serverLease to 695ms, while local client deadlines
      // expired at 240ms/340ms so controller.engaged & engagedSession are now false/null!
      await stepMs(245); // 239 + 245 = 484ms
      expect(controller.engaged).toBe(false);
      expect(controller.engagedSession).toBeNull();
      expect(serverLease?.session).toBe(session1);
      expect(serverLease!.expiresMs).toBe(baseMs + 695);
      expect(serverLease!.expiresMs).toBeGreaterThan(Date.now());

      getEngageBtn().dispatchEvent(
        new PointerEvent("pointerup", {
          button: 0,
          isPrimary: true,
          pointerId: 1,
          bubbles: true,
        }),
      );
      getEngageBtn().dispatchEvent(
        new MouseEvent("click", {
          button: 0,
          detail: 1,
          bubbles: true,
          cancelable: true,
        }),
      );
      await vi.advanceTimersByTimeAsync(0);
      flushSync();

      expect(sentTeleops.at(-1)).toMatchObject({
        sysid: 1,
        session: session1,
        stop: true,
        vx: 0,
      });
      expect(serverLease).toBeNull();
      expect(sentTeleops.filter((r) => r.engage)).toHaveLength(1);
      for (const r of pendingRenewalResolvers.splice(0)) {
        r();
      }
      await Promise.resolve();

      // Also verify replacement-session safety: stopping old session1 while session2 is engaged leaves session2 active!
      delayRenewals = false;
      expect(await controller.engageTeleop(skgStore.getVehicle(veh.id))).toBe(
        true,
      );
      const session2 = controller.engagedSession!;
      expect(session2).not.toBe(session1);
      await controller.disengageTeleop({
        sendZero: true,
        sysid: 1,
        session: session1,
      });
      expect(controller.engaged).toBe(true);
      expect(controller.engagedSession).toBe(session2);
      expect(serverLease?.session).toBe(session2);

      // 2) Finding 6A: Holding Enter on Disengage Teleop disengages once and suppresses auto-repeat re-engagement!
      const engagesBeforeHoldEnter = sentTeleops.filter((r) => r.engage).length;
      const stopsBeforeHoldEnter = sentTeleops.filter((r) => r.stop).length;
      const btn = getEngageBtn();
      btn.focus();
      expect(btn.textContent?.trim()).toBe("Disengage Teleop");

      const enterDown1 = new KeyboardEvent("keydown", {
        key: "Enter",
        code: "Enter",
        repeat: false,
        bubbles: true,
        cancelable: true,
      });
      btn.dispatchEvent(enterDown1);
      btn.click(); // Native <button> click on initial Enter keydown
      await vi.advanceTimersByTimeAsync(0);
      flushSync();

      expect(controller.engaged).toBe(false);
      expect(btn.textContent?.trim()).toBe("Engage Teleop");
      expect(sentTeleops.filter((r) => r.stop)).toHaveLength(
        stopsBeforeHoldEnter + 1,
      );

      // Simulate held Enter auto-repeats while button now reads "Engage Teleop":
      for (let i = 0; i < 3; i += 1) {
        const repeatEv = new KeyboardEvent("keydown", {
          key: "Enter",
          code: "Enter",
          repeat: true,
          bubbles: true,
          cancelable: true,
        });
        btn.dispatchEvent(repeatEv);
        expect(repeatEv.defaultPrevented).toBe(true);
        // Even if an environment dispatches a click during held Enter before keyup, buttonKeyConsumed blocks it:
        btn.click();
      }
      await vi.advanceTimersByTimeAsync(0);
      flushSync();

      expect(controller.engaged).toBe(false);
      expect(sentTeleops.filter((r) => r.engage)).toHaveLength(
        engagesBeforeHoldEnter,
      );

      btn.dispatchEvent(
        new KeyboardEvent("keyup", {
          key: "Enter",
          code: "Enter",
          bubbles: true,
          cancelable: true,
        }),
      );

      // 3) Finding 6B: Fresh Enter press engages, then holding Space across repeat keydowns disengages once on keyup without re-engaging!
      const spaceSessionOk = await controller.engageTeleop(
        skgStore.getVehicle(veh.id),
      );
      expect(spaceSessionOk).toBe(true);
      const spaceSession = controller.engagedSession!;
      flushSync();
      const engagesBeforeHoldSpace = sentTeleops.filter((r) => r.engage).length;
      const stopsBeforeHoldSpace = sentTeleops.filter((r) => r.stop).length;

      btn.focus();
      btn.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: " ",
          code: "Space",
          repeat: false,
          bubbles: true,
          cancelable: true,
        }),
      );
      for (let i = 0; i < 3; i += 1) {
        btn.dispatchEvent(
          new KeyboardEvent("keydown", {
            key: " ",
            code: "Space",
            repeat: true,
            bubbles: true,
            cancelable: true,
          }),
        );
      }
      btn.dispatchEvent(
        new KeyboardEvent("keyup", {
          key: " ",
          code: "Space",
          bubbles: true,
          cancelable: true,
        }),
      );
      btn.click(); // Native <button> click on Space keyup
      await vi.advanceTimersByTimeAsync(0);
      flushSync();

      expect(controller.engaged).toBe(false);
      expect(sentTeleops.filter((r) => r.stop)).toHaveLength(
        stopsBeforeHoldSpace + 1,
      );
      expect(sentTeleops.at(-1)).toMatchObject({
        sysid: 1,
        session: spaceSession,
        stop: true,
      });
      expect(sentTeleops.filter((r) => r.engage)).toHaveLength(
        engagesBeforeHoldSpace,
      );

      // 4) Finding 5: Holding Space on Disengage Teleop until the confirmed lease expires locally
      // and then releasing Space (including post-keyup microtask drain before any native click)
      // MUST send Stop for the captured session and zero new Engage requests!
      delayRenewals = true;
      const spaceExpOk = await controller.engageTeleop(
        skgStore.getVehicle(veh.id),
      );
      expect(spaceExpOk).toBe(true);
      const spaceExpSession = controller.engagedSession!;
      flushSync();
      const engagesBeforeExpiredSpace = sentTeleops.filter(
        (r) => r.engage,
      ).length;
      const stopsBeforeExpiredSpace = sentTeleops.filter((r) => r.stop).length;

      btn.focus();
      expect(btn.textContent?.trim()).toBe("Disengage Teleop");
      btn.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: " ",
          code: "Space",
          repeat: false,
          bubbles: true,
          cancelable: true,
        }),
      );

      // Advance past confirmed lease TTL + pending renewal grace with stalled renewals so local engaged becomes false while Space stays held.
      await stepMs(250);
      await stepMs(250);
      expect(controller.engaged).toBe(false);
      expect(btn.textContent?.trim()).toBe("Engage Teleop");

      const spaceUpAfterExpiry = new KeyboardEvent("keyup", {
        key: " ",
        code: "Space",
        bubbles: true,
        cancelable: true,
      });
      btn.dispatchEvent(spaceUpAfterExpiry);
      expect(spaceUpAfterExpiry.defaultPrevented).toBe(true);
      // Drain microtasks first (matching Chromium's post-keyup microtask checkpoint) before advancing macrotasks:
      await Promise.resolve();
      await vi.advanceTimersByTimeAsync(0);
      flushSync();

      expect(controller.engaged).toBe(false);
      expect(sentTeleops.filter((r) => r.engage)).toHaveLength(
        engagesBeforeExpiredSpace,
      );
      expect(sentTeleops.filter((r) => r.stop)).toHaveLength(
        stopsBeforeExpiredSpace + 1,
      );
      expect(sentTeleops.at(-1)).toMatchObject({
        sysid: 1,
        session: spaceExpSession,
        stop: true,
      });
      for (const r of pendingRenewalResolvers.splice(0)) {
        r();
      }
      await Promise.resolve();

      unmount(panel);
      host.remove();
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
    } finally {
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  // spec: uxs-control / Lease-bound at-most-once #84 velocity teleop with LinkTier and authority safety gates
  it("cancels held Space or pointer Engage gestures when the selected vehicle changes before release", async () => {
    vi.useFakeTimers();
    try {
      const nowMs = Date.parse("2026-11-28T04:00:00.000Z");
      const ws1Rig = new MockWebSocketRig();
      const ws2Rig = new MockWebSocketRig();
      const skgStore = createSkgStore({
        url: "ws://127.0.0.1:8082/ws",
        createSocket: ws2Rig.createSocket,
        now: () => nowMs,
      });
      const telemetryStore = createTelemetryStore({
        url: "ws://127.0.0.1:8081/ws",
        createSocket: ws1Rig.createSocket,
        now: () => nowMs,
      });
      telemetryStore.connect();
      skgStore.connect();
      ws1Rig.latest.serverOpen();
      ws2Rig.latest.serverOpen();

      const veh1 = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
        },
        { observedAt: new Date(nowMs - 20).toISOString() },
      );
      const veh3 = buildVehicleStoredPayload(
        3,
        {
          "uxs.domain.kind": "surface-boat",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "direct-bench",
          "uxs.health.armed": true,
        },
        { observedAt: new Date(nowMs - 20).toISOString() },
      );
      for (const [idx, v] of [veh1, veh3].entries()) {
        skgStore.ingestRawFrame(
          JSON.stringify({
            type: "put",
            bucket: "ENTITY_STATES",
            key: v.id,
            revision: idx + 1,
            payload: v,
          }),
        );
      }
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 2,
        }),
      );

      const sentTeleops: ControlTeleopRequest[] = [];
      const controller = createActuationController({
        telemetryStore,
        skgStore,
        now: () => nowMs,
        client: {
          async submitCommand() {
            throw new Error("unused");
          },
          async submitTeleop(req) {
            sentTeleops.push({ ...req });
            return {
              ok: true,
              result: {
                sysid: req.sysid,
                lease_active: !req.stop,
                expires_ms: nowMs + 240,
              },
            };
          },
        },
      });

      const viewportStore = createViewportStore();
      viewportStore.selectEntity(veh1.id);

      const host = document.createElement("div");
      document.body.appendChild(host);
      const panel = mount(ControlPanel, {
        target: host,
        props: {
          get vehicle() {
            return skgStore.getVehicle(viewportStore.selectedEntityId!)!;
          },
          telemetryStore,
          skgStore,
          controller,
          now: () => nowMs,
        },
      });
      flushSync();

      const btn = host.querySelector(
        '[data-testid="teleop-engage-btn"]',
      ) as HTMLButtonElement;
      btn.focus();

      // 1) Space held on #1 -> selection switches to #3 -> Space released: zero Engage requests!
      btn.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: " ",
          code: "Space",
          bubbles: true,
          cancelable: true,
        }),
      );
      viewportStore.selectEntity(veh3.id);
      flushSync();
      expect(
        host
          .querySelector('[data-testid="control-panel"]')
          ?.getAttribute("data-sysid"),
      ).toBe("3");

      btn.dispatchEvent(
        new KeyboardEvent("keyup", {
          key: " ",
          code: "Space",
          bubbles: true,
          cancelable: true,
        }),
      );
      await Promise.resolve();
      await vi.advanceTimersByTimeAsync(0);
      flushSync();
      expect(controller.engaged).toBe(false);
      expect(sentTeleops).toHaveLength(0);

      // 2) Round-trip #3 -> #1 -> #3 while Space is held ALSO cancels Engage!
      btn.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: " ",
          code: "Space",
          bubbles: true,
          cancelable: true,
        }),
      );
      viewportStore.selectEntity(veh1.id);
      flushSync();
      viewportStore.selectEntity(veh3.id);
      flushSync();
      btn.dispatchEvent(
        new KeyboardEvent("keyup", {
          key: " ",
          code: "Space",
          bubbles: true,
          cancelable: true,
        }),
      );
      await Promise.resolve();
      await vi.advanceTimersByTimeAsync(0);
      flushSync();
      expect(controller.engaged).toBe(false);
      expect(sentTeleops).toHaveLength(0);

      // 3) Pointer press on #3 -> selection switches to #1 -> click release ALSO cancels Engage!
      btn.dispatchEvent(
        new PointerEvent("pointerdown", {
          button: 0,
          isPrimary: true,
          pointerId: 1,
          bubbles: true,
          cancelable: true,
        }),
      );
      viewportStore.selectEntity(veh1.id);
      flushSync();
      btn.dispatchEvent(
        new PointerEvent("pointerup", {
          button: 0,
          isPrimary: true,
          pointerId: 1,
          bubbles: true,
        }),
      );
      btn.dispatchEvent(
        new MouseEvent("click", {
          button: 0,
          detail: 1,
          bubbles: true,
          cancelable: true,
        }),
      );
      await Promise.resolve();
      await vi.advanceTimersByTimeAsync(0);
      flushSync();
      expect(controller.engaged).toBe(false);
      expect(sentTeleops).toHaveLength(0);

      // 4) Fresh Space press + release on #1 engages sysid=1 cleanly!
      viewportStore.selectEntity(veh3.id);
      flushSync();
      btn.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: " ",
          code: "Space",
          bubbles: true,
          cancelable: true,
        }),
      );
      btn.dispatchEvent(
        new KeyboardEvent("keyup", {
          key: " ",
          code: "Space",
          bubbles: true,
          cancelable: true,
        }),
      );
      await Promise.resolve();
      await vi.advanceTimersByTimeAsync(0);
      flushSync();
      expect(controller.engaged).toBe(true);
      expect(controller.engagedSysId).toBe(3);
      expect(sentTeleops.filter((r) => r.engage)).toHaveLength(1);
      expect(sentTeleops[0]).toMatchObject({ sysid: 3, engage: true });

      unmount(panel);
      host.remove();
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
    } finally {
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  it("separates #77 COMMAND ACCEPTED from observed vehicle state under commit_unknown and preserves legacy CONFIRMED history rendering", async () => {
    const nowMs = Date.parse("2026-11-28T14:00:00.000Z");
    let clockMs = nowMs;
    const ws1Rig = new MockWebSocketRig();
    const ws2Rig = new MockWebSocketRig();
    const telemetryStore = createTelemetryStore({
      url: "ws://127.0.0.1:8081/ws",
      createSocket: ws1Rig.createSocket,
      now: () => clockMs,
    });
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8082/ws",
      createSocket: ws2Rig.createSocket,
      now: () => clockMs,
    });
    telemetryStore.connect();
    skgStore.connect();
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();

    const vehArmed = buildVehicleStoredPayload(
      1,
      {
        "uxs.domain.kind": "quadcopter",
        "uxs.authority.state": "companion-teleop",
        "uxs.mode.companion": "teleop-velocity",
        "uxs.link.tier": "sitl-local",
        "uxs.health.armed": true,
      },
      { observedAt: new Date(clockMs - 20).toISOString() },
    );
    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: vehArmed.id,
        revision: 1,
        payload: vehArmed,
      }),
    );
    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: 1,
      }),
    );

    const controller = createActuationController({
      telemetryStore,
      skgStore,
      now: () => clockMs,
      client: {
        async submitCommand(req) {
          return {
            ok: true,
            result: {
              command_id: "boxbotix.local.robotics.uxs.command.s1c12",
              sysid: req.sysid,
              cmd_id: 176,
              action: req.action,
              phase: "confirmed",
              ack_result: 0,
              detail: "Accepted by vehicle",
              issued_ms: nowMs + 2500,
            },
          };
        },
        async submitTeleop() {
          throw new Error("unused");
        },
      },
    });

    const host = document.createElement("div");
    document.body.appendChild(host);
    const panel = mount(ControlPanel, {
      target: host,
      props: {
        get vehicle() {
          return skgStore.getVehicle(vehArmed.id)!;
        },
        telemetryStore,
        skgStore,
        controller,
        now: () => clockMs,
      },
    });
    flushSync();

    try {
      // 1) Dropped-ACK disarm enters commit_unknown while observed vehicle state updates separately to disarmed:
      //    command badge stays commit_unknown with D2 copy while panel reflects disarmed vehicle state separately.
      const cmdId = "boxbotix.local.robotics.uxs.command.s1c10";
      clockMs = nowMs + 1720;
      skgStore.ingestRawFrame(
        buildCommandEntityFrame({
          id: cmdId,
          revision: 2,
          sysid: 1,
          cmdId: 400,
          action: "disarm",
          phase: "commit_unknown",
          ackResult: -1,
          issuedMs: nowMs,
          updatedMs: nowMs + 1500,
        }),
      );
      const vehDisarmed = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "disarmed",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": false,
        },
        { observedAt: new Date(nowMs + 1700).toISOString() },
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: vehDisarmed.id,
          revision: 3,
          payload: vehDisarmed,
        }),
      );
      telemetryStore.ingestRawFrame(
        buildTransitionFrame(1, {
          seq: 2,
          kind: "heartbeat_edge",
          armed: false,
          authority: "companion-teleop",
          companionMode: "disarmed",
          linkTier: "sitl-local",
          timestamp: nowMs + 1700,
        }),
      );
      flushSync();

      const statusBadge = host.querySelector(
        '[data-testid="control-command-status"]',
      ) as HTMLElement;
      expect(statusBadge.dataset.phase).toBe("commit_unknown");
      expect(statusBadge.textContent).toContain(
        "COMMIT UNKNOWN — Command acceptance unknown. Vehicle state is shown separately.",
      );
      // Vehicle state is reflected separately on the panel (Arm enabled once disarmed).
      const armBtn = host.querySelector(
        '[data-testid="cmd-arm"]',
      ) as HTMLButtonElement;
      expect(armBtn.disabled).toBe(false);

      // 2) Late unambiguous #77 COMMAND_ACK updates ENTITY_STATES projection to confirmed (ackResult = 0)
      //    and renders COMMAND ACCEPTED!
      skgStore.ingestRawFrame(
        buildCommandEntityFrame({
          id: cmdId,
          revision: 4,
          sysid: 1,
          cmdId: 400,
          action: "disarm",
          phase: "confirmed",
          ackResult: 0,
          detail: "Accepted by vehicle (#77 COMMAND_ACK)",
          issuedMs: nowMs,
          updatedMs: nowMs + 1900,
        }),
      );
      flushSync();
      expect(statusBadge.dataset.phase).toBe("confirmed");
      expect(statusBadge.textContent).toContain("COMMAND ACCEPTED");
      expect(statusBadge.textContent).toContain(
        "Accepted by vehicle (#77 COMMAND_ACK)",
      );

      // 3) Historical heartbeat-reconciled row (phase = "confirmed", ackResult = -1) renders CONFIRMED
      //    (not COMMAND ACCEPTED) and preserves its stored detail string (D3).
      skgStore.ingestRawFrame(
        buildCommandEntityFrame({
          id: "boxbotix.local.robotics.uxs.command.s1c11",
          revision: 5,
          sysid: 1,
          cmdId: 17,
          action: "hold-position",
          phase: "confirmed",
          ackResult: -1,
          detail: "Reconciled via #0 HEARTBEAT (hold-position)",
          issuedMs: nowMs + 2000,
          updatedMs: nowMs + 2200,
        }),
      );
      flushSync();
      expect(statusBadge.dataset.phase).toBe("confirmed");
      expect(statusBadge.textContent).toContain("CONFIRMED");
      expect(statusBadge.textContent).not.toContain("COMMAND ACCEPTED");
      expect(statusBadge.textContent).toContain(
        "Reconciled via #0 HEARTBEAT (hold-position)",
      );

      // 4) Fast accepted #77 receipt returned synchronously in POST /control/command response BEFORE
      //    ENTITY_STATES graph delivery carries ack_result = 0 into optimisticCommand and renders COMMAND ACCEPTED!
      clockMs = nowMs + 2520;
      const vehHold = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "hold-position",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
        },
        { observedAt: new Date(nowMs + 2500).toISOString() },
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: vehHold.id,
          revision: 6,
          payload: vehHold,
        }),
      );
      telemetryStore.ingestRawFrame(
        buildTransitionFrame(1, {
          seq: 3,
          kind: "heartbeat_edge",
          armed: true,
          authority: "companion-teleop",
          companionMode: "hold-position",
          linkTier: "sitl-local",
          timestamp: nowMs + 2500,
        }),
      );
      flushSync();
      const fastResp = await controller.sendDiscreteCommand(
        skgStore.getVehicle(vehHold.id)!,
        "mode-teleop",
      );
      expect(fastResp.ok).toBe(true);
      flushSync();
      expect(controller.latestCommand?.ackResult).toBe(0);
      expect(statusBadge.dataset.phase).toBe("confirmed");
      expect(statusBadge.textContent).toContain("COMMAND ACCEPTED");
      expect(statusBadge.textContent).toContain("Accepted by vehicle");
    } finally {
      unmount(panel);
      host.remove();
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
    }
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  it.each([
    "original",
    "edge-first",
    "graph-first",
    "edge-pending-graph-outcome",
    ...["forward", "rollback"].flatMap((clock) =>
      "abcd abdc acbd bacd badc bcad bcda bdac bdca cabd cbad cbda"
        .split(" ")
        .flatMap((order) => [
          `crossboot-${clock}-${order}`,
          `seen-crossboot-${clock}-${order}`,
          `lost-response-${clock}-${order}`,
          `same-host-error-${clock}-${order}`,
        ]),
    ),
    "late-previous-boot",
    ...["abc", "acb", "bac", "bca", "cab", "cba"].map(
      (order) => `replay-${order}`,
    ),
    "multiboot-extract-invariance",
    ...["forward", "rollback"].flatMap((clock) =>
      "abcd abdc acbd bacd badc bcad bcda bdac bdca cabd cbad cbda"
        .split(" ")
        .map((order) => `${clock}-${order}`),
    ),
  ])("command receipt reconciliation (%s)", async (scenario) => {
    const baseMs = Date.parse("2026-11-28T15:00:00.000Z");
    let clockMs = baseMs;
    const ws1Rig = new MockWebSocketRig();
    const ws2Rig = new MockWebSocketRig();
    const telemetryStore = createTelemetryStore({
      url: "ws://127.0.0.1:8081/ws",
      createSocket: ws1Rig.createSocket,
      now: () => clockMs,
    });
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8082/ws",
      createSocket: ws2Rig.createSocket,
      now: () => clockMs,
    });
    telemetryStore.connect();
    skgStore.connect();
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();

    const veh = buildVehicleStoredPayload(
      1,
      {
        "uxs.domain.kind": "quadcopter",
        "uxs.authority.state": "companion-teleop",
        "uxs.mode.companion": "teleop-velocity",
        "uxs.link.tier": "sitl-local",
        "uxs.health.armed": true,
        "uxs.kinematics.ned": [1.0, 0.0, -0.2],
        "uxs.kinematics.vx": 0,
        "uxs.kinematics.vy": 0,
        "uxs.kinematics.vz": 0,
      },
      { observedAt: new Date(clockMs - 10).toISOString() },
    );
    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: veh.id,
        revision: 1,
        payload: veh,
      }),
    );
    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: 1,
      }),
    );

    const pendingDeferreds: Array<
      (res: Awaited<ReturnType<ControlClient["submitCommand"]>>) => void
    > = [];
    const controller = createActuationController({
      telemetryStore,
      skgStore,
      now: () => clockMs,
      client: {
        submitCommand() {
          return new Promise((resolve) => {
            pendingDeferreds.push(resolve);
          });
        },
        async submitTeleop() {
          throw new Error("unused");
        },
      },
    });

    const host = document.createElement("div");
    document.body.appendChild(host);
    const panel = mount(ControlPanel, {
      target: host,
      props: {
        get vehicle() {
          return skgStore.getVehicle(veh.id)!;
        },
        telemetryStore,
        skgStore,
        controller,
        now: () => clockMs,
      },
    });
    flushSync();

    let rev = 2;
    try {
      const vehicle = skgStore.getVehicle(veh.id)!;
      if (scenario === "late-previous-boot" || scenario.startsWith("replay-")) {
        const prefix = "boxbotix.bbops.robotics.uxs.command.s1t";
        const makeId = (offset: number, nonce: string, seq: number) =>
          `${prefix}${(BigInt(baseMs + offset) * 1_000_000n).toString(36)}n${nonce}c${seq}`;
        const a = makeId(10_000, "a1b2c3d4e501", 1);
        const b = makeId(-10_000, "a1b2c3d4e501", 2);
        const c = makeId(-5_000, "f1e2d3c4b502", 1);
        const publish = (
          id: string,
          offset: number,
          phase: DiscreteCommandPhase,
          action: string,
          code: number,
        ) =>
          skgStore.ingestRawFrame(
            buildCommandEntityFrame({
              id,
              revision: rev++,
              sysid: 1,
              cmdId: code,
              action,
              phase,
              ackResult: phase === "confirmed" ? 0 : -1,
              issuedMs: baseMs + offset,
              updatedMs: baseMs + offset + 1,
            }),
          );
        if (scenario === "late-previous-boot") {
          publish(b, -10_000, "confirmed", "mode-teleop", 176);
        }
        flushSync();
        const button = host.querySelector<HTMLButtonElement>(
          '[data-testid="cmd-disarm"]',
        )!;
        expect(button.disabled).toBe(false);
        button.click();
        expect(pendingDeferreds).toHaveLength(1);
        pendingDeferreds[0]!({
          ok: true,
          result: {
            command_id: c,
            sysid: 1,
            cmd_id: 400,
            action: "disarm",
            phase: "confirmed",
            ack_result: 0,
            detail: "Accepted by vehicle",
            issued_ms: baseMs - 5_000,
          },
        });
        await Promise.resolve();
        await Promise.resolve();
        flushSync();
        expect(controller.latestCommand?.id).toBe(c);
        if (scenario.startsWith("replay-")) {
          for (const row of scenario.slice("replay-".length)) {
            if (row === "a") {
              publish(a, 10_000, "commit_unknown", "hold-position", 17);
            }
            if (row === "b") {
              publish(b, -10_000, "confirmed", "mode-teleop", 176);
            }
            if (row === "c") {
              publish(c, -5_000, "confirmed", "disarm", 400);
            }
          }
        } else {
          publish(c, -5_000, "confirmed", "disarm", 400);
          flushSync();
          expect(controller.latestCommand?.kvRevision).toBeGreaterThan(0);
          publish(a, 10_000, "commit_unknown", "hold-position", 17);
        }
        flushSync();
        expect(
          extractLatestVehicleCommand(skgStore.entities.values(), 1)?.id,
        ).toBe(c);
        const badge = host.querySelector<HTMLElement>(
          '[data-testid="control-command-status"]',
        )!;
        expect(badge.dataset.commandId).toBe(c);
        expect(controller.latestCommand?.id).toBe(c);
        expect(controller.latestCommand?.phase).toBe("confirmed");
        // A genuinely newer command in the current boot still takes over even with an even lower rolled-back timestamp.
        const next = makeId(-7_000, "f1e2d3c4b502", 2);
        publish(next, -7_000, "confirmed", "hold-position", 17);
        flushSync();
        expect(controller.latestCommand?.id).toBe(next);
        expect(badge.dataset.commandId).toBe(next);
        return;
      }

      if (scenario === "multiboot-extract-invariance") {
        // Boot 1 issues c1 at t=baseMs+10000, steps clock back to baseMs-10000 and issues c2,
        // then restarts as Boot 2 at baseMs-5000 and issues c1. Every permutation must select C.
        const makeEntity = (id: string, issuedMs: number, revision: number) => {
          skgStore.ingestRawFrame(
            buildCommandEntityFrame({
              id,
              revision,
              sysid: 1,
              cmdId: 17,
              action: "hold-position",
              phase: "confirmed",
              ackResult: 0,
              issuedMs,
              updatedMs: issuedMs,
            }),
          );
          return skgStore.entities.get(id)!;
        };
        const entA = makeEntity(
          "boxbotix.bbops.robotics.uxs.command.s1tdn7009999nboot111111111111c1",
          baseMs + 10_000,
          10,
        );
        const entB = makeEntity(
          "boxbotix.bbops.robotics.uxs.command.s1tdn6990000nboot111111111111c2",
          baseMs - 10_000,
          11,
        );
        const entC = makeEntity(
          "boxbotix.bbops.robotics.uxs.command.s1tdn6995000nboot222222222222c1",
          baseMs - 5_000,
          12,
        );
        const perms = [
          [entA, entB, entC],
          [entA, entC, entB],
          [entB, entA, entC],
          [entB, entC, entA],
          [entC, entA, entB],
          [entC, entB, entA],
        ];
        for (const perm of perms) {
          expect(extractLatestVehicleCommand(perm, 1)?.id).toBe(entC.id);
        }
        return;
      }

      if (
        scenario === "edge-first" ||
        scenario === "graph-first" ||
        scenario === "edge-pending-graph-outcome"
      ) {
        const action = "sitl-crsf-override";
        const id = "boxbotix.bbops.robotics.uxs.command.s1t1234nfeed1234c1";
        const request = controller.sendDiscreteCommand(vehicle, action, {
          param1: 1,
        });
        pendingDeferreds[0]!({
          ok: true,
          result: {
            command_id: id,
            sysid: 1,
            cmd_id: 31010,
            action,
            phase: "pending",
            ack_result: -1,
            detail: "Awaiting COMMAND_ACK",
            issued_ms: baseMs,
          },
        });
        await request;
        flushSync();

        const schedule =
          scenario === "edge-first"
            ? (["edge", "graph-unknown"] as const)
            : scenario === "graph-first"
              ? (["graph-unknown", "edge"] as const)
              : (["edge", "graph-pending", "graph-unknown"] as const);

        for (const event of schedule) {
          if (event === "edge") {
            telemetryStore.ingestRawFrame(
              buildTransitionFrame(1, {
                seq: 5,
                kind: "heartbeat_edge",
                armed: true,
                authority: "direct-crsf-override",
                companionMode: "hold-position",
                linkTier: "sitl-local",
                timestamp: baseMs + 100,
              }),
            );
            flushSync();
            expect(controller.preemptionLatch).not.toBeNull();
          } else if (event === "graph-pending") {
            skgStore.ingestRawFrame(
              buildCommandEntityFrame({
                id,
                revision: rev++,
                sysid: 1,
                cmdId: 31010,
                action,
                phase: "pending",
                ackResult: -1,
                issuedMs: baseMs,
                updatedMs: baseMs + 50,
              }),
            );
            flushSync();
            // Delayed initial pending write must not regress the immediate local preemption feedback
            expect(controller.latestCommand?.phase).toBe("preempted");
          } else {
            skgStore.ingestRawFrame(
              buildCommandEntityFrame({
                id,
                revision: rev++,
                sysid: 1,
                cmdId: 31010,
                action,
                phase: "commit_unknown",
                ackResult: -1,
                issuedMs: baseMs,
                updatedMs: baseMs + 1800,
              }),
            );
            flushSync();
          }
        }

        const badge = host.querySelector(
          '[data-testid="control-command-status"]',
        ) as HTMLElement;
        expect(controller.latestCommand?.id).toBe(id);
        expect(controller.latestCommand?.phase).toBe("commit_unknown");
        expect(badge.dataset.phase).toBe("commit_unknown");
        expect(controller.preemptionLatch).not.toBeNull();
        return;
      }

      if (scenario !== "original") {
        const sameHostError = scenario.startsWith("same-host-error-");
        const lostResponse =
          sameHostError || scenario.startsWith("lost-response-");
        const seenCrossBoot =
          scenario.startsWith("seen-crossboot-") ||
          scenario.startsWith("lost-response-");
        const isCrossBoot =
          !sameHostError &&
          (seenCrossBoot || scenario.startsWith("crossboot-"));
        const normalized = sameHostError
          ? scenario.slice("same-host-error-".length)
          : scenario.startsWith("seen-crossboot-")
            ? scenario.slice("seen-crossboot-".length)
            : scenario.startsWith("lost-response-")
              ? scenario.slice("lost-response-".length)
              : isCrossBoot
                ? scenario.slice("crossboot-".length)
                : scenario;
        const [clock, order] = normalized.split("-") as [string, string];
        const disarmMs = baseMs + (clock === "forward" ? 10_000 : -10_000);
        const makeId = (ms: number, nonce: string, seq: number) =>
          `boxbotix.bbops.robotics.uxs.command.s1t${(BigInt(ms) * 1_000_000n).toString(36)}n${nonce}c${seq}`;
        const holdId = makeId(
          baseMs,
          isCrossBoot ? "aaaabbbb1111" : "feed1234",
          isCrossBoot ? 5 : 1,
        );
        const disarmId = makeId(
          disarmMs,
          isCrossBoot ? "ccccdddd2222" : "feed1234",
          isCrossBoot ? 1 : 2,
        );
        const priorBootSeedId = makeId(baseMs - 60_000, "aaaabbbb1111", 4);
        if (seenCrossBoot) {
          // Boot A was already observed before the new boot's Disarm receipt.
          skgStore.ingestRawFrame(
            buildCommandEntityFrame({
              id: priorBootSeedId,
              revision: rev++,
              sysid: 1,
              cmdId: 176,
              action: "mode-teleop",
              phase: "confirmed",
              ackResult: 0,
              issuedMs: baseMs - 60_000,
              updatedMs: baseMs - 60_000,
            }),
          );
          flushSync();
        }
        const hold = controller.sendDiscreteCommand(vehicle, "hold-position");
        const disarm = controller.sendDiscreteCommand(vehicle, "disarm");
        expect(controller.submittingAction).toBe("disarm");
        let acknowledged = false;
        let disarmHttpDone = false;
        // a = Hold HTTP, b = Hold graph, c = Disarm HTTP, d = Disarm graph.
        for (const event of order) {
          const second = event === "c" || event === "d";
          const cmd = second ? disarmId : holdId;
          const issued = second ? disarmMs : baseMs;
          const action = second
            ? ("disarm" as const)
            : ("hold-position" as const);
          const code = second ? 400 : 17;
          if (event === "a" || event === "c") {
            pendingDeferreds[second ? 1 : 0]!(
              lostResponse && !second
                ? {
                    ok: false,
                    error: {
                      code: "network_error",
                      message: "Connection closed before HTTP reply",
                      status: 0,
                    },
                  }
                : {
                    ok: true,
                    result: {
                      command_id: cmd,
                      sysid: 1,
                      cmd_id: code,
                      action,
                      phase: second ? "confirmed" : "pending",
                      ack_result: second ? 0 : -1,
                      detail: second
                        ? "Accepted by vehicle"
                        : "Awaiting COMMAND_ACK",
                      issued_ms: issued,
                    },
                  },
            );
            await (second ? disarm : hold);
            acknowledged ||= second;
            disarmHttpDone ||= second;
            if (!disarmHttpDone) {
              expect(controller.submittingAction).toBe("disarm");
            }
          } else {
            skgStore.ingestRawFrame(
              buildCommandEntityFrame({
                id: cmd,
                revision: rev++,
                sysid: 1,
                cmdId: code,
                action,
                phase: "pending",
                issuedMs: issued,
                updatedMs: issued,
              }),
            );
          }
          flushSync();
          if (acknowledged) {
            const badge = host.querySelector(
              '[data-testid="control-command-status"]',
            ) as HTMLElement;
            expect(controller.latestCommand?.id).toBe(disarmId);
            expect(controller.latestCommand?.phase).toBe("confirmed");
            expect(badge.dataset.commandId).toBe(disarmId);
            expect(badge.dataset.phase).toBe("confirmed");
          }
        }
        if (isCrossBoot) {
          // After restart the server recovered the previous boot's Hold (and any sibling row) as indeterminate.
          skgStore.ingestRawFrame(
            buildCommandEntityFrame({
              id: holdId,
              revision: rev++,
              sysid: 1,
              cmdId: 17,
              action: "hold-position",
              phase: "commit_unknown",
              ackResult: -1,
              issuedMs: baseMs,
              updatedMs: disarmMs - 1,
            }),
          );
          if (!lostResponse) {
            skgStore.ingestRawFrame(
              buildCommandEntityFrame({
                id: makeId(baseMs + 50, "aaaabbbb1111", 6),
                revision: rev++,
                sysid: 1,
                cmdId: 17,
                action: "hold-position",
                phase: "commit_unknown",
                ackResult: -1,
                issuedMs: baseMs + 50,
                updatedMs: baseMs + 60,
              }),
            );
          }
        }
        skgStore.ingestRawFrame(
          buildCommandEntityFrame({
            id: disarmId,
            revision: rev++,
            sysid: 1,
            cmdId: 400,
            action: "disarm",
            phase: "confirmed",
            ackResult: 0,
            issuedMs: disarmMs,
            updatedMs: disarmMs + 10,
          }),
        );
        flushSync();
        const badge = host.querySelector(
          '[data-testid="control-command-status"]',
        ) as HTMLElement;
        expect(controller.latestCommand?.id).toBe(disarmId);
        expect(controller.latestCommand?.phase).toBe("confirmed");
        expect(controller.latestCommand?.kvRevision).toBeGreaterThan(0);
        expect(badge.dataset.commandId).toBe(disarmId);
        expect(badge.dataset.phase).toBe("confirmed");
        expect(controller.submittingAction).toBeNull();
        if (isCrossBoot) {
          const nextId = makeId(disarmMs - 500, "ccccdddd2222", 2);
          skgStore.ingestRawFrame(
            buildCommandEntityFrame({
              id: nextId,
              revision: rev++,
              sysid: 1,
              cmdId: 176,
              action: "mode-teleop",
              phase: "confirmed",
              ackResult: 0,
              issuedMs: disarmMs - 500,
              updatedMs: disarmMs - 490,
            }),
          );
          flushSync();
          expect(badge.dataset.commandId).toBe(nextId);

          if (scenario === "lost-response-rollback-abcd") {
            // Evict Boot A rows from skgStore, accept a Boot C receipt, then replay a late Boot A row:
            // transitive priorBootNonces carry-forward still keeps Boot C authoritative.
            skgStore.ingestRawFrame(
              JSON.stringify({
                type: "delete",
                bucket: "ENTITY_STATES",
                key: priorBootSeedId,
                revision: rev++,
              }),
            );
            skgStore.ingestRawFrame(
              JSON.stringify({
                type: "delete",
                bucket: "ENTITY_STATES",
                key: holdId,
                revision: rev++,
              }),
            );
            const bootCId = makeId(disarmMs - 1000, "dddd3333eeee", 1);
            const bootCPromise = controller.sendDiscreteCommand(
              vehicle,
              "mode-autonomous",
            );
            pendingDeferreds[2]!({
              ok: true,
              result: {
                command_id: bootCId,
                sysid: 1,
                cmd_id: 176,
                action: "mode-autonomous",
                phase: "confirmed",
                ack_result: 0,
                detail: "Accepted by vehicle",
                issued_ms: disarmMs - 1000,
              },
            });
            await bootCPromise;
            skgStore.ingestRawFrame(
              buildCommandEntityFrame({
                id: makeId(baseMs + 20_000, "aaaabbbb1111", 8),
                revision: rev++,
                sysid: 1,
                cmdId: 17,
                action: "hold-position",
                phase: "commit_unknown",
                ackResult: -1,
                issuedMs: baseMs + 20_000,
                updatedMs: baseMs + 20_010,
              }),
            );
            flushSync();
            expect(controller.latestCommand?.id).toBe(bootCId);
            expect(badge.dataset.commandId).toBe(bootCId);
          }
        }
        return;
      }

      // Order A on mounted ControlPanel: Graph(pending) arrives BEFORE HTTP(confirmed, ack_result: 0),
      // then Graph(confirmed) arrives later.
      const cmdA =
        "boxbotix.bbops.robotics.uxs.command.s1tdn7000100n0101010101010101c1";
      const pA = controller.sendDiscreteCommand(
        skgStore.getVehicle(veh.id)!,
        "hold-position",
      );
      expect(pendingDeferreds.length).toBe(1);

      skgStore.ingestRawFrame(
        buildCommandEntityFrame({
          id: cmdA,
          revision: rev++,
          sysid: 1,
          cmdId: 17,
          action: "hold-position",
          phase: "pending",
          ackResult: -1,
          detail: "Dispatched",
          issuedMs: clockMs,
          updatedMs: clockMs,
        }),
      );
      flushSync();
      const badge = host.querySelector(
        '[data-testid="control-command-status"]',
      ) as HTMLElement;
      expect(badge.dataset.phase).toBe("pending");

      pendingDeferreds.shift()!({
        ok: true,
        result: {
          command_id: cmdA,
          sysid: 1,
          cmd_id: 17,
          action: "hold-position",
          phase: "confirmed",
          ack_result: 0,
          detail: "Accepted by vehicle",
          issued_ms: clockMs,
        },
      });
      await pA;
      flushSync();
      // Immediately transitions PENDING -> COMMAND ACCEPTED despite Graph(pending) already in skgStore!
      expect(controller.latestCommand?.id).toBe(cmdA);
      expect(controller.latestCommand?.phase).toBe("confirmed");
      expect(controller.latestCommand?.kvRevision).toBe(0);
      expect(badge.dataset.phase).toBe("confirmed");
      expect(badge.textContent).toContain("COMMAND ACCEPTED");

      // Terminal Graph(confirmed) arrives and takes over (kvRevision > 0).
      const terminalRevA = rev++;
      skgStore.ingestRawFrame(
        buildCommandEntityFrame({
          id: cmdA,
          revision: terminalRevA,
          sysid: 1,
          cmdId: 17,
          action: "hold-position",
          phase: "confirmed",
          ackResult: 0,
          detail: "Accepted by vehicle",
          issuedMs: clockMs,
          updatedMs: clockMs + 5,
        }),
      );
      flushSync();
      expect(controller.latestCommand?.kvRevision).toBe(terminalRevA);
      expect(badge.dataset.phase).toBe("confirmed");
      expect(badge.textContent).toContain("COMMAND ACCEPTED");

      // Order B on mounted ControlPanel: HTTP(confirmed, ack_result: 0) resolves BEFORE stale Graph(pending),
      // then stale Graph(pending) arrives, then Graph(confirmed) arrives.
      clockMs += 100;
      const cmdB =
        "boxbotix.bbops.robotics.uxs.command.s1tdn7000200n0101010101010101c2";
      const pB = controller.sendDiscreteCommand(
        skgStore.getVehicle(veh.id)!,
        "disarm",
      );
      pendingDeferreds.shift()!({
        ok: true,
        result: {
          command_id: cmdB,
          sysid: 1,
          cmd_id: 400,
          action: "disarm",
          phase: "confirmed",
          ack_result: 0,
          detail: "Accepted by vehicle",
          issued_ms: clockMs,
        },
      });
      await pB;
      flushSync();
      expect(controller.latestCommand?.id).toBe(cmdB);
      expect(controller.latestCommand?.phase).toBe("confirmed");
      expect(badge.dataset.phase).toBe("confirmed");
      expect(badge.textContent).toContain("COMMAND ACCEPTED");

      // Stale Graph(pending) arrives AFTER HTTP(confirmed) -> MUST NOT revert to PENDING!
      skgStore.ingestRawFrame(
        buildCommandEntityFrame({
          id: cmdB,
          revision: rev++,
          sysid: 1,
          cmdId: 400,
          action: "disarm",
          phase: "pending",
          ackResult: -1,
          detail: "Dispatched",
          issuedMs: clockMs,
          updatedMs: clockMs,
        }),
      );
      flushSync();
      expect(controller.latestCommand?.id).toBe(cmdB);
      expect(controller.latestCommand?.phase).toBe("confirmed");
      expect(controller.latestCommand?.kvRevision).toBe(0);
      expect(badge.dataset.phase).toBe("confirmed");
      expect(badge.textContent).toContain("COMMAND ACCEPTED");

      // Terminal Graph(confirmed) arrives -> takes over cleanly.
      const terminalRevB = rev++;
      skgStore.ingestRawFrame(
        buildCommandEntityFrame({
          id: cmdB,
          revision: terminalRevB,
          sysid: 1,
          cmdId: 400,
          action: "disarm",
          phase: "confirmed",
          ackResult: 0,
          detail: "Accepted by vehicle",
          issuedMs: clockMs,
          updatedMs: clockMs + 4,
        }),
      );
      flushSync();
      expect(controller.latestCommand?.kvRevision).toBe(terminalRevB);
      expect(badge.dataset.phase).toBe("confirmed");

      // Order C: Graph(rejected) arrives BEFORE slow HTTP(pending), plus rejected/commit_unknown vs stale Graph(pending).
      clockMs += 100;
      const cmdC =
        "boxbotix.bbops.robotics.uxs.command.s1tdn7000300n0101010101010101c3";
      const pC = controller.sendDiscreteCommand(
        skgStore.getVehicle(veh.id)!,
        "mode-autonomous",
      );
      const terminalRevC = rev++;
      skgStore.ingestRawFrame(
        buildCommandEntityFrame({
          id: cmdC,
          revision: terminalRevC,
          sysid: 1,
          cmdId: 176,
          action: "mode-autonomous",
          phase: "rejected",
          ackResult: 2,
          detail: "Denied by vehicle",
          issuedMs: clockMs,
          updatedMs: clockMs + 2,
        }),
      );
      flushSync();
      expect(badge.dataset.phase).toBe("rejected");

      // Slow HTTP(pending) resolves AFTER Graph(rejected) -> MUST NOT downgrade rejected to pending!
      pendingDeferreds.shift()!({
        ok: true,
        result: {
          command_id: cmdC,
          sysid: 1,
          cmd_id: 176,
          action: "mode-autonomous",
          phase: "pending",
          ack_result: -1,
          detail: "Dispatched",
          issued_ms: clockMs,
        },
      });
      await pC;
      flushSync();
      expect(controller.latestCommand?.id).toBe(cmdC);
      expect(controller.latestCommand?.phase).toBe("rejected");
      expect(controller.latestCommand?.kvRevision).toBe(terminalRevC);
      expect(badge.dataset.phase).toBe("rejected");

      // Order D: Wall-clock rollback (-10s) between C_old and C_rolledBack + lagging WS2 updates on C_old
      // and stale Graph(C_rolledBack, pending): C_rolledBack stays authoritative and monotonic!
      clockMs -= 10_000;
      const cmdRollback =
        "boxbotix.bbops.robotics.uxs.command.s1tdn6999000n0202020202020202c1";
      const pRoll = controller.sendDiscreteCommand(
        skgStore.getVehicle(veh.id)!,
        "hold-position",
      );
      pendingDeferreds.shift()!({
        ok: true,
        result: {
          command_id: cmdRollback,
          sysid: 1,
          cmd_id: 17,
          action: "hold-position",
          phase: "rejected",
          ack_result: 4,
          detail: "Execution failed on vehicle",
          issued_ms: clockMs,
        },
      });
      await pRoll;
      flushSync();
      expect(controller.latestCommand?.id).toBe(cmdRollback);
      expect(controller.latestCommand?.phase).toBe("rejected");
      expect(badge.dataset.phase).toBe("rejected");

      // Stale Graph(cmdRollback, pending) arrives AND older higher-timestamp cmdC gets a late KV update:
      // neither may overwrite cmdRollback's terminal rejected receipt!
      skgStore.ingestRawFrame(
        buildCommandEntityFrame({
          id: cmdRollback,
          revision: rev++,
          sysid: 1,
          cmdId: 17,
          action: "hold-position",
          phase: "pending",
          ackResult: -1,
          detail: "Dispatched",
          issuedMs: clockMs,
          updatedMs: clockMs,
        }),
      );
      skgStore.ingestRawFrame(
        buildCommandEntityFrame({
          id: cmdC,
          revision: rev++,
          sysid: 1,
          cmdId: 176,
          action: "mode-autonomous",
          phase: "rejected",
          ackResult: 2,
          detail: "Denied by vehicle",
          issuedMs: baseMs + 200,
          updatedMs: baseMs + 500,
        }),
      );
      flushSync();
      expect(controller.latestCommand?.id).toBe(cmdRollback);
      expect(controller.latestCommand?.phase).toBe("rejected");
      expect(controller.latestCommand?.kvRevision).toBe(0);
      expect(badge.dataset.phase).toBe("rejected");

      // Terminal Graph(cmdRollback, rejected) arrives -> takes over (kvRevision > 0) while keeping cmdC excluded!
      const terminalRevRoll = rev++;
      skgStore.ingestRawFrame(
        buildCommandEntityFrame({
          id: cmdRollback,
          revision: terminalRevRoll,
          sysid: 1,
          cmdId: 17,
          action: "hold-position",
          phase: "rejected",
          ackResult: 4,
          detail: "Execution failed on vehicle",
          issuedMs: clockMs,
          updatedMs: clockMs + 3,
        }),
      );
      flushSync();
      expect(controller.latestCommand?.id).toBe(cmdRollback);
      expect(controller.latestCommand?.phase).toBe("rejected");
      expect(controller.latestCommand?.kvRevision).toBe(terminalRevRoll);

      // Order E: Overlapping concurrent submissions (p1 submitted first with higher issued_ms, p2 submitted
      // second after clock rollback and resolves FIRST): late-resolving p1 MUST NOT overwrite p2!
      const pFirst = controller.sendDiscreteCommand(
        skgStore.getVehicle(veh.id)!,
        "mode-teleop",
      );
      const pSecond = controller.sendDiscreteCommand(
        skgStore.getVehicle(veh.id)!,
        "hold-position",
      );
      expect(pendingDeferreds.length).toBe(2);
      const resolveFirst = pendingDeferreds.shift()!;
      const resolveSecond = pendingDeferreds.shift()!;

      const cmdFirst =
        "boxbotix.bbops.robotics.uxs.command.s1tdn7000900n0202020202020202c2";
      const cmdSecond =
        "boxbotix.bbops.robotics.uxs.command.s1tdn6998000n0202020202020202c3";
      resolveSecond({
        ok: true,
        result: {
          command_id: cmdSecond,
          sysid: 1,
          cmd_id: 17,
          action: "hold-position",
          phase: "confirmed",
          ack_result: 0,
          detail: "Accepted by vehicle",
          issued_ms: clockMs - 1000,
        },
      });
      await pSecond;
      flushSync();
      expect(controller.latestCommand?.id).toBe(cmdSecond);
      expect(controller.latestCommand?.phase).toBe("confirmed");

      resolveFirst({
        ok: true,
        result: {
          command_id: cmdFirst,
          sysid: 1,
          cmd_id: 176,
          action: "mode-teleop",
          phase: "pending",
          ack_result: -1,
          detail: "Dispatched",
          issued_ms: baseMs + 5000,
        },
      });
      await pFirst;
      skgStore.ingestRawFrame(
        buildCommandEntityFrame({
          id: cmdFirst,
          revision: rev++,
          sysid: 1,
          cmdId: 176,
          action: "mode-teleop",
          phase: "confirmed",
          ackResult: 0,
          detail: "Accepted by vehicle",
          issuedMs: baseMs + 5000,
          updatedMs: baseMs + 5005,
        }),
      );
      flushSync();
      expect(controller.latestCommand?.id).toBe(cmdSecond);
      expect(controller.latestCommand?.phase).toBe("confirmed");
      expect(badge.dataset.phase).toBe("confirmed");
    } finally {
      unmount(panel);
      host.remove();
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
    }
  });

  // spec: cop-ui / Attitude-gated ControlPanel frame selection, single host+browser Bench Gate 4 qualification, and operator runbook
  it("disables Body NED and reverts to Local NED while attitude is unmeasured, then enables Body NED once WS #1 measures attitude", async () => {
    const baseMs = Date.parse("2026-12-15T11:20:00.000Z");
    let nowMs = baseMs;
    const telemetryRig = new MockWebSocketRig();
    const skgRig = new MockWebSocketRig();
    const telemetryStore = createTelemetryStore({
      url: "ws://127.0.0.1:8081/ws",
      now: () => nowMs,
      createSocket: (url) => telemetryRig.createSocket(url),
    });
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8082/ws",
      now: () => nowMs,
      createSocket: (url) => skgRig.createSocket(url),
    });
    const sentTeleop: ControlTeleopRequest[] = [];
    const client: ControlClient = {
      async submitCommand(req) {
        return {
          ok: true,
          result: {
            command_id: "cmd-noop",
            sysid: req.sysid,
            cmd_id: 17,
            action: req.action,
            phase: "pending",
            ack_result: -1,
            detail: "Dispatched",
            issued_ms: nowMs,
          },
        };
      },
      async submitTeleop(req) {
        sentTeleop.push(req);
        return {
          ok: true,
          result: {
            sysid: req.sysid,
            lease_active: !req.stop,
            expires_ms: nowMs + 240,
          },
        };
      },
    };
    const controller = createActuationController({
      telemetryStore,
      skgStore,
      client,
      now: () => nowMs,
    });
    const host = document.createElement("div");
    document.body.appendChild(host);

    const tsIso = new Date(baseMs).toISOString();
    telemetryStore.connect();
    skgStore.connect();
    telemetryRig.latest.serverOpen();
    skgRig.latest.serverOpen();

    // Pre-EKF pose-less vehicle #1: zero-norm quaternion & unmeasured attitude assertion.
    const preEkfPayload = buildVehicleStoredPayload(
      1,
      {
        "uxs.domain.kind": "quadcopter",
        "uxs.authority.state": "companion-teleop",
        "uxs.mode.companion": "teleop-velocity",
        "uxs.link.tier": "direct-bench",
        "uxs.health.armed": true,
      },
      {
        org: "boxbotix",
        platform: "bbops",
        observedAt: tsIso,
        updatedAt: tsIso,
      },
    );
    const preEkfId = preEkfPayload.id;
    preEkfPayload.triples = preEkfPayload.triples.map((tr) =>
      tr.predicate === "uxs.attitude.quaternion"
        ? makeTriple(preEkfId, tr.predicate, [0, 0, 0, 0], {
            timestamp: tsIso,
            confidence: 0,
            context: "unmeasured",
          })
        : tr,
    );

    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: preEkfId,
        revision: 1,
        payload: preEkfPayload,
      }),
    );
    skgStore.ingestRawFrame(
      JSON.stringify({ type: "synced", bucket: "ENTITY_STATES", revision: 1 }),
    );
    flushSync();

    const vehicle = skgStore.getVehicle(preEkfId);
    expect(vehicle).not.toBeNull();
    expect(vehicle?.hasAttitude).toBe(false);

    const safetyPre = resolveLiveActuationSafety(
      vehicle!,
      telemetryStore,
      skgStore,
      undefined,
      nowMs,
    );
    expect(safetyPre.hasAttitude).toBe(false);

    const panel = mount(ControlPanel, {
      target: host,
      props: {
        vehicle: vehicle!,
        telemetryStore,
        skgStore,
        controller,
        now: () => nowMs,
      },
    });
    flushSync();

    try {
      const selectEl = host.querySelector(
        '[data-testid="teleop-frame-select"]',
      ) as HTMLSelectElement | null;
      const bodyOption = selectEl?.querySelector(
        'option[value="body-ned"]',
      ) as HTMLOptionElement | null;
      expect(selectEl).not.toBeNull();
      expect(bodyOption).not.toBeNull();
      expect(selectEl?.value).toBe("local-ned");
      expect(bodyOption?.disabled).toBe(true);
      expect(controller.hasAttitude).toBe(false);

      // Programmatic setFrame("body-ned") is refused while attitude is unmeasured.
      controller.setFrame("body-ned");
      flushSync();
      expect(controller.frame).toBe("local-ned");

      // Engaging teleop sends local-ned (never body-ned).
      const engaged = await controller.engageTeleop(vehicle!);
      expect(engaged).toBe(true);
      expect(sentTeleop.at(-1)?.frame).toBe("local-ned");
      await controller.disengageTeleop({ sendZero: true });

      // Live WS #1 #31 ATTITUDE_QUATERNION flips hasAttitude to true and enables Body NED.
      nowMs += 50;
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.1",
          payload: {
            sysid: 1,
            domain: "quadcopter",
            seq: 2,
            msg_id: 31,
            quat_wxyz: [1, 0, 0, 0],
            has_attitude: true,
            body_rates: [0, 0, 0],
            ned_xyz: [0, 0, 0],
            has_local_pos: false,
            ned_vel: [0, 0, 0],
            lat_lon_alt: [0, 0, 0],
            has_global_pos: false,
            hdg_deg: 0,
            has_heading: true,
            timestamp: nowMs,
          },
        }),
      );
      flushSync();

      expect(controller.hasAttitude).toBe(true);
      expect(bodyOption?.disabled).toBe(false);
      controller.setFrame("body-ned");
      flushSync();
      expect(controller.frame).toBe("body-ned");

      // If WS #1 subsequently reports unmeasured attitude, frame auto-reverts to local-ned.
      nowMs += 50;
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.1",
          payload: {
            sysid: 1,
            domain: "quadcopter",
            seq: 3,
            msg_id: 32,
            quat_wxyz: [0, 0, 0, 0],
            has_attitude: false,
            body_rates: [0, 0, 0],
            ned_xyz: [0, 0, 0],
            has_local_pos: false,
            ned_vel: [0, 0, 0],
            lat_lon_alt: [0, 0, 0],
            has_global_pos: false,
            hdg_deg: 0,
            has_heading: false,
            timestamp: nowMs,
          },
        }),
      );
      flushSync();

      expect(controller.hasAttitude).toBe(false);
      expect(controller.frame).toBe("local-ned");
      expect(bodyOption?.disabled).toBe(true);
    } finally {
      unmount(panel);
      host.remove();
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
    }
  });

  // spec: cop-ui / Attitude-gated ControlPanel frame selection, single host+browser Bench Gate 4 qualification, and operator runbook
  it("clears active keyboard and pointer movement on automatic body-ned to local-ned fallback across both WS #1 and reconcileVehicle paths and requires fresh input for nonzero motion", async () => {
    vi.useFakeTimers();
    try {
      const baseMs = Date.parse("2026-12-16T10:30:00.000Z");
      let nowMs = baseMs;
      let perfMs = 1_000;
      const telemetryRig = new MockWebSocketRig();
      const skgRig = new MockWebSocketRig();
      const telemetryStore = createTelemetryStore({
        url: "ws://127.0.0.1:8081/ws",
        createSocket: (url) => telemetryRig.createSocket(url),
        now: () => nowMs,
      });
      const skgStore = createSkgStore({
        url: "ws://127.0.0.1:8082/ws",
        createSocket: (url) => skgRig.createSocket(url),
        now: () => nowMs,
      });

      const sentTeleop: ControlTeleopRequest[] = [];
      const client: ControlClient = {
        async submitCommand(req) {
          return {
            ok: true,
            result: {
              command_id: `boxbotix.bbops.robotics.uxs.command.s${req.sysid}-1`,
              sysid: req.sysid,
              action: req.action,
              cmd_id: 17,
              phase: "pending",
              ack_result: -1,
              detail: "Dispatched",
              issued_ms: nowMs,
            },
          };
        },
        async submitTeleop(req) {
          sentTeleop.push(req);
          return {
            ok: true,
            result: {
              sysid: req.sysid,
              lease_active: !req.stop,
              expires_ms: nowMs + 240,
            },
          };
        },
      };
      const controller = createActuationController({
        telemetryStore,
        skgStore,
        client,
        now: () => nowMs,
        perfNow: () => perfMs,
        teleopIntervalMs: 50,
      });

      telemetryStore.connect();
      skgStore.connect();
      telemetryRig.latest.serverOpen();
      skgRig.latest.serverOpen();

      const putVehicle = (
        rev: number,
        tsMs: number,
        measuredAttitude: boolean,
      ) => {
        const tsIso = new Date(tsMs).toISOString();
        const payload = buildVehicleStoredPayload(
          1,
          {
            "uxs.domain.kind": "quadcopter",
            "uxs.authority.state": "companion-teleop",
            "uxs.mode.companion": "teleop-velocity",
            "uxs.link.tier": "direct-bench",
            "uxs.health.armed": true,
            "uxs.kinematics.headingdeg": measuredAttitude ? 90 : 0,
          },
          {
            org: "boxbotix",
            platform: "bbops",
            observedAt: tsIso,
            updatedAt: tsIso,
          },
        );
        payload.triples = payload.triples.map((tr) =>
          tr.predicate === "uxs.attitude.quaternion"
            ? makeTriple(
                payload.id,
                tr.predicate,
                measuredAttitude
                  ? [Math.SQRT1_2, 0, 0, Math.SQRT1_2]
                  : [0, 0, 0, 0],
                {
                  source: "mavlink_0xb1",
                  timestamp: tsIso,
                  confidence: measuredAttitude ? 1 : 0,
                  context: measuredAttitude ? "measured" : "unmeasured",
                },
              )
            : tr,
        );
        skgStore.ingestRawFrame(
          JSON.stringify({
            type: "put",
            bucket: "ENTITY_STATES",
            key: payload.id,
            revision: rev,
            payload,
          }),
        );
        if (rev === 1) {
          skgStore.ingestRawFrame(
            JSON.stringify({
              type: "synced",
              bucket: "ENTITY_STATES",
              revision: rev,
            }),
          );
        }
        flushSync();
        return skgStore.getVehicle(payload.id)!;
      };

      const sendKinematics = (
        seq: number,
        tsMs: number,
        hasAttitude: boolean,
      ) => {
        telemetryStore.ingestRawFrame(
          JSON.stringify({
            type: "data",
            subject: "bbops.telemetry.1",
            payload: {
              sysid: 1,
              domain: "quadcopter",
              seq,
              msg_id: hasAttitude ? 31 : 32,
              quat_wxyz: hasAttitude
                ? [Math.SQRT1_2, 0, 0, Math.SQRT1_2]
                : [0, 0, 0, 0],
              has_attitude: hasAttitude,
              body_rates: [0, 0, 0],
              ned_xyz: [0, 0, 0],
              has_local_pos: true,
              ned_vel: [0, 0, 0],
              lat_lon_alt: [0, 0, 0],
              has_global_pos: false,
              hdg_deg: hasAttitude ? 90 : 0,
              has_heading: hasAttitude,
              timestamp: tsMs,
            },
          }),
        );
        flushSync();
      };

      try {
        // Path A: Held keyboard movement during WS #1 (onKinematicsAccepted) fallback.
        const v1 = putVehicle(1, nowMs, true);
        controller.reconcileVehicle(v1);
        controller.setFrame("body-ned");
        expect(controller.frame).toBe("body-ned");
        expect(await controller.engageTeleop(v1)).toBe(true);

        const keyDown = {
          key: "w",
          code: "KeyW",
          repeat: false,
          preventDefault: vi.fn(),
          stopPropagation: vi.fn(),
        };
        expect(controller.handlePadKeyDown(keyDown)).toBe(true);
        await Promise.resolve();
        expect(sentTeleop.at(-1)).toMatchObject({ frame: "body-ned", vx: 4 });

        const countBeforeWsFallback = sentTeleop.length;
        nowMs += 50;
        perfMs += 50;
        sendKinematics(10, nowMs, false);
        await Promise.resolve();

        expect(controller.frame).toBe("local-ned");
        expect(controller.axes).toEqual({ vx: 0, vy: 0, vz: 0, yawRate: 0 });
        // Immediate zero-velocity nudge sent on fallback; no nonzero local-ned nudge!
        expect(sentTeleop.length).toBeGreaterThan(countBeforeWsFallback);
        expect(sentTeleop.at(-1)).toMatchObject({
          frame: "local-ned",
          vx: 0,
          vy: 0,
          vz: 0,
          yaw_rate: 0,
        });

        // OS keyboard auto-repeat while W is still held MUST NOT resume nonzero motion,
        // and renewal timer ticks across 100ms MUST stay zero-velocity.
        controller.handlePadKeyDown({
          key: "w",
          code: "KeyW",
          repeat: true,
          preventDefault: vi.fn(),
          stopPropagation: vi.fn(),
        });
        for (let step = 0; step < 2; step += 1) {
          nowMs += 50;
          perfMs += 50;
          await vi.advanceTimersByTimeAsync(50);
        }
        const postWsFallback = sentTeleop.slice(countBeforeWsFallback);
        expect(postWsFallback.length).toBeGreaterThanOrEqual(3);
        for (const req of postWsFallback) {
          expect(req.frame).toBe("local-ned");
          expect(req.vx).toBe(0);
          expect(req.vy).toBe(0);
          expect(req.vz).toBe(0);
          expect(req.yaw_rate).toBe(0);
        }

        // Fresh keypress (repeat: false) resumes nonzero local-ned motion.
        expect(controller.handlePadKeyDown(keyDown)).toBe(true);
        await Promise.resolve();
        expect(sentTeleop.at(-1)).toMatchObject({ frame: "local-ned", vx: 4 });
        controller.handlePadKeyUp({
          key: "w",
          code: "KeyW",
          preventDefault: vi.fn(),
          stopPropagation: vi.fn(),
        });
        await Promise.resolve();

        // Path B: Held pointer drag during WS #2 (reconcileVehicle) fallback.
        nowMs += 50;
        perfMs += 50;
        sendKinematics(11, nowMs, true);
        controller.setFrame("body-ned");
        expect(controller.frame).toBe("body-ned");

        controller.setPadVector(0, 1, true);
        expect(controller.pointerDragging).toBe(true);
        nowMs += 50;
        perfMs += 50;
        await vi.advanceTimersByTimeAsync(50);
        expect(sentTeleop.at(-1)).toMatchObject({ frame: "body-ned", vx: 4 });

        const countBeforeSkgFallback = sentTeleop.length;
        nowMs += 50;
        perfMs += 50;
        const v2 = putVehicle(2, nowMs, false);
        controller.reconcileVehicle(v2);
        await Promise.resolve();

        expect(controller.frame).toBe("local-ned");
        expect(controller.pointerDragging).toBe(false);
        expect(controller.axes).toEqual({ vx: 0, vy: 0, vz: 0, yawRate: 0 });

        // Continued pre-fallback pointer drag moves (without releasing first) MUST stay ignored.
        controller.setPadVector(0, 0.9, true);
        expect(controller.axes).toEqual({ vx: 0, vy: 0, vz: 0, yawRate: 0 });
        for (let step = 0; step < 2; step += 1) {
          nowMs += 50;
          perfMs += 50;
          await vi.advanceTimersByTimeAsync(50);
        }
        const postSkgFallback = sentTeleop.slice(countBeforeSkgFallback);
        expect(postSkgFallback.length).toBeGreaterThanOrEqual(3);
        for (const req of postSkgFallback) {
          expect(req.frame).toBe("local-ned");
          expect(req.vx).toBe(0);
          expect(req.vy).toBe(0);
          expect(req.vz).toBe(0);
          expect(req.yaw_rate).toBe(0);
        }

        // Releasing pointer and starting a fresh drag resumes nonzero local-ned motion.
        controller.releasePadPointer();
        controller.setPadVector(0, 0.5, true);
        nowMs += 50;
        perfMs += 50;
        await vi.advanceTimersByTimeAsync(50);
        expect(sentTeleop.at(-1)).toMatchObject({ frame: "local-ned", vx: 2 });

        await controller.disengageTeleop({ sendZero: true });
      } finally {
        controller.dispose();
        telemetryStore.disconnect();
        skgStore.disconnect();
      }
    } finally {
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Attitude-gated ControlPanel frame selection, single host+browser Bench Gate 4 qualification, and operator runbook
  it("uses the shared cross-stream pose resolver in onKinematicsAccepted and reconcileVehicle across both stream arrival orders", () => {
    const baseMs = Date.parse("2026-12-16T10:35:00.000Z");
    let nowMs = baseMs;
    const telemetryRig = new MockWebSocketRig();
    const skgRig = new MockWebSocketRig();
    const telemetryStore = createTelemetryStore({
      url: "ws://127.0.0.1:8081/ws",
      createSocket: (url) => telemetryRig.createSocket(url),
      now: () => nowMs,
    });
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8082/ws",
      createSocket: (url) => skgRig.createSocket(url),
      now: () => nowMs,
    });
    const client: ControlClient = {
      async submitCommand() {
        return {
          ok: true,
          result: {
            command_id: "boxbotix.bbops.robotics.uxs.command.s1-1",
            sysid: 1,
            action: "hold-position",
            cmd_id: 17,
            phase: "pending",
            ack_result: -1,
            detail: "Dispatched",
            issued_ms: nowMs,
          },
        };
      },
      async submitTeleop(req) {
        return {
          ok: true,
          result: {
            sysid: req.sysid,
            lease_active: !req.stop,
            expires_ms: nowMs + 240,
          },
        };
      },
    };
    const controller = createActuationController({
      telemetryStore,
      skgStore,
      client,
      now: () => nowMs,
    });

    telemetryStore.connect();
    skgStore.connect();
    telemetryRig.latest.serverOpen();
    skgRig.latest.serverOpen();

    const putVehicle = (
      rev: number,
      tsMs: number,
      measuredAttitude: boolean,
    ) => {
      const tsIso = new Date(tsMs).toISOString();
      const payload = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "direct-bench",
          "uxs.health.armed": true,
          "uxs.kinematics.headingdeg": measuredAttitude ? 90 : 0,
        },
        {
          org: "boxbotix",
          platform: "bbops",
          observedAt: tsIso,
          updatedAt: tsIso,
        },
      );
      payload.triples = payload.triples.map((tr) =>
        tr.predicate === "uxs.attitude.quaternion"
          ? makeTriple(
              payload.id,
              tr.predicate,
              measuredAttitude
                ? [Math.SQRT1_2, 0, 0, Math.SQRT1_2]
                : [0, 0, 0, 0],
              {
                source: "mavlink_0xb1",
                timestamp: tsIso,
                confidence: measuredAttitude ? 1 : 0,
                context: measuredAttitude ? "measured" : "unmeasured",
              },
            )
          : tr,
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: payload.id,
          revision: rev,
          payload,
        }),
      );
      if (rev === 1) {
        skgStore.ingestRawFrame(
          JSON.stringify({
            type: "synced",
            bucket: "ENTITY_STATES",
            revision: rev,
          }),
        );
      }
      flushSync();
      return skgStore.getVehicle(payload.id)!;
    };

    const sendKin = (seq: number, tsMs: number, hasAttitude: boolean) => {
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.1",
          payload: {
            sysid: 1,
            domain: "quadcopter",
            seq,
            msg_id: hasAttitude ? 31 : 32,
            quat_wxyz: hasAttitude
              ? [Math.SQRT1_2, 0, 0, Math.SQRT1_2]
              : [0, 0, 0, 0],
            has_attitude: hasAttitude,
            body_rates: [0, 0, 0],
            ned_xyz: [0, 0, 0],
            has_local_pos: true,
            ned_vel: [0, 0, 0],
            lat_lon_alt: [0, 0, 0],
            has_global_pos: false,
            hdg_deg: hasAttitude ? 90 : 0,
            has_heading: hasAttitude,
            timestamp: tsMs,
          },
        }),
      );
      flushSync();
    };

    try {
      // Order 1: Fresher measured WS #2 pose arrives first; an older unmeasured WS #1 frame (-50ms)
      // MUST NOT override the shared pose resolver or revert Body NED.
      const vMeasured = putVehicle(1, baseMs, true);
      controller.reconcileVehicle(vMeasured);
      controller.setFrame("body-ned");
      expect(controller.hasAttitude).toBe(true);
      expect(controller.frame).toBe("body-ned");

      sendKin(1, baseMs - 50, false);
      const safetyAfterOlderWs1 = resolveLiveActuationSafety(
        vMeasured,
        telemetryStore,
        skgStore,
        undefined,
        nowMs,
      );
      expect(safetyAfterOlderWs1.hasAttitude).toBe(true);
      expect(controller.hasAttitude).toBe(true);
      expect(controller.frame).toBe("body-ned");

      // Order 2: Newer unmeasured WS #1 frame (+50ms) supersedes WS #2 and reverts Body NED.
      nowMs = baseMs + 50;
      sendKin(2, baseMs + 50, false);
      expect(controller.hasAttitude).toBe(false);
      expect(controller.frame).toBe("local-ned");

      // Order 3: Newer measured WS #1 frame (+100ms) enables Body NED, and an older unmeasured WS #2
      // update (+75ms) MUST NOT revert Body NED, whereas a newer unmeasured WS #2 update (+150ms) DOES.
      nowMs = baseMs + 100;
      sendKin(3, baseMs + 100, true);
      expect(controller.hasAttitude).toBe(true);
      controller.setFrame("body-ned");
      expect(controller.frame).toBe("body-ned");

      const vOlderUnmeasured = putVehicle(2, baseMs + 75, false);
      const safetyAfterOlderSkg = controller.reconcileVehicle(vOlderUnmeasured);
      expect(safetyAfterOlderSkg?.hasAttitude).toBe(true);
      expect(controller.hasAttitude).toBe(true);
      expect(controller.frame).toBe("body-ned");

      nowMs = baseMs + 150;
      const vNewerUnmeasured = putVehicle(3, baseMs + 150, false);
      const safetyAfterNewerSkg = controller.reconcileVehicle(vNewerUnmeasured);
      expect(safetyAfterNewerSkg?.hasAttitude).toBe(false);
      expect(controller.hasAttitude).toBe(false);
      expect(controller.frame).toBe("local-ned");
    } finally {
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
    }
  });

  // spec: cop-ui / Attitude-gated ControlPanel frame selection, single host+browser Bench Gate 4 qualification, and operator runbook
  it("matches resolveLiveActuationSafety on millisecond-tied timestamps across both disagreement directions and freshness contexts", () => {
    vi.useFakeTimers();
    const baseMs = Date.parse("2026-12-16T10:40:00.000Z");
    let nowMs = baseMs;
    vi.setSystemTime(baseMs);
    const telemetryRig = new MockWebSocketRig();
    const skgRig = new MockWebSocketRig();
    const telemetryStore = createTelemetryStore({
      url: "ws://127.0.0.1:8081/ws",
      createSocket: (url) => telemetryRig.createSocket(url),
      now: () => nowMs,
    });
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8082/ws",
      createSocket: (url) => skgRig.createSocket(url),
      now: () => nowMs,
    });
    const client: ControlClient = {
      async submitCommand() {
        return {
          ok: true,
          result: {
            command_id: "boxbotix.bbops.robotics.uxs.command.s1-tie",
            sysid: 1,
            action: "hold-position",
            cmd_id: 17,
            phase: "pending",
            ack_result: -1,
            detail: "Dispatched",
            issued_ms: nowMs,
          },
        };
      },
      async submitTeleop(req) {
        return {
          ok: true,
          result: {
            sysid: req.sysid,
            lease_active: !req.stop,
            expires_ms: nowMs + 240,
          },
        };
      },
    };
    const controller = createActuationController({
      telemetryStore,
      skgStore,
      client,
      now: () => nowMs,
    });

    telemetryStore.connect();
    skgStore.connect();
    telemetryRig.latest.serverOpen();
    skgRig.latest.serverOpen();

    const putVehicle = (
      rev: number,
      tsMs: number,
      measuredAttitude: boolean,
    ) => {
      const tsIso = new Date(tsMs).toISOString();
      const payload = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "direct-bench",
          "uxs.health.armed": true,
          "uxs.kinematics.headingdeg": measuredAttitude ? 90 : 0,
        },
        {
          org: "boxbotix",
          platform: "bbops",
          observedAt: tsIso,
          updatedAt: tsIso,
        },
      );
      payload.triples = payload.triples.map((tr) =>
        tr.predicate === "uxs.attitude.quaternion"
          ? makeTriple(
              payload.id,
              tr.predicate,
              measuredAttitude
                ? [Math.SQRT1_2, 0, 0, Math.SQRT1_2]
                : [0, 0, 0, 0],
              {
                source: "mavlink_0xb1",
                timestamp: tsIso,
                confidence: measuredAttitude ? 1 : 0,
                context: measuredAttitude ? "measured" : "unmeasured",
              },
            )
          : tr,
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: payload.id,
          revision: rev,
          payload,
        }),
      );
      if (rev === 1) {
        skgStore.ingestRawFrame(
          JSON.stringify({
            type: "synced",
            bucket: "ENTITY_STATES",
            revision: rev,
          }),
        );
      }
      flushSync();
      return skgStore.getVehicle(payload.id)!;
    };

    const sendKin = (seq: number, tsMs: number, hasAttitude: boolean) => {
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.1",
          payload: {
            sysid: 1,
            domain: "quadcopter",
            seq,
            msg_id: hasAttitude ? 31 : 32,
            quat_wxyz: hasAttitude
              ? [Math.SQRT1_2, 0, 0, Math.SQRT1_2]
              : [0, 0, 0, 0],
            has_attitude: hasAttitude,
            body_rates: [0, 0, 0],
            ned_xyz: [0, 0, 0],
            has_local_pos: true,
            ned_vel: [0, 0, 0],
            lat_lon_alt: [0, 0, 0],
            has_global_pos: false,
            hdg_deg: hasAttitude ? 90 : 0,
            has_heading: hasAttitude,
            timestamp: tsMs,
          },
        }),
      );
      flushSync();
    };

    try {
      // Direction 1 (tied timestamp T1): SKG unmeasured vs connected fresh WS #1 measured.
      // Independent oracle: both streams connected & fresh -> WS #1 wins tie (hasAttitude = true).
      const vTie1Unmeasured = putVehicle(1, baseMs, false);
      sendKin(1, baseMs, true);
      const safetyTie1Initial = controller.reconcileVehicle(vTie1Unmeasured);
      expect(safetyTie1Initial?.hasAttitude).toBe(true);
      controller.setFrame("body-ned");
      expect(controller.hasAttitude).toBe(true);
      expect(controller.frame).toBe("body-ned");

      // Second measured WS #1 frame at the exact same millisecond timestamp triggers onKinematicsAccepted:
      // MUST keep Body NED selected and match panel live safety.
      sendKin(2, baseMs, true);
      const panelSafetyTie1 = resolveLiveActuationSafety(
        vTie1Unmeasured,
        telemetryStore,
        skgStore,
        undefined,
        nowMs,
      );
      expect(panelSafetyTie1.hasAttitude).toBe(true);
      expect(controller.hasAttitude).toBe(true);
      expect(controller.frame).toBe("body-ned");
      expect(controller.reconcileVehicle(vTie1Unmeasured)?.hasAttitude).toBe(
        true,
      );
      expect(controller.frame).toBe("body-ned");

      // Direction 2 (tied timestamp T2): SKG measured vs connected fresh WS #1 unmeasured.
      // Independent oracle: both streams connected & fresh -> WS #1 wins tie (hasAttitude = false).
      nowMs = baseMs + 50;
      vi.setSystemTime(nowMs);
      const vTie2Measured = putVehicle(2, nowMs, true);
      controller.reconcileVehicle(vTie2Measured);
      controller.setFrame("body-ned");
      expect(controller.hasAttitude).toBe(true);
      expect(controller.frame).toBe("body-ned");

      // Unmeasured WS #1 frame at the exact same millisecond timestamp triggers onKinematicsAccepted:
      // MUST revert Body NED to Local NED immediately, matching panel live safety.
      sendKin(3, nowMs, false);
      const panelSafetyTie2 = resolveLiveActuationSafety(
        vTie2Measured,
        telemetryStore,
        skgStore,
        undefined,
        nowMs,
      );
      expect(panelSafetyTie2.hasAttitude).toBe(false);
      expect(controller.hasAttitude).toBe(false);
      expect(controller.frame).toBe("local-ned");
      expect(controller.reconcileVehicle(vTie2Measured)?.hasAttitude).toBe(
        false,
      );
      expect(controller.frame).toBe("local-ned");

      // Direction 3 (tied timestamp T3 with freshnessContext making WS #1 ineligible):
      // Independent oracle: !ws1Fresh && skgFresh -> SKG wins tie (hasAttitude = true),
      // and onKinematicsAccepted + setFrame + reconcileVehicle + panel safety all agree.
      nowMs = baseMs + 100;
      vi.setSystemTime(nowMs);
      const vTie3Measured = putVehicle(3, nowMs, true);
      const ws1DisconnectedCtx = {
        telemetryStatus: "disconnected" as const,
        skgStatus: "connected" as const,
        nowMs,
      };
      const safetyTie3 = controller.reconcileVehicle(
        vTie3Measured,
        ws1DisconnectedCtx,
      );
      expect(safetyTie3?.hasAttitude).toBe(true);
      controller.setFrame("body-ned");
      expect(controller.frame).toBe("body-ned");

      sendKin(4, nowMs, false);
      const panelSafetyTie3 = resolveLiveActuationSafety(
        vTie3Measured,
        telemetryStore,
        skgStore,
        ws1DisconnectedCtx,
        nowMs,
      );
      expect(panelSafetyTie3.hasAttitude).toBe(true);
      expect(controller.hasAttitude).toBe(true);
      expect(controller.frame).toBe("body-ned");

      // Direction 4 (custom controller clock diverges from system Date.now()):
      // Proves onKinematicsAccepted supplies now() rather than falling back to Date.now().
      nowMs = baseMs + 150;
      vi.setSystemTime(baseMs - 600_000);
      const vTie4Measured = putVehicle(4, nowMs, true);
      controller.reconcileVehicle(vTie4Measured);
      controller.setFrame("body-ned");
      expect(controller.frame).toBe("body-ned");

      sendKin(5, nowMs, false);
      const panelSafetyTie4 = resolveLiveActuationSafety(
        vTie4Measured,
        telemetryStore,
        skgStore,
        undefined,
        nowMs,
      );
      expect(panelSafetyTie4.hasAttitude).toBe(false);
      expect(controller.hasAttitude).toBe(false);
      expect(controller.frame).toBe("local-ned");
    } finally {
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Attitude-gated ControlPanel frame selection, single host+browser Bench Gate 4 qualification, and operator runbook
  it("uses the explicit current clock over cached freshnessContext.nowMs on first Engage across the WS #1 freshness boundary in both directions", async () => {
    vi.useFakeTimers();
    const baseMs = Date.parse("2026-12-16T11:45:00.000Z");
    let nowMs = baseMs;
    vi.setSystemTime(baseMs);
    const telemetryRig = new MockWebSocketRig();
    const skgRig = new MockWebSocketRig();
    const telemetryStore = createTelemetryStore({
      url: "ws://127.0.0.1:8081/ws",
      createSocket: (url) => telemetryRig.createSocket(url),
      now: () => nowMs,
    });
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8082/ws",
      createSocket: (url) => skgRig.createSocket(url),
      now: () => nowMs,
    });
    const sentTeleops: ControlTeleopRequest[] = [];
    const client: ControlClient = {
      async submitCommand() {
        return {
          ok: true,
          result: {
            command_id:
              "boxbotix.bbops.robotics.uxs.command.s1-engage-boundary",
            sysid: 1,
            action: "hold-position",
            cmd_id: 17,
            phase: "pending",
            ack_result: -1,
            detail: "Dispatched",
            issued_ms: nowMs,
          },
        };
      },
      async submitTeleop(req) {
        sentTeleops.push({ ...req });
        return {
          ok: true,
          result: {
            sysid: req.sysid,
            lease_active: !req.stop,
            expires_ms: nowMs + 240,
          },
        };
      },
    };
    const controller = createActuationController({
      telemetryStore,
      skgStore,
      client,
      now: () => nowMs,
    });

    telemetryStore.connect();
    skgStore.connect();
    telemetryRig.latest.serverOpen();
    skgRig.latest.serverOpen();

    const putVehicle = (
      rev: number,
      tsMs: number,
      measuredAttitude: boolean,
    ) => {
      const tsIso = new Date(tsMs).toISOString();
      const payload = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "direct-bench",
          "uxs.health.armed": true,
          "uxs.kinematics.headingdeg": measuredAttitude ? 90 : 0,
        },
        {
          org: "boxbotix",
          platform: "bbops",
          observedAt: tsIso,
          updatedAt: tsIso,
        },
      );
      payload.triples = payload.triples.map((tr) =>
        tr.predicate === "uxs.attitude.quaternion"
          ? makeTriple(
              payload.id,
              tr.predicate,
              measuredAttitude
                ? [Math.SQRT1_2, 0, 0, Math.SQRT1_2]
                : [0, 0, 0, 0],
              {
                source: "mavlink_0xb1",
                timestamp: tsIso,
                confidence: measuredAttitude ? 1 : 0,
                context: measuredAttitude ? "measured" : "unmeasured",
              },
            )
          : tr,
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: payload.id,
          revision: rev,
          payload,
        }),
      );
      if (rev === 1) {
        skgStore.ingestRawFrame(
          JSON.stringify({
            type: "synced",
            bucket: "ENTITY_STATES",
            revision: rev,
          }),
        );
      }
      flushSync();
      return skgStore.getVehicle(payload.id)!;
    };

    const sendKin = (seq: number, tsMs: number, hasAttitude: boolean) => {
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.1",
          payload: {
            sysid: 1,
            domain: "quadcopter",
            seq,
            msg_id: hasAttitude ? 31 : 32,
            quat_wxyz: hasAttitude
              ? [Math.SQRT1_2, 0, 0, Math.SQRT1_2]
              : [0, 0, 0, 0],
            has_attitude: hasAttitude,
            body_rates: [0, 0, 0],
            ned_xyz: [0, 0, 0],
            has_local_pos: true,
            ned_vel: [0, 0, 0],
            lat_lon_alt: [0, 0, 0],
            has_global_pos: false,
            hdg_deg: hasAttitude ? 90 : 0,
            has_heading: hasAttitude,
            timestamp: tsMs,
          },
        }),
      );
      flushSync();
    };

    try {
      // Direction 1: Both streams tied at T1; WS #1 is measured and SKG is unmeasured.
      // Operator selects Body NED while WS #1 is fresh (T1 + 950 ms). By T1 + 1,050 ms,
      // WS #1 has aged past its 1,000 ms freshness limit while SKG remains fresh and
      // WorkspaceShell's 1 Hz freshnessContext.nowMs is still T1 + 950 ms.
      // Independent oracle: first Engage MUST resolve hasAttitude=false and submit local-ned.
      const t1 = baseMs;
      const v1Unmeasured = putVehicle(1, t1, false);
      sendKin(1, t1, true);

      nowMs = t1 + 950;
      vi.setSystemTime(nowMs);
      const workspaceCtx1 = {
        telemetryStatus: "connected" as const,
        skgStatus: "connected" as const,
        skgSynced: true,
        nowMs: t1 + 950,
      };
      const safetyBeforeExpiry1 = controller.reconcileVehicle(
        v1Unmeasured,
        workspaceCtx1,
      );
      expect(safetyBeforeExpiry1?.hasAttitude).toBe(true);
      controller.setFrame("body-ned");
      expect(controller.hasAttitude).toBe(true);
      expect(controller.frame).toBe("body-ned");

      nowMs = t1 + 1050;
      vi.setSystemTime(nowMs);
      const engaged1 = await controller.engageTeleop(
        v1Unmeasured,
        workspaceCtx1,
      );
      expect(engaged1).toBe(true);
      const firstEngage1 = sentTeleops.find((req) => req.engage === true);
      expect(firstEngage1).toBeDefined();
      expect(firstEngage1?.frame).toBe("local-ned");
      expect(controller.hasAttitude).toBe(false);
      expect(controller.frame).toBe("local-ned");
      expect(
        resolveLiveActuationSafety(
          v1Unmeasured,
          telemetryStore,
          skgStore,
          workspaceCtx1,
          nowMs,
        ).hasAttitude,
      ).toBe(false);
      await controller.disengageTeleop({ sendZero: true });
      sentTeleops.length = 0;

      // Direction 2: Both streams tied at T2; WS #1 is unmeasured and SKG is measured.
      // At T2 + 950 ms WS #1 is still fresh (hasAttitude=false). At T2 + 1,050 ms WS #1
      // ages out while SKG stays fresh, operator selects Body NED, and Engage runs while
      // WorkspaceShell's cached freshnessContext.nowMs is still T2 + 950 ms.
      // Independent oracle: first Engage MUST preserve hasAttitude=true and submit body-ned.
      const t2 = baseMs + 5000;
      nowMs = t2;
      vi.setSystemTime(nowMs);
      const v2Measured = putVehicle(2, t2, true);
      sendKin(2, t2, false);

      nowMs = t2 + 950;
      vi.setSystemTime(nowMs);
      const workspaceCtx2 = {
        telemetryStatus: "connected" as const,
        skgStatus: "connected" as const,
        skgSynced: true,
        nowMs: t2 + 950,
      };
      const safetyBeforeExpiry2 = controller.reconcileVehicle(
        v2Measured,
        workspaceCtx2,
      );
      expect(safetyBeforeExpiry2?.hasAttitude).toBe(false);
      expect(controller.frame).toBe("local-ned");

      nowMs = t2 + 1050;
      vi.setSystemTime(nowMs);
      controller.setFrame("body-ned");
      expect(controller.hasAttitude).toBe(true);
      expect(controller.frame).toBe("body-ned");

      const engaged2 = await controller.engageTeleop(v2Measured, workspaceCtx2);
      expect(engaged2).toBe(true);
      const firstEngage2 = sentTeleops.find((req) => req.engage === true);
      expect(firstEngage2).toBeDefined();
      expect(firstEngage2?.frame).toBe("body-ned");
      expect(controller.hasAttitude).toBe(true);
      expect(controller.frame).toBe("body-ned");
      expect(
        resolveLiveActuationSafety(
          v2Measured,
          telemetryStore,
          skgStore,
          workspaceCtx2,
          nowMs,
        ).hasAttitude,
      ).toBe(true);
      await controller.disengageTeleop({ sendZero: true });
    } finally {
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / ControlPanel signed warmup countdown, clock-sync gating, and live signed browser E2E qualification
  it("opens before vehicle admission, gates signed motion until GET /control/status warmup clears, and keeps Hold Position and Disarm immediately clickable", async () => {
    vi.useFakeTimers();
    let nowMs = Date.parse("2026-12-16T18:00:00.000Z");
    vi.setSystemTime(nowMs);

    const telemetryStore = createTelemetryStore({ now: () => nowMs });
    const skgStore = createSkgStore({ now: () => nowMs });
    const statusRequests: Array<number | undefined> = [];
    const sentCommands: ControlCommandRequest[] = [];
    const sentTeleops: ControlTeleopRequest[] = [];

    let vehicleAdmittedOnHost = false;
    const pendingStatus: {
      resolve: ((res: ControlResponse<ControlStatusWireResult>) => void) | null;
    } = { resolve: null };

    const client: ControlClient = {
      async submitCommand(req) {
        sentCommands.push(req);
        return {
          ok: true,
          result: {
            command_id: `boxbotix.bbops.robotics.uxs.command.s${req.sysid}c${sentCommands.length}`,
            sysid: req.sysid,
            cmd_id: req.action === "hold-position" ? 17 : 400,
            action: req.action,
            phase: "pending",
            detail: "Awaiting COMMAND_ACK",
            issued_ms: nowMs,
          },
        };
      },
      async submitTeleop(req) {
        sentTeleops.push(req);
        return {
          ok: true,
          result: {
            sysid: req.sysid,
            lease_active: !req.stop,
            expires_ms: nowMs + 240,
          },
        };
      },
      getStatus(sysid) {
        statusRequests.push(sysid);
        if (!vehicleAdmittedOnHost) {
          return Promise.resolve({
            ok: true,
            result: {
              signing_active: true,
              holdoff_ms: 5000,
              server_now_ms: nowMs,
              vehicles: [],
            },
          });
        }
        return new Promise((resolve) => {
          pendingStatus.resolve = resolve;
        });
      },
    };

    const controller = createActuationController({
      telemetryStore,
      skgStore,
      client,
      now: () => nowMs,
    });
    const host = document.createElement("div");
    document.body.appendChild(host);
    let panel: ReturnType<typeof mount> | null = null;

    try {
      // Browser opened before any vehicle connects: initial GET /control/status resolves signing_active=true.
      await Promise.resolve();
      await Promise.resolve();
      expect(statusRequests).toEqual([undefined]);
      expect(controller.signingActive).toBe(true);

      // Now vehicle #1 is admitted on host and arrives in ControlPanel.
      vehicleAdmittedOnHost = true;
      const v1: VehicleEntityState = {
        id: "boxbotix.bbops.robotics.uxs.vehicle.1",
        kind: "uxs-vehicle",
        org: "boxbotix",
        platform: "bbops",
        sysid: 1,
        title: "UXS-1",
        domain: "rover",
        authority: "companion-teleop",
        companionMode: "teleop-velocity",
        linkTier: "sitl-local",
        armed: true,
        healthFlags: {
          clock_sync_locked: true,
          teleop_deadman_clamped: false,
          crsf_link_healthy: true,
          companion_trunk_healthy: true,
        },
        sysStatus: {
          failsafes: 0,
          crcErrors: 0,
          loopDtUs: 1000,
          maxLoopDtUs: 1200,
          rttUs: 800,
          hasSysStatus: true,
        },
        attitudeQuaternion: [1, 0, 0, 0],
        attitudeRates: [0, 0, 0],
        ned: [0, 0, 0],
        velocityNed: [0, 0, 0],
        headingDeg: 0,
        location: { latitude: 37.7749, longitude: -122.4194, altitude: 10 },
        hasAttitude: true,
        hasLocalPos: true,
        hasGlobalPos: true,
        hasHeading: true,
        kvRevision: 1,
        updatedAt: new Date(nowMs).toISOString(),
        poisoned: false,
        poisonError: null,
        indexingProfile: "signal",
        source: "bbops-mavlink-ingest",
        observedAt: new Date(nowMs).toISOString(),
        stateObservedAt: new Date(nowMs).toISOString(),
        receivedAt: null,
        expiresAt: null,
        uncertaintyMeters: null,
        feedStatus: "live",
        triples: [],
      };
      const ctx: FleetFreshnessContext = {
        telemetryStatus: "connected",
        skgStatus: "connected",
        skgSynced: true,
        nowMs,
      };

      panel = mount(ControlPanel, {
        target: host,
        props: {
          vehicle: v1,
          telemetryStore,
          skgStore,
          freshnessContext: ctx,
          controller,
          now: () => nowMs,
        },
      });
      await tick();

      // Until GET /control/status?sysid=1 resolves, motion controls stay gated (status_pending),
      // while Hold Position and Disarm are immediately enabled!
      expect(statusRequests).toEqual([undefined, 1]);
      expect(controller.signingMotionGateReason).toBe("status_pending");
      const modeBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="cmd-mode-teleop"]',
      );
      const autoBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="cmd-mode-autonomous"]',
      );
      const engageBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="teleop-engage-btn"]',
      );
      const holdBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="cmd-hold-position"]',
      );
      const disarmBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="cmd-disarm"]',
      );
      expect(modeBtn?.disabled).toBe(true);
      expect(autoBtn?.disabled).toBe(true);
      expect(engageBtn?.disabled).toBe(true);
      expect(holdBtn?.disabled).toBe(false);
      expect(disarmBtn?.disabled).toBe(false);

      // Host answers GET /control/status?sysid=1 with 5000 ms remaining warmup.
      pendingStatus.resolve?.({
        ok: true,
        result: {
          signing_active: true,
          holdoff_ms: 5000,
          server_now_ms: nowMs,
          vehicles: [
            {
              sysid: 1,
              signing_active: true,
              clock_sync_locked: true,
              link_lost: false,
              holdoff_remaining_ms: 5000,
            },
          ],
        },
      });
      await Promise.resolve();
      await tick();

      expect(controller.signingMotionGateReason).toBe("warmup_holdoff");
      expect(controller.signingHoldoffRemainingMs).toBe(5000);
      expect(
        host.querySelector('[data-testid="control-signing-gate-banner"]')
          ?.textContent,
      ).toContain("5.0s");
      expect(modeBtn?.disabled).toBe(true);
      expect(engageBtn?.disabled).toBe(true);
      expect(holdBtn?.disabled).toBe(false);
      expect(disarmBtn?.disabled).toBe(false);

      // Direct start/mode/engage attempts during warmup MUST send zero requests.
      const deniedMode = await controller.sendDiscreteCommand(
        v1,
        "mode-teleop",
        {},
        ctx,
      );
      expect(deniedMode.ok).toBe(false);
      expect(await controller.engageTeleop(v1, ctx)).toBe(false);
      expect(sentCommands).toHaveLength(0);
      expect(sentTeleops).toHaveLength(0);

      // Hold Position and Disarm MUST succeed immediately during warmup!
      const holdResp = await controller.sendDiscreteCommand(
        v1,
        "hold-position",
        {},
        ctx,
      );
      expect(holdResp.ok).toBe(true);
      const disarmResp = await controller.sendDiscreteCommand(
        v1,
        "disarm",
        {},
        ctx,
      );
      expect(disarmResp.ok).toBe(true);
      expect(sentCommands.map((c) => c.action)).toEqual([
        "hold-position",
        "disarm",
      ]);

      // Advance 4900 ms -> still 100 ms left -> still gated.
      nowMs += 4900;
      vi.advanceTimersByTime(4900);
      await tick();
      expect(controller.signingMotionGateReason).toBe("warmup_holdoff");
      expect(controller.signingHoldoffRemainingMs).toBe(100);
      expect(modeBtn?.disabled).toBe(true);

      // Advance final 100 ms -> warmup clears at 5000 ms -> motion controls enable!
      nowMs += 100;
      vi.advanceTimersByTime(100);
      await tick();
      expect(controller.signingMotionGateReason).toBeNull();
      expect(controller.signingHoldoffRemainingMs).toBe(0);
      expect(
        host.querySelector('[data-testid="control-signing-gate-banner"]'),
      ).toBeNull();
      expect(engageBtn?.disabled).toBe(false);
    } finally {
      if (panel) {
        unmount(panel);
      }
      host.remove();
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / ControlPanel signed warmup countdown, clock-sync gating, and live signed browser E2E qualification
  it("disengages active signed teleop when clock_sync_locked drops and refreshes holdoff from GET /control/status on existing link_restored event", async () => {
    vi.useFakeTimers();
    let nowMs = Date.parse("2026-12-16T18:10:00.000Z");
    vi.setSystemTime(nowMs);

    const telemetryStore = createTelemetryStore({ now: () => nowMs });
    const skgStore = createSkgStore({ now: () => nowMs });
    const sentTeleops: ControlTeleopRequest[] = [];
    const statusCalls: Array<number | undefined> = [];
    let hostHoldoffRemainingMs = 0;
    let hostClockLocked = true;

    const client: ControlClient = {
      async submitCommand(req) {
        return {
          ok: true,
          result: {
            command_id: `boxbotix.bbops.robotics.uxs.command.s${req.sysid}c1`,
            sysid: req.sysid,
            cmd_id: 17,
            action: req.action,
            phase: "pending",
            detail: "Awaiting COMMAND_ACK",
            issued_ms: nowMs,
          },
        };
      },
      async submitTeleop(req) {
        sentTeleops.push(req);
        return {
          ok: true,
          result: {
            sysid: req.sysid,
            lease_active: !req.stop,
            expires_ms: nowMs + 240,
          },
        };
      },
      async getStatus(sysid) {
        statusCalls.push(sysid);
        return {
          ok: true,
          result: {
            signing_active: true,
            holdoff_ms: 5000,
            server_now_ms: nowMs,
            vehicles: [
              {
                sysid: 1,
                signing_active: true,
                clock_sync_locked: hostClockLocked,
                link_lost: false,
                holdoff_remaining_ms: hostHoldoffRemainingMs,
              },
            ],
          },
        };
      },
    };

    const controller = createActuationController({
      telemetryStore,
      skgStore,
      client,
      now: () => nowMs,
    });

    try {
      const tsIso = new Date(nowMs).toISOString();
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: "boxbotix.bbops.robotics.uxs.vehicle.1",
          revision: 1,
          payload: buildVehicleStoredPayload(
            1,
            {
              "uxs.domain.kind": "rover",
              "uxs.authority.state": "companion-teleop",
              "uxs.mode.companion": "teleop-velocity",
              "uxs.link.tier": "direct-bench",
              "uxs.health.armed": true,
              "uxs.health.flags": {
                clock_sync_locked: true,
                teleop_deadman_clamped: false,
                crsf_link_healthy: true,
                companion_trunk_healthy: true,
              },
            },
            {
              org: "boxbotix",
              platform: "bbops",
              observedAt: tsIso,
              updatedAt: tsIso,
            },
          ),
        }),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({ type: "synced", bucket: "ENTITY_STATES" }),
      );
      const v1 = skgStore.getCommandableVehicle(
        "boxbotix.bbops.robotics.uxs.vehicle.1",
      )!;
      const ctx: FleetFreshnessContext = {
        telemetryStatus: "connected",
        skgStatus: "connected",
        skgSynced: true,
        nowMs,
      };
      controller.reconcileVehicle(v1, ctx);
      await Promise.resolve();
      await Promise.resolve();

      expect(controller.signingMotionGateReason).toBeNull();
      expect(await controller.engageTeleop(v1, ctx)).toBe(true);
      expect(controller.engaged).toBe(true);

      // Clock sync drops mid-teleop via heartbeat_edge: MUST disengage sending a zero-velocity stop frame!
      hostClockLocked = false;
      nowMs += 50;
      vi.setSystemTime(nowMs);
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.1",
          payload: {
            sysid: 1,
            entity_id: v1.id,
            domain: "rover",
            seq: 2,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["health_flags_changed"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "teleop-velocity",
            link_tier: "direct-bench",
            flags: {
              clock_sync_locked: false,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: nowMs,
          },
        }),
      );
      await Promise.resolve();
      expect(controller.engaged).toBe(false);
      expect(controller.signingMotionGateReason).toBe("clock_sync_unlocked");
      expect(sentTeleops.at(-1)?.stop).toBe(true);
      expect(sentTeleops.at(-1)?.vx).toBe(0);

      // Existing link_restored event (zero extra signing fields!) triggers fresh GET /control/status?sysid=1.
      hostClockLocked = true;
      hostHoldoffRemainingMs = 5000;
      const prevCalls = statusCalls.length;
      nowMs += 50;
      vi.setSystemTime(nowMs);
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.1",
          payload: {
            sysid: 1,
            entity_id: v1.id,
            domain: "rover",
            seq: 3,
            msg_id: 0,
            kind: "link_restored",
            reasons: ["link_restored"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "teleop-velocity",
            link_tier: "direct-bench",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: nowMs,
          },
        }),
      );
      expect(statusCalls.length).toBe(prevCalls + 1);
      expect(statusCalls.at(-1)).toBe(1);
      expect(controller.signingMotionGateReason).toBe("status_pending");

      await Promise.resolve();
      await Promise.resolve();
      expect(controller.signingMotionGateReason).toBe("warmup_holdoff");
      expect(controller.signingHoldoffRemainingMs).toBe(5000);
    } finally {
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / ControlPanel signed warmup countdown, clock-sync gating, and live signed browser E2E qualification
  it("measures holdoff strictly with monotonic perfNow across Date.now jumps and keeps non-heartbeat restored links gated until confirmed heartbeat clock lock", async () => {
    vi.useFakeTimers();
    let wallNowMs = Date.parse("2026-12-16T18:20:00.000Z");
    let perfNowMs = 10_000;
    vi.setSystemTime(wallNowMs);

    const telemetryStore = createTelemetryStore({ now: () => wallNowMs });
    const skgStore = createSkgStore({ now: () => wallNowMs });
    const sentCommands: Array<{ sysid: number; action: string }> = [];
    let hostClockLocked = true;
    let hostHoldoffMs = 5000;

    const controller = createActuationController({
      telemetryStore,
      skgStore,
      now: () => wallNowMs,
      perfNow: () => perfNowMs,
      client: {
        async submitCommand(req) {
          sentCommands.push({ sysid: req.sysid, action: req.action });
          return {
            ok: true,
            result: {
              command_id: `boxbotix.bbops.robotics.uxs.command.s${req.sysid}t1`,
              sysid: req.sysid,
              cmd_id: 17,
              action: req.action,
              phase: "pending",
              detail: "Awaiting COMMAND_ACK",
              issued_ms: wallNowMs,
            },
          };
        },
        async submitTeleop(req) {
          return {
            ok: true,
            result: {
              sysid: req.sysid,
              lease_active: !req.stop,
              expires_ms: wallNowMs + 200,
            },
          };
        },
        async getStatus() {
          return {
            ok: true,
            result: {
              signing_active: true,
              holdoff_ms: 5000,
              server_now_ms: wallNowMs,
              vehicles: [
                {
                  sysid: 1,
                  signing_active: true,
                  clock_sync_locked: hostClockLocked,
                  link_lost: false,
                  holdoff_remaining_ms: hostHoldoffMs,
                },
              ],
            },
          };
        },
      },
    });

    try {
      await Promise.resolve();
      await Promise.resolve();

      const tsIso = new Date(wallNowMs).toISOString();
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: "boxbotix.bbops.robotics.uxs.vehicle.1",
          revision: 1,
          payload: buildVehicleStoredPayload(
            1,
            {
              "uxs.domain.kind": "rover",
              "uxs.authority.state": "companion-teleop",
              "uxs.mode.companion": "hold-position",
              "uxs.link.tier": "sitl-local",
              "uxs.health.armed": true,
              "uxs.health.flags": {
                clock_sync_locked: true,
                teleop_deadman_clamped: false,
                crsf_link_healthy: true,
                companion_trunk_healthy: true,
              },
            },
            {
              org: "boxbotix",
              platform: "bbops",
              observedAt: tsIso,
              updatedAt: tsIso,
            },
          ),
        }),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({ type: "synced", bucket: "ENTITY_STATES" }),
      );
      const v1 = skgStore.getCommandableVehicle(
        "boxbotix.bbops.robotics.uxs.vehicle.1",
      )!;
      const makeCtx = (): FleetFreshnessContext => ({
        telemetryStatus: "connected",
        skgStatus: "connected",
        skgSynced: true,
        nowMs: wallNowMs,
      });
      controller.reconcileVehicle(v1, makeCtx());
      await Promise.resolve();
      await Promise.resolve();

      expect(controller.signingMotionGateReason).toBe("warmup_holdoff");
      expect(controller.signingHoldoffRemainingMs).toBe(5000);

      // Advance monotonic perfNow by 1000ms while jumping Date.now() +60s and -60s:
      // remaining holdoff MUST stay 4000ms (immune to wall-clock jumps).
      perfNowMs += 1000;
      wallNowMs += 60_000;
      vi.setSystemTime(wallNowMs);
      vi.advanceTimersByTime(100);
      expect(controller.signingMotionGateReason).toBe("warmup_holdoff");
      expect(controller.signingHoldoffRemainingMs).toBe(4000);

      wallNowMs -= 120_000;
      vi.setSystemTime(wallNowMs);
      vi.advanceTimersByTime(100);
      expect(controller.signingMotionGateReason).toBe("warmup_holdoff");
      expect(controller.signingHoldoffRemainingMs).toBe(4000);

      // Advance monotonic perfNow past 5000ms -> holdoff clears cleanly even with wall clock rolled back.
      perfNowMs += 4000;
      vi.advanceTimersByTime(100);
      expect(controller.signingHoldoffRemainingMs).toBe(0);
      expect(controller.signingMotionGateReason).toBeNull();

      // Non-heartbeat #1 SYS_STATUS restores link after link_lost with host clock_sync_locked=false
      // (even though the pre-loss heartbeat flags still report clock_sync_locked=true):
      // browser MUST stay gated on clock_sync_unlocked after warmup expires until confirmed locked heartbeat.
      hostClockLocked = false;
      hostHoldoffMs = 0;
      wallNowMs = Date.parse("2026-12-16T18:20:05.000Z");
      vi.setSystemTime(wallNowMs);
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.1",
          payload: {
            sysid: 1,
            entity_id: v1.id,
            domain: "rover",
            seq: 10,
            msg_id: 1,
            kind: "link_restored",
            reasons: ["link_restored"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "hold-position",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: wallNowMs,
          },
        }),
      );
      await Promise.resolve();
      await Promise.resolve();
      expect(controller.signingMotionGateReason).toBe("clock_sync_unlocked");

      // Eligible Hold Position and sitl-local Disarm remain immediately available while unconfirmed.
      const holdRes = await controller.sendDiscreteCommand(
        v1,
        "hold-position",
        undefined,
        makeCtx(),
      );
      expect(holdRes.ok).toBe(true);
      const disarmRes = await controller.sendDiscreteCommand(
        v1,
        "disarm",
        undefined,
        makeCtx(),
      );
      expect(disarmRes.ok).toBe(true);
      expect(sentCommands.map((c) => c.action)).toEqual([
        "hold-position",
        "disarm",
      ]);

      // Confirmed unlocked heartbeat keeps gate locked.
      wallNowMs += 100;
      vi.setSystemTime(wallNowMs);
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.1",
          payload: {
            sysid: 1,
            entity_id: v1.id,
            domain: "rover",
            seq: 11,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["health_flags_changed"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "hold-position",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: false,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: wallNowMs,
          },
        }),
      );
      await Promise.resolve();
      expect(controller.signingMotionGateReason).toBe("clock_sync_unlocked");

      // Confirmed locked heartbeat alone MUST NOT reopen the gate until host GET /control/status confirms locked (Rule 4).
      hostClockLocked = true;
      wallNowMs += 100;
      vi.setSystemTime(wallNowMs);
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.1",
          payload: {
            sysid: 1,
            entity_id: v1.id,
            domain: "rover",
            seq: 12,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["health_flags_changed"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "hold-position",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: wallNowMs,
          },
        }),
      );
      await Promise.resolve();
      await Promise.resolve();
      expect(controller.signingMotionGateReason).toBe("clock_sync_unlocked");

      // Next host GET /control/status retry confirms hostClockLocked=true -> gate clears cleanly!
      vi.advanceTimersByTime(250);
      await Promise.resolve();
      await Promise.resolve();
      expect(controller.signingMotionGateReason).toBeNull();
    } finally {
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / ControlPanel signed warmup countdown, clock-sync gating, and live signed browser E2E qualification
  it("scopes GET /control/status request ordering and retries per vehicle so another vehicle link_restored never cancels or supersedes the selected vehicle", async () => {
    vi.useFakeTimers();
    const nowMs = Date.parse("2026-12-16T18:25:00.000Z");
    const perfMs = 20_000;
    vi.setSystemTime(nowMs);

    const telemetryStore = createTelemetryStore({ now: () => nowMs });
    const skgStore = createSkgStore({ now: () => nowMs });
    const v1FirstBox: {
      resolve: ((r: ControlResponse<ControlStatusWireResult>) => void) | null;
    } = { resolve: null };
    let v1CallCount = 0;
    let failV1Second = false;

    const controller = createActuationController({
      telemetryStore,
      skgStore,
      now: () => nowMs,
      perfNow: () => perfMs,
      client: {
        async submitCommand() {
          throw new Error("unused");
        },
        async submitTeleop() {
          throw new Error("unused");
        },
        getStatus(sysid) {
          if (sysid === undefined) {
            return Promise.resolve({
              ok: true,
              result: {
                signing_active: true,
                holdoff_ms: 5000,
                server_now_ms: nowMs,
                vehicles: [],
              },
            });
          }
          if (sysid === 1) {
            v1CallCount += 1;
            if (v1CallCount === 1) {
              return new Promise((resolve) => {
                v1FirstBox.resolve = resolve;
              });
            }
            if (failV1Second) {
              failV1Second = false;
              return Promise.resolve({
                ok: false,
                error: { code: "network_error", message: "boom", status: 0 },
              });
            }
            return Promise.resolve({
              ok: true,
              result: {
                signing_active: true,
                holdoff_ms: 5000,
                server_now_ms: nowMs,
                vehicles: [
                  {
                    sysid: 1,
                    signing_active: true,
                    clock_sync_locked: true,
                    link_lost: false,
                    holdoff_remaining_ms: 3200,
                  },
                ],
              },
            });
          }
          return Promise.resolve({
            ok: true,
            result: {
              signing_active: true,
              holdoff_ms: 5000,
              server_now_ms: nowMs,
              vehicles: [
                {
                  sysid: 2,
                  signing_active: true,
                  clock_sync_locked: true,
                  link_lost: false,
                  holdoff_remaining_ms: 5000,
                },
              ],
            },
          });
        },
      },
    });

    try {
      await Promise.resolve();
      await Promise.resolve();

      const tsIso = new Date(nowMs).toISOString();
      for (const sysid of [1, 2]) {
        skgStore.ingestRawFrame(
          JSON.stringify({
            type: "put",
            bucket: "ENTITY_STATES",
            key: `boxbotix.bbops.robotics.uxs.vehicle.${sysid}`,
            revision: sysid,
            payload: buildVehicleStoredPayload(
              sysid,
              {
                "uxs.domain.kind": "rover",
                "uxs.authority.state": "companion-teleop",
                "uxs.mode.companion": "hold-position",
                "uxs.link.tier": "direct-bench",
                "uxs.health.armed": true,
                "uxs.health.flags": {
                  clock_sync_locked: true,
                  teleop_deadman_clamped: false,
                  crsf_link_healthy: true,
                  companion_trunk_healthy: true,
                },
              },
              {
                org: "boxbotix",
                platform: "bbops",
                observedAt: tsIso,
                updatedAt: tsIso,
              },
            ),
          }),
        );
      }
      skgStore.ingestRawFrame(
        JSON.stringify({ type: "synced", bucket: "ENTITY_STATES" }),
      );
      const v1 = skgStore.getCommandableVehicle(
        "boxbotix.bbops.robotics.uxs.vehicle.1",
      )!;
      const v2 = skgStore.getCommandableVehicle(
        "boxbotix.bbops.robotics.uxs.vehicle.2",
      )!;
      controller.reconcileVehicle(v1, {
        telemetryStatus: "connected",
        skgStatus: "connected",
        skgSynced: true,
        nowMs,
      });
      expect(controller.signingMotionGateReason).toBe("status_pending");

      // While vehicle A's fetch is still in flight, vehicle B restores and resolves immediately.
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.2",
          payload: {
            sysid: 2,
            entity_id: v2.id,
            domain: "rover",
            seq: 1,
            msg_id: 0,
            kind: "link_restored",
            reasons: ["link_restored"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "hold-position",
            link_tier: "direct-bench",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: nowMs,
          },
        }),
      );
      await Promise.resolve();
      await Promise.resolve();

      // Vehicle A's deferred reply arrives: MUST NOT be superseded by B!
      expect(v1FirstBox.resolve).not.toBeNull();
      v1FirstBox.resolve!({
        ok: true,
        result: {
          signing_active: true,
          holdoff_ms: 5000,
          server_now_ms: nowMs,
          vehicles: [
            {
              sysid: 1,
              signing_active: true,
              clock_sync_locked: true,
              link_lost: false,
              holdoff_remaining_ms: 4200,
            },
          ],
        },
      });
      await Promise.resolve();
      await Promise.resolve();
      expect(controller.signingMotionGateReason).toBe("warmup_holdoff");
      expect(controller.signingHoldoffRemainingMs).toBe(4200);

      // Part 2: vehicle A fails and schedules a retry; vehicle B restores during A's backoff ->
      // A's retry timer MUST survive and resolve A cleanly!
      failV1Second = true;
      await controller.refreshSigningStatus(1);
      expect(controller.signingMotionGateReason).toBe("status_pending");

      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.2",
          payload: {
            sysid: 2,
            entity_id: v2.id,
            domain: "rover",
            seq: 2,
            msg_id: 0,
            kind: "link_restored",
            reasons: ["link_restored"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "hold-position",
            link_tier: "direct-bench",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: nowMs + 10,
          },
        }),
      );
      await Promise.resolve();
      await Promise.resolve();

      vi.advanceTimersByTime(300);
      await Promise.resolve();
      await Promise.resolve();
      expect(controller.signingMotionGateReason).toBe("warmup_holdoff");
      expect(controller.signingHoldoffRemainingMs).toBe(3200);
    } finally {
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / ControlPanel signed warmup countdown, clock-sync gating, and live signed browser E2E qualification
  it("resets cached unsigned mode across feed reset, retries malformed /control/status bodies, and releases on any unlock event until host status confirms locked", async () => {
    vi.useFakeTimers();
    let nowMs = Date.parse("2026-12-16T18:30:00.000Z");
    const perfMs = 30_000;
    vi.setSystemTime(nowMs);

    const telemetryStore = createTelemetryStore({ now: () => nowMs });
    const skgStore = createSkgStore({ now: () => nowMs });
    const sentCommands: Array<{ sysid: number; action: string }> = [];
    const sentTeleops: Array<{ stop?: boolean; vx: number }> = [];
    let hostClockLocked = true;
    let statusMode:
      | "unsigned"
      | "deferred_signed"
      | "malformed_missing_signing"
      | "malformed_missing_holdoff"
      | "signed_clear" = "unsigned";
    const deferredBox: {
      resolve: ((r: ControlResponse<ControlStatusWireResult>) => void) | null;
    } = { resolve: null };

    const controller = createActuationController({
      telemetryStore,
      skgStore,
      now: () => nowMs,
      perfNow: () => perfMs,
      client: {
        async submitCommand(req) {
          sentCommands.push({ sysid: req.sysid, action: req.action });
          return {
            ok: true,
            result: {
              command_id: `boxbotix.bbops.robotics.uxs.command.s${req.sysid}t1`,
              sysid: req.sysid,
              cmd_id: 17,
              action: req.action,
              phase: "pending",
              detail: "Awaiting COMMAND_ACK",
              issued_ms: nowMs,
            },
          };
        },
        async submitTeleop(req) {
          sentTeleops.push({ stop: req.stop, vx: req.vx });
          return {
            ok: true,
            result: {
              sysid: req.sysid,
              lease_active: !req.stop,
              expires_ms: nowMs + 240,
            },
          };
        },
        getStatus() {
          if (statusMode === "unsigned") {
            return Promise.resolve({
              ok: true,
              result: {
                signing_active: false,
                holdoff_ms: 5000,
                server_now_ms: nowMs,
                vehicles: [],
              },
            });
          }
          if (statusMode === "deferred_signed") {
            return new Promise((resolve) => {
              deferredBox.resolve = resolve;
            });
          }
          if (statusMode === "malformed_missing_signing") {
            return Promise.resolve({
              ok: true,
              result: {
                holdoff_ms: 5000,
                server_now_ms: nowMs,
                vehicles: [],
              } as unknown as ControlStatusWireResult,
            });
          }
          if (statusMode === "malformed_missing_holdoff") {
            return Promise.resolve({
              ok: true,
              result: {
                signing_active: true,
                holdoff_ms: 5000,
                server_now_ms: nowMs,
                vehicles: [
                  {
                    sysid: 1,
                    signing_active: true,
                    clock_sync_locked: true,
                    link_lost: false,
                  },
                ],
              } as unknown as ControlStatusWireResult,
            });
          }
          return Promise.resolve({
            ok: true,
            result: {
              signing_active: true,
              holdoff_ms: 5000,
              server_now_ms: nowMs,
              vehicles: [
                {
                  sysid: 1,
                  signing_active: true,
                  clock_sync_locked: hostClockLocked,
                  link_lost: false,
                  holdoff_remaining_ms: 0,
                },
              ],
            },
          });
        },
      },
    });

    try {
      await Promise.resolve();
      await Promise.resolve();

      const tsIso = new Date(nowMs).toISOString();
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: "boxbotix.bbops.robotics.uxs.vehicle.1",
          revision: 1,
          payload: buildVehicleStoredPayload(
            1,
            {
              "uxs.domain.kind": "rover",
              "uxs.authority.state": "companion-teleop",
              "uxs.mode.companion": "teleop-velocity",
              "uxs.link.tier": "direct-bench",
              "uxs.health.armed": true,
              "uxs.health.flags": {
                clock_sync_locked: true,
                teleop_deadman_clamped: false,
                crsf_link_healthy: true,
                companion_trunk_healthy: true,
              },
            },
            {
              org: "boxbotix",
              platform: "bbops",
              observedAt: tsIso,
              updatedAt: tsIso,
            },
          ),
        }),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({ type: "synced", bucket: "ENTITY_STATES" }),
      );
      const v1 = skgStore.getCommandableVehicle(
        "boxbotix.bbops.robotics.uxs.vehicle.1",
      )!;
      const makeCtx = (): FleetFreshnessContext => ({
        telemetryStatus: "connected",
        skgStatus: "connected",
        skgSynced: true,
        nowMs,
      });
      controller.reconcileVehicle(v1, makeCtx());
      await Promise.resolve();
      await Promise.resolve();
      expect(controller.signingActive).toBe(false);
      expect(controller.signingMotionGateReason).toBeNull();

      // Host reconnects / feed resets (unsigned -> signed restart): cached unsigned mode MUST reset
      // immediately to status_pending while the new status read is deferred, while Hold/Disarm stay usable.
      statusMode = "deferred_signed";
      telemetryStore.reset();
      expect(controller.signingMotionGateReason).toBe("status_pending");
      const armBlocked = await controller.sendDiscreteCommand(
        v1,
        "arm",
        undefined,
        makeCtx(),
      );
      expect(armBlocked.ok).toBe(false);
      const holdDuringPending = await controller.sendDiscreteCommand(
        v1,
        "hold-position",
        undefined,
        makeCtx(),
      );
      expect(holdDuringPending.ok).toBe(true);
      expect(sentCommands.map((c) => c.action)).toEqual(["hold-position"]);

      // Malformed /control/status missing signing_active MUST NOT fall open as unsigned.
      statusMode = "malformed_missing_signing";
      await controller.refreshSigningStatus(1);
      expect(controller.signingMotionGateReason).toBe("status_pending");

      // Malformed /control/status missing holdoff_remaining_ms MUST NOT treat missing as 0ms.
      statusMode = "malformed_missing_holdoff";
      await controller.refreshSigningStatus(1);
      expect(controller.signingMotionGateReason).toBe("status_pending");

      // Valid signed status with 0ms holdoff unlocks cleanly; deferred reply from earlier epoch is ignored.
      statusMode = "signed_clear";
      vi.advanceTimersByTime(300);
      await Promise.resolve();
      await Promise.resolve();
      expect(controller.signingActive).toBe(true);
      expect(controller.signingMotionGateReason).toBeNull();
      if (deferredBox.resolve) {
        deferredBox.resolve({
          ok: true,
          result: {
            signing_active: false,
            holdoff_ms: 5000,
            server_now_ms: nowMs,
            vehicles: [],
          },
        });
        await Promise.resolve();
      }
      expect(controller.signingActive).toBe(true);

      // Engage active signed teleop at observation timestamp nowMs.
      const engaged = await controller.engageTeleop(v1, makeCtx());
      expect(engaged).toBe(true);
      expect(controller.engaged).toBe(true);

      // Late UNLOCK event 950ms older than the locked snapshot MUST release the lease immediately
      // (Rule 3: any unlock closes the gate regardless of timestamp) and recover after fresh host status!
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.1",
          payload: {
            sysid: 1,
            entity_id: v1.id,
            domain: "rover",
            seq: 5,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["health_flags_changed"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "teleop-velocity",
            link_tier: "direct-bench",
            flags: {
              clock_sync_locked: false,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: nowMs - 950,
          },
        }),
      );
      await Promise.resolve();
      expect(controller.engaged).toBe(false);
      expect(sentTeleops.at(-1)?.stop).toBe(true);
      expect(controller.signingMotionGateReason).toBe("clock_sync_unlocked");

      // Fresh host GET /control/status retry confirms hostClockLocked=true -> gate recovers cleanly!
      vi.advanceTimersByTime(250);
      await Promise.resolve();
      await Promise.resolve();
      expect(controller.signingMotionGateReason).toBeNull();
      expect(await controller.engageTeleop(v1, makeCtx())).toBe(true);
      expect(controller.engaged).toBe(true);

      // Genuinely newer UNLOCK event (nowMs + 100) with host unlocked MUST immediately disengage with a zero-velocity stop!
      hostClockLocked = false;
      nowMs += 100;
      vi.setSystemTime(nowMs);
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.1",
          payload: {
            sysid: 1,
            entity_id: v1.id,
            domain: "rover",
            seq: 6,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["health_flags_changed"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "teleop-velocity",
            link_tier: "direct-bench",
            flags: {
              clock_sync_locked: false,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: nowMs,
          },
        }),
      );
      await Promise.resolve();
      expect(controller.engaged).toBe(false);
      expect(controller.signingMotionGateReason).toBe("clock_sync_unlocked");
      expect(sentTeleops.at(-1)?.stop).toBe(true);

      // Opposite direction: locked heartbeat event alone MUST NOT clear the gate while host is unlocked (Rule 4)!
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.1",
          payload: {
            sysid: 1,
            entity_id: v1.id,
            domain: "rover",
            seq: 7,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["health_flags_changed"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "teleop-velocity",
            link_tier: "direct-bench",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: nowMs - 500,
          },
        }),
      );
      await Promise.resolve();
      expect(controller.signingMotionGateReason).toBe("clock_sync_unlocked");
      vi.advanceTimersByTime(250);
      await Promise.resolve();
      await Promise.resolve();
      expect(controller.signingMotionGateReason).toBe("clock_sync_unlocked");
    } finally {
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / ControlPanel signed warmup countdown, clock-sync gating, and live signed browser E2E qualification
  it("keeps selected vehicle /control/status polling alive after non-heartbeat restore until unchanged-flag heartbeat confirmation clears clock_sync_unlocked", async () => {
    vi.useFakeTimers();
    let nowMs = Date.parse("2026-12-16T18:35:00.000Z");
    let perfMs = 40_000;
    vi.setSystemTime(nowMs);

    const telemetryStore = createTelemetryStore({ now: () => nowMs });
    const skgStore = createSkgStore({ now: () => nowMs });
    let hostClockLocked = false;

    const controller = createActuationController({
      telemetryStore,
      skgStore,
      now: () => nowMs,
      perfNow: () => perfMs,
      client: {
        async submitCommand() {
          throw new Error("unused");
        },
        async submitTeleop() {
          throw new Error("unused");
        },
        async getStatus() {
          return {
            ok: true,
            result: {
              signing_active: true,
              holdoff_ms: 5000,
              server_now_ms: nowMs,
              vehicles: [
                {
                  sysid: 1,
                  signing_active: true,
                  clock_sync_locked: hostClockLocked,
                  link_lost: false,
                  holdoff_remaining_ms: 0,
                },
              ],
            },
          };
        },
      },
    });

    try {
      await Promise.resolve();
      await Promise.resolve();

      const tsIso = new Date(nowMs).toISOString();
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: "boxbotix.bbops.robotics.uxs.vehicle.1",
          revision: 1,
          payload: buildVehicleStoredPayload(
            1,
            {
              "uxs.domain.kind": "rover",
              "uxs.authority.state": "companion-teleop",
              "uxs.mode.companion": "hold-position",
              "uxs.link.tier": "sitl-local",
              "uxs.health.armed": true,
              "uxs.health.flags": {
                clock_sync_locked: true,
                teleop_deadman_clamped: false,
                crsf_link_healthy: true,
                companion_trunk_healthy: true,
              },
            },
            {
              org: "boxbotix",
              platform: "bbops",
              observedAt: tsIso,
              updatedAt: tsIso,
            },
          ),
        }),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({ type: "synced", bucket: "ENTITY_STATES" }),
      );
      const v1 = skgStore.getCommandableVehicle(
        "boxbotix.bbops.robotics.uxs.vehicle.1",
      )!;
      const makeCtx = (): FleetFreshnessContext => ({
        telemetryStatus: "connected",
        skgStatus: "connected",
        skgSynced: true,
        nowMs,
      });
      controller.reconcileVehicle(v1, makeCtx());
      await Promise.resolve();
      await Promise.resolve();

      // Non-heartbeat #1 SYS_STATUS restores link while host reports unconfirmed clock_sync_locked=false.
      nowMs += 100;
      perfMs += 100;
      vi.setSystemTime(nowMs);
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.1",
          payload: {
            sysid: 1,
            entity_id: v1.id,
            domain: "rover",
            seq: 1,
            msg_id: 1,
            kind: "link_restored",
            reasons: ["link_restored"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "hold-position",
            link_tier: "direct-bench",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: nowMs,
          },
        }),
      );
      await Promise.resolve();
      await Promise.resolve();
      expect(controller.signingMotionGateReason).toBe("clock_sync_unlocked");

      // Next confirmed heartbeat has IDENTICAL flags to pre-loss (no heartbeat_edge emitted):
      // SKG publishes updated snapshot and host /control/status now reports clock_sync_locked=true.
      hostClockLocked = true;
      nowMs += 200;
      perfMs += 200;
      vi.setSystemTime(nowMs);
      const confirmedIso = new Date(nowMs).toISOString();
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: "boxbotix.bbops.robotics.uxs.vehicle.1",
          revision: 2,
          payload: buildVehicleStoredPayload(
            1,
            {
              "uxs.domain.kind": "rover",
              "uxs.authority.state": "companion-teleop",
              "uxs.mode.companion": "hold-position",
              "uxs.link.tier": "sitl-local",
              "uxs.health.armed": true,
              "uxs.health.flags": {
                clock_sync_locked: true,
                teleop_deadman_clamped: false,
                crsf_link_healthy: true,
                companion_trunk_healthy: true,
              },
            },
            {
              org: "boxbotix",
              platform: "bbops",
              observedAt: confirmedIso,
              updatedAt: confirmedIso,
            },
          ),
        }),
      );
      // Advance retry timer: live polling MUST observe host clock_sync_locked=true and clear the gate!
      vi.advanceTimersByTime(300);
      await Promise.resolve();
      await Promise.resolve();
      controller.reconcileVehicle(
        skgStore.getCommandableVehicle(v1.id) ?? null,
        makeCtx(),
      );
      expect(controller.signingMotionGateReason).toBeNull();
    } finally {
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / ControlPanel signed warmup countdown, clock-sync gating, and live signed browser E2E qualification
  it("prevents an unfiltered startup /control/status reply from clearing pending state or overwriting a fresh per-vehicle holdoff regardless of arrival order", async () => {
    vi.useFakeTimers();
    const nowMs = Date.parse("2026-12-16T18:40:00.000Z");
    const perfMs = 50_000;
    vi.setSystemTime(nowMs);

    const runOrderCase = async (globalArrivesFirst: boolean) => {
      const telemetryStore = createTelemetryStore({ now: () => nowMs });
      const skgStore = createSkgStore({ now: () => nowMs });
      const globalBox: {
        resolve: ((r: ControlResponse<ControlStatusWireResult>) => void) | null;
      } = { resolve: null };
      const vehicleBox: {
        resolve: ((r: ControlResponse<ControlStatusWireResult>) => void) | null;
      } = { resolve: null };

      const controller = createActuationController({
        telemetryStore,
        skgStore,
        now: () => nowMs,
        perfNow: () => perfMs,
        client: {
          async submitCommand() {
            throw new Error("unused");
          },
          async submitTeleop() {
            throw new Error("unused");
          },
          getStatus(sysid) {
            if (sysid === undefined) {
              return new Promise((resolve) => {
                globalBox.resolve = resolve;
              });
            }
            return new Promise((resolve) => {
              vehicleBox.resolve = resolve;
            });
          },
        },
      });

      try {
        const tsIso = new Date(nowMs).toISOString();
        skgStore.ingestRawFrame(
          JSON.stringify({
            type: "put",
            bucket: "ENTITY_STATES",
            key: "boxbotix.bbops.robotics.uxs.vehicle.1",
            revision: 1,
            payload: buildVehicleStoredPayload(
              1,
              {
                "uxs.domain.kind": "rover",
                "uxs.authority.state": "companion-teleop",
                "uxs.mode.companion": "hold-position",
                "uxs.link.tier": "direct-bench",
                "uxs.health.armed": true,
                "uxs.health.flags": {
                  clock_sync_locked: true,
                  teleop_deadman_clamped: false,
                  crsf_link_healthy: true,
                  companion_trunk_healthy: true,
                },
              },
              {
                org: "boxbotix",
                platform: "bbops",
                observedAt: tsIso,
                updatedAt: tsIso,
              },
            ),
          }),
        );
        skgStore.ingestRawFrame(
          JSON.stringify({ type: "synced", bucket: "ENTITY_STATES" }),
        );
        const v1 = skgStore.getCommandableVehicle(
          "boxbotix.bbops.robotics.uxs.vehicle.1",
        )!;
        controller.reconcileVehicle(v1, {
          telemetryStatus: "connected",
          skgStatus: "connected",
          skgSynced: true,
          nowMs,
        });
        expect(globalBox.resolve).not.toBeNull();
        expect(vehicleBox.resolve).not.toBeNull();

        const staleGlobalReply: ControlResponse<ControlStatusWireResult> = {
          ok: true,
          result: {
            signing_active: true,
            holdoff_ms: 5000,
            server_now_ms: nowMs,
            vehicles: [
              {
                sysid: 1,
                signing_active: true,
                clock_sync_locked: true,
                link_lost: false,
                holdoff_remaining_ms: 0,
              },
            ],
          },
        };
        const freshVehicleReply: ControlResponse<ControlStatusWireResult> = {
          ok: true,
          result: {
            signing_active: true,
            holdoff_ms: 5000,
            server_now_ms: nowMs,
            vehicles: [
              {
                sysid: 1,
                signing_active: true,
                clock_sync_locked: true,
                link_lost: false,
                holdoff_remaining_ms: 4200,
              },
            ],
          },
        };

        if (globalArrivesFirst) {
          // Global reply establishes signing_active=true WITHOUT clearing vehicle 1's pending state.
          globalBox.resolve!(staleGlobalReply);
          await Promise.resolve();
          await Promise.resolve();
          expect(controller.signingMotionGateReason).toBe("status_pending");

          vehicleBox.resolve!(freshVehicleReply);
          await Promise.resolve();
          await Promise.resolve();
          expect(controller.signingMotionGateReason).toBe("warmup_holdoff");
          expect(controller.signingHoldoffRemainingMs).toBe(4200);
        } else {
          // Fresh vehicle reply sets 4200ms; delayed global reply MUST NOT overwrite it to 0ms.
          vehicleBox.resolve!(freshVehicleReply);
          await Promise.resolve();
          await Promise.resolve();
          expect(controller.signingMotionGateReason).toBe("warmup_holdoff");
          expect(controller.signingHoldoffRemainingMs).toBe(4200);

          globalBox.resolve!(staleGlobalReply);
          await Promise.resolve();
          await Promise.resolve();
          expect(controller.signingMotionGateReason).toBe("warmup_holdoff");
          expect(controller.signingHoldoffRemainingMs).toBe(4200);
        }
      } finally {
        controller.dispose();
        telemetryStore.disconnect();
        skgStore.disconnect();
      }
    };

    try {
      await runOrderCase(true);
      await runOrderCase(false);
    } finally {
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / ControlPanel signed warmup countdown, clock-sync gating, and live signed browser E2E qualification
  it("enforces status_pending and fresh warmup_holdoff gates on active teleop input and periodic renewals while preserving explicit stop release", async () => {
    vi.useFakeTimers();
    let nowMs = Date.parse("2026-12-16T18:45:00.000Z");
    let perfMs = 60_000;
    vi.setSystemTime(nowMs);

    const telemetryStore = createTelemetryStore({ now: () => nowMs });
    const skgStore = createSkgStore({ now: () => nowMs });
    const sentTeleops: ControlTeleopRequest[] = [];
    let statusMode: "clear" | "deferred" | "fresh_holdoff" = "clear";

    const controller = createActuationController({
      telemetryStore,
      skgStore,
      now: () => nowMs,
      perfNow: () => perfMs,
      client: {
        async submitCommand() {
          throw new Error("unused");
        },
        async submitTeleop(req) {
          sentTeleops.push(req);
          return {
            ok: true,
            result: {
              sysid: req.sysid,
              lease_active: !req.stop,
              expires_ms: nowMs + 240,
            },
          };
        },
        getStatus() {
          if (statusMode === "deferred") {
            return new Promise(() => {});
          }
          return Promise.resolve({
            ok: true,
            result: {
              signing_active: true,
              holdoff_ms: 5000,
              server_now_ms: nowMs,
              vehicles: [
                {
                  sysid: 1,
                  signing_active: true,
                  clock_sync_locked: true,
                  link_lost: false,
                  holdoff_remaining_ms:
                    statusMode === "fresh_holdoff" ? 4000 : 0,
                },
              ],
            },
          });
        },
      },
    });

    try {
      await Promise.resolve();
      await Promise.resolve();

      const tsIso = new Date(nowMs).toISOString();
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: "boxbotix.bbops.robotics.uxs.vehicle.1",
          revision: 1,
          payload: buildVehicleStoredPayload(
            1,
            {
              "uxs.domain.kind": "rover",
              "uxs.authority.state": "companion-teleop",
              "uxs.mode.companion": "teleop-velocity",
              "uxs.link.tier": "direct-bench",
              "uxs.health.armed": true,
              "uxs.health.flags": {
                clock_sync_locked: true,
                teleop_deadman_clamped: false,
                crsf_link_healthy: true,
                companion_trunk_healthy: true,
              },
            },
            {
              org: "boxbotix",
              platform: "bbops",
              observedAt: tsIso,
              updatedAt: tsIso,
            },
          ),
        }),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({ type: "synced", bucket: "ENTITY_STATES" }),
      );
      const v1 = skgStore.getCommandableVehicle(
        "boxbotix.bbops.robotics.uxs.vehicle.1",
      )!;
      const makeCtx = (): FleetFreshnessContext => ({
        telemetryStatus: "connected",
        skgStatus: "connected",
        skgSynced: true,
        nowMs,
      });
      controller.reconcileVehicle(v1, makeCtx());
      await Promise.resolve();
      await Promise.resolve();
      expect(controller.signingMotionGateReason).toBeNull();

      // Case A: Engage teleop, reset feed with deferred status (status_pending),
      // then attempt forward keyboard input and periodic 50ms timer ticks:
      // ZERO nonzero motion packets may be transmitted (only zero-velocity stop/disengage)!
      expect(await controller.engageTeleop(v1, makeCtx())).toBe(true);
      const countBeforePending = sentTeleops.length;
      statusMode = "deferred";
      telemetryStore.reset();
      expect(controller.signingMotionGateReason).toBe("status_pending");

      controller.handlePadKeyDown({
        key: "w",
        code: "KeyW",
        repeat: false,
        preventDefault() {},
      });
      perfMs += 60;
      nowMs += 60;
      vi.advanceTimersByTime(60);
      await Promise.resolve();
      const postPendingTeleops = sentTeleops.slice(countBeforePending);
      expect(
        postPendingTeleops.some(
          (t) => t.vx !== 0 || t.vy !== 0 || t.vz !== 0 || t.yaw_rate !== 0,
        ),
      ).toBe(false);
      expect(postPendingTeleops.some((t) => t.stop === true)).toBe(true);
      expect(controller.engaged).toBe(false);

      // Case B: Re-establish clear signed status, re-engage, then receive a fresh warmup holdoff
      // and attempt forward input + timer tick -> ZERO nonzero motion packets, disengages with stop!
      statusMode = "clear";
      await controller.refreshSigningStatus(1);
      await Promise.resolve();
      expect(controller.signingMotionGateReason).toBeNull();
      expect(await controller.engageTeleop(v1, makeCtx())).toBe(true);

      const countBeforeHoldoff = sentTeleops.length;
      statusMode = "fresh_holdoff";
      await controller.refreshSigningStatus(1);
      expect(controller.signingMotionGateReason).toBe("warmup_holdoff");

      controller.handlePadKeyDown({
        key: "w",
        code: "KeyW",
        repeat: false,
        preventDefault() {},
      });
      perfMs += 60;
      nowMs += 60;
      vi.advanceTimersByTime(60);
      await Promise.resolve();
      const postHoldoffTeleops = sentTeleops.slice(countBeforeHoldoff);
      expect(
        postHoldoffTeleops.some(
          (t) => t.vx !== 0 || t.vy !== 0 || t.vz !== 0 || t.yaw_rate !== 0,
        ),
      ).toBe(false);
      expect(postHoldoffTeleops.some((t) => t.stop === true)).toBe(true);
      expect(controller.engaged).toBe(false);
    } finally {
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / ControlPanel signed warmup countdown, clock-sync gating, and live signed browser E2E qualification
  it("enforces host-confirmed clock latch across late link_restored, both 6b HTTP unlock sample orders, old-generation discard, and 6c wall-clock rollback with intervening locked snapshot", async () => {
    vi.useFakeTimers();
    let nowMs = Date.parse("2026-12-16T18:50:00.000Z");
    let perfMs = 70_000;
    vi.setSystemTime(nowMs);

    const telemetryStore = createTelemetryStore({ now: () => nowMs });
    const skgStore = createSkgStore({ now: () => nowMs });
    const sentTeleops: ControlTeleopRequest[] = [];
    const deferredResolvers: Array<
      (r: ControlResponse<ControlStatusWireResult>) => void
    > = [];
    let deferNextVehicleStatus = false;
    let hostClockLocked = true;
    let vehicleStatusCalls = 0;

    const controller = createActuationController({
      telemetryStore,
      skgStore,
      now: () => nowMs,
      perfNow: () => perfMs,
      client: {
        async submitCommand() {
          throw new Error("unused");
        },
        async submitTeleop(req) {
          sentTeleops.push(req);
          return {
            ok: true,
            result: {
              sysid: req.sysid,
              lease_active: !req.stop,
              expires_ms: nowMs + 240,
            },
          };
        },
        getStatus(sysid) {
          if (sysid === 1) {
            vehicleStatusCalls += 1;
          }
          if (sysid === 1 && deferNextVehicleStatus) {
            deferNextVehicleStatus = false;
            return new Promise((resolve) => {
              deferredResolvers.push(resolve);
            });
          }
          return Promise.resolve({
            ok: true,
            result: {
              signing_active: true,
              holdoff_ms: 5000,
              server_now_ms: nowMs,
              vehicles: [
                {
                  sysid: 1,
                  signing_active: true,
                  clock_sync_locked: hostClockLocked,
                  link_lost: false,
                  holdoff_remaining_ms: 0,
                },
              ],
            },
          });
        },
      },
    });

    try {
      await Promise.resolve();
      await Promise.resolve();

      const tsIso = new Date(nowMs).toISOString();
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: "boxbotix.bbops.robotics.uxs.vehicle.1",
          revision: 1,
          payload: buildVehicleStoredPayload(
            1,
            {
              "uxs.domain.kind": "rover",
              "uxs.authority.state": "companion-teleop",
              "uxs.mode.companion": "teleop-velocity",
              "uxs.link.tier": "direct-bench",
              "uxs.health.armed": true,
              "uxs.health.flags": {
                clock_sync_locked: true,
                teleop_deadman_clamped: false,
                crsf_link_healthy: true,
                companion_trunk_healthy: true,
              },
            },
            {
              org: "boxbotix",
              platform: "bbops",
              observedAt: tsIso,
              updatedAt: tsIso,
            },
          ),
        }),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({ type: "synced", bucket: "ENTITY_STATES" }),
      );
      const getV1 = () =>
        skgStore.getCommandableVehicle(
          "boxbotix.bbops.robotics.uxs.vehicle.1",
        )!;
      const makeCtx = (): FleetFreshnessContext => ({
        telemetryStatus: "connected",
        skgStatus: "connected",
        skgSynced: true,
        nowMs,
      });
      controller.reconcileVehicle(getV1(), makeCtx());
      await Promise.resolve();
      await Promise.resolve();

      expect(await controller.engageTeleop(getV1(), makeCtx())).toBe(true);
      expect(controller.engaged).toBe(true);

      // 1) Late non-heartbeat link_restored 950ms older than the locked snapshot MUST return to
      //    status_pending, release the active lease with zero stop, and recover after fresh host status!
      deferNextVehicleStatus = true;
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.1",
          payload: {
            sysid: 1,
            entity_id: getV1().id,
            domain: "rover",
            seq: 1,
            msg_id: 1,
            kind: "link_restored",
            reasons: ["link_restored"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "teleop-velocity",
            link_tier: "direct-bench",
            authority_incarnation: "inc-A",
            observation_rev: 5,
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: nowMs - 950,
          },
        }),
      );
      await Promise.resolve();
      expect(controller.engaged).toBe(false);
      expect(sentTeleops.at(-1)?.stop).toBe(true);
      expect(controller.signingMotionGateReason).toBe("status_pending");

      // Fresh host status confirms locked -> gate clears cleanly and operator can re-engage!
      expect(deferredResolvers).toHaveLength(1);
      deferredResolvers.shift()!({
        ok: true,
        result: {
          signing_active: true,
          holdoff_ms: 5000,
          server_now_ms: nowMs,
          vehicles: [
            {
              sysid: 1,
              signing_active: true,
              clock_sync_locked: true,
              link_lost: false,
              holdoff_remaining_ms: 0,
            },
          ],
        },
      });
      await Promise.resolve();
      await Promise.resolve();
      expect(controller.signingMotionGateReason).toBeNull();
      expect(await controller.engageTeleop(getV1(), makeCtx())).toBe(true);
      expect(controller.engaged).toBe(true);

      // 2) 6b Sample Order A: HTTP read sampled BEFORE a newer locked heartbeat arrives later with
      //    clock_sync_locked=false -> MUST apply unlock, gate motion, release lease on next renewal,
      //    and only reopen on the next locked host reply (Rule 4)!
      const sampleBeforeHbMs = nowMs;
      hostClockLocked = false;
      deferNextVehicleStatus = true;
      const pendingOrderA = controller.refreshSigningStatus(1);
      expect(deferredResolvers).toHaveLength(1);

      nowMs += 40;
      perfMs += 40;
      vi.setSystemTime(nowMs);
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.1",
          payload: {
            sysid: 1,
            entity_id: getV1().id,
            domain: "rover",
            seq: 2,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["health_flags_changed"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "teleop-velocity",
            link_tier: "direct-bench",
            authority_incarnation: "inc-A",
            observation_rev: 10,
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: nowMs,
          },
        }),
      );
      deferredResolvers.shift()!({
        ok: true,
        result: {
          signing_active: true,
          holdoff_ms: 5000,
          server_now_ms: sampleBeforeHbMs,
          vehicles: [
            {
              sysid: 1,
              signing_active: true,
              clock_sync_locked: false,
              link_lost: false,
              holdoff_remaining_ms: 0,
            },
          ],
        },
      });
      await pendingOrderA;
      await Promise.resolve();
      expect(controller.signingMotionGateReason).toBe("clock_sync_unlocked");

      // Next periodic 50ms renewal MUST release the lease with zero stop!
      nowMs += 50;
      perfMs += 50;
      vi.advanceTimersByTime(50);
      await Promise.resolve();
      expect(controller.engaged).toBe(false);
      expect(sentTeleops.at(-1)?.stop).toBe(true);
      expect(controller.signingMotionGateReason).toBe("clock_sync_unlocked");

      // Next locked host reply (via 250ms retry) reopens the gate!
      hostClockLocked = true;
      nowMs += 210;
      perfMs += 210;
      vi.advanceTimersByTime(210);
      await Promise.resolve();
      await Promise.resolve();
      expect(controller.signingMotionGateReason).toBeNull();

      // 3) 6b Sample Order B: Locked heartbeat arrives FIRST, then HTTP read starts while host has
      //    sampled clock_sync_locked=false AFTER the locked heartbeat -> MUST apply unlock, gate
      //    motion, release lease on next renewal, and only reopen on the next locked host reply!
      expect(await controller.engageTeleop(getV1(), makeCtx())).toBe(true);
      nowMs += 20;
      perfMs += 20;
      vi.setSystemTime(nowMs);
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.1",
          payload: {
            sysid: 1,
            entity_id: getV1().id,
            domain: "rover",
            seq: 3,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["health_flags_changed"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "teleop-velocity",
            link_tier: "direct-bench",
            authority_incarnation: "inc-A",
            observation_rev: 11,
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: nowMs,
          },
        }),
      );
      hostClockLocked = false;
      deferNextVehicleStatus = true;
      const pendingOrderB = controller.refreshSigningStatus(1);
      expect(deferredResolvers).toHaveLength(1);
      nowMs += 20;
      perfMs += 20;
      vi.setSystemTime(nowMs);
      deferredResolvers.shift()!({
        ok: true,
        result: {
          signing_active: true,
          holdoff_ms: 5000,
          server_now_ms: nowMs,
          vehicles: [
            {
              sysid: 1,
              signing_active: true,
              clock_sync_locked: false,
              link_lost: false,
              holdoff_remaining_ms: 0,
            },
          ],
        },
      });
      await pendingOrderB;
      await Promise.resolve();
      expect(controller.signingMotionGateReason).toBe("clock_sync_unlocked");

      nowMs += 50;
      perfMs += 50;
      vi.advanceTimersByTime(50);
      await Promise.resolve();
      expect(controller.engaged).toBe(false);
      expect(sentTeleops.at(-1)?.stop).toBe(true);

      // Reopen via next locked host reply.
      hostClockLocked = true;
      nowMs += 210;
      perfMs += 210;
      vi.advanceTimersByTime(210);
      await Promise.resolve();
      await Promise.resolve();
      expect(controller.signingMotionGateReason).toBeNull();

      // 4) Rule 4 + Rule 6 old-generation discard: an in-flight read started BEFORE an unlock event
      //    resolving with clock_sync_locked=true MUST be discarded and trigger a fresh read!
      deferNextVehicleStatus = true;
      const preUnlockRead = controller.refreshSigningStatus(1);
      expect(deferredResolvers).toHaveLength(1);
      hostClockLocked = false;
      const callsBeforeUnlock = vehicleStatusCalls;
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.1",
          payload: {
            sysid: 1,
            entity_id: getV1().id,
            domain: "rover",
            seq: 4,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["health_flags_changed"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "teleop-velocity",
            link_tier: "direct-bench",
            authority_incarnation: "inc-A",
            observation_rev: 12,
            flags: {
              clock_sync_locked: false,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: nowMs + 10,
          },
        }),
      );
      // Old-generation reply arrives saying clock_sync_locked=true: MUST be discarded and re-read!
      deferredResolvers.shift()!({
        ok: true,
        result: {
          signing_active: true,
          holdoff_ms: 5000,
          server_now_ms: nowMs,
          vehicles: [
            {
              sysid: 1,
              signing_active: true,
              clock_sync_locked: true,
              link_lost: false,
              holdoff_remaining_ms: 0,
            },
          ],
        },
      });
      await preUnlockRead;
      await Promise.resolve();
      await Promise.resolve();
      expect(vehicleStatusCalls).toBe(callsBeforeUnlock + 1);
      expect(controller.signingMotionGateReason).toBe("clock_sync_unlocked");

      // Recover via locked heartbeat + host status for 6c test.
      hostClockLocked = true;
      nowMs += 300;
      perfMs += 300;
      vi.setSystemTime(nowMs);
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.1",
          payload: {
            sysid: 1,
            entity_id: getV1().id,
            domain: "rover",
            seq: 5,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["health_flags_changed"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "teleop-velocity",
            link_tier: "direct-bench",
            authority_incarnation: "inc-A",
            observation_rev: 13,
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: nowMs,
          },
        }),
      );
      vi.advanceTimersByTime(300);
      await Promise.resolve();
      await Promise.resolve();
      expect(controller.signingMotionGateReason).toBeNull();
      expect(await controller.engageTeleop(getV1(), makeCtx())).toBe(true);
      expect(controller.engaged).toBe(true);

      // 5) 6c with intervening newer locked SKG snapshot: rev 13 locked at nowMs -> intervening newer
      //    locked SKG snapshot at nowMs+200 -> rev 14 unlock with wall clock rolled back -900ms MUST
      //    close the gate and release the engaged lease with zero stop (Rule 3)!
      const interveningIso = new Date(nowMs + 200).toISOString();
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: "boxbotix.bbops.robotics.uxs.vehicle.1",
          revision: 2,
          payload: buildVehicleStoredPayload(
            1,
            {
              "uxs.domain.kind": "rover",
              "uxs.authority.state": "companion-teleop",
              "uxs.mode.companion": "teleop-velocity",
              "uxs.link.tier": "direct-bench",
              "uxs.health.armed": true,
              "uxs.health.flags": {
                clock_sync_locked: true,
                teleop_deadman_clamped: false,
                crsf_link_healthy: true,
                companion_trunk_healthy: true,
              },
            },
            {
              org: "boxbotix",
              platform: "bbops",
              observedAt: interveningIso,
              updatedAt: interveningIso,
            },
          ),
        }),
      );
      controller.reconcileVehicle(getV1(), makeCtx());
      expect(controller.engaged).toBe(true);

      hostClockLocked = false;
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.1",
          payload: {
            sysid: 1,
            entity_id: getV1().id,
            domain: "rover",
            seq: 6,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["health_flags_changed"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "teleop-velocity",
            link_tier: "direct-bench",
            authority_incarnation: "inc-A",
            observation_rev: 14,
            flags: {
              clock_sync_locked: false,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: nowMs - 900,
          },
        }),
      );
      await Promise.resolve();
      expect(controller.engaged).toBe(false);
      expect(controller.signingMotionGateReason).toBe("clock_sync_unlocked");
      expect(sentTeleops.at(-1)?.stop).toBe(true);
    } finally {
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / ControlPanel signed warmup countdown, clock-sync gating, and live signed browser E2E qualification
  it("keeps one status read in flight under 150ms latency with 50ms reconciles and gates motion on newer unlocked fleet snapshot (Finding 3 + 6a)", async () => {
    vi.useFakeTimers();
    let nowMs = Date.parse("2026-12-16T19:00:00.000Z");
    let perfMs = 80_000;
    vi.setSystemTime(nowMs);

    const telemetryStore = createTelemetryStore({ now: () => nowMs });
    const skgStore = createSkgStore({ now: () => nowMs });
    const sentTeleops: ControlTeleopRequest[] = [];
    let vehicleStatusCalls = 0;
    let hostClockLocked = false;

    const controller = createActuationController({
      telemetryStore,
      skgStore,
      now: () => nowMs,
      perfNow: () => perfMs,
      client: {
        async submitCommand() {
          throw new Error("unused");
        },
        async submitTeleop(req) {
          sentTeleops.push(req);
          return {
            ok: true,
            result: {
              sysid: req.sysid,
              lease_active: !req.stop,
              expires_ms: nowMs + 240,
            },
          };
        },
        getStatus(sysid) {
          if (sysid === undefined) {
            return Promise.resolve({
              ok: true,
              result: {
                signing_active: true,
                holdoff_ms: 5000,
                server_now_ms: nowMs,
                vehicles: [],
              },
            });
          }
          vehicleStatusCalls += 1;
          const lockedSnapshot = hostClockLocked;
          return new Promise((resolve) => {
            setTimeout(() => {
              resolve({
                ok: true,
                result: {
                  signing_active: true,
                  holdoff_ms: 5000,
                  server_now_ms: nowMs,
                  vehicles: [
                    {
                      sysid: 1,
                      signing_active: true,
                      clock_sync_locked: lockedSnapshot,
                      link_lost: false,
                      holdoff_remaining_ms: 0,
                    },
                  ],
                },
              });
            }, 150);
          });
        },
      },
    });

    try {
      await Promise.resolve();
      await Promise.resolve();

      const putVehicle = (rev: number, locked: boolean, obsMs: number) => {
        const obsIso = new Date(obsMs).toISOString();
        skgStore.ingestRawFrame(
          JSON.stringify({
            type: "put",
            bucket: "ENTITY_STATES",
            key: "boxbotix.bbops.robotics.uxs.vehicle.1",
            revision: rev,
            payload: buildVehicleStoredPayload(
              1,
              {
                "uxs.domain.kind": "rover",
                "uxs.authority.state": "companion-teleop",
                "uxs.mode.companion": "teleop-velocity",
                "uxs.link.tier": "direct-bench",
                "uxs.health.armed": true,
                "uxs.health.flags": {
                  clock_sync_locked: locked,
                  teleop_deadman_clamped: false,
                  crsf_link_healthy: true,
                  companion_trunk_healthy: true,
                },
              },
              {
                org: "boxbotix",
                platform: "bbops",
                observedAt: obsIso,
                updatedAt: obsIso,
              },
            ),
          }),
        );
      };
      putVehicle(1, true, nowMs);
      skgStore.ingestRawFrame(
        JSON.stringify({ type: "synced", bucket: "ENTITY_STATES" }),
      );
      const getV1 = () =>
        skgStore.getCommandableVehicle(
          "boxbotix.bbops.robotics.uxs.vehicle.1",
        )!;
      const makeCtx = (): FleetFreshnessContext => ({
        telemetryStatus: "connected",
        skgStatus: "connected",
        skgSynced: true,
        nowMs,
      });

      // Finding 3: Initial 150ms unlocked reply -> 250ms retry -> 150ms locked reply,
      // with reconcileVehicle called every 50ms throughout!
      controller.reconcileVehicle(getV1(), makeCtx());
      expect(vehicleStatusCalls).toBe(1);
      expect(controller.signingMotionGateReason).toBe("status_pending");

      for (let step = 0; step < 2; step += 1) {
        nowMs += 50;
        perfMs += 50;
        vi.advanceTimersByTime(50);
        controller.reconcileVehicle(getV1(), makeCtx());
        expect(vehicleStatusCalls).toBe(1);
      }
      // At 150ms, first reply arrives unlocked and schedules 250ms retry.
      nowMs += 50;
      perfMs += 50;
      vi.advanceTimersByTime(50);
      await Promise.resolve();
      await Promise.resolve();
      expect(vehicleStatusCalls).toBe(1);
      expect(controller.signingMotionGateReason).toBe("clock_sync_unlocked");

      // Host locks while 250ms retry timer is waiting; 50ms reconciles MUST NOT start duplicate reads.
      hostClockLocked = true;
      for (let step = 0; step < 4; step += 1) {
        nowMs += 50;
        perfMs += 50;
        vi.advanceTimersByTime(50);
        controller.reconcileVehicle(getV1(), makeCtx());
        expect(vehicleStatusCalls).toBe(1);
      }
      // At +250ms from reply, retry fires second 150ms read; 50ms reconciles MUST NOT supersede it!
      nowMs += 50;
      perfMs += 50;
      vi.advanceTimersByTime(50);
      expect(vehicleStatusCalls).toBe(2);
      for (let step = 0; step < 2; step += 1) {
        nowMs += 50;
        perfMs += 50;
        vi.advanceTimersByTime(50);
        controller.reconcileVehicle(getV1(), makeCtx());
        expect(vehicleStatusCalls).toBe(2);
      }
      nowMs += 50;
      perfMs += 50;
      vi.advanceTimersByTime(50);
      await Promise.resolve();
      await Promise.resolve();
      expect(vehicleStatusCalls).toBe(2);
      expect(controller.signingMotionGateReason).toBeNull();

      // 6a: After host confirms locked (post non-heartbeat restore), engage teleop, then deliver a
      // newer fleet snapshot with clock_sync_locked=false (zero telemetry events) -> Rule 2 MUST gate
      // motion and release the engaged lease with zero stop!
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.1",
          payload: {
            sysid: 1,
            entity_id: getV1().id,
            domain: "rover",
            seq: 1,
            msg_id: 1,
            kind: "link_restored",
            reasons: ["link_restored"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "teleop-velocity",
            link_tier: "direct-bench",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: nowMs,
          },
        }),
      );
      // 150ms status reply with 50ms reconciles after link_restored recovers cleanly to null.
      for (let step = 0; step < 3; step += 1) {
        nowMs += 50;
        perfMs += 50;
        vi.advanceTimersByTime(50);
        await Promise.resolve();
        controller.reconcileVehicle(getV1(), makeCtx());
      }
      await Promise.resolve();
      expect(controller.signingMotionGateReason).toBeNull();
      expect(await controller.engageTeleop(getV1(), makeCtx())).toBe(true);
      expect(controller.engaged).toBe(true);

      // Newer fleet snapshot reports clock_sync_locked=false while host entry still says true:
      nowMs += 100;
      perfMs += 100;
      vi.setSystemTime(nowMs);
      putVehicle(2, false, nowMs);
      controller.reconcileVehicle(getV1(), makeCtx());
      await Promise.resolve();
      expect(controller.signingMotionGateReason).toBe("clock_sync_unlocked");
      expect(controller.engaged).toBe(false);
      expect(sentTeleops.at(-1)?.stop).toBe(true);
    } finally {
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  // spec: cop-ui / ControlPanel signed warmup countdown, clock-sync gating, and live signed browser E2E qualification
  it.each([
    { linkMode: "signed", authority: "direct-crsf-override" as const },
    { linkMode: "signed", authority: "mcu-failsafe" as const },
    { linkMode: "unsigned", authority: "direct-crsf-override" as const },
    { linkMode: "unsigned", authority: "mcu-failsafe" as const },
  ])(
    "preserves base preemption latch on $authority when P2 recovery snapshot is delivered first ($linkMode link)",
    async ({ linkMode, authority }) => {
      vi.useFakeTimers();
      let nowMs = Date.parse("2026-12-16T19:10:00.000Z");
      const perfMs = 90_000;
      vi.setSystemTime(nowMs);

      const telemetryStore = createTelemetryStore({ now: () => nowMs });
      const skgStore = createSkgStore({ now: () => nowMs });
      const isSigned = linkMode === "signed";

      const controller = createActuationController({
        telemetryStore,
        skgStore,
        now: () => nowMs,
        perfNow: () => perfMs,
        client: {
          async submitCommand() {
            throw new Error("unused");
          },
          async submitTeleop(req) {
            return {
              ok: true,
              result: {
                sysid: req.sysid,
                lease_active: !req.stop,
                expires_ms: nowMs + 240,
              },
            };
          },
          async getStatus() {
            return {
              ok: true,
              result: {
                signing_active: isSigned,
                holdoff_ms: 5000,
                server_now_ms: nowMs,
                vehicles: isSigned
                  ? [
                      {
                        sysid: 1,
                        signing_active: true,
                        clock_sync_locked: true,
                        link_lost: false,
                        holdoff_remaining_ms: 0,
                      },
                    ]
                  : [],
              },
            };
          },
        },
      });

      try {
        await Promise.resolve();
        await Promise.resolve();

        const putVehicle = (rev: number, obsMs: number) => {
          const obsIso = new Date(obsMs).toISOString();
          skgStore.ingestRawFrame(
            JSON.stringify({
              type: "put",
              bucket: "ENTITY_STATES",
              key: "boxbotix.bbops.robotics.uxs.vehicle.1",
              revision: rev,
              payload: buildVehicleStoredPayload(
                1,
                {
                  "uxs.domain.kind": "rover",
                  "uxs.authority.state": "companion-teleop",
                  "uxs.mode.companion": "teleop-velocity",
                  "uxs.link.tier": "direct-bench",
                  "uxs.health.armed": true,
                  "uxs.health.flags": {
                    clock_sync_locked: true,
                    teleop_deadman_clamped: false,
                    crsf_link_healthy: true,
                    companion_trunk_healthy: true,
                  },
                },
                {
                  org: "boxbotix",
                  platform: "bbops",
                  observedAt: obsIso,
                  updatedAt: obsIso,
                },
              ),
            }),
          );
        };
        putVehicle(1, nowMs);
        skgStore.ingestRawFrame(
          JSON.stringify({ type: "synced", bucket: "ENTITY_STATES" }),
        );
        const getV1 = () =>
          skgStore.getCommandableVehicle(
            "boxbotix.bbops.robotics.uxs.vehicle.1",
          )!;
        const makeCtx = (): FleetFreshnessContext => ({
          telemetryStatus: "connected",
          skgStatus: "connected",
          skgSynced: true,
          nowMs,
        });
        controller.reconcileVehicle(getV1(), makeCtx());
        await Promise.resolve();
        await Promise.resolve();

        expect(controller.signingActive).toBe(isSigned);
        expect(controller.signingMotionGateReason).toBeNull();
        expect(await controller.engageTeleop(getV1(), makeCtx())).toBe(true);
        expect(controller.engaged).toBe(true);

        // Deliver newer P2 recovery SKG snapshot FIRST (at nowMs + 200).
        const recoveryMs = nowMs + 200;
        putVehicle(2, recoveryMs);
        nowMs = recoveryMs;
        vi.setSystemTime(nowMs);
        controller.reconcileVehicle(getV1(), makeCtx());
        expect(controller.engaged).toBe(true);

        // Now deliver the older P1/P4 preemption event (timestamp = recoveryMs - 150 < recoveryMs):
        // Rule 7 MUST run the base preemption handler unchanged, latching preemption and disengaging!
        telemetryStore.ingestRawFrame(
          JSON.stringify({
            type: "data",
            subject: "bbops.telemetry.events.1",
            payload: {
              sysid: 1,
              entity_id: getV1().id,
              domain: "rover",
              seq: 2,
              msg_id: 0,
              kind: "heartbeat_edge",
              reasons: ["authority_changed"],
              armed: true,
              authority,
              companion_mode: "hold-position",
              link_tier: "direct-bench",
              flags: {
                clock_sync_locked: true,
                teleop_deadman_clamped: false,
                crsf_link_healthy: true,
                companion_trunk_healthy: true,
              },
              failsafes: authority === "mcu-failsafe" ? 1 : 0,
              timestamp: recoveryMs - 150,
            },
          }),
        );
        await Promise.resolve();

        expect(controller.engaged).toBe(false);
        expect(controller.preemptionLatch).not.toBeNull();
        expect(controller.preemptionLatch?.source).toBe(authority);
      } finally {
        controller.dispose();
        telemetryStore.disconnect();
        skgStore.disconnect();
        vi.useRealTimers();
      }
    },
  );

  // spec: cop-ui / ControlPanel signed warmup countdown, clock-sync gating, and live signed browser E2E qualification
  // spec: uxs-control / Lease-bound at-most-once #84 velocity teleop with LinkTier and authority safety gates
  it("aborts in-flight non-stop teleop fetches synchronously before stop=true across disengage, scoped disengage, preemption, clock unlock, lease expiry, and dispose without aborting stop requests", async () => {
    // 1) createControlClient forwards an explicit AbortSignal to fetchImpl and omits it when absent.
    const seenFetchSignals: Array<AbortSignal | undefined> = [];
    const httpClient = createControlClient({
      baseUrl: "http://127.0.0.1:8080",
      fetchImpl: (async (_input, init) => {
        seenFetchSignals.push(init?.signal ?? undefined);
        return new Response(
          JSON.stringify({
            ok: true,
            result: { sysid: 1, lease_active: true, expires_ms: 1000 },
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }) as typeof fetch,
    });
    const probeController = new AbortController();
    await httpClient.submitTeleop(
      { sysid: 1, frame: "local-ned", vx: 1, vy: 0, vz: 0, yaw_rate: 0 },
      { signal: probeController.signal },
    );
    await httpClient.submitTeleop({
      sysid: 1,
      frame: "local-ned",
      vx: 0,
      vy: 0,
      vz: 0,
      yaw_rate: 0,
      stop: true,
    });
    expect(seenFetchSignals).toEqual([probeController.signal, undefined]);

    // 2) Controller aborts the active session's non-stop signal BEFORE sending stop=true on every path.
    vi.useFakeTimers();
    let nowMs = Date.parse("2026-12-17T07:00:00.000Z");
    let perfMs = 90_000;
    vi.setSystemTime(nowMs);

    const telemetryStore = createTelemetryStore({ now: () => nowMs });
    const skgStore = createSkgStore({ now: () => nowMs });

    interface RecordedTeleopCall {
      readonly req: ControlTeleopRequest;
      readonly signal: AbortSignal | undefined;
      readonly prevNudgeAbortedBeforeStop: boolean | null;
    }
    const calls: RecordedTeleopCall[] = [];
    let lastNonStopSignal: AbortSignal | undefined;
    let holdNextNudge = false;

    const putVehicle = (rev: number, tsMs: number): void => {
      const obsIso = new Date(tsMs).toISOString();
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: "boxbotix.bbops.robotics.uxs.vehicle.1",
          revision: rev,
          payload: buildVehicleStoredPayload(
            1,
            {
              "uxs.domain.kind": "rover",
              "uxs.authority.state": "companion-teleop",
              "uxs.mode.companion": "teleop-velocity",
              "uxs.link.tier": "direct-bench",
              "uxs.health.armed": true,
              "uxs.health.flags": {
                clock_sync_locked: true,
                teleop_deadman_clamped: false,
                crsf_link_healthy: true,
                companion_trunk_healthy: true,
              },
            },
            {
              org: "boxbotix",
              platform: "bbops",
              observedAt: obsIso,
              updatedAt: obsIso,
            },
          ),
        }),
      );
    };

    const makeCtx = () => ({
      telemetryStatus: "connected" as const,
      skgStatus: "connected" as const,
      skgSynced: true,
      nowMs,
    });

    const controller = createActuationController({
      telemetryStore,
      skgStore,
      now: () => nowMs,
      perfNow: () => perfMs,
      client: {
        async submitCommand() {
          throw new Error("unused");
        },
        submitTeleop(req, opts) {
          const signal = opts?.signal;
          const prevNudgeAbortedBeforeStop = req.stop
            ? Boolean(lastNonStopSignal?.aborted)
            : null;
          calls.push({ req, signal, prevNudgeAbortedBeforeStop });
          if (!req.stop) {
            lastNonStopSignal = signal;
          }
          if (!req.engage && !req.stop && holdNextNudge) {
            holdNextNudge = false;
            return new Promise((resolve) => {
              signal?.addEventListener(
                "abort",
                () => {
                  resolve({
                    ok: false,
                    error: {
                      code: "network_error",
                      message: "aborted",
                      status: 0,
                    },
                  });
                },
                { once: true },
              );
            });
          }
          return Promise.resolve({
            ok: true,
            result: {
              sysid: req.sysid,
              lease_active: !req.stop,
              expires_ms: nowMs + 240,
            },
          });
        },
        getStatus() {
          return Promise.resolve({
            ok: true,
            result: {
              signing_active: true,
              holdoff_ms: 5000,
              server_now_ms: nowMs,
              vehicles: [
                {
                  sysid: 1,
                  signing_active: true,
                  clock_sync_locked: true,
                  link_lost: false,
                  holdoff_remaining_ms: 0,
                },
              ],
            },
          });
        },
      },
    });

    const getV1 = () => skgStore.commandableVehicles[0]!;
    putVehicle(1, nowMs);
    skgStore.ingestRawFrame(
      JSON.stringify({ type: "synced", bucket: "ENTITY_STATES" }),
    );
    let skgRev = 1;
    const engageAndStartInFlightNudge = async (): Promise<AbortSignal> => {
      skgRev += 1;
      putVehicle(skgRev, nowMs);
      controller.reconcileVehicle(getV1(), makeCtx());
      await Promise.resolve();
      await Promise.resolve();
      expect(await controller.engageTeleop(getV1(), makeCtx())).toBe(true);
      holdNextNudge = true;
      perfMs += 50;
      nowMs += 50;
      vi.setSystemTime(nowMs);
      vi.advanceTimersByTime(50);
      await Promise.resolve();
      expect(lastNonStopSignal).toBeDefined();
      expect(lastNonStopSignal!.aborted).toBe(false);
      return lastNonStopSignal!;
    };

    try {
      // Path A: explicit disengageTeleop() aborts in-flight nudge BEFORE sending stop=true (with no signal).
      const sigA = await engageAndStartInFlightNudge();
      await controller.disengageTeleop({ sendZero: true });
      expect(sigA.aborted).toBe(true);
      const stopA = calls.at(-1)!;
      expect(stopA.req.stop).toBe(true);
      expect(stopA.signal).toBeUndefined();
      expect(stopA.prevNudgeAbortedBeforeStop).toBe(true);
      expect(controller.lastError).toBeNull();

      // Path B: explicit scoped disengageTeleop({ session }) allocates a fresh non-aborted signal on re-engage and aborts before stop=true.
      const sigB = await engageAndStartInFlightNudge();
      expect(sigB).not.toBe(sigA);
      const sessionB = controller.engagedSession!;
      await controller.disengageTeleop({
        sendZero: true,
        sysid: 1,
        session: sessionB,
      });
      expect(sigB.aborted).toBe(true);
      const stopB = calls.at(-1)!;
      expect(stopB.req.stop).toBe(true);
      expect(stopB.signal).toBeUndefined();
      expect(stopB.prevNudgeAbortedBeforeStop).toBe(true);

      // Path C: P1 hardware preemption aborts in-flight non-stop nudge synchronously.
      const sigC = await engageAndStartInFlightNudge();
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.1",
          payload: {
            sysid: 1,
            entity_id: getV1().id,
            domain: "rover",
            seq: 10,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["authority_changed"],
            armed: true,
            authority: "direct-crsf-override",
            companion_mode: "hold-position",
            link_tier: "direct-bench",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: nowMs + 10,
          },
        }),
      );
      expect(sigC.aborted).toBe(true);
      expect(controller.engaged).toBe(false);

      // Restore P2 before Path D.
      nowMs += 20;
      perfMs += 20;
      vi.setSystemTime(nowMs);
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.1",
          payload: {
            sysid: 1,
            entity_id: getV1().id,
            domain: "rover",
            seq: 11,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["authority_changed"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "teleop-velocity",
            link_tier: "direct-bench",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: nowMs,
          },
        }),
      );

      // Path D: signed clock_sync_locked drop aborts in-flight nudge BEFORE sending stop=true.
      const sigD = await engageAndStartInFlightNudge();
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.1",
          payload: {
            sysid: 1,
            entity_id: getV1().id,
            domain: "rover",
            seq: 12,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["health_changed"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "teleop-velocity",
            link_tier: "direct-bench",
            flags: {
              clock_sync_locked: false,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: nowMs + 10,
          },
        }),
      );
      await Promise.resolve();
      expect(sigD.aborted).toBe(true);
      const stopD = calls.at(-1)!;
      expect(stopD.req.stop).toBe(true);
      expect(stopD.signal).toBeUndefined();
      expect(stopD.prevNudgeAbortedBeforeStop).toBe(true);

      // Restore clock_sync_locked before Path E.
      nowMs += 20;
      perfMs += 20;
      vi.setSystemTime(nowMs);
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.1",
          payload: {
            sysid: 1,
            entity_id: getV1().id,
            domain: "rover",
            seq: 13,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["health_changed"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "teleop-velocity",
            link_tier: "direct-bench",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: nowMs,
          },
        }),
      );
      await controller.refreshSigningStatus(1);
      await Promise.resolve();

      // Path E: lease expiry (expireConfirmedLeaseLocal) aborts in-flight renewal.
      const sigE = await engageAndStartInFlightNudge();
      perfMs += 300;
      nowMs += 300;
      vi.setSystemTime(nowMs);
      vi.advanceTimersByTime(300);
      await Promise.resolve();
      expect(sigE.aborted).toBe(true);
      expect(controller.engaged).toBe(false);

      // Path F: dispose() while engaged aborts in-flight nudge BEFORE sending stop=true.
      const sigF = await engageAndStartInFlightNudge();
      controller.dispose();
      expect(sigF.aborted).toBe(true);
      const stopF = calls.at(-1)!;
      expect(stopF.req.stop).toBe(true);
      expect(stopF.signal).toBeUndefined();
      expect(stopF.prevNudgeAbortedBeforeStop).toBe(true);
    } finally {
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Gapless ENTITY_STATES SKG store, external contact separation, and GraphQL client
  // spec: uxs-control / Pin-on-admission MAVLink v2 UDP command egress and 1 Hz GCS liveness
  it("isolates simultaneous sysid=1 vehicles on distinct endpoints across SKG, FleetFilmstrip, TelemetryTraceBook, ControlPanel, and vehicle_id-scoped /control/* calls", async () => {
    vi.useFakeTimers();
    let nowMs = Date.parse("2026-11-24T11:00:00.500Z");
    let perfMs = 1_000;
    vi.setSystemTime(nowMs);

    const ws1Rig = new MockWebSocketRig();
    const ws2Rig = new MockWebSocketRig();
    const telemetryStore = createTelemetryStore({
      url: "ws://127.0.0.1:8081/ws",
      now: () => nowMs,
      createSocket: ws1Rig.createSocket,
    });
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8080/ws",
      now: () => nowMs,
      createSocket: ws2Rig.createSocket,
    });
    telemetryStore.connect();
    skgStore.connect();
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();

    const traceBook = new TelemetryTraceBook(16);
    const detachTraces = traceBook.attach(telemetryStore, (sysid, vkey) =>
      lookupMeasuredSysStatus(skgStore, vkey ?? sysid),
    );

    const keyA = "v4-127-0-0-1-p14561-s1";
    const keyB = "v4-127-0-0-1-p14562-s1";
    const payloadA = buildVehicleStoredPayload(
      1,
      {
        "uxs.domain.kind": "quadcopter",
        "uxs.link.tier": "sitl-local",
        "uxs.health.rttus": 310,
        "dc.terms.title": "Alpha-1",
      },
      {
        org: "boxbotix",
        platform: "bbops",
        endpoint: "127.0.0.1:14561",
        observedAt: "2026-11-24T11:00:00.450Z",
        hasSysStatus: true,
      },
    );
    const payloadB = buildVehicleStoredPayload(
      1,
      {
        "uxs.domain.kind": "rover",
        "uxs.link.tier": "sitl-local",
        "uxs.health.rttus": 940,
        "dc.terms.title": "Bravo-1",
      },
      {
        org: "boxbotix",
        platform: "bbops",
        endpoint: "127.0.0.1:14562",
        observedAt: "2026-11-24T11:00:00.450Z",
        hasSysStatus: true,
      },
    );

    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: payloadA.id,
        revision: 1,
        payload: payloadA,
      }),
    );
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: payloadB.id,
        revision: 2,
        payload: payloadB,
      }),
    );
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
      }),
    );

    expect(skgStore.commandableVehicles).toHaveLength(2);
    const vehicleA = skgStore.getCommandableVehicle(payloadA.id)!;
    const vehicleB = skgStore.getCommandableVehicle(payloadB.id)!;
    expect(vehicleA.vehicleKey).toBe(keyA);
    expect(vehicleA.endpoint).toBe("127.0.0.1:14561");
    expect(vehicleB.vehicleKey).toBe(keyB);
    expect(vehicleB.endpoint).toBe("127.0.0.1:14562");

    // Stream WS1 kinematics for both endpoints and verify TelemetryTraceBook isolation.
    ws1Rig.latest.serverMessage(
      JSON.stringify({
        type: "data",
        subject: `bbops.telemetry.${keyA}`,
        timestamp: nowMs,
        payload: {
          vehicle_key: keyA,
          endpoint: "127.0.0.1:14561",
          sysid: 1,
          domain: "quadcopter",
          seq: 1,
          msg_id: 32,
          quat_wxyz: [1, 0, 0, 0],
          has_attitude: true,
          body_rates: [0.1, 0, 0],
          ned_xyz: [1, 2, -5],
          has_local_pos: true,
          ned_vel: [0, 0, 0],
          lat_lon_alt: [37.7749, -122.4194, 15],
          has_global_pos: true,
          hdg_deg: 90,
          has_heading: true,
          timestamp: nowMs,
        },
      }),
    );
    ws1Rig.latest.serverMessage(
      JSON.stringify({
        type: "data",
        subject: `bbops.telemetry.${keyB}`,
        timestamp: nowMs,
        payload: {
          vehicle_key: keyB,
          endpoint: "127.0.0.1:14562",
          sysid: 1,
          domain: "rover",
          seq: 1,
          msg_id: 32,
          quat_wxyz: [1, 0, 0, 0],
          has_attitude: true,
          body_rates: [0, 0, 0.4],
          ned_xyz: [20, -10, 0],
          has_local_pos: true,
          ned_vel: [1.5, 0, 0],
          lat_lon_alt: [37.7755, -122.418, 2],
          has_global_pos: true,
          hdg_deg: 180,
          has_heading: true,
          timestamp: nowMs,
        },
      }),
    );

    expect(lookupMeasuredSysStatus(skgStore, 1)).toBeNull();
    expect(traceBook.getBuffer(1)).toBeUndefined();
    expect(traceBook.getBuffer(keyA)?.toChronologicalSamples()[0]?.rttUs).toBe(
      310,
    );
    expect(traceBook.getBuffer(keyB)?.toChronologicalSamples()[0]?.rttUs).toBe(
      940,
    );

    // FleetFilmstrip disambiguates duplicate-sysid secondary labels with host:port.
    const filmstrip = buildFilmstripItems(
      skgStore.commandableVehicles,
      skgStore.externalContacts,
      skgStore.entities.values(),
      {
        telemetryStatus: telemetryStore.status,
        getTelemetryLinkByKey: (vkey: string) =>
          telemetryStore.getLinkState(vkey),
        skgStatus: skgStore.status,
        skgSynced: skgStore.synced,
        nowMs,
      },
    );
    expect(filmstrip).toHaveLength(2);
    expect(
      filmstrip.find((item) => item.entityId === payloadA.id)?.secondaryLabel,
    ).toContain("127.0.0.1:14561");
    expect(
      filmstrip.find((item) => item.entityId === payloadB.id)?.secondaryLabel,
    ).toContain("127.0.0.1:14562");

    // Exercise createControlClient + createActuationController + ControlPanel across vehicleA and vehicleB.
    const httpCalls: Array<{
      method: string;
      url: string;
      body?: Record<string, unknown>;
    }> = [];
    const fetchStub = (async (
      input: RequestInfo | URL,
      init?: RequestInit,
    ): Promise<Response> => {
      const url = String(input);
      const method = init?.method ?? "GET";
      const body =
        typeof init?.body === "string"
          ? (JSON.parse(init.body) as Record<string, unknown>)
          : undefined;
      httpCalls.push({ method, url, ...(body !== undefined ? { body } : {}) });

      if (url.includes("/control/status")) {
        return new Response(
          JSON.stringify({
            ok: true,
            result: {
              signing_active: true,
              holdoff_ms: 5000,
              server_now_ms: nowMs,
              vehicles: [
                {
                  vehicle_id: keyA,
                  entity_id: payloadA.id,
                  endpoint: "127.0.0.1:14561",
                  sysid: 1,
                  signing_active: true,
                  clock_sync_locked: true,
                  link_lost: false,
                  holdoff_remaining_ms: 0,
                },
                {
                  vehicle_id: keyB,
                  entity_id: payloadB.id,
                  endpoint: "127.0.0.1:14562",
                  sysid: 1,
                  signing_active: true,
                  clock_sync_locked: true,
                  link_lost: false,
                  holdoff_remaining_ms: 0,
                },
              ],
            },
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.endsWith("/control/teleop")) {
        return new Response(
          JSON.stringify({
            ok: true,
            result: {
              sysid: 1,
              vehicle_id: body?.vehicle_id,
              lease_active: body?.stop !== true,
              expires_ms: nowMs + 240,
            },
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      const cmdVehicleId = String(body?.vehicle_id ?? "");
      const cmdSuffix = cmdVehicleId === keyA ? "nbootac1" : "nbootbc1";
      return new Response(
        JSON.stringify({
          ok: true,
          result: {
            command_id: `boxbotix.bbops.robotics.uxs.command.s1t100${cmdSuffix}`,
            sysid: 1,
            vehicle_id: cmdVehicleId,
            cmd_id: 17,
            action: String(body?.action ?? "hold-position"),
            phase: "confirmed",
            ack_result: 0,
            detail: `accepted:${cmdVehicleId}`,
            issued_ms: nowMs,
          },
        }),
        { status: 200, headers: { "Content-Type": "application/json" } },
      );
    }) as typeof fetch;

    const client = createControlClient({
      baseUrl: "http://127.0.0.1:8080",
      fetchImpl: fetchStub,
    });
    const controller = createActuationController({
      telemetryStore,
      skgStore,
      client,
      now: () => nowMs,
      perfNow: () => perfMs,
    });

    const viewportStore = createViewportStore();
    viewportStore.selectEntity(payloadA.id);
    const host = document.createElement("div");
    document.body.appendChild(host);
    const mounted = mount(ControlPanel, {
      target: host,
      props: {
        get vehicle() {
          return skgStore.getCommandableVehicle(
            viewportStore.selectedEntityId ?? payloadA.id,
          )!;
        },
        telemetryStore,
        skgStore,
        controller,
        now: () => nowMs,
      },
    });

    try {
      flushSync();
      await tick();
      await vi.advanceTimersByTimeAsync(0);
      flushSync();

      const panelEl = host.querySelector('[data-testid="control-panel"]');
      expect(panelEl?.getAttribute("data-vehicle-key")).toBe(keyA);
      await controller.refreshSigningStatus(keyA);
      expect(
        httpCalls.some((c) =>
          c.url.includes(`/control/status?vehicle_id=${keyA}&sysid=1`),
        ),
      ).toBe(true);

      // Engage teleop on vehicleA -> must send vehicle_id: keyA.
      const engagedA = await controller.engageTeleop(vehicleA);
      expect(engagedA).toBe(true);
      expect(controller.engaged).toBe(true);
      expect(controller.engagedVehicleKey).toBe(keyA);
      const engageCallA = httpCalls.find(
        (c) => c.url.endsWith("/control/teleop") && c.body?.engage === true,
      );
      expect(engageCallA?.body?.vehicle_id).toBe(keyA);

      // Switch ControlPanel directly from vehicleA (sysid=1) to vehicleB (sysid=1):
      // must disengage vehicleA with stop:true targeting keyA and reconcile keyB!
      viewportStore.selectEntity(payloadB.id);
      flushSync();
      await tick();
      await vi.advanceTimersByTimeAsync(0);
      flushSync();

      expect(controller.activeVehicleKey).toBe(keyB);
      expect(controller.engaged).toBe(false);
      expect(panelEl?.getAttribute("data-vehicle-key")).toBe(keyB);
      await controller.refreshSigningStatus(keyB);
      const stopCallA = httpCalls.find(
        (c) => c.url.endsWith("/control/teleop") && c.body?.stop === true,
      );
      expect(stopCallA?.body?.vehicle_id).toBe(keyA);
      expect(
        httpCalls.some((c) =>
          c.url.includes(`/control/status?vehicle_id=${keyB}&sysid=1`),
        ),
      ).toBe(true);

      // Ingest two uxs.command entities in ENTITY_STATES targeting payloadA.id vs payloadB.id.
      const cmdIdA = "boxbotix.bbops.robotics.uxs.command.s1t200nbootac1";
      const cmdIdB = "boxbotix.bbops.robotics.uxs.command.s1t300nbootbc1";
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: cmdIdA,
          revision: 10,
          payload: {
            id: cmdIdA,
            updated_at: "2026-11-24T11:00:01.000Z",
            triples: [
              makeTriple(cmdIdA, "uxs.command.sysid", 1),
              makeTriple(cmdIdA, "uxs.command.target", payloadA.id),
              makeTriple(cmdIdA, "uxs.command.peer", "127.0.0.1:14561"),
              makeTriple(cmdIdA, "uxs.command.cmdid", 17),
              makeTriple(cmdIdA, "uxs.command.action", "hold-position"),
              makeTriple(cmdIdA, "uxs.command.phase", "confirmed"),
              makeTriple(cmdIdA, "uxs.command.ackresult", 0),
              makeTriple(cmdIdA, "uxs.command.detail", "alpha-hold"),
              makeTriple(cmdIdA, "uxs.command.issuedms", nowMs + 100),
              makeTriple(cmdIdA, "uxs.command.updatedms", nowMs + 120),
            ],
          },
        }),
      );
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: cmdIdB,
          revision: 11,
          payload: {
            id: cmdIdB,
            updated_at: "2026-11-24T11:00:02.000Z",
            triples: [
              makeTriple(cmdIdB, "uxs.command.sysid", 1),
              makeTriple(cmdIdB, "uxs.command.target", payloadB.id),
              makeTriple(cmdIdB, "uxs.command.peer", "127.0.0.1:14562"),
              makeTriple(cmdIdB, "uxs.command.cmdid", 176),
              makeTriple(cmdIdB, "uxs.command.action", "mode-autonomous"),
              makeTriple(cmdIdB, "uxs.command.phase", "rejected"),
              makeTriple(cmdIdB, "uxs.command.ackresult", 4),
              makeTriple(cmdIdB, "uxs.command.detail", "bravo-rejected"),
              makeTriple(cmdIdB, "uxs.command.issuedms", nowMs + 200),
              makeTriple(cmdIdB, "uxs.command.updatedms", nowMs + 220),
            ],
          },
        }),
      );
      flushSync();

      // Even though cmdIdB has a newer issuedMs (nowMs + 200 > nowMs + 100),
      // querying vehicleA MUST return cmdIdA and querying vehicleB MUST return cmdIdB!
      expect(
        extractLatestVehicleCommand(skgStore.entities.values(), payloadA.id)
          ?.id,
      ).toBe(cmdIdA);
      expect(
        extractLatestVehicleCommand(skgStore.entities.values(), payloadB.id)
          ?.id,
      ).toBe(cmdIdB);
      expect(controller.latestCommand?.id).toBe(cmdIdB);
      expect(
        host
          .querySelector('[data-testid="control-command-status"]')
          ?.getAttribute("data-command-id"),
      ).toBe(cmdIdB);

      // Reactive A -> B -> A selection switching WITHOUT any new SKG ENTITY_STATES put frames:
      // switching back to vehicleA must immediately re-project cmdIdA, then switching to vehicleB
      // must re-project cmdIdB, and back to vehicleA must re-project cmdIdA!
      viewportStore.selectEntity(payloadA.id);
      flushSync();
      await tick();
      flushSync();
      expect(controller.activeVehicleKey).toBe(keyA);
      expect(controller.latestCommand?.id).toBe(cmdIdA);
      expect(
        host
          .querySelector('[data-testid="control-command-status"]')
          ?.getAttribute("data-command-id"),
      ).toBe(cmdIdA);

      viewportStore.selectEntity(payloadB.id);
      flushSync();
      await tick();
      flushSync();
      expect(controller.activeVehicleKey).toBe(keyB);
      expect(controller.latestCommand?.id).toBe(cmdIdB);
      expect(
        host
          .querySelector('[data-testid="control-command-status"]')
          ?.getAttribute("data-command-id"),
      ).toBe(cmdIdB);

      viewportStore.selectEntity(payloadA.id);
      flushSync();
      await tick();
      flushSync();
      expect(controller.activeVehicleKey).toBe(keyA);
      expect(controller.latestCommand?.id).toBe(cmdIdA);

      // Dispatch optimistic discrete commands on vehicleA and vehicleB (no SKG put needed)
      // and verify A -> B -> A switching also switches optimistic command projection immediately.
      nowMs += 20;
      const cmdRespA = await controller.sendDiscreteCommand(
        vehicleA,
        "hold-position",
      );
      expect(cmdRespA.ok).toBe(true);
      const optCmdIdA = cmdRespA.ok ? cmdRespA.result.command_id : "";
      expect(controller.latestCommand?.id).toBe(optCmdIdA);

      viewportStore.selectEntity(payloadB.id);
      flushSync();
      await tick();
      flushSync();
      nowMs += 20;
      const cmdRespB = await controller.sendDiscreteCommand(
        vehicleB,
        "hold-position",
      );
      expect(cmdRespB.ok).toBe(true);
      const optCmdIdB = cmdRespB.ok ? cmdRespB.result.command_id : "";
      expect(optCmdIdB).not.toBe(optCmdIdA);
      const discreteCallB = httpCalls.find(
        (c) =>
          c.url.endsWith("/control/command") && c.body?.vehicle_id === keyB,
      );
      expect(discreteCallB?.body?.vehicle_id).toBe(keyB);
      expect(controller.latestCommand?.id).toBe(optCmdIdB);

      // Switch B -> A -> B with both optimistic records cached and zero SKG puts:
      viewportStore.selectEntity(payloadA.id);
      flushSync();
      await tick();
      flushSync();
      expect(controller.latestCommand?.id).toBe(optCmdIdA);
      expect(
        host
          .querySelector('[data-testid="control-command-status"]')
          ?.getAttribute("data-command-id"),
      ).toBe(optCmdIdA);

      viewportStore.selectEntity(payloadB.id);
      flushSync();
      await tick();
      flushSync();
      expect(controller.latestCommand?.id).toBe(optCmdIdB);
      expect(
        host
          .querySelector('[data-testid="control-command-status"]')
          ?.getAttribute("data-command-id"),
      ).toBe(optCmdIdB);

      // Hardware preemption on vehicleA must latch preemption on keyA WITHOUT preempting engaged teleop on vehicleB!
      await controller.refreshSigningStatus(keyB);
      const engagedB = await controller.engageTeleop(vehicleB);
      expect(engagedB).toBe(true);
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: `bbops.telemetry.events.${keyA}`,
          timestamp: nowMs + 300,
          payload: {
            vehicle_key: keyA,
            endpoint: "127.0.0.1:14561",
            sysid: 1,
            entity_id: payloadA.id,
            domain: "quadcopter",
            seq: 9,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["authority_changed"],
            armed: true,
            authority: "direct-crsf-override",
            prev_authority: "companion-teleop",
            companion_mode: "teleop-velocity",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: nowMs + 300,
          },
        }),
      );
      expect(controller.engaged).toBe(true);
      expect(controller.engagedVehicleKey).toBe(keyB);
      expect(controller.preemptionLatch).toBeNull();
    } finally {
      unmount(mounted);
      host.remove();
      detachTraces();
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  it("engages re-admitted SKG-only vehicle synchronously on one click with zero status requests and succeeds again after 257 unchanged heartbeats", async () => {
    vi.useFakeTimers();
    let nowMs = Date.parse("2026-12-23T15:00:00.000Z");
    let perfMs = 5_000;
    const ws1Rig = new MockWebSocketRig();
    const ws2Rig = new MockWebSocketRig();
    const telemetryStore = createTelemetryStore({
      url: "ws://127.0.0.1:8081/ws/telemetry",
      maxVehicles: 4,
      now: () => nowMs,
      createSocket: ws1Rig.createSocket,
    });
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8082/ws/skg",
      now: () => nowMs,
      createSocket: ws2Rig.createSocket,
    });
    telemetryStore.connect();
    skgStore.connect();
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();
    ws2Rig.latest.serverMessage(
      JSON.stringify({ type: "synced", bucket: "ENTITY_STATES", revision: 1 }),
    );

    const key0 = "v4-127-0-0-1-p30000-s1";
    const entity0 = `boxbotix.bbops.robotics.uxs.vehicle.${key0}`;
    const evictedHbObsFloorMs = nowMs - 4_000;
    const serverIncarnation = "t-host:g514";
    const serverEpoch = 1;
    // Host-faithful 256-entry observation ring for re-admitted post-eviction session.
    const obsHistory: Array<{ rev: number; epoch: number; obsMs: number }> = [];
    let nextServerRev = 1026;
    const recordServerHeartbeat = (hbMs: number) => {
      obsHistory.push({ rev: nextServerRev, epoch: serverEpoch, obsMs: hbMs });
      nextServerRev += 1;
      while (obsHistory.length > 256) {
        obsHistory.shift();
      }
    };
    recordServerHeartbeat(nowMs);

    let statusRequests = 0;
    const teleopBodies: Array<Record<string, unknown>> = [];

    const fetchStub: typeof fetch = (async (input, init) => {
      const url = String(input);
      if (url.includes("/control/status")) {
        statusRequests += 1;
        return new Response(
          JSON.stringify({
            ok: true,
            result: {
              signing_active: false,
              holdoff_ms: 5000,
              server_now_ms: nowMs,
              vehicles: [
                {
                  vehicle_id: key0,
                  entity_id: entity0,
                  endpoint: "127.0.0.1:30000",
                  sysid: 1,
                  signing_active: false,
                  clock_sync_locked: true,
                  link_lost: false,
                  holdoff_remaining_ms: 0,
                },
              ],
            },
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      const body = JSON.parse(String(init?.body ?? "{}")) as Record<
        string,
        unknown
      >;
      teleopBodies.push(body);
      if (body.stop === true) {
        return new Response(
          JSON.stringify({
            ok: true,
            result: { sysid: 1, vehicle_id: key0, lease_active: false },
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (body.engage === true) {
        const reqInc =
          typeof body.authority_incarnation === "string"
            ? body.authority_incarnation
            : "";
        const reqEpoch =
          typeof body.authority_epoch === "number" ? body.authority_epoch : 0;
        const reqRev =
          typeof body.observation_rev === "number" ? body.observation_rev : 0;
        const reqMs =
          typeof body.observed_ms === "number" ? body.observed_ms : 0;

        if (reqInc !== "" && reqInc !== serverIncarnation) {
          return new Response(
            JSON.stringify({
              ok: false,
              error: {
                code: "teleop_not_engaged",
                message: "authority_incarnation mismatch",
              },
            }),
            { status: 409, headers: { "Content-Type": "application/json" } },
          );
        }
        let resolvedRev = 0;
        if (reqRev > 0 || reqMs > 0) {
          const matched =
            reqRev > 0
              ? obsHistory.find(
                  (e) =>
                    e.rev === reqRev &&
                    (reqEpoch === 0 || e.epoch === reqEpoch) &&
                    (reqMs <= 0 || e.obsMs === reqMs),
                )
              : obsHistory.find(
                  (e) =>
                    e.obsMs === reqMs &&
                    (reqEpoch === 0 || e.epoch === reqEpoch),
                );
          if (!matched) {
            return new Response(
              JSON.stringify({
                ok: false,
                error: {
                  code: "teleop_not_engaged",
                  message:
                    "teleop observation does not match current 256-entry session history",
                },
              }),
              { status: 409, headers: { "Content-Type": "application/json" } },
            );
          }
          resolvedRev = matched.rev;
        }
        if (reqEpoch > 0 && reqEpoch !== serverEpoch) {
          return new Response(
            JSON.stringify({
              ok: false,
              error: {
                code: "teleop_not_engaged",
                message: "authority_epoch mismatch",
              },
            }),
            { status: 409, headers: { "Content-Type": "application/json" } },
          );
        }
        const hasIncEvidence = reqInc === serverIncarnation;
        const hasRevEvidence = reqRev > 0 && resolvedRev > 0;
        const hasMsEvidence =
          reqMs > 0 && resolvedRev > 0 && reqMs > evictedHbObsFloorMs;
        if (!hasIncEvidence && !hasRevEvidence && !hasMsEvidence) {
          return new Response(
            JSON.stringify({
              ok: false,
              error: {
                code: "teleop_not_engaged",
                message:
                  "post-eviction engage requires matching authority_incarnation, observation_rev, or post-eviction observed_ms",
              },
            }),
            { status: 409, headers: { "Content-Type": "application/json" } },
          );
        }
      }
      return new Response(
        JSON.stringify({
          ok: true,
          result: {
            sysid: 1,
            vehicle_id: key0,
            lease_active: true,
            expires_ms: nowMs + 240,
          },
        }),
        { status: 200, headers: { "Content-Type": "application/json" } },
      );
    }) as typeof fetch;

    const client = createControlClient({
      baseUrl: "http://127.0.0.1:8080",
      fetchImpl: fetchStub,
    });
    const controller = createActuationController({
      telemetryStore,
      skgStore,
      client,
      now: () => nowMs,
      perfNow: () => perfMs,
    });

    // Settle the single unfiltered startup GET /control/status read before selecting any vehicle.
    await vi.advanceTimersByTimeAsync(0);
    expect(statusRequests).toBe(1);

    const putVehicleSnapshot = (isoNow: string, rev: number) => {
      const snap = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
        },
        {
          org: "boxbotix",
          platform: "bbops",
          endpoint: "127.0.0.1:30000",
          observedAt: isoNow,
        },
      );
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: entity0,
          revision: rev,
          payload: snap,
        }),
      );
    };
    putVehicleSnapshot(new Date(nowMs).toISOString(), 2);

    const host = document.createElement("div");
    document.body.appendChild(host);
    const mounted = mount(ControlPanel, {
      target: host,
      props: {
        get vehicle() {
          return skgStore.getCommandableVehicle(entity0)!;
        },
        telemetryStore,
        skgStore,
        controller,
        now: () => nowMs,
      },
    });

    try {
      flushSync();
      await tick();
      await vi.advanceTimersByTimeAsync(0);
      flushSync();

      const statusBeforeFirstClick = statusRequests;
      const veh0 = skgStore.getCommandableVehicle(entity0)!;

      // 1) Re-admitted vehicle, SKG row only, no transition: one click engages synchronously, with ZERO status requests!
      const teleopBeforeFirstClick = teleopBodies.length;
      const engagePromise1 = controller.engageTeleop(veh0);
      // Synchronous dispatch: POST /control/teleop is already in flight before any microtask turn!
      expect(teleopBodies).toHaveLength(teleopBeforeFirstClick + 1);
      expect(await engagePromise1).toBe(true);
      expect(controller.engaged).toBe(true);
      expect(controller.engagedVehicleKey).toBe(key0);
      expect(statusRequests).toBe(statusBeforeFirstClick);
      expect(teleopBodies.at(-1)).toEqual({
        sysid: 1,
        vehicle_id: key0,
        session: expect.any(String),
        seq: 1,
        frame: "local-ned",
        vx: 0,
        vy: 0,
        vz: 0,
        yaw_rate: 0,
        engage: true,
        observed_ms: nowMs,
      });

      // 2) Disengage, advance 257 unchanged heartbeats (aging rev 1026 out of the 256-entry ring), update SKG snapshot, and engage again!
      await controller.disengageTeleop({ sendZero: true });
      for (let i = 1; i <= 257; i += 1) {
        nowMs += 1_000;
        perfMs += 1_000;
        recordServerHeartbeat(nowMs);
      }
      putVehicleSnapshot(new Date(nowMs).toISOString(), 3);
      flushSync();

      const statusBeforeSecondClick = statusRequests;
      const teleopBeforeSecondClick = teleopBodies.length;
      const engagePromise2 = controller.engageTeleop(
        skgStore.getCommandableVehicle(entity0)!,
      );
      expect(teleopBodies).toHaveLength(teleopBeforeSecondClick + 1);
      expect(await engagePromise2).toBe(true);
      expect(controller.engaged).toBe(true);
      expect(controller.engagedVehicleKey).toBe(key0);
      expect(statusRequests).toBe(statusBeforeSecondClick);
      expect(teleopBodies.at(-1)).toMatchObject({
        vehicle_id: key0,
        engage: true,
        observed_ms: nowMs,
      });
      expect(teleopBodies.at(-1)).not.toHaveProperty("observation_rev");
    } finally {
      unmount(mounted);
      host.remove();
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  it("cancels in-flight click engage on override-then-recovery and on window blur with zero further engage requests until a fresh click", async () => {
    vi.useFakeTimers();
    let nowMs = Date.parse("2026-12-23T15:30:00.000Z");
    let perfMs = 8_000;
    const ws1Rig = new MockWebSocketRig();
    const ws2Rig = new MockWebSocketRig();
    const telemetryStore = createTelemetryStore({
      url: "ws://127.0.0.1:8081/ws/telemetry",
      now: () => nowMs,
      createSocket: ws1Rig.createSocket,
    });
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8082/ws/skg",
      now: () => nowMs,
      createSocket: ws2Rig.createSocket,
    });
    telemetryStore.connect();
    skgStore.connect();
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();
    ws2Rig.latest.serverMessage(
      JSON.stringify({ type: "synced", bucket: "ENTITY_STATES", revision: 1 }),
    );

    const key0 = "v4-127-0-0-1-p30010-s1";
    const entity0 = `boxbotix.bbops.robotics.uxs.vehicle.${key0}`;
    let pauseEngagePost = false;
    const pausedEngage: { release: (() => void) | null } = { release: null };
    const flushPausedEngage = () => {
      const fn = pausedEngage.release;
      pausedEngage.release = null;
      fn?.();
    };
    let engagePosts = 0;

    const fetchStub: typeof fetch = (async (input, init) => {
      const url = String(input);
      if (url.includes("/control/status")) {
        return new Response(
          JSON.stringify({
            ok: true,
            result: {
              signing_active: false,
              holdoff_ms: 5000,
              server_now_ms: nowMs,
              vehicles: [],
            },
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      const body = JSON.parse(String(init?.body ?? "{}")) as Record<
        string,
        unknown
      >;
      if (body.stop === true) {
        return new Response(
          JSON.stringify({
            ok: true,
            result: { sysid: 1, vehicle_id: key0, lease_active: false },
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (body.engage === true) {
        engagePosts += 1;
        if (pauseEngagePost) {
          await new Promise<void>((resolve, reject) => {
            const onAbort = () =>
              reject(new DOMException("Aborted", "AbortError"));
            if (init?.signal?.aborted) {
              onAbort();
              return;
            }
            init?.signal?.addEventListener("abort", onAbort, { once: true });
            pausedEngage.release = () => {
              init?.signal?.removeEventListener("abort", onAbort);
              resolve();
            };
          });
        }
      }
      return new Response(
        JSON.stringify({
          ok: true,
          result: {
            sysid: 1,
            vehicle_id: key0,
            lease_active: true,
            expires_ms: nowMs + 240,
          },
        }),
        { status: 200, headers: { "Content-Type": "application/json" } },
      );
    }) as typeof fetch;

    const controller = createActuationController({
      telemetryStore,
      skgStore,
      client: createControlClient({
        baseUrl: "http://127.0.0.1:8080",
        fetchImpl: fetchStub,
      }),
      now: () => nowMs,
      perfNow: () => perfMs,
    });
    await vi.advanceTimersByTimeAsync(0);

    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: entity0,
        revision: 2,
        payload: buildVehicleStoredPayload(
          1,
          {
            "uxs.domain.kind": "quadcopter",
            "uxs.authority.state": "companion-teleop",
            "uxs.mode.companion": "teleop-velocity",
            "uxs.link.tier": "sitl-local",
            "uxs.health.armed": true,
          },
          {
            org: "boxbotix",
            platform: "bbops",
            endpoint: "127.0.0.1:30010",
            observedAt: new Date(nowMs).toISOString(),
          },
        ),
      }),
    );

    const host = document.createElement("div");
    document.body.appendChild(host);
    const mounted = mount(ControlPanel, {
      target: host,
      props: {
        get vehicle() {
          return skgStore.getCommandableVehicle(entity0)!;
        },
        telemetryStore,
        skgStore,
        controller,
        now: () => nowMs,
      },
    });

    const emitAuthorityEdge = (
      seq: number,
      authority: "direct-crsf-override" | "companion-teleop",
      prevAuthority: "companion-teleop" | "direct-crsf-override",
      epoch: number,
      rev: number,
      ts: number,
    ) => {
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: `bbops.telemetry.events.${key0}`,
          timestamp: ts,
          payload: {
            vehicle_key: key0,
            endpoint: "127.0.0.1:30010",
            sysid: 1,
            entity_id: entity0,
            domain: "quadcopter",
            seq,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["authority_changed"],
            armed: true,
            authority,
            prev_authority: prevAuthority,
            authority_incarnation: "t-host:g514",
            authority_epoch: epoch,
            observation_rev: rev,
            companion_mode: "teleop-velocity",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: ts,
          },
        }),
      );
    };

    try {
      flushSync();
      await tick();
      await vi.advanceTimersByTimeAsync(0);
      flushSync();

      // Case 1: Click Engage, then direct-crsf-override followed by companion-teleop recovery while click is in flight.
      pauseEngagePost = true;
      const pendingClick1 = controller.engageTeleop(
        skgStore.getCommandableVehicle(entity0)!,
      );
      expect(engagePosts).toBe(1);

      nowMs += 20;
      perfMs += 20;
      emitAuthorityEdge(
        2,
        "direct-crsf-override",
        "companion-teleop",
        2,
        1027,
        nowMs,
      );
      nowMs += 20;
      perfMs += 20;
      emitAuthorityEdge(
        3,
        "companion-teleop",
        "direct-crsf-override",
        3,
        1028,
        nowMs,
      );
      flushPausedEngage();
      expect(await pendingClick1).toBe(false);
      await vi.advanceTimersByTimeAsync(300);
      expect(controller.engaged).toBe(false);
      expect(controller.preemptionLatch?.source).toBe("direct-crsf-override");
      // Zero further engage requests until a fresh click!
      expect(engagePosts).toBe(1);

      pauseEngagePost = false;
      expect(
        await controller.engageTeleop(skgStore.getCommandableVehicle(entity0)!),
      ).toBe(true);
      expect(engagePosts).toBe(2);
      expect(controller.engaged).toBe(true);
      expect(controller.preemptionLatch).toBeNull();
      await controller.disengageTeleop({ sendZero: true });

      // Case 2: Click Engage, then window blur while click is in flight -> zero further engage requests until a fresh click!
      pauseEngagePost = true;
      const pendingClick2 = controller.engageTeleop(
        skgStore.getCommandableVehicle(entity0)!,
      );
      expect(engagePosts).toBe(3);
      window.dispatchEvent(new Event("blur"));
      flushPausedEngage();
      expect(await pendingClick2).toBe(false);
      await vi.advanceTimersByTimeAsync(300);
      expect(controller.engaged).toBe(false);
      expect(engagePosts).toBe(3);

      pauseEngagePost = false;
      expect(
        await controller.engageTeleop(skgStore.getCommandableVehicle(entity0)!),
      ).toBe(true);
      expect(engagePosts).toBe(4);
      expect(controller.engaged).toBe(true);
    } finally {
      unmount(mounted);
      host.remove();
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  it("keeps panel preempted on direct-crsf-override and preserves mcu-failsafe and supervisory edges across newer Lane 1 kinematics frames", async () => {
    vi.useFakeTimers();
    let nowMs = Date.parse("2026-12-23T15:45:00.000Z");
    const perfMs = 9_000;
    const ws1Rig = new MockWebSocketRig();
    const ws2Rig = new MockWebSocketRig();
    const telemetryStore = createTelemetryStore({
      url: "ws://127.0.0.1:8081/ws/telemetry",
      now: () => nowMs,
      createSocket: ws1Rig.createSocket,
    });
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8082/ws/skg",
      now: () => nowMs,
      createSocket: ws2Rig.createSocket,
    });
    telemetryStore.connect();
    skgStore.connect();
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();
    ws2Rig.latest.serverMessage(
      JSON.stringify({ type: "synced", bucket: "ENTITY_STATES", revision: 1 }),
    );

    const key0 = "v4-127-0-0-1-p30020-s1";
    const entity0 = `boxbotix.bbops.robotics.uxs.vehicle.${key0}`;
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: entity0,
        revision: 2,
        payload: buildVehicleStoredPayload(
          1,
          {
            "uxs.domain.kind": "quadcopter",
            "uxs.authority.state": "companion-teleop",
            "uxs.mode.companion": "teleop-velocity",
            "uxs.link.tier": "sitl-local",
            "uxs.health.armed": true,
          },
          {
            org: "boxbotix",
            platform: "bbops",
            endpoint: "127.0.0.1:30020",
            observedAt: new Date(nowMs).toISOString(),
          },
        ),
      }),
    );

    const controller = createActuationController({
      telemetryStore,
      skgStore,
      client: {
        async getStatus() {
          return {
            ok: true,
            result: {
              signing_active: false,
              holdoff_ms: 5000,
              server_now_ms: nowMs,
              vehicles: [],
            },
          };
        },
        async submitCommand(req) {
          return {
            ok: true,
            result: {
              command_id: "boxbotix.bbops.robotics.uxs.command.s1t1nbootc1",
              sysid: req.sysid,
              vehicle_id: req.vehicle_id,
              cmd_id: 17,
              action: req.action,
              phase: "confirmed",
              ack_result: 0,
              detail: "ok",
              issued_ms: nowMs,
            },
          };
        },
        async submitTeleop(req) {
          return {
            ok: true,
            result: {
              sysid: req.sysid,
              vehicle_id: req.vehicle_id,
              lease_active: !req.stop,
              expires_ms: nowMs + 240,
            },
          };
        },
      },
      now: () => nowMs,
      perfNow: () => perfMs,
    });
    await vi.advanceTimersByTimeAsync(0);

    const host = document.createElement("div");
    document.body.appendChild(host);
    const mounted = mount(ControlPanel, {
      target: host,
      props: {
        get vehicle() {
          return skgStore.getCommandableVehicle(entity0)!;
        },
        telemetryStore,
        skgStore,
        controller,
        now: () => nowMs,
      },
    });

    const sendNewerLane1Frame = (seq: number, revOnWire: number) => {
      nowMs += 20;
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: `bbops.telemetry.${key0}`,
          timestamp: nowMs,
          payload: {
            vehicle_key: key0,
            endpoint: "127.0.0.1:30020",
            sysid: 1,
            domain: "quadcopter",
            seq,
            msg_id: 31,
            quat_wxyz: [1, 0, 0, 0],
            has_attitude: true,
            body_rates: [0, 0, 0],
            ned_xyz: [0, 0, -2],
            has_local_pos: true,
            ned_vel: [0, 0, 0],
            lat_lon_alt: [37.77, -122.41, 20],
            has_global_pos: true,
            hdg_deg: 0,
            has_heading: true,
            authority_incarnation: "t-host:g514",
            authority_epoch: 2,
            observation_rev: revOnWire,
            timestamp: nowMs,
          },
        }),
      );
    };

    try {
      flushSync();
      await tick();
      await vi.advanceTimersByTimeAsync(0);
      flushSync();

      // 1) Direct-CRSF override at rev 1027 followed by newer Lane 1 kinematics at rev 1028 -> panel stays preempted!
      nowMs += 20;
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: `bbops.telemetry.events.${key0}`,
          timestamp: nowMs,
          payload: {
            vehicle_key: key0,
            endpoint: "127.0.0.1:30020",
            sysid: 1,
            entity_id: entity0,
            domain: "quadcopter",
            seq: 2,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["authority_changed"],
            armed: true,
            authority: "direct-crsf-override",
            prev_authority: "companion-teleop",
            authority_incarnation: "t-host:g514",
            authority_epoch: 2,
            observation_rev: 1027,
            companion_mode: "teleop-velocity",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: nowMs,
          },
        }),
      );
      sendNewerLane1Frame(3, 1028);
      flushSync();

      const vehAfterOverride = skgStore.getCommandableVehicle(entity0)!;
      const safetyOverride = resolveLiveActuationSafety(
        vehAfterOverride,
        telemetryStore,
        skgStore,
        { nowMs },
        nowMs,
      );
      expect(safetyOverride.authority).toBe("direct-crsf-override");
      expect(safetyOverride.isHardwarePreempted).toBe(true);
      expect(safetyOverride.canEngageTeleop).toBe(false);
      expect(controller.preemptionLatch?.source).toBe("direct-crsf-override");
      const engageBtn = host.querySelector(
        '[data-testid="teleop-engage-btn"]',
      ) as HTMLButtonElement | null;
      expect(engageBtn).not.toBeNull();
      expect(engageBtn?.disabled).toBe(true);
      expect(
        host.querySelector('[data-testid="control-preemption-banner"]'),
      ).not.toBeNull();
      expect(await controller.engageTeleop(vehAfterOverride)).toBe(false);

      // 2) MCU failsafe edge followed by newer Lane 1 kinematics -> stays mcu-failsafe!
      nowMs += 20;
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: `bbops.telemetry.events.${key0}`,
          timestamp: nowMs,
          payload: {
            vehicle_key: key0,
            endpoint: "127.0.0.1:30020",
            sysid: 1,
            entity_id: entity0,
            domain: "quadcopter",
            seq: 4,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["authority_changed"],
            armed: true,
            authority: "mcu-failsafe",
            prev_authority: "direct-crsf-override",
            authority_incarnation: "t-host:g514",
            authority_epoch: 3,
            observation_rev: 1029,
            companion_mode: "teleop-velocity",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 1,
            timestamp: nowMs,
          },
        }),
      );
      sendNewerLane1Frame(5, 1030);
      flushSync();

      const safetyFailsafe = resolveLiveActuationSafety(
        skgStore.getCommandableVehicle(entity0)!,
        telemetryStore,
        skgStore,
        { nowMs },
        nowMs,
      );
      expect(safetyFailsafe.authority).toBe("mcu-failsafe");
      expect(safetyFailsafe.isHardwarePreempted).toBe(true);
      expect(safetyFailsafe.canEngageTeleop).toBe(false);

      // 3) Supervisory link-tier edge followed by newer Lane 1 kinematics -> stays mesh-supervisory!
      nowMs += 20;
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: `bbops.telemetry.events.${key0}`,
          timestamp: nowMs,
          payload: {
            vehicle_key: key0,
            endpoint: "127.0.0.1:30020",
            sysid: 1,
            entity_id: entity0,
            domain: "quadcopter",
            seq: 6,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["link_tier_changed", "authority_changed"],
            armed: true,
            authority: "companion-teleop",
            prev_authority: "mcu-failsafe",
            authority_incarnation: "t-host:g514",
            authority_epoch: 4,
            observation_rev: 1031,
            companion_mode: "teleop-velocity",
            link_tier: "mesh-supervisory",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 1,
            timestamp: nowMs,
          },
        }),
      );
      sendNewerLane1Frame(7, 1032);
      flushSync();

      const safetySupervisory = resolveLiveActuationSafety(
        skgStore.getCommandableVehicle(entity0)!,
        telemetryStore,
        skgStore,
        { nowMs },
        nowMs,
      );
      expect(safetySupervisory.linkTier).toBe("mesh-supervisory");
      expect(safetySupervisory.isSupervisoryOnly).toBe(true);
      expect(safetySupervisory.canEngageTeleop).toBe(false);
    } finally {
      unmount(mounted);
      host.remove();
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  it("retires inactive controller preemption, status, and optimistic maps across 1,536-port churn and fences late pre-eviction status replies across re-admission while preserving active control and durable graph rows", async () => {
    vi.useFakeTimers();
    try {
      let nowMs = Date.parse("2026-12-23T16:00:00.000Z");
      let perfMs = 10_000;
      const ws1Rig = new MockWebSocketRig();
      const ws2Rig = new MockWebSocketRig();
      const telemetryStore = createTelemetryStore({
        url: "ws://127.0.0.1:8081/ws/telemetry",
        now: () => nowMs,
        createSocket: ws1Rig.createSocket,
      });
      const skgStore = createSkgStore({
        url: "ws://127.0.0.1:8082/ws/skg",
        now: () => nowMs,
        createSocket: ws2Rig.createSocket,
      });
      const traceBook = new TelemetryTraceBook();
      const detachTrace = traceBook.attach(telemetryStore);

      telemetryStore.connect();
      skgStore.connect();
      ws1Rig.latest.serverOpen();
      ws2Rig.latest.serverOpen();
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );

      const pinnedKey = "v4-127-0-0-1-p14561-s1";
      const pinnedEntity = `boxbotix.bbops.robotics.uxs.vehicle.${pinnedKey}`;
      const churn0Key = "v4-127-0-0-1-p20000-s1";
      const churn0Entity = `boxbotix.bbops.robotics.uxs.vehicle.${churn0Key}`;
      const durableCmdChurn0 =
        "boxbotix.bbops.robotics.uxs.command.s1t500nbootc1";

      let delayedChurn0StatusResolve:
        ((resp: ControlResponse<ControlStatusWireResult>) => void) | null =
        null;
      let postReadmitChurn0StatusResolve:
        ((resp: ControlResponse<ControlStatusWireResult>) => void) | null =
        null;
      let churn0StatusCallCount = 0;

      const controller = createActuationController({
        telemetryStore,
        skgStore,
        now: () => nowMs,
        perfNow: () => perfMs,
        client: {
          async getStatus(sysid, vehicleId) {
            if (vehicleId === churn0Key) {
              churn0StatusCallCount += 1;
              if (churn0StatusCallCount === 1) {
                return await new Promise((resolve) => {
                  delayedChurn0StatusResolve = resolve;
                });
              }
              return await new Promise((resolve) => {
                postReadmitChurn0StatusResolve = resolve;
              });
            }
            return {
              ok: true,
              result: {
                signing_active: true,
                holdoff_ms: 5000,
                server_now_ms: nowMs,
                vehicles: [
                  {
                    vehicle_id: pinnedKey,
                    entity_id: pinnedEntity,
                    endpoint: "127.0.0.1:14561",
                    sysid: 1,
                    signing_active: true,
                    clock_sync_locked: true,
                    link_lost: false,
                    holdoff_remaining_ms: 0,
                  },
                ],
              },
            };
          },
          async submitCommand(req) {
            return {
              ok: true,
              result: {
                command_id: "boxbotix.bbops.robotics.uxs.command.s1t400nbootc9",
                sysid: req.sysid,
                vehicle_id: req.vehicle_id,
                cmd_id: 17,
                action: req.action,
                phase: "pending",
                ack_result: -1,
                detail: "optimistic-churn0",
                issued_ms: nowMs,
              },
            };
          },
          async submitTeleop(req) {
            return {
              ok: true,
              result: {
                sysid: req.sysid,
                vehicle_id: req.vehicle_id,
                lease_active: !req.stop,
                expires_ms: nowMs + 240,
              },
            };
          },
        },
      });
      await Promise.resolve();
      await Promise.resolve();

      const putVehicle = (entityId: string, endpoint: string, rev: number) => {
        ws2Rig.latest.serverMessage(
          JSON.stringify({
            type: "put",
            bucket: "ENTITY_STATES",
            key: entityId,
            revision: rev,
            payload: buildVehicleStoredPayload(
              1,
              {
                "uxs.domain.kind": "quadcopter",
                "uxs.authority.state": "companion-teleop",
                "uxs.mode.companion": "teleop-velocity",
                "uxs.link.tier": "sitl-local",
                "uxs.health.armed": true,
              },
              {
                org: "boxbotix",
                platform: "bbops",
                endpoint,
                observedAt: new Date(nowMs).toISOString(),
              },
            ),
          }),
        );
      };

      // Ingest pinnedA, churn0, and a durable uxs.command graph row for churn0.
      putVehicle(pinnedEntity, "127.0.0.1:14561", 2);
      putVehicle(churn0Entity, "127.0.0.1:20000", 3);
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: durableCmdChurn0,
          revision: 4,
          payload: {
            id: durableCmdChurn0,
            updated_at: new Date(nowMs).toISOString(),
            triples: [
              makeTriple(durableCmdChurn0, "uxs.command.sysid", 1),
              makeTriple(durableCmdChurn0, "uxs.command.target", churn0Entity),
              makeTriple(
                durableCmdChurn0,
                "uxs.command.peer",
                "127.0.0.1:20000",
              ),
              makeTriple(durableCmdChurn0, "uxs.command.cmdid", 17),
              makeTriple(
                durableCmdChurn0,
                "uxs.command.action",
                "hold-position",
              ),
              makeTriple(durableCmdChurn0, "uxs.command.phase", "confirmed"),
              makeTriple(durableCmdChurn0, "uxs.command.ackresult", 0),
              makeTriple(
                durableCmdChurn0,
                "uxs.command.detail",
                "durable-churn0",
              ),
              makeTriple(durableCmdChurn0, "uxs.command.issuedms", nowMs - 10),
              makeTriple(durableCmdChurn0, "uxs.command.updatedms", nowMs - 5),
            ],
          },
        }),
      );

      // Start an outstanding /control/status read AND an optimistic discrete command on churn0 BEFORE switching to pinnedA!
      controller.reconcileVehicle(skgStore.getCommandableVehicle(churn0Entity));
      await Promise.resolve();
      expect(delayedChurn0StatusResolve).not.toBeNull();
      await controller.sendDiscreteCommand(
        skgStore.getCommandableVehicle(churn0Entity),
        "hold-position",
      );
      expect(controller.trackedOptimisticCount).toBe(1);

      // Switch to pinnedA and engage active teleop control!
      controller.reconcileVehicle(skgStore.getCommandableVehicle(pinnedEntity));
      await controller.refreshSigningStatus(pinnedKey);
      const engagedPinned = await controller.engageTeleop(
        skgStore.getCommandableVehicle(pinnedEntity),
      );
      expect(engagedPinned).toBe(true);
      expect(controller.engaged).toBe(true);

      const pushPinnedKinematics = (seq: number) => {
        ws1Rig.latest.serverMessage(
          JSON.stringify({
            type: "data",
            subject: `bbops.telemetry.${pinnedKey}`,
            timestamp: nowMs,
            payload: {
              vehicle_key: pinnedKey,
              endpoint: "127.0.0.1:14561",
              sysid: 1,
              domain: "quadcopter",
              seq: seq % 256,
              msg_id: 31,
              quat_wxyz: [1, 0, 0, 0],
              has_attitude: true,
              body_rates: [0, 0, 0],
              ned_xyz: [1, 2, -3],
              has_local_pos: true,
              ned_vel: [0, 0, 0],
              lat_lon_alt: [37.77, -122.41, 20],
              has_global_pos: true,
              hdg_deg: 0,
              has_heading: true,
              timestamp: nowMs,
            },
          }),
        );
      };
      pushPinnedKinematics(1);

      // Churn 1,536 ephemeral ports (20000..21535): direct-crsf-override heartbeat_edge then link_lost on each!
      const totalChurn = MAX_TRACKED_VEHICLE_KEYS * 3;
      for (let i = 0; i < totalChurn; i += 1) {
        const port = 20_000 + i;
        const cKey = `v4-127-0-0-1-p${port}-s1`;
        const cEntity = `boxbotix.bbops.robotics.uxs.vehicle.${cKey}`;
        nowMs += 2;
        perfMs += 2;
        ws1Rig.latest.serverMessage(
          JSON.stringify({
            type: "data",
            subject: `bbops.telemetry.events.${cKey}`,
            timestamp: nowMs,
            payload: {
              vehicle_key: cKey,
              endpoint: `127.0.0.1:${port}`,
              sysid: 1,
              entity_id: cEntity,
              domain: "quadcopter",
              seq: 1,
              msg_id: 0,
              kind: "heartbeat_edge",
              reasons: ["authority_changed"],
              armed: true,
              authority: "direct-crsf-override",
              prev_authority: "companion-teleop",
              companion_mode: "teleop-velocity",
              link_tier: "sitl-local",
              flags: {
                clock_sync_locked: true,
                teleop_deadman_clamped: false,
                crsf_link_healthy: true,
                companion_trunk_healthy: true,
              },
              failsafes: 0,
              timestamp: nowMs,
            },
          }),
        );
        nowMs += 2;
        perfMs += 2;
        ws1Rig.latest.serverMessage(
          JSON.stringify({
            type: "data",
            subject: `bbops.telemetry.events.${cKey}`,
            timestamp: nowMs,
            payload: {
              vehicle_key: cKey,
              endpoint: `127.0.0.1:${port}`,
              sysid: 1,
              entity_id: cEntity,
              domain: "quadcopter",
              seq: 2,
              msg_id: 0,
              kind: "link_lost",
              reasons: ["silence_timeout"],
              armed: true,
              authority: "direct-crsf-override",
              companion_mode: "teleop-velocity",
              link_tier: "sitl-local",
              flags: {
                clock_sync_locked: true,
                teleop_deadman_clamped: false,
                crsf_link_healthy: true,
                companion_trunk_healthy: true,
              },
              failsafes: 0,
              timestamp: nowMs,
            },
          }),
        );
        if (i % 16 === 0) {
          pushPinnedKinematics(i / 16 + 2);
          putVehicle(pinnedEntity, "127.0.0.1:14561", 10 + i);
          await vi.advanceTimersByTimeAsync(40);
        }
      }

      // 1) All telemetry, trace, preemption, status, and optimistic maps stayed strictly bounded!
      expect(telemetryStore.malformedFrameCount).toBe(0);
      expect(telemetryStore.trackedLinkCount).toBe(MAX_TRACKED_VEHICLE_KEYS);
      expect(traceBook.trackedVehicleCount).toBeLessThanOrEqual(
        MAX_TRACKED_VEHICLE_KEYS,
      );
      expect(controller.trackedPreemptionCount).toBeLessThanOrEqual(
        MAX_TRACKED_VEHICLE_KEYS,
      );
      expect(controller.trackedStatusScopeCount).toBeLessThanOrEqual(
        MAX_TRACKED_VEHICLE_KEYS + 1,
      );
      // Evicted churn0's transient optimistic entry was retired!
      expect(controller.trackedOptimisticCount).toBe(0);

      // 2) Active teleop control on pinnedA remained completely undisturbed across 1,536 evictions!
      expect(controller.engaged).toBe(true);
      expect(controller.engagedVehicleKey).toBe(pinnedKey);

      // 3) Re-admit churn0 (port 20000) and deliver the LATE pre-eviction /control/status response
      //    (which reported holdoff_remaining_ms: 0, clock_sync_locked: true BEFORE eviction):
      //    it MUST be fenced so it CANNOT bypass the re-admitted session's 4,800ms warmup holdoff,
      //    while durable ENTITY_STATES command row durableCmdChurn0 remains projected!
      nowMs += 10;
      perfMs += 10;
      putVehicle(churn0Entity, "127.0.0.1:20000", 5000);
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: `bbops.telemetry.${churn0Key}`,
          timestamp: nowMs,
          payload: {
            vehicle_key: churn0Key,
            endpoint: "127.0.0.1:20000",
            sysid: 1,
            domain: "quadcopter",
            seq: 1,
            msg_id: 31,
            quat_wxyz: [1, 0, 0, 0],
            has_attitude: true,
            body_rates: [0, 0, 0],
            ned_xyz: [0, 0, -5],
            has_local_pos: true,
            ned_vel: [0, 0, 0],
            lat_lon_alt: [37.77, -122.41, 20],
            has_global_pos: true,
            hdg_deg: 0,
            has_heading: true,
            timestamp: nowMs,
          },
        }),
      );

      // Switch selection to re-admitted churn0 (post-readmission /control/status is now in flight -> status_pending),
      // THEN deliver the LATE pre-eviction status reply (holdoff_remaining_ms: 0, clock_sync_locked: true):
      // it MUST be fenced so churn0 stays status_pending until the post-readmission reply lands warmup_holdoff!
      controller.reconcileVehicle(skgStore.getCommandableVehicle(churn0Entity));
      expect(controller.latestCommand?.id).toBe(durableCmdChurn0);
      expect(controller.signingMotionGateReason).toBe("status_pending");
      expect(postReadmitChurn0StatusResolve).not.toBeNull();

      delayedChurn0StatusResolve!({
        ok: true,
        result: {
          signing_active: true,
          holdoff_ms: 5000,
          server_now_ms: nowMs - 5000,
          vehicles: [
            {
              vehicle_id: churn0Key,
              entity_id: churn0Entity,
              endpoint: "127.0.0.1:20000",
              sysid: 1,
              signing_active: true,
              clock_sync_locked: true,
              link_lost: false,
              holdoff_remaining_ms: 0,
            },
          ],
        },
      });
      await vi.advanceTimersByTimeAsync(0);
      // Late pre-eviction reply MUST NOT clear status_pending!
      expect(controller.signingMotionGateReason).toBe("status_pending");

      postReadmitChurn0StatusResolve!({
        ok: true,
        result: {
          signing_active: true,
          holdoff_ms: 5000,
          server_now_ms: nowMs,
          vehicles: [
            {
              vehicle_id: churn0Key,
              entity_id: churn0Entity,
              endpoint: "127.0.0.1:20000",
              sysid: 1,
              signing_active: true,
              clock_sync_locked: true,
              link_lost: false,
              holdoff_remaining_ms: 4800,
            },
          ],
        },
      });
      await vi.advanceTimersByTimeAsync(0);
      expect(controller.signingMotionGateReason).toBe("warmup_holdoff");

      detachTrace();
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
    } finally {
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  it("locally refuses Arm with 409 authority_preempted across disarmed P4 and P1 while keeping disarmed P4 Hold Position eligible and syncing overlaid LinkTier into disarmGuard (#138)", async () => {
    const baseMs = Date.parse("2026-12-25T19:00:00.000Z");
    let clockMs = baseMs;
    const ws1Rig = new MockWebSocketRig();
    const ws2Rig = new MockWebSocketRig();
    const telemetryStore = createTelemetryStore({
      url: "ws://127.0.0.1:8081/ws",
      createSocket: ws1Rig.createSocket,
      now: () => clockMs,
    });
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8082/ws",
      createSocket: ws2Rig.createSocket,
      now: () => clockMs,
    });
    telemetryStore.connect();
    skgStore.connect();
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();

    const submittedActions: string[] = [];
    let signingWarmupMs = 0;
    const controller = createActuationController({
      telemetryStore,
      skgStore,
      now: () => clockMs,
      perfNow: () => clockMs - baseMs,
      client: {
        async submitCommand(req) {
          submittedActions.push(req.action);
          return {
            ok: true,
            result: {
              command_id: `boxbotix.local.robotics.uxs.command.s${req.sysid}t100nbootc${submittedActions.length}`,
              sysid: req.sysid,
              cmd_id: 17,
              action: req.action,
              phase: "confirmed",
              ack_result: 0,
              detail: "Accepted",
              issued_ms: clockMs,
            },
          };
        },
        async submitTeleop() {
          throw new Error("unused");
        },
        async getStatus(sysid) {
          return {
            ok: true,
            result: {
              signing_active: signingWarmupMs > 0,
              holdoff_ms: 5000,
              server_now_ms: clockMs,
              vehicles:
                sysid !== undefined
                  ? [
                      {
                        sysid,
                        signing_active: signingWarmupMs > 0,
                        clock_sync_locked: true,
                        link_lost: false,
                        holdoff_remaining_ms: signingWarmupMs,
                      },
                    ]
                  : [],
            },
          };
        },
      },
    });

    try {
      const disarmedP4 = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "mcu-failsafe",
          "uxs.mode.companion": "disarmed",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": false,
          "uxs.kinematics.ned": [0, 0, -30],
        },
        { observedAt: new Date(clockMs).toISOString() },
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: disarmedP4.id,
          revision: 1,
          payload: disarmedP4,
        }),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );

      const vehP4 = skgStore.getVehicle(disarmedP4.id)!;
      const safetyAirborneSitl = resolveLiveActuationSafety(
        vehP4,
        telemetryStore,
        skgStore,
        undefined,
        clockMs,
      );
      expect(safetyAirborneSitl.isHardwarePreempted).toBe(true);
      expect(safetyAirborneSitl.canIssueStandardCommand).toBe(true);
      expect(safetyAirborneSitl.disarmGuard).toEqual({
        mode: "hold",
        label: "Hold to Disarm (Cuts Motors)",
      });

      // Clear initial signing status_pending before testing Arm on disarmed P4 so authority_preempted is the sole active gate!
      await controller.refreshSigningStatus(1);

      // Arm is locally refused with 409 authority_preempted and 0 outbound HTTP calls!
      const armOnP4 = await controller.sendDiscreteCommand(vehP4, "arm");
      expect(armOnP4.ok).toBe(false);
      if (!armOnP4.ok) {
        expect(armOnP4.error.code).toBe("authority_preempted");
        expect(armOnP4.error.status).toBe(409);
      }
      expect(submittedActions).toEqual([]);

      // Hold Position on disarmed P4 still transmits for Bench Gate 4 wire-DENIED qualification!
      const holdOnP4 = await controller.sendDiscreteCommand(
        vehP4,
        "hold-position",
      );
      expect(holdOnP4.ok).toBe(true);
      expect(submittedActions).toEqual(["hold-position"]);

      // Signing warmup error copy on disarmed P4 omits "Arm" (since Arm is preempted) and names only "Hold Position"!
      signingWarmupMs = 3_000;
      await controller.refreshSigningStatus(1);
      const modeWarmupBlocked = await controller.sendDiscreteCommand(
        vehP4,
        "mode-teleop",
      );
      expect(modeWarmupBlocked.ok).toBe(false);
      if (!modeWarmupBlocked.ok) {
        expect(modeWarmupBlocked.error.message).toContain(
          "Hold Position remains available",
        );
        expect(modeWarmupBlocked.error.message).not.toContain("Arm");
      }

      // sitl-local P1 override refuses Arm with 409 authority_preempted (0 HTTP requests).
      clockMs += 20;
      telemetryStore.ingestRawFrame(
        buildTransitionFrame(1, {
          seq: 2,
          kind: "heartbeat_edge",
          armed: true,
          authority: "direct-crsf-override",
          companionMode: "teleop-velocity",
          linkTier: "sitl-local",
          timestamp: clockMs,
        }),
      );
      const armOnSitlP1 = await controller.sendDiscreteCommand(vehP4, "arm");
      expect(armOnSitlP1.ok).toBe(false);
      if (!armOnSitlP1.ok) {
        expect(armOnSitlP1.error.code).toBe("authority_preempted");
        expect(armOnSitlP1.error.status).toBe(409);
      }
      expect(submittedActions).toEqual(["hold-position"]);

      // Causal WS #1 transition events changing link_tier to any non-sitl-local tier force instant Disarm guard,
      // clear canEmergencyDisarm, omit Arm/Disarm from signing availability copy, and locally refuse arm/disarm with 403 sitl_only_action!
      for (const [idx, nonSitlTier] of (
        ["direct-bench", "mesh-high-rate", "mesh-supervisory"] as const
      ).entries()) {
        clockMs += 20;
        telemetryStore.ingestRawFrame(
          buildTransitionFrame(1, {
            seq: 3 + idx,
            kind: "heartbeat_edge",
            armed: true,
            authority: "companion-teleop",
            companionMode: "teleop-velocity",
            linkTier: nonSitlTier,
            timestamp: clockMs,
          }),
        );
        const safetyNonSitl = resolveLiveActuationSafety(
          vehP4,
          telemetryStore,
          skgStore,
          undefined,
          clockMs,
        );
        expect(safetyNonSitl.linkTier).toBe(nonSitlTier);
        expect(safetyNonSitl.canEmergencyDisarm).toBe(false);
        expect(safetyNonSitl.disarmGuard).toEqual({
          mode: "instant",
          label: "Disarm",
        });
        for (const sitlAction of ["arm", "disarm"] as const) {
          const denied = await controller.sendDiscreteCommand(
            vehP4,
            sitlAction,
          );
          expect(denied.ok).toBe(false);
          if (!denied.ok) {
            expect(denied.error.status).toBe(403);
            expect(denied.error.code).toBe("sitl_only_action");
            expect(denied.error.message).toContain(
              "Use RC hardware arm switch",
            );
          }
        }
        const modeOnWarmupNonSitl = await controller.sendDiscreteCommand(
          vehP4,
          "mode-teleop",
        );
        expect(modeOnWarmupNonSitl.ok).toBe(false);
        if (!modeOnWarmupNonSitl.ok) {
          expect(modeOnWarmupNonSitl.error.message).toContain(
            "Hold Position remains available",
          );
          expect(modeOnWarmupNonSitl.error.message).not.toContain("Disarm");
        }
      }
      expect(submittedActions).toEqual(["hold-position"]);
    } finally {
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
    }
  });

  // spec: cop-ui / Convex boustrophedon survey generation, 2D SITL mission planning drawer, and live progress overlay
  it("posts /control/mission/{upload,clear} via createControlClient and enforces teleop release, signing warmup gates, and stop-exempt superseding mission-pause", async () => {
    const seenRequests: Array<{ url: string; body: unknown }> = [];
    const httpClient = createControlClient({
      baseUrl: "http://127.0.0.1:18080",
      fetchImpl: (async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        const body =
          typeof init?.body === "string" ? JSON.parse(init.body) : null;
        seenRequests.push({ url, body });
        if (url.endsWith("/control/mission/upload")) {
          return new Response(
            JSON.stringify({
              ok: true,
              result: {
                vehicle_id: "v4-127-0-0-1-p14561-s2",
                sysid: 2,
                count: 2,
                commit_after: "2026-12-30T15:00:00.123456789Z",
              },
            }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          );
        }
        return new Response(
          JSON.stringify({
            ok: false,
            error: {
              code: "mission_denied",
              message: "vehicle rejected mission clear: MAV_MISSION_DENIED",
            },
          }),
          { status: 409, headers: { "Content-Type": "application/json" } },
        );
      }) as typeof fetch,
    });

    const upResp = await httpClient.uploadMission!({
      sysid: 2,
      vehicle_id: "v4-127-0-0-1-p14561-s2",
      items: [
        {
          seq: 0,
          frame: "global-relative-alt-int",
          lat_e7: 377_749_000,
          lon_e7: -1_224_194_000,
          alt_m: 0,
          accept_radius_m: 0,
          yaw_deg: null,
        },
        {
          seq: 1,
          frame: "global-relative-alt-int",
          lat_e7: 377_750_000,
          lon_e7: -1_224_194_000,
          alt_m: 0,
          accept_radius_m: 0,
          yaw_deg: null,
        },
      ],
    });
    expect(upResp).toEqual({
      ok: true,
      result: {
        vehicle_id: "v4-127-0-0-1-p14561-s2",
        sysid: 2,
        count: 2,
        commit_after: "2026-12-30T15:00:00.123456789Z",
      },
    });
    expect(seenRequests[0]?.url).toBe(
      "http://127.0.0.1:18080/control/mission/upload",
    );

    const clrResp = await httpClient.clearMission!({
      sysid: 2,
      vehicle_id: "v4-127-0-0-1-p14561-s2",
    });
    expect(clrResp).toEqual({
      ok: false,
      error: {
        code: "mission_denied",
        message: "vehicle rejected mission clear: MAV_MISSION_DENIED",
        status: 409,
      },
    });

    // ActuationController: active #84 teleop release, signing motion gates on start/continue, and stop-exempt superseding pause.
    let clockMs = Date.parse("2026-12-30T15:00:00.000Z");
    const ws1Rig = new MockWebSocketRig();
    const ws2Rig = new MockWebSocketRig();
    const telemetryStore = createTelemetryStore({
      url: "ws://127.0.0.1:8081/ws",
      createSocket: ws1Rig.createSocket,
      now: () => clockMs,
    });
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8082/ws",
      createSocket: ws2Rig.createSocket,
      now: () => clockMs,
    });
    telemetryStore.connect();
    skgStore.connect();
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();
    const vkey = "v4-127-0-0-1-p14561-s2";
    const entityId = `boxbotix.local.robotics.uxs.vehicle.${vkey}`;
    const stored = buildVehicleStoredPayload(
      2,
      {
        "uxs.domain.kind": "rover",
        "uxs.authority.state": "companion-teleop",
        "uxs.mode.companion": "teleop-velocity",
        "uxs.link.tier": "sitl-local",
        "uxs.health.armed": true,
      },
      {
        vehicleKey: vkey,
        observedAt: new Date(clockMs - 20).toISOString(),
      },
    );
    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: entityId,
        revision: 1,
        payload: stored,
      }),
    );
    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: 1,
      }),
    );

    let holdoffRemainingMs = 0;
    let clockSyncLocked = true;
    const sentCommands: ControlCommandRequest[] = [];
    const sentTeleops: ControlTeleopRequest[] = [];
    let resolvePendingContinue:
      | ((
          resp: ControlResponse<
            import("./actuation.svelte").ControlCommandWireResult
          >,
        ) => void)
      | null = null;

    const controller = createActuationController({
      telemetryStore,
      skgStore,
      now: () => clockMs,
      client: {
        async getStatus() {
          return {
            ok: true,
            result: {
              signing_active: true,
              holdoff_ms: 5000,
              server_now_ms: clockMs,
              vehicles: [
                {
                  vehicle_id: vkey,
                  entity_id: entityId,
                  endpoint: "127.0.0.1:14561",
                  sysid: 2,
                  signing_active: true,
                  clock_sync_locked: clockSyncLocked,
                  link_lost: false,
                  holdoff_remaining_ms: holdoffRemainingMs,
                },
              ],
            },
          };
        },
        async submitTeleop(req) {
          sentTeleops.push({ ...req });
          return {
            ok: true,
            result: {
              sysid: req.sysid,
              vehicle_id: req.vehicle_id,
              lease_active: !req.stop,
              expires_ms: clockMs + 240,
            },
          };
        },
        submitCommand(req) {
          sentCommands.push({ ...req });
          if (
            req.action === "mission-continue" &&
            resolvePendingContinue === null
          ) {
            return new Promise((resolve) => {
              resolvePendingContinue = resolve;
            });
          }
          return Promise.resolve({
            ok: true,
            result: {
              command_id: `boxbotix.local.robotics.uxs.command.n1c${sentCommands.length}`,
              sysid: req.sysid,
              vehicle_id: req.vehicle_id,
              cmd_id: req.action === "mission-start" ? 300 : 193,
              action: req.action,
              phase: "confirmed",
              ack_result: 0,
              detail: "accepted",
              issued_ms: clockMs,
            },
          });
        },
      },
    });

    try {
      const veh = skgStore.getCommandableVehicle(entityId)!;
      controller.reconcileVehicle(veh);
      await controller.refreshSigningStatus(vkey);

      // 1) Engage teleop, then verify mission-start, mission-pause, and mission-continue each release teleop locally (sendZero: false) before #76 transmit.
      for (const action of [
        "mission-start",
        "mission-pause",
        "mission-continue",
      ] as const) {
        if (action === "mission-continue") {
          resolvePendingContinue = () => {};
        }
        expect(await controller.engageTeleop(veh)).toBe(true);
        expect(controller.engaged).toBe(true);
        const teleopsBefore = sentTeleops.length;
        const resp = await controller.sendDiscreteCommand(veh, action);
        expect(resp.ok).toBe(true);
        expect(controller.engaged).toBe(false);
        expect(controller.hasTeleopSession).toBe(false);
        // sendZero: false releases the client lease without emitting a competing #84 packet before #76.
        expect(sentTeleops).toHaveLength(teleopsBefore);
      }
      resolvePendingContinue = null;

      // 2) Signed warmup holdoff blocks mission-start and mission-continue locally, while mission-pause remains stop-exempt!
      holdoffRemainingMs = 3_500;
      clockSyncLocked = false;
      await controller.refreshSigningStatus(vkey);
      const countBeforeWarmup = sentCommands.length;

      const blockedStart = await controller.sendDiscreteCommand(
        veh,
        "mission-start",
      );
      expect(blockedStart.ok).toBe(false);
      if (!blockedStart.ok) {
        expect(blockedStart.error.code).toBe("signing_holdoff_active");
      }
      const blockedContinue = await controller.sendDiscreteCommand(
        veh,
        "mission-continue",
      );
      expect(blockedContinue.ok).toBe(false);
      if (!blockedContinue.ok) {
        expect(blockedContinue.error.code).toBe("signing_holdoff_active");
      }
      expect(sentCommands).toHaveLength(countBeforeWarmup);

      const exemptPause = await controller.sendDiscreteCommand(
        veh,
        "mission-pause",
      );
      expect(exemptPause.ok).toBe(true);
      expect(sentCommands).toHaveLength(countBeforeWarmup + 1);
      expect(sentCommands.at(-1)?.action).toBe("mission-pause");

      // 3) Pending in-flight mission-continue never blocks immediate mission-pause supersession.
      holdoffRemainingMs = 0;
      clockSyncLocked = true;
      await controller.refreshSigningStatus(vkey);

      const continuePromise = controller.sendDiscreteCommand(
        veh,
        "mission-continue",
      );
      expect(controller.submittingAction).toBe("mission-continue");

      const pauseSupersede = await controller.sendDiscreteCommand(
        veh,
        "mission-pause",
      );
      expect(pauseSupersede.ok).toBe(true);
      expect(controller.latestCommand?.action).toBe("mission-pause");
      expect(controller.latestCommand?.phase).toBe("confirmed");

      resolvePendingContinue!({
        ok: true,
        result: {
          command_id: "boxbotix.local.robotics.uxs.command.n1c1",
          sysid: 2,
          vehicle_id: vkey,
          cmd_id: 193,
          action: "mission-continue",
          phase: "preempted",
          ack_result: -1,
          detail: "preempted by mission-pause",
          issued_ms: clockMs - 5,
        },
      });
      await continuePromise;
      expect(controller.latestCommand?.action).toBe("mission-pause");
    } finally {
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
    }
  });

  // spec: cop-ui / Convex boustrophedon survey generation, 2D SITL mission planning drawer, and live progress overlay
  it("validates /control/mission/{upload,clear} wire identity & count at the trust boundary and isolates submittingAction per <vkey> across colliding peers", async () => {
    const sampleItems = [
      {
        seq: 0,
        frame: "global-relative-alt-int" as const,
        lat_e7: 377_749_000,
        lon_e7: -1_224_194_000,
        alt_m: 0,
        accept_radius_m: 0,
        yaw_deg: null,
      },
      {
        seq: 1,
        frame: "global-relative-alt-int" as const,
        lat_e7: 377_750_000,
        lon_e7: -1_224_194_000,
        alt_m: 0,
        accept_radius_m: 0,
        yaw_deg: null,
      },
    ];

    // 1. Trust-boundary wire validation for uploadMission and clearMission.
    let nextWireBody: unknown = {};
    const validatingClient = createControlClient({
      baseUrl: "http://127.0.0.1:18080",
      fetchImpl: (async () =>
        new Response(JSON.stringify(nextWireBody), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        })) as typeof fetch,
    });

    const validCommitAfter = "2026-12-30T15:30:00.123456789Z";
    const badUploadPayloads: readonly unknown[] = [
      { ok: true, result: { sysid: 2, commit_after: validCommitAfter } }, // missing vehicle_id & count
      {
        ok: true,
        result: {
          vehicle_id: "v4-127-0-0-1-p14562-s2",
          sysid: 2,
          count: 2,
          commit_after: validCommitAfter,
        },
      }, // wrong colliding peer vehicle_id
      {
        ok: true,
        result: {
          vehicle_id: "v4-127-0-0-1-p14561-s2",
          sysid: 3,
          count: 2,
          commit_after: validCommitAfter,
        },
      }, // wrong sysid
      {
        ok: true,
        result: {
          vehicle_id: "v4-127-0-0-1-p14561-s2",
          sysid: 2,
          count: 99,
          commit_after: validCommitAfter,
        },
      }, // mismatched count !== req.items.length
      {
        ok: true,
        result: {
          vehicle_id: "v4-127-0-0-1-p14561-s2",
          entity_id:
            "boxbotix.local.robotics.uxs.vehicle.v4-127-0-0-1-p14562-s2",
          sysid: 2,
          count: 2,
          commit_after: validCommitAfter,
        },
      }, // conflicting entity_id vs vehicle_id
      {
        ok: true,
        result: {
          vehicle_id: "v4-127-0-0-1-p14561-s2",
          sysid: 2,
          count: 2,
        },
      }, // missing commit_after
      ...[
        null,
        1798653600000,
        "",
        "   ",
        "1",
        "Tuesday 2026",
        "2026/12/30 15:30:00Z",
        "2026-02-30T15:30:00Z",
        "2026-13-01T15:30:00Z",
        "2026-12-30T25:00:00Z",
        "0001-01-01T00:00:00Z",
      ].map((badCommitAfter) => ({
        ok: true,
        result: {
          vehicle_id: "v4-127-0-0-1-p14561-s2",
          sysid: 2,
          count: 2,
          commit_after: badCommitAfter,
        },
      })),
    ];
    for (const bad of badUploadPayloads) {
      nextWireBody = bad;
      const resp = await validatingClient.uploadMission!({
        sysid: 2,
        vehicle_id: "v4-127-0-0-1-p14561-s2",
        items: sampleItems,
      });
      expect(resp).toMatchObject({
        ok: false,
        error: { code: "malformed_response", status: 502 },
      });
    }

    // Valid whole-second and nanosecond RFC 3339 commit_after timestamps succeed
    // and preserve full nanosecond ordering within a single millisecond.
    for (const goodCommitAfter of [
      "2026-12-30T15:30:00Z",
      "2026-12-30T15:30:00.123456789Z",
    ]) {
      nextWireBody = {
        ok: true,
        result: {
          vehicle_id: "v4-127-0-0-1-p14561-s2",
          sysid: 2,
          count: 2,
          commit_after: goodCommitAfter,
        },
      };
      const resp = await validatingClient.uploadMission!({
        sysid: 2,
        vehicle_id: "v4-127-0-0-1-p14561-s2",
        items: sampleItems,
      });
      expect(resp).toEqual({
        ok: true,
        result: {
          vehicle_id: "v4-127-0-0-1-p14561-s2",
          sysid: 2,
          count: 2,
          commit_after: goodCommitAfter,
        },
      });
    }

    const oldSameMs = parseMissionTimestampNs("2026-12-31T00:34:40.679178Z")!;
    const commitSameMs = parseMissionTimestampNs(
      "2026-12-31T00:34:40.679697Z",
    )!;
    const readySameMs = parseMissionTimestampNs("2026-12-31T00:34:40.679736Z")!;
    expect(oldSameMs < commitSameMs).toBe(true);
    expect(commitSameMs < readySameMs).toBe(true);
    expect(
      parseMissionTimestampNs("2026-12-31T00:34:40.679697001Z")! >
        parseMissionTimestampNs("2026-12-31T00:34:40.679697000Z")!,
    ).toBe(true);
    expect(parseMissionTimestampNs("2026-12-31T00:34:40.679697123Z")).toBe(
      parseMissionTimestampNs("2026-12-30T18:34:40.679697123-06:00"),
    );
    expect(parseMissionTimestampNs("2026-12-31T00:34:40+24:00")).toBeNull();
    expect(parseMissionTimestampNs("2026-12-31T00:34:40+00:60")).toBeNull();

    const badClearPayloads: readonly unknown[] = [
      { ok: true, result: { sysid: 2 } }, // missing endpoint vehicle_id
      {
        ok: true,
        result: { vehicle_id: "v4-127-0-0-1-p14562-s2", sysid: 2 },
      }, // wrong colliding peer vehicle_id
      {
        ok: true,
        result: {
          vehicle_id: "v4-127-0-0-1-p14561-s2",
          endpoint: "127.0.0.1:14562",
          sysid: 2,
        },
      }, // conflicting endpoint vs vehicle_id
    ];
    for (const bad of badClearPayloads) {
      nextWireBody = bad;
      const resp = await validatingClient.clearMission!({
        sysid: 2,
        vehicle_id: "v4-127-0-0-1-p14561-s2",
      });
      expect(resp).toMatchObject({
        ok: false,
        error: { code: "malformed_response", status: 502 },
      });
    }

    // 2. <vkey>-scoped submittingAction / getSubmittingAction / hasSubmittingAction across colliding peers.
    let clockMs = Date.parse("2026-12-30T15:30:00.000Z");
    const ws1Rig = new MockWebSocketRig();
    const ws2Rig = new MockWebSocketRig();
    const telemetryStore = createTelemetryStore({
      url: "ws://127.0.0.1:8081/ws",
      createSocket: ws1Rig.createSocket,
      now: () => clockMs,
    });
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8082/ws",
      createSocket: ws2Rig.createSocket,
      now: () => clockMs,
    });
    telemetryStore.connect();
    skgStore.connect();
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();

    const peerAKey = "v4-127-0-0-1-p14561-s2";
    const peerBKey = "v4-127-0-0-1-p14562-s2";
    const peerAEntityId = `boxbotix.local.robotics.uxs.vehicle.${peerAKey}`;
    const peerBEntityId = `boxbotix.local.robotics.uxs.vehicle.${peerBKey}`;
    const obsIso = () => new Date(clockMs - 20).toISOString();
    let rev = 1;
    for (const key of [peerAKey, peerBKey]) {
      const stored = buildVehicleStoredPayload(
        2,
        {
          "uxs.domain.kind": "rover",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
        },
        { vehicleKey: key, observedAt: obsIso() },
      );
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: stored.id,
          revision: rev++,
          payload: stored,
        }),
      );
    }
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: rev,
      }),
    );

    const deferredBySeq: Array<{
      readonly vkey: string | undefined;
      readonly action: DiscreteCommandAction;
      resolve: (resp: ControlResponse<ControlCommandWireResult>) => void;
    }> = [];

    const controller = createActuationController({
      telemetryStore,
      skgStore,
      now: () => clockMs,
      client: {
        async submitTeleop(req) {
          return {
            ok: true,
            result: {
              sysid: req.sysid,
              vehicle_id: req.vehicle_id,
              lease_active: false,
            },
          };
        },
        submitCommand(req) {
          return new Promise<ControlResponse<ControlCommandWireResult>>(
            (resolve) => {
              deferredBySeq.push({
                vkey: req.vehicle_id,
                action: req.action,
                resolve,
              });
            },
          );
        },
      },
    });

    try {
      const vehA = skgStore.getCommandableVehicle(peerAEntityId)!;
      const vehB = skgStore.getCommandableVehicle(peerBEntityId)!;

      // Hold mission-pause on peerB (14562), then switch active reconciliation to peerA (14561).
      controller.reconcileVehicle(vehB);
      const pauseBPromise = controller.sendDiscreteCommand(
        vehB,
        "mission-pause",
      );
      expect(controller.submittingAction).toBe("mission-pause");
      expect(controller.getSubmittingAction?.(peerBKey)).toBe("mission-pause");
      expect(controller.getSubmittingAction?.(peerAKey)).toBeNull();

      controller.reconcileVehicle(vehA);
      expect(controller.submittingAction).toBeNull();
      expect(controller.hasSubmittingAction?.(peerAKey)).toBe(false);
      expect(
        controller.hasSubmittingAction?.(peerBKey, ["mission-pause"]),
      ).toBe(true);

      // Now hold mission-start on peerA (14561) and switch back to peerB (14562):
      // peerB has only its own mission-pause in flight (no leaked mission-start from peerA),
      // while peerA preserves same-<vkey> Pause supersession of its in-flight mission-start!
      const startAPromise = controller.sendDiscreteCommand(
        vehA,
        "mission-start",
      );
      expect(controller.submittingAction).toBe("mission-start");
      expect(
        controller.hasSubmittingAction?.(peerBKey, [
          "mission-start",
          "mission-continue",
        ]),
      ).toBe(false);

      // Settle peerB's mission-pause first: peerB now has zero in-flight commands even while peerA's mission-start stays pending!
      deferredBySeq[0]!.resolve({
        ok: true,
        result: {
          command_id: "boxbotix.local.robotics.uxs.command.n1c1",
          sysid: 2,
          vehicle_id: peerBKey,
          cmd_id: 193,
          action: "mission-pause",
          phase: "confirmed",
          ack_result: 0,
          detail: "paused",
          issued_ms: clockMs,
        },
      });
      await pauseBPromise;

      controller.reconcileVehicle(vehB);
      expect(controller.submittingAction).toBeNull();
      expect(controller.hasSubmittingAction?.(peerBKey)).toBe(false);

      // Switch back to peerA: mission-start is still in flight on peerA, and same-<vkey> mission-pause dispatches immediately.
      controller.reconcileVehicle(vehA);
      expect(controller.submittingAction).toBe("mission-start");
      const pauseAPromise = controller.sendDiscreteCommand(
        vehA,
        "mission-pause",
      );
      expect(controller.submittingAction).toBe("mission-pause");

      deferredBySeq[2]!.resolve({
        ok: true,
        result: {
          command_id: "boxbotix.local.robotics.uxs.command.n1c3",
          sysid: 2,
          vehicle_id: peerAKey,
          cmd_id: 193,
          action: "mission-pause",
          phase: "confirmed",
          ack_result: 0,
          detail: "paused",
          issued_ms: clockMs,
        },
      });
      await pauseAPromise;

      deferredBySeq[1]!.resolve({
        ok: true,
        result: {
          command_id: "boxbotix.local.robotics.uxs.command.n1c2",
          sysid: 2,
          vehicle_id: peerAKey,
          cmd_id: 300,
          action: "mission-start",
          phase: "preempted",
          ack_result: -1,
          detail: "preempted",
          issued_ms: clockMs - 5,
        },
      });
      await startAPromise;
      expect(controller.submittingAction).toBeNull();
    } finally {
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
    }
  });

  // spec: cop-ui / Convex boustrophedon survey generation, 2D SITL mission planning drawer, and live progress overlay
  it("classifies post-mutation 4xx/2xx/5xx mission transfer errors fail-closed and normalizes truncated 200 bodies to malformed_response", async () => {
    let rawResponseText = '{"ok":true'; // truncated JSON 200 body
    const client = createControlClient({
      baseUrl: "http://127.0.0.1:18080",
      fetchImpl: (async () =>
        new Response(rawResponseText, {
          status: 200,
          headers: { "Content-Type": "application/json" },
        })) as typeof fetch,
    });

    const sampleItems = [
      {
        seq: 0,
        frame: "global-relative-alt-int" as const,
        lat_e7: 377_749_000,
        lon_e7: -1_224_194_000,
        alt_m: 0,
        accept_radius_m: 0,
        yaw_deg: null,
      },
    ];

    for (const body of ['{"ok":true', '{"ok":true}', ""]) {
      rawResponseText = body;
      expect(
        await client.uploadMission!({
          sysid: 2,
          vehicle_id: "v4-127-0-0-1-p14561-s2",
          items: sampleItems,
        }),
      ).toMatchObject({
        ok: false,
        error: { code: "malformed_response", status: 502 },
      });
      expect(
        await client.clearMission!({
          sysid: 2,
          vehicle_id: "v4-127-0-0-1-p14561-s2",
        }),
      ).toMatchObject({
        ok: false,
        error: { code: "malformed_response", status: 502 },
      });
    }

    // Known non-mutating refusals (guaranteed pre-mutation).
    for (const nonMutating of [
      { code: "mission_denied", status: 409, message: "active run" },
      { code: "mission_transfer_in_flight", status: 409, message: "slot busy" },
      { code: "invalid_json", status: 400, message: "bad json" },
      { code: "request_too_large", status: 413, message: "too big" },
      { code: "method_not_allowed", status: 405, message: "bad method" },
      { code: "invalid_request", status: 400, message: "bad req" },
      { code: "invalid_vehicle_id", status: 400, message: "bad id" },
      { code: "invalid_sysid", status: 400, message: "bad sysid" },
      { code: "ambiguous_vehicle_sysid", status: 400, message: "collision" },
      { code: "mission_invalid", status: 400, message: "empty items" },
      { code: "mission_no_space", status: 400, message: ">128 items" },
      { code: "mission_invalid_sequence", status: 400, message: "bad seq" },
    ]) {
      expect(isDefinitelyNonMutatingMissionRefusal(nonMutating)).toBe(true);
    }

    // Potentially post-mutation / read-back verification errors MUST NOT be treated as non-mutating.
    for (const potentiallyMutated of [
      { code: "vehicle_link_lost", status: 409, message: "link silent" },
      { code: "authority_preempted", status: 409, message: "CRSF override" },
      { code: "supervisory_link_tier", status: 403, message: "supervisory" },
      {
        code: "unsigned_network_mission_unsupported",
        status: 403,
        message: "unsigned",
      },
      { code: "vehicle_peer_changed", status: 409, message: "peer moved" },
      { code: "vehicle_not_admitted", status: 404, message: "evicted" },
      { code: "signing_holdoff_active", status: 409, message: "warmup" },
      { code: "clock_sync_unlocked", status: 409, message: "clock unlocked" },
      { code: "http_200", status: 200, message: "truncated 200" },
      { code: "malformed_response", status: 502, message: "bad result" },
      { code: "transport_unavailable", status: 503, message: "udp err" },
      { code: "mission_commit_unknown", status: 504, message: "timeout" },
      { code: "response_encode_error", status: 500, message: "encode" },
      { code: "network_error", status: 0, message: "fetch failed" },
      { code: "mission_count_exceeds_limit", status: 502, message: "readback" },
    ]) {
      expect(isDefinitelyNonMutatingMissionRefusal(potentiallyMutated)).toBe(
        false,
      );
    }
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  // spec: cop-ui / ControlPanel signed warmup countdown, clock-sync gating, and live signed browser E2E qualification
  it("keeps pending sitl-local Disarm pending across non-loss P4 transition, reconciliation, and teleop checks while preserving P1/link-loss/tier/non-Disarm preemption and fresh-ID exact-action status binding (#178)", async () => {
    for (const fixtureMode of ["single-sysid", "endpoint-keyed"] as const) {
      const baseMs = Date.parse("2027-01-01T14:00:00.000Z");
      let clockMs = baseMs;
      const ws1Rig = new MockWebSocketRig();
      const ws2Rig = new MockWebSocketRig();
      const telemetryStore = createTelemetryStore({
        url: "ws://127.0.0.1:8081/ws",
        createSocket: ws1Rig.createSocket,
        now: () => clockMs,
      });
      const skgStore = createSkgStore({
        url: "ws://127.0.0.1:8082/ws",
        createSocket: ws2Rig.createSocket,
        now: () => clockMs,
      });
      telemetryStore.connect();
      skgStore.connect();
      ws1Rig.latest.serverOpen();
      ws2Rig.latest.serverOpen();

      const endpoint =
        fixtureMode === "endpoint-keyed" ? "127.0.0.1:14561" : undefined;
      const vkey =
        fixtureMode === "endpoint-keyed" ? "v4-127-0-0-1-p14561-s2" : undefined;
      const sysid = fixtureMode === "endpoint-keyed" ? 2 : 1;
      const entityId =
        fixtureMode === "endpoint-keyed"
          ? `boxbotix.local.robotics.uxs.vehicle.${vkey}`
          : "boxbotix.local.robotics.uxs.vehicle.1";
      const siblingEndpoint =
        fixtureMode === "endpoint-keyed" ? "127.0.0.1:14562" : undefined;
      const siblingVkey =
        fixtureMode === "endpoint-keyed" ? "v4-127-0-0-1-p14562-s2" : undefined;
      const siblingEntityId =
        fixtureMode === "endpoint-keyed"
          ? `boxbotix.local.robotics.uxs.vehicle.${siblingVkey}`
          : undefined;

      let rev = 1;
      const upsertEndpointVehicle = (
        targetEndpoint: string | undefined,
        targetVkey: string | undefined,
        authority: ControlAuthority,
        armed: boolean,
        linkTier: LinkTier = "sitl-local",
        observedOffsetMs = 0,
      ) => {
        const veh = buildVehicleStoredPayload(
          sysid,
          {
            "uxs.domain.kind": "rover",
            "uxs.authority.state": authority,
            "uxs.mode.companion": armed ? "teleop-velocity" : "disarmed",
            "uxs.link.tier": linkTier,
            "uxs.health.armed": armed,
            ...(targetEndpoint !== undefined
              ? { "uxs.link.peer_addr": targetEndpoint }
              : {}),
          },
          {
            ...(targetEndpoint !== undefined
              ? { endpoint: targetEndpoint }
              : {}),
            ...(targetVkey !== undefined ? { vehicleKey: targetVkey } : {}),
            observedAt: new Date(baseMs + observedOffsetMs).toISOString(),
          },
        );
        skgStore.ingestRawFrame(
          JSON.stringify({
            type: "put",
            bucket: "ENTITY_STATES",
            key: veh.id,
            revision: rev++,
            payload: veh,
          }),
        );
        return veh;
      };
      const upsertVehicle = (
        authority: ControlAuthority,
        armed: boolean,
        linkTier: LinkTier = "sitl-local",
        observedOffsetMs = 0,
      ) =>
        upsertEndpointVehicle(
          endpoint,
          vkey,
          authority,
          armed,
          linkTier,
          observedOffsetMs,
        );

      upsertVehicle("companion-teleop", true, "sitl-local", -10);
      if (siblingEndpoint !== undefined && siblingVkey !== undefined) {
        upsertEndpointVehicle(
          siblingEndpoint,
          siblingVkey,
          "companion-teleop",
          true,
          "sitl-local",
          -10,
        );
      }
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: rev++,
        }),
      );
      expect(
        buildStoreVehicleCollisionIndex(
          skgStore,
          telemetryStore,
        ).collidingSysIds.has(sysid),
      ).toBe(fixtureMode === "endpoint-keyed");

      let timerCb: (() => void) | null = null;
      const pendingDeferreds: Array<
        (res: Awaited<ReturnType<ControlClient["submitCommand"]>>) => void
      > = [];
      const controller = createActuationController({
        telemetryStore,
        skgStore,
        now: () => clockMs,
        perfNow: () => clockMs,
        setIntervalFn: ((cb: () => void) => {
          timerCb = cb;
          return 1 as unknown as ReturnType<typeof setInterval>;
        }) as typeof setInterval,
        clearIntervalFn: (() => {
          timerCb = null;
        }) as typeof clearInterval,
        client: {
          submitCommand() {
            return new Promise((resolve) => {
              pendingDeferreds.push(resolve);
            });
          },
          async submitTeleop() {
            return {
              ok: true,
              result: {
                sysid,
                ...(vkey !== undefined ? { vehicle_id: vkey } : {}),
                lease_active: true,
                expires_ms: clockMs + 240,
              },
            };
          },
        },
      });

      const host = document.createElement("div");
      document.body.appendChild(host);
      const panel = mount(ControlPanel, {
        target: host,
        props: {
          get vehicle() {
            return skgStore.getVehicle(entityId)!;
          },
          telemetryStore,
          skgStore,
          controller,
          now: () => clockMs,
        },
      });
      flushSync();

      const readDomStatus = (): {
        id: string | null;
        phase: string | null;
        action: string | null;
        text: string;
      } => {
        const el = host.querySelector('[data-testid="control-command-status"]');
        if (!el) {
          return { id: null, phase: null, action: null, text: "" };
        }
        return {
          id: el.getAttribute("data-command-id"),
          phase: el.getAttribute("data-phase"),
          action: el.querySelector(".cmd-action")?.textContent?.trim() ?? null,
          text: el.textContent ?? "",
        };
      };

      const checkConfirmedForExactAction = (
        priorId: string | null,
        seenIds: ReadonlySet<string>,
        expectedAction: string,
      ): string => {
        const cur = readDomStatus();
        if (cur.action !== expectedAction) {
          return "missing";
        }
        if (!cur.id || cur.id === priorId || seenIds.has(cur.id)) {
          return "waiting-new-id";
        }
        if (!cur.phase || cur.phase === "pending") {
          return "pending";
        }
        return cur.phase;
      };

      try {
        // 1) Non-loss P4 heartbeat + SKG reconciliation + teleop timer check while sitl-local Disarm is pending,
        //    followed by same-ID pending graph row and delayed confirmed graph row: NEVER reports PREEMPTED.
        const engagedOk = await controller.engageTeleop(
          skgStore.getVehicle(entityId)!,
        );
        expect(engagedOk).toBe(true);
        expect(controller.engaged).toBe(true);

        const disarmId1 = `boxbotix.bbops.robotics.uxs.command.s${sysid}t1000nboot111111111111c1`;
        const disarmBtn = host.querySelector<HTMLButtonElement>(
          '[data-testid="cmd-disarm"]',
        )!;
        disarmBtn.click();
        await Promise.resolve();
        await Promise.resolve();
        expect(pendingDeferreds).toHaveLength(1);
        pendingDeferreds.shift()!({
          ok: true,
          result: {
            command_id: disarmId1,
            sysid,
            ...(vkey !== undefined ? { vehicle_id: vkey } : {}),
            cmd_id: 31010,
            action: "disarm",
            phase: "pending",
            ack_result: -1,
            detail: "Awaiting COMMAND_ACK",
            issued_ms: clockMs,
          },
        });
        await Promise.resolve();
        await Promise.resolve();
        flushSync();
        expect(readDomStatus()).toMatchObject({
          id: disarmId1,
          phase: "pending",
          action: "disarm",
        });

        // In colliding endpoint-keyed mode, a sibling P1 event on 127.0.0.1:14562 (same sysid=2)
        // must keep collision active and must NOT disengage teleop or preempt the selected peer's pending Disarm!
        if (
          siblingEndpoint !== undefined &&
          siblingVkey !== undefined &&
          siblingEntityId !== undefined
        ) {
          clockMs += 10;
          telemetryStore.ingestRawFrame(
            buildTransitionFrame(sysid, {
              seq: 9,
              kind: "heartbeat_edge",
              armed: true,
              authority: "direct-crsf-override",
              companionMode: "hold-position",
              linkTier: "sitl-local",
              timestamp: clockMs,
              endpoint: siblingEndpoint,
              vehicleKey: siblingVkey,
              entityId: siblingEntityId,
            }),
          );
          upsertEndpointVehicle(
            siblingEndpoint,
            siblingVkey,
            "direct-crsf-override",
            true,
            "sitl-local",
            clockMs - baseMs,
          );
          flushSync();
          expect(
            buildStoreVehicleCollisionIndex(
              skgStore,
              telemetryStore,
            ).collidingSysIds.has(sysid),
          ).toBe(true);
          expect(controller.preemptionLatch).toBeNull();
          expect(controller.trackedPreemptionCount).toBe(1);
          expect(controller.latestCommand?.phase).toBe("pending");
          expect(readDomStatus()).toMatchObject({
            id: disarmId1,
            phase: "pending",
            action: "disarm",
          });
        }

        // Deliver disarmed P4 transition event before ACK AND reconcile SKG mcu-failsafe vehicle update.
        clockMs += 20;
        telemetryStore.ingestRawFrame(
          buildTransitionFrame(sysid, {
            seq: 10,
            kind: "heartbeat_edge",
            armed: false,
            authority: "mcu-failsafe",
            companionMode: "disarmed",
            linkTier: "sitl-local",
            timestamp: clockMs,
            ...(endpoint !== undefined ? { endpoint } : {}),
            ...(vkey !== undefined ? { vehicleKey: vkey, entityId } : {}),
          }),
        );
        upsertVehicle("mcu-failsafe", false, "sitl-local", clockMs - baseMs);
        flushSync();
        expect(
          buildStoreVehicleCollisionIndex(
            skgStore,
            telemetryStore,
          ).collidingSysIds.has(sysid),
        ).toBe(fixtureMode === "endpoint-keyed");
        expect(controller.engaged).toBe(false);
        expect(controller.preemptionLatch?.source).toBe("mcu-failsafe");
        expect(controller.latestCommand?.phase).toBe("pending");
        expect(readDomStatus().phase).toBe("pending");
        expect(readDomStatus().text).not.toContain("PREEMPTED");

        // Same-ID pending graph row keeps status pending.
        clockMs += 10;
        skgStore.ingestRawFrame(
          buildCommandEntityFrame({
            id: disarmId1,
            revision: rev++,
            sysid,
            ...(vkey !== undefined ? { target: entityId, peer: endpoint } : {}),
            cmdId: 31010,
            action: "disarm",
            phase: "pending",
            ackResult: -1,
            issuedMs: baseMs,
            updatedMs: clockMs,
          }),
        );
        flushSync();
        expect(controller.latestCommand?.phase).toBe("pending");
        expect(readDomStatus().phase).toBe("pending");

        // Later confirmed graph row settles to confirmed ("COMMAND ACCEPTED").
        clockMs += 15;
        skgStore.ingestRawFrame(
          buildCommandEntityFrame({
            id: disarmId1,
            revision: rev++,
            sysid,
            ...(vkey !== undefined ? { target: entityId, peer: endpoint } : {}),
            cmdId: 31010,
            action: "disarm",
            phase: "confirmed",
            ackResult: 0,
            issuedMs: baseMs,
            updatedMs: clockMs,
          }),
        );
        flushSync();
        expect(readDomStatus()).toMatchObject({
          id: disarmId1,
          phase: "confirmed",
          action: "disarm",
        });
        expect(readDomStatus().text).toContain("COMMAND ACCEPTED");

        // 2) Finding 2 regression: while disarmId1 remains confirmed ("disarm" contains substring "arm")
        //    and a new Arm POST + graph row are delayed, exact-action + fresh-ID binding never matches
        //    disarmId1, and rejects a delayed commit_unknown Arm even when telemetry independently reports ARMED.
        const seenIds = new Set<string>([disarmId1]);
        clockMs += 20;
        telemetryStore.ingestRawFrame(
          buildTransitionFrame(sysid, {
            seq: 11,
            kind: "heartbeat_edge",
            armed: false,
            authority: "companion-teleop",
            companionMode: "disarmed",
            linkTier: "sitl-local",
            timestamp: clockMs,
            ...(endpoint !== undefined ? { endpoint } : {}),
            ...(vkey !== undefined ? { vehicleKey: vkey, entityId } : {}),
          }),
        );
        upsertVehicle("companion-teleop", false, "sitl-local", 65);
        flushSync();

        const priorBeforeArm = readDomStatus().id;
        expect(priorBeforeArm).toBe(disarmId1);
        const armPromise = controller.sendDiscreteCommand(
          skgStore.getVehicle(entityId)!,
          "arm",
        );
        await Promise.resolve();
        expect(pendingDeferreds).toHaveLength(1);
        // Old confirmed disarm row is still on screen and its text contains "arm", but exact-action binding says "missing"!
        expect(readDomStatus().phase).toBe("confirmed");
        expect(readDomStatus().text.toLowerCase()).toContain("arm");
        expect(
          checkConfirmedForExactAction(priorBeforeArm, seenIds, "arm"),
        ).toBe("missing");

        // Vehicle telemetry independently reports ARMED while Arm settles as commit_unknown -> exact-action binding returns "commit_unknown" (!== "confirmed").
        clockMs += 20;
        telemetryStore.ingestRawFrame(
          buildTransitionFrame(sysid, {
            seq: 12,
            kind: "heartbeat_edge",
            armed: true,
            authority: "companion-teleop",
            companionMode: "teleop-velocity",
            linkTier: "sitl-local",
            timestamp: clockMs,
            ...(endpoint !== undefined ? { endpoint } : {}),
            ...(vkey !== undefined ? { vehicleKey: vkey, entityId } : {}),
          }),
        );
        upsertVehicle("companion-teleop", true, "sitl-local", 85);
        const armId1 = `boxbotix.bbops.robotics.uxs.command.s${sysid}t2000nboot111111111111c2`;
        pendingDeferreds.shift()!({
          ok: true,
          result: {
            command_id: armId1,
            sysid,
            ...(vkey !== undefined ? { vehicle_id: vkey } : {}),
            cmd_id: 31010,
            action: "arm",
            phase: "commit_unknown",
            ack_result: -1,
            detail: "COMMAND_ACK timed out",
            issued_ms: clockMs,
          },
        });
        await armPromise;
        flushSync();
        expect(
          checkConfirmedForExactAction(priorBeforeArm, seenIds, "arm"),
        ).toBe("commit_unknown");

        // 3) verifyEngagedVehicleLive P4 path + timeout settlement: engage teleop, flip SKG vehicle to mcu-failsafe
        //    while Disarm is pending and trigger timerCb (line 2335) -> teleop stops, latch sets, Disarm stays pending -> settles commit_unknown on timeout.
        expect(
          await controller.engageTeleop(skgStore.getVehicle(entityId)!),
        ).toBe(true);
        const disarmId2 = `boxbotix.bbops.robotics.uxs.command.s${sysid}t3000nboot111111111111c3`;
        const disarmReq2 = controller.sendDiscreteCommand(
          skgStore.getVehicle(entityId)!,
          "disarm",
        );
        await Promise.resolve();
        await Promise.resolve();
        pendingDeferreds.shift()!({
          ok: true,
          result: {
            command_id: disarmId2,
            sysid,
            ...(vkey !== undefined ? { vehicle_id: vkey } : {}),
            cmd_id: 31010,
            action: "disarm",
            phase: "pending",
            ack_result: -1,
            detail: "Awaiting COMMAND_ACK",
            issued_ms: clockMs,
          },
        });
        await disarmReq2;
        // Re-engage teleop before SKG-only mcu-failsafe update so verifyEngagedVehicleLive hits line 2335 directly while disarmId2 is pending!
        expect(
          await controller.engageTeleop(skgStore.getVehicle(entityId)!),
        ).toBe(true);
        // Update SKG store directly without mounting prop flush yet, then fire teleop renewal timer -> hits verifyEngagedVehicleLive line 2335!
        clockMs += 25;
        telemetryStore.ingestRawFrame(
          buildTransitionFrame(sysid, {
            seq: 13,
            kind: "heartbeat_edge",
            armed: true,
            authority: "companion-teleop",
            companionMode: "teleop-velocity",
            linkTier: "sitl-local",
            timestamp: clockMs - 5,
            ...(endpoint !== undefined ? { endpoint } : {}),
            ...(vkey !== undefined ? { vehicleKey: vkey, entityId } : {}),
          }),
        );
        upsertVehicle("mcu-failsafe", false, "sitl-local", 120);
        // Advance latest transition event away by updating SKG with newer observedAt (+120ms > +105ms)!
        expect(timerCb).not.toBeNull();
        timerCb!();
        flushSync();
        expect(controller.engaged).toBe(false);
        expect(controller.preemptionLatch?.source).toBe("mcu-failsafe");
        expect(controller.latestCommand?.id).toBe(disarmId2);
        expect(controller.latestCommand?.phase).toBe("pending");

        clockMs += 1500;
        skgStore.ingestRawFrame(
          buildCommandEntityFrame({
            id: disarmId2,
            revision: rev++,
            sysid,
            ...(vkey !== undefined ? { target: entityId, peer: endpoint } : {}),
            cmdId: 31010,
            action: "disarm",
            phase: "commit_unknown",
            ackResult: -1,
            issuedMs: baseMs + 100,
            updatedMs: clockMs,
          }),
        );
        flushSync();
        expect(readDomStatus()).toMatchObject({
          id: disarmId2,
          phase: "commit_unknown",
          action: "disarm",
        });

        // 4) Controls: P1 direct-crsf-override on pending Disarm, link_lost on pending Disarm (including after P4),
        //    non-sitl-local tier transition on P4 Disarm, and non-loss P4 on pending Hold Position ALL infer PREEMPTED!
        const controlCases = [
          {
            label: "p1-disarm",
            action: "disarm" as const,
            cmdCode: 31010,
            trigger: () => {
              telemetryStore.ingestRawFrame(
                buildTransitionFrame(sysid, {
                  seq: 20,
                  kind: "heartbeat_edge",
                  armed: true,
                  authority: "direct-crsf-override",
                  companionMode: "hold-position",
                  linkTier: "sitl-local",
                  timestamp: clockMs,
                  ...(endpoint !== undefined ? { endpoint } : {}),
                  ...(vkey !== undefined ? { vehicleKey: vkey, entityId } : {}),
                }),
              );
            },
          },
          {
            label: "p4-then-link-lost-disarm",
            action: "disarm" as const,
            cmdCode: 31010,
            trigger: () => {
              telemetryStore.ingestRawFrame(
                buildTransitionFrame(sysid, {
                  seq: 21,
                  kind: "heartbeat_edge",
                  armed: true,
                  authority: "mcu-failsafe",
                  companionMode: "hold-position",
                  linkTier: "sitl-local",
                  timestamp: clockMs,
                  ...(endpoint !== undefined ? { endpoint } : {}),
                  ...(vkey !== undefined ? { vehicleKey: vkey, entityId } : {}),
                }),
              );
              flushSync();
              expect(controller.latestCommand?.phase).toBe("pending");
              clockMs += 10;
              telemetryStore.ingestRawFrame(
                buildTransitionFrame(sysid, {
                  seq: 22,
                  kind: "link_lost",
                  armed: true,
                  authority: "mcu-failsafe",
                  companionMode: "hold-position",
                  linkTier: "sitl-local",
                  timestamp: clockMs,
                  ...(endpoint !== undefined ? { endpoint } : {}),
                  ...(vkey !== undefined ? { vehicleKey: vkey, entityId } : {}),
                }),
              );
            },
          },
          {
            label: "reconcile-p4-with-link-lost-disarm",
            action: "disarm" as const,
            cmdCode: 31010,
            preResolve: () => {
              // link_lost arrives while HTTP submitCommand is still in flight (before optimisticByKey holds ctrlCmdId),
              // so reconcileVehicle on mcu-failsafe + linkState.linkLost=true is the sole path preempting it!
              clockMs += 5;
              telemetryStore.ingestRawFrame(
                buildTransitionFrame(sysid, {
                  seq: 25,
                  kind: "link_lost",
                  armed: true,
                  authority: "mcu-failsafe",
                  companionMode: "hold-position",
                  linkTier: "sitl-local",
                  timestamp: clockMs,
                  ...(endpoint !== undefined ? { endpoint } : {}),
                  ...(vkey !== undefined ? { vehicleKey: vkey, entityId } : {}),
                }),
              );
            },
            trigger: () => {
              clockMs += 5;
              upsertVehicle(
                "mcu-failsafe",
                true,
                "sitl-local",
                clockMs - baseMs,
              );
              controller.reconcileVehicle(skgStore.getVehicle(entityId)!);
            },
          },
          {
            label: "p4-non-sitl-tier-disarm",
            action: "disarm" as const,
            cmdCode: 31010,
            trigger: () => {
              telemetryStore.ingestRawFrame(
                buildTransitionFrame(sysid, {
                  seq: 23,
                  kind: "heartbeat_edge",
                  armed: true,
                  authority: "mcu-failsafe",
                  companionMode: "hold-position",
                  linkTier: "direct-bench",
                  timestamp: clockMs,
                  ...(endpoint !== undefined ? { endpoint } : {}),
                  ...(vkey !== undefined ? { vehicleKey: vkey, entityId } : {}),
                }),
              );
            },
          },
          {
            label: "p4-hold-position",
            action: "hold-position" as const,
            cmdCode: 17,
            trigger: () => {
              telemetryStore.ingestRawFrame(
                buildTransitionFrame(sysid, {
                  seq: 24,
                  kind: "heartbeat_edge",
                  armed: true,
                  authority: "mcu-failsafe",
                  companionMode: "hold-position",
                  linkTier: "sitl-local",
                  timestamp: clockMs,
                  ...(endpoint !== undefined ? { endpoint } : {}),
                  ...(vkey !== undefined ? { vehicleKey: vkey, entityId } : {}),
                }),
              );
            },
          },
        ];

        let ctrlSeq = 4;
        for (const tc of controlCases) {
          clockMs += 50;
          telemetryStore.ingestRawFrame(
            buildTransitionFrame(sysid, {
              seq: 40 + ctrlSeq * 2,
              kind: "link_restored",
              armed: true,
              authority: "companion-teleop",
              companionMode: "teleop-velocity",
              linkTier: "sitl-local",
              timestamp: clockMs - 1,
              ...(endpoint !== undefined ? { endpoint } : {}),
              ...(vkey !== undefined ? { vehicleKey: vkey, entityId } : {}),
            }),
          );
          telemetryStore.ingestRawFrame(
            buildTransitionFrame(sysid, {
              seq: 41 + ctrlSeq * 2,
              kind: "heartbeat_edge",
              armed: true,
              authority: "companion-teleop",
              companionMode: "teleop-velocity",
              linkTier: "sitl-local",
              timestamp: clockMs,
              ...(endpoint !== undefined ? { endpoint } : {}),
              ...(vkey !== undefined ? { vehicleKey: vkey, entityId } : {}),
            }),
          );
          upsertVehicle(
            "companion-teleop",
            true,
            "sitl-local",
            clockMs - baseMs,
          );
          flushSync();

          const ctrlCmdId = `boxbotix.bbops.robotics.uxs.command.s${sysid}t${4000 + ctrlSeq * 100}nboot111111111111c${ctrlSeq}`;
          ctrlSeq += 1;
          const req = controller.sendDiscreteCommand(
            skgStore.getVehicle(entityId)!,
            tc.action,
          );
          await Promise.resolve();
          await Promise.resolve();
          if ("preResolve" in tc && typeof tc.preResolve === "function") {
            tc.preResolve();
          }
          pendingDeferreds.shift()!({
            ok: true,
            result: {
              command_id: ctrlCmdId,
              sysid,
              ...(vkey !== undefined ? { vehicle_id: vkey } : {}),
              cmd_id: tc.cmdCode,
              action: tc.action,
              phase: "pending",
              ack_result: -1,
              detail: "Awaiting COMMAND_ACK",
              issued_ms: clockMs,
            },
          });
          await req;
          flushSync();
          expect(readDomStatus().phase, tc.label).toBe("pending");

          clockMs += 10;
          tc.trigger();
          flushSync();
          expect(
            buildStoreVehicleCollisionIndex(
              skgStore,
              telemetryStore,
            ).collidingSysIds.has(sysid),
            tc.label,
          ).toBe(fixtureMode === "endpoint-keyed");
          expect(controller.latestCommand?.phase, tc.label).toBe("preempted");
          expect(readDomStatus().phase, tc.label).toBe("preempted");
          expect(readDomStatus().text, tc.label).toContain("PREEMPTED");
        }
      } finally {
        unmount(panel);
        host.remove();
        controller.dispose();
        telemetryStore.disconnect();
        skgStore.disconnect();
      }
    }
  });

  // spec: cop-ui / Convex boustrophedon survey generation, 2D SITL mission planning drawer, and live progress overlay
  it("validates POST /control/mission/download wire identity, 0..=128 sequential waypoints, inclusive [-900000000,900000000] / [-1800000000,1800000000] lat_e7/lon_e7 bounds, and restored-route freshness floors", async () => {
    const recordedCalls: Array<{
      readonly url: string;
      readonly method: string;
      readonly body: unknown;
    }> = [];
    let nextStatus = 200;
    let nextBodyText = "";

    const client = createControlClient({
      baseUrl: "http://127.0.0.1:18080",
      fetchImpl: (async (input, init) => {
        recordedCalls.push({
          url: String(input),
          method: init?.method ?? "GET",
          body:
            typeof init?.body === "string" ? JSON.parse(init.body) : undefined,
        });
        return new Response(nextBodyText, {
          status: nextStatus,
          headers: { "Content-Type": "application/json" },
        });
      }) as typeof fetch,
    });

    const vkeyA = "v4-127-0-0-1-p14561-s2";
    const reqA = { sysid: 2, vehicle_id: vkeyA } as const;

    // 1. Empty store (count = 0, items = []) round-trips cleanly.
    nextStatus = 200;
    nextBodyText = JSON.stringify({
      ok: true,
      result: {
        vehicle_id: vkeyA,
        entity_id: `boxbotix.local.robotics.uxs.vehicle.${vkeyA}`,
        endpoint: "127.0.0.1:14561",
        sysid: 2,
        count: 0,
        items: [],
      },
    });
    const emptyResp = await client.downloadMission!(reqA);
    expect(recordedCalls.at(-1)).toEqual({
      url: `http://127.0.0.1:18080${CONTROL_MISSION_DOWNLOAD_PATH}`,
      method: "POST",
      body: reqA,
    });
    expect(emptyResp).toEqual({
      ok: true,
      result: {
        vehicle_id: vkeyA,
        entity_id: `boxbotix.local.robotics.uxs.vehicle.${vkeyA}`,
        endpoint: "127.0.0.1:14561",
        sysid: 2,
        count: 0,
        items: [],
      },
    });

    // 2. Exact inclusive lat_e7 / lon_e7 endpoints (-900000000, 900000000, -1800000000, 1800000000),
    //    both supported coordinate frames, Go omitempty accept_radius_m, [0.5, 50.0] accept_radius_m bounds,
    //    and null / finite yaw_deg succeed.
    nextBodyText = JSON.stringify({
      ok: true,
      result: {
        vehicle_id: vkeyA,
        sysid: 2,
        count: 2,
        items: [
          {
            seq: 0,
            frame: "global-relative-alt-int",
            lat_e7: MIN_MISSION_LAT_E7,
            lon_e7: MIN_MISSION_LON_E7,
            alt_m: 0,
            yaw_deg: null, // accept_radius_m omitted as Go json:",omitempty" emits for 0
          },
          {
            seq: 1,
            frame: "global-int",
            lat_e7: MAX_MISSION_LAT_E7,
            lon_e7: MAX_MISSION_LON_E7,
            alt_m: 12.5,
            accept_radius_m: 50,
            yaw_deg: -180,
          },
        ],
      },
    });
    const boundaryOkResp = await client.downloadMission!(reqA);
    expect(boundaryOkResp).toEqual({
      ok: true,
      result: {
        vehicle_id: vkeyA,
        sysid: 2,
        count: 2,
        items: [
          {
            seq: 0,
            frame: "global-relative-alt-int",
            lat_e7: -900_000_000,
            lon_e7: -1_800_000_000,
            alt_m: 0,
            accept_radius_m: 0,
            yaw_deg: null,
          },
          {
            seq: 1,
            frame: "global-int",
            lat_e7: 900_000_000,
            lon_e7: 1_800_000_000,
            alt_m: 12.5,
            accept_radius_m: 50,
            yaw_deg: -180,
          },
        ],
      },
    });

    // Also verify accept_radius_m = 0.5 lower positive bound and 128-item capacity ceiling.
    const maxCapItems = Array.from({ length: 128 }, (_, idx) => ({
      seq: idx,
      frame: "global-relative-alt-int" as const,
      lat_e7: 377_749_000 + idx,
      lon_e7: -1_224_194_000 + idx,
      alt_m: 0,
      accept_radius_m: idx === 0 ? 0.5 : 0,
      yaw_deg: idx % 2 === 0 ? null : 90,
    }));
    nextBodyText = JSON.stringify({
      ok: true,
      result: {
        vehicle_id: vkeyA,
        sysid: 2,
        count: 128,
        items: maxCapItems,
      },
    });
    const maxCapResp = await client.downloadMission!(reqA);
    expect(maxCapResp.ok).toBe(true);
    if (maxCapResp.ok) {
      expect(maxCapResp.result.count).toBe(128);
      expect(maxCapResp.result.items).toHaveLength(128);
    }

    // 3. One unit outside each geographic limit (-900000001, 900000001, -1800000001, 1800000001),
    //    fractional coordinates, count > 128, mismatched count/items, non-sequential seq,
    //    unsupported frame, bad accept_radius_m / yaw_deg, wrong peer identity, and truncated 200 fail closed (502).
    const baseValidWp = {
      seq: 0,
      frame: "global-relative-alt-int",
      lat_e7: 377_749_000,
      lon_e7: -1_224_194_000,
      alt_m: 0,
      accept_radius_m: 0,
      yaw_deg: null,
    };
    const badDownloadBodies: readonly string[] = [
      "{truncated",
      JSON.stringify({ ok: true }),
      JSON.stringify({
        ok: true,
        result: { sysid: 2, count: 0, items: [] }, // missing endpoint vehicle_id
      }),
      JSON.stringify({
        ok: true,
        result: {
          vehicle_id: "v4-127-0-0-1-p14562-s2",
          sysid: 2,
          count: 0,
          items: [],
        }, // wrong colliding peer
      }),
      JSON.stringify({
        ok: true,
        result: { vehicle_id: vkeyA, sysid: 2, count: -1, items: [] },
      }),
      JSON.stringify({
        ok: true,
        result: {
          vehicle_id: vkeyA,
          sysid: 2,
          count: 129,
          items: Array.from({ length: 129 }, (_, idx) => ({
            ...baseValidWp,
            seq: idx,
          })),
        },
      }),
      JSON.stringify({
        ok: true,
        result: {
          vehicle_id: vkeyA,
          sysid: 2,
          count: 2,
          items: [baseValidWp],
        },
      }),
      JSON.stringify({
        ok: true,
        result: {
          vehicle_id: vkeyA,
          sysid: 2,
          count: 1,
          items: [{ ...baseValidWp, seq: 1 }],
        },
      }),
      JSON.stringify({
        ok: true,
        result: {
          vehicle_id: vkeyA,
          sysid: 2,
          count: 1,
          items: [{ ...baseValidWp, frame: "local-ned" }],
        },
      }),
      JSON.stringify({
        ok: true,
        result: {
          vehicle_id: vkeyA,
          sysid: 2,
          count: 1,
          items: [{ ...baseValidWp, lat_e7: MIN_MISSION_LAT_E7 - 1 }], // -900000001
        },
      }),
      JSON.stringify({
        ok: true,
        result: {
          vehicle_id: vkeyA,
          sysid: 2,
          count: 1,
          items: [{ ...baseValidWp, lat_e7: MAX_MISSION_LAT_E7 + 1 }], // 900000001
        },
      }),
      JSON.stringify({
        ok: true,
        result: {
          vehicle_id: vkeyA,
          sysid: 2,
          count: 1,
          items: [{ ...baseValidWp, lon_e7: MIN_MISSION_LON_E7 - 1 }], // -1800000001
        },
      }),
      JSON.stringify({
        ok: true,
        result: {
          vehicle_id: vkeyA,
          sysid: 2,
          count: 1,
          items: [{ ...baseValidWp, lon_e7: MAX_MISSION_LON_E7 + 1 }], // 1800000001
        },
      }),
      JSON.stringify({
        ok: true,
        result: {
          vehicle_id: vkeyA,
          sysid: 2,
          count: 1,
          items: [{ ...baseValidWp, lat_e7: 377_749_000.5 }],
        },
      }),
      JSON.stringify({
        ok: true,
        result: {
          vehicle_id: vkeyA,
          sysid: 2,
          count: 1,
          items: [{ ...baseValidWp, accept_radius_m: 0.49 }],
        },
      }),
      JSON.stringify({
        ok: true,
        result: {
          vehicle_id: vkeyA,
          sysid: 2,
          count: 1,
          items: [{ ...baseValidWp, accept_radius_m: 50.01 }],
        },
      }),
      JSON.stringify({
        ok: true,
        result: {
          vehicle_id: vkeyA,
          sysid: 2,
          count: 1,
          items: [{ ...baseValidWp, yaw_deg: "north" }],
        },
      }),
      JSON.stringify({
        ok: true,
        result: {
          vehicle_id: vkeyA,
          sysid: 2,
          count: 1,
          items: [
            {
              seq: 0,
              frame: "global-relative-alt-int",
              lat_e7: 377_749_000,
              lon_e7: -1_224_194_000,
              alt_m: 0,
            }, // missing yaw_deg (undefined instead of null/number)
          ],
        },
      }),
    ];

    for (const badBody of badDownloadBodies) {
      nextStatus = 200;
      nextBodyText = badBody;
      const resp = await client.downloadMission!(reqA);
      expect(resp).toMatchObject({
        ok: false,
        error: { code: "malformed_response", status: 502 },
      });
    }

    // Direct validateMissionDownloadResponse check on synthetic 200 failure envelope.
    expect(
      validateMissionDownloadResponse(
        {
          ok: false,
          error: { code: "http_200", message: "empty", status: 200 },
        },
        reqA,
      ),
    ).toMatchObject({
      ok: false,
      error: { code: "malformed_response", status: 502 },
    });

    // 4. Restored-route freshness floor derivation across paused (reachedObs < missionObs),
    //    not-started (withholds pre-ready reachedseq), and mismatched-total SKG lag.
    const twoWps = boundaryOkResp.ok ? boundaryOkResp.result.items : [];
    expect(twoWps).toHaveLength(2);

    const skgRig = new MockWebSocketRig();
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:18082/ws",
      createSocket: skgRig.createSocket,
    });
    skgStore.connect();
    skgRig.latest.serverOpen();

    const putMissionEntity = (
      rev: number,
      state: string,
      seq: number,
      total: number,
      obsIso: string,
      reachedSeq?: number,
      reachedIso?: string,
    ): VehicleEntityState => {
      const base = buildVehicleStoredPayload(
        2,
        {
          "uxs.domain.kind": "rover",
          "uxs.link.tier": "sitl-local",
          "uxs.mission.state": state,
          "uxs.mission.seq": seq,
          "uxs.mission.total": total,
          ...(reachedSeq !== undefined
            ? { "uxs.mission.reachedseq": reachedSeq }
            : {}),
        },
        { vehicleKey: vkeyA, observedAt: obsIso },
      );
      const patchedTriples = base.triples.map((t) => {
        if (t.predicate === "uxs.mission.reachedseq" && reachedIso) {
          return { ...t, timestamp: reachedIso };
        }
        if (t.predicate.startsWith("uxs.mission.")) {
          return { ...t, timestamp: obsIso };
        }
        return t;
      });
      skgRig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: base.id,
          revision: rev,
          payload: { ...base, triples: patchedTriples },
        }),
      );
      if (rev === 1) {
        skgRig.latest.serverMessage(
          JSON.stringify({
            type: "synced",
            bucket: "ENTITY_STATES",
            revision: rev,
          }),
        );
      }
      return skgStore.getCommandableVehicle(base.id)!;
    };

    try {
      // (a) Paused where #46 reached WP 1 at .100Z BEFORE #42 paused at .250Z (first-read session without upload floors): both attribute!
      const pausedVeh = putMissionEntity(
        1,
        "paused",
        1,
        2,
        "2026-12-31T12:00:10.250000000Z",
        0,
        "2026-12-31T12:00:08.100000000Z",
      );
      const pausedEntry = buildRestoredMissionEntry(
        twoWps,
        pausedVeh.mission,
        pausedVeh.mission,
      );
      expect(pausedEntry).not.toBeNull();
      expect(pausedEntry!.commitAfter).toBe("2026-12-31T12:00:10.250000000Z");
      expect(pausedEntry!.reachedCommitAfter).toBe(
        "2026-12-31T12:00:08.100000000Z",
      );
      expect(evaluateCommittedMissionEntry(pausedEntry!, pausedVeh)).toEqual({
        keepRoute: true,
        attributeProgress: true,
        attributeReached: true,
      });

      // (b) Ready ("not-started") with stale pre-ready reachedseq at .100Z withholds reached attribution!
      const readyVeh = putMissionEntity(
        2,
        "not-started",
        0,
        2,
        "2026-12-31T12:00:12.000000000Z",
        0,
        "2026-12-31T12:00:08.100000000Z",
      );
      const readyEntry = buildRestoredMissionEntry(
        twoWps,
        readyVeh.mission,
        readyVeh.mission,
      );
      expect(readyEntry).not.toBeNull();
      expect(evaluateCommittedMissionEntry(readyEntry!, readyVeh)).toEqual({
        keepRoute: true,
        attributeProgress: true,
        attributeReached: false,
      });

      // (c) Independent lower-bound preservation across route refreshes:
      //     (c1) Both #42 and #46 stale (< upload floor .500Z): clamps both floors to .500Z and withholds both!
      const uploadFloorNs = parseMissionTimestampNs(
        "2026-12-31T12:00:15.500000000Z",
      )!;
      const bothStaleRefresh = buildRestoredMissionEntry(
        twoWps,
        pausedVeh.mission,
        pausedVeh.mission,
        { progressFloorNs: uploadFloorNs, reachedFloorNs: uploadFloorNs },
      )!;
      expect(bothStaleRefresh.commitAfter).toBe(
        "2026-12-31T12:00:15.500000000Z",
      );
      expect(bothStaleRefresh.reachedCommitAfter).toBe(
        "2026-12-31T12:00:15.500000000Z",
      );
      expect(
        evaluateCommittedMissionEntry(bothStaleRefresh, pausedVeh),
      ).toEqual({
        keepRoute: true,
        attributeProgress: false,
        attributeReached: false,
      });

      //     (c2) Fresh Active #42 (.800Z > .500Z) with stale #46 (.100Z < .500Z):
      //          attributes #42 while clamping #46 floor at .500Z independently!
      const fresh42Stale46Veh = putMissionEntity(
        3,
        "active",
        1,
        2,
        "2026-12-31T12:00:15.800000000Z",
        0,
        "2026-12-31T12:00:08.100000000Z",
      );
      const splitRefresh = buildRestoredMissionEntry(
        twoWps,
        fresh42Stale46Veh.mission,
        fresh42Stale46Veh.mission,
        { progressFloorNs: uploadFloorNs, reachedFloorNs: uploadFloorNs },
      )!;
      expect(splitRefresh.commitAfter).toBe("2026-12-31T12:00:15.800000000Z");
      expect(splitRefresh.reachedCommitAfter).toBe(
        "2026-12-31T12:00:15.500000000Z",
      );
      expect(
        evaluateCommittedMissionEntry(splitRefresh, fresh42Stale46Veh),
      ).toEqual({
        keepRoute: true,
        attributeProgress: true,
        attributeReached: false,
      });

      //     (c3) Equality at the upload boundary (#42 === .500Z and #46 === .500Z): both attribute!
      const boundaryEqVeh = putMissionEntity(
        4,
        "active",
        1,
        2,
        "2026-12-31T12:00:15.500000000Z",
        0,
        "2026-12-31T12:00:15.500000000Z",
      );
      const boundaryEqRefresh = buildRestoredMissionEntry(
        twoWps,
        boundaryEqVeh.mission,
        boundaryEqVeh.mission,
        { progressFloorNs: uploadFloorNs, reachedFloorNs: uploadFloorNs },
      )!;
      expect(
        evaluateCommittedMissionEntry(boundaryEqRefresh, boundaryEqVeh),
      ).toEqual({
        keepRoute: true,
        attributeProgress: true,
        attributeReached: true,
      });

      // (d) Mismatched SKG total or no-mission fails closed (returns null so cleared/mismatched plans are never republished).
      const stale6Veh = putMissionEntity(
        5,
        "active",
        4,
        6,
        "2026-12-31T12:00:20.500000000Z",
        3,
        "2026-12-31T12:00:20.400000000Z",
      );
      expect(
        buildRestoredMissionEntry(twoWps, stale6Veh.mission, stale6Veh.mission),
      ).toBeNull();
      const clearedVeh = putMissionEntity(
        6,
        "no-mission",
        0,
        65535,
        "2026-12-31T12:00:21.000000000Z",
      );
      expect(
        buildRestoredMissionEntry(
          twoWps,
          clearedVeh.mission,
          clearedVeh.mission,
        ),
      ).toBeNull();

      // (e) Floor-only attribution without committed geometry (evaluateMissionFloorAttribution)
      //     and mid-flight stale no-mission replay protection on buildRestoredMissionEntry:
      expect(
        evaluateMissionFloorAttribution(pausedVeh, {
          progressFloorNs: null,
          reachedFloorNs: null,
        }),
      ).toEqual({
        attributeProgress: true,
        attributeReached: true,
      });
      expect(
        evaluateMissionFloorAttribution(readyVeh, {
          progressFloorNs: null,
          reachedFloorNs: null,
        }),
      ).toEqual({
        attributeProgress: true,
        attributeReached: false,
      });
      expect(
        evaluateMissionFloorAttribution(pausedVeh, {
          progressFloorNs: uploadFloorNs,
          reachedFloorNs: uploadFloorNs,
        }),
      ).toEqual({
        attributeProgress: false,
        attributeReached: false,
      });
      expect(
        evaluateMissionFloorAttribution(fresh42Stale46Veh, {
          progressFloorNs: uploadFloorNs,
          reachedFloorNs: uploadFloorNs,
        }),
      ).toEqual({
        attributeProgress: true,
        attributeReached: false,
      });
      const stale42Fresh46Veh = putMissionEntity(
        7,
        "paused",
        1,
        2,
        "2026-12-31T12:00:10.250000000Z",
        0,
        "2026-12-31T12:00:15.800000000Z",
      );
      expect(
        evaluateMissionFloorAttribution(stale42Fresh46Veh, {
          progressFloorNs: uploadFloorNs,
          reachedFloorNs: uploadFloorNs,
        }),
      ).toEqual({
        attributeProgress: false,
        attributeReached: true,
      });
      const stalePreEpisodeNoMissionVeh = putMissionEntity(
        8,
        "no-mission",
        0,
        65535,
        "2026-12-31T12:00:00.000000000Z",
      );
      const midFlightStaleReplayEntry = buildRestoredMissionEntry(
        twoWps,
        pausedVeh.mission,
        stalePreEpisodeNoMissionVeh.mission,
      );
      expect(midFlightStaleReplayEntry).not.toBeNull();
      expect(midFlightStaleReplayEntry!.commitAfter).toBe(
        "2026-12-31T12:00:10.250000000Z",
      );

      // (f) MissionPlanStore rejects stale pre-episode no-mission replay across failed and succeeded reads
      //     with zero local upload, while accepting a genuinely newer clear:
      const planStore = createMissionPlanStore();
      const unbindSkg = planStore.bindSkgStore(skgStore);
      try {
        const v0 = putMissionEntity(
          9,
          "no-mission",
          0,
          65535,
          "2026-12-31T12:00:00.000000000Z",
        );
        const v10 = putMissionEntity(
          10,
          "paused",
          1,
          2,
          "2026-12-31T12:00:10.000000000Z",
          0,
          "2026-12-31T12:00:08.000000000Z",
        );
        expect(planStore.canAutoRead(v10)).toBe(true);
        let dlCount = 0;
        await planStore.downloadPlan({
          vehicle: v10,
          skgStore,
          manual: false,
          client: {
            submitCommand: async () => {
              throw new Error("unexpected submitCommand");
            },
            submitTeleop: async () => {
              throw new Error("unexpected submitTeleop");
            },
            downloadMission: async () => {
              dlCount += 1;
              return {
                ok: false,
                error: {
                  code: "mission_commit_unknown",
                  message: "download timeout",
                  status: 504,
                },
              };
            },
          },
        });
        const v10Key = resolveVehicleKey(v10);
        expect(dlCount).toBe(1);
        expect(planStore.isAutoReadLatched(v10Key)).toBe(true);
        expect(planStore.getTransferError(v10Key)?.error.code).toBe(
          "mission_commit_unknown",
        );

        // Replay t=0 no-mission at higher revision (11), then t=10 paused at revision (12):
        putMissionEntity(
          11,
          "no-mission",
          0,
          65535,
          v0.mission!.missionObservedAt!,
        );
        const v10Replayed = putMissionEntity(
          12,
          "paused",
          1,
          2,
          "2026-12-31T12:00:10.000000000Z",
          0,
          "2026-12-31T12:00:08.000000000Z",
        );
        expect(planStore.isAutoReadLatched(v10Key)).toBe(true);
        expect(planStore.canAutoRead(v10Replayed)).toBe(false);
        expect(planStore.getTransferError(v10Key)?.error.code).toBe(
          "mission_commit_unknown",
        );

        // Genuinely newer clear at t=20 resets the episode and allows one read for t=30 plan:
        putMissionEntity(
          13,
          "no-mission",
          0,
          65535,
          "2026-12-31T12:00:20.000000000Z",
        );
        expect(planStore.isAutoReadLatched(v10Key)).toBe(false);
        expect(planStore.getTransferError(v10Key)?.error.code ?? null).toBe(
          null,
        );
        const v30 = putMissionEntity(
          14,
          "paused",
          0,
          2,
          "2026-12-31T12:00:30.000000000Z",
        );
        expect(planStore.canAutoRead(v30)).toBe(true);

        // (g) Round-3 newestAcceptedObsNs monotonic episode freshness (t=10 -> t=30 -> stale t=20 vs equal-time t=30 tie)
        //     and explicit hasConfirmedUpload lifecycle:
        expect(planStore.hasConfirmedUpload(v10Key)).toBe(false);
        await planStore.downloadPlan({
          vehicle: v30,
          skgStore,
          manual: false,
          client: {
            submitCommand: async () => {
              throw new Error("unexpected submitCommand");
            },
            submitTeleop: async () => {
              throw new Error("unexpected submitTeleop");
            },
            downloadMission: async () => ({
              ok: true,
              result: {
                sysid: 2,
                vehicle_id: v10Key,
                count: twoWps.length,
                items: twoWps,
              },
            }),
          },
        });
        expect(planStore.getCommitted(v10Key)?.waypoints).toEqual(twoWps);
        expect(planStore.hasConfirmedUpload(v10Key)).toBe(false);

        const v50Active = putMissionEntity(
          15,
          "active",
          1,
          2,
          "2026-12-31T12:00:50.000000000Z",
        );
        expect(planStore.getNewestAcceptedObsNs(v10Key)).toBe(
          parseMissionTimestampNs("2026-12-31T12:00:50.000000000Z"),
        );

        // Stale no-mission at t=30 and t=40 (< t=50) MUST NOT delete established route or lower newestAcceptedObsNs:
        putMissionEntity(
          16,
          "no-mission",
          0,
          65535,
          "2026-12-31T12:00:30.000000000Z",
        );
        putMissionEntity(
          17,
          "no-mission",
          0,
          65535,
          "2026-12-31T12:00:40.000000000Z",
        );
        expect(planStore.getCommitted(v10Key)?.waypoints).toEqual(twoWps);
        expect(planStore.isAutoReadLatched(v10Key)).toBe(true);
        expect(planStore.getNewestAcceptedObsNs(v10Key)).toBe(
          parseMissionTimestampNs("2026-12-31T12:00:50.000000000Z"),
        );

        // Equal-timestamp tie at t=50 (higher KV revision) is a real clear ending the episode:
        putMissionEntity(
          18,
          "no-mission",
          0,
          65535,
          "2026-12-31T12:00:50.000000000Z",
        );
        expect(planStore.getCommitted(v10Key)).toBeNull();
        expect(planStore.isAutoReadLatched(v10Key)).toBe(false);

        // Confirmed upload sets hasConfirmedUpload=true; confirmed clear removes it and sets newestAcceptedObsNs to preClear + 1n:
        planStore.recordUploadCommitAfter(
          v10Key,
          "2026-12-31T12:01:00.000000000Z",
        );
        expect(planStore.hasConfirmedUpload(v10Key)).toBe(true);
        planStore.recordClearConfirmed(
          v10Key,
          "2026-12-31T12:01:00.000000000Z",
          v50Active,
        );
        expect(planStore.hasConfirmedUpload(v10Key)).toBe(false);
        expect(planStore.getNewestAcceptedObsNs(v10Key)).toBe(
          parseMissionTimestampNs("2026-12-31T12:01:00.000000000Z")! + 1n,
        );
      } finally {
        unbindSkg();
      }
    } finally {
      skgStore.disconnect();
    }
  });
});
