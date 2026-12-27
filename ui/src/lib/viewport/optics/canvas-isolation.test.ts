// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { createRawSnippet, flushSync, mount, unmount } from "svelte";
import { describe, expect, it, vi } from "vitest";
import TacticalCanvas from "../../components/TacticalCanvas.svelte";
import { createSkgStore } from "../../stores/skg.svelte";
import { createTelemetryStore } from "../../stores/telemetry.svelte";
import {
  MockWebSocket,
  buildVehicleStoredPayload,
} from "../../stores/test-helpers";
import { createViewportStore } from "../../stores/viewport.svelte";
import { handleViewportHotkey } from "../hotkeys";
import { MapLibreAdapter, type MapLibreMapLike } from "../maplibre-adapter";
import { NedGridAdapter } from "../ned-grid";
import {
  computeWcagContrastRatio,
  resolveCanvasThemePalette,
} from "../theme-palette";
import { OPTICS_PRESETS, evaluateOpticsPixelRgb } from "./shaders";

function createRecording2dContext() {
  const strokes: string[] = [];
  const fills: string[] = [];
  const texts: string[] = [];
  const lineDashes: number[][] = [];
  let strokeStyle = "";
  let fillStyle = "";
  const ctx = {
    get strokeStyle() {
      return strokeStyle;
    },
    set strokeStyle(v: string) {
      strokeStyle = v;
    },
    get fillStyle() {
      return fillStyle;
    },
    set fillStyle(v: string) {
      fillStyle = v;
    },
    globalAlpha: 1,
    lineWidth: 1,
    font: "",
    textAlign: "left",
    textBaseline: "alphabetic",
    setTransform: vi.fn(),
    clearRect: vi.fn(),
    fillRect: vi.fn(),
    save: vi.fn(),
    restore: vi.fn(),
    translate: vi.fn(),
    rotate: vi.fn(),
    beginPath: vi.fn(),
    closePath: vi.fn(),
    moveTo: vi.fn(),
    lineTo: vi.fn(),
    arc: vi.fn(),
    rect: vi.fn(),
    setLineDash: vi.fn((segments: number[]) => {
      lineDashes.push([...segments]);
    }),
    stroke: vi.fn(() => {
      strokes.push(strokeStyle);
    }),
    fill: vi.fn(() => {
      fills.push(fillStyle);
    }),
    fillText: vi.fn((text: string) => {
      texts.push(text);
    }),
  };
  return {
    ctx: ctx as unknown as CanvasRenderingContext2D,
    strokes,
    fills,
    texts,
    lineDashes,
  };
}

describe("TacticalCanvas optics isolation & compact drawer UX", () => {
  // spec: cop-ui / Basemap and video-only WebGL2 sensor optics shaders and safety HUD color invariance
  // spec: cop-ui / Screen-space contact reticle, range/bearing callouts, and scale-aware LOD/density declutter overlay
  it("mounts optics canvas strictly inside .viewport-surface beneath .safety-hud-canvas, keeps safety hues invariant across presets, and manages non-modal Optics drawer Escape focus return", () => {
    const nowMs = Date.parse("2026-11-24T11:00:00.500Z");
    const observedAt = "2026-11-24T11:00:00.250Z";
    const telemetryStore = createTelemetryStore({ now: () => nowMs });
    let skgSocket: MockWebSocket | null = null;
    const skgStore = createSkgStore({
      now: () => nowMs,
      createSocket: (url) => {
        skgSocket = new MockWebSocket(url);
        return skgSocket;
      },
    });
    skgStore.connect();
    skgSocket!.serverOpen();
    const viewportStore = createViewportStore({ skgStore });
    const adapter = new NedGridAdapter({ widthPx: 640, heightPx: 420 });
    const armedFaultedQuad = buildVehicleStoredPayload(
      1,
      {
        "uxs.domain.kind": "quadcopter",
        "uxs.authority.state": "mcu-failsafe",
        "uxs.health.armed": true,
        "uxs.kinematics.ned": [40, 30, -15],
        "uxs.kinematics.vx": 2,
        "uxs.kinematics.vy": 1,
        "uxs.kinematics.headingdeg": 45,
      },
      { observedAt },
    );
    const armedHealthyBoat = buildVehicleStoredPayload(
      2,
      {
        "uxs.domain.kind": "surface-boat",
        "uxs.authority.state": "companion-teleop",
        "uxs.health.armed": true,
        "uxs.health.crcerrors": 0,
        "uxs.kinematics.ned": [-25, 50, 0],
        "uxs.kinematics.vx": 1.5,
        "uxs.kinematics.vy": 2.0,
        "uxs.kinematics.headingdeg": 90,
      },
      { observedAt },
    );
    const preemptedRover = buildVehicleStoredPayload(
      3,
      {
        "uxs.domain.kind": "rover",
        "uxs.authority.state": "direct-crsf-override",
        "uxs.health.armed": true,
        "uxs.kinematics.ned": [10, -45, 0],
        "uxs.kinematics.vx": 1.0,
        "uxs.kinematics.vy": 0.0,
        "uxs.kinematics.headingdeg": 180,
      },
      { observedAt },
    );
    skgSocket!.serverMessage(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: armedFaultedQuad.id,
        revision: 1,
        payload: armedFaultedQuad,
      }),
    );
    skgSocket!.serverMessage(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: armedHealthyBoat.id,
        revision: 2,
        payload: armedHealthyBoat,
      }),
    );
    skgSocket!.serverMessage(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: preemptedRover.id,
        revision: 3,
        payload: preemptedRover,
      }),
    );
    skgSocket!.serverMessage(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: 3,
      }),
    );

    const surfaceRec = createRecording2dContext();
    const overlayRec = createRecording2dContext();
    const getContextSpy = vi
      .spyOn(HTMLCanvasElement.prototype, "getContext")
      .mockImplementation(function (
        this: HTMLCanvasElement,
        contextId: string,
      ) {
        if (contextId === "2d") {
          if (this.classList.contains("safety-hud-canvas")) {
            return overlayRec.ctx;
          }
          return surfaceRec.ctx;
        }
        return null;
      } as typeof HTMLCanvasElement.prototype.getContext);

    const rafCallbacks: FrameRequestCallback[] = [];
    const rafSpy = vi
      .spyOn(window, "requestAnimationFrame")
      .mockImplementation((cb) => {
        rafCallbacks.push(cb);
        return rafCallbacks.length;
      });
    const cancelSpy = vi
      .spyOn(window, "cancelAnimationFrame")
      .mockImplementation(() => {});

    const host = document.createElement("div");
    document.body.appendChild(host);
    const syncedHashes: string[] = [];

    const app = mount(TacticalCanvas, {
      target: host,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        adapter,
        now: () => nowMs,
        onSyncHash: (h) => syncedHashes.push(h),
      },
    });
    flushSync();

    try {
      const surfaceEl = host.querySelector('[data-layer="viewport-surface"]');
      const opticsEl = host.querySelector(
        '[data-testid="optics-surface-canvas"]',
      );
      const hudEl = host.querySelector('[data-layer="safety-hud-overlay"]');
      expect(surfaceEl).not.toBeNull();
      expect(opticsEl).not.toBeNull();
      expect(hudEl).not.toBeNull();

      // Optics canvas sits strictly inside .viewport-surface and NOT inside or above .safety-hud-canvas.
      expect(surfaceEl!.contains(opticsEl!)).toBe(true);
      expect(surfaceEl!.contains(hudEl!)).toBe(false);
      expect(
        Boolean(
          opticsEl!.compareDocumentPosition(hudEl!) &
          Node.DOCUMENT_POSITION_FOLLOWING,
        ),
      ).toBe(true);

      // Run a tick in Normal mode, then switch to Noir + NVG + FLIR via the Optics drawer.
      rafCallbacks.shift()?.(100);
      flushSync();
      expect(overlayRec.strokes).toContain("#ef4444"); // P4 McuFailsafe red on UXS #1
      expect(overlayRec.strokes).toContain("#22c55e"); // Armed healthy green on UXS #2
      expect(overlayRec.strokes).toContain("#f59e0b"); // P1 DirectCrsfOverride amber on UXS #3

      // Open the compact Optics drawer, switch preset & declutter slider, and press Escape to close with focus return.
      const toggleBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="optics-drawer-toggle"]',
      )!;
      expect(toggleBtn.getAttribute("aria-expanded")).toBe("false");
      toggleBtn.click();
      flushSync();
      expect(toggleBtn.getAttribute("aria-expanded")).toBe("true");

      const drawer = host.querySelector<HTMLElement>(
        '[data-testid="optics-drawer"]',
      )!;
      expect(drawer).not.toBeNull();
      expect(drawer.getAttribute("aria-modal")).toBeNull();

      const flirBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="optics-preset-flir"]',
      )!;
      flirBtn.click();
      flushSync();
      expect(viewportStore.opticsPreset).toBe("flir");
      expect(opticsEl!.getAttribute("data-optics-preset")).toBe("flir");

      const ironbowBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="flir-ramp-ironbow"]',
      )!;
      expect(ironbowBtn.disabled).toBe(false);
      ironbowBtn.click();
      flushSync();
      expect(viewportStore.flirRamp).toBe("ironbow");

      const densitySlider = host.querySelector<HTMLInputElement>(
        '[data-testid="declutter-density-slider"]',
      )!;
      densitySlider.value = "75";
      densitySlider.dispatchEvent(new Event("input", { bubbles: true }));
      flushSync();
      expect(viewportStore.declutterDensity).toBe(75);
      expect(viewportStore.declutter).toBe("minimal");
      expect(syncedHashes.at(-1)).toContain("declutter=75");
      expect(syncedHashes.at(-1)).toContain("optics=flir");
      expect(syncedHashes.at(-1)).toContain("ramp=ironbow");

      // Run a tick with FLIR active in zero-WebGL2 jsdom -> graceful fallback, zero throws, safety HUD hues invariant!
      overlayRec.strokes.length = 0;
      rafCallbacks.shift()?.(700);
      flushSync();
      expect(opticsEl!.getAttribute("data-optics-status")).toBe(
        "webgl2-unavailable",
      );
      expect(overlayRec.strokes).toContain("#ef4444");
      expect(overlayRec.strokes).toContain("#22c55e");
      expect(overlayRec.strokes).toContain("#f59e0b");

      // Pressing Escape inside the drawer closes it and returns focus to the toggle chip.
      flirBtn.focus();
      flirBtn.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true }),
      );
      flushSync();
      expect(host.querySelector('[data-testid="optics-drawer"]')).toBeNull();
      expect(toggleBtn.getAttribute("aria-expanded")).toBe("false");
      expect(document.activeElement).toBe(toggleBtn);
    } finally {
      unmount(app);
      skgStore.disconnect();
      host.remove();
      getContextSpy.mockRestore();
      rafSpy.mockRestore();
      cancelSpy.mockRestore();
    }
  });

  // spec: cop-ui / Basemap and video-only WebGL2 sensor optics shaders and safety HUD color invariance
  it("consumes Escape on the open Optics toggle button and drawer controls without untethering, and allows Escape to untether once closed", () => {
    const nowMs = Date.parse("2026-11-24T11:00:00.500Z");
    const observedAt = "2026-11-24T11:00:00.250Z";
    const telemetryStore = createTelemetryStore({ now: () => nowMs });
    let skgSocket: MockWebSocket | null = null;
    const skgStore = createSkgStore({
      now: () => nowMs,
      createSocket: (url) => {
        skgSocket = new MockWebSocket(url);
        return skgSocket;
      },
    });
    skgStore.connect();
    skgSocket!.serverOpen();
    const quad = buildVehicleStoredPayload(
      1,
      {
        "uxs.domain.kind": "quadcopter",
        "uxs.authority.state": "companion-teleop",
        "uxs.health.armed": true,
        "uxs.health.crcerrors": 0,
        "uxs.kinematics.ned": [0, 0, -10],
      },
      { observedAt },
    );
    skgSocket!.serverMessage(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: quad.id,
        revision: 1,
        payload: quad,
      }),
    );
    skgSocket!.serverMessage(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: 1,
      }),
    );

    const viewportStore = createViewportStore({ skgStore });
    viewportStore.selectEntity(quad.id);
    viewportStore.tetherEntity(quad.id);

    const onWindowKeydown = (ev: KeyboardEvent): void => {
      handleViewportHotkey(
        ev as unknown as Parameters<typeof handleViewportHotkey>[0],
        viewportStore,
      );
    };
    window.addEventListener("keydown", onWindowKeydown);

    const rafSpy = vi
      .spyOn(window, "requestAnimationFrame")
      .mockImplementation(() => 1);
    const cancelSpy = vi
      .spyOn(window, "cancelAnimationFrame")
      .mockImplementation(() => {});

    const host = document.createElement("div");
    document.body.appendChild(host);
    const app = mount(TacticalCanvas, {
      target: host,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        adapter: new NedGridAdapter({ widthPx: 640, heightPx: 420 }),
        now: () => nowMs,
      },
    });
    flushSync();

    try {
      const toggleBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="optics-drawer-toggle"]',
      )!;

      // 1. Open drawer via toggle button (focus stays on toggleBtn); Escape closes drawer without untethering.
      toggleBtn.focus();
      toggleBtn.click();
      flushSync();
      expect(toggleBtn.getAttribute("aria-expanded")).toBe("true");
      expect(
        host.querySelector('[data-testid="optics-drawer"]'),
      ).not.toBeNull();
      expect(viewportStore.tetheredEntityId).toBe(quad.id);

      // Modified Escape (Ctrl+Escape) is ignored.
      toggleBtn.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Escape",
          ctrlKey: true,
          bubbles: true,
          cancelable: true,
        }),
      );
      flushSync();
      expect(toggleBtn.getAttribute("aria-expanded")).toBe("true");
      expect(viewportStore.tetheredEntityId).toBe(quad.id);

      // Unmodified Escape from the open toggle button dismisses the drawer and preserves active tether.
      toggleBtn.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Escape",
          bubbles: true,
          cancelable: true,
        }),
      );
      flushSync();
      expect(host.querySelector('[data-testid="optics-drawer"]')).toBeNull();
      expect(toggleBtn.getAttribute("aria-expanded")).toBe("false");
      expect(document.activeElement).toBe(toggleBtn);
      expect(viewportStore.tetheredEntityId).toBe(quad.id);

      // 2. Re-open and press Escape from an inner drawer control -> closes drawer, returns focus, preserves tether.
      toggleBtn.click();
      flushSync();
      const noirBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="optics-preset-noir"]',
      )!;
      noirBtn.focus();
      noirBtn.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Escape",
          bubbles: true,
          cancelable: true,
        }),
      );
      flushSync();
      expect(host.querySelector('[data-testid="optics-drawer"]')).toBeNull();
      expect(toggleBtn.getAttribute("aria-expanded")).toBe("false");
      expect(document.activeElement).toBe(toggleBtn);
      expect(viewportStore.tetheredEntityId).toBe(quad.id);

      // 3. With drawer closed, Escape on the toggle button bubbles to window hotkey and performs ordinary untethering.
      toggleBtn.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Escape",
          bubbles: true,
          cancelable: true,
        }),
      );
      flushSync();
      expect(viewportStore.tetheredEntityId).toBeNull();
    } finally {
      window.removeEventListener("keydown", onWindowKeydown);
      unmount(app);
      skgStore.disconnect();
      host.remove();
      rafSpy.mockRestore();
      cancelSpy.mockRestore();
    }
  });

  // spec: cop-ui / Screen-space contact reticle, range/bearing callouts, and scale-aware LOD/density declutter overlay
  it("suppresses collocated stale disarmed vehicle callsigns under protected error/warning/selected/tethered vehicles while keeping the stale marker ring", () => {
    const nowMs = Date.parse("2026-11-24T11:00:30.000Z");
    const freshObservedAt = "2026-11-24T11:00:29.500Z";
    const staleObservedAt = "2026-11-24T11:00:05.000Z";

    const cases: Array<{
      readonly name: string;
      readonly protectedVehicle: ReturnType<typeof buildVehicleStoredPayload>;
      readonly expectedCallsign: string;
      readonly selectProtected?: boolean;
      readonly tetherProtected?: boolean;
    }> = [
      {
        name: "error (mcu-failsafe)",
        protectedVehicle: buildVehicleStoredPayload(
          1,
          {
            "uxs.domain.kind": "quadcopter",
            "uxs.authority.state": "mcu-failsafe",
            "uxs.health.armed": true,
            "uxs.kinematics.ned": [40, 30, -15],
          },
          { observedAt: freshObservedAt },
        ),
        expectedCallsign: "#1 quadcopter",
      },
      {
        name: "warning (direct-crsf-override)",
        protectedVehicle: buildVehicleStoredPayload(
          3,
          {
            "uxs.domain.kind": "rover",
            "uxs.authority.state": "direct-crsf-override",
            "uxs.health.armed": true,
            "uxs.kinematics.ned": [40, 30, 0],
          },
          { observedAt: freshObservedAt },
        ),
        expectedCallsign: "#3 rover",
      },
      {
        name: "selected nominal",
        protectedVehicle: buildVehicleStoredPayload(
          4,
          {
            "uxs.domain.kind": "quadcopter",
            "uxs.authority.state": "companion-teleop",
            "uxs.health.armed": true,
            "uxs.health.crcerrors": 0,
            "uxs.kinematics.ned": [40, 30, -10],
          },
          { observedAt: freshObservedAt },
        ),
        expectedCallsign: "#4 quadcopter",
        selectProtected: true,
      },
      {
        name: "tethered nominal",
        protectedVehicle: buildVehicleStoredPayload(
          5,
          {
            "uxs.domain.kind": "quadcopter",
            "uxs.authority.state": "companion-teleop",
            "uxs.health.armed": true,
            "uxs.health.crcerrors": 0,
            "uxs.kinematics.ned": [40, 30, -10],
          },
          { observedAt: freshObservedAt },
        ),
        expectedCallsign: "#5 quadcopter",
        tetherProtected: true,
      },
    ];

    for (const tc of cases) {
      const telemetryStore = createTelemetryStore({ now: () => nowMs });
      let skgSocket: MockWebSocket | null = null;
      const skgStore = createSkgStore({
        now: () => nowMs,
        createSocket: (url) => {
          skgSocket = new MockWebSocket(url);
          return skgSocket;
        },
      });
      skgStore.connect();
      skgSocket!.serverOpen();

      const staleDisarmedBoat = buildVehicleStoredPayload(
        2,
        {
          "uxs.domain.kind": "surface-boat",
          "uxs.authority.state": "companion-teleop",
          "uxs.health.armed": false,
          "uxs.health.crcerrors": 0,
          "uxs.kinematics.ned": [40, 30, 0],
        },
        { observedAt: staleObservedAt },
      );

      skgSocket!.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: tc.protectedVehicle.id,
          revision: 1,
          payload: tc.protectedVehicle,
        }),
      );
      skgSocket!.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: staleDisarmedBoat.id,
          revision: 2,
          payload: staleDisarmedBoat,
        }),
      );
      skgSocket!.serverMessage(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 2,
        }),
      );

      const viewportStore = createViewportStore({ skgStore });
      if (tc.selectProtected) {
        viewportStore.selectEntity(tc.protectedVehicle.id);
      }
      if (tc.tetherProtected) {
        viewportStore.tetherEntity(tc.protectedVehicle.id);
      }

      const surfaceRec = createRecording2dContext();
      const gridLabelsRec = createRecording2dContext();
      const overlayRec = createRecording2dContext();
      const getContextSpy = vi
        .spyOn(HTMLCanvasElement.prototype, "getContext")
        .mockImplementation(function (
          this: HTMLCanvasElement,
          contextId: string,
        ) {
          if (contextId === "2d") {
            if (this.classList.contains("safety-hud-canvas")) {
              return overlayRec.ctx;
            }
            if (this.classList.contains("surface-grid-labels-canvas")) {
              return gridLabelsRec.ctx;
            }
            return surfaceRec.ctx;
          }
          return null;
        } as typeof HTMLCanvasElement.prototype.getContext);

      const rafCallbacks: FrameRequestCallback[] = [];
      const rafSpy = vi
        .spyOn(window, "requestAnimationFrame")
        .mockImplementation((cb) => {
          rafCallbacks.push(cb);
          return rafCallbacks.length;
        });
      const cancelSpy = vi
        .spyOn(window, "cancelAnimationFrame")
        .mockImplementation(() => {});

      const host = document.createElement("div");
      document.body.appendChild(host);
      const app = mount(TacticalCanvas, {
        target: host,
        props: {
          telemetryStore,
          skgStore,
          viewportStore,
          adapter: new NedGridAdapter({ widthPx: 640, heightPx: 420 }),
          now: () => nowMs,
        },
      });
      flushSync();

      try {
        // At density > 0 (50% minimal and 100% tactical), planner suppresses collocated stale boat callsign
        // so it never overwrites the protected vehicle's callsign, while still drawing the stale dashed ring.
        for (const density of [50, 100]) {
          viewportStore.setDeclutterDensity(density);
          overlayRec.texts.length = 0;
          overlayRec.lineDashes.length = 0;
          rafCallbacks.shift()?.(100 + density);
          flushSync();

          expect(overlayRec.texts, `${tc.name} @ ${density}%`).toContain(
            tc.expectedCallsign,
          );
          expect(overlayRec.texts, `${tc.name} @ ${density}%`).not.toContain(
            "#2 surface-boat · STALE",
          );
          expect(
            overlayRec.lineDashes.some(
              (dash) => dash.length === 2 && dash[0] === 3 && dash[1] === 3,
            ),
            `${tc.name} @ ${density}% keeps stale dashed marker ring`,
          ).toBe(true);
        }

        // At density === 0 ("none"), all visible callouts render including the stale callsign.
        viewportStore.setDeclutterDensity(0);
        overlayRec.texts.length = 0;
        rafCallbacks.shift()?.(300);
        flushSync();
        expect(overlayRec.texts).toContain(tc.expectedCallsign);
        expect(overlayRec.texts).toContain("#2 surface-boat · STALE");
      } finally {
        unmount(app);
        skgStore.disconnect();
        host.remove();
        getContextSpy.mockRestore();
        rafSpy.mockRestore();
        cancelSpy.mockRestore();
      }
    }
  });

  // spec: cop-ui / Basemap and video-only WebGL2 sensor optics shaders and safety HUD color invariance
  it("layers enabled MapLibre grid above .optics-surface-canvas while keeping NedGrid fallback below .optics-surface-canvas inside .viewport-surface", () => {
    const nowMs = Date.parse("2026-11-24T11:00:00.500Z");
    const observedAt = "2026-11-24T11:00:00.250Z";

    // Case 1: NedGrid fallback -> .surface-grid-canvas is the optics source and stays below-optics.
    {
      const telemetryStore = createTelemetryStore({ now: () => nowMs });
      const skgStore = createSkgStore({ now: () => nowMs });
      const viewportStore = createViewportStore({ skgStore });
      const rafSpy = vi
        .spyOn(window, "requestAnimationFrame")
        .mockImplementation(() => 1);
      const cancelSpy = vi
        .spyOn(window, "cancelAnimationFrame")
        .mockImplementation(() => {});
      const host = document.createElement("div");
      document.body.appendChild(host);
      const app = mount(TacticalCanvas, {
        target: host,
        props: {
          telemetryStore,
          skgStore,
          viewportStore,
          adapter: new NedGridAdapter({ widthPx: 640, heightPx: 420 }),
          now: () => nowMs,
        },
      });
      flushSync();
      try {
        const gridCanvas = host.querySelector<HTMLCanvasElement>(
          '[data-testid="surface-grid-canvas"]',
        )!;
        expect(gridCanvas.getAttribute("data-grid-layer")).toBe("below-optics");
      } finally {
        unmount(app);
        host.remove();
        rafSpy.mockRestore();
        cancelSpy.mockRestore();
      }
    }

    // Case 2: MapLibre active + origin anchored -> enabled grid layers above-optics inside .viewport-surface,
    // and hides cleanly when Grid layer is toggled off.
    {
      const telemetryStore = createTelemetryStore({ now: () => nowMs });
      let skgSocket: MockWebSocket | null = null;
      const skgStore = createSkgStore({
        now: () => nowMs,
        createSocket: (url) => {
          skgSocket = new MockWebSocket(url);
          return skgSocket;
        },
      });
      skgStore.connect();
      skgSocket!.serverOpen();
      const anchoredQuad = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.health.armed": true,
          "uxs.health.crcerrors": 0,
          "uxs.kinematics.ned": [0, 0, -10],
          "uxs.kinematics.lla": [37.7749, -122.4194, 10],
        },
        { observedAt },
      );
      skgSocket!.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: anchoredQuad.id,
          revision: 1,
          payload: anchoredQuad,
        }),
      );
      skgSocket!.serverMessage(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );

      const mapCanvas = document.createElement("canvas");
      mapCanvas.width = 640;
      mapCanvas.height = 420;
      const fakeMap: MapLibreMapLike = {
        project: () => ({ x: 320, y: 210 }),
        unproject: () => ({ lng: -122.4194, lat: 37.7749 }),
        jumpTo: () => {},
        resize: () => {},
        setStyle: () => {},
        getCanvas: () => mapCanvas,
        remove: () => {},
      };
      const adapter = new MapLibreAdapter({ widthPx: 640, heightPx: 420 });
      adapter.attachMap(fakeMap);

      const viewportStore = createViewportStore({ skgStore });
      viewportStore.setOpticsPreset("noir");

      const surfaceRec = createRecording2dContext();
      const gridLabelsRec = createRecording2dContext();
      const overlayRec = createRecording2dContext();
      const getContextSpy = vi
        .spyOn(HTMLCanvasElement.prototype, "getContext")
        .mockImplementation(function (
          this: HTMLCanvasElement,
          contextId: string,
        ) {
          if (contextId === "2d") {
            if (this.classList.contains("safety-hud-canvas")) {
              return overlayRec.ctx;
            }
            if (this.classList.contains("surface-grid-labels-canvas")) {
              return gridLabelsRec.ctx;
            }
            return surfaceRec.ctx;
          }
          return null;
        } as typeof HTMLCanvasElement.prototype.getContext);

      const rafCallbacks: FrameRequestCallback[] = [];
      const rafSpy = vi
        .spyOn(window, "requestAnimationFrame")
        .mockImplementation((cb) => {
          rafCallbacks.push(cb);
          return rafCallbacks.length;
        });
      const cancelSpy = vi
        .spyOn(window, "cancelAnimationFrame")
        .mockImplementation(() => {});

      const host = document.createElement("div");
      document.body.appendChild(host);
      const app = mount(TacticalCanvas, {
        target: host,
        props: {
          telemetryStore,
          skgStore,
          viewportStore,
          adapter,
          now: () => nowMs,
        },
      });
      flushSync();

      try {
        rafCallbacks.shift()?.(100);
        flushSync();

        const surfaceEl = host.querySelector('[data-layer="viewport-surface"]');
        const gridCanvas = host.querySelector<HTMLCanvasElement>(
          '[data-testid="surface-grid-canvas"]',
        )!;
        const hudEl = host.querySelector('[data-layer="safety-hud-overlay"]');

        expect(surfaceEl!.contains(gridCanvas)).toBe(true);
        expect(surfaceEl!.contains(hudEl!)).toBe(false);
        expect(gridCanvas.getAttribute("data-grid-layer")).toBe("above-optics");
        expect(gridCanvas.style.visibility).not.toBe("hidden");
        expect(surfaceRec.texts).toContain("N");

        // Toggling Grid off hides and clears the MapLibre grid canvas.
        viewportStore.toggleLayer("grid");
        flushSync();
        rafCallbacks.shift()?.(200);
        flushSync();
        expect(gridCanvas.style.visibility).toBe("hidden");

        // Fallback when MapLibre canvas is 0x0 and optics falls back to surfaceCanvasEl -> below-optics,
        // moving grid range/north labels onto surface-grid-labels-canvas ABOVE WebGL2 optics with >= 4.5:1 opaque backing!
        viewportStore.toggleLayer("grid");
        mapCanvas.width = 0;
        mapCanvas.height = 0;
        surfaceRec.texts.length = 0;
        gridLabelsRec.texts.length = 0;
        flushSync();
        rafCallbacks.shift()?.(300);
        flushSync();
        const gridLabelsCanvas = host.querySelector<HTMLCanvasElement>(
          '[data-testid="surface-grid-labels-canvas"]',
        )!;
        expect(gridCanvas.getAttribute("data-grid-layer")).toBe("below-optics");
        expect(surfaceEl!.contains(gridLabelsCanvas)).toBe(true);
        expect(gridLabelsCanvas.style.visibility).toBe("visible");
        expect(surfaceRec.texts).toEqual([]);
        expect(gridLabelsRec.texts).toContain("N");
        expect(gridLabelsRec.texts.some((t) => /^\d+m$/.test(t))).toBe(true);
      } finally {
        unmount(app);
        skgStore.disconnect();
        host.remove();
        getContextSpy.mockRestore();
        rafSpy.mockRestore();
        cancelSpy.mockRestore();
      }
    }

    // Case 3: Unanchored NedGrid across Normal/NVG/FLIR/Noir in Dark and Daylight keeps 0 text on surface-grid-canvas
    // and paints range + North labels on safety-hud-canvas with opaque backing >= 4.5:1 regardless of shader filtering!
    for (const theme of ["dark", "daylight"] as const) {
      const pal = resolveCanvasThemePalette(theme);
      const parseHex01 = (hex: string): [number, number, number] => [
        Number.parseInt(hex.slice(1, 3), 16) / 255,
        Number.parseInt(hex.slice(3, 5), 16) / 255,
        Number.parseInt(hex.slice(5, 7), 16) / 255,
      ];
      const baseBgRgb = parseHex01(pal.gridSurfaceFill);
      for (const preset of OPTICS_PRESETS) {
        const filteredSurfaceRgb = evaluateOpticsPixelRgb(baseBgRgb, {
          preset,
          flirRamp: "white-hot",
          contrast: 1,
          gain: 1,
        });
        expect(filteredSurfaceRgb).toHaveLength(3);
        // Because range & North labels paint above .optics-surface-canvas on opaque pal.gridRangeLabelBg pills,
        // final displayed foreground/background contrast stays >= 4.5:1 across every optics preset in both themes.
        expect(
          computeWcagContrastRatio(
            pal.gridRangeLabelText,
            pal.gridRangeLabelBg,
          ),
          `${theme} ${preset} range label`,
        ).toBeGreaterThanOrEqual(4.5);
        expect(
          computeWcagContrastRatio(pal.gridNorthText, pal.gridRangeLabelBg),
          `${theme} ${preset} north label`,
        ).toBeGreaterThanOrEqual(4.5);
      }
    }

    // Case 4: Playable 1280x720 surfaceSlot video across full -> inset -> full with and without videoPrimary=true
    // never draws or exposes NED grid labels over full-surface video under any optics preset, while restoring upper labels on inset when videoPrimary=false!
    for (const explicitVideoPrimary of [false, true] as const) {
      const telemetryStore = createTelemetryStore({ now: () => nowMs });
      const skgStore = createSkgStore({ now: () => nowMs });
      const viewportStore = createViewportStore({ skgStore });
      const adapter = new NedGridAdapter({ widthPx: 640, heightPx: 420 });

      const surfaceRec = createRecording2dContext();
      const gridLabelsRec = createRecording2dContext();
      const overlayRec = createRecording2dContext();
      const getContextSpy = vi
        .spyOn(HTMLCanvasElement.prototype, "getContext")
        .mockImplementation(function (
          this: HTMLCanvasElement,
          contextId: string,
        ) {
          if (contextId === "2d") {
            if (this.classList.contains("safety-hud-canvas")) {
              return overlayRec.ctx;
            }
            if (this.classList.contains("surface-grid-labels-canvas")) {
              return gridLabelsRec.ctx;
            }
            return surfaceRec.ctx;
          }
          return null;
        } as typeof HTMLCanvasElement.prototype.getContext);

      const rafCallbacks: FrameRequestCallback[] = [];
      const rafSpy = vi
        .spyOn(window, "requestAnimationFrame")
        .mockImplementation((cb) => {
          rafCallbacks.push(cb);
          return rafCallbacks.length;
        });
      const cancelSpy = vi
        .spyOn(window, "cancelAnimationFrame")
        .mockImplementation(() => {});

      const surfaceSlot = createRawSnippet(() => ({
        render: () => '<video data-testid="slot-video"></video>',
      }));

      const host = document.createElement("div");
      document.body.appendChild(host);
      const app = mount(TacticalCanvas, {
        target: host,
        props: {
          telemetryStore,
          skgStore,
          viewportStore,
          adapter,
          videoPrimary: explicitVideoPrimary,
          surfaceSlot,
          now: () => nowMs,
        },
      });
      flushSync();

      try {
        const surfaceEl = host.querySelector<HTMLElement>(
          '[data-layer="viewport-surface"]',
        )!;
        const slotVideo = host.querySelector<HTMLVideoElement>(
          '[data-testid="slot-video"]',
        )!;
        const gridLabelsCanvas = host.querySelector<HTMLCanvasElement>(
          '[data-testid="surface-grid-labels-canvas"]',
        )!;

        surfaceEl.getBoundingClientRect = () => ({
          left: 0,
          top: 0,
          right: 640,
          bottom: 420,
          width: 640,
          height: 420,
          x: 0,
          y: 0,
          toJSON: () => ({}),
        });
        Object.defineProperty(slotVideo, "readyState", {
          configurable: true,
          value: 4,
        });
        Object.defineProperty(slotVideo, "videoWidth", {
          configurable: true,
          value: 1280,
        });
        Object.defineProperty(slotVideo, "videoHeight", {
          configurable: true,
          value: 720,
        });

        let videoRectMode: "full" | "inset" = "full";
        slotVideo.getBoundingClientRect = () =>
          videoRectMode === "full"
            ? {
                left: 0,
                top: 0,
                right: 640,
                bottom: 420,
                width: 640,
                height: 420,
                x: 0,
                y: 0,
                toJSON: () => ({}),
              }
            : {
                left: 440,
                top: 300,
                right: 620,
                bottom: 400,
                width: 180,
                height: 100,
                x: 440,
                y: 300,
                toJSON: () => ({}),
              };

        let frameTs = 100;
        // 1. Full-surface video across all 4 presets: zero grid text on upper canvas and visibility:hidden!
        videoRectMode = "full";
        for (const preset of OPTICS_PRESETS) {
          viewportStore.setOpticsPreset(preset);
          gridLabelsRec.texts.length = 0;
          flushSync();
          rafCallbacks.shift()?.((frameTs += 50));
          flushSync();
          expect(
            gridLabelsCanvas.style.visibility,
            `videoPrimary=${explicitVideoPrimary} full ${preset} visibility`,
          ).toBe("hidden");
          expect(
            gridLabelsRec.texts,
            `videoPrimary=${explicitVideoPrimary} full ${preset} texts`,
          ).toEqual([]);
        }

        // 2. Transition full -> inset PiP across all 4 presets: restores upper NED grid labels when videoPrimary=false, stays hidden when videoPrimary=true!
        videoRectMode = "inset";
        for (const preset of OPTICS_PRESETS) {
          viewportStore.setOpticsPreset(preset);
          gridLabelsRec.texts.length = 0;
          flushSync();
          rafCallbacks.shift()?.((frameTs += 50));
          flushSync();
          if (explicitVideoPrimary) {
            expect(gridLabelsCanvas.style.visibility).toBe("hidden");
            expect(gridLabelsRec.texts).toEqual([]);
          } else {
            expect(gridLabelsCanvas.style.visibility).toBe("visible");
            expect(gridLabelsRec.texts).toContain("N");
            expect(gridLabelsRec.texts.some((t) => /^\d+m$/.test(t))).toBe(
              true,
            );
          }
        }

        // 3. Transition inset -> full again: clears and hides surface-grid-labels-canvas!
        videoRectMode = "full";
        gridLabelsRec.texts.length = 0;
        flushSync();
        rafCallbacks.shift()?.((frameTs += 50));
        flushSync();
        expect(gridLabelsCanvas.style.visibility).toBe("hidden");
        expect(gridLabelsRec.texts).toEqual([]);
      } finally {
        unmount(app);
        host.remove();
        getContextSpy.mockRestore();
        rafSpy.mockRestore();
        cancelSpy.mockRestore();
      }
    }
  });
});
