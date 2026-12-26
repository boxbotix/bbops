// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { flushSync, mount, unmount } from "svelte";
import { describe, expect, it, vi } from "vitest";
import TacticalCanvas from "../components/TacticalCanvas.svelte";
import { createSkgStore } from "../stores/skg.svelte";
import { createTelemetryStore } from "../stores/telemetry.svelte";
import { buildVehicleStoredPayload } from "../stores/test-helpers";
import { COP_LAYERS, createViewportStore } from "../stores/viewport.svelte";
import { handleViewportHotkey } from "../viewport/hotkeys";
import { NedGridAdapter } from "../viewport/ned-grid";
import {
  ANNOTATION_KINDS,
  type AnnotationClient,
  ANNOTATION_PALETTE,
  RESERVED_SAFETY_HEXES,
  buildAnnotationGeoJSON,
  formatBearingDeg,
  formatRangeMeters,
  haversineMeters,
  initialBearingDeg,
  parseAnnotationGeometry,
} from "./annotations";
import {
  CopilotAuthError,
  type CopilotClient,
  createCopilotClient,
} from "./copilot-client";
import {
  type EventSourceLike,
  applyViewportDirective,
  connectDirectorEvents,
} from "./sse-director";

describe("M4.4 tactical geo-whiteboard, SSE director, and Copilot UI", () => {
  // spec: cop-ui / Tactical geo-whiteboard overlays, SSE viewport director consumer, and compact Copilot drawer
  it("parses cop.annotation.* entities onto skgStore.annotations, excludes them from commandableVehicles, and keeps default hash empty with annotations in COP_LAYERS", () => {
    expect(COP_LAYERS).toContain("annotations");

    const skgStore = createSkgStore();
    const annId =
      "boxbotix.bbops.situational.cop.annotation.roz-north-0123456789abcdef";
    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: annId,
        revision: 3,
        payload: {
          id: annId,
          triples: [
            {
              subject: annId,
              predicate: "cop.annotation.kind",
              object: "measure",
              source: "bbops-cop-whiteboard",
              timestamp: "2026-12-14T12:00:00Z",
              confidence: 1,
            },
            {
              subject: annId,
              predicate: "cop.annotation.role",
              object: "range-bearing",
              source: "bbops-cop-whiteboard",
              timestamp: "2026-12-14T12:00:00Z",
              confidence: 1,
            },
            {
              subject: annId,
              predicate: "cop.annotation.author",
              object: "operator",
              source: "bbops-cop-whiteboard",
              timestamp: "2026-12-14T12:00:00Z",
              confidence: 1,
            },
            {
              subject: annId,
              predicate: "cop.annotation.geometry",
              object: {
                type: "LineString",
                coordinates: [
                  [0, 0],
                  [1, 0],
                ],
              },
              source: "bbops-cop-whiteboard",
              timestamp: "2026-12-14T12:00:00Z",
              confidence: 1,
            },
            {
              subject: annId,
              predicate: "cop.annotation.rangem",
              object: 111195.08,
              source: "bbops-cop-whiteboard",
              timestamp: "2026-12-14T12:00:00Z",
              confidence: 1,
            },
            {
              subject: annId,
              predicate: "cop.annotation.bearingdeg",
              object: 90,
              source: "bbops-cop-whiteboard",
              timestamp: "2026-12-14T12:00:00Z",
              confidence: 1,
            },
            {
              subject: annId,
              predicate: "geo.location.latitude",
              object: 0,
              source: "bbops-cop-whiteboard",
              timestamp: "2026-12-14T12:00:00Z",
              confidence: 1,
            },
            {
              subject: annId,
              predicate: "geo.location.longitude",
              object: 0.5,
              source: "bbops-cop-whiteboard",
              timestamp: "2026-12-14T12:00:00Z",
              confidence: 1,
            },
            {
              subject: annId,
              predicate: "dc.terms.title",
              object: "East Measure",
              source: "bbops-cop-whiteboard",
              timestamp: "2026-12-14T12:00:00Z",
              confidence: 1,
            },
          ],
        },
      }),
    );
    skgStore.ingestRawFrame(
      JSON.stringify({ type: "synced", bucket: "ENTITY_STATES", revision: 3 }),
    );

    expect(skgStore.annotations).toHaveLength(1);
    expect(skgStore.annotations[0]?.title).toBe("East Measure");
    expect(skgStore.annotations[0]?.annotationKind).toBe("measure");
    expect(skgStore.annotations[0]?.rangeMeters).toBeCloseTo(111195.08, 2);
    expect(skgStore.annotations[0]?.bearingDeg).toBe(90);
    expect(skgStore.commandableVehicles).toHaveLength(0);
    expect(skgStore.externalContacts).toHaveLength(0);

    const viewport = createViewportStore({ skgStore });
    expect(viewport.toUrlHash()).toBe("");
    expect(viewport.isLayerVisible("annotations")).toBe(true);
    viewport.selectEntity(annId);
    expect(viewport.selectedCommandableVehicle).toBeNull();
    viewport.toggleLayer("annotations", false);
    expect(viewport.isLayerVisible("annotations")).toBe(false);
    expect(viewport.toUrlHash()).toContain("layers=");
  });

  // spec: cop-ui / Tactical geo-whiteboard overlays, SSE viewport director consumer, and compact Copilot drawer
  it("builds bounded annotation GeoJSON, computes independent geodesic oracles, and uses strictly non-safety hues", () => {
    for (const kind of ANNOTATION_KINDS) {
      const p = ANNOTATION_PALETTE[kind];
      expect(RESERVED_SAFETY_HEXES.has(p.strokeHex.toLowerCase())).toBe(false);
      expect(RESERVED_SAFETY_HEXES.has(p.labelHex.toLowerCase())).toBe(false);
    }

    // Independent oracle: 1 degree east along equator = 111,195.08 m, bearing 90 deg T.
    expect(haversineMeters({ lat: 0, lon: 0 }, { lat: 0, lon: 1 })).toBeCloseTo(
      111195.08,
      0,
    );
    expect(
      initialBearingDeg({ lat: 0, lon: 0 }, { lat: 0, lon: 1 }),
    ).toBeCloseTo(90, 5);
    expect(formatRangeMeters(1250)).toBe("1.25 km");
    expect(formatRangeMeters(420)).toBe("420 m");
    expect(formatBearingDeg(45)).toBe("045°T");

    const poly = buildAnnotationGeoJSON("polygon", [
      { lat: 37.77, lon: -122.42 },
      { lat: 37.77, lon: -122.41 },
      { lat: 37.78, lon: -122.41 },
    ]);
    expect(poly?.type).toBe("Polygon");
    if (poly?.type === "Polygon") {
      expect(poly.coordinates[0]).toHaveLength(4);
      expect(poly.coordinates[0]?.[0]).toEqual(poly.coordinates[0]?.[3]);
    }
    expect(parseAnnotationGeometry(poly)).not.toBeNull();
    expect(
      buildAnnotationGeoJSON("polygon", [
        { lat: 37.77, lon: -122.42 },
        { lat: 37.78, lon: -122.41 },
      ]),
    ).toBeNull();
    expect(buildAnnotationGeoJSON("pin", [{ lat: 95, lon: 0 }])).toBeNull();
  });

  // spec: cop-ui / Tactical geo-whiteboard overlays, SSE viewport director consumer, and compact Copilot drawer
  it("applies validated SSE viewport directives without mutating selectedEntityId or selectedCommandableVehicle and drops malformed, annotation, or actuation payloads safely", () => {
    const skgStore = createSkgStore();
    const veh1 = buildVehicleStoredPayload(1, {
      "uxs.domain.kind": "quadcopter",
    });
    const veh2 = buildVehicleStoredPayload(2, {
      "uxs.domain.kind": "rover",
    });
    const veh1Id = veh1.id;
    const veh2Id = veh2.id;
    const contactId =
      "boxbotix.bbops.situational.cop.contact.adsb-0123456789abcdef";
    const annId =
      "boxbotix.bbops.situational.cop.annotation.pin-0123456789abcdef";
    for (const [idx, payload] of [veh1, veh2].entries()) {
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: payload.id,
          revision: idx + 1,
          payload,
        }),
      );
    }
    skgStore.ingestRawFrame(
      JSON.stringify({ type: "synced", bucket: "ENTITY_STATES", revision: 2 }),
    );

    const viewport = createViewportStore({ skgStore });
    viewport.selectEntity(veh1Id);
    expect(viewport.selectedEntityId).toBe(veh1Id);
    expect(viewport.selectedCommandableVehicle?.sysid).toBe(1);

    const hashes: string[] = [];
    const sync = (h: string) => hashes.push(h);

    expect(
      applyViewportDirective(
        JSON.stringify({
          seq: 1,
          kind: "flyTo",
          payload: {
            lat: 37.7749,
            lon: -122.4194,
            zoom_px_per_m: 0.002,
            pitch_deg: 35,
          },
        }),
        viewport,
        sync,
      ).applied,
    ).toBe(true);
    expect(viewport.hasExplicitCamera).toBe(true);
    expect(viewport.cameraPose?.zoomPxPerM).toBeCloseTo(0.002, 6);
    expect(
      applyViewportDirective(
        {
          kind: "flyTo",
          payload: { lat: 37.7749, lon: -122.4194, zoom_px_per_m: 0.000001 },
        },
        viewport,
        sync,
      ),
    ).toEqual({ applied: false, reason: "invalid_zoom" });
    expect(viewport.cameraPose?.latDeg).toBeCloseTo(37.7749, 4);
    expect(viewport.pitchDeg).toBe(35);
    expect(viewport.selectedEntityId).toBe(veh1Id);
    expect(viewport.selectedCommandableVehicle?.sysid).toBe(1);

    expect(
      applyViewportDirective(
        {
          kind: "setOpticsPreset",
          payload: {
            preset: "flir",
            flir_ramp: "ironbow",
            contrast: 1.25,
            gain: 1.1,
          },
        },
        viewport,
        sync,
      ).applied,
    ).toBe(true);
    expect(viewport.opticsPreset).toBe("flir");
    expect(viewport.flirRamp).toBe("ironbow");
    expect(viewport.opticsContrast).toBe(1.25);
    expect(viewport.selectedEntityId).toBe(veh1Id);
    expect(viewport.selectedCommandableVehicle?.sysid).toBe(1);

    expect(
      applyViewportDirective(
        {
          kind: "toggleLayer",
          payload: { layer: "annotations", enabled: false },
        },
        viewport,
        sync,
      ).applied,
    ).toBe(true);
    expect(viewport.isLayerVisible("annotations")).toBe(false);
    expect(viewport.selectedEntityId).toBe(veh1Id);
    expect(viewport.selectedCommandableVehicle?.sysid).toBe(1);

    // Tether camera to another vehicle (chase lock + cockpit lock), external contact, annotation, and null:
    // selectedEntityId and selectedCommandableVehicle MUST remain untouched across every tether directive.
    expect(
      applyViewportDirective(
        {
          kind: "tetherEntity",
          payload: { entity_id: veh2Id, chase_lock: true },
        },
        viewport,
        sync,
      ).applied,
    ).toBe(true);
    expect(viewport.tetheredEntityId).toBe(veh2Id);
    expect(viewport.chaseLock).toBe(true);
    expect(viewport.cockpitLock).toBe(false);
    expect(viewport.selectedEntityId).toBe(veh1Id);
    expect(viewport.selectedCommandableVehicle?.sysid).toBe(1);

    expect(
      applyViewportDirective(
        {
          kind: "tetherEntity",
          payload: { entity_id: veh2Id, cockpit_lock: true },
        },
        viewport,
        sync,
      ).applied,
    ).toBe(true);
    expect(viewport.tetheredEntityId).toBe(veh2Id);
    expect(viewport.cockpitLock).toBe(true);
    expect(viewport.chaseLock).toBe(false);
    expect(viewport.selectedEntityId).toBe(veh1Id);
    expect(viewport.selectedCommandableVehicle?.sysid).toBe(1);

    for (const targetId of [contactId, annId, null]) {
      expect(
        applyViewportDirective(
          {
            kind: "tetherEntity",
            payload: { entity_id: targetId },
          },
          viewport,
          sync,
        ).applied,
      ).toBe(true);
      expect(viewport.tetheredEntityId).toBe(targetId);
      expect(viewport.selectedEntityId).toBe(veh1Id);
      expect(viewport.selectedCommandableVehicle?.sysid).toBe(1);
    }

    // Malformed, out-of-bounds, annotation, or actuation payloads are dropped safely.
    for (const bad of [
      "not-json",
      { kind: "arm", payload: { sysid: 1 } },
      { kind: "command_long", payload: {} },
      { kind: "annotationCreated", payload: { entity_id: "x" } },
      { kind: "flyTo", payload: { lat: 999, lon: 0 } },
      { kind: "toggleLayer", payload: { layer: "weapons", enabled: true } },
      { kind: "setOpticsPreset", payload: { preset: "xray" } },
      { kind: "tetherEntity", payload: { entity_id: "bad-id" } },
    ]) {
      expect(applyViewportDirective(bad, viewport).applied).toBe(false);
    }

    // EventSource subscription connects, handles directive event, and closes cleanly.
    const holder: { fn: ((ev: { data: string }) => void) | null } = {
      fn: null,
    };
    const closeSpy = vi.fn();
    const fakeSource: EventSourceLike = {
      addEventListener(type, fn) {
        if (type === "directive") holder.fn = fn;
      },
      close: closeSpy,
    };
    const conn = connectDirectorEvents(viewport, {
      createEventSource: () => fakeSource,
    });
    holder.fn?.({
      data: JSON.stringify({
        kind: "setOpticsPreset",
        payload: { preset: "nvg" },
      }),
    });
    expect(viewport.opticsPreset).toBe("nvg");
    conn.close();
    expect(closeSpy).toHaveBeenCalledTimes(1);
  });

  // spec: cop-director / Optional loopback-brokered copilot session adapter and push-to-talk panel
  it("handles offline disabled copilot status and authenticated session turns with 401 expiry detection", async () => {
    const offlineClient = createCopilotClient(
      vi.fn(
        async () =>
          new Response(
            JSON.stringify({
              enabled: false,
              mode: "disabled",
              reason: "offline",
            }),
            { status: 200 },
          ),
      ),
    );
    expect((await offlineClient.getStatus()).enabled).toBe(false);

    const expiredClient = createCopilotClient(
      vi.fn(
        async () =>
          new Response(
            JSON.stringify({ ok: false, error: { message: "expired" } }),
            { status: 401 },
          ),
      ),
    );
    await expect(
      expiredClient.sendTurn("cop_old", "hi"),
    ).rejects.toBeInstanceOf(CopilotAuthError);
  });

  // spec: cop-ui / Tactical geo-whiteboard overlays, SSE viewport director consumer, and compact Copilot drawer
  it("mounts Draw and Copilot compact drawers in TacticalCanvas with Escape focus return and editable hotkey isolation", async () => {
    const target = document.createElement("div");
    document.body.appendChild(target);
    const telemetryStore = createTelemetryStore();
    const skgStore = createSkgStore();
    const viewportStore = createViewportStore({ skgStore });
    const copilotClient = createCopilotClient(
      vi.fn(
        async () =>
          new Response(
            JSON.stringify({
              enabled: false,
              mode: "disabled",
              reason: "offline / unconfigured",
            }),
            { status: 200 },
          ),
      ),
    );

    const instance = mount(TacticalCanvas, {
      target,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        adapter: new NedGridAdapter(),
        copilotClient,
      },
    });
    flushSync();

    // Open Draw drawer -> pick Pin -> verify input suppresses single-character global hotkey 'O'.
    const drawToggle = target.querySelector<HTMLButtonElement>(
      '[data-testid="whiteboard-drawer-toggle"]',
    )!;
    expect(drawToggle.getAttribute("aria-expanded")).toBe("false");
    drawToggle.click();
    flushSync();
    expect(drawToggle.getAttribute("aria-expanded")).toBe("true");

    const pinBtn = target.querySelector<HTMLButtonElement>(
      '[data-testid="wb-mode-pin"]',
    )!;
    pinBtn.click();
    flushSync();

    const titleInput = target.querySelector<HTMLInputElement>(
      '[data-testid="wb-title-input"]',
    )!;
    expect(titleInput).not.toBeNull();
    const hotkeyFired = handleViewportHotkey(
      { key: "o", target: titleInput },
      viewportStore,
    );
    expect(hotkeyFired).toBe(false);
    expect(viewportStore.opticsPreset).toBe("normal");

    // Escape closes Draw drawer and returns focus to toggle button.
    titleInput.dispatchEvent(
      new KeyboardEvent("keydown", { key: "Escape", bubbles: true }),
    );
    flushSync();
    expect(
      target.querySelector('[data-testid="whiteboard-drawer"]'),
    ).toBeNull();
    expect(document.activeElement).toBe(drawToggle);

    // Open Copilot drawer -> offline notice renders cleanly.
    const copilotToggle = target.querySelector<HTMLButtonElement>(
      '[data-testid="copilot-drawer-toggle"]',
    )!;
    copilotToggle.click();
    flushSync();
    await new Promise((r) => setTimeout(r, 10));
    flushSync();
    expect(
      target.querySelector('[data-testid="copilot-offline-notice"]'),
    ).not.toBeNull();

    unmount(instance);
    target.remove();
  });

  // spec: cop-ui / Tactical geo-whiteboard overlays, SSE viewport director consumer, and compact Copilot drawer
  // spec: cop-ui / Zero-dependency browser WHEP live video store, bandwidth-shedding pause control, and Pilot/COP workspace integration
  // spec: cop-ui / Screen-space contact reticle, range/bearing callouts, and scale-aware LOD/density declutter overlay
  it("preserves WhiteboardTools staged geometry/form fields and CopilotPanel history/draft across Layers & View switches and async/manual videoPrimary transitions while suspending hidden drawing gestures", async () => {
    const telemetryStore = createTelemetryStore();
    const skgStore = createSkgStore();
    const viewportStore = createViewportStore({ skgStore });
    const isoNow = "2026-12-26T12:00:00.000Z";
    const quad = buildVehicleStoredPayload(
      1,
      {
        "uxs.domain.kind": "quadcopter",
        "geo.location.latitude": 37.7749,
        "geo.location.longitude": -122.4194,
        "geo.location.altitude": 25,
        "uxs.kinematics.ned": [0, 0, -10],
      },
      { observedAt: isoNow, updatedAt: isoNow },
    );
    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: quad.id,
        revision: 1,
        payload: quad,
      }),
    );
    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: 1,
      }),
    );

    const savedAnnotations: Array<{ title: string; kind: string }> = [];
    const annotationClient: AnnotationClient = {
      async save(req) {
        savedAnnotations.push({ title: req.title, kind: req.kind });
        return {
          entity_id: "boxbotix.local.cop.annotation.pin-1",
          kind: req.kind,
          title: req.title,
          role: req.role,
          notes: req.notes,
          anchor_lat: 37.7749,
          anchor_lon: -122.4194,
        };
      },
      async remove() {},
    };
    const copilotClient: CopilotClient = {
      async getStatus() {
        return {
          enabled: true,
          mode: "live",
          model: "test-model",
          session_ttl_sec: 300,
        };
      },
      async createSession() {
        return {
          token: "tok-1",
          expires_at: "2026-12-26T12:05:00.000Z",
          session_ttl_sec: 300,
          mode: "live",
          model: "test-model",
        };
      },
      async sendTurn(_token, prompt) {
        return {
          reply: `Ack: ${prompt}`,
          actions: [{ tool: "fly_to", status: "ok" }],
          blocked_actions: [],
          attribution: {
            queried_at: isoNow,
            damaged_entities: 0,
            truncated: false,
            feeds: [],
          },
        };
      },
    };

    const adapter = new NedGridAdapter({ widthPx: 800, heightPx: 600 });
    const host = document.createElement("div");
    Object.defineProperty(host, "clientWidth", { value: 800 });
    Object.defineProperty(host, "clientHeight", { value: 600 });
    document.body.appendChild(host);

    let videoFlag = false;
    const setVideoPrimary = (next: boolean) => {
      videoFlag = next;
      viewportStore.setLightsOut(!viewportStore.lightsOut);
      flushSync();
    };
    const instance = mount(TacticalCanvas, {
      target: host,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        adapter,
        annotationClient,
        copilotClient,
        get videoPrimary() {
          void viewportStore.lightsOut;
          return videoFlag;
        },
      },
    });
    flushSync();

    const overlayCanvas =
      host.querySelector<HTMLCanvasElement>(".safety-hud-canvas")!;
    vi.spyOn(overlayCanvas, "getBoundingClientRect").mockReturnValue({
      x: 0,
      y: 0,
      left: 0,
      top: 0,
      right: 800,
      bottom: 600,
      width: 800,
      height: 600,
      toJSON: () => ({}),
    });

    const clickCanvasAt = (x: number, y: number) => {
      overlayCanvas.dispatchEvent(
        new PointerEvent("pointerdown", {
          button: 0,
          clientX: x,
          clientY: y,
          pointerId: 1,
          bubbles: true,
        }),
      );
      overlayCanvas.dispatchEvent(
        new PointerEvent("pointerup", {
          button: 0,
          clientX: x,
          clientY: y,
          pointerId: 1,
          bubbles: true,
        }),
      );
      flushSync();
    };

    // 1. Stage a Route (2+ vertices, currently 1 vertex staged) and populate Title/Role/Notes.
    host
      .querySelector<HTMLButtonElement>(
        '[data-testid="whiteboard-drawer-toggle"]',
      )!
      .click();
    flushSync();
    host
      .querySelector<HTMLButtonElement>('[data-testid="wb-mode-polyline"]')!
      .click();
    flushSync();
    clickCanvasAt(240, 180);
    expect(
      host.querySelector('[data-testid="whiteboard-draft-summary"]')
        ?.textContent,
    ).toContain("1 vertex staged");

    const setInputValue = (selector: string, val: string) => {
      const el = host.querySelector<HTMLInputElement>(selector)!;
      el.value = val;
      el.dispatchEvent(new Event("input", { bubbles: true }));
      flushSync();
    };
    setInputValue('[data-testid="wb-title-input"]', "Alpha");
    setInputValue('[data-testid="wb-role-input"]', "route");
    setInputValue('[data-testid="wb-notes-input"]', "Sector 4");

    // 2. Open Layers & View, toggle Trails, click canvas while Draw is closed (hidden drawing gesture MUST be suspended!), then reopen Draw.
    host
      .querySelector<HTMLButtonElement>('[data-testid="layers-view-toggle"]')!
      .click();
    flushSync();
    host.querySelector<HTMLButtonElement>('[data-layer-id="trails"]')!.click();
    flushSync();
    clickCanvasAt(510, 420); // Must NOT add a second vertex while Draw drawer is closed!

    host
      .querySelector<HTMLButtonElement>(
        '[data-testid="whiteboard-drawer-toggle"]',
      )!
      .click();
    flushSync();
    expect(
      host.querySelector('[data-testid="whiteboard-draft-summary"]')
        ?.textContent,
    ).toContain("1 vertex staged");
    expect(
      host.querySelector<HTMLInputElement>('[data-testid="wb-title-input"]')
        ?.value,
    ).toBe("Alpha");
    expect(
      host.querySelector<HTMLInputElement>('[data-testid="wb-role-input"]')
        ?.value,
    ).toBe("route");
    expect(
      host.querySelector<HTMLInputElement>('[data-testid="wb-notes-input"]')
        ?.value,
    ).toBe("Sector 4");

    // 3. Populate Copilot history + unsent prompt draft, then trigger async videoPrimary=true arrival and manual return to map.
    host
      .querySelector<HTMLButtonElement>(
        '[data-testid="copilot-drawer-toggle"]',
      )!
      .click();
    flushSync();
    await new Promise((r) => setTimeout(r, 10));
    flushSync();
    setInputValue('[data-testid="copilot-prompt-input"]', "Frame north fleet");
    host
      .querySelector<HTMLButtonElement>('[data-testid="copilot-send-btn"]')!
      .click();
    await new Promise((r) => setTimeout(r, 10));
    flushSync();
    expect(
      host.querySelector('[data-testid="copilot-history"]')?.textContent,
    ).toContain("Ack: Frame north fleet");
    setInputValue(
      '[data-testid="copilot-prompt-input"]',
      "Unsent follow-up draft",
    );

    // Async live video arrives while Copilot is open -> hides map-only drawers without destroying state,
    // and bounces both map canvases through 0x0 so GPU/SwiftShader CanvasResourceProvider snapshots discard cleanly!
    const surfaceCanvas = host.querySelector<HTMLCanvasElement>(
      ".surface-grid-canvas",
    )!;
    const widthWrites: Array<{ tag: string; w: number }> = [];
    const origWidthDesc = Object.getOwnPropertyDescriptor(
      HTMLCanvasElement.prototype,
      "width",
    )!;
    const surfaceSpy = vi
      .spyOn(surfaceCanvas, "width", "set")
      .mockImplementation(function (this: HTMLCanvasElement, v: number) {
        widthWrites.push({ tag: "surface", w: v });
        origWidthDesc.set?.call(this, v);
      });
    const overlaySpy = vi
      .spyOn(overlayCanvas, "width", "set")
      .mockImplementation(function (this: HTMLCanvasElement, v: number) {
        widthWrites.push({ tag: "overlay", w: v });
        origWidthDesc.set?.call(this, v);
      });
    setVideoPrimary(true);
    surfaceSpy.mockRestore();
    overlaySpy.mockRestore();
    expect(
      widthWrites.filter((e) => e.tag === "surface").map((e) => e.w),
    ).toEqual(expect.arrayContaining([0, 640]));
    expect(
      widthWrites.filter((e) => e.tag === "overlay").map((e) => e.w),
    ).toEqual(expect.arrayContaining([0, 640]));
    expect(host.querySelector('[data-testid="copilot-drawer"]')).toBeNull();
    expect(host.querySelector('[data-testid="whiteboard-drawer"]')).toBeNull();

    // Return to map -> reopen Draw and Copilot -> both staged geometry/form fields and Copilot history/draft remain intact!
    setVideoPrimary(false);

    host
      .querySelector<HTMLButtonElement>(
        '[data-testid="copilot-drawer-toggle"]',
      )!
      .click();
    flushSync();
    expect(
      host.querySelector('[data-testid="copilot-history"]')?.textContent,
    ).toContain("Ack: Frame north fleet");
    expect(
      host.querySelector<HTMLInputElement>(
        '[data-testid="copilot-prompt-input"]',
      )?.value,
    ).toBe("Unsent follow-up draft");

    host
      .querySelector<HTMLButtonElement>(
        '[data-testid="whiteboard-drawer-toggle"]',
      )!
      .click();
    flushSync();
    expect(
      host.querySelector('[data-testid="whiteboard-draft-summary"]')
        ?.textContent,
    ).toContain("1 vertex staged");
    expect(
      host.querySelector<HTMLInputElement>('[data-testid="wb-title-input"]')
        ?.value,
    ).toBe("Alpha");

    // Place 2nd vertex while Draw is open -> explicit Clear clears vertices -> stage 2 vertices and Save clears form + resets mode.
    clickCanvasAt(460, 310);
    expect(
      host.querySelector('[data-testid="whiteboard-draft-summary"]')
        ?.textContent,
    ).toContain("2 pts");
    host
      .querySelector<HTMLButtonElement>('[data-testid="wb-clear-btn"]')!
      .click();
    flushSync();
    expect(
      host.querySelector('[data-testid="whiteboard-draft-summary"]')
        ?.textContent,
    ).toContain("Click map to place route vertices");

    clickCanvasAt(240, 180);
    clickCanvasAt(460, 310);
    host
      .querySelector<HTMLButtonElement>('[data-testid="wb-save-btn"]')!
      .click();
    await new Promise((r) => setTimeout(r, 10));
    flushSync();
    expect(savedAnnotations).toEqual([{ title: "Alpha", kind: "polyline" }]);
    expect(
      host.querySelector('[data-testid="whiteboard-draft-summary"]')
        ?.textContent,
    ).toContain("Pick a tool");

    unmount(instance);
    host.remove();
  });
});
