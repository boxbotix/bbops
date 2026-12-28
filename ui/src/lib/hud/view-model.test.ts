// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { flushSync, mount, unmount } from "svelte";
import { describe, expect, it, vi } from "vitest";
import AuthorityBanner from "../components/AuthorityBanner.svelte";
import TacticalCanvas from "../components/TacticalCanvas.svelte";
import VehicleHud from "../components/VehicleHud.svelte";
import {
  type ExternalContactEntityState,
  type SkgTriple,
  type VehicleEntityState,
  createSkgStore,
} from "../stores/skg.svelte";
import { createTelemetryStore } from "../stores/telemetry.svelte";
import { MockWebSocketRig } from "../stores/test-helpers";
import { createViewportStore } from "../stores/viewport.svelte";
import type { WebSocketLike } from "../stores/ws-client";
import {
  NedGridAdapter,
  computeCrabAngleVectors,
  resolveVehicleSafetyTone,
} from "../viewport/ned-grid";
import {
  COP_DESKTOP_MIN_HEIGHT_PX,
  COP_DESKTOP_MIN_WIDTH_PX,
  COP_SOLO_SECTIONS,
  COP_WIDE_MIN_WIDTH_PX,
  type CopPanelName,
  type CopPanelOverrides,
  HUD_READOUT_THROTTLE_MS,
  HARDWARE_ARM_SWITCH_REASON,
  HOLD_CONFIRM_DURATION_MS,
  INITIAL_COP_PANEL_OVERRIDES,
  QUADCOPTER_GROUNDED_MAX_ALT_M,
  QUADCOPTER_GROUNDED_MAX_SPEED_MPS,
  type ResolvedVehiclePose,
  SKG_VEHICLE_FRESH_MS,
  USV_HUD_CRAB_DEADBAND_MPS,
  VEHICLE_FRESH_DEFAULT_MS,
  VEHICLE_FRESH_SUPERVISORY_MS,
  buildExternalContactSummary,
  buildFaultedOwnshipEntries,
  buildFilmstripItems,
  buildHealthStrip,
  buildVehicleBannerView,
  buildVehicleCollisionIndex,
  classifyCopViewportTier,
  closeCopPanelOnEscape,
  computeFlightMetrics,
  deriveControlButtonEnablement,
  deriveFallbackP2Readiness,
  doesVehicleCollide,
  evaluatePoisonedVehicleFreshness,
  evaluateVehicleFreshness,
  evaluateVehicleSafetySeverity,
  formatArmedBadge,
  formatAuthorityBadge,
  formatCompactObservationAge,
  formatHudVehicleLabel,
  formatLinkTierBadge,
  formatLiveVideoStaleCopy,
  formatObservationAge,
  formatRosterVehicleLabel,
  formatVehicleHudReadouts,
  formatVehicleTargetTag,
  measureDistinctTelemetryFreshness,
  quaternionToEulerDeg,
  resolveCopPanelLayout,
  resolveDisarmGuardState,
  resolveLiveVehiclePose,
  resolveVehicleFreshnessThresholdMs,
  revealCopInspectorOnSelect,
  selectBannerPresentation,
  selectFilmstripItems,
  shouldRefreshHudReadout,
  stepTablistIndex,
  summarizeFleetHealth,
  summarizeStreamReadiness,
  toggleCopPanel,
} from "./view-model";

function eulerRadToQuaternionWxyz(
  rollRad: number,
  pitchRad: number,
  yawRad: number,
): [number, number, number, number] {
  const cr = Math.cos(rollRad * 0.5);
  const sr = Math.sin(rollRad * 0.5);
  const cp = Math.cos(pitchRad * 0.5);
  const sp = Math.sin(pitchRad * 0.5);
  const cy = Math.cos(yawRad * 0.5);
  const sy = Math.sin(yawRad * 0.5);
  return [
    cr * cp * cy + sr * sp * sy,
    sr * cp * cy - cr * sp * sy,
    cr * sp * cy + sr * cp * sy,
    cr * cp * sy - sr * sp * cy,
  ];
}

function makeSampleVehicle(
  overrides: Partial<VehicleEntityState> = {},
): VehicleEntityState {
  return {
    id: "boxbotix.local.robotics.uxs.vehicle.1",
    kind: "uxs-vehicle",
    title: "Quad-1",
    org: "boxbotix",
    platform: "local",
    sysid: 1,
    domain: "quadcopter",
    authority: "companion-teleop",
    companionMode: "teleop-velocity",
    linkTier: "mesh-high-rate",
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
      maxLoopDtUs: 1350,
      rttUs: 420,
    },
    attitudeQuaternion: [1, 0, 0, 0],
    attitudeRates: [0, 0, 0],
    ned: [10, -4, -18],
    velocityNed: [3, 4, -1.5],
    headingDeg: 90,
    location: { latitude: 30.2672, longitude: -97.7431, altitude: 168 },
    kvRevision: 4,
    updatedAt: "2026-11-24T12:00:00Z",
    poisoned: false,
    poisonError: null,
    indexingProfile: "full",
    source: "mavlink-ingest",
    observedAt: "2026-11-24T12:00:00Z",
    receivedAt: "2026-11-24T12:00:00Z",
    expiresAt: null,
    uncertaintyMeters: null,
    feedStatus: "live",
    triples: [],
    ...overrides,
  };
}

function makeSampleExternalContact(
  overrides: Partial<ExternalContactEntityState> = {},
): ExternalContactEntityState {
  return {
    id: "boxbotix.local.tak.cot.contact.alpha1",
    kind: "external-contact",
    title: null,
    contactType: "a-f-G-U-C",
    location: { latitude: 30.268, longitude: -97.742, altitude: null },
    kvRevision: 2,
    updatedAt: null,
    poisoned: false,
    poisonError: null,
    indexingProfile: null,
    source: null,
    observedAt: null,
    receivedAt: null,
    expiresAt: null,
    uncertaintyMeters: null,
    feedStatus: "unknown",
    triples: [],
    ...overrides,
  };
}

describe("HUD attitude extraction, P1-P4 badges, and external-contact isolation", () => {
  // spec: cop-ui / Primary attitude HUD, 4-state ControlAuthority banner, and external contact UI isolation
  it("extracts ZYX roll/pitch/yaw without gimbal-lock NaN and maps P1-P4, LinkTier, armed, and MCU health severities", () => {
    // Generated non-singular ZYX Euler grid checked against independent synthesis oracle.
    let checked = 0;
    for (const rollDeg of [-65, -20, 0, 35, 75]) {
      for (const pitchDeg of [-70, -25, 0, 30, 70]) {
        for (const yawDeg of [0, 45, 135, 225, 359]) {
          const q = eulerRadToQuaternionWxyz(
            (rollDeg * Math.PI) / 180,
            (pitchDeg * Math.PI) / 180,
            (yawDeg * Math.PI) / 180,
          );
          const out = quaternionToEulerDeg(q);
          expect(out.rollDeg).toBeCloseTo(rollDeg, 6);
          expect(out.pitchDeg).toBeCloseTo(pitchDeg, 6);
          expect(out.yawDeg).toBeCloseTo(yawDeg, 6);
          checked += 1;
        }
      }
    }
    expect(checked).toBe(125);

    // Exact IEEE-754 ULP boundary quaternion where even after Math.hypot
    // normalization, 2*(w*y - z*x) === 1.0000000000000002 > 1.0 (would NaN without clamp).
    const plus90 = quaternionToEulerDeg([
      0.707106774550704, 0.00009687362871952016, 0.707106774550704,
      -0.00009687362871952016,
    ]);
    expect(Number.isNaN(plus90.pitchDeg)).toBe(false);
    expect(plus90.pitchDeg).toBeCloseTo(90, 5);

    const minus90 = quaternionToEulerDeg([
      0.707106774550704, -0.00009687362871952016, -0.707106774550704,
      -0.00009687362871952016,
    ]);
    expect(Number.isNaN(minus90.pitchDeg)).toBe(false);
    expect(minus90.pitchDeg).toBeCloseTo(-90, 5);

    // Flight metrics: groundspeed hypot(3,4)=5, climb = -vz, relAlt = -nedZ.
    const metrics = computeFlightMetrics([10, -4, -18], [3, 4, -1.5]);
    expect(metrics).toEqual({
      groundspeedMps: 5,
      climbRateMps: 1.5,
      altitudeRelM: 18,
    });

    // All 4 ControlAuthority states (plain-English primary labels + protocol tooltips, P2 authority separated from Engage readiness) and 4 LinkTiers.
    expect(formatAuthorityBadge("direct-crsf-override")).toEqual({
      code: "P1",
      authority: "direct-crsf-override",
      label: "RC pilot override · ground station locked",
      protocolLabel: "P1 DirectCrsfOverride · direct-crsf-override",
      severity: "warning",
    });
    expect(formatAuthorityBadge("companion-teleop")).toEqual({
      code: "P2",
      authority: "companion-teleop",
      label: "Manual mode selected",
      protocolLabel: "P2 CompanionTeleop · companion-teleop",
      severity: "nominal",
    });
    expect(
      formatAuthorityBadge("companion-teleop", {
        p2Readiness: { state: "ready" },
      }),
    ).toEqual({
      code: "P2",
      authority: "companion-teleop",
      label: "Manual control ready",
      protocolLabel: "P2 CompanionTeleop · companion-teleop",
      severity: "nominal",
    });
    expect(
      formatAuthorityBadge("companion-teleop", {
        p2Readiness: { state: "engaged" },
      }),
    ).toEqual({
      code: "P2",
      authority: "companion-teleop",
      label: "Manual control active · Esc to release",
      protocolLabel: "P2 CompanionTeleop · companion-teleop",
      severity: "success",
    });
    expect(formatAuthorityBadge("companion-autonomous")).toEqual({
      code: "P3",
      authority: "companion-autonomous",
      label: "Autonomous mode active",
      protocolLabel: "P3 CompanionAutonomous · companion-autonomous",
      severity: "nominal",
    });
    expect(formatAuthorityBadge("mcu-failsafe")).toEqual({
      code: "P4",
      authority: "mcu-failsafe",
      label: "Vehicle failsafe active · manual control unavailable",
      protocolLabel: "P4 McuFailsafe · mcu-failsafe",
      severity: "error",
    });

    expect(formatLinkTierBadge("sitl-local")).toEqual({
      tier: "sitl-local",
      label: "SITL",
    });
    expect(formatLinkTierBadge("direct-bench")).toEqual({
      tier: "direct-bench",
      label: "Bench",
    });
    expect(formatLinkTierBadge("mesh-high-rate")).toEqual({
      tier: "mesh-high-rate",
      label: "HaLow 30Hz",
    });
    expect(formatLinkTierBadge("mesh-supervisory")).toEqual({
      tier: "mesh-supervisory",
      label: "Supervisory",
    });

    expect(formatArmedBadge(false)).toEqual({
      armed: false,
      label: "DISARMED",
      severity: "nominal",
    });
    expect(formatArmedBadge(true, false)).toEqual({
      armed: true,
      label: "ARMED",
      severity: "success",
    });
    expect(formatArmedBadge(true, true)).toEqual({
      armed: true,
      label: "ARMED",
      severity: "warning",
    });

    const faultStrip = buildHealthStrip(
      {
        clock_sync_locked: false,
        teleop_deadman_clamped: true,
        crsf_link_healthy: false,
        companion_trunk_healthy: false,
      },
      {
        failsafes: 2,
        crcErrors: 3,
        loopDtUs: 1050,
        maxLoopDtUs: 2400,
        rttUs: 950,
      },
    );
    const byKey = Object.fromEntries(faultStrip.map((c) => [c.key, c]));
    expect(byKey.crsf_link_healthy?.severity).toBe("error");
    expect(byKey.companion_trunk_healthy?.severity).toBe("error");
    expect(byKey.clock_sync_locked?.severity).toBe("warning");
    expect(byKey.teleop_deadman_clamped?.severity).toBe("warning");
    expect(byKey.failsafes?.severity).toBe("error");
    expect(byKey.crc_errors?.severity).toBe("warning");
    expect(byKey.loop_dt_us?.value).toBe("1050 us");
    expect(byKey.max_loop_dt_us?.value).toBe("2400 us");
    expect(byKey.rtt_us?.value).toBe("950 us");

    const bannerView = buildVehicleBannerView(makeSampleVehicle());
    expect(bannerView.authorityBadge.code).toBe("P2");
    expect(bannerView.armedBadge.severity).toBe("success");
    expect(bannerView.linkBadge.label).toBe("HaLow 30Hz");
  });

  // spec: cop-ui / Primary attitude HUD, 4-state ControlAuthority banner, and external contact UI isolation
  it("renders unknown-preserving external-contact provenance and omits all vehicle authority/arming affordances", () => {
    const contact = makeSampleExternalContact();
    const summary = buildExternalContactSummary(contact);
    expect(summary).toEqual({
      kind: "external-contact",
      entityId: "boxbotix.local.tak.cot.contact.alpha1",
      title: "boxbotix.local.tak.cot.contact.alpha1",
      contactType: "a-f-G-U-C",
      source: "unknown",
      observedAt: "unknown",
      receivedAt: "unknown",
      expiresAt: "unknown",
      uncertaintyMeters: null,
      uncertaintyLabel: "unknown",
      feedStatus: "unknown",
      location: { latitude: 30.268, longitude: -97.742, altitude: null },
    });
    expect("authorityBadge" in summary).toBe(false);
    expect("armedBadge" in summary).toBe(false);

    // Mount AuthorityBanner with a UXS vehicle first, then mount with an external contact
    // to verify zero authority/arming/link vehicle elements exist in the contact DOM.
    const vehicleHost = document.createElement("div");
    document.body.appendChild(vehicleHost);
    const vehicleApp = mount(AuthorityBanner, {
      target: vehicleHost,
      props: { entity: makeSampleVehicle() },
    });
    flushSync();
    expect(
      vehicleHost.querySelector('[data-testid="vehicle-authority-banner"]'),
    ).not.toBeNull();
    const mountedAuthBadge = vehicleHost.querySelector(
      '[data-testid="authority-badge"]',
    );
    expect(mountedAuthBadge?.textContent).toContain("Manual mode selected");
    expect(mountedAuthBadge?.getAttribute("title")).toBe(
      "P2 CompanionTeleop · companion-teleop",
    );
    expect(mountedAuthBadge?.getAttribute("data-authority-code")).toBe("P2");
    unmount(vehicleApp);
    vehicleHost.remove();

    const contactHost = document.createElement("div");
    document.body.appendChild(contactHost);
    const contactApp = mount(AuthorityBanner, {
      target: contactHost,
      props: { entity: contact },
    });
    flushSync();
    expect(
      contactHost.querySelector('[data-testid="external-contact-banner"]'),
    ).not.toBeNull();
    expect(contactHost.textContent).toContain("EXTERNAL CONTACT");
    expect(contactHost.textContent).toContain("unknown");
    expect(
      contactHost.querySelector('[data-testid="vehicle-authority-banner"]'),
    ).toBeNull();
    expect(
      contactHost.querySelector('[data-testid="authority-badge"]'),
    ).toBeNull();
    expect(contactHost.querySelector('[data-testid="armed-badge"]')).toBeNull();
    expect(
      contactHost.querySelector('[data-testid="vehicle-health-strip"]'),
    ).toBeNull();
    unmount(contactApp);
    contactHost.remove();
  });

  // spec: cop-ui / Primary attitude HUD, 4-state ControlAuthority banner, and external contact UI isolation
  // spec: cop-ui / Renderer-agnostic ViewportAdapter, surface-vs-safety-HUD layer split, and multi-domain tactical canvas
  it("falls back from disconnected WS1 kinematics to newer WS2 SKG poses on HUD and canvas, then marks STALE when neither feed is current", () => {
    interface ControllableSocket extends WebSocketLike {
      open(): void;
      receive(raw: string): void;
      dropConnection(): void;
    }

    function makeControllableSocket(): ControllableSocket {
      let state = 0;
      const sock: ControllableSocket = {
        get readyState() {
          return state;
        },
        onopen: null,
        onmessage: null,
        onerror: null,
        onclose: null,
        send: () => undefined,
        close: () => {
          state = 3;
        },
        open: () => {
          state = 1;
          sock.onopen?.(new Event("open") as never);
        },
        receive: (raw: string) => {
          sock.onmessage?.({ data: raw } as MessageEvent<unknown>);
        },
        dropConnection: () => {
          state = 3;
          sock.onclose?.({ code: 1006 } as CloseEvent);
        },
      };
      return sock;
    }

    function buildVehicleSkgPutFrame(params: {
      entityId: string;
      revision: number;
      ned: [number, number, number];
      vel: [number, number, number];
      headingDeg: number;
      quat: [number, number, number, number];
      timestampIso: string;
    }): string {
      const mk = (predicate: string, object: unknown): SkgTriple => ({
        subject: params.entityId,
        predicate,
        object,
        source: "mavlink-ingest",
        timestamp: params.timestampIso,
        confidence: 1,
      });
      const triples: SkgTriple[] = [
        mk("uxs.domain.kind", "quadcopter"),
        mk("uxs.authority.state", "companion-teleop"),
        mk("uxs.mode.companion", "teleop-velocity"),
        mk("uxs.link.tier", "mesh-high-rate"),
        mk("uxs.health.armed", true),
        mk("uxs.health.flags", {
          clock_sync_locked: true,
          teleop_deadman_clamped: false,
          crsf_link_healthy: true,
          companion_trunk_healthy: true,
        }),
        mk("uxs.health.failsafes", 0),
        mk("uxs.health.crcerrors", 0),
        mk("uxs.health.loopdtus", 1000),
        mk("uxs.health.maxloopdtus", 1200),
        mk("uxs.health.rttus", 400),
        mk("uxs.attitude.quaternion", params.quat),
        mk("uxs.attitude.rates", [0, 0, 0]),
        mk("uxs.kinematics.ned", params.ned),
        mk("uxs.kinematics.vx", params.vel[0]),
        mk("uxs.kinematics.vy", params.vel[1]),
        mk("uxs.kinematics.vz", params.vel[2]),
        mk("uxs.kinematics.headingdeg", params.headingDeg),
        mk("geo.location.latitude", 30.2672),
        mk("geo.location.longitude", -97.7431),
        mk("geo.location.altitude", 150 - params.ned[2]),
      ];
      return JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: params.entityId,
        revision: params.revision,
        payload: {
          id: params.entityId,
          updated_at: params.timestampIso,
          triples,
        },
      });
    }

    let nowMs = Date.parse("2026-11-24T12:00:00.000Z");
    const ws1Sockets: ControllableSocket[] = [];
    const ws2Sockets: ControllableSocket[] = [];

    const telemetryStore = createTelemetryStore({
      now: () => nowMs,
      initialBackoffMs: 60_000,
      maxBackoffMs: 60_000,
      createSocket: () => {
        const s = makeControllableSocket();
        ws1Sockets.push(s);
        return s;
      },
    });
    const skgStore = createSkgStore({
      now: () => nowMs,
      initialBackoffMs: 60_000,
      maxBackoffMs: 60_000,
      createSocket: () => {
        const s = makeControllableSocket();
        ws2Sockets.push(s);
        return s;
      },
    });

    const drawnTexts: string[] = [];
    const mockCtx = {
      clearRect: vi.fn(),
      save: vi.fn(),
      restore: vi.fn(),
      beginPath: vi.fn(),
      closePath: vi.fn(),
      rect: vi.fn(),
      clip: vi.fn(),
      translate: vi.fn(),
      rotate: vi.fn(),
      setTransform: vi.fn(),
      fillRect: vi.fn(),
      strokeRect: vi.fn(),
      moveTo: vi.fn(),
      lineTo: vi.fn(),
      arc: vi.fn(),
      fill: vi.fn(),
      stroke: vi.fn(),
      setLineDash: vi.fn(),
      fillText: vi.fn((text: string) => {
        drawnTexts.push(text);
      }),
      fillStyle: "",
      strokeStyle: "",
      lineWidth: 1,
      globalAlpha: 1,
      font: "",
      textAlign: "left",
    } as unknown as CanvasRenderingContext2D;

    const rafCallbacks: FrameRequestCallback[] = [];
    const getCtxSpy = vi
      .spyOn(HTMLCanvasElement.prototype, "getContext")
      .mockImplementation(((contextId: string) =>
        contextId === "2d"
          ? mockCtx
          : null) as typeof HTMLCanvasElement.prototype.getContext);
    const rafSpy = vi
      .spyOn(window, "requestAnimationFrame")
      .mockImplementation((cb: FrameRequestCallback) => {
        rafCallbacks.push(cb);
        return rafCallbacks.length;
      });
    const cafSpy = vi
      .spyOn(window, "cancelAnimationFrame")
      .mockImplementation(() => undefined);

    const flushAnimationTicks = (): void => {
      const pending = rafCallbacks.splice(0, rafCallbacks.length);
      for (const cb of pending) {
        cb(nowMs);
      }
      flushSync();
    };

    const entityId = "boxbotix.local.robotics.uxs.vehicle.1";
    const hudHost = document.createElement("div");
    const canvasHost = document.createElement("div");
    document.body.append(hudHost, canvasHost);

    telemetryStore.connect("ws://127.0.0.1:8080/ws/telemetry");
    skgStore.connect("ws://127.0.0.1:8080/ws/graph");
    ws1Sockets[0]!.open();
    ws2Sockets[0]!.open();

    // Seed initial SKG snapshot at t=0.
    ws2Sockets[0]!.receive(
      buildVehicleSkgPutFrame({
        entityId,
        revision: 1,
        ned: [0, 0, -5],
        vel: [0, 0, 0],
        headingDeg: 10,
        quat: eulerRadToQuaternionWxyz(0, 0, (10 * Math.PI) / 180),
        timestampIso: new Date(nowMs).toISOString(),
      }),
    );
    ws2Sockets[0]!.receive(
      JSON.stringify({ type: "synced", bucket: "ENTITY_STATES", revision: 1 }),
    );
    flushSync();

    const viewportStore = createViewportStore({ skgStore });
    viewportStore.selectEntity(entityId);
    viewportStore.tetherEntity(entityId);
    const adapter = new NedGridAdapter({ widthPx: 800, heightPx: 600 });

    let hudApp: Record<string, unknown> | null = null;
    let canvasApp: Record<string, unknown> | null = null;

    try {
      hudApp = mount(VehicleHud, {
        target: hudHost,
        props: {
          telemetryStore,
          get vehicle() {
            return skgStore.getCommandableVehicle(entityId);
          },
          get skgStatus() {
            return skgStore.status;
          },
          now: () => nowMs,
        },
      });
      canvasApp = mount(TacticalCanvas, {
        target: canvasHost,
        props: {
          telemetryStore,
          skgStore,
          viewportStore,
          adapter,
          now: () => nowMs,
        },
      });
      flushSync();
      flushAnimationTicks();

      const hudPanel = hudHost.querySelector('[data-testid="vehicle-hud"]');
      const hudCellText = (testId: string): string | null =>
        hudHost.querySelector(`[data-testid="${testId}"] dd`)?.textContent ??
        null;
      expect(
        hudHost.querySelector('[data-testid="hud-readout-strip"]'),
      ).not.toBeNull();
      expect(hudPanel?.getAttribute("data-pose-source")).toBe("skg");
      expect(hudPanel?.getAttribute("data-stale")).toBe("false");

      // Step 1A: 1st WS1-only frame arrives at +100ms while WS2 is quiet and HUD stays mounted -> WS1 wins on both HUD and canvas.
      nowMs += 100;
      ws1Sockets[0]!.receive(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.1",
          timestamp: nowMs,
          payload: {
            sysid: 1,
            domain: "quadcopter",
            seq: 1,
            msg_id: 32,
            quat_wxyz: eulerRadToQuaternionWxyz(0, 0, (45 * Math.PI) / 180),
            has_attitude: true,
            body_rates: [0, 0, 0],
            ned_xyz: [12, -6, -10],
            has_local_pos: true,
            ned_vel: [4, 0, 0],
            lat_lon_alt: [30.2673, -97.7431, 160],
            has_global_pos: true,
            hdg_deg: 45,
            timestamp: nowMs,
          },
        }),
      );
      drawnTexts.length = 0;
      flushAnimationTicks();

      expect(hudPanel?.getAttribute("data-pose-source")).toBe("ws1");
      expect(hudPanel?.getAttribute("data-stale")).toBe("false");
      expect(drawnTexts).toContain("045");
      expect(hudCellText("hud-readout-attitude")).toBe("0° / 0° / 45°");
      expect(hudCellText("hud-readout-gs")).toBe("4.0 m/s");
      expect(hudCellText("hud-readout-vs")).toBe("+0.0 m/s");
      expect(hudCellText("hud-readout-alt")).toBe("10.0 m");
      expect(adapter.getCamera().centerNed).toEqual([12, -6]);

      // Step 1B: 2nd WS1-only frame arrives at +50ms (20 Hz cadence): canvas updates immediately while HTML readout throttles until +250ms (4 Hz).
      nowMs += 50;
      ws1Sockets[0]!.receive(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.1",
          timestamp: nowMs,
          payload: {
            sysid: 1,
            domain: "quadcopter",
            seq: 2,
            msg_id: 32,
            quat_wxyz: eulerRadToQuaternionWxyz(0, 0, (90 * Math.PI) / 180),
            has_attitude: true,
            body_rates: [0, 0, 0],
            ned_xyz: [18, -9, -14],
            has_local_pos: true,
            ned_vel: [7.5, 0, 0],
            lat_lon_alt: [30.2674, -97.7432, 164],
            has_global_pos: true,
            hdg_deg: 90,
            timestamp: nowMs,
          },
        }),
      );
      drawnTexts.length = 0;
      flushAnimationTicks();

      expect(hudPanel?.getAttribute("data-pose-source")).toBe("ws1");
      expect(drawnTexts).toContain("E");
      expect(adapter.getCamera().centerNed).toEqual([18, -9]);
      // Within 250ms throttle window: HTML readout holds previous 4 Hz snapshot (zero 20 Hz DOM thrash).
      expect(hudCellText("hud-readout-attitude")).toBe("0° / 0° / 45°");

      nowMs += 200;
      flushAnimationTicks();
      expect(hudCellText("hud-readout-attitude")).toBe("0° / 0° / 90°");
      expect(hudCellText("hud-readout-gs")).toBe("7.5 m/s");
      expect(hudCellText("hud-readout-alt")).toBe("14.0 m");

      // Step 2: WS1 disconnects while WS2 stays open and delivers 2 distinct newer poses (HUD still never remounted).
      nowMs += 250;
      ws1Sockets[0]!.dropConnection();
      expect(telemetryStore.status).toBe("reconnecting");

      nowMs += 250;
      ws2Sockets[0]!.receive(
        buildVehicleSkgPutFrame({
          entityId,
          revision: 2,
          ned: [30, 15, -22],
          vel: [5, 0, 0],
          headingDeg: 120,
          quat: eulerRadToQuaternionWxyz(0, 0, (120 * Math.PI) / 180),
          timestampIso: new Date(nowMs).toISOString(),
        }),
      );
      flushSync();
      drawnTexts.length = 0;
      flushAnimationTicks();

      expect(hudPanel?.getAttribute("data-pose-source")).toBe("skg");
      expect(hudPanel?.getAttribute("data-stale")).toBe("false");
      expect(hudCellText("hud-readout-attitude")).toBe("0° / 0° / 120°");
      expect(hudCellText("hud-readout-gs")).toBe("5.0 m/s");
      expect(hudCellText("hud-readout-alt")).toBe("22.0 m");
      expect(adapter.getCamera().centerNed).toEqual([30, 15]);

      nowMs += 250;
      ws2Sockets[0]!.receive(
        buildVehicleSkgPutFrame({
          entityId,
          revision: 3,
          ned: [55, -20, -34],
          vel: [6, 0, 0],
          headingDeg: 215,
          quat: eulerRadToQuaternionWxyz(0, 0, (215 * Math.PI) / 180),
          timestampIso: new Date(nowMs).toISOString(),
        }),
      );
      flushSync();
      drawnTexts.length = 0;
      flushAnimationTicks();

      expect(hudPanel?.getAttribute("data-pose-source")).toBe("skg");
      expect(hudPanel?.getAttribute("data-stale")).toBe("false");
      expect(hudCellText("hud-readout-attitude")).toBe("0° / 0° / 215°");
      expect(hudCellText("hud-readout-gs")).toBe("6.0 m/s");
      expect(hudCellText("hud-readout-alt")).toBe("34.0 m");
      expect(adapter.getCamera().centerNed).toEqual([55, -20]);

      // Step 3: Neither feed updates past SKG_VEHICLE_FRESH_MS (and WS2 drops) -> STALE indicated on both HUD and canvas.
      nowMs += SKG_VEHICLE_FRESH_MS + 500;
      ws2Sockets[0]!.dropConnection();
      flushSync();
      drawnTexts.length = 0;
      flushAnimationTicks();

      const latestVehicle = skgStore.getCommandableVehicle(entityId)!;
      const stalePose = resolveLiveVehiclePose(latestVehicle, {
        fast: telemetryStore.getKinematics(1),
        telemetryStatus: telemetryStore.status,
        skgStatus: skgStore.status,
        nowMs,
      });
      expect(stalePose.stale).toBe(true);
      expect(stalePose.ned).toEqual([55, -20, -34]);
      expect(
        hudHost.querySelector('[data-testid="hud-stale-badge"]')?.textContent,
      ).toBe("STALE");
      expect(hudPanel?.getAttribute("data-stale")).toBe("true");
      expect(drawnTexts).toContain("STALE TELEMETRY");
      expect(drawnTexts).toContain("#1 quadcopter · STALE");
      expect(
        canvasHost
          .querySelector('[data-testid="tactical-viewport"]')
          ?.getAttribute("data-stale-vehicles"),
      ).toContain(entityId);
    } finally {
      if (hudApp) {
        unmount(hudApp);
      }
      if (canvasApp) {
        unmount(canvasApp);
      }
      telemetryStore.disconnect();
      skgStore.disconnect();
      hudHost.remove();
      canvasHost.remove();
      getCtxSpy.mockRestore();
      rafSpy.mockRestore();
      cafSpy.mockRestore();
    }
  });

  // spec: cop-ui / Primary attitude HUD, 4-state ControlAuthority banner, and external contact UI isolation
  // spec: cop-ui / Renderer-agnostic ViewportAdapter, surface-vs-safety-HUD layer split, and multi-domain tactical canvas
  it("preserves #33 GLOBAL_POSITION_INT heading before #31 ATTITUDE_QUATERNION arrives and clears NO ATT while keeping HUD mounted", () => {
    let nowMs = Date.parse("2026-11-24T12:05:00.000Z");
    let ws1Socket: WebSocketLike | null = null;
    const telemetryStore = createTelemetryStore({
      now: () => nowMs,
      createSocket: () => {
        const s: WebSocketLike = {
          readyState: 1,
          onopen: null,
          onmessage: null,
          onerror: null,
          onclose: null,
          send: () => undefined,
          close: () => undefined,
        };
        ws1Socket = s;
        return s;
      },
    });
    telemetryStore.connect("ws://127.0.0.1:8080/ws/telemetry");
    ws1Socket!.onopen?.(new Event("open") as never);

    const skgStore = createSkgStore({ now: () => nowMs });

    const preAttitudeVehicle = makeSampleVehicle({
      attitudeQuaternion: [0, 0, 0, 0],
      hasAttitude: false,
      headingDeg: 90,
      ned: [0, 0, -15],
      velocityNed: [0, 5, 0],
      observedAt: new Date(nowMs).toISOString(),
      poseObservedAt: new Date(nowMs).toISOString(),
      ingestedAtMs: nowMs,
      poseIngestedAtMs: nowMs,
    });
    skgStore.entities.set(preAttitudeVehicle.id, preAttitudeVehicle);

    // Even a legacy [1, 0, 0, 0] SKG snapshot whose heading is 90 deg must be flagged unmeasured.
    const legacyIdentityPose = resolveLiveVehiclePose(
      makeSampleVehicle({
        attitudeQuaternion: [1, 0, 0, 0],
        headingDeg: 90,
        observedAt: new Date(nowMs).toISOString(),
        ingestedAtMs: nowMs,
      }),
      { nowMs },
    );
    expect(legacyIdentityPose.hasAttitude).toBe(false);
    expect(legacyIdentityPose.headingDeg).toBe(90);

    // Ingest WS1 #33 GLOBAL_POSITION_INT frame before any #31 ATTITUDE_QUATERNION.
    telemetryStore.ingestRawFrame(
      JSON.stringify({
        type: "data",
        subject: "bbops.telemetry.1",
        timestamp: nowMs,
        payload: {
          sysid: 1,
          domain: "quadcopter",
          seq: 1,
          msg_id: 33,
          quat_wxyz: [0, 0, 0, 0],
          has_attitude: false,
          body_rates: [0, 0, 0],
          ned_xyz: [0, 0, -15],
          has_local_pos: true,
          ned_vel: [0, 5, 0],
          lat_lon_alt: [30.2672, -97.7431, 165],
          has_global_pos: true,
          hdg_deg: 90,
          timestamp: nowMs,
        },
      }),
    );

    const prePose = resolveLiveVehiclePose(preAttitudeVehicle, {
      fast: telemetryStore.getKinematics(1),
      telemetryStatus: telemetryStore.status,
      skgStatus: "connected",
      nowMs,
    });
    expect(prePose.hasAttitude).toBe(false);
    expect(prePose.headingDeg).toBe(90);
    expect(prePose.headingRad).toBeCloseTo(Math.PI / 2, 9);

    const drawnTexts: Array<{ text: string; x: number; y: number }> = [];
    const lineSegments: Array<{
      x0: number;
      y0: number;
      x1: number;
      y1: number;
    }> = [];
    let lastMoveX = 0;
    let lastMoveY = 0;
    const mockCtx = {
      clearRect: vi.fn(),
      save: vi.fn(),
      restore: vi.fn(),
      beginPath: vi.fn(),
      closePath: vi.fn(),
      rect: vi.fn(),
      clip: vi.fn(),
      translate: vi.fn(),
      rotate: vi.fn(),
      setTransform: vi.fn(),
      fillRect: vi.fn(),
      strokeRect: vi.fn(),
      moveTo: vi.fn((x: number, y: number) => {
        lastMoveX = x;
        lastMoveY = y;
      }),
      lineTo: vi.fn((x: number, y: number) => {
        lineSegments.push({ x0: lastMoveX, y0: lastMoveY, x1: x, y1: y });
        lastMoveX = x;
        lastMoveY = y;
      }),
      arc: vi.fn(),
      fill: vi.fn(),
      stroke: vi.fn(),
      setLineDash: vi.fn(),
      fillText: vi.fn((text: string, x: number, y: number) => {
        drawnTexts.push({ text, x, y });
      }),
      fillStyle: "",
      strokeStyle: "",
      lineWidth: 1,
      globalAlpha: 1,
      font: "",
      textAlign: "left",
    } as unknown as CanvasRenderingContext2D;

    const rafCallbacks: FrameRequestCallback[] = [];
    const getCtxSpy = vi
      .spyOn(HTMLCanvasElement.prototype, "getContext")
      .mockImplementation(((contextId: string) =>
        contextId === "2d"
          ? mockCtx
          : null) as typeof HTMLCanvasElement.prototype.getContext);
    const rafSpy = vi
      .spyOn(window, "requestAnimationFrame")
      .mockImplementation((cb: FrameRequestCallback) => {
        rafCallbacks.push(cb);
        return rafCallbacks.length;
      });
    const cafSpy = vi
      .spyOn(window, "cancelAnimationFrame")
      .mockImplementation(() => undefined);

    const hudHost = document.createElement("div");
    const canvasHost = document.createElement("div");
    document.body.append(hudHost, canvasHost);
    const adapter = new NedGridAdapter({ widthPx: 800, heightPx: 600 });
    const viewportStore = createViewportStore({ skgStore });

    let hudApp: Record<string, unknown> | null = null;
    let canvasApp: Record<string, unknown> | null = null;

    try {
      hudApp = mount(VehicleHud, {
        target: hudHost,
        props: {
          telemetryStore,
          get vehicle() {
            return skgStore.getCommandableVehicle(preAttitudeVehicle.id);
          },
          skgStatus: "connected",
          now: () => nowMs,
        },
      });
      canvasApp = mount(TacticalCanvas, {
        target: canvasHost,
        props: {
          telemetryStore,
          skgStore,
          viewportStore,
          adapter,
          now: () => nowMs,
        },
      });
      flushSync();
      for (const cb of rafCallbacks.splice(0, rafCallbacks.length)) {
        cb(nowMs);
      }
      flushSync();

      const hudPanel = hudHost.querySelector('[data-testid="vehicle-hud"]');
      // Pre-#31 assertions: 90 deg East heading honored; attitude marked unavailable.
      expect(
        hudHost.querySelector('[data-testid="hud-attitude-unavailable"]')
          ?.textContent,
      ).toContain("NO ATT");
      expect(hudPanel?.getAttribute("data-attitude")).toBe("unavailable");
      expect(drawnTexts.some((t) => t.text === "ATTITUDE UNAVAILABLE")).toBe(
        true,
      );
      expect(
        hudHost.querySelector('[data-testid="hud-readout-attitude"] dt')
          ?.textContent,
      ).toBe("R / P / HDG");
      expect(
        hudHost.querySelector('[data-testid="hud-readout-attitude"] dd')
          ?.textContent,
      ).toBe("-- / -- / 090°");
      // East ("E") tick sits at center lubber bug (cx = 150 on default 300px HUD canvas).
      const eastTick = drawnTexts.find((t) => t.text === "E");
      expect(eastTick?.x).toBeCloseTo(150, 5);
      // TacticalCanvas bow vector from center (320, 210) on 640x420 fallback points +28px East (+X), not North (-Y).
      expect(
        lineSegments.some(
          (seg) =>
            Math.abs(seg.x0 - 320) < 1e-3 &&
            Math.abs(seg.y0 - 210) < 1e-3 &&
            Math.abs(seg.x1 - 348) < 1e-3 &&
            Math.abs(seg.y1 - 210) < 1e-3,
        ),
      ).toBe(true);

      // Deliver genuine #31 ATTITUDE_QUATERNION on WS1 ONLY while WS2 stays untouched and VehicleHud stays mounted!
      nowMs += 50;
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.1",
          timestamp: nowMs,
          payload: {
            sysid: 1,
            domain: "quadcopter",
            seq: 2,
            msg_id: 31,
            quat_wxyz: [1, 0, 0, 0],
            has_attitude: true,
            body_rates: [0, 0, 0],
            ned_xyz: [0, 0, -15],
            has_local_pos: true,
            ned_vel: [5, 0, 0],
            lat_lon_alt: [30.2672, -97.7431, 165],
            has_global_pos: true,
            hdg_deg: 0,
            timestamp: nowMs,
          },
        }),
      );
      drawnTexts.length = 0;
      for (const cb of rafCallbacks.splice(0, rafCallbacks.length)) {
        cb(nowMs);
      }
      flushSync();

      expect(
        hudHost.querySelector('[data-testid="hud-attitude-unavailable"]'),
      ).toBeNull();
      expect(hudPanel?.getAttribute("data-attitude")).toBe("measured");
      expect(hudPanel?.getAttribute("data-pose-source")).toBe("ws1");
      expect(
        hudHost.querySelector('[data-testid="hud-readout-attitude"] dt')
          ?.textContent,
      ).toBe("R / P / Y");
      expect(
        hudHost.querySelector('[data-testid="hud-readout-attitude"] dd')
          ?.textContent,
      ).toBe("0° / 0° / 0°");
      const northTick = drawnTexts.find((t) => t.text === "N");
      expect(northTick?.x).toBeCloseTo(150, 5);
    } finally {
      if (hudApp) {
        unmount(hudApp);
      }
      if (canvasApp) {
        unmount(canvasApp);
      }
      telemetryStore.disconnect();
      hudHost.remove();
      canvasHost.remove();
      getCtxSpy.mockRestore();
      rafSpy.mockRestore();
      cafSpy.mockRestore();
    }
  });

  // spec: cop-ui / Primary attitude HUD, 4-state ControlAuthority banner, and external contact UI isolation
  it("flags replayed old SKG snapshots stale, preserves newer cached WS1 pose across reconnects, accepts genuine new SKG pose, and ignores health-only updates for pose freshness", () => {
    const entityId = "boxbotix.local.robotics.uxs.vehicle.1";
    let nowMs = Date.parse("2026-11-24T12:00:00.000Z");
    const skgStore = createSkgStore({ now: () => nowMs });

    const makePut = (
      revision: number,
      poseIso: string,
      healthIso: string,
      ned: [number, number, number],
      headingDeg: number,
      crcErrors = 0,
    ): string => {
      const mk = (
        predicate: string,
        object: unknown,
        timestamp: string,
      ): SkgTriple => ({
        subject: entityId,
        predicate,
        object,
        source: "bbops-mavlink-ingest",
        timestamp,
        confidence: 1,
        ...(predicate.startsWith("uxs.kinematics.") ||
        predicate.startsWith("uxs.attitude.") ||
        predicate.startsWith("geo.location.")
          ? { context: "measured" }
          : {}),
      });
      return JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: entityId,
        revision,
        payload: {
          id: entityId,
          updated_at: healthIso,
          triples: [
            mk("uxs.domain.kind", "quadcopter", healthIso),
            mk("uxs.authority.state", "companion-teleop", healthIso),
            mk("uxs.mode.companion", "teleop-velocity", healthIso),
            mk("uxs.link.tier", "mesh-high-rate", healthIso),
            mk("uxs.health.armed", true, healthIso),
            mk(
              "uxs.health.flags",
              {
                clock_sync_locked: true,
                teleop_deadman_clamped: false,
                crsf_link_healthy: true,
                companion_trunk_healthy: true,
              },
              healthIso,
            ),
            mk("uxs.health.failsafes", 0, healthIso),
            mk("uxs.health.crcerrors", crcErrors, healthIso),
            mk("uxs.health.loopdtus", 1000, healthIso),
            mk("uxs.health.maxloopdtus", 1200, healthIso),
            mk("uxs.health.rttus", 400, healthIso),
            mk(
              "uxs.attitude.quaternion",
              eulerRadToQuaternionWxyz(0, 0, (headingDeg * Math.PI) / 180),
              poseIso,
            ),
            mk("uxs.attitude.rates", [0, 0, 0], poseIso),
            mk("uxs.kinematics.ned", ned, poseIso),
            mk("uxs.kinematics.vx", 0, poseIso),
            mk("uxs.kinematics.vy", 0, poseIso),
            mk("uxs.kinematics.vz", 0, poseIso),
            mk("uxs.kinematics.headingdeg", headingDeg, poseIso),
            mk("geo.location.latitude", 30.2672, poseIso),
            mk("geo.location.longitude", -97.7431, poseIso),
            mk("geo.location.altitude", 160, poseIso),
          ],
        },
      });
    };

    // 1. Hour-old observation delivered right now on WS2 must evaluate stale: true.
    const hourOldIso = new Date(nowMs - 3_600_000).toISOString();
    skgStore.ingestRawFrame(
      makePut(1, hourOldIso, new Date(nowMs).toISOString(), [5, 5, -3], 45),
    );
    skgStore.ingestRawFrame(
      JSON.stringify({ type: "synced", bucket: "ENTITY_STATES", revision: 1 }),
    );
    const replayedOld = skgStore.getCommandableVehicle(entityId)!;
    const oldOnlyPose = resolveLiveVehiclePose(replayedOld, {
      skgStatus: "connected",
      nowMs,
    });
    expect(oldOnlyPose.source).toBe("skg");
    expect(oldOnlyPose.stale).toBe(true);

    // 2. With a newer cached WS1 observation and WS1 reconnecting, an older SKG replay MUST NOT displace WS1.
    const telemetryStore = createTelemetryStore({ now: () => nowMs });
    nowMs += 5_000;
    telemetryStore.ingestRawFrame(
      JSON.stringify({
        type: "data",
        subject: "bbops.telemetry.1",
        timestamp: nowMs,
        payload: {
          sysid: 1,
          domain: "quadcopter",
          seq: 8,
          msg_id: 32,
          quat_wxyz: eulerRadToQuaternionWxyz(0, 0, (270 * Math.PI) / 180),
          has_attitude: true,
          body_rates: [0, 0, 0],
          ned_xyz: [42, -18, -12],
          has_local_pos: true,
          ned_vel: [0, -3, 0],
          lat_lon_alt: [30.2675, -97.7435, 162],
          has_global_pos: true,
          hdg_deg: 270,
          timestamp: nowMs,
        },
      }),
    );

    // WS1 drops to reconnecting and WS2 replays an older t0+1000ms snapshot at t0+6200ms.
    const olderSkgIso = new Date(nowMs - 4_000).toISOString();
    nowMs += 1_200;
    skgStore.ingestRawFrame(
      makePut(2, olderSkgIso, olderSkgIso, [8, 8, -4], 60),
    );
    const afterOlderReplay = resolveLiveVehiclePose(
      skgStore.getCommandableVehicle(entityId)!,
      {
        fast: telemetryStore.getKinematics(1),
        telemetryStatus: "reconnecting",
        skgStatus: "connected",
        nowMs,
      },
    );
    expect(afterOlderReplay.source).toBe("ws1");
    expect(afterOlderReplay.ned).toEqual([42, -18, -12]);
    expect(afterOlderReplay.headingDeg).toBe(270);
    expect(afterOlderReplay.stale).toBe(true);

    // 3. Genuine new SKG pose arrives at t0+6500ms -> displaces older cached WS1 and is live!
    nowMs += 300;
    const genuineNewPoseIso = new Date(nowMs).toISOString();
    skgStore.ingestRawFrame(
      makePut(3, genuineNewPoseIso, genuineNewPoseIso, [60, -22, -15], 300),
    );
    const afterGenuinePose = resolveLiveVehiclePose(
      skgStore.getCommandableVehicle(entityId)!,
      {
        fast: telemetryStore.getKinematics(1),
        telemetryStatus: "reconnecting",
        skgStatus: "connected",
        nowMs: nowMs + 100,
      },
    );
    expect(afterGenuinePose.source).toBe("skg");
    expect(afterGenuinePose.stale).toBe(false);
    expect(afterGenuinePose.ned).toEqual([60, -22, -15]);
    expect(afterGenuinePose.headingDeg).toBe(300);

    // 4. Health-only update 3 seconds later (past SKG_VEHICLE_FRESH_MS) must NOT refresh pose age!
    nowMs += SKG_VEHICLE_FRESH_MS + 500;
    const healthOnlyIso = new Date(nowMs).toISOString();
    skgStore.ingestRawFrame(
      makePut(4, genuineNewPoseIso, healthOnlyIso, [60, -22, -15], 300, 4),
    );
    const vehAfterHealth = skgStore.getCommandableVehicle(entityId)!;
    expect(vehAfterHealth.sysStatus.crcErrors).toBe(4);
    const afterHealthUpdate = resolveLiveVehiclePose(vehAfterHealth, {
      fast: telemetryStore.getKinematics(1),
      telemetryStatus: "reconnecting",
      skgStatus: "connected",
      nowMs,
    });
    expect(afterHealthUpdate.source).toBe("skg");
    expect(afterHealthUpdate.stale).toBe(true);
  });

  // spec: cop-ui / Primary attitude HUD, 4-state ControlAuthority banner, and external contact UI isolation
  it("evaluates WS1 timeout on the local browser clock across both +60s and -60s server clock offsets while WS1 stays open and silent", () => {
    for (const skewMs of [60_000, -60_000]) {
      let browserNowMs = Date.parse("2026-11-24T12:20:00.000Z");
      let ws1Socket: WebSocketLike | null = null;
      const telemetryStore = createTelemetryStore({
        now: () => browserNowMs,
        createSocket: () => {
          const s: WebSocketLike = {
            readyState: 1,
            onopen: null,
            onmessage: null,
            onerror: null,
            onclose: null,
            send: () => undefined,
            close: () => undefined,
          };
          ws1Socket = s;
          return s;
        },
      });
      telemetryStore.connect("ws://127.0.0.1:8080/ws/telemetry");
      ws1Socket!.onopen?.(new Event("open") as never);
      expect(telemetryStore.status).toBe("connected");

      const initialServerMs = browserNowMs + skewMs - 5_000;
      const vehicle = makeSampleVehicle({
        observedAt: new Date(initialServerMs).toISOString(),
        poseObservedAt: new Date(initialServerMs).toISOString(),
      });

      const serverFrameMs = browserNowMs + skewMs;
      ws1Socket!.onmessage?.({
        data: JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.1",
          timestamp: serverFrameMs,
          payload: {
            sysid: 1,
            domain: "quadcopter",
            seq: 1,
            msg_id: 32,
            quat_wxyz: [1, 0, 0, 0],
            has_attitude: true,
            body_rates: [0, 0, 0],
            ned_xyz: [20, -10, -8],
            has_local_pos: true,
            ned_vel: [2, 0, 0],
            lat_lon_alt: [30.2672, -97.7431, 158],
            has_global_pos: true,
            hdg_deg: 0,
            timestamp: serverFrameMs,
          },
        }),
      } as MessageEvent<unknown>);

      // At +200ms on the browser clock with WS2 disconnected, both +60s and -60s server skews are live.
      browserNowMs += 200;
      const liveCheck = resolveLiveVehiclePose(vehicle, {
        fast: telemetryStore.getKinematics(1),
        telemetryStatus: telemetryStore.status,
        skgStatus: "reconnecting",
        nowMs: browserNowMs,
      });
      expect(liveCheck.source, `skew=${skewMs}`).toBe("ws1");
      expect(liveCheck.stale, `skew=${skewMs}`).toBe(false);

      // Keep WS1 open ("connected") and silent for 10 seconds -> MUST time out to stale: true!
      browserNowMs += 9_800;
      expect(telemetryStore.status).toBe("connected");
      const silentCheck = resolveLiveVehiclePose(vehicle, {
        fast: telemetryStore.getKinematics(1),
        telemetryStatus: telemetryStore.status,
        skgStatus: "reconnecting",
        nowMs: browserNowMs,
      });
      expect(silentCheck.source, `skew=${skewMs}`).toBe("ws1");
      expect(silentCheck.stale, `skew=${skewMs}`).toBe(true);

      telemetryStore.disconnect();
    }
  });

  // spec: cop-ui / Primary attitude HUD, 4-state ControlAuthority banner, and external contact UI isolation
  it("downgrades AuthorityBanner ARMED badge from green success to warning across all degraded safety conditions", () => {
    const warningCases: Array<{
      name: string;
      overrides: Partial<VehicleEntityState>;
    }> = [
      {
        name: "P1 DirectCrsfOverride preemption",
        overrides: { authority: "direct-crsf-override" },
      },
      {
        name: "teleop deadman clamped",
        overrides: {
          healthFlags: {
            clock_sync_locked: true,
            teleop_deadman_clamped: true,
            crsf_link_healthy: true,
            companion_trunk_healthy: true,
          },
        },
      },
      {
        name: "clock sync unlocked",
        overrides: {
          healthFlags: {
            clock_sync_locked: false,
            teleop_deadman_clamped: false,
            crsf_link_healthy: true,
            companion_trunk_healthy: true,
          },
        },
      },
      {
        name: "MCU CRC errors > 0",
        overrides: {
          sysStatus: {
            failsafes: 0,
            crcErrors: 1,
            loopDtUs: 1000,
            maxLoopDtUs: 1350,
            rttUs: 420,
          },
        },
      },
    ];

    for (const testCase of warningCases) {
      const armedDegraded = makeSampleVehicle({
        armed: true,
        ...testCase.overrides,
      });
      expect(evaluateVehicleSafetySeverity(armedDegraded), testCase.name).toBe(
        "warning",
      );
      expect(resolveVehicleSafetyTone(armedDegraded).tone, testCase.name).toBe(
        "warning",
      );

      const banner = buildVehicleBannerView(armedDegraded);
      expect(banner.armedBadge.severity, testCase.name).toBe("warning");

      const host = document.createElement("div");
      document.body.appendChild(host);
      const app = mount(AuthorityBanner, {
        target: host,
        props: { entity: armedDegraded },
      });
      flushSync();
      const armedBadgeEl = host.querySelector('[data-testid="armed-badge"]');
      expect(armedBadgeEl?.classList.contains("severity-warning")).toBe(true);
      expect(armedBadgeEl?.classList.contains("severity-success")).toBe(false);
      unmount(app);
      host.remove();
    }
  });

  // spec: cop-ui / Primary attitude HUD, 4-state ControlAuthority banner, and external contact UI isolation
  it("keeps live WS2 fallback fresh across +60s and -60s host/browser clock skew when WS1 is unavailable, times out on WS2 silence, and preserves reconnect snapshot boundaries", () => {
    for (const skewMs of [60_000, -60_000]) {
      let browserNowMs = Date.parse("2026-11-24T12:40:00.000Z");
      let ws2Socket: WebSocketLike | null = null;
      const skgStore = createSkgStore({
        now: () => browserNowMs,
        initialBackoffMs: 60_000,
        maxBackoffMs: 60_000,
        createSocket: () => {
          const s: WebSocketLike = {
            readyState: 1,
            onopen: null,
            onmessage: null,
            onerror: null,
            onclose: null,
            send: () => undefined,
            close: () => undefined,
          };
          ws2Socket = s;
          return s;
        },
      });
      const entityId = "boxbotix.local.robotics.uxs.vehicle.1";
      const makeVehiclePut = (
        revision: number,
        poseIso: string,
        updatedIso: string,
        ned: [number, number, number],
        headingDeg: number,
        crcErrors = 0,
      ): string => {
        const mk = (
          predicate: string,
          object: unknown,
          ts = poseIso,
          context?: string,
        ): SkgTriple => ({
          subject: entityId,
          predicate,
          object,
          source: "mavlink_0xb1",
          timestamp: ts,
          confidence: 1,
          ...(context ? { context } : {}),
        });
        return JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: entityId,
          revision,
          payload: {
            id: entityId,
            updated_at: updatedIso,
            triples: [
              mk("uxs.domain.kind", "quadcopter"),
              mk("uxs.authority.state", "companion-teleop", updatedIso),
              mk("uxs.mode.companion", "teleop-velocity", updatedIso),
              mk("uxs.link.tier", "mesh-high-rate", updatedIso),
              mk("uxs.health.armed", true, updatedIso),
              mk(
                "uxs.health.flags",
                {
                  clock_sync_locked: true,
                  teleop_deadman_clamped: false,
                  crsf_link_healthy: true,
                  companion_trunk_healthy: true,
                },
                updatedIso,
              ),
              mk("uxs.health.failsafes", 0, updatedIso),
              mk("uxs.health.crcerrors", crcErrors, updatedIso),
              mk("uxs.health.loopdtus", 1000, updatedIso),
              mk("uxs.health.maxloopdtus", 1200, updatedIso),
              mk("uxs.health.rttus", 400, updatedIso),
              mk("uxs.attitude.quaternion", [1, 0, 0, 0], poseIso, "measured"),
              mk("uxs.attitude.rates", [0, 0, 0]),
              mk("uxs.kinematics.ned", ned, poseIso, "measured"),
              mk("uxs.kinematics.vx", 1),
              mk("uxs.kinematics.vy", 0),
              mk("uxs.kinematics.vz", 0),
              mk("uxs.kinematics.headingdeg", headingDeg, poseIso, "measured"),
              mk("geo.location.latitude", 30.2672, poseIso, "measured"),
              mk("geo.location.longitude", -97.7431, poseIso, "measured"),
              mk("geo.location.altitude", 158, poseIso, "measured"),
            ],
          },
        });
      };

      skgStore.connect("ws://127.0.0.1:8080/ws/graph");
      ws2Socket!.onopen?.(new Event("open") as never);

      // 1. Pre-synced snapshot with +/-60s skewed producer timestamp is NOT blindly treated as live before a post-synced advance.
      const snapProducerIso = new Date(
        browserNowMs + skewMs - 5_000,
      ).toISOString();
      ws2Socket!.onmessage?.({
        data: makeVehiclePut(
          1,
          snapProducerIso,
          snapProducerIso,
          [0, 0, -5],
          15,
        ),
      } as MessageEvent<unknown>);
      ws2Socket!.onmessage?.({
        data: JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      } as MessageEvent<unknown>);

      const preLiveCheck = resolveLiveVehiclePose(
        skgStore.getCommandableVehicle(entityId)!,
        {
          telemetryStatus: "reconnecting",
          skgStatus: skgStore.status,
          nowMs: browserNowMs + 100,
        },
      );
      expect(preLiveCheck.stale, `pre-live skew=${skewMs}`).toBe(true);

      // 2. Post-synced live 4 Hz WS2 pose advance arrives under +/-60s clock skew -> MUST be live 100ms after receipt!
      browserNowMs += 250;
      const live1Iso = new Date(browserNowMs + skewMs).toISOString();
      ws2Socket!.onmessage?.({
        data: makeVehiclePut(2, live1Iso, live1Iso, [10, -4, -8], 45),
      } as MessageEvent<unknown>);

      browserNowMs += 100;
      const live1Check = resolveLiveVehiclePose(
        skgStore.getCommandableVehicle(entityId)!,
        {
          telemetryStatus: "reconnecting",
          skgStatus: skgStore.status,
          nowMs: browserNowMs,
        },
      );
      expect(live1Check.source, `live1 skew=${skewMs}`).toBe("skg");
      expect(live1Check.stale, `live1 skew=${skewMs}`).toBe(false);
      expect(live1Check.ned).toEqual([10, -4, -8]);

      // 3. Subsequent 4 Hz WS2 pose advance keeps fallback live.
      browserNowMs += 250;
      const live2Iso = new Date(browserNowMs + skewMs).toISOString();
      ws2Socket!.onmessage?.({
        data: makeVehiclePut(3, live2Iso, live2Iso, [14, -6, -9], 60),
      } as MessageEvent<unknown>);
      browserNowMs += 100;
      expect(
        resolveLiveVehiclePose(skgStore.getCommandableVehicle(entityId)!, {
          telemetryStatus: "reconnecting",
          skgStatus: skgStore.status,
          nowMs: browserNowMs,
        }).stale,
        `live2 skew=${skewMs}`,
      ).toBe(false);

      // 4. WS2 stays connected while pose goes silent past SKG_VEHICLE_FRESH_MS (with a health-only put in between) -> MUST time out!
      browserNowMs += SKG_VEHICLE_FRESH_MS + 500;
      const healthIso = new Date(browserNowMs + skewMs).toISOString();
      ws2Socket!.onmessage?.({
        data: makeVehiclePut(4, live2Iso, healthIso, [14, -6, -9], 60, 2),
      } as MessageEvent<unknown>);
      const afterSilence = resolveLiveVehiclePose(
        skgStore.getCommandableVehicle(entityId)!,
        {
          telemetryStatus: "reconnecting",
          skgStatus: skgStore.status,
          nowMs: browserNowMs,
        },
      );
      expect(afterSilence.source, `silent skew=${skewMs}`).toBe("skg");
      expect(afterSilence.stale, `silent skew=${skewMs}`).toBe(true);

      skgStore.disconnect();
    }

    // 5. Reconnect snapshot freshness check (0ms clock skew): newer current snapshot is live 100ms after synced, identical and older stay stale.
    let reconnectNowMs = Date.parse("2026-11-24T12:50:00.000Z");
    const rig = new MockWebSocketRig();
    const skgReconnect = createSkgStore({
      now: () => reconnectNowMs,
      createSocket: rig.createSocket,
    });
    skgReconnect.connect("ws://127.0.0.1:8080/ws/graph");
    rig.latest.serverOpen();

    const baseIso = new Date(reconnectNowMs).toISOString();
    const mkReconnectPut = (
      sysid: number,
      rev: number,
      poseIso: string,
      hdg: number,
    ): string => {
      const id = `boxbotix.local.robotics.uxs.vehicle.${sysid}`;
      const mk = (predicate: string, object: unknown): SkgTriple => ({
        subject: id,
        predicate,
        object,
        source: "mavlink_0xb1",
        timestamp: poseIso,
        confidence: 1,
        context: "measured",
      });
      return JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: id,
        revision: rev,
        payload: {
          id,
          updated_at: new Date(reconnectNowMs).toISOString(),
          triples: [
            mk("uxs.domain.kind", "quadcopter"),
            mk("uxs.authority.state", "companion-teleop"),
            mk("uxs.mode.companion", "teleop-velocity"),
            mk("uxs.link.tier", "mesh-high-rate"),
            mk("uxs.health.armed", true),
            mk("uxs.health.flags", {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            }),
            mk("uxs.health.failsafes", 0),
            mk("uxs.health.crcerrors", 0),
            mk("uxs.health.loopdtus", 1000),
            mk("uxs.health.maxloopdtus", 1200),
            mk("uxs.health.rttus", 400),
            mk("uxs.attitude.quaternion", [1, 0, 0, 0]),
            mk("uxs.attitude.rates", [0, 0, 0]),
            mk("uxs.kinematics.ned", [5, 0, -5]),
            mk("uxs.kinematics.vx", 0),
            mk("uxs.kinematics.vy", 0),
            mk("uxs.kinematics.vz", 0),
            mk("uxs.kinematics.headingdeg", hdg),
            mk("geo.location.latitude", 30.2672),
            mk("geo.location.longitude", -97.7431),
            mk("geo.location.altitude", 155),
          ],
        },
      });
    };

    rig.latest.serverMessage(mkReconnectPut(1, 1, baseIso, 10));
    rig.latest.serverMessage(mkReconnectPut(2, 2, baseIso, 20));
    rig.latest.serverMessage(mkReconnectPut(3, 3, baseIso, 30));
    rig.latest.serverMessage(
      JSON.stringify({ type: "synced", bucket: "ENTITY_STATES", revision: 3 }),
    );

    reconnectNowMs += 500;
    const liveBeforeDropIso = new Date(reconnectNowMs).toISOString();
    rig.latest.serverMessage(mkReconnectPut(1, 4, liveBeforeDropIso, 15));
    rig.latest.serverMessage(mkReconnectPut(2, 5, liveBeforeDropIso, 25));
    rig.latest.serverMessage(mkReconnectPut(3, 6, liveBeforeDropIso, 35));

    // Drop WS2 for 10 seconds, then reconnect.
    reconnectNowMs += 10_000;
    vi.useFakeTimers();
    try {
      rig.latest.serverDrop(1006);
      vi.advanceTimersByTime(500);
    } finally {
      vi.useRealTimers();
    }
    reconnectNowMs += 500;
    rig.latest.serverOpen();

    const newerReconnectIso = new Date(reconnectNowMs - 100).toISOString();
    const olderReconnectIso = new Date(reconnectNowMs - 12_000).toISOString();
    rig.latest.serverMessage(mkReconnectPut(1, 10, newerReconnectIso, 75));
    rig.latest.serverMessage(mkReconnectPut(2, 11, liveBeforeDropIso, 25));
    rig.latest.serverMessage(mkReconnectPut(3, 12, olderReconnectIso, 5));
    rig.latest.serverMessage(
      JSON.stringify({ type: "synced", bucket: "ENTITY_STATES", revision: 12 }),
    );

    reconnectNowMs += 100;
    const v1Pose = resolveLiveVehiclePose(
      skgReconnect.getCommandableVehicle(
        "boxbotix.local.robotics.uxs.vehicle.1",
      )!,
      {
        telemetryStatus: "reconnecting",
        skgStatus: skgReconnect.status,
        nowMs: reconnectNowMs,
      },
    );
    const v2Pose = resolveLiveVehiclePose(
      skgReconnect.getCommandableVehicle(
        "boxbotix.local.robotics.uxs.vehicle.2",
      )!,
      {
        telemetryStatus: "reconnecting",
        skgStatus: skgReconnect.status,
        nowMs: reconnectNowMs,
      },
    );
    const v3Pose = resolveLiveVehiclePose(
      skgReconnect.getCommandableVehicle(
        "boxbotix.local.robotics.uxs.vehicle.3",
      )!,
      {
        telemetryStatus: "reconnecting",
        skgStatus: skgReconnect.status,
        nowMs: reconnectNowMs,
      },
    );

    expect(v1Pose.stale).toBe(false);
    expect(v1Pose.headingDeg).toBe(75);
    expect(v2Pose.stale).toBe(true);
    expect(v3Pose.stale).toBe(true);

    skgReconnect.disconnect();
  });

  // spec: cop-ui / Primary attitude HUD, 4-state ControlAuthority banner, and external contact UI isolation
  it("renders NO HDG and HDG UNAVAILABLE when #33 heading is unknown (UINT16_MAX) and renders N / HDG 000° when 0° North is genuinely measured across WS1 and WS2", () => {
    let nowMs = Date.parse("2026-11-24T13:00:00.000Z");
    let ws1Socket: WebSocketLike | null = null;
    const telemetryStore = createTelemetryStore({
      now: () => nowMs,
      createSocket: () => {
        const s: WebSocketLike = {
          readyState: 1,
          onopen: null,
          onmessage: null,
          onerror: null,
          onclose: null,
          send: () => undefined,
          close: () => undefined,
        };
        ws1Socket = s;
        return s;
      },
    });
    const skgStore = createSkgStore({ now: () => nowMs });
    telemetryStore.connect("ws://127.0.0.1:8080/ws/telemetry");
    ws1Socket!.onopen?.(new Event("open") as never);

    const entityId = "boxbotix.local.robotics.uxs.vehicle.1";
    const makeHeadingSkgPut = (
      revision: number,
      hasMeasuredHeading: boolean,
      headingDeg: number,
      tsIso: string,
    ): string => {
      const mk = (
        predicate: string,
        object: unknown,
        opts: { confidence?: number; context?: string; ts?: string } = {},
      ): SkgTriple => ({
        subject: entityId,
        predicate,
        object,
        source: "mavlink_0xb1",
        timestamp: opts.ts ?? tsIso,
        confidence: opts.confidence ?? 1,
        ...(opts.context ? { context: opts.context } : {}),
      });
      return JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: entityId,
        revision,
        payload: {
          id: entityId,
          updated_at: tsIso,
          triples: [
            mk("uxs.domain.kind", "rover"),
            mk("uxs.authority.state", "companion-teleop"),
            mk("uxs.mode.companion", "teleop-velocity"),
            mk("uxs.link.tier", "mesh-high-rate"),
            mk("uxs.health.armed", true),
            mk("uxs.health.flags", {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            }),
            mk("uxs.health.failsafes", 0),
            mk("uxs.health.crcerrors", 0),
            mk("uxs.health.loopdtus", 1000),
            mk("uxs.health.maxloopdtus", 1200),
            mk("uxs.health.rttus", 400),
            mk("uxs.attitude.quaternion", [0, 0, 0, 0], {
              confidence: 0,
              ts: "1970-01-01T00:00:00Z",
            }),
            mk("uxs.attitude.rates", [0, 0, 0]),
            mk("uxs.kinematics.ned", [0, 0, 0], { context: "measured" }),
            mk("uxs.kinematics.vx", 0),
            mk("uxs.kinematics.vy", 3),
            mk("uxs.kinematics.vz", 0),
            hasMeasuredHeading
              ? mk("uxs.kinematics.headingdeg", headingDeg, {
                  confidence: 1,
                  context: "measured",
                })
              : mk("uxs.kinematics.headingdeg", 0, {
                  confidence: 0,
                  ts: "1970-01-01T00:00:00Z",
                }),
            mk("geo.location.latitude", 30.2672, { context: "measured" }),
            mk("geo.location.longitude", -97.7431, { context: "measured" }),
            mk("geo.location.altitude", 150, { context: "measured" }),
          ],
        },
      });
    };

    const drawnTexts: string[] = [];
    const mockCtx = {
      clearRect: vi.fn(),
      save: vi.fn(),
      restore: vi.fn(),
      beginPath: vi.fn(),
      closePath: vi.fn(),
      rect: vi.fn(),
      clip: vi.fn(),
      translate: vi.fn(),
      rotate: vi.fn(),
      setTransform: vi.fn(),
      fillRect: vi.fn(),
      strokeRect: vi.fn(),
      moveTo: vi.fn(),
      lineTo: vi.fn(),
      arc: vi.fn(),
      fill: vi.fn(),
      stroke: vi.fn(),
      setLineDash: vi.fn(),
      fillText: vi.fn((text: string) => {
        drawnTexts.push(text);
      }),
      fillStyle: "",
      strokeStyle: "",
      lineWidth: 1,
      globalAlpha: 1,
      font: "",
      textAlign: "left",
    } as unknown as CanvasRenderingContext2D;

    const rafCallbacks: FrameRequestCallback[] = [];
    const getCtxSpy = vi
      .spyOn(HTMLCanvasElement.prototype, "getContext")
      .mockImplementation(((contextId: string) =>
        contextId === "2d"
          ? mockCtx
          : null) as typeof HTMLCanvasElement.prototype.getContext);
    const rafSpy = vi
      .spyOn(window, "requestAnimationFrame")
      .mockImplementation((cb: FrameRequestCallback) => {
        rafCallbacks.push(cb);
        return rafCallbacks.length;
      });
    const cafSpy = vi
      .spyOn(window, "cancelAnimationFrame")
      .mockImplementation(() => undefined);

    const flushTicks = (): void => {
      const pending = rafCallbacks.splice(0, rafCallbacks.length);
      for (const cb of pending) {
        cb(nowMs);
      }
      flushSync();
    };

    // 1. Seed WS2 with unknown heading (#33 Hdg=65535 -> confidence: 0, hdg_deg: 0).
    const t0Iso = new Date(nowMs).toISOString();
    skgStore.ingestRawFrame(makeHeadingSkgPut(1, false, 0, t0Iso));
    skgStore.ingestRawFrame(
      JSON.stringify({ type: "synced", bucket: "ENTITY_STATES", revision: 1 }),
    );

    const hudHost = document.createElement("div");
    document.body.appendChild(hudHost);
    let hudApp: Record<string, unknown> | null = null;

    try {
      hudApp = mount(VehicleHud, {
        target: hudHost,
        props: {
          telemetryStore,
          get vehicle() {
            return skgStore.getCommandableVehicle(entityId);
          },
          skgStatus: "connected",
          now: () => nowMs,
        },
      });
      flushSync();
      drawnTexts.length = 0;
      flushTicks();

      const hudPanel = hudHost.querySelector('[data-testid="vehicle-hud"]');
      const hudAttitudeText = (): string | null =>
        hudHost.querySelector('[data-testid="hud-readout-attitude"] dd')
          ?.textContent ?? null;
      expect(hudPanel?.getAttribute("data-pose-source")).toBe("skg");
      expect(hudPanel?.getAttribute("data-heading")).toBe("unavailable");
      expect(
        hudHost
          .querySelector('[data-testid="hud-heading-unavailable"]')
          ?.textContent?.trim(),
      ).toBe("NO HDG");
      expect(drawnTexts).toContain("HDG UNAVAILABLE");
      expect(hudAttitudeText()).toBe("-- / -- / ---");
      expect(drawnTexts).not.toContain("N");

      // 2. WS1 frame arrives with unknown heading (has_heading: false, hdg_deg: 0) -> STILL unavailable!
      nowMs += 50;
      ws1Socket!.onmessage?.({
        data: JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.1",
          timestamp: nowMs,
          payload: {
            sysid: 1,
            domain: "rover",
            seq: 1,
            msg_id: 33,
            quat_wxyz: [0, 0, 0, 0],
            has_attitude: false,
            body_rates: [0, 0, 0],
            ned_xyz: [0, 0, 0],
            has_local_pos: true,
            ned_vel: [0, 3, 0],
            lat_lon_alt: [30.2672, -97.7431, 150],
            has_global_pos: true,
            hdg_deg: 0,
            has_heading: false,
            timestamp: nowMs,
          },
        }),
      } as MessageEvent<unknown>);
      drawnTexts.length = 0;
      flushTicks();

      expect(hudPanel?.getAttribute("data-pose-source")).toBe("ws1");
      expect(hudPanel?.getAttribute("data-heading")).toBe("unavailable");
      expect(drawnTexts).toContain("HDG UNAVAILABLE");
      expect(hudAttitudeText()).toBe("-- / -- / ---");
      expect(drawnTexts).not.toContain("N");

      // 3. WS1 frame arrives with genuinely measured 0° North (has_heading: true, hdg_deg: 0) -> renders N and HDG 000°!
      nowMs += 50;
      ws1Socket!.onmessage?.({
        data: JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.1",
          timestamp: nowMs,
          payload: {
            sysid: 1,
            domain: "rover",
            seq: 2,
            msg_id: 33,
            quat_wxyz: [0, 0, 0, 0],
            has_attitude: false,
            body_rates: [0, 0, 0],
            ned_xyz: [0, 0, 0],
            has_local_pos: true,
            ned_vel: [0, 3, 0],
            lat_lon_alt: [30.2672, -97.7431, 150],
            has_global_pos: true,
            hdg_deg: 0,
            has_heading: true,
            timestamp: nowMs,
          },
        }),
      } as MessageEvent<unknown>);
      drawnTexts.length = 0;
      flushTicks();

      expect(hudPanel?.getAttribute("data-pose-source")).toBe("ws1");
      expect(hudPanel?.getAttribute("data-heading")).toBe("measured");
      expect(
        hudHost.querySelector('[data-testid="hud-heading-unavailable"]'),
      ).toBeNull();
      expect(drawnTexts).toContain("N");
      expect(hudAttitudeText()).toBe("-- / -- / 000°");

      // 4. Disconnect WS1 and deliver a measured 0° North WS2 put -> SKG fallback ALSO renders N and HDG 000°!
      telemetryStore.disconnect();
      nowMs += 100;
      const tMeasuredSkgIso = new Date(nowMs).toISOString();
      skgStore.ingestRawFrame(makeHeadingSkgPut(2, true, 0, tMeasuredSkgIso));
      drawnTexts.length = 0;
      flushTicks();

      expect(hudPanel?.getAttribute("data-pose-source")).toBe("skg");
      expect(hudPanel?.getAttribute("data-heading")).toBe("measured");
      expect(drawnTexts).toContain("N");
      expect(hudAttitudeText()).toBe("-- / -- / 000°");

      // 5. Post-synced higher KV revision carrying an hour-old 30° pose when WS1 is disconnected MUST mark stale=true!
      nowMs += 100;
      const hourOldPoseIso = new Date(nowMs - 3_600_000).toISOString();
      skgStore.ingestRawFrame(makeHeadingSkgPut(3, true, 30, hourOldPoseIso));
      drawnTexts.length = 0;
      flushTicks();

      const regressedPose = resolveLiveVehiclePose(
        skgStore.getCommandableVehicle(entityId)!,
        {
          telemetryStatus: telemetryStore.status,
          skgStatus: "connected",
          nowMs,
        },
      );
      expect(regressedPose.source).toBe("skg");
      expect(regressedPose.headingDeg).toBe(30);
      expect(regressedPose.stale).toBe(true);
      expect(hudPanel?.getAttribute("data-stale")).toBe("true");

      // 6. Reconnect WS1 and deliver legacy startup wire shape ([1,0,0,0], [0,0,0], msg_id=33, hdg_deg=0, omitted flags) -> NO ATT + NO HDG!
      telemetryStore.connect("ws://127.0.0.1:8080/ws/telemetry");
      ws1Socket!.onopen?.(new Event("open") as never);
      nowMs += 50;
      ws1Socket!.onmessage?.({
        data: JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.1",
          timestamp: nowMs,
          payload: {
            sysid: 1,
            domain: "rover",
            seq: 10,
            msg_id: 33,
            quat_wxyz: [1, 0, 0, 0],
            body_rates: [0, 0, 0],
            ned_xyz: [0, 0, 0],
            ned_vel: [0, 0, 0],
            lat_lon_alt: [30.2672, -97.7431, 150],
            has_global_pos: true,
            hdg_deg: 0,
            timestamp: nowMs,
          },
        }),
      } as MessageEvent<unknown>);
      drawnTexts.length = 0;
      flushTicks();

      expect(hudPanel?.getAttribute("data-pose-source")).toBe("ws1");
      expect(hudPanel?.getAttribute("data-stale")).toBe("false");
      expect(hudPanel?.getAttribute("data-attitude")).toBe("unavailable");
      expect(hudPanel?.getAttribute("data-heading")).toBe("unavailable");
      expect(
        hudHost
          .querySelector('[data-testid="hud-attitude-unavailable"]')
          ?.textContent?.trim(),
      ).toBe("NO ATT");
      expect(
        hudHost
          .querySelector('[data-testid="hud-heading-unavailable"]')
          ?.textContent?.trim(),
      ).toBe("NO HDG");
      expect(drawnTexts).toContain("ATTITUDE UNAVAILABLE");
      expect(drawnTexts).toContain("HDG UNAVAILABLE");
      expect(hudAttitudeText()).toBe("-- / -- / ---");
      expect(drawnTexts).not.toContain("N");

      // 7. Unannotated legacy #31 level-North attitude clears both NO ATT and NO HDG,
      // and subsequent unannotated #32 and #33 position frames 50 ms later MUST keep both measured!
      nowMs += 50;
      ws1Socket!.onmessage?.({
        data: JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.1",
          timestamp: nowMs,
          payload: {
            sysid: 1,
            domain: "rover",
            seq: 11,
            msg_id: 31,
            quat_wxyz: [1, 0, 0, 0],
            body_rates: [0, 0, 0],
            ned_xyz: [0, 0, 0],
            ned_vel: [0, 0, 0],
            lat_lon_alt: [30.2672, -97.7431, 150],
            has_global_pos: true,
            hdg_deg: 0,
            timestamp: nowMs,
          },
        }),
      } as MessageEvent<unknown>);
      drawnTexts.length = 0;
      flushTicks();

      expect(hudPanel?.getAttribute("data-attitude")).toBe("measured");
      expect(hudPanel?.getAttribute("data-heading")).toBe("measured");
      expect(
        hudHost.querySelector('[data-testid="hud-attitude-unavailable"]'),
      ).toBeNull();
      expect(
        hudHost.querySelector('[data-testid="hud-heading-unavailable"]'),
      ).toBeNull();
      expect(drawnTexts).toContain("N");
      expect(hudAttitudeText()).toBe("0° / 0° / 0°");

      // 8. 50 ms later, unannotated #32 local-position carrying fused [1,0,0,0] keeps attitude + heading measured!
      nowMs += 50;
      ws1Socket!.onmessage?.({
        data: JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.1",
          timestamp: nowMs,
          payload: {
            sysid: 1,
            domain: "rover",
            seq: 12,
            msg_id: 32,
            quat_wxyz: [1, 0, 0, 0],
            body_rates: [0, 0, 0],
            ned_xyz: [2, -1, 0],
            ned_vel: [0, 0, 0],
            lat_lon_alt: [30.2672, -97.7431, 150],
            has_global_pos: true,
            hdg_deg: 0,
            timestamp: nowMs,
          },
        }),
      } as MessageEvent<unknown>);
      drawnTexts.length = 0;
      flushTicks();
      expect(hudPanel?.getAttribute("data-attitude")).toBe("measured");
      expect(hudPanel?.getAttribute("data-heading")).toBe("measured");
      expect(drawnTexts).toContain("N");
      expect(hudAttitudeText()).toBe("0° / 0° / 0°");

      // 9. Another 50 ms later, unannotated #33 global-position carrying fused [1,0,0,0] also stays measured!
      nowMs += 50;
      ws1Socket!.onmessage?.({
        data: JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.1",
          timestamp: nowMs,
          payload: {
            sysid: 1,
            domain: "rover",
            seq: 13,
            msg_id: 33,
            quat_wxyz: [1, 0, 0, 0],
            body_rates: [0, 0, 0],
            ned_xyz: [2, -1, 0],
            ned_vel: [0, 0, 0],
            lat_lon_alt: [30.2673, -97.7432, 150],
            has_global_pos: true,
            hdg_deg: 0,
            timestamp: nowMs,
          },
        }),
      } as MessageEvent<unknown>);
      drawnTexts.length = 0;
      flushTicks();
      expect(hudPanel?.getAttribute("data-attitude")).toBe("measured");
      expect(hudPanel?.getAttribute("data-heading")).toBe("measured");

      // 10. End WS1 session and open a new session: unannotated #33 resets back to NO ATT + NO HDG!
      telemetryStore.disconnect();
      telemetryStore.connect("ws://127.0.0.1:8080/ws/telemetry");
      ws1Socket!.onopen?.(new Event("open") as never);
      nowMs += 50;
      ws1Socket!.onmessage?.({
        data: JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.1",
          timestamp: nowMs,
          payload: {
            sysid: 1,
            domain: "rover",
            seq: 14,
            msg_id: 33,
            quat_wxyz: [1, 0, 0, 0],
            body_rates: [0, 0, 0],
            ned_xyz: [0, 0, 0],
            ned_vel: [0, 0, 0],
            lat_lon_alt: [30.2673, -97.7432, 150],
            has_global_pos: true,
            hdg_deg: 0,
            timestamp: nowMs,
          },
        }),
      } as MessageEvent<unknown>);
      drawnTexts.length = 0;
      flushTicks();
      expect(hudPanel?.getAttribute("data-attitude")).toBe("unavailable");
      expect(hudPanel?.getAttribute("data-heading")).toBe("unavailable");
    } finally {
      if (hudApp) unmount(hudApp);
      telemetryStore.disconnect();
      hudHost.remove();
      getCtxSpy.mockRestore();
      rafSpy.mockRestore();
      cafSpy.mockRestore();
    }
  });

  // spec: cop-ui / Primary attitude HUD, 4-state ControlAuthority banner, and external contact UI isolation
  it("keeps resolveLiveVehiclePose stale across multi-step historical SKG replay updates until an observation catches up or advances", () => {
    let browserNowMs = Date.parse("2026-11-24T12:00:00.000Z");
    const skgStore = createSkgStore({ now: () => browserNowMs });
    const entityId = "boxbotix.local.robotics.uxs.vehicle.1";

    const mkPut = (rev: number, poseIso: string, hdgDeg: number): string => {
      const mk = (predicate: string, object: unknown): SkgTriple => ({
        subject: entityId,
        predicate,
        object,
        source: "mavlink_0xb1",
        timestamp: poseIso,
        confidence: 1,
        context: "measured",
      });
      return JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: entityId,
        revision: rev,
        payload: {
          id: entityId,
          updated_at: new Date(browserNowMs).toISOString(),
          triples: [
            mk("uxs.domain.kind", "rover"),
            mk("uxs.authority.state", "companion-teleop"),
            mk("uxs.mode.companion", "teleop-velocity"),
            mk("uxs.link.tier", "mesh-high-rate"),
            mk("uxs.health.armed", true),
            mk("uxs.health.flags", {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            }),
            mk("uxs.health.failsafes", 0),
            mk("uxs.health.crcerrors", 0),
            mk("uxs.health.loopdtus", 1000),
            mk("uxs.health.maxloopdtus", 1200),
            mk("uxs.health.rttus", 400),
            mk("uxs.attitude.quaternion", [0, 0, 0, 0]),
            mk("uxs.attitude.rates", [0, 0, 0]),
            mk("uxs.kinematics.ned", [5, 0, 0]),
            mk("uxs.kinematics.vx", 0),
            mk("uxs.kinematics.vy", 0),
            mk("uxs.kinematics.vz", 0),
            mk("uxs.kinematics.headingdeg", hdgDeg),
            mk("geo.location.latitude", 30.2672),
            mk("geo.location.longitude", -97.7431),
            mk("geo.location.altitude", 150),
          ],
        },
      });
    };

    skgStore.ingestRawFrame(mkPut(1, "2026-11-24T11:59:59.500Z", 15));
    skgStore.ingestRawFrame(
      JSON.stringify({ type: "synced", bucket: "ENTITY_STATES", revision: 1 }),
    );

    // Live 12:00:00.000Z observation -> fresh.
    skgStore.ingestRawFrame(mkPut(2, "2026-11-24T12:00:00.000Z", 20));
    expect(
      resolveLiveVehiclePose(skgStore.getCommandableVehicle(entityId)!, {
        telemetryStatus: "reconnecting",
        skgStatus: "connected",
        nowMs: browserNowMs,
      }).stale,
    ).toBe(false);

    // First 11:00 replay update -> stale.
    browserNowMs += 100;
    skgStore.ingestRawFrame(mkPut(3, "2026-11-24T11:00:00.100Z", 30));
    expect(
      resolveLiveVehiclePose(skgStore.getCommandableVehicle(entityId)!, {
        telemetryStatus: "reconnecting",
        skgStatus: "connected",
        nowMs: browserNowMs,
      }).stale,
    ).toBe(true);

    // Second 11:00 replay update 100 ms newer than the first -> MUST remain stale!
    browserNowMs += 100;
    skgStore.ingestRawFrame(mkPut(4, "2026-11-24T11:00:00.200Z", 31));
    const afterSecondReplay = resolveLiveVehiclePose(
      skgStore.getCommandableVehicle(entityId)!,
      {
        telemetryStatus: "reconnecting",
        skgStatus: "connected",
        nowMs: browserNowMs,
      },
    );
    expect(afterSecondReplay.stale).toBe(true);
    expect(afterSecondReplay.headingDeg).toBe(31);

    // Genuinely new observation advancing past 12:00:00.000Z -> fresh again!
    browserNowMs += 300;
    skgStore.ingestRawFrame(mkPut(5, "2026-11-24T12:00:00.500Z", 35));
    const afterCatchUp = resolveLiveVehiclePose(
      skgStore.getCommandableVehicle(entityId)!,
      {
        telemetryStatus: "reconnecting",
        skgStatus: "connected",
        nowMs: browserNowMs,
      },
    );
    expect(afterCatchUp.stale).toBe(false);
    expect(afterCatchUp.headingDeg).toBe(35);
  });

  // spec: cop-ui / Primary attitude HUD, 4-state ControlAuthority banner, and external contact UI isolation
  // spec: cop-ui / Renderer-agnostic ViewportAdapter, surface-vs-safety-HUD layer split, and multi-domain tactical canvas
  it("clears retained previous-session attitude, heading, local position, and geographic frame origin across restarts while honoring legacy #32 local reports", () => {
    const entityId = "boxbotix.bbops.robotics.uxs.vehicle.1";
    let nowMs = Date.parse("2026-11-24T12:00:00.300Z");
    const ws2Rig = new MockWebSocketRig();
    const ws1Rig = new MockWebSocketRig();
    const skgStore = createSkgStore({
      now: () => nowMs,
      createSocket: ws2Rig.createSocket,
    });
    const telemetryStore = createTelemetryStore({
      now: () => nowMs,
      createSocket: ws1Rig.createSocket,
    });

    interface DomainAssertion<T> {
      value: T;
      measured: boolean;
      timestamp: string;
    }

    const buildMergedPut = (opts: {
      revision: number;
      healthIso: string;
      quat: DomainAssertion<[number, number, number, number]>;
      ned: DomainAssertion<[number, number, number]>;
      heading: DomainAssertion<number>;
      globalPos: DomainAssertion<[number, number, number]>;
      crcErrors?: number;
    }): string => {
      const healthTriple = (predicate: string, object: unknown): SkgTriple => ({
        subject: entityId,
        predicate,
        object,
        source: "mavlink_0xb1",
        timestamp: opts.healthIso,
        confidence: 1,
      });
      const poseTriple = (
        predicate: string,
        object: unknown,
        domain: { measured: boolean; timestamp: string },
      ): SkgTriple => ({
        subject: entityId,
        predicate,
        object,
        source: "mavlink_0xb1",
        timestamp: domain.timestamp,
        confidence: domain.measured ? 1 : 0,
        ...(domain.measured ? { context: "measured" } : {}),
      });

      return JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: entityId,
        revision: opts.revision,
        payload: {
          id: entityId,
          updated_at: opts.healthIso,
          triples: [
            healthTriple("uxs.domain.kind", "rover"),
            healthTriple("uxs.authority.state", "companion-teleop"),
            healthTriple("uxs.mode.companion", "teleop-velocity"),
            healthTriple("uxs.link.tier", "mesh-high-rate"),
            healthTriple("uxs.health.armed", true),
            healthTriple("uxs.health.flags", {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            }),
            healthTriple("uxs.health.failsafes", 0),
            healthTriple("uxs.health.crcerrors", opts.crcErrors ?? 0),
            healthTriple("uxs.health.loopdtus", 950),
            healthTriple("uxs.health.maxloopdtus", 1100),
            healthTriple("uxs.health.rttus", 350),
            poseTriple("uxs.attitude.quaternion", opts.quat.value, opts.quat),
            poseTriple("uxs.attitude.rates", [0, 0, 0], opts.quat),
            poseTriple("uxs.kinematics.ned", opts.ned.value, opts.ned),
            poseTriple("uxs.kinematics.vx", 0, opts.ned),
            poseTriple("uxs.kinematics.vy", 0, opts.ned),
            poseTriple("uxs.kinematics.vz", 0, opts.ned),
            poseTriple(
              "uxs.kinematics.headingdeg",
              opts.heading.value,
              opts.heading,
            ),
            poseTriple(
              "geo.location.latitude",
              opts.globalPos.value[0],
              opts.globalPos,
            ),
            poseTriple(
              "geo.location.longitude",
              opts.globalPos.value[1],
              opts.globalPos,
            ),
            poseTriple(
              "geo.location.altitude",
              opts.globalPos.value[2],
              opts.globalPos,
            ),
            healthTriple("dc.terms.title", "UXS rover #1"),
          ],
        },
      });
    };

    const hudTexts: string[] = [];
    const overlayTexts: string[] = [];
    const overlayTrailSegments: Array<{
      x0: number;
      y0: number;
      x1: number;
      y1: number;
    }> = [];

    const makeMock2dCtx = (
      kind: "hud" | "overlay" | "surface",
    ): CanvasRenderingContext2D => {
      let lastMoveX = 0;
      let lastMoveY = 0;
      const ctx = {
        clearRect: vi.fn(),
        save: vi.fn(),
        restore: vi.fn(),
        beginPath: vi.fn(),
        closePath: vi.fn(),
        rect: vi.fn(),
        clip: vi.fn(),
        translate: vi.fn(),
        rotate: vi.fn(),
        setTransform: vi.fn(),
        fillRect: vi.fn(),
        strokeRect: vi.fn(),
        moveTo: vi.fn((x: number, y: number) => {
          lastMoveX = x;
          lastMoveY = y;
        }),
        lineTo: vi.fn((x: number, y: number) => {
          if (
            kind === "overlay" &&
            ctx.strokeStyle === "rgba(96, 165, 250, 0.36)"
          ) {
            overlayTrailSegments.push({
              x0: lastMoveX,
              y0: lastMoveY,
              x1: x,
              y1: y,
            });
          }
          lastMoveX = x;
          lastMoveY = y;
        }),
        arc: vi.fn(),
        fill: vi.fn(),
        stroke: vi.fn(),
        setLineDash: vi.fn(),
        fillText: vi.fn((text: string) => {
          if (kind === "hud") {
            hudTexts.push(text);
          } else if (kind === "overlay") {
            overlayTexts.push(text);
          }
        }),
        fillStyle: "",
        strokeStyle: "",
        lineWidth: 1,
        globalAlpha: 1,
        font: "",
        textAlign: "left",
      };
      return ctx as unknown as CanvasRenderingContext2D;
    };

    const hudCtx = makeMock2dCtx("hud");
    const overlayCtx = makeMock2dCtx("overlay");
    const surfaceCtx = makeMock2dCtx("surface");

    const rafCallbacks: FrameRequestCallback[] = [];
    const getCtxSpy = vi
      .spyOn(HTMLCanvasElement.prototype, "getContext")
      .mockImplementation(function (
        this: HTMLCanvasElement,
        contextId: string,
      ) {
        if (contextId !== "2d") {
          return null;
        }
        if (this.classList.contains("hud-canvas")) {
          return hudCtx;
        }
        if (this.classList.contains("safety-hud-canvas")) {
          return overlayCtx;
        }
        return surfaceCtx;
      } as typeof HTMLCanvasElement.prototype.getContext);
    const rafSpy = vi
      .spyOn(window, "requestAnimationFrame")
      .mockImplementation((cb: FrameRequestCallback) => {
        rafCallbacks.push(cb);
        return rafCallbacks.length;
      });
    const cafSpy = vi
      .spyOn(window, "cancelAnimationFrame")
      .mockImplementation(() => undefined);

    const resetDrawn = (): void => {
      hudTexts.length = 0;
      overlayTexts.length = 0;
      overlayTrailSegments.length = 0;
    };

    const flushTicks = (): void => {
      flushSync();
      for (const cb of rafCallbacks.splice(0, rafCallbacks.length)) {
        cb(nowMs);
      }
      flushSync();
    };

    const hudHost = document.createElement("div");
    const canvasHost = document.createElement("div");
    document.body.append(hudHost, canvasHost);
    const adapter = new NedGridAdapter({ widthPx: 800, heightPx: 600 });
    const viewportStore = createViewportStore({
      skgStore,
      initialHash: "#ned=0,0,4,0",
    });
    let hudApp: Record<string, unknown> | null = null;
    let canvasApp: Record<string, unknown> | null = null;

    try {
      // Session 1 step A (12:00:00.150Z): initial local NED [0, 0, -2] + 90 deg East yaw + global fix.
      nowMs = Date.parse("2026-11-24T12:00:00.150Z");
      skgStore.connect("ws://127.0.0.1:8080/ws/graph");
      ws2Rig.latest.serverOpen();
      skgStore.ingestRawFrame(
        buildMergedPut({
          revision: 1,
          healthIso: "2026-11-24T12:00:00.150Z",
          quat: {
            value: eulerRadToQuaternionWxyz(0, 0, Math.PI / 2),
            measured: true,
            timestamp: "2026-11-24T12:00:00.100Z",
          },
          ned: {
            value: [0, 0, -2],
            measured: true,
            timestamp: "2026-11-24T12:00:00.150Z",
          },
          heading: {
            value: 90,
            measured: true,
            timestamp: "2026-11-24T12:00:00.100Z",
          },
          globalPos: {
            value: [37.7749, -122.4194, 25],
            measured: true,
            timestamp: "2026-11-24T12:00:00.150Z",
          },
        }),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );

      const makeExternalContact = (
        id: string,
        title: string,
        lla: [number, number, number],
      ) => ({
        id,
        kind: "external-contact" as const,
        title,
        contactType: "a-f-G-U-C",
        location: { latitude: lla[0], longitude: lla[1], altitude: lla[2] },
        kvRevision: 1,
        updatedAt: null,
        poisoned: false,
        poisonError: null,
        indexingProfile: null,
        source: "tak-bridge",
        observedAt: null,
        receivedAt: null,
        expiresAt: null,
        uncertaintyMeters: 5,
        feedStatus: "live" as const,
        ingestedAtMs: nowMs,
        triples: [],
      });
      skgStore.entities.set(
        "ais.uscg.cop.contact.vessel.sf",
        makeExternalContact(
          "ais.uscg.cop.contact.vessel.sf",
          "SF Beacon",
          [37.7749, -122.4194, 25],
        ),
      );
      skgStore.entities.set(
        "ais.uscg.cop.contact.vessel.austin",
        makeExternalContact(
          "ais.uscg.cop.contact.vessel.austin",
          "Austin Beacon",
          [30.2672, -97.7431, 150],
        ),
      );

      hudApp = mount(VehicleHud, {
        target: hudHost,
        props: {
          telemetryStore,
          get vehicle() {
            return skgStore.getCommandableVehicle(entityId);
          },
          skgStatus: "connected",
          now: () => nowMs,
        },
      });
      canvasApp = mount(TacticalCanvas, {
        target: canvasHost,
        props: {
          telemetryStore,
          skgStore,
          viewportStore,
          adapter,
          now: () => nowMs,
        },
      });
      flushTicks();
      const s1StepABeaconProj = adapter.project({
        lla: [37.7749, -122.4194, 25],
      });
      expect(s1StepABeaconProj.visible).toBe(true);

      // Session 1 step B (12:00:00.300Z): local NED advances to [12.5, -4.25, -2] while globalPos retains its cached 12:00:00.150Z fix; SF Beacon stays stationary.
      nowMs = Date.parse("2026-11-24T12:00:00.300Z");
      skgStore.ingestRawFrame(
        buildMergedPut({
          revision: 2,
          healthIso: "2026-11-24T12:00:00.300Z",
          quat: {
            value: eulerRadToQuaternionWxyz(0, 0, Math.PI / 2),
            measured: true,
            timestamp: "2026-11-24T12:00:00.100Z",
          },
          ned: {
            value: [12.5, -4.25, -2],
            measured: true,
            timestamp: "2026-11-24T12:00:00.200Z",
          },
          heading: {
            value: 90,
            measured: true,
            timestamp: "2026-11-24T12:00:00.100Z",
          },
          globalPos: {
            value: [37.7749, -122.4194, 25],
            measured: true,
            timestamp: "2026-11-24T12:00:00.150Z",
          },
        }),
      );
      resetDrawn();
      flushTicks();

      const hudPanel = hudHost.querySelector('[data-testid="vehicle-hud"]');
      const hudReadout = (testId: string): string | null =>
        hudHost.querySelector(`[data-testid="${testId}"] dd`)?.textContent ??
        null;
      const tacticalViewport = canvasHost.querySelector(
        '[data-testid="tactical-viewport"]',
      );
      expect(hudPanel?.getAttribute("data-attitude")).toBe("measured");
      expect(hudPanel?.getAttribute("data-heading")).toBe("measured");
      expect(hudPanel?.getAttribute("data-local-pos")).toBe("measured");
      expect(
        hudHost.querySelector('[data-testid="hud-local-pos-unavailable"]'),
      ).toBeNull();
      expect(hudReadout("hud-readout-gs")).toBe("0.0 m/s");
      expect(hudReadout("hud-readout-vs")).toBe("+0.0 m/s");
      expect(hudReadout("hud-readout-alt")).toBe("2.0 m");
      expect(tacticalViewport?.getAttribute("data-origin-anchored")).toBe(
        "true",
      );
      expect(
        canvasHost.querySelector('[data-testid="mixed-frame-withheld"]'),
      ).toBeNull();
      const s1NedProj = adapter.project({ ned: [12.5, -4.25, -2] });
      const s1GeoProj = adapter.project({ lla: [37.7749, -122.4194, 25] });
      expect(s1NedProj.visible).toBe(true);
      expect(s1GeoProj.visible).toBe(true);
      expect(
        Math.hypot(
          s1NedProj.x - s1StepABeaconProj.x,
          s1NedProj.y - s1StepABeaconProj.y,
        ),
      ).toBeCloseTo(Math.hypot(12.5, -4.25) * 4, 2);
      expect(s1GeoProj.x).toBe(s1StepABeaconProj.x);
      expect(s1GeoProj.y).toBe(s1StepABeaconProj.y);
      expect(overlayTexts).toContain("#1 rover");
      expect(overlayTexts).toContain("0.0m/s · 2.0m");
      expect(overlayTexts).toContain("SF Beacon");
      expect(overlayTexts).not.toContain("Austin Beacon");
      expect(overlayTrailSegments).toHaveLength(1);

      // Pan camera away from [0, 0] and tether to entityId before Session 2 restart to prove unmeasured [0, 0, 0] does not snap camera.
      adapter.setCamera({ centerNed: [40, -25] });
      viewportStore.tetherEntity(entityId);

      // Session 2 restarts 1 hour later (13:00:00.000Z admission) and receives #33 global fix with Hdg=65535 at 13:00:00.250Z.
      nowMs = Date.parse("2026-11-24T13:00:00.250Z");
      skgStore.ingestRawFrame(
        buildMergedPut({
          revision: 3,
          healthIso: "2026-11-24T13:00:00.250Z",
          quat: {
            value: [0, 0, 0, 0],
            measured: false,
            timestamp: "2026-11-24T13:00:00.000Z",
          },
          ned: {
            value: [0, 0, 0],
            measured: false,
            timestamp: "2026-11-24T13:00:00.000Z",
          },
          heading: {
            value: 0,
            measured: false,
            timestamp: "2026-11-24T13:00:00.250Z",
          },
          globalPos: {
            value: [30.2672, -97.7431, 150],
            measured: true,
            timestamp: "2026-11-24T13:00:00.250Z",
          },
        }),
      );
      resetDrawn();
      flushTicks();

      const afterRestartPose = resolveLiveVehiclePose(
        skgStore.getCommandableVehicle(entityId)!,
        {
          telemetryStatus: "reconnecting",
          skgStatus: "connected",
          nowMs,
        },
      );
      expect(afterRestartPose.source).toBe("skg");
      expect(afterRestartPose.stale).toBe(false);
      expect(afterRestartPose.lla).toEqual([30.2672, -97.7431, 150]);
      expect(afterRestartPose.hasAttitude).toBe(false);
      expect(afterRestartPose.hasHeading).toBe(false);
      expect(afterRestartPose.hasLocalPos).toBe(false);
      expect(afterRestartPose.hasVerifiedFrameReference).toBe(false);
      expect(afterRestartPose.quat).toEqual([0, 0, 0, 0]);
      expect(afterRestartPose.ned).toEqual([0, 0, 0]);
      expect(hudPanel?.getAttribute("data-stale")).toBe("false");
      expect(hudPanel?.getAttribute("data-attitude")).toBe("unavailable");
      expect(hudPanel?.getAttribute("data-heading")).toBe("unavailable");
      expect(hudPanel?.getAttribute("data-local-pos")).toBe("unavailable");
      expect(
        hudHost.querySelector('[data-testid="hud-heading-unavailable"]')
          ?.textContent,
      ).toContain("NO HDG");
      expect(
        hudHost.querySelector('[data-testid="hud-local-pos-unavailable"]')
          ?.textContent,
      ).toContain("NO POS");
      expect(hudTexts).toContain("ATTITUDE UNAVAILABLE");
      expect(hudTexts).toContain("HDG UNAVAILABLE");
      expect(hudReadout("hud-readout-gs")).toBe("--");
      expect(hudReadout("hud-readout-vs")).toBe("--");
      expect(hudReadout("hud-readout-alt")).toBe("--");
      expect(adapter.getCamera().originLla).toBeNull();
      expect(tacticalViewport?.getAttribute("data-origin-anchored")).toBe(
        "false",
      );
      expect(
        canvasHost.querySelector('[data-testid="mixed-frame-withheld"]'),
      ).not.toBeNull();
      expect(
        Number.isNaN(adapter.project({ lla: [37.7749, -122.4194, 25] }).rangeM),
      ).toBe(true);
      expect(
        Number.isNaN(adapter.project({ lla: [30.2672, -97.7431, 150] }).rangeM),
      ).toBe(true);
      expect(overlayTexts).toEqual([]);
      expect(overlayTrailSegments).toHaveLength(0);
      expect(adapter.getCamera().centerNed).toEqual([40, -25]);

      // Health-only update at 13:00:00.500Z preserves per-domain pose timestamps and unavailability.
      nowMs = Date.parse("2026-11-24T13:00:00.500Z");
      skgStore.ingestRawFrame(
        buildMergedPut({
          revision: 4,
          healthIso: "2026-11-24T13:00:00.500Z",
          crcErrors: 2,
          quat: {
            value: [0, 0, 0, 0],
            measured: false,
            timestamp: "2026-11-24T13:00:00.000Z",
          },
          ned: {
            value: [0, 0, 0],
            measured: false,
            timestamp: "2026-11-24T13:00:00.000Z",
          },
          heading: {
            value: 0,
            measured: false,
            timestamp: "2026-11-24T13:00:00.250Z",
          },
          globalPos: {
            value: [30.2672, -97.7431, 150],
            measured: true,
            timestamp: "2026-11-24T13:00:00.250Z",
          },
        }),
      );
      resetDrawn();
      flushTicks();
      const vehAfterHealth = skgStore.getCommandableVehicle(entityId)!;
      expect(vehAfterHealth.poseObservedAt).toBe("2026-11-24T13:00:00.250Z");
      expect(vehAfterHealth.hasAttitude).toBe(false);
      expect(vehAfterHealth.hasHeading).toBe(false);
      expect(vehAfterHealth.hasLocalPos).toBe(false);
      expect(vehAfterHealth.hasGlobalPos).toBe(true);
      expect(hudReadout("hud-readout-gs")).toBe("--");
      expect(hudReadout("hud-readout-alt")).toBe("--");
      expect(adapter.getCamera().originLla).toBeNull();
      expect(overlayTexts).toEqual([]);

      // Re-measure heading (#33 Hdg=180 deg) while attitude and local position remain unavailable.
      nowMs = Date.parse("2026-11-24T13:00:00.750Z");
      skgStore.ingestRawFrame(
        buildMergedPut({
          revision: 5,
          healthIso: "2026-11-24T13:00:00.750Z",
          quat: {
            value: [0, 0, 0, 0],
            measured: false,
            timestamp: "2026-11-24T13:00:00.000Z",
          },
          ned: {
            value: [0, 0, 0],
            measured: false,
            timestamp: "2026-11-24T13:00:00.000Z",
          },
          heading: {
            value: 180,
            measured: true,
            timestamp: "2026-11-24T13:00:00.750Z",
          },
          globalPos: {
            value: [30.2672, -97.7431, 150],
            measured: true,
            timestamp: "2026-11-24T13:00:00.750Z",
          },
        }),
      );
      resetDrawn();
      flushTicks();
      const afterHdgPose = resolveLiveVehiclePose(
        skgStore.getCommandableVehicle(entityId)!,
        { telemetryStatus: "reconnecting", skgStatus: "connected", nowMs },
      );
      expect(afterHdgPose.hasHeading).toBe(true);
      expect(afterHdgPose.headingDeg).toBe(180);
      expect(afterHdgPose.hasAttitude).toBe(false);
      expect(afterHdgPose.hasLocalPos).toBe(false);
      expect(afterHdgPose.hasVerifiedFrameReference).toBe(false);
      expect(hudPanel?.getAttribute("data-heading")).toBe("measured");
      expect(hudPanel?.getAttribute("data-attitude")).toBe("unavailable");
      expect(hudPanel?.getAttribute("data-local-pos")).toBe("unavailable");
      expect(hudReadout("hud-readout-gs")).toBe("--");
      expect(hudReadout("hud-readout-alt")).toBe("--");
      expect(adapter.getCamera().originLla).toBeNull();
      expect(overlayTexts).toEqual([]);
      expect(overlayTrailSegments).toHaveLength(0);

      // Re-measure local position (#32 [15, -8, -4]) while attitude remains unavailable -> re-anchors geographic origin to Austin!
      nowMs = Date.parse("2026-11-24T13:00:01.000Z");
      skgStore.ingestRawFrame(
        buildMergedPut({
          revision: 6,
          healthIso: "2026-11-24T13:00:01.000Z",
          quat: {
            value: [0, 0, 0, 0],
            measured: false,
            timestamp: "2026-11-24T13:00:00.000Z",
          },
          ned: {
            value: [15, -8, -4],
            measured: true,
            timestamp: "2026-11-24T13:00:01.000Z",
          },
          heading: {
            value: 180,
            measured: true,
            timestamp: "2026-11-24T13:00:00.750Z",
          },
          globalPos: {
            value: [30.2672, -97.7431, 150],
            measured: true,
            timestamp: "2026-11-24T13:00:00.750Z",
          },
        }),
      );
      resetDrawn();
      flushTicks();
      const afterNedPose = resolveLiveVehiclePose(
        skgStore.getCommandableVehicle(entityId)!,
        { telemetryStatus: "reconnecting", skgStatus: "connected", nowMs },
      );
      expect(afterNedPose.hasLocalPos).toBe(true);
      expect(afterNedPose.hasVerifiedFrameReference).toBe(true);
      expect(afterNedPose.ned).toEqual([15, -8, -4]);
      expect(afterNedPose.hasAttitude).toBe(false);
      expect(hudPanel?.getAttribute("data-local-pos")).toBe("measured");
      expect(
        hudHost.querySelector('[data-testid="hud-local-pos-unavailable"]'),
      ).toBeNull();
      expect(hudReadout("hud-readout-gs")).toBe("0.0 m/s");
      expect(hudReadout("hud-readout-vs")).toBe("+0.0 m/s");
      expect(hudReadout("hud-readout-alt")).toBe("4.0 m");
      expect(tacticalViewport?.getAttribute("data-origin-anchored")).toBe(
        "true",
      );
      expect(
        canvasHost.querySelector('[data-testid="mixed-frame-withheld"]'),
      ).toBeNull();
      const s2NedProj = adapter.project({ ned: [15, -8, -4] });
      const s2GeoProj = adapter.project({ lla: [30.2672, -97.7431, 150] });
      expect(s2NedProj.visible).toBe(true);
      expect(s2GeoProj.visible).toBe(true);
      expect(s2GeoProj.x).toBeCloseTo(s2NedProj.x, 4);
      expect(s2GeoProj.y).toBeCloseTo(s2NedProj.y, 4);
      expect(overlayTexts).toContain("#1 rover");
      expect(overlayTexts).toContain("0.0m/s · 4.0m");
      expect(overlayTexts).toContain("Austin Beacon");
      expect(overlayTexts).not.toContain("SF Beacon");
      // First post-restart local sample must NOT connect back to [0, 0, 0] or Session 1's trail.
      expect(overlayTrailSegments).toHaveLength(0);
      expect(adapter.getCamera().centerNed).toEqual([15, -8]);

      // Re-measure attitude (#31 45 deg yaw) + second post-restart NED [18, -6, -4] -> all domains measured & fresh Session 2 trail segment drawn.
      nowMs = Date.parse("2026-11-24T13:00:01.250Z");
      skgStore.ingestRawFrame(
        buildMergedPut({
          revision: 7,
          healthIso: "2026-11-24T13:00:01.250Z",
          quat: {
            value: eulerRadToQuaternionWxyz(0, 0, Math.PI / 4),
            measured: true,
            timestamp: "2026-11-24T13:00:01.250Z",
          },
          ned: {
            value: [18, -6, -4],
            measured: true,
            timestamp: "2026-11-24T13:00:01.250Z",
          },
          heading: {
            value: 45,
            measured: true,
            timestamp: "2026-11-24T13:00:01.250Z",
          },
          globalPos: {
            value: [30.2672, -97.7431, 150],
            measured: true,
            timestamp: "2026-11-24T13:00:00.750Z",
          },
        }),
      );
      resetDrawn();
      flushTicks();
      const afterAttPose = resolveLiveVehiclePose(
        skgStore.getCommandableVehicle(entityId)!,
        { telemetryStatus: "reconnecting", skgStatus: "connected", nowMs },
      );
      expect(afterAttPose.hasAttitude).toBe(true);
      expect(afterAttPose.hasHeading).toBe(true);
      expect(afterAttPose.hasLocalPos).toBe(true);
      expect(afterAttPose.headingDeg).toBeCloseTo(45, 5);
      expect(hudPanel?.getAttribute("data-attitude")).toBe("measured");
      expect(hudPanel?.getAttribute("data-heading")).toBe("measured");
      expect(hudPanel?.getAttribute("data-local-pos")).toBe("measured");
      expect(hudReadout("hud-readout-attitude")).toBe("0° / 0° / 45°");
      expect(overlayTrailSegments).toHaveLength(1);

      // Session 3 (14:00:00.200Z): genuine measured [0, 0, 0] local position & zero velocity WITHOUT any global fix (SKG + WS1).
      nowMs = Date.parse("2026-11-24T14:00:00.200Z");
      skgStore.ingestRawFrame(
        buildMergedPut({
          revision: 8,
          healthIso: "2026-11-24T14:00:00.200Z",
          quat: {
            value: eulerRadToQuaternionWxyz(0, 0, 0),
            measured: true,
            timestamp: "2026-11-24T14:00:00.200Z",
          },
          ned: {
            value: [0, 0, 0],
            measured: true,
            timestamp: "2026-11-24T14:00:00.200Z",
          },
          heading: {
            value: 0,
            measured: true,
            timestamp: "2026-11-24T14:00:00.200Z",
          },
          globalPos: {
            value: [0, 0, 0],
            measured: false,
            timestamp: "2026-11-24T14:00:00.000Z",
          },
        }),
      );
      resetDrawn();
      flushTicks();
      const zeroNoGpsSkgPose = resolveLiveVehiclePose(
        skgStore.getCommandableVehicle(entityId)!,
        { telemetryStatus: "reconnecting", skgStatus: "connected", nowMs },
      );
      expect(zeroNoGpsSkgPose.source).toBe("skg");
      expect(zeroNoGpsSkgPose.hasLocalPos).toBe(true);
      expect(zeroNoGpsSkgPose.lla).toBeNull();
      expect(zeroNoGpsSkgPose.hasVerifiedFrameReference).toBe(false);
      expect(adapter.getCamera().originLla).toBeNull();
      expect(tacticalViewport?.getAttribute("data-origin-anchored")).toBe(
        "false",
      );
      expect(
        canvasHost.querySelector('[data-testid="mixed-frame-withheld"]'),
      ).not.toBeNull();
      expect(hudPanel?.getAttribute("data-local-pos")).toBe("measured");
      expect(hudReadout("hud-readout-gs")).toBe("0.0 m/s");
      expect(hudReadout("hud-readout-alt")).toBe("0.0 m");
      expect(overlayTexts).toContain("#1 rover");
      expect(overlayTexts).toContain("0.0m/s · 0.0m");
      expect(overlayTexts).not.toContain("Austin Beacon");
      expect(overlayTexts).not.toContain("SF Beacon");

      nowMs = Date.parse("2026-11-24T14:00:00.250Z");
      telemetryStore.connect("ws://127.0.0.1:8080/ws/telemetry");
      ws1Rig.latest.serverOpen();
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.1",
          timestamp: nowMs,
          payload: {
            sysid: 1,
            domain: "rover",
            seq: 1,
            msg_id: 32,
            quat_wxyz: [1, 0, 0, 0],
            has_attitude: true,
            body_rates: [0, 0, 0],
            ned_xyz: [0, 0, 0],
            has_local_pos: true,
            ned_vel: [0, 0, 0],
            lat_lon_alt: [0, 0, 0],
            has_global_pos: false,
            hdg_deg: 0,
            has_heading: true,
            timestamp: nowMs,
          },
        }),
      );
      resetDrawn();
      flushTicks();
      const zeroNoGpsWs1Pose = resolveLiveVehiclePose(
        skgStore.getCommandableVehicle(entityId)!,
        {
          fast: telemetryStore.getKinematics(1),
          telemetryStatus: "connected",
          skgStatus: "connected",
          nowMs,
        },
      );
      expect(zeroNoGpsWs1Pose.source).toBe("ws1");
      expect(zeroNoGpsWs1Pose.hasLocalPos).toBe(true);
      expect(zeroNoGpsWs1Pose.lla).toBeNull();
      expect(zeroNoGpsWs1Pose.hasVerifiedFrameReference).toBe(false);
      expect(hudPanel?.getAttribute("data-pose-source")).toBe("ws1");
      expect(hudReadout("hud-readout-gs")).toBe("0.0 m/s");
      expect(hudReadout("hud-readout-alt")).toBe("0.0 m");
      expect(overlayTexts).toContain("#1 rover");
      expect(overlayTexts).toContain("0.0m/s · 0.0m");

      // Session 4 (15:00:00Z): legacy WS1 local-position lifecycle (omitted optional availability flags).
      telemetryStore.disconnect();
      telemetryStore.connect("ws://127.0.0.1:8080/ws/telemetry");
      ws1Rig.latest.serverOpen();
      nowMs = Date.parse("2026-11-24T15:00:00.000Z");
      skgStore.ingestRawFrame(
        buildMergedPut({
          revision: 9,
          healthIso: "2026-11-24T15:00:00.000Z",
          quat: {
            value: [0, 0, 0, 0],
            measured: false,
            timestamp: "2026-11-24T15:00:00.000Z",
          },
          ned: {
            value: [0, 0, 0],
            measured: false,
            timestamp: "2026-11-24T15:00:00.000Z",
          },
          heading: {
            value: 0,
            measured: false,
            timestamp: "2026-11-24T15:00:00.000Z",
          },
          globalPos: {
            value: [0, 0, 0],
            measured: false,
            timestamp: "2026-11-24T15:00:00.000Z",
          },
        }),
      );

      // 4a. Startup legacy #33 without a local report -> local position unavailable.
      nowMs = Date.parse("2026-11-24T15:00:00.050Z");
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.1",
          timestamp: nowMs,
          payload: {
            sysid: 1,
            domain: "rover",
            seq: 1,
            msg_id: 33,
            quat_wxyz: [1, 0, 0, 0],
            body_rates: [0, 0, 0],
            ned_xyz: [0, 0, 0],
            ned_vel: [0, 0, 0],
            lat_lon_alt: [0, 0, 0],
            has_global_pos: false,
            hdg_deg: 0,
            timestamp: nowMs,
          },
        }),
      );
      resetDrawn();
      flushTicks();
      expect(hudPanel?.getAttribute("data-pose-source")).toBe("ws1");
      expect(hudPanel?.getAttribute("data-local-pos")).toBe("unavailable");
      expect(hudReadout("hud-readout-gs")).toBe("--");
      expect(hudReadout("hud-readout-alt")).toBe("--");
      expect(overlayTexts).toEqual([]);

      // 4b. First legacy #32 LOCAL_POSITION_NED ([12, -5, -4], no GPS, omitted optional flags) -> rendered on HUD & map!
      nowMs = Date.parse("2026-11-24T15:00:00.100Z");
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.1",
          timestamp: nowMs,
          payload: {
            sysid: 1,
            domain: "rover",
            seq: 2,
            msg_id: 32,
            quat_wxyz: [1, 0, 0, 0],
            body_rates: [0, 0, 0],
            ned_xyz: [12, -5, -4],
            ned_vel: [0, 0, 0],
            lat_lon_alt: [0, 0, 0],
            has_global_pos: false,
            hdg_deg: 0,
            timestamp: nowMs,
          },
        }),
      );
      resetDrawn();
      flushTicks();
      expect(hudPanel?.getAttribute("data-pose-source")).toBe("ws1");
      expect(hudPanel?.getAttribute("data-local-pos")).toBe("measured");
      expect(hudReadout("hud-readout-gs")).toBe("0.0 m/s");
      expect(hudReadout("hud-readout-alt")).toBe("4.0 m");
      expect(overlayTexts).toContain("#1 rover");
      expect(overlayTexts).toContain("0.0m/s · 4.0m");

      // 4c. Following legacy #33 and #31 fused frames preserve local-position availability in that vehicle session.
      for (const [offsetMs, seq, msgId] of [
        [50, 3, 33],
        [100, 4, 31],
      ] as const) {
        nowMs = Date.parse("2026-11-24T15:00:00.100Z") + offsetMs;
        telemetryStore.ingestRawFrame(
          JSON.stringify({
            type: "data",
            subject: "bbops.telemetry.1",
            timestamp: nowMs,
            payload: {
              sysid: 1,
              domain: "rover",
              seq,
              msg_id: msgId,
              quat_wxyz: [1, 0, 0, 0],
              body_rates: [0, 0, 0],
              ned_xyz: [12, -5, -4],
              ned_vel: [0, 0, 0],
              lat_lon_alt: [0, 0, 0],
              has_global_pos: false,
              hdg_deg: 0,
              timestamp: nowMs,
            },
          }),
        );
        resetDrawn();
        flushTicks();
        expect(hudPanel?.getAttribute("data-local-pos")).toBe("measured");
        expect(hudReadout("hud-readout-gs")).toBe("0.0 m/s");
        expect(hudReadout("hud-readout-alt")).toBe("4.0 m");
        expect(overlayTexts).toContain("#1 rover");
        expect(overlayTexts).toContain("0.0m/s · 4.0m");
      }

      // 4d. Legacy #32 at measured zero ([0, 0, 0], no GPS, omitted flags) stays available;
      // 150ms after 4c (.200Z -> .350Z) is gated by 4 Hz throttle, then refreshes at +250ms (.450Z).
      nowMs = Date.parse("2026-11-24T15:00:00.350Z");
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.1",
          timestamp: nowMs,
          payload: {
            sysid: 1,
            domain: "rover",
            seq: 5,
            msg_id: 32,
            quat_wxyz: [1, 0, 0, 0],
            body_rates: [0, 0, 0],
            ned_xyz: [0, 0, 0],
            ned_vel: [0, 0, 0],
            lat_lon_alt: [0, 0, 0],
            has_global_pos: false,
            hdg_deg: 0,
            timestamp: nowMs,
          },
        }),
      );
      resetDrawn();
      flushTicks();
      expect(hudPanel?.getAttribute("data-local-pos")).toBe("measured");
      expect(hudReadout("hud-readout-alt")).toBe("4.0 m");
      expect(overlayTexts).toContain("#1 rover");
      expect(overlayTexts).toContain("0.0m/s · 0.0m");

      nowMs = Date.parse("2026-11-24T15:00:00.450Z");
      flushTicks();
      expect(hudReadout("hud-readout-gs")).toBe("0.0 m/s");
      expect(hudReadout("hud-readout-alt")).toBe("0.0 m");

      // 4e. Explicit modern has_local_pos: false remains authoritative even on msg_id=32.
      nowMs = Date.parse("2026-11-24T15:00:00.500Z");
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.1",
          timestamp: nowMs,
          payload: {
            sysid: 1,
            domain: "rover",
            seq: 6,
            msg_id: 32,
            quat_wxyz: [1, 0, 0, 0],
            has_attitude: true,
            body_rates: [0, 0, 0],
            ned_xyz: [12, -5, -4],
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
      resetDrawn();
      flushTicks();
      expect(hudPanel?.getAttribute("data-local-pos")).toBe("unavailable");
      expect(hudReadout("hud-readout-gs")).toBe("--");
      expect(hudReadout("hud-readout-alt")).toBe("--");
      expect(overlayTexts).toEqual([]);

      // 4f. Re-latch via legacy #32, then start a new vehicle session -> local position resets until a new #32 arrives.
      nowMs = Date.parse("2026-11-24T15:00:00.550Z");
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.1",
          timestamp: nowMs,
          payload: {
            sysid: 1,
            domain: "rover",
            seq: 7,
            msg_id: 32,
            quat_wxyz: [1, 0, 0, 0],
            body_rates: [0, 0, 0],
            ned_xyz: [6, -3, -2],
            ned_vel: [0, 0, 0],
            lat_lon_alt: [0, 0, 0],
            has_global_pos: false,
            hdg_deg: 0,
            timestamp: nowMs,
          },
        }),
      );
      flushTicks();
      expect(hudPanel?.getAttribute("data-local-pos")).toBe("measured");

      telemetryStore.disconnect();
      telemetryStore.connect("ws://127.0.0.1:8080/ws/telemetry");
      ws1Rig.latest.serverOpen();
      nowMs = Date.parse("2026-11-24T15:00:01.050Z");
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.1",
          timestamp: nowMs,
          payload: {
            sysid: 1,
            domain: "rover",
            seq: 1,
            msg_id: 33,
            quat_wxyz: [1, 0, 0, 0],
            body_rates: [0, 0, 0],
            ned_xyz: [0, 0, 0],
            ned_vel: [0, 0, 0],
            lat_lon_alt: [0, 0, 0],
            has_global_pos: false,
            hdg_deg: 0,
            timestamp: nowMs,
          },
        }),
      );
      resetDrawn();
      flushTicks();
      expect(hudPanel?.getAttribute("data-local-pos")).toBe("unavailable");
      expect(hudReadout("hud-readout-gs")).toBe("--");
      expect(hudReadout("hud-readout-alt")).toBe("--");
      expect(overlayTexts).toEqual([]);
    } finally {
      if (canvasApp) unmount(canvasApp);
      if (hudApp) unmount(hudApp);
      telemetryStore.disconnect();
      skgStore.disconnect();
      canvasHost.remove();
      hudHost.remove();
      getCtxSpy.mockRestore();
      rafSpy.mockRestore();
      cafSpy.mockRestore();
    }
  });

  // spec: cop-ui / Full-stack headless browser COP end-to-end verification and visual legibility
  it("gates semantic HUD readout refreshes to 4 Hz (250ms) and matches Fossen Ch. 2 USV crab angle across wraparound and deadband boundaries", () => {
    expect(HUD_READOUT_THROTTLE_MS).toBe(250);
    expect(USV_HUD_CRAB_DEADBAND_MPS).toBe(0.15);

    // Boundary checks on 4 Hz (250ms) throttle gate.
    expect(shouldRefreshHudReadout(null, 1_000, false)).toBe(true);
    expect(shouldRefreshHudReadout(1_000, 1_249, false)).toBe(false);
    expect(shouldRefreshHudReadout(1_000, 1_250, false)).toBe(true);
    expect(shouldRefreshHudReadout(1_000, 1_050, true)).toBe(true);
    expect(shouldRefreshHudReadout(1_000, 999, false)).toBe(true);

    // Generated PRNG + explicit wraparound/deadband sweep checked against computeCrabAngleVectors oracle.
    let state = 0x51a7_2301;
    const nextRand = () => {
      state ^= state << 13;
      state ^= state >>> 17;
      state ^= state << 5;
      return (state >>> 0) / 0x1_0000_0000;
    };

    const explicitCases: Array<{ hdgDeg: number; vn: number; ve: number }> = [
      { hdgDeg: 175, vn: -2.0, ve: -0.35 }, // +/-180 deg wraparound positive crab
      { hdgDeg: -175, vn: -2.0, ve: 0.35 }, // +/-180 deg wraparound negative crab
      { hdgDeg: 100, vn: 0.9, ve: 2.3 }, // portside crab ~ -30.1 deg
      { hdgDeg: 45, vn: 0.1, ve: 0.1 }, // just below 0.15 m/s deadband (0.1414 m/s)
      { hdgDeg: 45, vn: 0.12, ve: 0.1 }, // just above 0.15 m/s deadband (0.1562 m/s)
    ];

    let belowDeadbandHits = 0;
    let activeCrabHits = 0;

    for (let i = 0; i < 120; i += 1) {
      const sample =
        i < explicitCases.length
          ? explicitCases[i]!
          : {
              hdgDeg: nextRand() * 720 - 360,
              vn: nextRand() * 8 - 4,
              ve: nextRand() * 8 - 4,
            };
      const headingRad = (sample.hdgDeg * Math.PI) / 180;
      const pose = {
        source: "ws1" as const,
        stale: false,
        hasAttitude: true,
        hasHeading: true,
        hasLocalPos: true,
        hasVerifiedFrameReference: true,
        quat: eulerRadToQuaternionWxyz(0.05, -0.03, headingRad),
        ned: [12, -8, -1.5] as [number, number, number],
        vel: [sample.vn, sample.ve, -0.2] as [number, number, number],
        headingDeg: sample.hdgDeg,
        headingRad,
        lla: [30.2672, -97.7431, 150] as [number, number, number],
      };

      const oracle = computeCrabAngleVectors(headingRad, sample.vn, sample.ve);
      const boatReadout = formatVehicleHudReadouts(pose, "surface-boat");
      const quadReadout = formatVehicleHudReadouts(pose, "quadcopter");
      const roverReadout = formatVehicleHudReadouts(pose, "rover");

      expect(quadReadout.crabAngleDeg).toBeNull();
      expect(quadReadout.crabText).toBeNull();
      expect(roverReadout.crabAngleDeg).toBeNull();
      expect(roverReadout.crabText).toBeNull();

      if (!oracle.hasCourseSplit) {
        belowDeadbandHits += 1;
        expect(boatReadout.crabAngleDeg).toBeNull();
        expect(boatReadout.crabText).toBeNull();
      } else {
        activeCrabHits += 1;
        const expectedDeg = (oracle.crabAngleRad * 180) / Math.PI;
        expect(boatReadout.crabAngleDeg).not.toBeNull();
        expect(boatReadout.crabAngleDeg!).toBeCloseTo(expectedDeg, 6);
        expect(boatReadout.crabText).toBe(
          `${expectedDeg >= 0 ? "+" : ""}${expectedDeg.toFixed(1)}°`,
        );
      }
    }

    expect(belowDeadbandHits).toBeGreaterThanOrEqual(1);
    expect(activeCrabHits).toBeGreaterThanOrEqual(50);
  });

  // spec: cop-ui / Fleet health readiness, per-vehicle observation freshness, and last-known fault retention
  it("distinguishes stream readiness, LinkTier freshness, partial stream fallbacks, retained stale faults, and explicit ARMED/DISARMED labels", () => {
    expect(VEHICLE_FRESH_DEFAULT_MS).toBe(4_000);
    expect(VEHICLE_FRESH_SUPERVISORY_MS).toBe(11_000);
    expect(resolveVehicleFreshnessThresholdMs("sitl-local")).toBe(4_000);
    expect(resolveVehicleFreshnessThresholdMs("direct-bench")).toBe(4_000);
    expect(resolveVehicleFreshnessThresholdMs("mesh-high-rate")).toBe(4_000);
    expect(resolveVehicleFreshnessThresholdMs("mesh-supervisory")).toBe(11_000);

    expect(formatObservationAge(null)).toBe("age unknown");
    expect(formatObservationAge(450)).toBe("<1s ago");
    expect(formatObservationAge(4_200)).toBe("4s ago");
    expect(formatObservationAge(72_000)).toBe("1m 12s ago");
    expect(formatObservationAge(7_500_000)).toBe("2h 5m ago");
    expect(formatObservationAge(97_200_000)).toBe("1d 3h ago");

    // 1. Pre-sync & empty-fleet states NEVER claim nominal health.
    const preSyncConnecting = summarizeFleetHealth([], {
      skgStatus: "connecting",
      skgSynced: false,
      skgLastSyncedRevision: null,
    });
    expect(preSyncConnecting.state).toBe("connecting");
    expect(preSyncConnecting.badgeLabel).toBe("AWAITING FLEET DATA…");
    expect(preSyncConnecting.badgeLabel).not.toContain("NOMINAL");

    const preSyncReconnecting = summarizeFleetHealth([], {
      skgStatus: "reconnecting",
      skgSynced: false,
      skgLastSyncedRevision: null,
    });
    expect(preSyncReconnecting.state).toBe("connecting");
    expect(preSyncReconnecting.badgeLabel).toBe("RECONNECTING FLEET DATA…");

    const preSyncOffline = summarizeFleetHealth([], {
      skgStatus: "disconnected",
      skgSynced: false,
      skgLastSyncedRevision: null,
    });
    expect(preSyncOffline.state).toBe("unavailable");
    expect(preSyncOffline.badgeLabel).toBe("FLEET DATA UNAVAILABLE");

    // Synced with 0 UXS vehicles (even with an external COP contact) -> "empty" ("Connected · waiting for vehicles"), never nominal.
    const syncedEmptyWithContact = summarizeFleetHealth(
      [makeSampleExternalContact()],
      {
        skgStatus: "connected",
        skgSynced: true,
        skgLastSyncedRevision: 0,
      },
    );
    expect(syncedEmptyWithContact.state).toBe("empty");
    expect(syncedEmptyWithContact.badgeLabel).toBe(
      "Connected · waiting for vehicles",
    );

    // 2. Operator-facing stream pills name Telemetry and Fleet data; WS1/WS2 live in detailLabel.
    const pillsDegraded = summarizeStreamReadiness({
      telemetryStatus: "disconnected",
      freshTelemetryVehicleCount: 0,
      knownVehicleCount: 0,
      skgStatus: "connected",
      skgSynced: true,
      skgLastSyncedRevision: 4,
      skgEntityCount: 2,
    });
    expect(pillsDegraded.telemetry.label).toBe("Telemetry");
    expect(pillsDegraded.telemetry.stateLabel).toBe("Offline");
    expect(pillsDegraded.telemetry.detailLabel).toContain("WS1");
    expect(pillsDegraded.fleetData.label).toBe("Fleet data");
    expect(pillsDegraded.fleetData.stateLabel).toBe("Live · synced (2)");
    expect(pillsDegraded.fleetData.detailLabel).toContain("WS2");

    // 3. LinkTier scaling + partial stream degradation + explicit ARMED / DISARMED labels.
    let nowMs = Date.parse("2026-11-25T15:00:00.000Z");
    const highRateVehicle = makeSampleVehicle({
      id: "boxbotix.local.robotics.uxs.vehicle.1",
      sysid: 1,
      armed: true,
      linkTier: "mesh-high-rate",
      observedAt: new Date(nowMs).toISOString(),
      stateObservedAt: new Date(nowMs).toISOString(),
      stateIngestedAtMs: nowMs,
      stateIngestedLive: true,
    });
    const supervisoryDisarmed = makeSampleVehicle({
      id: "boxbotix.local.robotics.uxs.vehicle.2",
      sysid: 2,
      title: "Boat-2",
      domain: "surface-boat",
      armed: false,
      linkTier: "mesh-supervisory",
      observedAt: new Date(nowMs).toISOString(),
      stateObservedAt: new Date(nowMs).toISOString(),
      stateIngestedAtMs: nowMs,
      stateIngestedLive: true,
    });

    // Telemetry (WS1) offline while Fleet data (WS2) is connected+synced & fresh -> FLEET NOMINAL (2)!
    const ws1OfflineFleetNominal = summarizeFleetHealth(
      [highRateVehicle, supervisoryDisarmed],
      {
        telemetryStatus: "disconnected",
        skgStatus: "connected",
        skgSynced: true,
        skgLastSyncedRevision: 2,
        nowMs: nowMs + 2_000,
      },
    );
    expect(ws1OfflineFleetNominal.state).toBe("nominal");
    expect(ws1OfflineFleetNominal.badgeLabel).toBe("FLEET NOMINAL (2)");

    // Explicit ARMED / DISARMED across banner and filmstrip (never "SAFE").
    const liveStrip = buildFilmstripItems(
      [highRateVehicle, supervisoryDisarmed],
      [],
      undefined,
      {
        skgStatus: "connected",
        skgSynced: true,
        nowMs: nowMs + 2_000,
      },
    );
    expect(liveStrip[0]?.secondaryLabel).toBe("#1 · P2 · ARMED");
    expect(liveStrip[0]?.safetySeverity).toBe("success");
    expect(liveStrip[1]?.secondaryLabel).toBe("#2 · P2 · DISARMED");
    expect(liveStrip[1]?.safetySeverity).toBe("nominal");

    // Advance +9s: supervisory (#2, 11s threshold) is still fresh while high-rate (#1, 4s threshold) is stale!
    const atNineSec = nowMs + 9_000;
    const highRateFreshAt9s = evaluateVehicleFreshness(highRateVehicle, {
      skgStatus: "connected",
      skgSynced: true,
      nowMs: atNineSec,
    });
    const supervisoryFreshAt9s = evaluateVehicleFreshness(supervisoryDisarmed, {
      skgStatus: "connected",
      skgSynced: true,
      nowMs: atNineSec,
    });
    expect(highRateFreshAt9s.fresh).toBe(false);
    expect(highRateFreshAt9s.ageLabel).toBe("9s ago");
    expect(supervisoryFreshAt9s.fresh).toBe(true);

    const partialStaleSummary = summarizeFleetHealth(
      [highRateVehicle, supervisoryDisarmed],
      {
        skgStatus: "connected",
        skgSynced: true,
        skgLastSyncedRevision: 2,
        nowMs: atNineSec,
      },
    );
    expect(partialStaleSummary.state).toBe("stale");
    expect(partialStaleSummary.badgeLabel).toBe(
      "FLEET STALE (1/2 LAST KNOWN · 9s ago)",
    );

    // Stale fault-free ARMED vehicle (#1) withholds live green ("success") -> "warning" + LAST KNOWN.
    const staleArmedBanner = selectBannerPresentation(highRateVehicle, {
      skgStatus: "connected",
      skgSynced: true,
      nowMs: atNineSec,
    });
    expect(staleArmedBanner?.kind).toBe("uxs-vehicle");
    if (staleArmedBanner?.kind === "uxs-vehicle") {
      expect(staleArmedBanner.armedBadge.label).toBe("ARMED");
      expect(staleArmedBanner.armedBadge.severity).toBe("warning");
      expect(staleArmedBanner.freshness?.statusLabel).toBe(
        "LAST KNOWN · 9s ago",
      );
    }
    const staleStrip = buildFilmstripItems(
      [highRateVehicle, supervisoryDisarmed],
      [],
      undefined,
      { skgStatus: "connected", skgSynced: true, nowMs: atNineSec },
    );
    expect(staleStrip[0]?.secondaryLabel).toBe(
      "#1 · P2 · ARMED · LAST KNOWN (9s ago)",
    );
    expect(staleStrip[0]?.safetySeverity).toBe("warning");
    expect(
      resolveVehicleSafetyTone(highRateVehicle, { isStale: true }).tone,
    ).toBe("warning");

    // 4. Fleet data (WS2) drops while Telemetry (WS1) streams fresh 20 Hz pose:
    // pose stays live ("ws1", stale: false), while fleet health downgrades to "stale".
    nowMs = atNineSec + 1_000;
    const telemetryStore = createTelemetryStore({ now: () => nowMs });
    telemetryStore.ingestRawFrame(
      JSON.stringify({
        type: "data",
        subject: "bbops.telemetry.1",
        timestamp: nowMs,
        payload: {
          sysid: 1,
          domain: "quadcopter",
          seq: 1,
          msg_id: 32,
          quat_wxyz: [1, 0, 0, 0],
          has_attitude: true,
          body_rates: [0, 0, 0],
          ned_xyz: [12, -5, -20],
          has_local_pos: true,
          ned_vel: [1, 0, 0],
          lat_lon_alt: [30.2672, -97.7431, 168],
          has_global_pos: true,
          hdg_deg: 45,
          timestamp: nowMs,
        },
      }),
    );
    const liveWs1PoseUnderWs2Drop = resolveLiveVehiclePose(highRateVehicle, {
      fast: telemetryStore.getKinematics(1),
      telemetryLink: telemetryStore.getLinkState(1),
      telemetryStatus: "connected",
      skgStatus: "reconnecting",
      nowMs: nowMs + 100,
    });
    expect(liveWs1PoseUnderWs2Drop.source).toBe("ws1");
    expect(liveWs1PoseUnderWs2Drop.stale).toBe(false);

    const ws2DropSummary = summarizeFleetHealth([highRateVehicle], {
      telemetryStatus: "connected",
      getTelemetryLink: (sysid) => telemetryStore.getLinkState(sysid),
      skgStatus: "reconnecting",
      skgSynced: false,
      skgLastSyncedRevision: 2,
      nowMs: nowMs + 100,
    });
    expect(ws2DropSummary.state).toBe("stale");
    expect(ws2DropSummary.badgeLabel).toContain("FLEET STALE · LAST KNOWN");

    // 5. Retained faults survive link_lost with LAST KNOWN age and do not clear on link loss.
    const faultedP4 = makeSampleVehicle({
      authority: "mcu-failsafe",
      observedAt: new Date(nowMs).toISOString(),
      stateObservedAt: new Date(nowMs).toISOString(),
      stateIngestedAtMs: nowMs,
      stateIngestedLive: true,
    });
    nowMs += 6_000;
    telemetryStore.ingestRawFrame(
      JSON.stringify({
        type: "data",
        subject: "bbops.telemetry.events.1",
        timestamp: nowMs,
        payload: {
          sysid: 1,
          entity_id: "boxbotix.local.robotics.uxs.vehicle.1",
          domain: "quadcopter",
          seq: 2,
          msg_id: 0,
          kind: "link_lost",
          reasons: ["link_timeout"],
          armed: true,
          authority: "mcu-failsafe",
          companion_mode: "teleop-velocity",
          link_tier: "mesh-high-rate",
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
    expect(telemetryStore.malformedFrameCount).toBe(0);
    expect(telemetryStore.getLinkState(1)?.linkLost).toBe(true);
    const retainedFaultSummary = summarizeFleetHealth([faultedP4], {
      telemetryStatus: "connected",
      getTelemetryLink: (sysid) => telemetryStore.getLinkState(sysid),
      skgStatus: "connected",
      skgSynced: true,
      skgLastSyncedRevision: 3,
      nowMs,
    });
    expect(retainedFaultSummary.state).toBe("fault");
    expect(retainedFaultSummary.faultedCount).toBe(1);
    expect(retainedFaultSummary.hasStaleFaultContext).toBe(true);
    expect(retainedFaultSummary.badgeLabel).toBe(
      "! 1 FLEET FAULT (UXS #1 · P4) · LAST KNOWN 6s ago",
    );
  });

  // spec: cop-ui / Fleet health readiness, per-vehicle observation freshness, and last-known fault retention
  it("matches an independent reference model across 50 seeded multi-vehicle connection, link-loss, replay, and recovery histories", () => {
    interface RefSkgVehicle {
      sysid: number;
      linkTier: "mesh-high-rate" | "mesh-supervisory";
      armed: boolean;
      fault: "none" | "p4" | "p1";
      lastSkgObsMs: number;
    }

    interface RefWs1Vehicle {
      lastWs1PacketMs: number | null;
      linkLost: boolean;
      linkLostAtMs: number | null;
    }

    const reach = {
      connecting: 0,
      unavailable: 0,
      empty: 0,
      nominal: 0,
      stale: 0,
      faultLive: 0,
      faultLastKnown: 0,
      supervisoryFreshPast4s: 0,
      reconnectReplayStillStale: 0,
    };

    const mkEntityPut = (
      revision: number,
      v: RefSkgVehicle,
      obsMs: number,
    ): string => {
      const entityId = `boxbotix.local.robotics.uxs.vehicle.${v.sysid}`;
      const ts = new Date(obsMs).toISOString();
      const authority =
        v.fault === "p4"
          ? "mcu-failsafe"
          : v.fault === "p1"
            ? "direct-crsf-override"
            : "companion-teleop";
      const mk = (predicate: string, object: unknown): SkgTriple => ({
        subject: entityId,
        predicate,
        object,
        source: "mavlink_0xb1",
        timestamp: ts,
        confidence: 1,
      });
      return JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: entityId,
        revision,
        payload: {
          id: entityId,
          updated_at: ts,
          triples: [
            mk(
              "uxs.domain.kind",
              v.sysid === 2 ? "surface-boat" : "quadcopter",
            ),
            mk("uxs.authority.state", authority),
            mk("uxs.mode.companion", "teleop-velocity"),
            mk("uxs.link.tier", v.linkTier),
            mk("uxs.health.armed", v.armed),
            mk("uxs.health.flags", {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            }),
            mk("uxs.health.failsafes", 0),
            mk("uxs.health.crcerrors", 0),
            mk("uxs.health.loopdtus", 1000),
            mk("uxs.health.maxloopdtus", 1200),
            mk("uxs.health.rttus", 400),
            mk("uxs.attitude.quaternion", [1, 0, 0, 0]),
            mk("uxs.attitude.rates", [0, 0, 0]),
            mk("uxs.kinematics.ned", [v.sysid * 5, 0, -10]),
            mk("uxs.kinematics.vx", 1),
            mk("uxs.kinematics.vy", 0),
            mk("uxs.kinematics.vz", 0),
            mk("uxs.kinematics.headingdeg", 90),
            mk("geo.location.latitude", 30.2672),
            mk("geo.location.longitude", -97.7431),
            mk("geo.location.altitude", 160),
          ],
        },
      });
    };

    const mkLinkEventFrame = (
      sysid: number,
      kind: "link_lost" | "link_restored",
      seq: number,
      timestamp: number,
    ): string =>
      JSON.stringify({
        type: "data",
        subject: `bbops.telemetry.events.${sysid}`,
        timestamp,
        payload: {
          sysid,
          entity_id: `boxbotix.local.robotics.uxs.vehicle.${sysid}`,
          domain: sysid === 2 ? "surface-boat" : "quadcopter",
          seq: seq & 0xff,
          msg_id: 0,
          kind,
          reasons: [kind],
          armed: false,
          authority: "companion-teleop",
          companion_mode: "teleop-velocity",
          link_tier: sysid === 2 ? "mesh-supervisory" : "mesh-high-rate",
          flags: {
            clock_sync_locked: true,
            teleop_deadman_clamped: false,
            crsf_link_healthy: true,
            companion_trunk_healthy: true,
          },
          failsafes: 0,
          timestamp,
        },
      });

    for (let seed = 1; seed <= 50; seed += 1) {
      let rng = (seed * 0x9e37_79b9) >>> 0;
      const nextU32 = () => {
        rng ^= rng << 13;
        rng ^= rng >>> 17;
        rng ^= rng << 5;
        return rng >>> 0;
      };
      const pick = <T>(arr: readonly T[]): T =>
        arr[nextU32() % arr.length] as T;

      let nowMs = Date.parse("2026-11-25T16:00:00.000Z");
      const ws1Rig = new MockWebSocketRig();
      const ws2Rig = new MockWebSocketRig();
      const telemetryStore = createTelemetryStore({
        url: "ws://127.0.0.1:8080/ws/telemetry",
        now: () => nowMs,
        createSocket: ws1Rig.createSocket,
        initialBackoffMs: 60_000,
        maxBackoffMs: 60_000,
      });
      const skgStore = createSkgStore({
        url: "ws://127.0.0.1:8080/ws/graph",
        now: () => nowMs,
        createSocket: ws2Rig.createSocket,
        initialBackoffMs: 60_000,
        maxBackoffMs: 60_000,
      });

      let ws1Status:
        "disconnected" | "connecting" | "connected" | "reconnecting" =
        "disconnected";
      let ws2Status:
        "disconnected" | "connecting" | "connected" | "reconnecting" =
        "disconnected";
      let ws2Synced = false;
      let hasEverSynced = false;
      let kvRev = 0;

      const serverSkg = new Map<number, RefSkgVehicle>();
      let visibleSkg = new Map<number, RefSkgVehicle>();
      const browserMaxObsBySysId = new Map<number, number>();
      const awaitingAdvanceBySysId = new Set<number>();
      const browserWs1 = new Map<number, RefWs1Vehicle>();

      const cloneSkgMap = (src: Map<number, RefSkgVehicle>) => {
        const out = new Map<number, RefSkgVehicle>();
        for (const [k, v] of src) {
          out.set(k, { ...v });
        }
        return out;
      };

      for (let step = 0; step < 60; step += 1) {
        const action = nextU32() % 10;
        let wasReconnectReplay = false;

        if (action === 0) {
          nowMs += 1_000 + (nextU32() % 6_001);
        } else if (action === 1) {
          if (ws1Status === "disconnected") {
            telemetryStore.connect();
            ws1Status = "connecting";
          } else if (ws1Status === "connecting") {
            ws1Rig.latest.serverOpen();
            ws1Status = "connected";
          } else if (ws1Status === "reconnecting") {
            telemetryStore.connect();
            ws1Rig.latest.serverOpen();
            ws1Status = "connected";
          } else if (nextU32() % 2 === 0) {
            ws1Rig.latest.serverDrop(1006, "drop");
            ws1Status = "reconnecting";
          } else {
            telemetryStore.disconnect();
            ws1Status = "disconnected";
          }
        } else if (action === 2) {
          if (ws2Status === "disconnected") {
            skgStore.connect();
            ws2Status = "connecting";
            ws2Synced = false;
          } else if (ws2Status === "connecting") {
            ws2Rig.latest.serverOpen();
            ws2Status = "connected";
            ws2Synced = false;
          } else if (ws2Status === "reconnecting") {
            skgStore.connect();
            ws2Rig.latest.serverOpen();
            ws2Status = "connected";
            ws2Synced = false;
          } else if (nextU32() % 2 === 0) {
            ws2Rig.latest.serverDrop(1006, "drop");
            ws2Status = "reconnecting";
            ws2Synced = false;
          } else {
            skgStore.disconnect();
            ws2Status = "disconnected";
            ws2Synced = false;
          }
        } else if (action === 3) {
          if (ws2Status === "connected" && !ws2Synced) {
            const hadPriorSync = hasEverSynced;
            for (const v of serverSkg.values()) {
              kvRev += 1;
              ws2Rig.latest.serverMessage(
                mkEntityPut(kvRev, v, v.lastSkgObsMs),
              );
            }
            if (nextU32() % 3 === 0) {
              kvRev += 1;
              ws2Rig.latest.serverMessage(
                JSON.stringify({
                  type: "put",
                  bucket: "ENTITY_STATES",
                  key: "boxbotix.local.tak.cot.contact.bravo",
                  revision: kvRev,
                  payload: {
                    id: "boxbotix.local.tak.cot.contact.bravo",
                    triples: [
                      {
                        subject: "boxbotix.local.tak.cot.contact.bravo",
                        predicate: "cop.contact.type",
                        object: "a-f-G",
                        source: "cot",
                        timestamp: new Date(nowMs).toISOString(),
                        confidence: 1,
                      },
                    ],
                  },
                }),
              );
            }
            kvRev += 1;
            ws2Rig.latest.serverMessage(
              JSON.stringify({
                type: "synced",
                bucket: "ENTITY_STATES",
                revision: kvRev,
              }),
            );
            for (const existingSysid of Array.from(
              browserMaxObsBySysId.keys(),
            )) {
              if (!serverSkg.has(existingSysid)) {
                browserMaxObsBySysId.delete(existingSysid);
                awaitingAdvanceBySysId.delete(existingSysid);
              }
            }
            for (const v of serverSkg.values()) {
              const priorMax = browserMaxObsBySysId.get(v.sysid);
              if (priorMax === undefined || v.lastSkgObsMs > priorMax) {
                browserMaxObsBySysId.set(v.sysid, v.lastSkgObsMs);
                awaitingAdvanceBySysId.delete(v.sysid);
              } else if (hadPriorSync) {
                awaitingAdvanceBySysId.add(v.sysid);
              }
            }
            ws2Synced = true;
            hasEverSynced = true;
            visibleSkg = cloneSkgMap(serverSkg);
            wasReconnectReplay = hadPriorSync;
          }
        } else if (action === 4 || action === 5) {
          const sysid = pick([1, 2] as const);
          nowMs += 5;
          const updated: RefSkgVehicle = {
            sysid,
            linkTier:
              sysid === 2
                ? "mesh-supervisory"
                : pick(["mesh-high-rate", "mesh-supervisory"] as const),
            armed: (nextU32() & 1) === 1,
            fault: pick(["none", "none", "none", "p1", "p4"] as const),
            lastSkgObsMs: nowMs,
          };
          serverSkg.set(sysid, updated);
          if (ws2Status === "connected" && ws2Synced) {
            kvRev += 1;
            ws2Rig.latest.serverMessage(mkEntityPut(kvRev, updated, nowMs));
            visibleSkg.set(sysid, { ...updated });
            browserMaxObsBySysId.set(sysid, nowMs);
            awaitingAdvanceBySysId.delete(sysid);
          }
        } else if (action === 6) {
          const sysid = pick([1, 2] as const);
          if (ws1Status === "connected" && serverSkg.has(sysid)) {
            nowMs += 5;
            telemetryStore.ingestRawFrame(
              JSON.stringify({
                type: "data",
                subject: `bbops.telemetry.${sysid}`,
                timestamp: nowMs,
                payload: {
                  sysid,
                  domain: sysid === 2 ? "surface-boat" : "quadcopter",
                  seq: (step + 1) & 0xff,
                  msg_id: 32,
                  quat_wxyz: [1, 0, 0, 0],
                  has_attitude: true,
                  body_rates: [0, 0, 0],
                  ned_xyz: [10, 0, -5],
                  has_local_pos: true,
                  ned_vel: [1, 0, 0],
                  lat_lon_alt: [30.2672, -97.7431, 160],
                  has_global_pos: true,
                  hdg_deg: 0,
                  timestamp: nowMs,
                },
              }),
            );
            browserWs1.set(sysid, {
              lastWs1PacketMs: nowMs,
              linkLost: false,
              linkLostAtMs: null,
            });
          }
        } else if (action === 7) {
          const sysid = pick([1, 2] as const);
          if (ws1Status === "connected" && serverSkg.has(sysid)) {
            nowMs += 10;
            telemetryStore.ingestRawFrame(
              mkLinkEventFrame(sysid, "link_lost", step + 1, nowMs),
            );
            const prevW1 = browserWs1.get(sysid);
            browserWs1.set(sysid, {
              lastWs1PacketMs: prevW1?.lastWs1PacketMs ?? null,
              linkLost: true,
              linkLostAtMs: nowMs,
            });
          }
        } else if (action === 8) {
          const sysid = pick([1, 2] as const);
          const prevW1 = browserWs1.get(sysid);
          if (ws1Status === "connected" && prevW1?.linkLost) {
            nowMs += 10;
            telemetryStore.ingestRawFrame(
              mkLinkEventFrame(sysid, "link_restored", step + 1, nowMs),
            );
            browserWs1.set(sysid, {
              lastWs1PacketMs: nowMs,
              linkLost: false,
              linkLostAtMs: null,
            });
          }
        } else {
          const sysid = pick([1, 2] as const);
          if (ws2Status === "connected" && ws2Synced && serverSkg.has(sysid)) {
            serverSkg.delete(sysid);
            visibleSkg.delete(sysid);
            browserMaxObsBySysId.delete(sysid);
            awaitingAdvanceBySysId.delete(sysid);
            kvRev += 1;
            ws2Rig.latest.serverMessage(
              JSON.stringify({
                type: "delete",
                bucket: "ENTITY_STATES",
                key: `boxbotix.local.robotics.uxs.vehicle.${sysid}`,
                revision: kvRev,
              }),
            );
          }
        }

        expect(telemetryStore.malformedFrameCount).toBe(0);
        expect(skgStore.malformedFrameCount).toBe(0);

        const fleetLive = ws2Status === "connected" && ws2Synced;
        let refFaultCount = 0;
        let refStaleCount = 0;
        let refAnyFaultStale = false;

        for (const v of visibleSkg.values()) {
          const threshold = v.linkTier === "mesh-supervisory" ? 11_000 : 4_000;
          const w1 = browserWs1.get(v.sysid);
          const effectiveLinkLost =
            Boolean(w1?.linkLost) &&
            !(
              w1?.linkLostAtMs !== null &&
              w1?.linkLostAtMs !== undefined &&
              v.lastSkgObsMs > w1.linkLostAtMs
            );
          const isFresh =
            fleetLive &&
            !effectiveLinkLost &&
            !awaitingAdvanceBySysId.has(v.sysid) &&
            nowMs - v.lastSkgObsMs <= threshold;

          if (
            isFresh &&
            v.linkTier === "mesh-supervisory" &&
            nowMs - v.lastSkgObsMs > 4_000
          ) {
            reach.supervisoryFreshPast4s += 1;
          }

          if (!isFresh) {
            refStaleCount += 1;
          }
          if (v.fault !== "none") {
            refFaultCount += 1;
            if (!isFresh) {
              refAnyFaultStale = true;
            }
          }
        }

        const expectedState =
          refFaultCount > 0
            ? "fault"
            : !hasEverSynced
              ? ws2Status === "disconnected"
                ? "unavailable"
                : "connecting"
              : visibleSkg.size === 0
                ? fleetLive
                  ? "empty"
                  : ws2Status === "disconnected"
                    ? "unavailable"
                    : "connecting"
                : !fleetLive || refStaleCount > 0
                  ? "stale"
                  : "nominal";

        const context = {
          telemetryStatus: telemetryStore.status,
          getTelemetryLink: (s: number) => telemetryStore.getLinkState(s),
          skgStatus: skgStore.status,
          skgSynced: skgStore.synced,
          skgLastSyncedRevision: skgStore.lastSyncedRevision,
          nowMs,
        };
        const actual = summarizeFleetHealth(
          skgStore.entities.values(),
          context,
        );

        expect(actual.state, `seed=${seed} step=${step}`).toBe(expectedState);
        expect(
          actual.badgeLabel.startsWith("FLEET NOMINAL"),
          `seed=${seed} step=${step}`,
        ).toBe(expectedState === "nominal");
        expect(actual.faultedCount, `seed=${seed} step=${step}`).toBe(
          refFaultCount,
        );

        if (expectedState === "connecting") reach.connecting += 1;
        if (expectedState === "unavailable") reach.unavailable += 1;
        if (expectedState === "empty") reach.empty += 1;
        if (expectedState === "nominal") reach.nominal += 1;
        if (expectedState === "stale") {
          reach.stale += 1;
          if (wasReconnectReplay) {
            reach.reconnectReplayStillStale += 1;
          }
        }
        if (expectedState === "fault") {
          const expectedStaleFault = !fleetLive || refAnyFaultStale;
          expect(actual.hasStaleFaultContext, `seed=${seed} step=${step}`).toBe(
            expectedStaleFault,
          );
          if (expectedStaleFault) {
            reach.faultLastKnown += 1;
            expect(actual.badgeLabel).toContain("LAST KNOWN");
          } else {
            reach.faultLive += 1;
          }
        }

        const strip = selectFilmstripItems(skgStore, context);
        for (const item of strip) {
          expect(item.secondaryLabel).not.toContain("SAFE");
          if (item.kind === "uxs-vehicle" && item.stale) {
            expect(item.safetySeverity).not.toBe("success");
          }
        }
      }

      telemetryStore.disconnect();
      skgStore.disconnect();
    }

    expect(reach.connecting).toBeGreaterThanOrEqual(10);
    expect(reach.unavailable).toBeGreaterThanOrEqual(10);
    expect(reach.empty).toBeGreaterThanOrEqual(5);
    expect(reach.nominal).toBeGreaterThanOrEqual(10);
    expect(reach.stale).toBeGreaterThanOrEqual(10);
    expect(reach.faultLive).toBeGreaterThanOrEqual(10);
    expect(reach.faultLastKnown).toBeGreaterThanOrEqual(10);
    expect(reach.supervisoryFreshPast4s).toBeGreaterThanOrEqual(5);
    expect(reach.reconnectReplayStillStale).toBeGreaterThanOrEqual(5);
  });

  // spec: cop-ui / Fleet health readiness, per-vehicle observation freshness, and last-known fault retention
  it("rejects pose-only refresh of expired health, fast-reconnect unchanged snapshots, zero-confidence placeholders, out-of-order link_restored, and unverified poisoned-first freshness", () => {
    let nowMs = Date.parse("2026-11-25T17:00:00.000Z");
    const ws1Rig = new MockWebSocketRig();
    const ws2Rig = new MockWebSocketRig();
    const telemetryStore = createTelemetryStore({
      url: "ws://127.0.0.1:8080/ws/telemetry",
      now: () => nowMs,
      createSocket: ws1Rig.createSocket,
    });
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8080/ws/graph",
      now: () => nowMs,
      createSocket: ws2Rig.createSocket,
    });
    const entityId = "boxbotix.local.robotics.uxs.vehicle.1";
    const mkVehiclePut = (
      revision: number,
      obsMs: number,
      opts: { confidence?: number; armed?: boolean } = {},
    ) => {
      const ts = new Date(obsMs).toISOString();
      const conf = opts.confidence ?? 1;
      const armed = opts.armed ?? true;
      const mk = (predicate: string, object: unknown): SkgTriple => ({
        subject: entityId,
        predicate,
        object,
        source: "mavlink_0xb1",
        timestamp: ts,
        confidence: conf,
      });
      return JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: entityId,
        revision,
        payload: {
          id: entityId,
          updated_at: ts,
          triples: [
            mk("uxs.domain.kind", "quadcopter"),
            mk("uxs.authority.state", "companion-teleop"),
            mk("uxs.mode.companion", "teleop-velocity"),
            mk("uxs.link.tier", "mesh-high-rate"),
            mk("uxs.health.armed", armed),
            mk("uxs.health.flags", {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            }),
            mk("uxs.health.failsafes", 0),
            mk("uxs.health.crcerrors", 0),
            mk("uxs.health.loopdtus", 1000),
            mk("uxs.health.maxloopdtus", 1200),
            mk("uxs.health.rttus", 400),
            mk("uxs.attitude.quaternion", [1, 0, 0, 0]),
            mk("uxs.attitude.rates", [0, 0, 0]),
            mk("uxs.kinematics.ned", [10, -4, -12]),
            mk("uxs.kinematics.vx", 1),
            mk("uxs.kinematics.vy", 0),
            mk("uxs.kinematics.vz", 0),
            mk("uxs.kinematics.headingdeg", 90),
            mk("geo.location.latitude", 30.2672),
            mk("geo.location.longitude", -97.7431),
            mk("geo.location.altitude", 160),
          ],
        },
      });
    };
    const currentContext = () => ({
      telemetryStatus: telemetryStore.status,
      getTelemetryLink: (s: number) => telemetryStore.getLinkState(s),
      skgStatus: skgStore.status,
      skgSynced: skgStore.synced,
      skgLastSyncedRevision: skgStore.lastSyncedRevision,
      nowMs,
    });

    telemetryStore.connect();
    skgStore.connect();
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();

    // --- Scenario 3 (Zero-confidence placeholders): confidence=0 never qualifies as measured health ---
    ws2Rig.latest.serverMessage(mkVehiclePut(1, nowMs, { confidence: 0 }));
    ws2Rig.latest.serverMessage(
      JSON.stringify({ type: "synced", bucket: "ENTITY_STATES", revision: 1 }),
    );
    const zeroConfHealth = summarizeFleetHealth(
      skgStore.entities.values(),
      currentContext(),
    );
    expect(zeroConfHealth.state).toBe("stale");
    expect(zeroConfHealth.badgeLabel).toBe("FLEET STALE · LAST KNOWN (1)");
    const zeroConfVehicleFresh = evaluateVehicleFreshness(
      skgStore.getCommandableVehicle(entityId)!,
      currentContext(),
    );
    expect(zeroConfVehicleFresh.fresh).toBe(false);
    expect(zeroConfVehicleFresh.ageMs).toBeNull();
    expect(zeroConfVehicleFresh.ageLabel).toBe("age unknown");

    // Measured health observation restores nominal:
    nowMs += 500;
    ws2Rig.latest.serverMessage(mkVehiclePut(2, nowMs, { confidence: 1 }));
    expect(
      summarizeFleetHealth(skgStore.entities.values(), currentContext()).state,
    ).toBe("nominal");

    // --- Scenario 1 (Live WS #1 pose vs expired WS #2 health): 60s WS #2 silence + WS #1 pose packet ---
    nowMs += 60_000;
    ws1Rig.latest.serverMessage(
      JSON.stringify({
        type: "data",
        subject: "bbops.telemetry.1",
        timestamp: nowMs,
        payload: {
          sysid: 1,
          domain: "quadcopter",
          seq: 1,
          msg_id: 32,
          quat_wxyz: [1, 0, 0, 0],
          has_attitude: true,
          body_rates: [0, 0, 0],
          ned_xyz: [25, -4, -15],
          has_local_pos: true,
          ned_vel: [2, 0, 0],
          lat_lon_alt: [30.2672, -97.7431, 165],
          has_global_pos: true,
          hdg_deg: 90,
          timestamp: nowMs,
        },
      }),
    );
    const livePoseOnStaleHealth = resolveLiveVehiclePose(
      skgStore.getCommandableVehicle(entityId)!,
      {
        fast: telemetryStore.getKinematics(1),
        telemetryLink: telemetryStore.getLinkState(1),
        telemetryStatus: telemetryStore.status,
        skgStatus: skgStore.status,
        nowMs,
      },
    );
    expect(livePoseOnStaleHealth.source).toBe("ws1");
    expect(livePoseOnStaleHealth.stale).toBe(false);

    const expiredHealthWithLivePose = summarizeFleetHealth(
      skgStore.entities.values(),
      currentContext(),
    );
    expect(expiredHealthWithLivePose.state).toBe("stale");
    expect(expiredHealthWithLivePose.badgeLabel).toBe(
      "FLEET STALE · LAST KNOWN (1 · 1m 0s ago)",
    );

    // New WS #2 health observation restores nominal:
    nowMs += 250;
    const tLiveObs = nowMs;
    ws2Rig.latest.serverMessage(mkVehiclePut(3, tLiveObs, { armed: true }));
    expect(
      summarizeFleetHealth(skgStore.entities.values(), currentContext()).state,
    ).toBe("nominal");

    // --- Scenario 2 (Fast reconnect inside 4_000 ms threshold with WS #1 absent): nominal -> stale -> stale ---
    telemetryStore.disconnect();
    nowMs = tLiveObs + 100;
    ws2Rig.latest.serverDrop(1006, "fast-drop");
    expect(
      summarizeFleetHealth(skgStore.entities.values(), currentContext()).state,
    ).toBe("stale");

    nowMs = tLiveObs + 600; // still < 4_000 ms threshold!
    skgStore.connect();
    ws2Rig.latest.serverOpen();
    ws2Rig.latest.serverMessage(mkVehiclePut(3, tLiveObs, { armed: true }));
    ws2Rig.latest.serverMessage(
      JSON.stringify({ type: "synced", bucket: "ENTITY_STATES", revision: 3 }),
    );
    const fastReconnectHealth = summarizeFleetHealth(
      skgStore.entities.values(),
      currentContext(),
    );
    expect(fastReconnectHealth.state).toBe("stale");
    expect(fastReconnectHealth.badgeLabel).toContain(
      "FLEET STALE · LAST KNOWN",
    );

    // Advancing health observation restores nominal:
    nowMs = tLiveObs + 900;
    ws2Rig.latest.serverMessage(mkVehiclePut(4, nowMs, { armed: false }));
    expect(
      summarizeFleetHealth(skgStore.entities.values(), currentContext()).state,
    ).toBe("nominal");

    // --- Scenario 4 (Older link_restored does not clear newer link_lost) ---
    telemetryStore.connect();
    ws1Rig.latest.serverOpen();
    const tBase = nowMs;
    ws1Rig.latest.serverMessage(
      JSON.stringify({
        type: "data",
        subject: "bbops.telemetry.1",
        timestamp: tBase,
        payload: {
          sysid: 1,
          domain: "quadcopter",
          seq: 2,
          msg_id: 32,
          quat_wxyz: [1, 0, 0, 0],
          has_attitude: true,
          body_rates: [0, 0, 0],
          ned_xyz: [25, -4, -15],
          has_local_pos: true,
          ned_vel: [2, 0, 0],
          lat_lon_alt: [30.2672, -97.7431, 165],
          has_global_pos: true,
          hdg_deg: 90,
          timestamp: tBase,
        },
      }),
    );
    const mkLinkEv = (
      kind: "link_lost" | "link_restored",
      seq: number,
      ts: number,
    ) =>
      JSON.stringify({
        type: "data",
        subject: "bbops.telemetry.events.1",
        timestamp: ts,
        payload: {
          sysid: 1,
          entity_id: entityId,
          domain: "quadcopter",
          seq,
          msg_id: 0,
          kind,
          reasons: [kind],
          armed: false,
          authority: "companion-teleop",
          companion_mode: "teleop-velocity",
          link_tier: "mesh-high-rate",
          flags: {
            clock_sync_locked: true,
            teleop_deadman_clamped: false,
            crsf_link_healthy: true,
            companion_trunk_healthy: true,
          },
          failsafes: 0,
          timestamp: ts,
        },
      });
    nowMs = tBase + 3_000;
    ws1Rig.latest.serverMessage(mkLinkEv("link_lost", 3, tBase + 3_000));
    ws1Rig.latest.serverMessage(mkLinkEv("link_restored", 4, tBase + 1_000));
    expect(telemetryStore.getLinkState(1)?.linkLost).toBe(true);
    expect(
      summarizeFleetHealth(skgStore.entities.values(), currentContext()).state,
    ).toBe("stale");

    nowMs = tBase + 4_000;
    ws1Rig.latest.serverMessage(mkLinkEv("link_restored", 5, tBase + 4_000));
    ws2Rig.latest.serverMessage(mkVehiclePut(5, nowMs, { armed: false }));
    expect(telemetryStore.getLinkState(1)?.linkLost).toBe(false);
    expect(
      summarizeFleetHealth(skgStore.entities.values(), currentContext()).state,
    ).toBe("nominal");

    // --- Scenario 5 (Poisoned-first vehicle silent for 60s with WS #2 open) ---
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "delete",
        bucket: "ENTITY_STATES",
        key: entityId,
        revision: 6,
      }),
    );
    const poisonedKey = "boxbotix.local.robotics.uxs.vehicle.2";
    const poisonedStartMs = nowMs;
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "poisoned",
        bucket: "ENTITY_STATES",
        key: poisonedKey,
        revision: 7,
        error: "corrupt uxs msgpack",
      }),
    );
    nowMs = poisonedStartMs + 60_000;

    const poisonedEntity = skgStore.getEntity(poisonedKey)!;
    const pFresh = evaluatePoisonedVehicleFreshness(
      poisonedEntity,
      currentContext(),
    );
    expect(pFresh.fresh).toBe(false);
    expect(pFresh.staleReason).toBe("poisoned_unverified");
    expect(pFresh.ageMs).toBeNull();
    expect(pFresh.ageLabel).toBe("age unknown");
    expect(pFresh.decodeErrorAgeMs).toBe(60_000);
    expect(pFresh.decodeErrorAgeLabel).toBe("1m 0s ago");
    expect(pFresh.statusLabel).toBe(
      "LAST KNOWN · age unknown (decode error 1m 0s ago)",
    );

    const poisonedSummary = summarizeFleetHealth(
      skgStore.entities.values(),
      currentContext(),
    );
    expect(poisonedSummary.state).toBe("fault");
    expect(poisonedSummary.hasStaleFaultContext).toBe(true);
    expect(poisonedSummary.staleVehicleCount).toBe(1);
    expect(poisonedSummary.oldestStaleAgeLabel).toBeNull();
    // Summary badge includes LAST KNOWN without claiming "1m 0s ago" is observation age:
    expect(poisonedSummary.badgeLabel).toBe(
      "! 1 FLEET FAULT (UXS #2 · POISONED) · LAST KNOWN",
    );

    const poisonedBanner = selectBannerPresentation(
      poisonedEntity,
      currentContext(),
    );
    expect(poisonedBanner?.kind).toBe("poisoned-uxs-vehicle");
    if (poisonedBanner?.kind === "poisoned-uxs-vehicle") {
      expect(poisonedBanner.freshness?.statusLabel).toBe(
        "LAST KNOWN · age unknown (decode error 1m 0s ago)",
      );
    }

    const poisonedExceptions = buildFaultedOwnshipEntries(
      skgStore.entities.values(),
      currentContext(),
    );
    expect(poisonedExceptions).toHaveLength(1);
    expect(poisonedExceptions[0]?.poisoned).toBe(true);
    expect(poisonedExceptions[0]?.staleLabel).toBe(
      "LAST KNOWN · age unknown (decode error 1m 0s ago)",
    );

    const poisonedStrip = selectFilmstripItems(skgStore, currentContext());
    expect(poisonedStrip).toHaveLength(1);
    expect(poisonedStrip[0]?.stale).toBe(true);
    expect(poisonedStrip[0]?.safetySeverity).toBe("error");
    expect(poisonedStrip[0]?.ageLabel).toBe("age unknown");
    expect(poisonedStrip[0]?.secondaryLabel).toBe(
      "#2 · POISONED · LAST KNOWN (age unknown · decode error 1m 0s ago)",
    );

    telemetryStore.disconnect();
    skgStore.disconnect();
  });

  // spec: cop-ui / Fleet health readiness, per-vehicle observation freshness, and last-known fault retention
  it("expires FLEET NOMINAL past 4s under 1 Hz position-only and SYS_STATUS-only snapshots and rejects rttus-only mixed-confidence placeholders until a measured HEARTBEAT arrives", () => {
    const t0Ms = Date.parse("2026-11-25T19:00:00.000Z");
    let nowMs = t0Ms;
    const ws1Rig = new MockWebSocketRig();
    const ws2Rig = new MockWebSocketRig();
    const telemetryStore = createTelemetryStore({
      url: "ws://127.0.0.1:8080/ws/telemetry",
      now: () => nowMs,
      createSocket: ws1Rig.createSocket,
    });
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8080/ws/graph",
      now: () => nowMs,
      createSocket: ws2Rig.createSocket,
    });
    const entityId = "boxbotix.bbops.robotics.uxs.vehicle.1";
    const currentContext = () => ({
      telemetryStatus: telemetryStore.status,
      getTelemetryLink: (s: number) => telemetryStore.getLinkState(s),
      skgStatus: skgStore.status,
      skgSynced: skgStore.synced,
      skgLastSyncedRevision: skgStore.lastSyncedRevision,
      nowMs,
    });

    // Producer-shaped VehicleSnapshot.Triples() builder matching internal/uxsvocab/snapshot.go:
    const buildProducerSnapshotPut = (opts: {
      revision: number;
      hbObsMs: number;
      sysObsMs?: number;
      hasSysStatus?: boolean;
      localPosObsMs?: number;
      hasLocalPos?: boolean;
      nedX?: number;
      updatedAtMs: number;
      safetyConfidence?: number;
      flagsConfidence?: number;
      rttConfidence?: number;
    }) => {
      const hbIso = new Date(opts.hbObsMs).toISOString();
      const hasSys = opts.hasSysStatus ?? false;
      const sysIso = hasSys
        ? new Date(opts.sysObsMs ?? opts.hbObsMs).toISOString()
        : hbIso;
      const timingIso = hasSys
        ? new Date(opts.sysObsMs ?? opts.hbObsMs).toISOString()
        : "1970-01-01T00:00:00Z";
      const hasLocal = opts.hasLocalPos ?? false;
      const localIso = hasLocal
        ? new Date(opts.localPosObsMs ?? opts.hbObsMs).toISOString()
        : "1970-01-01T00:00:00Z";
      const safetyConf = opts.safetyConfidence ?? 1;
      const flagsConf = opts.flagsConfidence ?? safetyConf;
      const rttConf = opts.rttConfidence ?? (hasSys ? 1 : 0);

      const tr = (
        predicate: string,
        object: unknown,
        timestamp: string,
        confidence: number,
        context?: string,
      ): SkgTriple => ({
        subject: entityId,
        predicate,
        object,
        source: "mavlink_0xb1",
        timestamp,
        confidence,
        ...(context ? { context } : {}),
      });

      return JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: entityId,
        revision: opts.revision,
        payload: {
          id: entityId,
          updated_at: new Date(opts.updatedAtMs).toISOString(),
          triples: [
            tr("uxs.domain.kind", "quadcopter", hbIso, safetyConf),
            tr("uxs.authority.state", "companion-teleop", hbIso, safetyConf),
            tr("uxs.mode.companion", "teleop-velocity", hbIso, safetyConf),
            tr("uxs.link.tier", "mesh-high-rate", hbIso, safetyConf),
            tr("uxs.health.armed", true, hbIso, safetyConf),
            tr(
              "uxs.health.flags",
              {
                clock_sync_locked: true,
                teleop_deadman_clamped: false,
                crsf_link_healthy: true,
                companion_trunk_healthy: true,
              },
              hbIso,
              flagsConf,
            ),
            tr("uxs.health.failsafes", 0, sysIso, safetyConf),
            tr("uxs.health.crcerrors", 0, sysIso, safetyConf),
            tr(
              "uxs.health.loopdtus",
              hasSys ? 1100 : 0,
              timingIso,
              hasSys ? 1 : 0,
              hasSys ? "measured" : undefined,
            ),
            tr(
              "uxs.health.maxloopdtus",
              hasSys ? 1400 : 0,
              timingIso,
              hasSys ? 1 : 0,
              hasSys ? "measured" : undefined,
            ),
            tr(
              "uxs.health.rttus",
              hasSys || rttConf > 0 ? 390 : 0,
              rttConf > 0
                ? new Date(opts.updatedAtMs).toISOString()
                : timingIso,
              rttConf,
              rttConf > 0 ? "measured" : undefined,
            ),
            tr(
              "uxs.attitude.quaternion",
              [0, 0, 0, 0],
              "1970-01-01T00:00:00Z",
              0,
            ),
            tr("uxs.attitude.rates", [0, 0, 0], "1970-01-01T00:00:00Z", 0),
            tr(
              "uxs.kinematics.ned",
              [opts.nedX ?? 0, -1.5, -12],
              localIso,
              hasLocal ? 1 : 0,
              hasLocal ? "measured" : undefined,
            ),
            tr(
              "uxs.kinematics.vx",
              hasLocal ? 2 : 0,
              localIso,
              hasLocal ? 1 : 0,
              hasLocal ? "measured" : undefined,
            ),
            tr(
              "uxs.kinematics.vy",
              0,
              localIso,
              hasLocal ? 1 : 0,
              hasLocal ? "measured" : undefined,
            ),
            tr(
              "uxs.kinematics.vz",
              0,
              localIso,
              hasLocal ? 1 : 0,
              hasLocal ? "measured" : undefined,
            ),
            tr("uxs.kinematics.headingdeg", 0, "1970-01-01T00:00:00Z", 0),
            tr("geo.location.latitude", 0, "1970-01-01T00:00:00Z", 0),
            tr("geo.location.longitude", 0, "1970-01-01T00:00:00Z", 0),
            tr("geo.location.altitude", 0, "1970-01-01T00:00:00Z", 0),
            tr("dc.terms.title", "UXS-1", hbIso, 1),
          ],
        },
      });
    };

    telemetryStore.connect();
    skgStore.connect();
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();

    // --- Part A (Mixed-confidence Finding 2): rttus confidence=1 while safety predicates have confidence=0 ---
    ws2Rig.latest.serverMessage(
      buildProducerSnapshotPut({
        revision: 1,
        hbObsMs: t0Ms,
        updatedAtMs: t0Ms,
        safetyConfidence: 0,
        rttConfidence: 1,
      }),
    );
    ws2Rig.latest.serverMessage(
      JSON.stringify({ type: "synced", bucket: "ENTITY_STATES", revision: 1 }),
    );
    const mixedTimingOnly = summarizeFleetHealth(
      skgStore.entities.values(),
      currentContext(),
    );
    expect(mixedTimingOnly.state).toBe("stale");
    expect(mixedTimingOnly.badgeLabel).toBe("FLEET STALE · LAST KNOWN (1)");
    expect(
      evaluateVehicleFreshness(
        skgStore.getCommandableVehicle(entityId)!,
        currentContext(),
      ).ageLabel,
    ).toBe("age unknown");

    // Partial safety measurement (5 of 6 predicates confidence=1, uxs.health.flags confidence=0) also stays stale:
    ws2Rig.latest.serverMessage(
      buildProducerSnapshotPut({
        revision: 2,
        hbObsMs: t0Ms,
        updatedAtMs: t0Ms,
        safetyConfidence: 1,
        flagsConfidence: 0,
        rttConfidence: 1,
      }),
    );
    expect(
      summarizeFleetHealth(skgStore.entities.values(), currentContext()).state,
    ).toBe("stale");

    // --- Part B (Producer-derived position-only Finding 1): 1 HEARTBEAT at T, then 1 Hz #32 LOCAL_POSITION_NED for 6s ---
    ws2Rig.latest.serverMessage(
      buildProducerSnapshotPut({
        revision: 3,
        hbObsMs: t0Ms,
        updatedAtMs: t0Ms,
      }),
    );
    expect(
      summarizeFleetHealth(skgStore.entities.values(), currentContext())
        .badgeLabel,
    ).toBe("FLEET NOMINAL (1)");

    for (let sec = 1; sec <= 6; sec += 1) {
      nowMs = t0Ms + sec * 1_000;
      ws2Rig.latest.serverMessage(
        buildProducerSnapshotPut({
          revision: 3 + sec,
          hbObsMs: t0Ms,
          hasSysStatus: sec >= 5,
          sysObsMs: sec >= 5 ? t0Ms + 5_000 : undefined,
          hasLocalPos: true,
          localPosObsMs: nowMs,
          nedX: sec * 2,
          updatedAtMs: nowMs,
        }),
      );
      const summary = summarizeFleetHealth(
        skgStore.entities.values(),
        currentContext(),
      );
      if (sec <= 4) {
        expect(summary.state, `at T+${sec}s`).toBe("nominal");
      } else {
        expect(summary.state, `at T+${sec}s`).toBe("stale");
        expect(summary.badgeLabel, `at T+${sec}s`).toBe(
          `FLEET STALE · LAST KNOWN (1 · ${sec}s ago)`,
        );
      }
    }

    // Delivering a fresh #0 HEARTBEAT at T+7s restores FLEET NOMINAL (1):
    nowMs = t0Ms + 7_000;
    ws2Rig.latest.serverMessage(
      buildProducerSnapshotPut({
        revision: 10,
        hbObsMs: nowMs,
        hasSysStatus: true,
        sysObsMs: t0Ms + 5_000,
        hasLocalPos: true,
        localPosObsMs: t0Ms + 6_000,
        nedX: 12,
        updatedAtMs: nowMs,
      }),
    );
    const recoveredSummary = summarizeFleetHealth(
      skgStore.entities.values(),
      currentContext(),
    );
    expect(recoveredSummary.state).toBe("nominal");
    expect(recoveredSummary.badgeLabel).toBe("FLEET NOMINAL (1)");

    telemetryStore.disconnect();
    skgStore.disconnect();
  });

  // spec: cop-ui / Fleet health readiness, per-vehicle observation freshness, and last-known fault retention
  it("withholds FLEET NOMINAL on first-sight post-sync delayed safety snapshots and partial safety updates until a complete new #0 HEARTBEAT arrives", () => {
    const ws1Rig = new MockWebSocketRig();
    const ws2Rig = new MockWebSocketRig();
    const producerT0Ms = Date.parse("2026-11-25T16:00:00.000Z");
    // Exercise skewed browser clock (+30 minutes ahead of producer) so raw wall-clock difference cannot mask bugs:
    let nowMs = producerT0Ms + 1_800_000;

    const telemetryStore = createTelemetryStore({
      url: "ws://127.0.0.1:8081/ws",
      createSocket: ws1Rig.createSocket,
      now: () => nowMs,
    });
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8082/ws",
      createSocket: ws2Rig.createSocket,
      now: () => nowMs,
    });

    const entityId = "boxbotix.local.robotics.uxs.vehicle.1";
    const currentContext = () => ({
      telemetryStatus: telemetryStore.status,
      getTelemetryLink: (s: number) => telemetryStore.getLinkState(s),
      skgStatus: skgStore.status,
      skgSynced: skgStore.synced,
      skgLastSyncedRevision: skgStore.lastSyncedRevision,
      nowMs,
    });

    const buildSnapshotPut = (opts: {
      revision: number;
      safetyObsMs: number;
      flagsObsMs?: number;
      armed?: boolean;
      armedObsMs?: number;
      nedObsMs?: number;
      updatedAtMs: number;
    }): string => {
      const safetyIso = new Date(opts.safetyObsMs).toISOString();
      const flagsIso = new Date(
        opts.flagsObsMs ?? opts.safetyObsMs,
      ).toISOString();
      const armedIso = new Date(
        opts.armedObsMs ?? opts.safetyObsMs,
      ).toISOString();
      const hasNed = opts.nedObsMs !== undefined;
      const nedIso = hasNed
        ? new Date(opts.nedObsMs!).toISOString()
        : "1970-01-01T00:00:00Z";
      const tr = (
        predicate: string,
        object: unknown,
        timestamp: string,
        confidence = 1,
        context?: string,
      ): SkgTriple => ({
        subject: entityId,
        predicate,
        object,
        source: "mavlink_0xb1",
        timestamp,
        confidence,
        ...(context ? { context } : {}),
      });
      return JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: entityId,
        revision: opts.revision,
        payload: {
          id: entityId,
          updated_at: new Date(opts.updatedAtMs).toISOString(),
          triples: [
            tr("uxs.domain.kind", "quadcopter", safetyIso),
            tr("uxs.authority.state", "companion-teleop", safetyIso),
            tr("uxs.mode.companion", "teleop-velocity", safetyIso),
            tr("uxs.link.tier", "mesh-high-rate", safetyIso),
            tr("uxs.health.armed", opts.armed ?? true, armedIso),
            tr(
              "uxs.health.flags",
              {
                clock_sync_locked: true,
                teleop_deadman_clamped: false,
                crsf_link_healthy: true,
                companion_trunk_healthy: true,
              },
              flagsIso,
            ),
            tr("uxs.health.failsafes", 0, safetyIso),
            tr("uxs.health.crcerrors", 0, safetyIso),
            tr("uxs.health.loopdtus", 0, "1970-01-01T00:00:00Z", 0),
            tr("uxs.health.maxloopdtus", 0, "1970-01-01T00:00:00Z", 0),
            tr("uxs.health.rttus", 0, "1970-01-01T00:00:00Z", 0),
            tr(
              "uxs.attitude.quaternion",
              [0, 0, 0, 0],
              "1970-01-01T00:00:00Z",
              0,
            ),
            tr("uxs.attitude.rates", [0, 0, 0], "1970-01-01T00:00:00Z", 0),
            tr(
              "uxs.kinematics.ned",
              [12, -2, -15],
              nedIso,
              hasNed ? 1 : 0,
              hasNed ? "measured" : undefined,
            ),
            tr("uxs.kinematics.vx", hasNed ? 2 : 0, nedIso, hasNed ? 1 : 0),
            tr("uxs.kinematics.vy", 0, nedIso, hasNed ? 1 : 0),
            tr("uxs.kinematics.vz", 0, nedIso, hasNed ? 1 : 0),
            tr("uxs.kinematics.headingdeg", 0, "1970-01-01T00:00:00Z", 0),
            tr("geo.location.latitude", 0, "1970-01-01T00:00:00Z", 0),
            tr("geo.location.longitude", 0, "1970-01-01T00:00:00Z", 0),
            tr("geo.location.altitude", 0, "1970-01-01T00:00:00Z", 0),
            tr("dc.terms.title", "UXS-1", safetyIso),
          ],
        },
      });
    };

    telemetryStore.connect();
    skgStore.connect();
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();

    // --- Sequence 1: Empty store syncs, then receives ONLY the T+6s producer position snapshot ---
    ws2Rig.latest.serverMessage(
      JSON.stringify({ type: "synced", bucket: "ENTITY_STATES", revision: 0 }),
    );
    nowMs += 6_000;
    ws2Rig.latest.serverMessage(
      buildSnapshotPut({
        revision: 1,
        safetyObsMs: producerT0Ms,
        nedObsMs: producerT0Ms + 6_000,
        updatedAtMs: producerT0Ms + 6_000,
      }),
    );

    const firstSightSummary = summarizeFleetHealth(
      skgStore.entities.values(),
      currentContext(),
    );
    expect(firstSightSummary.state).toBe("stale");
    expect(firstSightSummary.badgeLabel).toBe(
      "FLEET STALE · LAST KNOWN (1 · 6s ago)",
    );

    // Complete new #0 HEARTBEAT at T+7s recovers FLEET NOMINAL (1):
    nowMs += 1_000;
    const t7ProducerMs = producerT0Ms + 7_000;
    ws2Rig.latest.serverMessage(
      buildSnapshotPut({
        revision: 2,
        safetyObsMs: t7ProducerMs,
        nedObsMs: producerT0Ms + 6_000,
        updatedAtMs: t7ProducerMs,
      }),
    );
    expect(
      summarizeFleetHealth(skgStore.entities.values(), currentContext())
        .badgeLabel,
    ).toBe("FLEET NOMINAL (1)");

    // --- Sequence 2: Healthy vehicle goes stale (+6s), then receives partial safety updates ---
    nowMs += 6_000;
    const t13ProducerMs = t7ProducerMs + 6_000;
    expect(
      summarizeFleetHealth(skgStore.entities.values(), currentContext()).state,
    ).toBe("stale");

    // 2a. Value change (armed -> false) WITHOUT advancing safety timestamps stays stale:
    ws2Rig.latest.serverMessage(
      buildSnapshotPut({
        revision: 3,
        safetyObsMs: t7ProducerMs,
        flagsObsMs: t7ProducerMs,
        armed: false,
        armedObsMs: t7ProducerMs,
        nedObsMs: producerT0Ms + 6_000,
        updatedAtMs: t13ProducerMs,
      }),
    );
    expect(skgStore.getCommandableVehicle(entityId)?.armed).toBe(false);
    expect(
      summarizeFleetHealth(skgStore.entities.values(), currentContext())
        .badgeLabel,
    ).toBe("FLEET STALE · LAST KNOWN (1 · 6s ago)");

    // 2b. Partial timestamp advance (5 safety fields at T+13s, measured uxs.health.flags still at T+7s) ALSO stays stale:
    ws2Rig.latest.serverMessage(
      buildSnapshotPut({
        revision: 4,
        safetyObsMs: t13ProducerMs,
        flagsObsMs: t7ProducerMs,
        armed: true,
        armedObsMs: t13ProducerMs,
        nedObsMs: t13ProducerMs,
        updatedAtMs: t13ProducerMs,
      }),
    );
    const partialSummary = summarizeFleetHealth(
      skgStore.entities.values(),
      currentContext(),
    );
    expect(partialSummary.state).toBe("stale");
    expect(partialSummary.badgeLabel).toBe(
      "FLEET STALE · LAST KNOWN (1 · 6s ago)",
    );

    // 2c. Complete new #0 HEARTBEAT at T+14s updating all 6 safety predicates (including uxs.health.flags) recovers FLEET NOMINAL (1):
    nowMs += 1_000;
    const t14ProducerMs = t7ProducerMs + 7_000;
    ws2Rig.latest.serverMessage(
      buildSnapshotPut({
        revision: 5,
        safetyObsMs: t14ProducerMs,
        flagsObsMs: t14ProducerMs,
        armed: true,
        nedObsMs: t13ProducerMs,
        updatedAtMs: t14ProducerMs,
      }),
    );
    const recoveredAfterPartial = summarizeFleetHealth(
      skgStore.entities.values(),
      currentContext(),
    );
    expect(recoveredAfterPartial.state).toBe("nominal");
    expect(recoveredAfterPartial.badgeLabel).toBe("FLEET NOMINAL (1)");

    // --- Sequence 3: Buffered delivery burst (HB at T, pos at T+1s, T+2s, T+3s delivered over 90 ms) + 1,100 ms silence ---
    const burstHbProducerMs = t14ProducerMs + 10_000;
    nowMs += 13_000;
    const burstStartMs = nowMs;
    ws2Rig.latest.serverMessage(
      buildSnapshotPut({
        revision: 6,
        safetyObsMs: burstHbProducerMs,
        nedObsMs: burstHbProducerMs,
        updatedAtMs: burstHbProducerMs,
      }),
    );
    for (const sec of [1, 2, 3]) {
      nowMs = burstStartMs + sec * 30;
      const posProducerMs = burstHbProducerMs + sec * 1_000;
      ws2Rig.latest.serverMessage(
        buildSnapshotPut({
          revision: 6 + sec,
          safetyObsMs: burstHbProducerMs,
          nedObsMs: posProducerMs,
          updatedAtMs: posProducerMs,
        }),
      );
    }
    expect(
      summarizeFleetHealth(skgStore.entities.values(), currentContext()).state,
    ).toBe("nominal");

    // After 1,100 ms of silence, the heartbeat is provably >= 4,100 ms old (> 4,000 ms threshold) -> stale!
    nowMs += 1_100;
    const afterSilenceSummary = summarizeFleetHealth(
      skgStore.entities.values(),
      currentContext(),
    );
    expect(afterSilenceSummary.state).toBe("stale");
    expect(afterSilenceSummary.badgeLabel).toBe(
      "FLEET STALE · LAST KNOWN (1 · 4s ago)",
    );

    // Indicated heartbeat age continues advancing as the browser clock ticks (+1,000 ms -> 5s ago):
    nowMs += 1_000;
    expect(
      summarizeFleetHealth(skgStore.entities.values(), currentContext())
        .badgeLabel,
    ).toBe("FLEET STALE · LAST KNOWN (1 · 5s ago)");

    // Complete new #0 HEARTBEAT restores FLEET NOMINAL (1):
    nowMs += 500;
    const postBurstHbProducerMs = burstHbProducerMs + 6_000;
    ws2Rig.latest.serverMessage(
      buildSnapshotPut({
        revision: 10,
        safetyObsMs: postBurstHbProducerMs,
        nedObsMs: postBurstHbProducerMs,
        updatedAtMs: postBurstHbProducerMs,
      }),
    );
    expect(
      summarizeFleetHealth(skgStore.entities.values(), currentContext())
        .badgeLabel,
    ).toBe("FLEET NOMINAL (1)");

    telemetryStore.disconnect();
    skgStore.disconnect();
  });

  // spec: cop-ui / Conventional keyboard traversal, WAI-ARIA tablist navigation, focus management, and character-key shortcut gating
  it("steps roving tablist indices with wrap-around on ArrowRight/ArrowLeft, Home/End bounds, and null on non-navigation keys", () => {
    const count = COP_SOLO_SECTIONS.length;
    expect(count).toBe(3);

    // ArrowRight wraps 0 -> 1 -> 2 -> 0
    expect(stepTablistIndex(0, "ArrowRight", count)).toBe(1);
    expect(stepTablistIndex(1, "ArrowRight", count)).toBe(2);
    expect(stepTablistIndex(2, "ArrowRight", count)).toBe(0);

    // ArrowLeft wraps 0 -> 2 -> 1 -> 0
    expect(stepTablistIndex(0, "ArrowLeft", count)).toBe(2);
    expect(stepTablistIndex(2, "ArrowLeft", count)).toBe(1);
    expect(stepTablistIndex(1, "ArrowLeft", count)).toBe(0);

    // Home / End jump deterministically to 0 and count - 1
    expect(stepTablistIndex(2, "Home", count)).toBe(0);
    expect(stepTablistIndex(0, "End", count)).toBe(2);

    // Out-of-range current indices clamp before stepping; non-positive count and unrelated keys return null
    expect(stepTablistIndex(-5, "ArrowRight", count)).toBe(1);
    expect(stepTablistIndex(99, "ArrowLeft", count)).toBe(1);
    expect(stepTablistIndex(0, "ArrowRight", 0)).toBeNull();
    expect(stepTablistIndex(0, "Tab", count)).toBeNull();
    expect(stepTablistIndex(0, "Enter", count)).toBeNull();
  });

  // spec: cop-ui / Compact desktop viewport layout, persistent safety header, and non-modal Fleet panel controls
  it("classifies 1024x768, 1440x900, and 200% zoom viewport tiers at exact thresholds and checks resize/toggle/select/Escape histories against a reference model (#42)", () => {
    expect(COP_DESKTOP_MIN_WIDTH_PX).toBe(900);
    expect(COP_DESKTOP_MIN_HEIGHT_PX).toBe(700);
    expect(COP_WIDE_MIN_WIDTH_PX).toBe(1200);

    // Exact boundary checks around 900x700 and 1200x700 plus 200% zoom equivalents (512x384, 720x450)
    expect(classifyCopViewportTier(1440, 900)).toBe("wide");
    expect(classifyCopViewportTier(1200, 700)).toBe("wide");
    expect(classifyCopViewportTier(1199, 700)).toBe("compact");
    expect(classifyCopViewportTier(1024, 768)).toBe("compact");
    expect(classifyCopViewportTier(900, 700)).toBe("compact");
    expect(classifyCopViewportTier(899, 700)).toBe("stacked");
    expect(classifyCopViewportTier(1200, 699)).toBe("stacked");
    expect(classifyCopViewportTier(512, 384)).toBe("stacked");
    expect(classifyCopViewportTier(720, 450)).toBe("stacked");
    expect(classifyCopViewportTier(Number.NaN, 900)).toBe("wide");
    expect(classifyCopViewportTier(1440, Number.POSITIVE_INFINITY)).toBe(
      "wide",
    );

    // Default panel states: Roster starts collapsed across all tiers so FleetFilmstrip leads without duplicate Fleet lists
    expect(resolveCopPanelLayout(1440, 900)).toEqual({
      tier: "wide",
      boundedShell: true,
      rosterOpen: false,
      inspectorOpen: true,
    });
    expect(resolveCopPanelLayout(1024, 768)).toEqual({
      tier: "compact",
      boundedShell: true,
      rosterOpen: false,
      inspectorOpen: true,
    });
    expect(resolveCopPanelLayout(512, 384)).toEqual({
      tier: "stacked",
      boundedShell: false,
      rosterOpen: false,
      inspectorOpen: true,
    });

    // Resize round-trip without manual overrides preserves collapsed default roster visibility
    expect(
      resolveCopPanelLayout(1440, 900, INITIAL_COP_PANEL_OVERRIDES).rosterOpen,
    ).toBe(false);
    expect(
      resolveCopPanelLayout(1024, 768, INITIAL_COP_PANEL_OVERRIDES).rosterOpen,
    ).toBe(false);
    expect(
      resolveCopPanelLayout(1440, 900, INITIAL_COP_PANEL_OVERRIDES).rosterOpen,
    ).toBe(false);

    // Seeded PRNG (mulberry32) order-dependent history test against an independent reference model
    let seed = 0x42c0de;
    const nextRand = (): number => {
      seed = (seed + 0x6d2b79f5) | 0;
      let t = Math.imul(seed ^ (seed >>> 15), 1 | seed);
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };

    const viewports: ReadonlyArray<readonly [number, number]> = [
      [1440, 900],
      [1200, 700],
      [1199, 700],
      [1024, 768],
      [900, 700],
      [899, 768],
      [1440, 699],
      [720, 450],
      [512, 384],
    ];

    let overrides: CopPanelOverrides = INITIAL_COP_PANEL_OVERRIDES;
    let refRoster: boolean | null = null;
    let refInspector: boolean | null = null;
    let [w, h] = viewports[0]!;

    const seenTiers = new Set<string>();
    let autoReveals = 0;
    let escapeCloses = 0;
    let escapeNoops = 0;
    let rosterToggles = 0;
    let inspectorToggles = 0;

    const refTier = (
      width: number,
      height: number,
    ): "wide" | "compact" | "stacked" => {
      if (width < 900 || height < 700) return "stacked";
      return width < 1200 ? "compact" : "wide";
    };
    const refOpen = (
      _width: number,
      _height: number,
      rOv: boolean | null,
      iOv: boolean | null,
    ): { roster: boolean; inspector: boolean } => {
      return {
        roster: rOv !== null ? rOv : false,
        inspector: iOv !== null ? iOv : true,
      };
    };

    for (let step = 0; step < 300; step += 1) {
      const actionRoll = nextRand();
      if (actionRoll < 0.28) {
        const picked = viewports[Math.floor(nextRand() * viewports.length)]!;
        w = picked[0];
        h = picked[1];
      } else if (actionRoll < 0.52) {
        const panel: CopPanelName = nextRand() < 0.5 ? "roster" : "inspector";
        const cur = refOpen(w, h, refRoster, refInspector);
        if (panel === "roster") {
          refRoster = !cur.roster;
          rosterToggles += 1;
        } else {
          refInspector = !cur.inspector;
          inspectorToggles += 1;
        }
        overrides = toggleCopPanel(w, h, overrides, panel);
      } else if (actionRoll < 0.72) {
        const selId =
          nextRand() < 0.25 ? null : "boxbotix.local.robotics.uxs.vehicle.1";
        const cur = refOpen(w, h, refRoster, refInspector);
        if (selId && !cur.inspector) {
          refInspector = true;
          autoReveals += 1;
        }
        overrides = revealCopInspectorOnSelect(w, h, overrides, selId);
      } else if (actionRoll < 0.92) {
        const focusRoll = nextRand();
        const focused: CopPanelName | null =
          focusRoll < 0.35 ? "roster" : focusRoll < 0.7 ? "inspector" : null;
        const cur = refOpen(w, h, refRoster, refInspector);
        let expectedClosed: CopPanelName | null = null;
        if (focused === "roster" && cur.roster) {
          refRoster = false;
          expectedClosed = "roster";
          escapeCloses += 1;
        } else if (focused === "inspector" && cur.inspector) {
          refInspector = false;
          expectedClosed = "inspector";
          escapeCloses += 1;
        } else {
          escapeNoops += 1;
        }
        const res = closeCopPanelOnEscape(w, h, overrides, focused);
        expect(res.closedPanel).toBe(expectedClosed);
        overrides = res.overrides;
      } else {
        overrides = INITIAL_COP_PANEL_OVERRIDES;
        refRoster = null;
        refInspector = null;
      }

      const actual = resolveCopPanelLayout(w, h, overrides);
      const expectedTier = refTier(w, h);
      const expectedOpen = refOpen(w, h, refRoster, refInspector);
      seenTiers.add(actual.tier);
      expect(actual).toEqual({
        tier: expectedTier,
        boundedShell: expectedTier !== "stacked",
        rosterOpen: expectedOpen.roster,
        inspectorOpen: expectedOpen.inspector,
      });
    }

    // Prove boundary reach and assertion activation across all tiers and transition branches
    expect([...seenTiers].sort()).toEqual(["compact", "stacked", "wide"]);
    expect(rosterToggles).toBeGreaterThan(10);
    expect(inspectorToggles).toBeGreaterThan(10);
    expect(autoReveals).toBeGreaterThan(5);
    expect(escapeCloses).toBeGreaterThan(10);
    expect(escapeNoops).toBeGreaterThan(10);
  });

  // spec: cop-ui / Gapless ENTITY_STATES SKG store, external contact separation, and GraphQL client
  // spec: cop-ui / Primary attitude HUD, 4-state ControlAuthority banner, and external contact UI isolation
  // spec: cop-ui / Fleet health readiness, per-vehicle observation freshness, and last-known fault retention
  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  it("disambiguates <host:port> on sysid and title collisions, separates P2 readiness from authority, measures distinct-key fault-independent stream readiness, and matches button-derived live-video lock reference model (#137)", () => {
    const nowMs = Date.parse("2026-12-25T12:00:00.000Z");
    const nowIso = new Date(nowMs).toISOString();

    // 1. Unique fleet (distinct sysids + distinct titles) keeps compact labels without <host:port> clutter.
    const unique1 = makeSampleVehicle({
      id: "boxbotix.bbops.robotics.uxs.vehicle.v4-127-0-0-1-p14561-s1",
      vehicleKey: "v4-127-0-0-1-p14561-s1",
      endpoint: "127.0.0.1:14561",
      sysid: 1,
      title: "Falcon",
      domain: "quadcopter",
      observedAt: nowIso,
      stateObservedAt: nowIso,
      stateIngestedAtMs: nowMs,
      stateIngestedLive: true,
    });
    const unique2 = makeSampleVehicle({
      id: "boxbotix.bbops.robotics.uxs.vehicle.v4-127-0-0-1-p14562-s2",
      vehicleKey: "v4-127-0-0-1-p14562-s2",
      endpoint: "127.0.0.1:14562",
      sysid: 2,
      title: "Vanguard",
      domain: "rover",
      observedAt: nowIso,
      stateObservedAt: nowIso,
      stateIngestedAtMs: nowMs,
      stateIngestedLive: true,
    });
    const uniqueIdx = buildVehicleCollisionIndex([unique1, unique2]);
    expect(doesVehicleCollide(unique1, uniqueIdx)).toBe(false);
    expect(formatVehicleTargetTag(unique1, uniqueIdx)).toBe("UXS #1");
    expect(formatRosterVehicleLabel(unique1, uniqueIdx)).toBe("#1 Falcon");
    expect(formatHudVehicleLabel(unique1, uniqueIdx)).toBe(
      "SYS#1 · quadcopter",
    );

    // 2. Duplicate sysid across distinct IPv4/IPv6 endpoints AND duplicate trimmed case-insensitive titles across distinct sysids both trigger <host:port>.
    const dupSysB = makeSampleVehicle({
      id: "boxbotix.bbops.robotics.uxs.vehicle.v6-fd000000000000000000000000000001-p14563-s1",
      vehicleKey: "v6-fd000000000000000000000000000001-p14563-s1",
      endpoint: "[fd00::1]:14563",
      sysid: 1,
      title: "Osprey",
      domain: "quadcopter",
      authority: "mcu-failsafe",
      observedAt: nowIso,
      stateObservedAt: nowIso,
      stateIngestedAtMs: nowMs,
      stateIngestedLive: true,
    });
    const dupTitle3 = makeSampleVehicle({
      id: "boxbotix.bbops.robotics.uxs.vehicle.v4-127-0-0-1-p14564-s3",
      vehicleKey: "v4-127-0-0-1-p14564-s3",
      endpoint: "127.0.0.1:14564",
      sysid: 3,
      title: "  vanguard  ",
      domain: "surface-boat",
      observedAt: nowIso,
      stateObservedAt: nowIso,
      stateIngestedAtMs: nowMs,
      stateIngestedLive: true,
    });
    const collIdx = buildVehicleCollisionIndex([
      unique1,
      dupSysB,
      unique2,
      dupTitle3,
    ]);
    expect(formatVehicleTargetTag(unique1, collIdx)).toBe(
      "UXS #1 · 127.0.0.1:14561",
    );
    expect(formatVehicleTargetTag(dupSysB, collIdx)).toBe(
      "UXS #1 · [fd00::1]:14563",
    );
    expect(formatVehicleTargetTag(unique2, collIdx)).toBe(
      "UXS #2 · 127.0.0.1:14562",
    );
    expect(formatVehicleTargetTag(dupTitle3, collIdx)).toBe(
      "UXS #3 · 127.0.0.1:14564",
    );
    expect(formatRosterVehicleLabel(unique1, collIdx)).toBe(
      "#1 Falcon · 127.0.0.1:14561",
    );
    expect(formatRosterVehicleLabel(unique2, collIdx)).toBe(
      "#2 Vanguard · 127.0.0.1:14562",
    );
    expect(formatHudVehicleLabel(dupSysB, collIdx)).toBe(
      "SYS#1 · [fd00::1]:14563 · quadcopter",
    );

    const strip = buildFilmstripItems(
      [unique1, dupSysB, unique2, dupTitle3],
      [],
      undefined,
      { collisionIndex: collIdx, nowMs },
    );
    expect(strip.map((i) => i.secondaryLabel)).toEqual([
      "#1 · 127.0.0.1:14561 · P2 · ARMED",
      "#1 · [fd00::1]:14563 · P4 · ARMED",
      "#2 · 127.0.0.1:14562 · P2 · ARMED",
      "#3 · 127.0.0.1:14564 · P2 · ARMED",
    ]);

    const faultSummary = summarizeFleetHealth(
      [unique1, dupSysB, unique2, dupTitle3],
      {
        skgStatus: "connected",
        skgSynced: true,
        collisionIndex: collIdx,
        nowMs,
      },
    );
    expect(faultSummary.firstFaultLabel).toBe("UXS #1 · [fd00::1]:14563 · P4");
    const faultEntries = buildFaultedOwnshipEntries([unique1, dupSysB], {
      collisionIndex: collIdx,
      nowMs,
    });
    expect(faultEntries[0]?.targetTag).toBe("UXS #1 · [fd00::1]:14563");
    expect(faultEntries[0]?.statusLabel).toBe(
      "Vehicle failsafe active · manual control unavailable",
    );
    expect(faultEntries[0]?.protocolLabel).toBe(
      "P4 McuFailsafe · mcu-failsafe",
    );

    // 3. P2 fallback readiness distinguishes disarmed, supervisory, stale, link-lost, and neutral unknown states.
    const freshView = evaluateVehicleFreshness(unique1, { nowMs });
    expect(
      deriveFallbackP2Readiness({ ...unique1, armed: false }, freshView),
    ).toEqual({ state: "locked", reason: "disarmed" });
    expect(
      deriveFallbackP2Readiness(
        { ...unique1, linkTier: "mesh-supervisory" },
        freshView,
      ),
    ).toEqual({ state: "locked", reason: "supervisory link" });
    expect(deriveFallbackP2Readiness(unique1, freshView)).toEqual({
      state: "unknown",
    });
    const staleTimeoutView = evaluateVehicleFreshness(unique1, {
      nowMs: nowMs + 6_000,
    });
    expect(deriveFallbackP2Readiness(unique1, staleTimeoutView)).toEqual({
      state: "locked",
      reason: "vehicle data stale",
    });

    // 4. Exhaustive 64-case literal truth-table check for button-derived live-video stale lock copy (zero shared predicates with production code).
    expect(formatCompactObservationAge(6_200)).toBe("6s");
    const H = ["Hold Position"] as const;
    const HD = ["Hold Position", "Disarm"] as const;
    const D = ["Disarm"] as const;
    const HTM = ["Hold Position", "Teleop Mode", "Auto Mode"] as const;
    const HTMD = [
      "Hold Position",
      "Teleop Mode",
      "Auto Mode",
      "Disarm",
    ] as const;
    const AHTM = ["Arm", "Hold Position", "Teleop Mode", "Auto Mode"] as const;
    const AHTMD = [
      "Arm",
      "Hold Position",
      "Teleop Mode",
      "Auto Mode",
      "Disarm",
    ] as const;
    const NONE = [] as const;
    // Columns: [mask, arm, holdPosition, teleopMode, autoMode, disarm, enabledLabels]
    // Bits: 1=canIssueStandardCommand, 2=canEmergencyDisarm, 4=armed, 8=isCommandPending, 16=submittingDisarm, 32=signingMotionBlocked
    const EXPECTED_64_BUTTON_MATRIX: ReadonlyArray<
      readonly [
        number,
        boolean,
        boolean,
        boolean,
        boolean,
        boolean,
        readonly string[],
      ]
    > = [
      [0, false, false, false, false, false, NONE],
      [1, true, true, true, true, false, AHTM],
      [2, false, false, false, false, true, D],
      [3, true, true, true, true, true, AHTMD],
      [4, false, false, false, false, false, NONE],
      [5, false, true, true, true, false, HTM],
      [6, false, false, false, false, true, D],
      [7, false, true, true, true, true, HTMD],
      [8, false, false, false, false, false, NONE],
      [9, false, false, false, false, false, NONE],
      [10, false, false, false, false, true, D],
      [11, false, false, false, false, true, D],
      [12, false, false, false, false, false, NONE],
      [13, false, false, false, false, false, NONE],
      [14, false, false, false, false, true, D],
      [15, false, false, false, false, true, D],
      [16, false, false, false, false, false, NONE],
      [17, true, true, true, true, false, AHTM],
      [18, false, false, false, false, false, NONE],
      [19, true, true, true, true, false, AHTM],
      [20, false, false, false, false, false, NONE],
      [21, false, true, true, true, false, HTM],
      [22, false, false, false, false, false, NONE],
      [23, false, true, true, true, false, HTMD.slice(0, 3)],
      [24, false, false, false, false, false, NONE],
      [25, false, false, false, false, false, NONE],
      [26, false, false, false, false, false, NONE],
      [27, false, false, false, false, false, NONE],
      [28, false, false, false, false, false, NONE],
      [29, false, false, false, false, false, NONE],
      [30, false, false, false, false, false, NONE],
      [31, false, false, false, false, false, NONE],
      [32, false, false, false, false, false, NONE],
      [33, false, true, false, false, false, H],
      [34, false, false, false, false, true, D],
      [35, false, true, false, false, true, HD],
      [36, false, false, false, false, false, NONE],
      [37, false, true, false, false, false, H],
      [38, false, false, false, false, true, D],
      [39, false, true, false, false, true, HD],
      [40, false, false, false, false, false, NONE],
      [41, false, false, false, false, false, NONE],
      [42, false, false, false, false, true, D],
      [43, false, false, false, false, true, D],
      [44, false, false, false, false, false, NONE],
      [45, false, false, false, false, false, NONE],
      [46, false, false, false, false, true, D],
      [47, false, false, false, false, true, D],
      [48, false, false, false, false, false, NONE],
      [49, false, true, false, false, false, H],
      [50, false, false, false, false, false, NONE],
      [51, false, true, false, false, false, H],
      [52, false, false, false, false, false, NONE],
      [53, false, true, false, false, false, H],
      [54, false, false, false, false, false, NONE],
      [55, false, true, false, false, false, H],
      [56, false, false, false, false, false, NONE],
      [57, false, false, false, false, false, NONE],
      [58, false, false, false, false, false, NONE],
      [59, false, false, false, false, false, NONE],
      [60, false, false, false, false, false, NONE],
      [61, false, false, false, false, false, NONE],
      [62, false, false, false, false, false, NONE],
      [63, false, false, false, false, false, NONE],
    ];
    expect(HARDWARE_ARM_SWITCH_REASON).toBe("Use RC hardware arm switch");
    expect(EXPECTED_64_BUTTON_MATRIX).toHaveLength(64);
    for (const [
      mask,
      expArm,
      expHold,
      expTeleop,
      expAuto,
      expDisarm,
      expectedLabels,
    ] of EXPECTED_64_BUTTON_MATRIX) {
      const actual = deriveControlButtonEnablement({
        linkTier: "sitl-local",
        canIssueStandardCommand: Boolean(mask & 1),
        canEmergencyDisarm: Boolean(mask & 2),
        authorityPreempted: false,
        armed: Boolean(mask & 4),
        isCommandPending: Boolean(mask & 8),
        submittingAction: mask & 16 ? "disarm" : null,
        signingMotionBlocked: Boolean(mask & 32),
      });
      expect(actual).toEqual({
        arm: expArm,
        holdPosition: expHold,
        teleopMode: expTeleop,
        autoMode: expAuto,
        disarm: expDisarm,
        enabledLabels: [...expectedLabels],
      });

      const preemptedActual = deriveControlButtonEnablement({
        linkTier: "sitl-local",
        canIssueStandardCommand: Boolean(mask & 1),
        canEmergencyDisarm: Boolean(mask & 2),
        authorityPreempted: true,
        armed: Boolean(mask & 4),
        isCommandPending: Boolean(mask & 8),
        submittingAction: mask & 16 ? "disarm" : null,
        signingMotionBlocked: Boolean(mask & 32),
      });
      const expectedPreemptedLabels = expectedLabels.filter((l) => l !== "Arm");
      expect(preemptedActual).toEqual({
        arm: false,
        holdPosition: expHold,
        teleopMode: expTeleop,
        autoMode: expAuto,
        disarm: expDisarm,
        enabledLabels: expectedPreemptedLabels,
      });

      for (const nonSitlTier of [
        "direct-bench",
        "mesh-high-rate",
        "mesh-supervisory",
      ] as const) {
        const nonSitlActual = deriveControlButtonEnablement({
          linkTier: nonSitlTier,
          canIssueStandardCommand: Boolean(mask & 1),
          canEmergencyDisarm: Boolean(mask & 2),
          authorityPreempted: false,
          armed: Boolean(mask & 4),
          isCommandPending: Boolean(mask & 8),
          submittingAction: mask & 16 ? "disarm" : null,
          signingMotionBlocked: Boolean(mask & 32),
        });
        const expectedNonSitlLabels = expectedLabels.filter(
          (l) => l !== "Arm" && l !== "Disarm",
        );
        expect(nonSitlActual).toEqual({
          arm: false,
          holdPosition: expHold,
          teleopMode: expTeleop,
          autoMode: expAuto,
          disarm: false,
          enabledLabels: expectedNonSitlLabels,
        });
      }

      const copy = formatLiveVideoStaleCopy(6_000, actual.enabledLabels);
      if (expectedLabels.length === 0) {
        expect(copy).toBe("Video live · vehicle data 6s old · controls locked");
      } else {
        expect(copy).toBe(
          `Video live · vehicle data 6s old · manual control locked (${expectedLabels.join(", ")} available)`,
        );
      }
    }

    // Unique-peer filmstrip and faulted entries preserve <host:port> endpoint metadata for hover tooltips.
    const uniqueFaulted = makeSampleVehicle({
      ...unique1,
      authority: "mcu-failsafe",
    });
    const uniqueStrip = buildFilmstripItems([uniqueFaulted], [], undefined, {
      nowMs,
    });
    expect(uniqueStrip[0]?.secondaryLabel).toBe("#1 · P4 · ARMED");
    expect(uniqueStrip[0]?.endpoint).toBe("127.0.0.1:14561");
    expect(uniqueStrip[0]?.tooltipLabel).toBe(
      "Falcon · #1 · P4 · ARMED (127.0.0.1:14561)",
    );
    const uniqueFaultEntries = buildFaultedOwnshipEntries([uniqueFaulted], {
      nowMs,
    });
    expect(uniqueFaultEntries[0]?.targetTag).toBe("UXS #1");
    expect(uniqueFaultEntries[0]?.endpoint).toBe("127.0.0.1:14561");

    // 5. Distinct-key stream readiness stays Live across fresh P4 faults, degrades on silence, and never infers from retained counts.
    const telemetryStore = createTelemetryStore({
      now: () => nowMs,
    });
    telemetryStore.connect("ws://127.0.0.1:8081/ws");
    // Empty startup: 0 known vehicles -> Connected · waiting for vehicles.
    expect(
      summarizeStreamReadiness({
        telemetryStatus: "connected",
        freshTelemetryVehicleCount: 0,
        knownVehicleCount: 0,
        skgStatus: "connected",
        skgSynced: true,
        skgEntityCount: 0,
      }).telemetry.stateLabel,
    ).toBe("Connected · waiting for vehicles");

    // Fresh healthy vehicle + fresh P4 faulted vehicle -> both fresh by distinct key -> Telemetry stays Live (2) while fleetHealth is fault!
    const countsWithFreshFault = measureDistinctTelemetryFreshness(
      [unique1, dupSysB],
      {
        status: "connected",
        getLinkState: () => undefined,
        kinematicsByKeyEntries: () =>
          new Map([
            [
              "v4-127-0-0-1-p14561-s1",
              { sysid: 1, receivedAtMs: nowMs } as never,
            ],
          ]).entries(),
      },
      { skgStatus: "connected", skgSynced: true, nowMs },
    );
    expect(countsWithFreshFault).toEqual({
      freshTelemetryVehicleCount: 2,
      knownVehicleCount: 2,
      oldestStaleAgeLabel: null,
    });
    const pillsFreshFault = summarizeStreamReadiness({
      telemetryStatus: "connected",
      ...countsWithFreshFault,
      skgStatus: "connected",
      skgSynced: true,
      skgEntityCount: 2,
    });
    expect(pillsFreshFault.telemetry.tone).toBe("connected");
    expect(pillsFreshFault.telemetry.stateLabel).toBe("Live (2)");
    const healthFreshFault = summarizeFleetHealth([unique1, dupSysB], {
      collisionIndex: collIdx,
      skgStatus: "connected",
      skgSynced: true,
      nowMs,
    });
    expect(healthFreshFault.state).toBe("fault");

    // Advance +6s with no new observations -> both silent -> Telemetry degrades to 6s old (0/2 live) while retaining P4 fault!
    const countsSilent = measureDistinctTelemetryFreshness(
      [unique1, dupSysB],
      {
        status: "connected",
        getLinkState: () => undefined,
        kinematicsByKeyEntries: () =>
          new Map([
            [
              "v4-127-0-0-1-p14561-s1",
              { sysid: 1, receivedAtMs: nowMs } as never,
            ],
          ]).entries(),
      },
      { skgStatus: "connected", skgSynced: true, nowMs: nowMs + 6_000 },
    );
    expect(countsSilent).toEqual({
      freshTelemetryVehicleCount: 0,
      knownVehicleCount: 2,
      oldestStaleAgeLabel: "6s",
    });
    const pillsSilent = summarizeStreamReadiness({
      telemetryStatus: "connected",
      ...countsSilent,
      skgStatus: "connected",
      skgSynced: true,
      skgEntityCount: 2,
    });
    expect(pillsSilent.telemetry.tone).toBe("degraded");
    expect(pillsSilent.telemetry.stateLabel).toBe(
      "Vehicle data 6s old (0/2 live)",
    );
    telemetryStore.disconnect();

    // 6. Bare WS1 reconnect excludes pre-disconnect retained samples inside both 4s (sitl-local) and 11s (mesh-supervisory)
    //    windows until a post-reconnect packet arrives, while preserving independently fresh WS2 fallback!
    let reconnectClockMs = nowMs;
    const ws1Rig = new MockWebSocketRig();
    const liveTelStore = createTelemetryStore({
      now: () => reconnectClockMs,
      createSocket: ws1Rig.createSocket,
    });
    liveTelStore.connect("ws://127.0.0.1:8081/ws/telemetry");
    ws1Rig.latest.serverOpen();

    const sitlP4 = makeSampleVehicle({
      ...unique1,
      authority: "mcu-failsafe",
      linkTier: "sitl-local",
      observedAt: nowIso,
      stateObservedAt: nowIso,
      stateIngestedAtMs: nowMs,
      stateIngestedLive: true,
    });
    const supP2 = makeSampleVehicle({
      ...unique2,
      linkTier: "mesh-supervisory",
      observedAt: nowIso,
      stateObservedAt: nowIso,
      stateIngestedAtMs: nowMs,
      stateIngestedLive: true,
    });
    const emitKin = (key: string, endpoint: string, sysid: number) => {
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: `bbops.telemetry.${key}`,
          payload: {
            vehicle_key: key,
            endpoint,
            sysid,
            domain: "quadcopter",
            seq: 1,
            msg_id: 32,
            quat_wxyz: [1, 0, 0, 0],
            has_attitude: true,
            body_rates: [0, 0, 0],
            ned_xyz: [1, 2, -10],
            has_local_pos: true,
            ned_vel: [0, 0, 0],
            lat_lon_alt: [37.7749, -122.4194, 20],
            has_global_pos: true,
            hdg_deg: 0,
            has_heading: true,
            timestamp: reconnectClockMs,
          },
        }),
      );
    };
    emitKin("v4-127-0-0-1-p14561-s1", "127.0.0.1:14561", 1);
    emitKin("v4-127-0-0-1-p14562-s2", "127.0.0.1:14562", 2);

    // Drop WS1 and WS2 at +50 ms, reopen ONLY WS1 at +650 ms (inside 4s window) and check at +10,500 ms (inside 15s supervisory window).
    reconnectClockMs = nowMs + 50;
    ws1Rig.latest.serverDrop(1006, "dropped");
    reconnectClockMs = nowMs + 650;
    liveTelStore.connect("ws://127.0.0.1:8081/ws/telemetry");
    ws1Rig.latest.serverOpen();
    expect(liveTelStore.status).toBe("connected");
    // Retained samples remain known in store, but neither has a post-reconnect packet while WS2 is reconnecting!
    for (const probeMs of [nowMs + 650, nowMs + 3_500, nowMs + 10_500]) {
      reconnectClockMs = probeMs;
      const bareReconnectCounts = measureDistinctTelemetryFreshness(
        [sitlP4, supP2],
        liveTelStore,
        {
          telemetryStatus: liveTelStore.status,
          telemetryLastDisconnectedAt: liveTelStore.lastDisconnectedAt,
          skgStatus: "reconnecting",
          skgSynced: false,
          nowMs: probeMs,
        },
      );
      expect(bareReconnectCounts.freshTelemetryVehicleCount).toBe(0);
      expect(bareReconnectCounts.knownVehicleCount).toBe(2);
    }

    // Independently fresh WS2 fallback remains Live (2) even before any post-reconnect WS1 packet arrives!
    reconnectClockMs = nowMs + 1_500;
    const ws2FallbackCounts = measureDistinctTelemetryFreshness(
      [sitlP4, supP2],
      liveTelStore,
      {
        telemetryStatus: liveTelStore.status,
        telemetryLastDisconnectedAt: liveTelStore.lastDisconnectedAt,
        skgStatus: "connected",
        skgSynced: true,
        nowMs: reconnectClockMs,
      },
    );
    expect(ws2FallbackCounts.freshTelemetryVehicleCount).toBe(2);
    expect(ws2FallbackCounts.knownVehicleCount).toBe(2);

    // Now return WS2 to reconnecting at +10,500 ms and deliver a fresh post-reconnect WS1 packet for vehicle #2, then #1!
    reconnectClockMs = nowMs + 10_500;
    emitKin("v4-127-0-0-1-p14562-s2", "127.0.0.1:14562", 2);
    const afterFirstPostReconnectPkt = measureDistinctTelemetryFreshness(
      [sitlP4, supP2],
      liveTelStore,
      {
        telemetryStatus: liveTelStore.status,
        telemetryLastDisconnectedAt: liveTelStore.lastDisconnectedAt,
        skgStatus: "reconnecting",
        skgSynced: false,
        nowMs: reconnectClockMs,
      },
    );
    expect(afterFirstPostReconnectPkt).toEqual({
      freshTelemetryVehicleCount: 1,
      knownVehicleCount: 2,
      oldestStaleAgeLabel: "10s",
    });

    emitKin("v4-127-0-0-1-p14561-s1", "127.0.0.1:14561", 1);
    const afterBothPostReconnectPkts = measureDistinctTelemetryFreshness(
      [sitlP4, supP2],
      liveTelStore,
      {
        telemetryStatus: liveTelStore.status,
        telemetryLastDisconnectedAt: liveTelStore.lastDisconnectedAt,
        skgStatus: "reconnecting",
        skgSynced: false,
        nowMs: reconnectClockMs,
      },
    );
    expect(afterBothPostReconnectPkts).toEqual({
      freshTelemetryVehicleCount: 2,
      knownVehicleCount: 2,
      oldestStaleAgeLabel: null,
    });
    liveTelStore.disconnect();
  });

  // spec: cop-ui / Fleet health readiness, per-vehicle observation freshness, and last-known fault retention
  // spec: cop-ui / Primary attitude HUD, 4-state ControlAuthority banner, and external contact UI isolation
  // spec: cop-ui / Renderer-agnostic ViewportAdapter, surface-vs-safety-HUD layer split, and multi-domain tactical canvas
  it("validates watermark-gated per-sample session evidence, single-pass iterable materialization, durable safety event retention across clearEvents/ring wrap/out-of-order/eviction, tier-first banner freshness, and TacticalCanvas overlaid safety tone", () => {
    const t0Ms = Date.parse("2026-11-26T10:00:00.000Z");
    const t0Iso = new Date(t0Ms).toISOString();
    let clockMs = t0Ms;
    const ws1Rig = new MockWebSocketRig();
    const ws2Rig = new MockWebSocketRig();
    const telStore = createTelemetryStore({
      now: () => clockMs,
      createSocket: ws1Rig.createSocket,
    });
    const skgStore = createSkgStore({
      now: () => clockMs,
      createSocket: ws2Rig.createSocket,
    });
    telStore.connect("ws://127.0.0.1:8081/ws/telemetry");
    skgStore.connect("ws://127.0.0.1:8082/ws/graph");
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();

    const veh1 = makeSampleVehicle({
      id: "boxbotix.local.robotics.uxs.vehicle.v4-127-0-0-1-p14561-s1",
      sysid: 1,
      vehicleKey: "v4-127-0-0-1-p14561-s1",
      endpoint: "127.0.0.1:14561",
      linkTier: "sitl-local",
      authority: "companion-teleop",
      armed: true,
      observedAt: t0Iso,
      poseObservedAt: t0Iso,
      stateObservedAt: t0Iso,
      ingestedAtMs: t0Ms,
      poseIngestedAtMs: t0Ms,
      poseIngestedLive: true,
      stateIngestedAtMs: t0Ms,
      stateIngestedLive: true,
    });
    const veh2 = makeSampleVehicle({
      id: "boxbotix.local.robotics.uxs.vehicle.v4-127-0-0-1-p14562-s2",
      sysid: 2,
      title: "Quad-2",
      vehicleKey: "v4-127-0-0-1-p14562-s2",
      endpoint: "127.0.0.1:14562",
      linkTier: "mesh-supervisory",
      authority: "companion-teleop",
      armed: true,
      observedAt: t0Iso,
      poseObservedAt: t0Iso,
      stateObservedAt: t0Iso,
      ingestedAtMs: t0Ms,
      poseIngestedAtMs: t0Ms,
      poseIngestedLive: true,
      stateIngestedAtMs: t0Ms,
      stateIngestedLive: true,
    });

    const emitKinematics = (
      key: string,
      endpoint: string,
      sysid: number,
      ts: number,
    ) => {
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: `bbops.telemetry.${key}`,
          payload: {
            vehicle_key: key,
            endpoint,
            sysid,
            domain: "quadcopter",
            seq: 1,
            msg_id: 32,
            quat_wxyz: [1, 0, 0, 0],
            has_attitude: true,
            body_rates: [0, 0, 0],
            ned_xyz: [4, 2, -10],
            has_local_pos: true,
            ned_vel: [1, 0, 0],
            lat_lon_alt: [30.2673, -97.7431, 160],
            has_global_pos: true,
            hdg_deg: 45,
            has_heading: true,
            timestamp: ts,
          },
        }),
      );
    };
    const emitStatusText = (
      key: string,
      endpoint: string,
      sysid: number,
      entityId: string,
      ts: number,
    ) => {
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: `bbops.telemetry.events.${key}`,
          payload: {
            vehicle_key: key,
            endpoint,
            sysid,
            entity_id: entityId,
            domain: "quadcopter",
            seq: 2,
            msg_id: 253,
            kind: "statustext",
            reasons: ["statustext"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "teleop-velocity",
            link_tier: sysid === 2 ? "mesh-supervisory" : "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            status_text: {
              severity: 6,
              text: "heartbeat info",
              id: 0,
              chunk_seq: 0,
            },
            timestamp: ts,
          },
        }),
      );
    };

    emitKinematics("v4-127-0-0-1-p14561-s1", "127.0.0.1:14561", 1, t0Ms);
    emitKinematics("v4-127-0-0-1-p14562-s2", "127.0.0.1:14562", 2, t0Ms);

    // 1. Single-pass iterable (Map.prototype.values()) without collisionIndex matches array materialization (2/2, never 0/0).
    const singlePassMap = new Map([
      [veh1.id, veh1],
      [veh2.id, veh2],
    ]);
    const countsFromIterator = measureDistinctTelemetryFreshness(
      singlePassMap.values(),
      telStore,
      { nowMs: t0Ms, skgStatus: "connected", skgSynced: true },
    );
    const countsFromArray = measureDistinctTelemetryFreshness(
      [veh1, veh2],
      telStore,
      { nowMs: t0Ms, skgStatus: "connected", skgSynced: true },
    );
    expect(countsFromIterator).toEqual({
      freshTelemetryVehicleCount: 2,
      knownVehicleCount: 2,
      oldestStaleAgeLabel: null,
    });
    expect(countsFromIterator).toEqual(countsFromArray);

    // 2. Disconnect WS1 at +50 ms and reconnect bare at +650 ms.
    clockMs = t0Ms + 50;
    ws1Rig.latest.serverDrop(1006, "ws1-drop");
    clockMs = t0Ms + 650;
    telStore.connect("ws://127.0.0.1:8081/ws/telemetry");
    ws1Rig.latest.serverOpen();

    // 2A. Delayed back-dated STATUSTEXT (timestamp: t0 - 5000 < lastPacketTimestamp: t0) arrives at +670 ms on both vehicles:
    //     watermark does NOT advance, so neither link freshness nor pose freshness revives in either 4s (+3.5s) or 11s (+11s) windows when WS2 is offline!
    clockMs = t0Ms + 670;
    emitStatusText(
      "v4-127-0-0-1-p14561-s1",
      "127.0.0.1:14561",
      1,
      veh1.id,
      t0Ms - 5_000,
    );
    emitStatusText(
      "v4-127-0-0-1-p14562-s2",
      "127.0.0.1:14562",
      2,
      veh2.id,
      t0Ms - 5_000,
    );
    expect(
      telStore.hasCurrentSessionLinkReceipt?.("v4-127-0-0-1-p14561-s1"),
    ).toBe(false);
    expect(
      telStore.hasCurrentSessionKinematics?.("v4-127-0-0-1-p14561-s1"),
    ).toBe(false);
    expect(
      telStore.hasCurrentSessionLinkReceipt?.("v4-127-0-0-1-p14562-s2"),
    ).toBe(false);
    for (const probeMs of [t0Ms + 700, t0Ms + 3_500, t0Ms + 11_000]) {
      const offlineCounts = measureDistinctTelemetryFreshness(
        [veh1, veh2],
        telStore,
        {
          telemetryStatus: telStore.status,
          skgStatus: "reconnecting",
          skgSynced: false,
          nowMs: probeMs,
        },
      );
      expect(offlineCounts.freshTelemetryVehicleCount).toBe(0);
      expect(offlineCounts.knownVehicleCount).toBe(2);
      const offlinePose1 = resolveLiveVehiclePose(veh1, {
        fast: telStore.getKinematics("v4-127-0-0-1-p14561-s1"),
        telemetryLink: telStore.getLinkState("v4-127-0-0-1-p14561-s1"),
        telemetryStatus: telStore.status,
        telemetryKinematicsSessionFresh: telStore.hasCurrentSessionKinematics?.(
          "v4-127-0-0-1-p14561-s1",
        ),
        skgStatus: "reconnecting",
        nowMs: probeMs,
      });
      const offlinePose2 = resolveLiveVehiclePose(veh2, {
        fast: telStore.getKinematics("v4-127-0-0-1-p14562-s2"),
        telemetryLink: telStore.getLinkState("v4-127-0-0-1-p14562-s2"),
        telemetryStatus: telStore.status,
        telemetryKinematicsSessionFresh: telStore.hasCurrentSessionKinematics?.(
          "v4-127-0-0-1-p14562-s2",
        ),
        skgStatus: "reconnecting",
        nowMs: probeMs,
      });
      expect(offlinePose1.stale).toBe(true);
      expect(offlinePose2.stale).toBe(true);
    }

    // With fresh WS2 fallback at +3,500 ms (both fresh) and +11,000 ms (supervisory veh2 fresh, sitl veh1 stale past 5s):
    const ws2FallbackAt3500 = measureDistinctTelemetryFreshness(
      [veh1, veh2],
      telStore,
      {
        telemetryStatus: telStore.status,
        skgStatus: "connected",
        skgSynced: true,
        nowMs: t0Ms + 3_500,
      },
    );
    expect(ws2FallbackAt3500.freshTelemetryVehicleCount).toBe(2);
    const ws2FallbackAt11000 = measureDistinctTelemetryFreshness(
      [veh1, veh2],
      telStore,
      {
        telemetryStatus: telStore.status,
        skgStatus: "connected",
        skgSynced: true,
        nowMs: t0Ms + 11_000,
      },
    );
    expect(ws2FallbackAt11000.freshTelemetryVehicleCount).toBe(1);

    // 2B. Mounted VehicleHud animation loop (renderTick + $effect) across +670 ms (back-dated STATUSTEXT),
    //     +800 ms (current watermark-valid STATUSTEXT), and +900 ms (post-reconnect kinematics):
    //     canvas "STALE TELEMETRY" warning and DOM data-stale hold at +670 ms and +800 ms and clear only at +900 ms!
    const drawnHudTexts: string[] = [];
    const hudMockCtx = {
      canvas: null,
      save: vi.fn(),
      restore: vi.fn(),
      scale: vi.fn(),
      setTransform: vi.fn(),
      translate: vi.fn(),
      rotate: vi.fn(),
      clearRect: vi.fn(),
      fillRect: vi.fn(),
      strokeRect: vi.fn(),
      beginPath: vi.fn(),
      closePath: vi.fn(),
      clip: vi.fn(),
      rect: vi.fn(),
      moveTo: vi.fn(),
      lineTo: vi.fn(),
      arc: vi.fn(),
      fill: vi.fn(),
      stroke: vi.fn(),
      setLineDash: vi.fn(),
      fillText: vi.fn((text: string) => {
        drawnHudTexts.push(String(text));
      }),
      fillStyle: "",
      strokeStyle: "",
      lineWidth: 1,
      globalAlpha: 1,
      font: "",
      textAlign: "left",
    } as unknown as CanvasRenderingContext2D;
    const hudRafQueue: FrameRequestCallback[] = [];
    const hudGetCtxSpy = vi
      .spyOn(HTMLCanvasElement.prototype, "getContext")
      .mockImplementation(((id: string) =>
        id === "2d"
          ? hudMockCtx
          : null) as typeof HTMLCanvasElement.prototype.getContext);
    const hudRafSpy = vi
      .spyOn(window, "requestAnimationFrame")
      .mockImplementation((cb: FrameRequestCallback) => {
        hudRafQueue.push(cb);
        return hudRafQueue.length;
      });
    const hudCafSpy = vi
      .spyOn(window, "cancelAnimationFrame")
      .mockImplementation(() => undefined);
    const hudMountHost = document.createElement("div");
    document.body.appendChild(hudMountHost);
    clockMs = t0Ms + 670;
    const mountedHud = mount(VehicleHud, {
      target: hudMountHost,
      props: {
        telemetryStore: telStore,
        vehicle: veh2,
        skgStatus: "reconnecting",
        now: () => clockMs,
      },
    });
    const runOneHudRafStep = () => {
      drawnHudTexts.length = 0;
      const nextCb = hudRafQueue.shift();
      expect(nextCb).toBeDefined();
      nextCb!(clockMs);
      flushSync();
    };
    try {
      flushSync();
      // +670 ms (after back-dated STATUSTEXT): both DOM and canvas report stale!
      runOneHudRafStep();
      expect(
        hudMountHost
          .querySelector('[data-testid="vehicle-hud"]')
          ?.getAttribute("data-stale"),
      ).toBe("true");
      expect(drawnHudTexts).toContain("STALE TELEMETRY");

      // +800 ms: current watermark-valid STATUSTEXT marks link receipt live for Telemetry count,
      // while pose remains stale on BOTH DOM and VehicleHud renderTick canvas!
      clockMs = t0Ms + 800;
      emitStatusText(
        "v4-127-0-0-1-p14562-s2",
        "127.0.0.1:14562",
        2,
        veh2.id,
        clockMs,
      );
      expect(
        telStore.hasCurrentSessionLinkReceipt?.("v4-127-0-0-1-p14562-s2"),
      ).toBe(true);
      expect(
        telStore.hasCurrentSessionKinematics?.("v4-127-0-0-1-p14562-s2"),
      ).toBe(false);
      for (const probeMs of [t0Ms + 3_500, t0Ms + 11_000]) {
        const countsAfterCurrentStatusText = measureDistinctTelemetryFreshness(
          [veh1, veh2],
          telStore,
          {
            telemetryStatus: telStore.status,
            skgStatus: "reconnecting",
            skgSynced: false,
            nowMs: probeMs,
          },
        );
        expect(countsAfterCurrentStatusText.freshTelemetryVehicleCount).toBe(1);
      }
      runOneHudRafStep();
      expect(
        hudMountHost
          .querySelector('[data-testid="vehicle-hud"]')
          ?.getAttribute("data-stale"),
      ).toBe("true");
      expect(drawnHudTexts).toContain("STALE TELEMETRY");
      const poseBeforePostReconnectKin = resolveLiveVehiclePose(veh2, {
        fast: telStore.getKinematics("v4-127-0-0-1-p14562-s2"),
        telemetryLink: telStore.getLinkState("v4-127-0-0-1-p14562-s2"),
        telemetryStatus: telStore.status,
        telemetryKinematicsSessionFresh: telStore.hasCurrentSessionKinematics?.(
          "v4-127-0-0-1-p14562-s2",
        ),
        skgStatus: "reconnecting",
        nowMs: t0Ms + 900,
      });
      expect(poseBeforePostReconnectKin.stale).toBe(true);

      // +900 ms: post-reconnect kinematics on veh2 clears both DOM data-stale and canvas "STALE TELEMETRY"!
      clockMs = t0Ms + 900;
      emitKinematics("v4-127-0-0-1-p14562-s2", "127.0.0.1:14562", 2, clockMs);
      expect(
        telStore.hasCurrentSessionKinematics?.("v4-127-0-0-1-p14562-s2"),
      ).toBe(true);
      runOneHudRafStep();
      expect(
        hudMountHost
          .querySelector('[data-testid="vehicle-hud"]')
          ?.getAttribute("data-stale"),
      ).toBe("false");
      expect(drawnHudTexts).not.toContain("STALE TELEMETRY");
    } finally {
      unmount(mountedHud);
      hudMountHost.remove();
      hudGetCtxSpy.mockRestore();
      hudRafSpy.mockRestore();
      hudCafSpy.mockRestore();
    }
    const poseAfterPostReconnectKin = resolveLiveVehiclePose(veh2, {
      fast: telStore.getKinematics("v4-127-0-0-1-p14562-s2"),
      telemetryLink: telStore.getLinkState("v4-127-0-0-1-p14562-s2"),
      telemetryStatus: telStore.status,
      telemetryKinematicsSessionFresh: telStore.hasCurrentSessionKinematics?.(
        "v4-127-0-0-1-p14562-s2",
      ),
      skgStatus: "reconnecting",
      nowMs: t0Ms + 950,
    });
    expect(poseAfterPostReconnectKin.source).toBe("ws1");
    expect(poseAfterPostReconnectKin.stale).toBe(false);

    // 3. selectBannerPresentation computes freshness AFTER overlaying effective linkTier (both directions at +6,000 ms):
    const ws2SupervisoryAt0 = makeSampleVehicle({
      ...veh1,
      linkTier: "mesh-supervisory",
    });
    const ws1SitlEdgeAt1000 = {
      vehicle_key: "v4-127-0-0-1-p14561-s1",
      endpoint: "127.0.0.1:14561",
      sysid: 1,
      entity_id: veh1.id,
      domain: "quadcopter" as const,
      seq: 10,
      msg_id: 0,
      kind: "heartbeat_edge" as const,
      reasons: ["tier_changed"],
      armed: true,
      authority: "companion-teleop" as const,
      companion_mode: "teleop-velocity" as const,
      link_tier: "sitl-local" as const,
      flags: {
        clock_sync_locked: true,
        teleop_deadman_clamped: false,
        crsf_link_healthy: true,
        companion_trunk_healthy: true,
      },
      failsafes: 0,
      timestamp: t0Ms + 1_000,
    };
    const bannerSitlOverlay = selectBannerPresentation(ws2SupervisoryAt0, {
      telemetryStatus: "connected",
      telemetryEvents: [ws1SitlEdgeAt1000],
      skgStatus: "connected",
      skgSynced: true,
      nowMs: t0Ms + 6_000,
    });
    expect(bannerSitlOverlay?.kind).toBe("uxs-vehicle");
    if (bannerSitlOverlay?.kind === "uxs-vehicle") {
      expect(bannerSitlOverlay.linkBadge.tier).toBe("sitl-local");
      expect(bannerSitlOverlay.freshness?.thresholdMs).toBe(
        VEHICLE_FRESH_DEFAULT_MS,
      );
      expect(bannerSitlOverlay.freshness?.fresh).toBe(false);
    }

    const ws2SitlAt0 = makeSampleVehicle({
      ...veh1,
      linkTier: "sitl-local",
    });
    const ws1SupEdgeAt1000 = {
      ...ws1SitlEdgeAt1000,
      link_tier: "mesh-supervisory" as const,
    };
    const bannerSupOverlay = selectBannerPresentation(ws2SitlAt0, {
      telemetryStatus: "connected",
      telemetryEvents: [ws1SupEdgeAt1000],
      skgStatus: "connected",
      skgSynced: true,
      nowMs: t0Ms + 6_000,
    });
    expect(bannerSupOverlay?.kind).toBe("uxs-vehicle");
    if (bannerSupOverlay?.kind === "uxs-vehicle") {
      expect(bannerSupOverlay.linkBadge.tier).toBe("mesh-supervisory");
      expect(bannerSupOverlay.freshness?.thresholdMs).toBe(
        VEHICLE_FRESH_SUPERVISORY_MS,
      );
      expect(bannerSupOverlay.freshness?.fresh).toBe(true);
    }

    // 4. Durable safety observation survives clearEvents(), 105-event ring wrap, and delayed older P2 edge,
    //    colors TacticalCanvas glyphs from overlaid safety state, and retires on key eviction and reset()!
    const p4Ts = t0Ms + 2_000;
    ws1Rig.latest.serverMessage(
      JSON.stringify({
        type: "data",
        subject: "bbops.telemetry.events.v4-127-0-0-1-p14561-s1",
        payload: {
          ...ws1SitlEdgeAt1000,
          authority: "mcu-failsafe",
          failsafes: 1,
          timestamp: p4Ts,
        },
      }),
    );
    // Clear diagnostic log, wrap 100-event ring with 105 statustext events on veh2, and inject a delayed P2 edge 10 ms older than P4:
    telStore.clearEvents();
    expect(telStore.events).toHaveLength(0);
    for (let i = 0; i < 105; i += 1) {
      emitStatusText(
        "v4-127-0-0-1-p14562-s2",
        "127.0.0.1:14562",
        2,
        veh2.id,
        p4Ts + i,
      );
    }
    ws1Rig.latest.serverMessage(
      JSON.stringify({
        type: "data",
        subject: "bbops.telemetry.events.v4-127-0-0-1-p14561-s1",
        payload: {
          ...ws1SitlEdgeAt1000,
          authority: "companion-teleop",
          failsafes: 0,
          timestamp: p4Ts - 10,
        },
      }),
    );
    expect(
      telStore.getLatestSafetyEvent?.("v4-127-0-0-1-p14561-s1")?.authority,
    ).toBe("mcu-failsafe");
    expect(
      summarizeFleetHealth([veh1, veh2], {
        telemetryStatus: telStore.status,
        telemetryEvents: telStore.safetyEventsSnapshot?.(),
        skgStatus: "reconnecting",
        skgSynced: false,
        nowMs: t0Ms + 8_000,
      }).badgeLabel,
    ).toContain("! 1 FLEET FAULT (UXS #1 · P4)");

    // Mount TacticalCanvas with WS2 still reporting nominal P2 on veh1 -> canvas draws veh1 using error stroke color from overlaid P4 safety state!
    const mkCanvasTriple = (predicate: string, object: unknown): SkgTriple => ({
      subject: veh1.id,
      predicate,
      object,
      source: "mavlink-ingest",
      timestamp: t0Iso,
      confidence: 1,
    });
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: veh1.id,
        revision: 1,
        payload: {
          id: veh1.id,
          updated_at: t0Iso,
          triples: [
            mkCanvasTriple("uxs.domain.kind", "quadcopter"),
            mkCanvasTriple("uxs.authority.state", "companion-teleop"),
            mkCanvasTriple("uxs.mode.companion", "teleop-velocity"),
            mkCanvasTriple("uxs.link.tier", "sitl-local"),
            mkCanvasTriple("uxs.health.armed", true),
            mkCanvasTriple("uxs.health.flags", {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            }),
            mkCanvasTriple("uxs.health.failsafes", 0),
            mkCanvasTriple("uxs.health.crcerrors", 0),
            mkCanvasTriple("uxs.health.loopdtus", 1000),
            mkCanvasTriple("uxs.health.maxloopdtus", 1200),
            mkCanvasTriple("uxs.health.rttus", 400),
            mkCanvasTriple("uxs.attitude.quaternion", [1, 0, 0, 0]),
            mkCanvasTriple("uxs.attitude.rates", [0, 0, 0]),
            mkCanvasTriple("uxs.kinematics.ned", [0, 0, -10]),
            mkCanvasTriple("uxs.kinematics.vx", 0),
            mkCanvasTriple("uxs.kinematics.vy", 0),
            mkCanvasTriple("uxs.kinematics.vz", 0),
            mkCanvasTriple("uxs.kinematics.headingdeg", 0),
            mkCanvasTriple("geo.location.latitude", 30.2672),
            mkCanvasTriple("geo.location.longitude", -97.7431),
            mkCanvasTriple("geo.location.altitude", 160),
          ],
        },
      }),
    );
    ws2Rig.latest.serverMessage(
      JSON.stringify({ type: "synced", bucket: "ENTITY_STATES", revision: 1 }),
    );
    const usedStrokes = new Set<string>();
    const mockCtx = {
      canvas: null,
      save: vi.fn(),
      restore: vi.fn(),
      scale: vi.fn(),
      setTransform: vi.fn(),
      translate: vi.fn(),
      rotate: vi.fn(),
      clearRect: vi.fn(),
      fillRect: vi.fn(),
      strokeRect: vi.fn(),
      beginPath: vi.fn(),
      closePath: vi.fn(),
      clip: vi.fn(),
      rect: vi.fn(),
      moveTo: vi.fn(),
      lineTo: vi.fn(),
      arc: vi.fn(),
      fill: vi.fn(),
      stroke: vi.fn(function (this: { strokeStyle: string }) {
        usedStrokes.add(String(this.strokeStyle));
      }),
      setLineDash: vi.fn(),
      fillText: vi.fn(),
      fillStyle: "",
      strokeStyle: "",
      lineWidth: 1,
      globalAlpha: 1,
      font: "",
      textAlign: "left",
    } as unknown as CanvasRenderingContext2D;
    const rafCallbacks: FrameRequestCallback[] = [];
    const getCtxSpy = vi
      .spyOn(HTMLCanvasElement.prototype, "getContext")
      .mockImplementation(((id: string) =>
        id === "2d"
          ? mockCtx
          : null) as typeof HTMLCanvasElement.prototype.getContext);
    const rafSpy = vi
      .spyOn(window, "requestAnimationFrame")
      .mockImplementation((cb: FrameRequestCallback) => {
        rafCallbacks.push(cb);
        return rafCallbacks.length;
      });
    const cafSpy = vi
      .spyOn(window, "cancelAnimationFrame")
      .mockImplementation(() => undefined);
    const canvasHost = document.createElement("div");
    document.body.appendChild(canvasHost);
    const viewportStore = createViewportStore({ skgStore });
    const adapter = new NedGridAdapter({ widthPx: 800, heightPx: 600 });
    const canvasApp = mount(TacticalCanvas, {
      target: canvasHost,
      props: {
        telemetryStore: telStore,
        skgStore,
        viewportStore,
        adapter,
        now: () => t0Ms + 2_100,
      },
    });
    try {
      flushSync();
      for (const cb of rafCallbacks.splice(0, rafCallbacks.length)) {
        cb(t0Ms + 2_100);
      }
      flushSync();
      const expectedErrorStroke = resolveVehicleSafetyTone({
        ...veh1,
        authority: "mcu-failsafe",
        sysStatus: { ...veh1.sysStatus, failsafes: 1 },
      }).strokeHex;
      expect(usedStrokes.has(expectedErrorStroke)).toBe(true);
    } finally {
      unmount(canvasApp);
      canvasHost.remove();
      getCtxSpy.mockRestore();
      rafSpy.mockRestore();
      cafSpy.mockRestore();
    }

    // Newer recovery event (p4Ts + 500) updates retained safety event, and reset()/eviction retires it!
    ws1Rig.latest.serverMessage(
      JSON.stringify({
        type: "data",
        subject: "bbops.telemetry.events.v4-127-0-0-1-p14561-s1",
        payload: {
          ...ws1SitlEdgeAt1000,
          authority: "companion-teleop",
          failsafes: 0,
          timestamp: p4Ts + 500,
        },
      }),
    );
    expect(
      telStore.getLatestSafetyEvent?.("v4-127-0-0-1-p14561-s1")?.authority,
    ).toBe("companion-teleop");

    const boundedStore = createTelemetryStore({
      maxVehicles: 1,
      now: () => clockMs,
    });
    boundedStore.ingestRawFrame(
      JSON.stringify({
        type: "data",
        subject: "bbops.telemetry.events.v4-127-0-0-1-p14561-s1",
        payload: {
          ...ws1SitlEdgeAt1000,
          authority: "mcu-failsafe",
          failsafes: 1,
          timestamp: p4Ts,
        },
      }),
    );
    expect(
      boundedStore.getLatestSafetyEvent?.("v4-127-0-0-1-p14561-s1")?.authority,
    ).toBe("mcu-failsafe");
    boundedStore.ingestRawFrame(
      JSON.stringify({
        type: "data",
        subject: "bbops.telemetry.events.v4-127-0-0-1-p14562-s2",
        payload: {
          ...ws1SitlEdgeAt1000,
          vehicle_key: "v4-127-0-0-1-p14562-s2",
          endpoint: "127.0.0.1:14562",
          sysid: 2,
          entity_id: veh2.id,
          timestamp: p4Ts + 100,
        },
      }),
    );
    expect(
      boundedStore.getLatestSafetyEvent?.("v4-127-0-0-1-p14561-s1"),
    ).toBeUndefined();
    boundedStore.reset();
    expect(boundedStore.safetyEventsSnapshot?.()).toEqual([]);

    // Bare non-endpoint WS1 key "1" alongside single endpoint SKG vehicle veh1 does NOT fabricate a sysid collision!
    expect(
      buildVehicleCollisionIndex([veh1], () => [
        "v4-127-0-0-1-p14561-s1",
        "1",
      ]).collidingSysIds.has(1),
    ).toBe(false);

    telStore.disconnect();
    skgStore.disconnect();
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  it("classifies Disarm guard mode strictly by LinkTier, domain, and fresh grounded local-position evidence (#138)", () => {
    expect(HOLD_CONFIRM_DURATION_MS).toBe(600);
    expect(QUADCOPTER_GROUNDED_MAX_ALT_M).toBe(0.5);
    expect(QUADCOPTER_GROUNDED_MAX_SPEED_MPS).toBe(0.2);

    const t0 = Date.parse("2026-12-25T18:00:00.000Z");
    const mkPose = (
      overrides: Partial<ResolvedVehiclePose> = {},
    ): ResolvedVehiclePose => ({
      source: "ws1",
      stale: false,
      hasAttitude: true,
      hasHeading: true,
      hasLocalPos: true,
      hasVerifiedFrameReference: true,
      quat: [1, 0, 0, 0],
      ned: [0, 0, -0.5],
      vel: [0.12, 0.16, 0],
      headingDeg: 0,
      headingRad: 0,
      lla: [37.7749, -122.4194, 10],
      localPosObservedAtMs: t0,
      globalPosObservedAtMs: t0,
      ...overrides,
    });

    const INSTANT = { mode: "instant", label: "Disarm" } as const;
    const HOLD = {
      mode: "hold",
      label: "Hold to Disarm (Cuts Motors)",
    } as const;

    // 1. All non-sitl-local link tiers return instant "Disarm" across airborne, fast-moving, stale, and missing pose!
    for (const nonSitlTier of [
      "direct-bench",
      "mesh-high-rate",
      "mesh-supervisory",
    ] as const) {
      expect(
        resolveDisarmGuardState(
          "quadcopter",
          nonSitlTier,
          mkPose({ ned: [0, 0, -30], vel: [5, 4, -2], stale: true }),
          { poseObservationRefMs: t0, nowMs: t0 },
        ),
      ).toEqual(INSTANT);
      expect(
        resolveDisarmGuardState("quadcopter", nonSitlTier, null, {
          nowMs: t0,
        }),
      ).toEqual(INSTANT);
    }

    // 2. Rover and SurfaceBoat are always instant across all tiers and pose states.
    for (const domain of ["rover", "surface-boat"] as const) {
      for (const tier of [
        "sitl-local",
        "direct-bench",
        "mesh-high-rate",
        "mesh-supervisory",
      ] as const) {
        expect(resolveDisarmGuardState(domain, tier, null)).toEqual(INSTANT);
        expect(
          resolveDisarmGuardState(
            domain,
            tier,
            mkPose({ ned: [0, 0, -15], vel: [3, 0, 0], stale: true }),
          ),
        ).toEqual(INSTANT);
      }
    }

    // 3. Quadcopter on sitl-local: exact grounded boundaries (alt <= 0.5 m and 3D speed <= 0.2 m/s).
    for (const tier of ["sitl-local"] as const) {
      expect(
        resolveDisarmGuardState("quadcopter", tier, mkPose(), {
          poseObservationRefMs: t0,
          nowMs: t0,
        }),
      ).toEqual(INSTANT);
      expect(
        resolveDisarmGuardState(
          "quadcopter",
          tier,
          mkPose({ ned: [0, 0, 0.2], vel: [0, 0, 0] }),
          { poseObservationRefMs: t0, nowMs: t0 },
        ),
      ).toEqual(INSTANT);
      expect(
        resolveDisarmGuardState(
          "quadcopter",
          tier,
          mkPose({ ned: [0, 0, -0.501], vel: [0, 0, 0] }),
          { poseObservationRefMs: t0, nowMs: t0 },
        ),
      ).toEqual(HOLD);
      expect(
        resolveDisarmGuardState(
          "quadcopter",
          tier,
          mkPose({ ned: [0, 0, -0.2], vel: [0, 0, -0.21] }),
          { poseObservationRefMs: t0, nowMs: t0 },
        ),
      ).toEqual(HOLD);
      expect(
        resolveDisarmGuardState(
          "quadcopter",
          tier,
          mkPose({ ned: [0, 0, 0], vel: [0.21, 0, 0] }),
          { poseObservationRefMs: t0, nowMs: t0 },
        ),
      ).toEqual(HOLD);
      expect(resolveDisarmGuardState("quadcopter", tier, null)).toEqual(HOLD);
      expect(
        resolveDisarmGuardState("quadcopter", tier, mkPose({ stale: true }), {
          poseObservationRefMs: t0,
          nowMs: t0,
        }),
      ).toEqual(HOLD);
      expect(
        resolveDisarmGuardState(
          "quadcopter",
          tier,
          mkPose({ hasLocalPos: false }),
          { poseObservationRefMs: t0, nowMs: t0 },
        ),
      ).toEqual(HOLD);
      expect(
        resolveDisarmGuardState(
          "quadcopter",
          tier,
          mkPose({ localPosObservedAtMs: null }),
          { poseObservationRefMs: t0, nowMs: t0 },
        ),
      ).toEqual(HOLD);
      expect(
        resolveDisarmGuardState(
          "quadcopter",
          tier,
          mkPose({ source: "ws1", localPosObservedAtMs: t0 }),
          { poseObservationRefMs: t0 + 1_000, nowMs: t0 + 1_000 },
        ),
      ).toEqual(INSTANT);
      expect(
        resolveDisarmGuardState(
          "quadcopter",
          tier,
          mkPose({ source: "ws1", localPosObservedAtMs: t0 }),
          { poseObservationRefMs: t0 + 1_001, nowMs: t0 + 1_001 },
        ),
      ).toEqual(HOLD);
      expect(
        resolveDisarmGuardState(
          "quadcopter",
          tier,
          mkPose({ source: "skg", localPosObservedAtMs: t0 }),
          {
            poseObservationRefMs: t0 + 2_500,
            skgIngestedLive: true,
            nowMs: t0 + 2_500,
          },
        ),
      ).toEqual(INSTANT);
      expect(
        resolveDisarmGuardState(
          "quadcopter",
          tier,
          mkPose({ source: "skg", localPosObservedAtMs: t0 }),
          {
            poseObservationRefMs: t0 + 2_501,
            skgIngestedLive: true,
            nowMs: t0 + 2_501,
          },
        ),
      ).toEqual(HOLD);

      // Combined producer lag + elapsed receipt age on live SKG (2000 ms lag + 500 ms elapsed = 2500 ms -> INSTANT; +501 ms = 2501 ms -> HOLD),
      // including skewed hardware clocks (+1h / -1h producer offset relative to browser nowMs).
      for (const clockSkewMs of [0, 3_600_000, -3_600_000]) {
        const prodT0 = t0 + clockSkewMs;
        const receiptAt2s = t0 + 2_000;
        expect(
          resolveDisarmGuardState(
            "quadcopter",
            tier,
            mkPose({ source: "skg", localPosObservedAtMs: prodT0 }),
            {
              poseObservationRefMs: prodT0 + 2_000,
              poseReceiptMs: receiptAt2s,
              skgIngestedLive: true,
              nowMs: receiptAt2s + 500,
            },
          ),
        ).toEqual(INSTANT);
        expect(
          resolveDisarmGuardState(
            "quadcopter",
            tier,
            mkPose({ source: "skg", localPosObservedAtMs: prodT0 }),
            {
              poseObservationRefMs: prodT0 + 2_000,
              poseReceiptMs: receiptAt2s,
              skgIngestedLive: true,
              nowMs: receiptAt2s + 501,
            },
          ),
        ).toEqual(HOLD);

        // Analogous WS1 combined producer lag (700 ms) + elapsed receipt (300 ms = 1000 ms vs 301 ms = 1001 ms) under skewed producer clocks.
        const ws1ReceiptAt700 = t0 + 700;
        expect(
          resolveDisarmGuardState(
            "quadcopter",
            tier,
            mkPose({ source: "ws1", localPosObservedAtMs: prodT0 }),
            {
              poseObservationRefMs: prodT0 + 700,
              poseReceiptMs: ws1ReceiptAt700,
              nowMs: ws1ReceiptAt700 + 300,
            },
          ),
        ).toEqual(INSTANT);
        expect(
          resolveDisarmGuardState(
            "quadcopter",
            tier,
            mkPose({ source: "ws1", localPosObservedAtMs: prodT0 }),
            {
              poseObservationRefMs: prodT0 + 700,
              poseReceiptMs: ws1ReceiptAt700,
              nowMs: ws1ReceiptAt700 + 301,
            },
          ),
        ).toEqual(HOLD);
      }

      // Direct localPosReceiptMs age boundary on live SKG (2500 vs 2501 ms) and live WS1 (1000 vs 1001 ms).
      expect(
        resolveDisarmGuardState(
          "quadcopter",
          tier,
          mkPose({ source: "skg", localPosObservedAtMs: t0 }),
          {
            poseObservationRefMs: t0,
            poseReceiptMs: t0 + 2_400,
            localPosReceiptMs: t0,
            skgIngestedLive: true,
            nowMs: t0 + 2_500,
          },
        ),
      ).toEqual(INSTANT);
      expect(
        resolveDisarmGuardState(
          "quadcopter",
          tier,
          mkPose({ source: "skg", localPosObservedAtMs: t0 }),
          {
            poseObservationRefMs: t0,
            poseReceiptMs: t0 + 2_400,
            localPosReceiptMs: t0,
            skgIngestedLive: true,
            nowMs: t0 + 2_501,
          },
        ),
      ).toEqual(HOLD);
    }
  });

  // spec: cop-ui / Screen-space contact reticle, range/bearing callouts, and scale-aware LOD/density declutter overlay
  it("renders explicit ownship-relative TacticalCanvas separation callouts, omits self 0m 000° and empty backing, keeps tethered self telemetry at reduced detail, disambiguates colliding endpoints, and leaves camera/unanchored fallbacks unprefixed", () => {
    const t0Iso = "2026-12-28T14:00:00.000Z";
    const t0Ms = Date.parse(t0Iso);
    const ws1Rig = new MockWebSocketRig();
    const ws2Rig = new MockWebSocketRig();
    const telStore = createTelemetryStore({
      now: () => t0Ms,
      createSocket: ws1Rig.createSocket,
    });
    const skgStore = createSkgStore({
      now: () => t0Ms,
      createSocket: ws2Rig.createSocket,
    });
    telStore.connect("ws://127.0.0.1:8081/ws/telemetry");
    skgStore.connect("ws://127.0.0.1:8082/ws/graph");
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();

    const veh1Id = "boxbotix.bbops.robotics.uxs.vehicle.v4-127-0-0-1-p14561-s1";
    const veh2Id = "boxbotix.bbops.robotics.uxs.vehicle.v4-127-0-0-1-p14562-s2";
    const veh1CollideId =
      "boxbotix.bbops.robotics.uxs.vehicle.v4-127-0-0-1-p14563-s1";
    const contactId = "boxbotix.bbops.situational.cop.contact.harbor-buoy";

    const buildVehiclePut = (opts: {
      id: string;
      revision: number;
      domain: "quadcopter" | "rover";
      ned: readonly [number, number, number];
      vel: readonly [number, number, number];
      lla?: readonly [number, number, number];
    }): string => {
      const mk = (predicate: string, object: unknown): SkgTriple => ({
        subject: opts.id,
        predicate,
        object,
        source: "mavlink_0xb1",
        timestamp: t0Iso,
        confidence: 1,
        context: "measured",
      });
      const triples: SkgTriple[] = [
        mk("uxs.domain.kind", opts.domain),
        mk("uxs.authority.state", "companion-autonomous"),
        mk("uxs.mode.companion", "autonomous-velocity"),
        mk("uxs.link.tier", "sitl-local"),
        mk("uxs.health.armed", true),
        mk("uxs.health.flags", {
          clock_sync_locked: true,
          teleop_deadman_clamped: false,
          crsf_link_healthy: true,
          companion_trunk_healthy: true,
        }),
        mk("uxs.health.failsafes", 0),
        mk("uxs.health.crcerrors", 0),
        mk("uxs.health.loopdtus", 1000),
        mk("uxs.health.maxloopdtus", 1200),
        mk("uxs.health.rttus", 400),
        mk("uxs.attitude.quaternion", [1, 0, 0, 0]),
        mk("uxs.attitude.rates", [0, 0, 0]),
        mk("uxs.kinematics.ned", [...opts.ned]),
        mk("uxs.kinematics.vx", opts.vel[0]),
        mk("uxs.kinematics.vy", opts.vel[1]),
        mk("uxs.kinematics.vz", opts.vel[2]),
        mk("uxs.kinematics.headingdeg", 0),
      ];
      if (opts.lla) {
        triples.push(
          mk("geo.location.latitude", opts.lla[0]),
          mk("geo.location.longitude", opts.lla[1]),
          mk("geo.location.altitude", opts.lla[2]),
        );
      } else {
        for (const pred of [
          "geo.location.latitude",
          "geo.location.longitude",
          "geo.location.altitude",
        ]) {
          triples.push({
            subject: opts.id,
            predicate: pred,
            object: 0,
            source: "mavlink_0xb1",
            timestamp: t0Iso,
            confidence: 0,
          });
        }
      }
      return JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: opts.id,
        revision: opts.revision,
        payload: { id: opts.id, updated_at: t0Iso, triples },
      });
    };

    // Start WITHOUT global LLA so cam.originLla === null (unanchored external contact case!).
    ws2Rig.latest.serverMessage(
      buildVehiclePut({
        id: veh1Id,
        revision: 1,
        domain: "quadcopter",
        ned: [0, 0, -30],
        vel: [0, 0, 0],
      }),
    );
    ws2Rig.latest.serverMessage(
      buildVehiclePut({
        id: veh2Id,
        revision: 2,
        domain: "rover",
        ned: [30, 40, 0], // Exact 3-4-5 triangle: range 50m, bearing atan2(40,30)=53.13° -> 053° (reverse 233°).
        vel: [2.4, 0, 0],
      }),
    );
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: contactId,
        revision: 3,
        payload: {
          id: contactId,
          updated_at: t0Iso,
          triples: [
            {
              subject: contactId,
              predicate: "dc.terms.title",
              object: "HARBOR-BUOY",
              source: "cop-feeds",
              timestamp: t0Iso,
              confidence: 1,
            },
            {
              subject: contactId,
              predicate: "cop.contact.type",
              object: "maritime-ais",
              source: "cop-feeds",
              timestamp: t0Iso,
              confidence: 1,
            },
            {
              subject: contactId,
              predicate: "geo.location.latitude",
              object: 37.7755,
              source: "cop-feeds",
              timestamp: t0Iso,
              confidence: 1,
            },
            {
              subject: contactId,
              predicate: "geo.location.longitude",
              object: -122.4188,
              source: "cop-feeds",
              timestamp: t0Iso,
              confidence: 1,
            },
          ],
        },
      }),
    );
    ws2Rig.latest.serverMessage(
      JSON.stringify({ type: "synced", bucket: "ENTITY_STATES", revision: 3 }),
    );

    const drawnTexts: { text: string; x: number; y: number }[] = [];
    const filledRects: { x: number; y: number; w: number; h: number }[] = [];
    const overlayCtx = {
      canvas: null,
      save: vi.fn(),
      restore: vi.fn(),
      scale: vi.fn(),
      setTransform: vi.fn(),
      translate: vi.fn(),
      rotate: vi.fn(),
      clearRect: vi.fn(),
      fillRect: vi.fn((x: number, y: number, w: number, h: number) => {
        filledRects.push({ x, y, w, h });
      }),
      strokeRect: vi.fn(),
      beginPath: vi.fn(),
      closePath: vi.fn(),
      clip: vi.fn(),
      rect: vi.fn(),
      moveTo: vi.fn(),
      lineTo: vi.fn(),
      arc: vi.fn(),
      fill: vi.fn(),
      stroke: vi.fn(),
      setLineDash: vi.fn(),
      fillText: vi.fn((text: string, x: number, y: number) => {
        drawnTexts.push({ text, x, y });
      }),
      measureText: (t: string) => ({ width: t.length * 7.2 }),
      fillStyle: "",
      strokeStyle: "",
      lineWidth: 1,
      globalAlpha: 1,
      font: "",
      textAlign: "left",
    } as unknown as CanvasRenderingContext2D;
    const noopCtx = {
      ...overlayCtx,
      fillRect: vi.fn(),
      fillText: vi.fn(),
    } as unknown as CanvasRenderingContext2D;

    const rafCallbacks: FrameRequestCallback[] = [];
    const getCtxSpy = vi
      .spyOn(HTMLCanvasElement.prototype, "getContext")
      .mockImplementation(function (this: HTMLCanvasElement, id: string) {
        if (id !== "2d") {
          return null;
        }
        return this.classList.contains("safety-hud-canvas")
          ? overlayCtx
          : noopCtx;
      } as typeof HTMLCanvasElement.prototype.getContext);
    const rafSpy = vi
      .spyOn(window, "requestAnimationFrame")
      .mockImplementation((cb: FrameRequestCallback) => {
        rafCallbacks.push(cb);
        return rafCallbacks.length;
      });
    const cafSpy = vi
      .spyOn(window, "cancelAnimationFrame")
      .mockImplementation(() => undefined);

    const canvasHost = document.createElement("div");
    document.body.appendChild(canvasHost);
    const viewportStore = createViewportStore({ skgStore });
    // Force unanchored contact projection visible alongside vehicles for unanchored test leg.
    const adapter = new NedGridAdapter({
      widthPx: 800,
      heightPx: 600,
      centerNed: [0, 0],
      zoomPxPerM: 2,
    });
    const origProject = adapter.project.bind(adapter);
    vi.spyOn(adapter, "project").mockImplementation((pt) => {
      if (pt.lla && adapter.getCamera().originLla === null) {
        return { x: 560, y: 140, visible: true, rangeM: 92 };
      }
      return origProject(pt);
    });

    const renderFrame = (): void => {
      flushSync();
      drawnTexts.length = 0;
      filledRects.length = 0;
      for (const cb of rafCallbacks.splice(0, rafCallbacks.length)) {
        cb(t0Ms + 50);
      }
      flushSync();
    };

    const canvasApp = mount(TacticalCanvas, {
      target: canvasHost,
      props: {
        telemetryStore: telStore,
        skgStore,
        viewportStore,
        adapter,
        now: () => t0Ms + 50,
      },
    });
    try {
      // 1. No vehicle selected/tethered -> camera-center fallback remains unprefixed (zero "from #").
      renderFrame();
      expect(drawnTexts.some((t) => t.text.startsWith("from #"))).toBe(false);
      expect(drawnTexts.some((t) => t.text === "92m 000°")).toBe(true);

      // 2. Select stopped Vehicle #1 while originLla is still null:
      //    - #1 omits "0m 000°" and draws strictly 2 HUD backing boxes (callsign + "0.0m/s · 30.0m"), zero empty backing!
      //    - #2 renders "from #1 · 50m 053°".
      //    - Unanchored HARBOR-BUOY (originLla === null) stays unprefixed "92m 000°", NEVER claiming "from #1"!
      viewportStore.selectEntity(veh1Id);
      renderFrame();
      expect(drawnTexts.map((t) => t.text)).not.toContain("0m 000°");
      expect(drawnTexts.some((t) => t.text.startsWith("from #1 · 0m"))).toBe(
        false,
      );
      expect(drawnTexts.map((t) => t.text)).toContain("0.0m/s · 30.0m");
      expect(drawnTexts.map((t) => t.text)).toContain("from #1 · 50m 053°");
      expect(drawnTexts.map((t) => t.text)).toContain("92m 000°");
      expect(drawnTexts.some((t) => t.text.startsWith("from #1 · 92m"))).toBe(
        false,
      );
      const veh1Callsign = drawnTexts.find((t) => t.text === "#1 quadcopter")!;
      const veh1Backings = filledRects.filter(
        (r) => Math.abs(r.x - (veh1Callsign.x - 3)) < 1,
      );
      expect(veh1Backings).toHaveLength(2);

      // 3. Anchor originLla and select moving Vehicle #2 while Vehicle #1 stays stationary (0.0m/s):
      //    - #2 omits "0m 000°"; stopped #1 keeps "0.0m/s · 30.0m" and renders "from #2 · 50m 233°";
      //    - anchored HARBOR-BUOY now renders "from #2 · <range> <brg>°".
      ws2Rig.latest.serverMessage(
        buildVehiclePut({
          id: veh1Id,
          revision: 4,
          domain: "quadcopter",
          ned: [0, 0, -30],
          vel: [0, 0, 0],
          lla: [37.7749, -122.4194, 40],
        }),
      );
      viewportStore.selectEntity(veh2Id);
      renderFrame();
      expect(drawnTexts.map((t) => t.text)).not.toContain("0m 000°");
      expect(drawnTexts.map((t) => t.text)).toContain("0.0m/s · 30.0m");
      expect(drawnTexts.map((t) => t.text)).toContain("from #2 · 50m 233°");
      expect(
        drawnTexts.filter((t) => t.text.startsWith("from #2 · ")).length,
      ).toBe(2);

      // 4. Tether stopped Vehicle #1 while moving Vehicle #2 remains selected at reduced detail (100% tactical declutter):
      //    - Tethered unselected #1 STILL renders "#1 quadcopter" + "0.0m/s · 30.0m" with 2 backings (no empty 3rd backing, no "0m 000°")!
      //    - Selected #2 renders "from #1 · 50m 053°"; ordinary non-protected HARBOR-BUOY callout is suppressed at 100% density.
      viewportStore.tetherEntity(veh1Id);
      viewportStore.setDeclutter("tactical");
      renderFrame();
      expect(viewportStore.selectedEntityId).toBe(veh2Id);
      expect(viewportStore.tetheredEntityId).toBe(veh1Id);
      expect(drawnTexts.map((t) => t.text)).toContain("#1 quadcopter");
      expect(drawnTexts.map((t) => t.text)).toContain("0.0m/s · 30.0m");
      expect(drawnTexts.map((t) => t.text)).toContain("from #1 · 50m 053°");
      expect(drawnTexts.map((t) => t.text)).not.toContain("HARBOR-BUOY");
      expect(drawnTexts.map((t) => t.text)).not.toContain("0m 000°");
      const tetheredCallsign = drawnTexts.find(
        (t) => t.text === "#1 quadcopter",
      )!;
      const tetheredBackings = filledRects.filter(
        (r) => Math.abs(r.x - (tetheredCallsign.x - 3)) < 1,
      );
      expect(tetheredBackings).toHaveLength(2);

      // 5. Colliding sysid=1 peer disambiguates reference prefix with endpoint ("from #1 (127.0.0.1:14561) · ...").
      viewportStore.setDeclutter("none");
      ws2Rig.latest.serverMessage(
        buildVehiclePut({
          id: veh1CollideId,
          revision: 5,
          domain: "quadcopter",
          ned: [-60, 0, -30],
          vel: [0, 0, 0],
          lla: [37.7744, -122.4194, 40],
        }),
      );
      renderFrame();
      expect(drawnTexts.map((t) => t.text)).toContain(
        "from #1 (127.0.0.1:14561) · 50m 053°",
      );
      expect(drawnTexts.map((t) => t.text)).toContain(
        "from #1 (127.0.0.1:14561) · 60m 180°",
      );
    } finally {
      unmount(canvasApp);
      canvasHost.remove();
      getCtxSpy.mockRestore();
      rafSpy.mockRestore();
      cafSpy.mockRestore();
      telStore.disconnect();
      skgStore.disconnect();
    }
  });
});
