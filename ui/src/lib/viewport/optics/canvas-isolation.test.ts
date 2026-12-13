// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { flushSync, mount, unmount } from "svelte";
import { describe, expect, it, vi } from "vitest";
import TacticalCanvas from "../../components/TacticalCanvas.svelte";
import { createSkgStore } from "../../stores/skg.svelte";
import { createTelemetryStore } from "../../stores/telemetry.svelte";
import {
  MockWebSocket,
  buildVehicleStoredPayload,
} from "../../stores/test-helpers";
import { createViewportStore } from "../../stores/viewport.svelte";
import { NedGridAdapter } from "../ned-grid";

function createRecording2dContext() {
  const strokes: string[] = [];
  const fills: string[] = [];
  const texts: string[] = [];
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
    setLineDash: vi.fn(),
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
});
