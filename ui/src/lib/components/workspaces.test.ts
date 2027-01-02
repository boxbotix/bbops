// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { flushSync, mount, unmount } from "svelte";
import { SvelteMap } from "svelte/reactivity";
import { describe, expect, it, vi } from "vitest";
import { createGraphSearchClient } from "../cortex/search-client";
import type { GraphQLClient } from "../graphql";
import {
  type FleetFreshnessContext,
  buildFilmstripItems,
  buildHealthStrip,
  extractAbnormalHealthChips,
  selectCopSoloSection,
  summarizeFleetFaults,
} from "../hud/view-model";
import { createSkgStore } from "../stores/skg.svelte";
import { createTelemetryStore } from "../stores/telemetry.svelte";
import {
  MockWebSocket,
  MockWebSocketRig,
  buildVehicleStoredPayload,
  makeTriple,
} from "../stores/test-helpers";
import {
  CHARACTER_SHORTCUTS_STORAGE_KEY,
  createViewportStore,
} from "../stores/viewport.svelte";
import { handleViewportHotkey } from "../viewport/hotkeys";
import {
  NedGridAdapter,
  llaToLocalNed,
  localNedToLla,
} from "../viewport/ned-grid";
import {
  type VideoStreamStore,
  createVideoStreamStore,
} from "../video/whep.svelte";
import {
  COMMIT_UNKNOWN_BANNER_TEXT,
  MAX_MISSION_LAT_E7,
  MAX_MISSION_LON_E7,
  MIN_MISSION_LAT_E7,
  MIN_MISSION_LON_E7,
  type ControlClient,
  type ControlCommandRequest,
  type ControlMissionClearRequest,
  type ControlMissionDownloadRequest,
  type ControlMissionDownloadWireResult,
  type ControlMissionUploadRequest,
  type ControlResponse,
  type ControlTeleopRequest,
  createActuationController,
  createControlClient,
  createMissionPlanStore,
} from "../control/actuation.svelte";
import type { MissionWaypoint } from "../mission/survey";
import Page from "../../routes/+page.svelte";
import ControlPanel from "./ControlPanel.svelte";
import MissionPlannerDrawer from "./MissionPlannerDrawer.svelte";
import TacticalCanvas from "./TacticalCanvas.svelte";
import WorkspaceShell from "./WorkspaceShell.svelte";

describe("WorkspaceShell, CopWorkspace, PilotWorkspace & FleetFilmstrip (M2.4)", () => {
  // spec: cop-ui / Task-modal 4-workspace shell, invariant safety topbar, and Fleet Filmstrip
  it("preserves continuous WS1/WS2 connections and non-modal unselected fleet fault visibility across COP, Pilot, Bench, Cortex, and Lights-Out", () => {
    const ws1Rig = new MockWebSocketRig();
    const ws2Rig = new MockWebSocketRig();
    const telemetryStore = createTelemetryStore({
      url: "ws://127.0.0.1:8081/ws",
      createSocket: ws1Rig.createSocket,
    });
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8082/ws",
      createSocket: ws2Rig.createSocket,
    });
    const viewportStore = createViewportStore({ skgStore });

    telemetryStore.connect();
    skgStore.connect();
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();

    // Vehicle #1 is nominal and selected; Vehicle #2 is unselected and in P4 McuFailsafe!
    const quad1 = buildVehicleStoredPayload(1, {
      "uxs.domain.kind": "quadcopter",
      "uxs.authority.state": "companion-teleop",
      "uxs.health.armed": true,
      "uxs.health.crcerrors": 0,
    });
    const rover2Fault = buildVehicleStoredPayload(2, {
      "uxs.domain.kind": "rover",
      "uxs.authority.state": "mcu-failsafe",
      "uxs.health.failsafes": 2,
    });
    const contactId = "boxbotix.local.tak.cop.vessel.alpha9";

    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: quad1.id,
        revision: 1,
        payload: quad1,
      }),
    );
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: rover2Fault.id,
        revision: 2,
        payload: rover2Fault,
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
          triples: [
            {
              subject: contactId,
              predicate: "dc.terms.title",
              object: "Alpha 9",
              source: "ais",
              timestamp: "2026-11-24T12:00:00Z",
              confidence: 1,
            },
          ],
        },
      }),
    );
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: 3,
      }),
    );

    const faultSummary = summarizeFleetFaults(skgStore.vehicles);
    expect(faultSummary).toEqual({
      totalVehicles: 2,
      faultedCount: 1,
      errorCount: 1,
      warningCount: 0,
      firstFaultEntityId: rover2Fault.id,
      firstFaultLabel: "UXS #2 · P4",
    });

    const stripItems = buildFilmstripItems(
      skgStore.vehicles,
      skgStore.externalContacts,
    );
    expect(stripItems.map((i) => i.shortcutKey)).toEqual(["1", "2", "3"]);
    expect(stripItems[2]?.kind).toBe("external-contact");
    expect(stripItems[2]?.safetySeverity).toBeNull();

    viewportStore.selectEntity(quad1.id);

    const syncedHashes: string[] = [];
    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);
    const app = mount(WorkspaceShell, {
      target: hostEl,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        onSyncHash: (hash) => syncedHashes.push(hash),
      },
    });
    flushSync();

    // Navigation displays Fleet, Vehicle, Diagnostics, and Analysis in order while preserving mode IDs and keycaps.
    const navButtons = Array.from(
      hostEl.querySelectorAll<HTMLButtonElement>(
        '.workspace-switcher [data-testid^="workspace-tab-"]',
      ),
    );
    expect(
      navButtons.map((btn) => ({
        testId: btn.getAttribute("data-testid"),
        label: btn.querySelector("span")?.textContent?.trim(),
        keycap: btn.querySelector("kbd")?.textContent?.trim(),
      })),
    ).toEqual([
      { testId: "workspace-tab-cop", label: "Fleet", keycap: "G" },
      { testId: "workspace-tab-pilot", label: "Vehicle", keycap: "D" },
      { testId: "workspace-tab-bench", label: "Diagnostics", keycap: "B" },
      { testId: "workspace-tab-cortex", label: "Analysis", keycap: "K" },
    ]);

    // Fleet Solo-Mode inspector exposes updated accessible labels and cross-workspace jump actions.
    expect(
      hostEl
        .querySelector('[data-testid="cop-solo-rail"]')
        ?.getAttribute("aria-label"),
    ).toBe("Fleet Solo-Mode inspector");
    expect(
      hostEl.querySelector('[role="tablist"]')?.getAttribute("aria-label"),
    ).toBe("Fleet inspector sections");

    const summaryJumpBtns = Array.from(
      hostEl.querySelectorAll<HTMLButtonElement>(
        '[data-testid="cop-solo-panel-summary"] .jump-btn',
      ),
    );
    expect(summaryJumpBtns.map((btn) => btn.textContent?.trim())).toEqual([
      "Vehicle [D]",
      "Diagnostics [B]",
      "Analysis [K]",
    ]);

    // Cross-workspace jump buttons navigate to the intended workspace and preserve #mode= URL tokens.
    summaryJumpBtns[0]!.click();
    flushSync();
    expect(viewportStore.workspace).toBe("pilot");
    expect(syncedHashes.at(-1)).toContain("mode=pilot");
    expect(
      hostEl.querySelector(".pilot-mode-label")?.textContent?.trim(),
    ).toContain("Vehicle · Map + Horizon Inset");

    viewportStore.setWorkspace("cop");
    flushSync();
    (
      hostEl.querySelector(
        '[data-testid="cop-solo-panel-summary"] .jump-btn:nth-child(2)',
      ) as HTMLButtonElement
    ).click();
    flushSync();
    expect(viewportStore.workspace).toBe("bench");
    expect(syncedHashes.at(-1)).toContain("mode=bench");

    viewportStore.setWorkspace("cop");
    flushSync();
    (
      hostEl.querySelector(
        '[data-testid="cop-solo-tab-skg"]',
      ) as HTMLButtonElement
    ).click();
    flushSync();
    const openAnalysisBtn = hostEl.querySelector(
      '[data-testid="cop-solo-panel-skg"] .jump-btn',
    ) as HTMLButtonElement;
    expect(openAnalysisBtn.textContent?.trim()).toBe("Open Analysis [K]");
    openAnalysisBtn.click();
    flushSync();
    expect(viewportStore.workspace).toBe("cortex");
    expect(syncedHashes.at(-1)).toContain("mode=cortex");

    // External contact summary in Fleet links to "Inspect Provenance in Analysis [K]" while keeping domain COP label intact.
    viewportStore.setWorkspace("cop");
    viewportStore.selectEntity(contactId);
    flushSync();
    (
      hostEl.querySelector(
        '[data-testid="cop-solo-tab-summary"]',
      ) as HTMLButtonElement
    ).click();
    flushSync();
    const contactJumpBtn = hostEl.querySelector(
      '[data-testid="cop-contact-summary"] .jump-btn',
    ) as HTMLButtonElement;
    expect(contactJumpBtn.textContent?.trim()).toBe(
      "Inspect Provenance in Analysis [K]",
    );
    expect(
      hostEl
        .querySelector('[data-testid="external-contact-banner"]')
        ?.getAttribute("aria-label"),
    ).toBe("External COP contact provenance");
    contactJumpBtn.click();
    flushSync();
    expect(viewportStore.workspace).toBe("cortex");

    viewportStore.selectEntity(quad1.id);
    flushSync();

    // Switch through all 4 workspaces and verify unselected UXS #2 fault stays visible in topbar with zero WS reconnects.
    for (const mode of ["cop", "pilot", "bench", "cortex"] as const) {
      const tab = hostEl.querySelector(
        `[data-testid="workspace-tab-${mode}"]`,
      ) as HTMLButtonElement;
      tab.click();
      flushSync();

      expect(viewportStore.workspace).toBe(mode);
      expect(
        hostEl.querySelector(`[data-testid="${mode}-workspace"]`),
      ).not.toBeNull();
      expect(
        hostEl.querySelector('[data-testid="fleet-fault-badge"]')?.textContent,
      ).toContain("1 FLEET FAULT");
      expect(
        hostEl.querySelector('[data-testid="fleet-fault-badge"]')?.textContent,
      ).toContain("UXS #2 · P4");
    }

    expect(ws1Rig.sockets).toHaveLength(1);
    expect(ws2Rig.sockets).toHaveLength(1);
    expect(telemetryStore.reconnectCount).toBe(0);

    // Clicking the non-modal fleet fault badge selects the faulted unselected UXS #2!
    (
      hostEl.querySelector(
        '[data-testid="fleet-fault-badge"]',
      ) as HTMLButtonElement
    ).click();
    flushSync();
    expect(viewportStore.selectedEntityId).toBe(rover2Fault.id);

    // Lights-Out hides the filmstrip while keeping the invariant safety topbar visible.
    (
      hostEl.querySelector(
        '[data-testid="lights-out-toggle"]',
      ) as HTMLButtonElement
    ).click();
    flushSync();
    expect(hostEl.querySelector('[data-testid="fleet-filmstrip"]')).toBeNull();
    expect(
      hostEl.querySelector('[data-testid="invariant-safety-topbar"]'),
    ).not.toBeNull();

    unmount(app);
    hostEl.remove();
    telemetryStore.disconnect();
    skgStore.disconnect();
  });

  // spec: cop-ui / Task-modal 4-workspace shell, invariant safety topbar, and Fleet Filmstrip
  it("enforces COP Solo-Mode single-open accordion, Pilot Map-Primary <-> Split swap, ISA-101 exception promotion, and external-contact isolation", () => {
    expect(selectCopSoloSection("summary", "alerts")).toBe("alerts");
    expect(selectCopSoloSection("alerts", "invalid-tab")).toBe("alerts");

    const skgStore = createSkgStore();
    const telemetryStore = createTelemetryStore();

    const boatWithWarning = buildVehicleStoredPayload(3, {
      "uxs.domain.kind": "surface-boat",
      "uxs.authority.state": "companion-teleop",
      "uxs.health.crcerrors": 4,
    });
    const contactId = "boxbotix.local.tak.cop.vessel.delta4";

    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: boatWithWarning.id,
        revision: 1,
        payload: boatWithWarning,
      }),
    );
    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: contactId,
        revision: 2,
        payload: {
          id: contactId,
          triples: [
            {
              subject: contactId,
              predicate: "dc.terms.title",
              object: "Delta 4",
              source: "ais",
              timestamp: "2026-11-24T12:00:00Z",
              confidence: 1,
            },
          ],
        },
      }),
    );
    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: 2,
      }),
    );

    const boatEntity = skgStore.getVehicle(boatWithWarning.id)!;
    const abnormal = extractAbnormalHealthChips(
      buildHealthStrip(boatEntity.healthFlags, boatEntity.sysStatus),
    );
    expect(abnormal.map((c) => c.key)).toEqual(["crc_errors"]);

    const viewportStore = createViewportStore({ skgStore });
    viewportStore.selectEntity(boatWithWarning.id);

    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);
    const app = mount(WorkspaceShell, {
      target: hostEl,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
      },
    });
    flushSync();

    // 1. COP Solo-Mode accordion keeps all 3 role="tabpanel" targets mounted for aria-controls while expanding strictly ONE unhidden panel lazily.
    const countMountedPanels = () =>
      hostEl.querySelectorAll('[data-testid^="cop-solo-panel-"]').length;
    const getVisiblePanels = () =>
      Array.from(
        hostEl.querySelectorAll<HTMLElement>(
          '[data-testid^="cop-solo-panel-"]:not([hidden])',
        ),
      );
    const getHiddenPanels = () =>
      Array.from(
        hostEl.querySelectorAll<HTMLElement>(
          '[data-testid^="cop-solo-panel-"][hidden]',
        ),
      );
    expect(countMountedPanels()).toBe(3);
    expect(getVisiblePanels().map((el) => el.dataset.testid)).toEqual([
      "cop-solo-panel-summary",
    ]);
    expect(getHiddenPanels().every((el) => el.children.length === 0)).toBe(
      true,
    );

    (
      hostEl.querySelector(
        '[data-testid="cop-solo-tab-alerts"]',
      ) as HTMLButtonElement
    ).click();
    flushSync();
    expect(countMountedPanels()).toBe(3);
    expect(getVisiblePanels().map((el) => el.dataset.testid)).toEqual([
      "cop-solo-panel-alerts",
    ]);
    expect(getHiddenPanels().every((el) => el.children.length === 0)).toBe(
      true,
    );

    (
      hostEl.querySelector(
        '[data-testid="cop-solo-tab-skg"]',
      ) as HTMLButtonElement
    ).click();
    flushSync();
    expect(countMountedPanels()).toBe(3);
    expect(getVisiblePanels().map((el) => el.dataset.testid)).toEqual([
      "cop-solo-panel-skg",
    ]);
    expect(getHiddenPanels().every((el) => el.children.length === 0)).toBe(
      true,
    );

    // 2. Switch to Pilot: defaults to Map-Primary with floating HUD PiP, ISA-101 abnormal chip, and guarded action seam.
    viewportStore.setWorkspace("pilot");
    flushSync();
    expect(
      hostEl.querySelector('[data-testid="pilot-map-primary"]'),
    ).not.toBeNull();
    expect(
      hostEl.querySelector('[data-testid="pilot-hud-pip"]'),
    ).not.toBeNull();
    expect(
      hostEl.querySelector('[data-testid="pilot-abnormal-strip"]')?.textContent,
    ).toContain("CRC");
    expect(
      hostEl.querySelector('[data-testid="pilot-guarded-actions"]'),
    ).not.toBeNull();

    // Swap Pilot layout to 50/50 Split.
    (
      hostEl.querySelector(
        '[data-testid="pilot-layout-toggle"]',
      ) as HTMLButtonElement
    ).click();
    flushSync();
    expect(
      hostEl.querySelector('[data-testid="pilot-split-view"]'),
    ).not.toBeNull();
    expect(
      hostEl.querySelector('[data-testid="pilot-map-primary"]'),
    ).toBeNull();

    // 3. Selecting ExternalContactEntityState in Pilot & Bench surfaces both observed and received provenance while withholding UXS authority/HUD/actuation!
    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: contactId,
        revision: 3,
        payload: {
          id: contactId,
          triples: [
            {
              subject: contactId,
              predicate: "dc.terms.title",
              object: "Delta 4",
              source: "ais",
              timestamp: "2030-01-15T12:00:00Z",
              confidence: 1,
            },
            {
              subject: contactId,
              predicate: "cop.contact.source",
              object: "ais-coastal",
              source: "ais",
              timestamp: "2030-01-15T12:00:00Z",
              confidence: 1,
            },
            {
              subject: contactId,
              predicate: "cop.time.observed",
              object: "2030-01-15T12:00:00.000Z",
              source: "ais",
              timestamp: "2030-01-15T12:00:14Z",
              confidence: 1,
            },
            {
              subject: contactId,
              predicate: "cop.time.received",
              object: "2030-01-15T12:00:14.000Z",
              source: "ais",
              timestamp: "2030-01-15T12:00:14Z",
              confidence: 1,
            },
          ],
        },
      }),
    );
    viewportStore.selectEntity(contactId);
    flushSync();
    expect(
      hostEl.querySelector('[data-testid="external-contact-banner"]')
        ?.textContent,
    ).toContain("observed: 2030-01-15T12:00:00.000Z");
    expect(
      hostEl.querySelector('[data-testid="external-contact-banner"]')
        ?.textContent,
    ).toContain("received: 2030-01-15T12:00:14.000Z");
    expect(
      hostEl.querySelector('[data-testid="pilot-contact-isolation"]')
        ?.textContent,
    ).toContain("observed: 2030-01-15T12:00:00.000Z");
    expect(
      hostEl.querySelector('[data-testid="pilot-contact-isolation"]')
        ?.textContent,
    ).toContain("received: 2030-01-15T12:00:14.000Z");
    expect(hostEl.querySelector('[data-testid="vehicle-hud"]')).toBeNull();
    expect(
      hostEl.querySelector('[data-testid="vehicle-hud-standby"]'),
    ).toBeNull();
    expect(hostEl.querySelector('[data-testid="authority-badge"]')).toBeNull();
    expect(hostEl.querySelector('[data-testid="armed-badge"]')).toBeNull();
    expect(
      hostEl.querySelector('[data-testid="pilot-guarded-actions"]'),
    ).toBeNull();

    viewportStore.setWorkspace("bench");
    flushSync();
    expect(
      hostEl.querySelector('[data-testid="bench-contact-notice"]')?.textContent,
    ).toContain("observed: 2030-01-15T12:00:00.000Z");
    expect(
      hostEl.querySelector('[data-testid="bench-contact-notice"]')?.textContent,
    ).toContain("received: 2030-01-15T12:00:14.000Z");

    unmount(app);
    hostEl.remove();
  });

  // spec: cop-ui / Task-modal 4-workspace shell, invariant safety topbar, and Fleet Filmstrip
  // spec: cop-ui / Conventional keyboard traversal, WAI-ARIA tablist navigation, focus management, and character-key shortcut gating
  // spec: cop-ui / Session-scoped Diagnostics parameter draft and Analysis investigation continuity across workspace switches
  it("completes deferred Cortex searches in AnalysisSessionStore across workspace switches without mutating COP selection/hash, aborts on shell teardown, preserves Tab/Shift+Tab traversal on focused canvases, and toggles Lights-Out via L", async () => {
    const skgStore = createSkgStore();
    const telemetryStore = createTelemetryStore();
    const quad1 = buildVehicleStoredPayload(1, {
      "uxs.domain.kind": "quadcopter",
      "dc.terms.title": "Falcon 1",
    });
    const rover2 = buildVehicleStoredPayload(2, {
      "uxs.domain.kind": "rover",
      "dc.terms.title": "Vanguard 2",
    });

    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: quad1.id,
        revision: 1,
        payload: quad1,
      }),
    );
    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: rover2.id,
        revision: 2,
        payload: rover2,
      }),
    );
    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: 2,
      }),
    );

    const searchQueue: Array<{
      signal: AbortSignal | undefined;
      resolve: (res: Response) => void;
    }> = [];

    const mockSearch = createGraphSearchClient({
      fetchImpl: (async (_input, init) => {
        return new Promise<Response>((resolve) => {
          searchQueue.push({
            signal: init?.signal ?? undefined,
            resolve,
          });
        });
      }) as typeof fetch,
    });
    const mockGraphql: GraphQLClient = {
      endpoint: "/graph-gateway/graphql",
      entity: vi.fn(),
      entitiesByPrefix: vi.fn(),
      entitiesByPredicate: vi.fn(),
      pathSearch: vi.fn().mockResolvedValue({
        data: { entities: [], paths: [], truncated: false },
        damagedEntities: 0,
      }),
    };

    const viewportStore = createViewportStore({ skgStore });
    viewportStore.selectEntity(quad1.id);

    const syncedHashes: string[] = [];
    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);

    const onKeyDown = (ev: KeyboardEvent): void => {
      handleViewportHotkey(
        {
          key: ev.key,
          ctrlKey: ev.ctrlKey,
          metaKey: ev.metaKey,
          altKey: ev.altKey,
          shiftKey: ev.shiftKey,
          repeat: ev.repeat,
          defaultPrevented: ev.defaultPrevented,
          target: ev.target as HTMLElement | null,
          preventDefault: () => ev.preventDefault(),
        },
        viewportStore,
        (hash) => syncedHashes.push(hash),
        [quad1.id, rover2.id],
      );
    };
    window.addEventListener("keydown", onKeyDown);

    const app = mount(WorkspaceShell, {
      target: hostEl,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        graphqlClient: mockGraphql,
        searchClient: mockSearch,
        onSyncHash: (hash) => syncedHashes.push(hash),
      },
    });
    flushSync();

    try {
      // 1. Tab from page entry (document.body) and between toolbar buttons is NOT prevented.
      const bodyTab = new KeyboardEvent("keydown", {
        key: "Tab",
        bubbles: true,
        cancelable: true,
      });
      document.body.dispatchEvent(bodyTab);
      expect(bodyTab.defaultPrevented).toBe(false);
      expect(viewportStore.lightsOut).toBe(false);

      const copTabBtn = hostEl.querySelector(
        '[data-testid="workspace-tab-cop"]',
      ) as HTMLButtonElement;
      const pilotTabBtn = hostEl.querySelector(
        '[data-testid="workspace-tab-pilot"]',
      ) as HTMLButtonElement;
      copTabBtn.focus();
      expect(document.activeElement).toBe(copTabBtn);
      const toolbarTab = new KeyboardEvent("keydown", {
        key: "Tab",
        bubbles: true,
        cancelable: true,
      });
      copTabBtn.dispatchEvent(toolbarTab);
      expect(toolbarTab.defaultPrevented).toBe(false);
      expect(viewportStore.lightsOut).toBe(false);
      pilotTabBtn.focus();
      expect(document.activeElement).toBe(pilotTabBtn);

      // Focusing the interactive tactical canvas surface preserves native Tab and Shift+Tab focus traversal; L toggles Lights-Out.
      expect(
        hostEl.querySelector('[data-viewport-hotkey-scope="true"]'),
      ).toBeNull();
      const tacticalCanvas = hostEl.querySelector(
        ".safety-hud-canvas",
      ) as HTMLCanvasElement;
      expect(tacticalCanvas).not.toBeNull();
      tacticalCanvas.focus();
      expect(document.activeElement).toBe(tacticalCanvas);
      const canvasTab = new KeyboardEvent("keydown", {
        key: "Tab",
        bubbles: true,
        cancelable: true,
      });
      tacticalCanvas.dispatchEvent(canvasTab);
      const canvasShiftTab = new KeyboardEvent("keydown", {
        key: "Tab",
        shiftKey: true,
        bubbles: true,
        cancelable: true,
      });
      tacticalCanvas.dispatchEvent(canvasShiftTab);
      flushSync();
      expect(canvasTab.defaultPrevented).toBe(false);
      expect(canvasShiftTab.defaultPrevented).toBe(false);
      expect(viewportStore.lightsOut).toBe(false);

      const lightsOutOn = new KeyboardEvent("keydown", {
        key: "l",
        bubbles: true,
        cancelable: true,
      });
      tacticalCanvas.dispatchEvent(lightsOutOn);
      flushSync();
      expect(lightsOutOn.defaultPrevented).toBe(true);
      expect(viewportStore.lightsOut).toBe(true);

      const lightsOutOff = new KeyboardEvent("keydown", {
        key: "L",
        bubbles: true,
        cancelable: true,
      });
      window.dispatchEvent(lightsOutOff);
      flushSync();
      expect(lightsOutOff.defaultPrevented).toBe(true);
      expect(viewportStore.lightsOut).toBe(false);

      // 2. Switch to Cortex, launch deferred lexical search, then switch back to COP before it resolves.
      (
        hostEl.querySelector(
          '[data-testid="workspace-tab-cortex"]',
        ) as HTMLButtonElement
      ).click();
      flushSync();

      (
        hostEl.querySelector(
          '[data-testid="cortex-tier-lexical"]',
        ) as HTMLButtonElement
      ).click();
      flushSync();

      const input = hostEl.querySelector(
        '[data-testid="cortex-query-input"]',
      ) as HTMLInputElement;
      input.value = "Vanguard";
      input.dispatchEvent(new Event("input", { bubbles: true }));
      flushSync();

      const form = hostEl.querySelector(
        '[data-testid="cortex-query-bar"]',
      ) as HTMLFormElement;
      form.dispatchEvent(
        new Event("submit", { bubbles: true, cancelable: true }),
      );
      flushSync();

      // Switch back to COP before deferred search settles: OQ2 Option A keeps search running in AnalysisSessionStore.
      copTabBtn.click();
      flushSync();
      expect(viewportStore.workspace).toBe("cop");
      expect(searchQueue).toHaveLength(1);
      expect(searchQueue[0]?.signal?.aborted).toBe(false);

      // Returning early while still pending surfaces defined "running" status + Cancel button.
      const cortexTabBtn = hostEl.querySelector(
        '[data-testid="workspace-tab-cortex"]',
      ) as HTMLButtonElement;
      cortexTabBtn.click();
      flushSync();
      expect(
        hostEl
          .querySelector('[data-testid="cortex-session-status"]')
          ?.getAttribute("data-status"),
      ).toBe("running");
      expect(
        hostEl.querySelector('[data-testid="cortex-query-cancel"]'),
      ).not.toBeNull();

      // Switch back to COP again and let the search settle in the background without mutating COP selection or hash.
      copTabBtn.click();
      flushSync();
      const hashCountAtCopSwitch = syncedHashes.length;
      const hashAtCopSwitch = syncedHashes.at(-1);

      searchQueue[0]!.resolve(
        new Response(
          JSON.stringify({
            ok: true,
            verb: "localSearch",
            result: {
              indexed_revision: 42,
              damaged_entities: 0,
              producer: "graph-query",
              data: {
                matches: [
                  {
                    id: rover2.id,
                    label: "Vanguard 2",
                    score: 5.0,
                    entity: {},
                  },
                ],
              },
            },
          }),
          { status: 200 },
        ),
      );
      await vi.waitFor(() => {
        expect(mockGraphql.pathSearch).toHaveBeenCalledWith(
          expect.objectContaining({ startEntity: rover2.id }),
          expect.anything(),
        );
      });
      flushSync();

      expect(viewportStore.workspace).toBe("cop");
      expect(viewportStore.selectedEntityId).toBe(quad1.id);
      expect(syncedHashes).toHaveLength(hashCountAtCopSwitch);
      expect(syncedHashes.at(-1)).toBe(hashAtCopSwitch);

      // Returning to Analysis shows completed hit + captured UXS #1 provenance; launching a new search and unmounting WorkspaceShell aborts it.
      cortexTabBtn.click();
      flushSync();
      expect(
        hostEl
          .querySelector('[data-testid="cortex-session-status"]')
          ?.getAttribute("data-status"),
      ).toBe("completed");
      expect(
        hostEl.querySelectorAll('[data-testid="cortex-hit-item"]'),
      ).toHaveLength(1);
      expect(
        hostEl.querySelector('[data-testid="cortex-result-provenance"]')
          ?.textContent,
      ).toContain("UXS #1");

      const remountedForm = hostEl.querySelector(
        '[data-testid="cortex-query-bar"]',
      ) as HTMLFormElement;
      remountedForm.dispatchEvent(
        new Event("submit", { bubbles: true, cancelable: true }),
      );
      flushSync();
      expect(searchQueue).toHaveLength(2);
      expect(searchQueue[1]?.signal?.aborted).toBe(false);
    } finally {
      window.removeEventListener("keydown", onKeyDown);
      unmount(app);
      expect(searchQueue[1]?.signal?.aborted).toBe(true);
      hostEl.remove();
    }
  });

  // spec: cop-ui / Task-modal 4-workspace shell, invariant safety topbar, and Fleet Filmstrip
  // spec: cop-ui / Primary attitude HUD, 4-state ControlAuthority banner, and external contact UI isolation
  it("counts poisoned-first ownship vehicle snapshots as non-commandable fleet faults until replaced by a healthy put, and prioritizes current P4 faults over historical failsafe/CRC counters while retaining cumulative counts in Bench", () => {
    const ws2Rig = new MockWebSocketRig();
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8082/ws",
      createSocket: ws2Rig.createSocket,
    });
    const telemetryStore = createTelemetryStore();
    const viewportStore = createViewportStore({ skgStore });
    const poisonedKey = "boxbotix.local.robotics.uxs.vehicle.2";

    skgStore.connect();
    ws2Rig.latest.serverOpen();

    // 1. Poisoned-first initial snapshot (no prior decodable put -> entity.kind === "generic").
    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "poisoned",
        bucket: "ENTITY_STATES",
        key: poisonedKey,
        revision: 1,
        error: "corrupt msgpack triple",
      }),
    );
    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: 1,
      }),
    );

    expect(skgStore.getEntity(poisonedKey)?.kind).toBe("generic");
    expect(skgStore.vehicles).toHaveLength(0);
    expect(skgStore.commandableVehicles).toHaveLength(0);
    expect(skgStore.getCommandableVehicle(poisonedKey)).toBeNull();

    const poisonedSummary = summarizeFleetFaults(skgStore.entities.values());
    expect(poisonedSummary).toEqual({
      totalVehicles: 1,
      faultedCount: 1,
      errorCount: 1,
      warningCount: 0,
      firstFaultEntityId: poisonedKey,
      firstFaultLabel: "UXS #2 · POISONED",
    });

    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);
    const app = mount(WorkspaceShell, {
      target: hostEl,
      props: { telemetryStore, skgStore, viewportStore },
    });
    flushSync();

    try {
      expect(
        hostEl.querySelector('[data-testid="fleet-nominal-badge"]'),
      ).toBeNull();
      const faultBtn = hostEl.querySelector(
        '[data-testid="fleet-fault-badge"]',
      ) as HTMLButtonElement;
      expect(faultBtn?.textContent).toContain("1 FLEET FAULT");
      expect(faultBtn?.textContent).toContain("UXS #2 · POISONED");

      // Clicking the badge selects the poisoned-first record while keeping Pilot & Bench non-commandable.
      faultBtn.click();
      flushSync();
      expect(viewportStore.selectedEntityId).toBe(poisonedKey);
      expect(viewportStore.selectedCommandableVehicle).toBeNull();
      expect(
        hostEl.querySelector('[data-testid="poisoned-badge"]')?.textContent,
      ).toContain("POISONED: corrupt msgpack triple");
      expect(
        hostEl.querySelector('[data-testid="authority-badge"]'),
      ).toBeNull();

      viewportStore.setWorkspace("pilot");
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="pilot-guarded-actions"]'),
      ).toBeNull();
      expect(
        hostEl.querySelector('[data-testid="pilot-poisoned-guard"]')
          ?.textContent,
      ).toContain("POISONED ENTITY");

      viewportStore.setWorkspace("bench");
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="bench-tuning-withheld"]')
          ?.textContent,
      ).toContain("UXS #2 is POISONED");
      expect(hostEl.querySelectorAll('input[type="range"]')).toHaveLength(0);

      // 2. Replacement by a healthy put upgrades UXS #2 and clears the fleet fault to FLEET NOMINAL (1).
      const healthyRover2 = buildVehicleStoredPayload(2, {
        "uxs.domain.kind": "rover",
        "uxs.authority.state": "companion-autonomous",
        "uxs.health.armed": true,
      });
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: poisonedKey,
          revision: 2,
          payload: healthyRover2,
        }),
      );
      flushSync();

      expect(skgStore.commandableVehicles).toHaveLength(1);
      expect(
        hostEl.querySelector('[data-testid="fleet-fault-badge"]'),
      ).toBeNull();
      expect(
        hostEl.querySelector('[data-testid="fleet-nominal-badge"]')
          ?.textContent,
      ).toContain("FLEET NOMINAL (1)");

      // 3. UXS #1 recovers to P2 with nonzero historical failsafes=1 & crcErrors=2 while UXS #2 enters P4.
      const recoveredQuad1 = buildVehicleStoredPayload(1, {
        "uxs.domain.kind": "quadcopter",
        "uxs.authority.state": "companion-teleop",
        "uxs.health.armed": true,
        "uxs.health.failsafes": 1,
        "uxs.health.crcerrors": 2,
      });
      const failsafeRover2 = buildVehicleStoredPayload(2, {
        "uxs.domain.kind": "rover",
        "uxs.authority.state": "mcu-failsafe",
        "uxs.health.failsafes": 1,
      });
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: recoveredQuad1.id,
          revision: 3,
          payload: recoveredQuad1,
        }),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: failsafeRover2.id,
          revision: 4,
          payload: failsafeRover2,
        }),
      );
      flushSync();

      const postRecoverySummary = summarizeFleetFaults(
        skgStore.entities.values(),
      );
      expect(postRecoverySummary).toEqual({
        totalVehicles: 2,
        faultedCount: 1,
        errorCount: 1,
        warningCount: 0,
        firstFaultEntityId: failsafeRover2.id,
        firstFaultLabel: "UXS #2 · P4",
      });

      // Selecting UXS #1 in Bench still retains cumulative failsafes=1 and crcErrors=2 in bench-health-strip,
      // while the topbar badge jumps to UXS #2 · P4 rather than UXS #1 · P2!
      viewportStore.selectEntity(recoveredQuad1.id);
      flushSync();
      const benchStrip = hostEl.querySelector(
        '[data-testid="bench-health-strip"]',
      );
      expect(
        benchStrip?.querySelector('[data-chip-key="failsafes"]')?.textContent,
      ).toContain("1");
      expect(
        benchStrip?.querySelector('[data-chip-key="crc_errors"]')?.textContent,
      ).toContain("2");

      const activeBadge = hostEl.querySelector(
        '[data-testid="fleet-fault-badge"]',
      ) as HTMLButtonElement;
      expect(activeBadge.textContent).toContain("1 FLEET FAULT");
      expect(activeBadge.textContent).toContain("UXS #2 · P4");
      activeBadge.click();
      flushSync();
      expect(viewportStore.selectedEntityId).toBe(failsafeRover2.id);
    } finally {
      unmount(app);
      hostEl.remove();
      skgStore.disconnect();
    }
  });

  // spec: cop-ui / Task-modal 4-workspace shell, invariant safety topbar, and Fleet Filmstrip
  it("mounts +page.svelte and maps every displayed filmstrip shortcut key to the same entity ID and URL hash when poisoned-first ownship vehicles are present", () => {
    const sockets: MockWebSocket[] = [];
    class StubWebSocket extends MockWebSocket {}
    const FakeWebSocketCtor = function (url: string | URL) {
      const sock = new StubWebSocket(String(url));
      sockets.push(sock);
      return sock;
    } as unknown as typeof WebSocket;
    vi.stubGlobal("WebSocket", FakeWebSocketCtor);

    const originalHash = window.location.hash;
    window.history.replaceState(
      null,
      "",
      `${window.location.pathname}${window.location.search}`,
    );

    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);
    let app: ReturnType<typeof mount> | undefined;

    try {
      app = mount(Page, { target: hostEl });
      flushSync();

      const skgSocket = sockets.find((sock) => sock.url.includes("/ws/graph"));
      expect(skgSocket).toBeDefined();
      skgSocket!.serverOpen();

      const poisonedFirstId = "boxbotix.local.robotics.uxs.vehicle.1";
      const healthySecond = buildVehicleStoredPayload(2, {
        "uxs.domain.kind": "rover",
        "dc.terms.title": "Rover Two",
      });
      const contactThirdId = "boxbotix.local.tak.cop.contact.alpha";

      skgSocket!.serverMessage(
        JSON.stringify({
          type: "poisoned",
          bucket: "ENTITY_STATES",
          key: poisonedFirstId,
          revision: 1,
          error: "corrupt first ownship payload",
        }),
      );
      skgSocket!.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: healthySecond.id,
          revision: 2,
          payload: healthySecond,
        }),
      );
      skgSocket!.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: contactThirdId,
          revision: 3,
          payload: {
            id: contactThirdId,
            triples: [
              {
                subject: contactThirdId,
                predicate: "dc.terms.title",
                object: "Alpha Buoy",
                source: "ais",
                timestamp: "2030-01-15T12:00:00Z",
                confidence: 1,
              },
              {
                subject: contactThirdId,
                predicate: "cop.contact.source",
                object: "ais-coastal",
                source: "ais",
                timestamp: "2030-01-15T12:00:00Z",
                confidence: 1,
              },
              {
                subject: contactThirdId,
                predicate: "geo.location.latitude",
                object: 37.801,
                source: "ais",
                timestamp: "2030-01-15T12:00:00Z",
                confidence: 1,
              },
              {
                subject: contactThirdId,
                predicate: "geo.location.longitude",
                object: -122.405,
                source: "ais",
                timestamp: "2030-01-15T12:00:00Z",
                confidence: 1,
              },
            ],
          },
        }),
      );
      skgSocket!.serverMessage(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 3,
        }),
      );
      flushSync();

      const cards = Array.from(
        hostEl.querySelectorAll<HTMLButtonElement>(
          '[data-testid="filmstrip-item"]',
        ),
      );
      expect(
        cards.map((card) => ({
          key: card.querySelector(".shortcut-key")?.textContent?.trim(),
          entityId: card.getAttribute("data-entity-id"),
        })),
      ).toEqual([
        { key: "1", entityId: poisonedFirstId },
        { key: "2", entityId: healthySecond.id },
        { key: "3", entityId: contactThirdId },
      ]);

      // Press each card's displayed shortcut key (3 -> 1 -> 2) on window and verify
      // both the active selected card and window.location.hash match that card's entity ID.
      for (const card of [cards[2]!, cards[0]!, cards[1]!]) {
        const displayedKey = card
          .querySelector(".shortcut-key")
          ?.textContent?.trim();
        const cardEntityId = card.getAttribute("data-entity-id");
        expect(displayedKey).toBeTruthy();
        expect(cardEntityId).toBeTruthy();

        const keyEv = new KeyboardEvent("keydown", {
          key: displayedKey!,
          bubbles: true,
          cancelable: true,
        });
        window.dispatchEvent(keyEv);
        flushSync();
        expect(keyEv.defaultPrevented).toBe(true);

        const activeCards = hostEl.querySelectorAll<HTMLButtonElement>(
          '[data-testid="filmstrip-item"][aria-pressed="true"]',
        );
        expect(activeCards).toHaveLength(1);
        expect(activeCards[0]?.getAttribute("data-entity-id")).toBe(
          cardEntityId,
        );

        const hashParams = new URLSearchParams(
          window.location.hash.replace(/^#/, ""),
        );
        expect(hashParams.get("sel")).toBe(cardEntityId);
      }

      // Opening Roster hides FleetFilmstrip while keeping canonical [1, 2, 3] membership, ordering, and count (including poisoned-first row 1)!
      const rosterToggle = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="cop-roster-toggle"]',
      )!;
      expect(rosterToggle.textContent).toContain("Roster (3)");
      rosterToggle.click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="fleet-filmstrip"]'),
      ).toBeNull();
      const rosterRows = Array.from(
        hostEl.querySelectorAll<HTMLButtonElement>(
          '[data-testid="cop-roster-vehicle"], [data-testid="cop-roster-contact"]',
        ),
      );
      expect(
        rosterRows.map((row) => ({
          key: row.querySelector("kbd")?.textContent?.trim(),
          entityId: row.getAttribute("data-entity-id"),
          poisoned: row.getAttribute("data-poisoned"),
        })),
      ).toEqual([
        { key: "1", entityId: poisonedFirstId, poisoned: "true" },
        { key: "2", entityId: healthySecond.id, poisoned: null },
        { key: "3", entityId: contactThirdId, poisoned: null },
      ]);
      expect(rosterRows[0]?.textContent).toContain("POISONED");
      rosterRows[0]!.click();
      flushSync();
      expect(
        new URLSearchParams(window.location.hash.replace(/^#/, "")).get("sel"),
      ).toBe(poisonedFirstId);
    } finally {
      if (app) {
        unmount(app);
      }
      hostEl.remove();
      window.history.replaceState(
        null,
        "",
        `${window.location.pathname}${window.location.search}${originalHash}`,
      );
      vi.unstubAllGlobals();
    }
  });

  // spec: cop-ui / Fleet health readiness, per-vehicle observation freshness, and last-known fault retention
  // spec: cop-ui / Task-modal 4-workspace shell, invariant safety topbar, and Fleet Filmstrip
  // spec: cop-ui / Primary attitude HUD, 4-state ControlAuthority banner, and external contact UI isolation
  it("gates FLEET NOMINAL on connected+synced Fleet data and fresh non-empty vehicles, ticks 1 Hz LAST KNOWN staleness without WebSocket messages, standardizes ARMED/DISARMED, and retains stale faults across link loss and snapshot replay (#39)", () => {
    vi.useFakeTimers();
    const startMs = Date.parse("2026-11-25T12:00:00.000Z");
    vi.setSystemTime(startMs);

    const ws1Rig = new MockWebSocketRig();
    const ws2Rig = new MockWebSocketRig();
    const telemetryStore = createTelemetryStore({
      url: "ws://127.0.0.1:8081/ws",
      createSocket: ws1Rig.createSocket,
      now: () => Date.now(),
    });
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8082/ws",
      createSocket: ws2Rig.createSocket,
      now: () => Date.now(),
    });
    const viewportStore = createViewportStore({ skgStore });

    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);
    const app = mount(WorkspaceShell, {
      target: hostEl,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        now: () => Date.now(),
      },
    });
    flushSync();

    try {
      // 1a. Initial disconnected state (before connect()): never claims FLEET NOMINAL.
      expect(
        hostEl.querySelector('[data-testid="stream-pill-telemetry"]')
          ?.textContent,
      ).toContain("Telemetry:");
      expect(
        hostEl.querySelector('[data-testid="stream-pill-fleet"]')?.textContent,
      ).toContain("Fleet data:");
      expect(
        hostEl.querySelector('[data-testid="fleet-nominal-badge"]'),
      ).toBeNull();
      expect(
        hostEl.querySelector('[data-testid="fleet-health-badge"]')?.textContent,
      ).toContain("FLEET DATA UNAVAILABLE");

      // 1b. Connecting pre-sync -> AWAITING FLEET DATA…
      telemetryStore.connect();
      skgStore.connect();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="fleet-nominal-badge"]'),
      ).toBeNull();
      expect(
        hostEl.querySelector('[data-testid="fleet-health-badge"]')?.textContent,
      ).toContain("AWAITING FLEET DATA");

      // 1c. Handshake drop before ENTITY_STATES sync -> RECONNECTING FLEET DATA…
      ws1Rig.latest.serverDrop(1006);
      ws2Rig.latest.serverDrop(1006);
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="fleet-nominal-badge"]'),
      ).toBeNull();
      expect(
        hostEl.querySelector('[data-testid="fleet-health-badge"]')?.textContent,
      ).toContain("RECONNECTING FLEET DATA");
      expect(hostEl.textContent).not.toContain("FLEET NOMINAL");

      // Open COP Exceptions solo tab to verify readiness-aware empty copy.
      (
        hostEl.querySelector(
          '[data-testid="cop-solo-tab-alerts"]',
        ) as HTMLButtonElement
      ).click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="cop-exceptions-empty"]')
          ?.textContent,
      ).toContain("Waiting for initial Fleet data sync");

      // 2. Reconnect both streams & sync with 0 ownship vehicles + 1 external contact -> No vehicles detected.
      telemetryStore.connect();
      skgStore.connect();
      ws1Rig.latest.serverOpen();
      ws2Rig.latest.serverOpen();
      const contactId = "boxbotix.local.tak.cop.vessel.bravo";
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: contactId,
          revision: 1,
          payload: {
            id: contactId,
            triples: [
              {
                subject: contactId,
                predicate: "dc.terms.title",
                object: "Bravo Buoy",
                source: "ais",
                timestamp: new Date(Date.now()).toISOString(),
                confidence: 1,
              },
              {
                subject: contactId,
                predicate: "cop.contact.source",
                object: "ais",
                source: "ais",
                timestamp: new Date(Date.now()).toISOString(),
                confidence: 1,
              },
            ],
          },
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

      expect(
        hostEl.querySelector('[data-testid="fleet-nominal-badge"]'),
      ).toBeNull();
      expect(
        hostEl
          .querySelector('[data-testid="fleet-health-badge"]')
          ?.getAttribute("data-fleet-state"),
      ).toBe("empty");
      expect(
        hostEl.querySelector('[data-testid="stream-pill-telemetry"]')
          ?.textContent,
      ).toContain("Telemetry: Connected · waiting for vehicles");
      expect(
        hostEl.querySelector('[data-testid="fleet-health-badge"]')?.textContent,
      ).toContain("Connected · waiting for vehicles");
      expect(
        hostEl.querySelector('[data-testid="cop-exceptions-empty"]')
          ?.textContent,
      ).toContain("Connected · waiting for vehicles.");

      // 3. Ingest two live fault-free vehicles: Quad #1 (sitl-local, ARMED) + Boat #2 (mesh-supervisory, DISARMED).
      const quad1 = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.health.crcerrors": 0,
        },
        { observedAt: new Date(Date.now()).toISOString() },
      );
      const boat2 = buildVehicleStoredPayload(
        2,
        {
          "uxs.domain.kind": "surface-boat",
          "uxs.authority.state": "companion-autonomous",
          "uxs.link.tier": "mesh-supervisory",
          "uxs.health.armed": false,
          "uxs.health.crcerrors": 0,
        },
        { observedAt: new Date(Date.now()).toISOString() },
      );
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: quad1.id,
          revision: 2,
          payload: quad1,
        }),
      );
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: boat2.id,
          revision: 3,
          payload: boat2,
        }),
      );
      flushSync();

      expect(
        hostEl.querySelector('[data-testid="fleet-nominal-badge"]')
          ?.textContent,
      ).toContain("FLEET NOMINAL (2)");
      viewportStore.selectEntity(quad1.id);
      flushSync();
      const armedBadge = hostEl.querySelector('[data-testid="armed-badge"]');
      expect(armedBadge?.textContent?.trim()).toBe("ARMED");
      expect(armedBadge?.className).toContain("severity-success");

      // Explicit ARMED / DISARMED across filmstrip & roster (never "SAFE").
      const filmstripText =
        hostEl.querySelector('[data-testid="fleet-filmstrip"]')?.textContent ??
        "";
      expect(filmstripText).toContain("ARMED");
      expect(filmstripText).toContain("DISARMED");
      expect(filmstripText).not.toContain("SAFE");
      const rosterText =
        hostEl.querySelector('[data-testid="cop-roster"]')?.textContent ?? "";
      expect(rosterText).toContain("ARMED");
      expect(rosterText).toContain("DISARMED");
      expect(rosterText).not.toContain("SAFE");

      // 4. Partial stream degradation: Telemetry (WS #1) drops while Fleet data (WS #2) remains connected+synced & fresh.
      ws1Rig.latest.serverDrop(1006);
      flushSync();
      expect(
        hostEl
          .querySelector('[data-testid="stream-pill-telemetry"]')
          ?.getAttribute("data-tone"),
      ).toBe("degraded");
      expect(
        hostEl
          .querySelector('[data-testid="stream-pill-fleet"]')
          ?.getAttribute("data-tone"),
      ).toBe("connected");
      expect(
        hostEl.querySelector('[data-testid="fleet-nominal-badge"]')
          ?.textContent,
      ).toContain("FLEET NOMINAL (2)");

      // Reconnect WS #1 before advancing timers so backoff doesn't interfere.
      telemetryStore.connect();
      ws1Rig.latest.serverOpen();
      flushSync();

      // 5. Silent vehicle + 1 Hz shell clock (+5_000 ms with ZERO new WebSocket messages!):
      // Quad #1 (4_000 ms sitl-local threshold) turns stale while Boat #2 (11_000 ms mesh-supervisory) stays fresh.
      vi.advanceTimersByTime(5_000);
      flushSync();

      expect(
        hostEl.querySelector('[data-testid="fleet-nominal-badge"]'),
      ).toBeNull();
      const stalePill = hostEl.querySelector(
        '[data-testid="fleet-health-badge"]',
      );
      expect(stalePill?.getAttribute("data-fleet-state")).toBe("stale");
      expect(stalePill?.textContent).toContain("FLEET STALE (1/2 LAST KNOWN");
      expect(stalePill?.textContent).toContain("5s ago");

      // Stale fault-free ARMED vehicle withholds safety green (severity-warning) and surfaces LAST KNOWN badge.
      const staleArmedBadge = hostEl.querySelector(
        '[data-testid="armed-badge"]',
      );
      expect(staleArmedBadge?.className).toContain("severity-warning");
      expect(staleArmedBadge?.className).not.toContain("severity-success");
      expect(
        hostEl.querySelector('[data-testid="vehicle-freshness-badge"]')
          ?.textContent,
      ).toContain("LAST KNOWN · 5s ago");

      // Switch COP solo tab back to Summary & Pilot workspace to verify LAST KNOWN propagation + 1 Hz age tick.
      (
        hostEl.querySelector(
          '[data-testid="cop-solo-tab-summary"]',
        ) as HTMLButtonElement
      ).click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="cop-summary-freshness"]')
          ?.textContent,
      ).toContain("LAST KNOWN · 5s ago");

      vi.advanceTimersByTime(1_000);
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="vehicle-freshness-badge"]')
          ?.textContent,
      ).toContain("LAST KNOWN · 6s ago");

      viewportStore.setWorkspace("pilot");
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="pilot-freshness-chip"]')
          ?.textContent,
      ).toContain("LAST KNOWN · 6s ago");
      viewportStore.setWorkspace("cop");
      flushSync();

      // 6. Active P4 fault retained across WS #1 link_lost + WS #2 disconnect + unchanged snapshot replay (#29).
      const faultObsIso = new Date(Date.now()).toISOString();
      const quad1P4 = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "mcu-failsafe",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.health.failsafes": 1,
        },
        { observedAt: faultObsIso },
      );
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: quad1.id,
          revision: 4,
          payload: quad1P4,
        }),
      );
      flushSync();

      const liveFaultBadge = hostEl.querySelector(
        '[data-testid="fleet-fault-badge"]',
      );
      expect(liveFaultBadge?.textContent).toContain("1 FLEET FAULT");
      expect(liveFaultBadge?.getAttribute("data-stale-fault")).toBe("false");

      // Advance +3_000 ms, emit WS #1 link_lost for sysid 1, and drop WS #2.
      vi.advanceTimersByTime(3_000);
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.1",
          timestamp: Date.now(),
          payload: {
            sysid: 1,
            entity_id: quad1.id,
            domain: "quadcopter",
            seq: 9,
            msg_id: 1,
            kind: "link_lost",
            reasons: ["link_timeout"],
            armed: true,
            authority: "mcu-failsafe",
            companion_mode: "teleop-velocity",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: false,
              companion_trunk_healthy: false,
            },
            failsafes: 1,
            timestamp: Date.now(),
          },
        }),
      );
      ws2Rig.latest.serverDrop(1006);
      flushSync();
      expect(telemetryStore.malformedFrameCount).toBe(0);

      const staleFaultBadge = hostEl.querySelector(
        '[data-testid="fleet-fault-badge"]',
      );
      expect(staleFaultBadge?.textContent).toContain("1 FLEET FAULT");
      expect(staleFaultBadge?.textContent).toContain("LAST KNOWN");
      expect(staleFaultBadge?.getAttribute("data-stale-fault")).toBe("true");

      (
        hostEl.querySelector(
          '[data-testid="cop-solo-tab-alerts"]',
        ) as HTMLButtonElement
      ).click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="cop-exception-stale"]')
          ?.textContent,
      ).toContain("LAST KNOWN");

      // Reconnect WS #2 + replay unchanged frozen faultObsIso snapshot (#29) + synced -> still LAST KNOWN!
      vi.advanceTimersByTime(5_000);
      skgStore.connect();
      ws2Rig.latest.serverOpen();
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: quad1.id,
          revision: 4,
          payload: quad1P4,
        }),
      );
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: boat2.id,
          revision: 3,
          payload: boat2,
        }),
      );
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 4,
        }),
      );
      flushSync();

      expect(
        hostEl
          .querySelector('[data-testid="fleet-fault-badge"]')
          ?.getAttribute("data-stale-fault"),
      ).toBe("true");

      // Fresh recovery put with advancing observedAt restores live FLEET NOMINAL (2)!
      const freshIso = new Date(Date.now()).toISOString();
      const recoveredQuad1 = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.health.failsafes": 1,
        },
        { observedAt: freshIso },
      );
      const refreshedBoat2 = buildVehicleStoredPayload(
        2,
        {
          "uxs.domain.kind": "surface-boat",
          "uxs.authority.state": "companion-autonomous",
          "uxs.link.tier": "mesh-supervisory",
          "uxs.health.armed": false,
        },
        { observedAt: freshIso },
      );
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: quad1.id,
          revision: 5,
          payload: recoveredQuad1,
        }),
      );
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: boat2.id,
          revision: 6,
          payload: refreshedBoat2,
        }),
      );
      flushSync();

      expect(
        hostEl.querySelector('[data-testid="fleet-fault-badge"]'),
      ).toBeNull();
      expect(
        hostEl.querySelector('[data-testid="fleet-nominal-badge"]')
          ?.textContent,
      ).toContain("FLEET NOMINAL (2)");
      expect(
        hostEl.querySelector('[data-testid="vehicle-freshness-badge"]'),
      ).toBeNull();

      // 8. Poisoned-first ownship vehicle with WS #2 open across 60s silence:
      // fault remains visible with LAST KNOWN qualifier across topbar summary, banner,
      // COP Summary & Exceptions, Pilot, and filmstrip, keeping unknown observation age
      // strictly distinct from elapsed decode-error time.
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "delete",
          bucket: "ENTITY_STATES",
          key: quad1.id,
          revision: 7,
        }),
      );
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "delete",
          bucket: "ENTITY_STATES",
          key: boat2.id,
          revision: 8,
        }),
      );
      const poisonedOnlyId = "boxbotix.local.robotics.uxs.vehicle.3";
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "poisoned",
          bucket: "ENTITY_STATES",
          key: poisonedOnlyId,
          revision: 9,
          error: "corrupt uxs triple",
        }),
      );
      flushSync();

      vi.advanceTimersByTime(60_000);
      flushSync();

      const poisonedFaultBadge = hostEl.querySelector(
        '[data-testid="fleet-fault-badge"]',
      ) as HTMLButtonElement;
      expect(poisonedFaultBadge?.getAttribute("data-stale-fault")).toBe("true");
      expect(poisonedFaultBadge?.textContent?.trim()).toBe(
        "! 1 FLEET FAULT (UXS #3 · POISONED) · LAST KNOWN",
      );

      poisonedFaultBadge.click();
      flushSync();

      expect(
        hostEl.querySelector('[data-testid="poisoned-badge"]')?.textContent,
      ).toContain("POISONED: corrupt uxs triple");
      expect(
        hostEl.querySelector('[data-testid="vehicle-freshness-badge"]')
          ?.textContent,
      ).toContain("LAST KNOWN · age unknown (decode error 1m 0s ago)");

      viewportStore.setWorkspace("cop");
      flushSync();
      (
        hostEl.querySelector(
          '[data-testid="cop-solo-tab-summary"]',
        ) as HTMLButtonElement
      ).click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="cop-summary-freshness"]')
          ?.textContent,
      ).toContain("LAST KNOWN · age unknown (decode error 1m 0s ago)");

      (
        hostEl.querySelector(
          '[data-testid="cop-solo-tab-alerts"]',
        ) as HTMLButtonElement
      ).click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="cop-exception-stale"]')
          ?.textContent,
      ).toContain("LAST KNOWN · age unknown (decode error 1m 0s ago)");

      viewportStore.setWorkspace("pilot");
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="pilot-freshness-chip"]')
          ?.textContent,
      ).toContain("LAST KNOWN · age unknown (decode error 1m 0s ago)");

      const poisonedCard = hostEl.querySelector(
        `[data-testid="filmstrip-item"][data-entity-id="${poisonedOnlyId}"]`,
      );
      expect(poisonedCard?.getAttribute("data-stale")).toBe("true");
      expect(poisonedCard?.textContent).toContain(
        "#3 · POISONED · LAST KNOWN (age unknown · decode error 1m 0s ago)",
      );
    } finally {
      unmount(app);
      hostEl.remove();
      telemetryStore.disconnect();
      skgStore.disconnect();
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Conventional keyboard traversal, WAI-ARIA tablist navigation, focus management, and character-key shortcut gating
  it("enforces WAI-ARIA roving tablist/tabpanel links, unmounted-child focus recovery, aria-current workspace focus targets, and synchronized character-shortcut disablement (#41)", () => {
    const skgStore = createSkgStore();
    const telemetryStore = createTelemetryStore();
    const quad1 = buildVehicleStoredPayload(1, {
      "uxs.domain.kind": "quadcopter",
      "dc.terms.title": "Hawk 1",
    });
    const faultedRover = buildVehicleStoredPayload(2, {
      "uxs.domain.kind": "rover",
      "dc.terms.title": "Badger 2",
      "uxs.authority.state": "mcu-failsafe",
    });

    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: quad1.id,
        revision: 1,
        payload: quad1,
      }),
    );
    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: faultedRover.id,
        revision: 2,
        payload: faultedRover,
      }),
    );
    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: 2,
      }),
    );

    const storageMap = new Map<string, string>();
    const viewportStore = createViewportStore({
      skgStore,
      storage: {
        getItem: (key) => storageMap.get(key) ?? null,
        setItem: (key, val) => {
          storageMap.set(key, val);
        },
      },
    });
    viewportStore.selectEntity(quad1.id);

    const mockGraphql: GraphQLClient = {
      endpoint: "/graph-gateway/graphql",
      entity: vi.fn(),
      entitiesByPrefix: vi.fn(),
      entitiesByPredicate: vi.fn(),
      pathSearch: vi.fn().mockResolvedValue({
        data: { entities: [], paths: [], truncated: false },
        damagedEntities: 0,
      }),
    };
    const mockSearch = createGraphSearchClient({
      fetchImpl: (async () =>
        new Response(
          JSON.stringify({
            entities: [],
            communitySummaries: [],
            relationships: [],
            count: 0,
            durationMs: 1,
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        )) as typeof fetch,
    });

    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);

    const onKeyDown = (ev: KeyboardEvent): void => {
      handleViewportHotkey(
        {
          key: ev.key,
          ctrlKey: ev.ctrlKey,
          metaKey: ev.metaKey,
          altKey: ev.altKey,
          shiftKey: ev.shiftKey,
          repeat: ev.repeat,
          defaultPrevented: ev.defaultPrevented,
          target: ev.target as HTMLElement | null,
          preventDefault: () => ev.preventDefault(),
        },
        viewportStore,
        undefined,
        [quad1.id, faultedRover.id],
      );
    };
    window.addEventListener("keydown", onKeyDown);

    const app = mount(WorkspaceShell, {
      target: hostEl,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        graphqlClient: mockGraphql,
        searchClient: mockSearch,
      },
    });
    flushSync();

    try {
      // 1. Active workspace nav button exposes aria-current="page" exclusively.
      const copNavBtn = hostEl.querySelector(
        '[data-testid="workspace-tab-cop"]',
      ) as HTMLButtonElement;
      const pilotNavBtn = hostEl.querySelector(
        '[data-testid="workspace-tab-pilot"]',
      ) as HTMLButtonElement;
      const benchNavBtn = hostEl.querySelector(
        '[data-testid="workspace-tab-bench"]',
      ) as HTMLButtonElement;
      const cortexNavBtn = hostEl.querySelector(
        '[data-testid="workspace-tab-cortex"]',
      ) as HTMLButtonElement;
      expect(copNavBtn.getAttribute("aria-current")).toBe("page");
      expect(pilotNavBtn.getAttribute("aria-current")).toBeNull();
      expect(benchNavBtn.getAttribute("aria-current")).toBeNull();
      expect(cortexNavBtn.getAttribute("aria-current")).toBeNull();

      // 2. Fleet inspector tablist enforces single Tab stop (roving tabindex 0/-1), panel links, and arrow/Home/End navigation.
      const summaryTab = hostEl.querySelector(
        '[data-testid="cop-solo-tab-summary"]',
      ) as HTMLButtonElement;
      const alertsTab = hostEl.querySelector(
        '[data-testid="cop-solo-tab-alerts"]',
      ) as HTMLButtonElement;
      const skgTab = hostEl.querySelector(
        '[data-testid="cop-solo-tab-skg"]',
      ) as HTMLButtonElement;

      const tabs = [summaryTab, alertsTab, skgTab];
      const assertPanelLinkageAndSingleExposed = (expectedPanelId: string) => {
        const resolved = tabs.map((tab) => {
          const controlsId = tab.getAttribute("aria-controls");
          expect(controlsId).toBeTruthy();
          const panel = document.getElementById(controlsId!);
          expect(panel).not.toBeNull();
          expect(panel?.getAttribute("role")).toBe("tabpanel");
          expect(panel?.getAttribute("aria-labelledby")).toBe(tab.id);
          return panel as HTMLElement;
        });
        const exposed = resolved.filter((panel) => !panel.hidden);
        expect(exposed.map((panel) => panel.id)).toEqual([expectedPanelId]);
        for (const hiddenPanel of resolved.filter((panel) => panel.hidden)) {
          expect(hiddenPanel.children.length).toBe(0);
          expect(hiddenPanel.getAttribute("tabindex")).toBeNull();
        }
      };

      expect(summaryTab.getAttribute("tabindex")).toBe("0");
      expect(alertsTab.getAttribute("tabindex")).toBe("-1");
      expect(skgTab.getAttribute("tabindex")).toBe("-1");
      assertPanelLinkageAndSingleExposed("cop-solo-panel-summary");
      const summaryPanel = document.getElementById("cop-solo-panel-summary")!;
      const alertsPanel = document.getElementById("cop-solo-panel-alerts")!;
      const skgPanel = document.getElementById("cop-solo-panel-skg")!;
      // Selected quad1 supplies .jump-btn controls inside Summary -> panel itself omits tabindex.
      expect(summaryPanel.getAttribute("tabindex")).toBeNull();

      summaryTab.focus();
      summaryTab.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "ArrowRight",
          bubbles: true,
          cancelable: true,
        }),
      );
      flushSync();
      expect(document.activeElement).toBe(alertsTab);
      expect(alertsTab.getAttribute("aria-selected")).toBe("true");
      expect(alertsTab.getAttribute("tabindex")).toBe("0");
      expect(summaryTab.getAttribute("tabindex")).toBe("-1");
      assertPanelLinkageAndSingleExposed("cop-solo-panel-alerts");
      expect(alertsPanel.getAttribute("tabindex")).toBeNull();

      // ArrowRight -> skg; ArrowRight -> wraps to summary; ArrowLeft -> wraps to skg; Home -> summary; End -> skg.
      alertsTab.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "ArrowRight",
          bubbles: true,
          cancelable: true,
        }),
      );
      flushSync();
      expect(document.activeElement).toBe(skgTab);
      expect(skgTab.getAttribute("aria-selected")).toBe("true");
      assertPanelLinkageAndSingleExposed("cop-solo-panel-skg");
      expect(skgPanel.getAttribute("tabindex")).toBeNull();

      skgTab.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "ArrowRight",
          bubbles: true,
          cancelable: true,
        }),
      );
      flushSync();
      expect(document.activeElement).toBe(summaryTab);
      assertPanelLinkageAndSingleExposed("cop-solo-panel-summary");

      summaryTab.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "ArrowLeft",
          bubbles: true,
          cancelable: true,
        }),
      );
      flushSync();
      expect(document.activeElement).toBe(skgTab);
      assertPanelLinkageAndSingleExposed("cop-solo-panel-skg");

      skgTab.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Home",
          bubbles: true,
          cancelable: true,
        }),
      );
      flushSync();
      expect(document.activeElement).toBe(summaryTab);
      assertPanelLinkageAndSingleExposed("cop-solo-panel-summary");

      summaryTab.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "End",
          bubbles: true,
          cancelable: true,
        }),
      );
      flushSync();
      expect(document.activeElement).toBe(skgTab);
      assertPanelLinkageAndSingleExposed("cop-solo-panel-skg");

      // 3. Panel focus recovery and read-only tabpanel tab stop (tabindex="0") when no focusable children exist.
      summaryTab.click();
      flushSync();
      const jumpPilotBtn = Array.from(
        hostEl.querySelectorAll<HTMLButtonElement>(".jump-btn"),
      ).find((btn) => btn.textContent?.includes("Vehicle"));
      expect(jumpPilotBtn).toBeDefined();
      jumpPilotBtn!.focus();
      expect(document.activeElement).toBe(jumpPilotBtn);

      // Deselecting entity unmounts jump buttons -> focus recovers to active summary tab, and read-only summary panel becomes tabindex="0".
      viewportStore.selectEntity(null);
      flushSync();
      expect(document.activeElement).toBe(summaryTab);
      expect(summaryPanel.getAttribute("tabindex")).toBe("0");

      // Switch to alerts tab, focus faultedRover's exception button, then resolve fault -> focus recovers to alerts tab and alerts panel becomes tabindex="0".
      alertsTab.click();
      flushSync();
      expect(alertsPanel.getAttribute("tabindex")).toBeNull();
      const exceptionBtn = hostEl.querySelector(
        ".exception-select",
      ) as HTMLButtonElement;
      expect(exceptionBtn).not.toBeNull();
      exceptionBtn.focus();
      expect(document.activeElement).toBe(exceptionBtn);

      const clearedRover = buildVehicleStoredPayload(2, {
        "uxs.domain.kind": "rover",
        "dc.terms.title": "Badger 2",
        "uxs.authority.state": "companion-teleop",
      });
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: clearedRover.id,
          revision: 3,
          payload: clearedRover,
        }),
      );
      flushSync();
      expect(hostEl.querySelector(".exception-select")).toBeNull();
      expect(document.activeElement).toBe(alertsTab);
      expect(alertsPanel.getAttribute("tabindex")).toBe("0");

      // SKG panel with no selected entity also exposes tabindex="0" as a read-only tab stop.
      skgTab.click();
      flushSync();
      expect(skgPanel.getAttribute("tabindex")).toBe("0");

      // Focusing read-only summary panel and then selecting quad1 (mounting focusable buttons and removing panel tabindex) recovers focus cleanly to summaryTab.
      summaryTab.click();
      flushSync();
      summaryPanel.focus();
      expect(document.activeElement).toBe(summaryPanel);
      viewportStore.selectEntity(quad1.id);
      flushSync();
      expect(summaryPanel.getAttribute("tabindex")).toBeNull();
      expect(document.activeElement).toBe(summaryTab);

      pilotNavBtn.focus();
      pilotNavBtn.click();
      flushSync();
      expect(viewportStore.workspace).toBe("pilot");
      expect(pilotNavBtn.getAttribute("aria-current")).toBe("page");
      expect(copNavBtn.getAttribute("aria-current")).toBeNull();
      expect(document.activeElement).toBe(pilotNavBtn);

      // Hotkey G back to Fleet focuses [data-workspace-stage="cop"].
      window.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "g",
          bubbles: true,
          cancelable: true,
        }),
      );
      flushSync();
      expect(viewportStore.workspace).toBe("cop");
      expect(document.activeElement).toBe(
        hostEl.querySelector('[data-workspace-stage="cop"]'),
      );

      // Unmounting cross-workspace .jump-btn click ("Diagnostics [B]") focuses [data-workspace-stage="bench"].
      const jumpBenchBtn = Array.from(
        hostEl.querySelectorAll<HTMLButtonElement>(".jump-btn"),
      ).find((btn) => btn.textContent?.includes("Diagnostics"));
      expect(jumpBenchBtn).toBeDefined();
      jumpBenchBtn!.focus();
      jumpBenchBtn!.click();
      flushSync();
      expect(viewportStore.workspace).toBe("bench");
      const benchStage = hostEl.querySelector('[data-workspace-stage="bench"]');
      expect(document.activeElement).toBe(benchStage);
      expect(
        hostEl
          .querySelector('[data-testid="bench-oscilloscope"]')
          ?.getAttribute("data-viewport-hotkey-scope"),
      ).toBeNull();

      // Hotkey K -> Analysis focuses [data-workspace-stage="cortex"] and exposes aria-pressed on tier buttons.
      window.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "k",
          bubbles: true,
          cancelable: true,
        }),
      );
      flushSync();
      expect(viewportStore.workspace).toBe("cortex");
      expect(document.activeElement).toBe(
        hostEl.querySelector('[data-workspace-stage="cortex"]'),
      );
      expect(
        hostEl
          .querySelector('[data-testid="cortex-tier-hybrid"]')
          ?.getAttribute("aria-pressed"),
      ).toBe("true");
      expect(
        hostEl
          .querySelector('[data-testid="cortex-tier-lexical"]')
          ?.getAttribute("aria-pressed"),
      ).toBe("false");

      // 5. Disabling character-only shortcuts hides <kbd>/[X] hints, blocks single-key hotkeys, and keeps Escape + pointer controls active.
      window.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "g",
          bubbles: true,
          cancelable: true,
        }),
      );
      flushSync();
      viewportStore.tetherEntity(quad1.id);
      flushSync();

      const shortcutsToggle = hostEl.querySelector(
        '[data-testid="character-shortcuts-toggle"]',
      ) as HTMLButtonElement;
      expect(shortcutsToggle.textContent).toContain("Shortcuts: On");
      expect(shortcutsToggle.getAttribute("aria-pressed")).toBe("true");
      expect(hostEl.querySelectorAll("kbd").length).toBeGreaterThan(0);

      const layersToggle = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="layers-view-toggle"]',
      )!;
      expect(layersToggle).not.toBeNull();
      expect(layersToggle.getAttribute("aria-expanded")).toBe("false");
      expect(layersToggle.getAttribute("aria-controls")).toBeTruthy();
      layersToggle.click();
      flushSync();
      expect(layersToggle.getAttribute("aria-expanded")).toBe("true");

      const declutterGroup = hostEl.querySelector(
        '[data-testid="declutter-group"]',
      ) as HTMLElement;
      expect(declutterGroup).not.toBeNull();
      const declutterDescIdOn = declutterGroup.getAttribute("aria-describedby");
      expect(declutterDescIdOn).toBeTruthy();
      expect(
        document.getElementById(declutterDescIdOn!)?.textContent?.trim(),
      ).toBe("Press H to cycle HUD declutter levels");
      const declutterButtons = Array.from(
        declutterGroup.querySelectorAll<HTMLButtonElement>("button.chip"),
      );
      expect(declutterButtons.map((b) => b.textContent?.trim())).toEqual([
        "All labels",
        "Key labels",
        "Minimal labels",
      ]);
      for (const btn of declutterButtons) {
        expect(btn.getAttribute("aria-keyshortcuts")).toBeNull();
        expect(btn.getAttribute("title")).toContain("(H cycles density)");
      }

      shortcutsToggle.click();
      flushSync();
      expect(shortcutsToggle.textContent).toContain("Shortcuts: Off");
      expect(shortcutsToggle.getAttribute("aria-pressed")).toBe("false");
      expect(storageMap.get(CHARACTER_SHORTCUTS_STORAGE_KEY)).toBe("false");
      expect(declutterGroup.getAttribute("aria-describedby")).toBeNull();
      expect(
        hostEl.querySelector('[data-testid="declutter-shortcut-hint"]'),
      ).toBeNull();
      for (const btn of declutterButtons) {
        expect(btn.getAttribute("title")).toBeTruthy();
        expect(btn.getAttribute("title")).not.toContain("H cycles");
      }

      // Zero <kbd> hints remain in topbar or filmstrip, and [D]/[B]/[K]/[T]/[C] suffixes & aria-keyshortcuts are removed.
      expect(hostEl.querySelectorAll("kbd").length).toBe(0);
      expect(copNavBtn.getAttribute("aria-keyshortcuts")).toBeNull();
      expect(
        hostEl
          .querySelector('[data-testid="lights-out-toggle"]')
          ?.getAttribute("aria-keyshortcuts"),
      ).toBeNull();
      const jumpTextsWhenOff = Array.from(
        hostEl.querySelectorAll(".jump-btn"),
      ).map((el) => el.textContent?.trim());
      expect(jumpTextsWhenOff).toEqual(["Vehicle", "Diagnostics", "Analysis"]);
      const chipTextsWhenOff = Array.from(
        hostEl.querySelectorAll('[data-testid="viewport-toolbar"] .chip'),
      ).map((el) => el.textContent?.trim());
      expect(chipTextsWhenOff).toContain("Tether");
      expect(chipTextsWhenOff).toContain("Chase");
      expect(chipTextsWhenOff).not.toContain("Tether [T]");
      expect(chipTextsWhenOff).not.toContain("Chase [C]");

      // Single-character hotkeys are ignored while disabled, whereas Escape untethers and pointer clicks still switch workspaces.
      for (const blockedKey of ["d", "b", "k", "l", "2", "t", "c", "h"]) {
        window.dispatchEvent(
          new KeyboardEvent("keydown", {
            key: blockedKey,
            bubbles: true,
            cancelable: true,
          }),
        );
      }
      flushSync();
      expect(viewportStore.workspace).toBe("cop");
      expect(viewportStore.lightsOut).toBe(false);
      expect(viewportStore.selectedEntityId).toBe(quad1.id);
      expect(viewportStore.tetheredEntityId).toBe(quad1.id);

      window.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Escape",
          bubbles: true,
          cancelable: true,
        }),
      );
      flushSync();
      expect(viewportStore.tetheredEntityId).toBeNull();

      pilotNavBtn.click();
      flushSync();
      expect(viewportStore.workspace).toBe("pilot");
      expect(
        hostEl.querySelector('[data-testid="pilot-layout-toggle"]')
          ?.textContent,
      ).not.toContain("[M]");

      // Re-enabling restores Shortcuts: On and <kbd>/[M] hints.
      shortcutsToggle.click();
      flushSync();
      expect(shortcutsToggle.textContent).toContain("Shortcuts: On");
      expect(
        hostEl.querySelector('[data-testid="pilot-layout-toggle"]')
          ?.textContent,
      ).toContain("[M]");
      expect(hostEl.querySelectorAll("kbd").length).toBeGreaterThan(0);
    } finally {
      window.removeEventListener("keydown", onKeyDown);
      unmount(app);
      hostEl.remove();
      telemetryStore.disconnect();
      skgStore.disconnect();
    }
  });

  // spec: cop-ui / Session-scoped Diagnostics parameter draft and Analysis investigation continuity across workspace switches
  it("preserves per-vehicle Diagnostics drafts (Heading P Gain 3.20 -> 3.30, baseline, single-vehicle Revert Draft) and Analysis investigation context across Fleet, Vehicle, Diagnostics, and Analysis switches without navigation actuation (#40)", async () => {
    const skgStore = createSkgStore();
    const telemetryStore = createTelemetryStore();
    const quad1 = buildVehicleStoredPayload(1, {
      "uxs.domain.kind": "quadcopter",
      "dc.terms.title": "Falcon 1",
    });
    const rover2 = buildVehicleStoredPayload(2, {
      "uxs.domain.kind": "rover",
      "dc.terms.title": "Vanguard 2",
    });
    const escortId = "boxbotix.local.tak.cop.vessel.escort4";

    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: quad1.id,
        revision: 1,
        payload: quad1,
      }),
    );
    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: rover2.id,
        revision: 2,
        payload: rover2,
      }),
    );
    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: escortId,
        revision: 3,
        payload: {
          id: escortId,
          triples: [
            {
              subject: escortId,
              predicate: "dc.terms.title",
              object: "Escort Vessel 4",
              source: "ais",
              timestamp: "2026-11-26T12:00:00Z",
              confidence: 1,
            },
          ],
        },
      }),
    );
    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: 3,
      }),
    );

    const mockSearch = createGraphSearchClient({
      fetchImpl: (async () =>
        new Response(
          JSON.stringify({
            ok: true,
            verb: "localSearch",
            result: {
              indexed_revision: 71,
              damaged_entities: 0,
              producer: "graph-query",
              data: {
                matches: [
                  {
                    id: quad1.id,
                    label: "Falcon 1",
                    score: 4.1,
                    entity: {},
                  },
                ],
                answer: "Falcon 1 active in sector",
              },
            },
          }),
          { status: 200 },
        )) as typeof fetch,
    });

    const mockGraphql: GraphQLClient = {
      endpoint: "/graph-gateway/graphql",
      entity: vi.fn(),
      entitiesByPrefix: vi.fn(),
      entitiesByPredicate: vi.fn(),
      pathSearch: vi.fn().mockResolvedValue({
        data: {
          entities: [
            { id: quad1.id, depth: 0 },
            { id: escortId, depth: 1 },
          ],
          paths: [
            [
              {
                from: quad1.id,
                predicate: "cop.proximity.near",
                to: escortId,
              },
            ],
          ],
          truncated: false,
        },
        damagedEntities: 0,
      }),
    };

    const viewportStore = createViewportStore({ skgStore });
    viewportStore.selectEntity(quad1.id);

    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);
    const app = mount(WorkspaceShell, {
      target: hostEl,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        graphqlClient: mockGraphql,
        searchClient: mockSearch,
      },
    });
    flushSync();

    try {
      const tab = (mode: "cop" | "pilot" | "bench" | "cortex") =>
        hostEl.querySelector(
          `[data-testid="workspace-tab-${mode}"]`,
        ) as HTMLButtonElement;

      // 1. Open Diagnostics on UXS #1, stage Heading P Gain 3.20 -> 3.30 (1 staged), and stage Max Groundspeed 6.0 -> 9.5 on UXS #2.
      tab("bench").click();
      flushSync();
      expect(hostEl.querySelectorAll("[data-workspace-stage]")).toHaveLength(1);

      const uxs1KpSlider = hostEl.querySelector(
        '[data-param-key="uxs.control.heading_kp"] input[type="range"]',
      ) as HTMLInputElement;
      expect(uxs1KpSlider.value).toBe("3.2");
      uxs1KpSlider.value = "3.3";
      uxs1KpSlider.dispatchEvent(new Event("input", { bubbles: true }));
      flushSync();

      expect(
        hostEl.querySelector('[data-testid="bench-staged-count"]')?.textContent,
      ).toContain("1 staged");
      expect(
        hostEl.querySelector('[data-param-key="uxs.control.heading_kp"]')
          ?.textContent,
      ).toContain("3.30");
      expect(
        hostEl.querySelector('[data-param-key="uxs.control.heading_kp"]')
          ?.textContent,
      ).toContain("(base 3.20)");

      // Switch to UXS #2 via FleetFilmstrip and stage Max Groundspeed 6.0 -> 9.5.
      const filmstripItems = hostEl.querySelectorAll<HTMLButtonElement>(
        '[data-testid="filmstrip-item"]',
      );
      filmstripItems[1]!.click();
      flushSync();
      expect(viewportStore.selectedEntityId).toBe(rover2.id);
      expect(
        hostEl.querySelector('[data-testid="bench-staged-count"]')?.textContent,
      ).toContain("0 staged");

      const uxs2GsSlider = hostEl.querySelector(
        '[data-param-key="uxs.limits.max_groundspeed_mps"] input[type="range"]',
      ) as HTMLInputElement;
      uxs2GsSlider.value = "9.5";
      uxs2GsSlider.dispatchEvent(new Event("input", { bubbles: true }));
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="bench-staged-count"]')?.textContent,
      ).toContain("1 staged");

      // 2. Switch to Analysis, select UXS #1, run Lexical search "Falcon", then round-trip through Fleet -> Vehicle -> Analysis -> Diagnostics.
      filmstripItems[0]!.click();
      flushSync();
      tab("cortex").click();
      flushSync();

      (
        hostEl.querySelector(
          '[data-testid="cortex-tier-lexical"]',
        ) as HTMLButtonElement
      ).click();
      flushSync();
      const cortexInput = hostEl.querySelector(
        '[data-testid="cortex-query-input"]',
      ) as HTMLInputElement;
      cortexInput.value = "Falcon";
      cortexInput.dispatchEvent(new Event("input", { bubbles: true }));
      flushSync();
      (
        hostEl.querySelector(
          '[data-testid="cortex-query-bar"]',
        ) as HTMLFormElement
      ).dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));

      await vi.waitFor(() => {
        flushSync();
        expect(
          hostEl
            .querySelector('[data-testid="cortex-session-status"]')
            ?.getAttribute("data-status"),
        ).toBe("completed");
      });

      // Switch to Fleet, change selected vehicle to UXS #2, visit Vehicle, then return to Analysis.
      tab("cop").click();
      flushSync();
      filmstripItems[1]!.click();
      flushSync();
      expect(viewportStore.selectedEntityId).toBe(rover2.id);

      tab("pilot").click();
      flushSync();
      tab("cortex").click();
      flushSync();

      // Analysis query text, lexical tier, hit, 2-hop Escort Vessel 4, pinned UXS #1 citations, and earlier-selection provenance all survive!
      expect(
        (
          hostEl.querySelector(
            '[data-testid="cortex-query-input"]',
          ) as HTMLInputElement
        ).value,
      ).toBe("Falcon");
      expect(
        hostEl
          .querySelector('[data-testid="cortex-tier-lexical"]')
          ?.getAttribute("aria-pressed"),
      ).toBe("true");
      expect(
        hostEl.querySelectorAll('[data-testid="cortex-hit-item"]'),
      ).toHaveLength(1);
      expect(
        hostEl.querySelector('[data-testid="cortex-subgraph-fallback"]')
          ?.textContent,
      ).toContain("Escort Vessel 4");
      expect(
        hostEl
          .querySelector('[data-testid="cortex-result-provenance"]')
          ?.getAttribute("data-earlier-selection"),
      ).toBe("true");
      expect(
        hostEl.querySelector('[data-testid="cortex-citation-list"]')
          ?.textContent,
      ).toContain("Falcon 1");

      // While Analysis IS mounted, direct operator selection (e.g., filmstrip / [1]-[9]) updates inspectedEntityId immediately!
      filmstripItems[0]!.click();
      flushSync();
      filmstripItems[1]!.click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="cortex-citation-list"]')
          ?.textContent,
      ).toContain("Vanguard 2");

      // 3. Return to Diagnostics: both UXS #2 (9.5 m/s, 1 staged) and UXS #1 (3.30 1/s, base 3.20, 1 staged) survived!
      tab("bench").click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="bench-staged-count"]')?.textContent,
      ).toContain("1 staged");
      expect(
        hostEl.querySelector(
          '[data-param-key="uxs.limits.max_groundspeed_mps"]',
        )?.textContent,
      ).toContain("9.5");
      expect(
        hostEl.querySelector(
          '[data-param-key="uxs.limits.max_groundspeed_mps"]',
        )?.textContent,
      ).toContain("(base 6.0)");

      filmstripItems[0]!.click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="bench-staged-count"]')?.textContent,
      ).toContain("1 staged");
      expect(
        hostEl.querySelector('[data-param-key="uxs.control.heading_kp"]')
          ?.textContent,
      ).toContain("3.30");
      expect(
        hostEl.querySelector('[data-param-key="uxs.control.heading_kp"]')
          ?.textContent,
      ).toContain("(base 3.20)");

      // Revert UXS #1 ONLY, switch through Fleet and back to Diagnostics, and verify UXS #1 stays 0 staged while UXS #2 stays 1 staged!
      (
        hostEl.querySelector(
          '[data-testid="bench-tuning-revert"]',
        ) as HTMLButtonElement
      ).click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="bench-staged-count"]')?.textContent,
      ).toContain("0 staged");

      tab("cop").click();
      flushSync();
      tab("bench").click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="bench-staged-count"]')?.textContent,
      ).toContain("0 staged");
      expect(
        hostEl.querySelector('[data-param-key="uxs.control.heading_kp"]')
          ?.textContent,
      ).toContain("3.20");
      expect(
        hostEl.querySelector('[data-param-key="uxs.control.heading_kp"]')
          ?.textContent,
      ).not.toContain("(base 3.20)");

      filmstripItems[1]!.click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="bench-staged-count"]')?.textContent,
      ).toContain("1 staged");
      expect(
        hostEl.querySelector(
          '[data-param-key="uxs.limits.max_groundspeed_mps"]',
        )?.textContent,
      ).toContain("9.5");
      expect(
        hostEl
          .querySelector('[data-testid="bench-baseline-source-badge"]')
          ?.getAttribute("data-baseline-source"),
      ).toBe("domain-default");
      expect(
        (
          hostEl.querySelector(
            '[data-testid="bench-tuning-apply"]',
          ) as HTMLButtonElement | null
        )?.disabled,
      ).toBe(true);
    } finally {
      unmount(app);
      hostEl.remove();
    }
  });

  // spec: cop-ui / Compact desktop viewport layout, persistent safety header, and non-modal Fleet panel controls
  it("resolves 1024x768, 1440x900, and 200% zoom Fleet panel layouts, returns focus on close/Escape/resize before camera untether, focuses TacticalCanvas, and preserves #40 state across long-name and growing-roster fixtures (#42)", () => {
    const prevInnerWidth = window.innerWidth;
    const prevInnerHeight = window.innerHeight;
    const setWindowSize = (w: number, h: number): void => {
      Object.defineProperty(window, "innerWidth", {
        configurable: true,
        writable: true,
        value: w,
      });
      Object.defineProperty(window, "innerHeight", {
        configurable: true,
        writable: true,
        value: h,
      });
      window.dispatchEvent(new Event("resize"));
      flushSync();
    };

    const origLocalStorageDesc = Object.getOwnPropertyDescriptor(
      window,
      "localStorage",
    );
    const isolatedStorage = new Map<string, string>();
    Object.defineProperty(window, "localStorage", {
      configurable: true,
      value: {
        getItem: (key: string) => isolatedStorage.get(key) ?? null,
        setItem: (key: string, val: string) => {
          isolatedStorage.set(key, String(val));
        },
        removeItem: (key: string) => {
          isolatedStorage.delete(key);
        },
        clear: () => {
          isolatedStorage.clear();
        },
      },
    });

    const ws1Rig = new MockWebSocketRig();
    const ws2Rig = new MockWebSocketRig();
    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);
    setWindowSize(1024, 768);
    window.history.replaceState(null, "", "/");

    let app: Record<string, unknown> | null = null;
    const origWebSocket = globalThis.WebSocket;
    (globalThis as unknown as { WebSocket: unknown }).WebSocket = function (
      url: string,
    ) {
      if (url.includes("telemetry") || url.includes("8081")) {
        return ws1Rig.createSocket(url);
      }
      return ws2Rig.createSocket(url);
    };

    try {
      app = mount(Page, { target: hostEl });
      flushSync();
      ws1Rig.latest.serverOpen();
      ws2Rig.latest.serverOpen();

      // Empty-fleet synced state at 1024x768: Roster collapsed by default, Inspector open, zero aria-modal.
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );
      flushSync();

      const copStage = (): HTMLElement | null =>
        hostEl.querySelector('[data-testid="cop-workspace"]');
      const rosterToggle = (): HTMLButtonElement =>
        hostEl.querySelector(
          '[data-testid="cop-roster-toggle"]',
        ) as HTMLButtonElement;
      const inspectorToggle = (): HTMLButtonElement =>
        hostEl.querySelector(
          '[data-testid="cop-inspector-toggle"]',
        ) as HTMLButtonElement;
      const focusMapBtn = (): HTMLButtonElement =>
        hostEl.querySelector(
          '[data-testid="cop-focus-map-btn"]',
        ) as HTMLButtonElement;

      expect(copStage()?.getAttribute("data-layout-tier")).toBe("compact");
      expect(copStage()?.getAttribute("data-roster-open")).toBe("false");
      expect(copStage()?.getAttribute("data-inspector-open")).toBe("true");
      expect(rosterToggle().getAttribute("aria-expanded")).toBe("false");
      expect(rosterToggle().getAttribute("aria-controls")).toBe(
        "cop-roster-body",
      );
      expect(
        hostEl.querySelector("#cop-roster-body")?.hasAttribute("hidden"),
      ).toBe(true);
      expect(inspectorToggle().getAttribute("aria-expanded")).toBe("true");
      expect(inspectorToggle().getAttribute("aria-controls")).toBe(
        "cop-inspector-body",
      );
      expect(
        hostEl.querySelector("#cop-inspector-body")?.hasAttribute("hidden"),
      ).toBe(false);
      expect(hostEl.querySelectorAll("[aria-modal]")).toHaveLength(0);
      expect(
        document.documentElement.style.getPropertyValue(
          "--shell-topbar-offset",
        ),
      ).toMatch(/^\d+px$/);
      expect(
        hostEl.querySelector('[data-testid="fleet-health-badge"]')?.textContent,
      ).toContain("Connected · waiting for vehicles");

      // Populate 14 UXS vehicles (including overlong 140-char title + multiple active faults) and 3 external contacts (17 total).
      const longTitle =
        "UXS-ALPHA-LONG-CALLSIGN-" + "MARITIME-SURVEY-SQUADRON-".repeat(5);
      const nowIso = new Date().toISOString();
      for (let sysid = 1; sysid <= 14; sysid += 1) {
        const payload = buildVehicleStoredPayload(sysid, {
          "uxs.domain.kind":
            sysid % 3 === 0
              ? "surface-boat"
              : sysid % 2 === 0
                ? "rover"
                : "quadcopter",
          "uxs.authority.state":
            sysid === 2
              ? "mcu-failsafe"
              : sysid === 3
                ? "direct-crsf-override"
                : "companion-teleop",
          "uxs.health.armed": sysid % 2 === 1,
          "uxs.health.failsafes": sysid === 2 ? 3 : 0,
          "uxs.health.crcerrors": sysid === 3 ? 9 : 0,
          "dc.terms.title":
            sysid === 1
              ? longTitle
              : sysid === 3
                ? "surface-boat"
                : `Vehicle ${sysid}`,
          "uxs.observation.timestamp": nowIso,
        });
        ws2Rig.latest.serverMessage(
          JSON.stringify({
            type: "put",
            bucket: "ENTITY_STATES",
            key: payload.id,
            revision: sysid + 1,
            payload,
          }),
        );
      }
      const longContactTitle =
        "CONTACT-OVERLONG-AIS-TRANSPONDER-" + "NORTH-CHANNEL-BUOY-".repeat(5);
      for (let idx = 1; idx <= 3; idx += 1) {
        const cid = `boxbotix.local.tak.cop.vessel.long${idx}`;
        ws2Rig.latest.serverMessage(
          JSON.stringify({
            type: "put",
            bucket: "ENTITY_STATES",
            key: cid,
            revision: 30 + idx,
            payload: {
              id: cid,
              triples: [
                {
                  subject: cid,
                  predicate: "dc.terms.title",
                  object: idx === 1 ? longContactTitle : `Contact ${idx}`,
                  source: "ais",
                  timestamp: nowIso,
                  confidence: 1,
                },
              ],
            },
          }),
        );
      }
      flushSync();

      expect(rosterToggle().textContent).toContain("Roster (17)");

      // Concise "bbops" visible branding preserves full formatShellBanner tooltip metadata.
      const titleEl = hostEl.querySelector('[data-testid="workspace-title"]');
      expect(titleEl?.textContent?.trim()).toBe("bbops");
      expect(titleEl?.getAttribute("title")).toBe(
        "bbops COP/GCS (v0.1.0-dev) — Quadcopter · Rover · SurfaceBoat",
      );

      // Resize to 1440x900 (no manual override yet): Roster stays collapsed by default so FleetFilmstrip leads without duplicate Fleet lists.
      setWindowSize(1440, 900);
      expect(copStage()?.getAttribute("data-layout-tier")).toBe("wide");
      expect(copStage()?.getAttribute("data-roster-open")).toBe("false");
      expect(copStage()?.getAttribute("data-inspector-open")).toBe("true");
      expect(rosterToggle().getAttribute("aria-expanded")).toBe("false");
      expect(
        hostEl.querySelector('[data-testid="fleet-filmstrip"]'),
      ).not.toBeNull();

      // Opening Roster hides FleetFilmstrip on Fleet (keeping 1-9 <kbd> hints on Roster rows) and Escape closes Roster + restores focus + restores FleetFilmstrip.
      rosterToggle().click();
      flushSync();
      expect(copStage()?.getAttribute("data-roster-open")).toBe("true");
      expect(rosterToggle().getAttribute("aria-expanded")).toBe("true");
      expect(
        hostEl.querySelector('[data-testid="fleet-filmstrip"]'),
      ).toBeNull();
      const rosterVehicles = hostEl.querySelectorAll<HTMLButtonElement>(
        '[data-testid="cop-roster-vehicle"]',
      );
      const firstRosterBtn = rosterVehicles[0]!;
      expect(firstRosterBtn.querySelector("kbd")?.textContent?.trim()).toBe(
        "1",
      );
      expect(
        firstRosterBtn.querySelector(".roster-sub")?.textContent?.trim(),
      ).toBe("quadcopter · ARMED");
      expect(
        rosterVehicles[2]?.querySelector(".roster-title")?.textContent?.trim(),
      ).toBe("#3 surface-boat");
      expect(
        rosterVehicles[2]?.querySelector(".roster-sub")?.textContent?.trim(),
      ).toBe("ARMED");
      firstRosterBtn.focus();
      expect(document.activeElement).toBe(firstRosterBtn);
      firstRosterBtn.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Escape",
          bubbles: true,
          cancelable: true,
        }),
      );
      flushSync();
      expect(copStage()?.getAttribute("data-roster-open")).toBe("false");
      expect(document.activeElement).toBe(rosterToggle());
      expect(
        hostEl.querySelector('[data-testid="fleet-filmstrip"]'),
      ).not.toBeNull();

      setWindowSize(1024, 768);

      // Select UXS #1 via filmstrip, tether camera ("t"), move focus into #cop-inspector-body, and press Escape:
      // 1st Escape closes Inspector + returns focus to cop-inspector-toggle WITHOUT untethering camera!
      const filmstripItems = hostEl.querySelectorAll<HTMLButtonElement>(
        '[data-testid="filmstrip-item"]',
      );
      filmstripItems[0]!.click();
      flushSync();

      expect(
        hostEl
          .querySelector('[data-testid="cop-summary-title"]')
          ?.getAttribute("title"),
      ).toBe(longTitle);
      expect(
        hostEl.querySelector('[data-testid="cop-summary-authority"]')
          ?.textContent,
      ).toContain("Manual mode selected");
      expect(
        hostEl
          .querySelector('[data-testid="cop-summary-authority"]')
          ?.getAttribute("title"),
      ).toBe("P2 CompanionTeleop · companion-teleop");
      // Duplicate Summary Propulsion row is omitted because AuthorityBanner [data-testid="armed-badge"] stays pinned above.
      expect(
        hostEl.querySelector('[data-testid="cop-summary-propulsion"]'),
      ).toBeNull();
      expect(
        hostEl
          .querySelector('[data-testid="armed-badge"]')
          ?.textContent?.trim(),
      ).toBe("ARMED");
      expect(
        hostEl.querySelector('[data-testid="cop-summary-freshness"]')
          ?.textContent,
      ).toContain("LIVE");

      window.dispatchEvent(
        new KeyboardEvent("keydown", { key: "t", bubbles: true }),
      );
      flushSync();
      expect(window.location.hash).toContain("tether=");

      const summaryTab = hostEl.querySelector(
        '[data-testid="cop-solo-tab-summary"]',
      ) as HTMLButtonElement;
      summaryTab.focus();
      expect(document.activeElement).toBe(summaryTab);

      summaryTab.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Escape",
          bubbles: true,
          cancelable: true,
        }),
      );
      flushSync();
      expect(copStage()?.getAttribute("data-inspector-open")).toBe("false");
      expect(inspectorToggle().getAttribute("aria-expanded")).toBe("false");
      expect(document.activeElement).toBe(inspectorToggle());
      expect(window.location.hash).toContain("tether=");

      // 2nd Escape from cop-inspector-toggle (outside hidden panel body) untethers the camera!
      inspectorToggle().dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Escape",
          bubbles: true,
          cancelable: true,
        }),
      );
      flushSync();
      expect(window.location.hash).not.toContain("tether=");

      // Toggling tactical layers, domain filters, declutter, or camera tilt inside non-modal Layers & View syncs URL hash WITHOUT reopening manually collapsed Inspector!
      const layersViewBtn = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="layers-view-toggle"]',
      )!;
      expect(layersViewBtn.getAttribute("aria-expanded")).toBe("false");
      for (const tbBtn of hostEl.querySelectorAll<HTMLButtonElement>(
        '[data-testid="viewport-toolbar"] button',
      )) {
        expect(tbBtn.getAttribute("title")?.trim().length).toBeGreaterThan(5);
      }
      layersViewBtn.click();
      flushSync();
      expect(layersViewBtn.getAttribute("aria-expanded")).toBe("true");
      expect(hostEl.querySelectorAll("[aria-modal]")).toHaveLength(0);
      for (const lvBtn of hostEl.querySelectorAll<HTMLButtonElement>(
        '[data-testid="layers-view-drawer"] button',
      )) {
        expect(lvBtn.getAttribute("title")?.trim().length).toBeGreaterThan(5);
      }

      const trailsLayerBtn = hostEl.querySelector<HTMLButtonElement>(
        '[aria-label="Tactical layers"] button[data-layer-id="trails"]',
      );
      expect(trailsLayerBtn?.textContent?.trim()).toBe("Trails");
      trailsLayerBtn!.click();
      flushSync();
      expect(window.location.hash).not.toContain("trails");
      expect(copStage()?.getAttribute("data-inspector-open")).toBe("false");
      expect(inspectorToggle().getAttribute("aria-expanded")).toBe("false");
      trailsLayerBtn!.click();
      flushSync();
      expect(copStage()?.getAttribute("data-inspector-open")).toBe("false");

      const roverDomainBtn = hostEl.querySelector<HTMLButtonElement>(
        '[aria-label="UXS domain filter"] button[data-domain="rover"]',
      );
      expect(roverDomainBtn?.textContent?.trim()).toBe("Rover");
      roverDomainBtn!.click();
      flushSync();
      expect(copStage()?.getAttribute("data-inspector-open")).toBe("false");
      roverDomainBtn!.click();
      flushSync();
      expect(copStage()?.getAttribute("data-inspector-open")).toBe("false");

      const minDeclutterBtn = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="declutter-group"] button[data-declutter-level="minimal"]',
      );
      expect(minDeclutterBtn?.textContent?.trim()).toBe("Key labels");
      minDeclutterBtn!.click();
      flushSync();
      expect(window.location.hash).toContain("declutter=minimal");
      expect(copStage()?.getAttribute("data-inspector-open")).toBe("false");

      // Escape inside Layers & View closes popover and focuses layers-view-toggle WITHOUT clearing camera tether!
      window.dispatchEvent(
        new KeyboardEvent("keydown", { key: "t", bubbles: true }),
      );
      flushSync();
      expect(window.location.hash).toContain("tether=");
      minDeclutterBtn!.focus();
      minDeclutterBtn!.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Escape",
          bubbles: true,
          cancelable: true,
        }),
      );
      flushSync();
      expect(layersViewBtn.getAttribute("aria-expanded")).toBe("false");
      expect(
        hostEl.querySelector('[data-testid="layers-view-drawer"]'),
      ).toBeNull();
      expect(document.activeElement).toBe(layersViewBtn);
      expect(window.location.hash).toContain("tether=");
      window.dispatchEvent(
        new KeyboardEvent("keydown", { key: "t", bubbles: true }),
      );
      flushSync();

      // Re-selecting already-selected UXS #1 via digit hotkey "1" auto-opens collapsed Inspector!
      window.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "1",
          bubbles: true,
          cancelable: true,
        }),
      );
      flushSync();
      expect(copStage()?.getAttribute("data-inspector-open")).toBe("true");

      // Collapse Inspector again and verify a repeat click on already-selected UXS #1 in FleetFilmstrip also reopens Inspector!
      inspectorToggle().click();
      flushSync();
      expect(copStage()?.getAttribute("data-inspector-open")).toBe("false");
      (
        hostEl.querySelector(
          `[data-testid="filmstrip-item"][data-entity-id="boxbotix.local.robotics.uxs.vehicle.1"]`,
        ) as HTMLButtonElement
      ).click();
      flushSync();
      expect(copStage()?.getAttribute("data-inspector-open")).toBe("true");

      // Collapse Inspector via toggle button, then click fleet-fault-badge -> selects faulted UXS #2 and auto-opens Inspector!
      inspectorToggle().click();
      flushSync();
      expect(copStage()?.getAttribute("data-inspector-open")).toBe("false");
      (
        hostEl.querySelector(
          '[data-testid="fleet-fault-badge"]',
        ) as HTMLButtonElement
      ).click();
      flushSync();
      expect(copStage()?.getAttribute("data-inspector-open")).toBe("true");
      expect(
        hostEl.querySelector('[data-testid="cop-summary-identity"]')
          ?.textContent,
      ).toContain("UXS #2");

      // Switch Inspector tab to Exceptions, open Roster manually, focus map via Focus Map, stage a Diagnostics draft, and round-trip back to Fleet!
      (
        hostEl.querySelector(
          '[data-testid="cop-solo-tab-alerts"]',
        ) as HTMLButtonElement
      ).click();
      rosterToggle().click();
      flushSync();
      expect(copStage()?.getAttribute("data-roster-open")).toBe("true");
      expect(
        hostEl
          .querySelector('[data-testid="cop-solo-tab-alerts"]')
          ?.getAttribute("aria-selected"),
      ).toBe("true");

      const hudCanvas = hostEl.querySelector(
        ".safety-hud-canvas",
      ) as HTMLElement;
      const scrollIntoViewSpy = vi.fn();
      hudCanvas.scrollIntoView = scrollIntoViewSpy;
      focusMapBtn().click();
      flushSync();
      expect(scrollIntoViewSpy).toHaveBeenCalledWith({
        block: "nearest",
        inline: "nearest",
      });
      expect(document.activeElement).toBe(hudCanvas);

      (
        hostEl.querySelector(
          '[data-testid="workspace-tab-bench"]',
        ) as HTMLButtonElement
      ).click();
      flushSync();
      const rangeInput = hostEl.querySelector(
        '[data-param-key="uxs.limits.max_groundspeed_mps"] input[type="range"]',
      ) as HTMLInputElement;
      rangeInput.value = "8.5";
      rangeInput.dispatchEvent(new Event("input", { bubbles: true }));
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="bench-staged-count"]')?.textContent,
      ).toContain("1 staged");

      // Resize to 200% zoom equivalent (512x384), return to Fleet, verify stacked tier + preserved manual Roster open + preserved Exceptions tab + Focus Map offscreen scroll clearance!
      setWindowSize(512, 384);
      (
        hostEl.querySelector(
          '[data-testid="workspace-tab-cop"]',
        ) as HTMLButtonElement
      ).click();
      flushSync();
      expect(copStage()?.getAttribute("data-layout-tier")).toBe("stacked");
      expect(copStage()?.getAttribute("data-roster-open")).toBe("true");
      expect(
        hostEl
          .querySelector('[data-testid="cop-solo-tab-alerts"]')
          ?.getAttribute("aria-selected"),
      ).toBe("true");

      // Simulate scrolled 200% zoom state where canvas is offscreen above a sticky topbar -> Focus Map scrolls canvas into view with header clearance!
      const stackedCanvas = hostEl.querySelector(
        ".safety-hud-canvas",
      ) as HTMLElement;
      const stackedScrollIntoView = vi.fn();
      stackedCanvas.scrollIntoView = stackedScrollIntoView;
      const topbarNode = hostEl.querySelector(
        '[data-testid="invariant-safety-topbar"]',
      ) as HTMLElement;
      topbarNode.style.position = "sticky";
      vi.spyOn(topbarNode, "getBoundingClientRect").mockReturnValue({
        x: 0,
        y: 0,
        top: 0,
        bottom: 84,
        left: 0,
        right: 512,
        width: 512,
        height: 84,
        toJSON: () => ({}),
      });
      vi.spyOn(stackedCanvas, "getBoundingClientRect").mockReturnValue({
        x: 0,
        y: -241,
        top: -241,
        bottom: -3,
        left: 0,
        right: 512,
        width: 512,
        height: 238,
        toJSON: () => ({}),
      });
      Object.defineProperty(window, "scrollY", {
        configurable: true,
        writable: true,
        value: 320,
      });
      const scrollBySpy = vi
        .spyOn(window, "scrollBy")
        .mockImplementation(() => {});
      focusMapBtn().focus();
      focusMapBtn().click();
      flushSync();
      expect(stackedScrollIntoView).toHaveBeenCalledWith({
        block: "nearest",
        inline: "nearest",
      });
      expect(scrollBySpy).toHaveBeenCalledWith(0, -241 - (84 + 4));
      expect(document.activeElement).toBe(stackedCanvas);
      scrollBySpy.mockRestore();
      topbarNode.style.position = "";
      Object.defineProperty(window, "scrollY", {
        configurable: true,
        writable: true,
        value: 0,
      });

      // Disabling single-character shortcuts leaves zero <kbd> tags and persists to isolated storage.
      (
        hostEl.querySelector(
          '[data-testid="character-shortcuts-toggle"]',
        ) as HTMLButtonElement
      ).click();
      flushSync();
      expect(hostEl.querySelectorAll("kbd")).toHaveLength(0);
      expect(isolatedStorage.get(CHARACTER_SHORTCUTS_STORAGE_KEY)).toBe(
        "false",
      );

      // Diagnostics draft survived panel toggles and 1024x768 -> 512x384 resize!
      (
        hostEl.querySelector(
          '[data-testid="workspace-tab-bench"]',
        ) as HTMLButtonElement
      ).click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="bench-staged-count"]')?.textContent,
      ).toContain("1 staged");
    } finally {
      if (app) unmount(app);
      hostEl.remove();
      (globalThis as unknown as { WebSocket: unknown }).WebSocket =
        origWebSocket;
      setWindowSize(prevInnerWidth, prevInnerHeight);
      if (origLocalStorageDesc) {
        Object.defineProperty(window, "localStorage", origLocalStorageDesc);
      } else {
        Reflect.deleteProperty(
          window as unknown as Record<string, unknown>,
          "localStorage",
        );
      }
      window.history.replaceState(null, "", "/");
    }
  });

  // spec: cop-ui / Zero-dependency browser WHEP live video store, bandwidth-shedding pause control, and Pilot/COP workspace integration
  it("renders strictly one live video control group per workspace (Fleet in ownship Summary, Vehicle in Pilot toolbar with map access preserved), mounts non-interactive surfaceSlot <video> beneath .safety-hud-canvas, and isolates external contacts and poisoned entities", async () => {
    const ws1Rig = new MockWebSocketRig();
    const ws2Rig = new MockWebSocketRig();
    const telemetryStore = createTelemetryStore({
      url: "ws://127.0.0.1:8081/ws",
      createSocket: ws1Rig.createSocket,
    });
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8082/ws",
      createSocket: ws2Rig.createSocket,
    });
    const viewportStore = createViewportStore({ skgStore });
    telemetryStore.connect();
    skgStore.connect();
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();

    const quad1 = {
      ...buildVehicleStoredPayload(1, { "uxs.domain.kind": "quadcopter" }),
      id: "boxbotix.bbops.robotics.uxs.vehicle.v4-127-0-0-1-p14561-s1",
    };
    const rover2 = {
      ...buildVehicleStoredPayload(2, { "uxs.domain.kind": "rover" }),
      id: "boxbotix.bbops.robotics.uxs.vehicle.v4-127-0-0-1-p14562-s2",
    };
    const contactId = "boxbotix.bbops.situational.cop.contact.ais-42";
    const poisonedId =
      "boxbotix.bbops.robotics.uxs.vehicle.v4-127-0-0-1-p14569-s9";

    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: quad1.id,
        revision: 1,
        payload: quad1,
      }),
    );
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: rover2.id,
        revision: 2,
        payload: rover2,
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
          triples: [
            {
              subject: contactId,
              predicate: "dc.terms.title",
              object: "Coast Guard Cutter",
              source: "ais",
              timestamp: "2026-12-24T12:00:00Z",
              confidence: 1,
            },
            {
              subject: contactId,
              predicate: "cop.contact.type",
              object: "maritime-ais",
              source: "ais",
              timestamp: "2026-12-24T12:00:00Z",
              confidence: 1,
            },
          ],
        },
      }),
    );
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "poisoned",
        bucket: "ENTITY_STATES",
        key: poisonedId,
        revision: 4,
        error: "corrupt triples",
      }),
    );
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: 4,
      }),
    );

    const origSrcObject = Object.getOwnPropertyDescriptor(
      HTMLMediaElement.prototype,
      "srcObject",
    );
    const assignedMap = new WeakMap<HTMLMediaElement, unknown>();
    Object.defineProperty(HTMLMediaElement.prototype, "srcObject", {
      configurable: true,
      get(this: HTMLMediaElement) {
        return assignedMap.get(this) ?? null;
      },
      set(this: HTMLMediaElement, v: unknown) {
        assignedMap.set(this, v);
      },
    });

    const syntheticStream = { id: "whep-live-1" } as unknown as MediaStream;
    let deletedSessions = 0;
    class InlinePeerConnection {
      static latest: InlinePeerConnection | null = null;
      connectionState: RTCPeerConnectionState = "new";
      iceConnectionState: RTCIceConnectionState = "new";
      iceGatheringState: RTCIceGatheringState = "complete";
      localDescription: RTCSessionDescriptionInit | null = null;
      ontrack: ((ev: RTCTrackEvent) => void) | null = null;
      onconnectionstatechange: (() => void) | null = null;
      oniceconnectionstatechange: (() => void) | null = null;
      onicegatheringstatechange: (() => void) | null = null;
      closed = false;
      constructor() {
        InlinePeerConnection.latest = this;
      }
      addTransceiver(): RTCRtpTransceiver {
        return {} as RTCRtpTransceiver;
      }
      async createOffer(): Promise<RTCSessionDescriptionInit> {
        return { type: "offer", sdp: "v=0\r\nm=video 9 RTP/SAVPF 96\r\n" };
      }
      async setLocalDescription(d: RTCSessionDescriptionInit): Promise<void> {
        this.localDescription = d;
      }
      async setRemoteDescription(): Promise<void> {
        this.ontrack?.({
          track: {
            kind: "video",
            readyState: "live",
            onended: null,
            stop: () => {},
          } as unknown as MediaStreamTrack,
          streams: [syntheticStream],
        } as unknown as RTCTrackEvent);
        this.connectionState = "connected";
        this.iceConnectionState = "connected";
        this.onconnectionstatechange?.();
      }
      getReceivers(): RTCRtpReceiver[] {
        return [];
      }
      close(): void {
        this.closed = true;
      }
    }

    vi.stubGlobal("RTCPeerConnection", InlinePeerConnection);
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url === "/video/streams") {
          return new Response(
            JSON.stringify({
              streams: [
                {
                  id: "whep-v4-127-0-0-1-p14561-s1",
                  vehicle_key: "v4-127-0-0-1-p14561-s1",
                  sysid: 1,
                  has_endpoint: true,
                  protocol: "whep",
                  media_type: "video",
                  whep_url: "http://127.0.0.1:8889/quad1/whep",
                  origin: "http://127.0.0.1:8889",
                },
              ],
            }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          );
        }
        if (init?.method === "POST") {
          return new Response("v=0\r\nm=video 9 RTP/SAVPF 96\r\n", {
            status: 201,
            headers: {
              "Content-Type": "application/sdp",
              Location: "/quad1/whep/s1",
            },
          });
        }
        if (init?.method === "DELETE") {
          deletedSessions += 1;
          return new Response(null, { status: 200 });
        }
        throw new Error(`unexpected fetch ${url}`);
      }),
    );

    const flushAsync = async () => {
      await new Promise((r) => setTimeout(r, 10));
      flushSync();
    };

    const videoStore = createVideoStreamStore();
    viewportStore.selectEntity(quad1.id);

    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);
    const app = mount(WorkspaceShell, {
      target: hostEl,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        videoStore,
      },
    });
    await flushAsync();

    try {
      // 1. Fleet workspace: ONE control group in ownship Summary, ZERO extra chips in .viewport-toolbar,
      // and non-interactive PiP <video> mounted inside .viewport-surface beneath .safety-hud-canvas.
      expect(
        hostEl.querySelectorAll('[data-testid="cop-video-controls"]'),
      ).toHaveLength(1);
      expect(
        hostEl
          .querySelector('[data-testid="viewport-toolbar"]')
          ?.textContent?.includes("Pause Video"),
      ).toBe(false);
      expect(
        hostEl.querySelector('[data-testid="cop-video-status"]')?.textContent,
      ).toContain("Video: Live");

      const copVideoEl = hostEl.querySelector<HTMLVideoElement>(
        '[data-testid="cop-video-element"]',
      )!;
      expect(copVideoEl).not.toBeNull();
      expect(copVideoEl.getAttribute("tabindex")).toBe("-1");
      expect(copVideoEl.getAttribute("aria-hidden")).toBe("true");
      expect(copVideoEl.srcObject).toBe(syntheticStream);
      expect(
        hostEl
          .querySelector('[data-layer="viewport-surface"]')
          ?.contains(copVideoEl),
      ).toBe(true);

      // 2. Switch to Vehicle (PilotWorkspace): ONE control group in .pilot-toolbar, full-surface <video> in .viewport-surface,
      // VIDEO-PRIMARY / VIDEO SPLIT heading, suppressed map controls & pointer drag while Optics stays available,
      // Show Map restores map controls & MAP-PRIMARY heading without pausing the stream, and Pause/Resume invoke store actions.
      viewportStore.setWorkspace("pilot");
      flushSync();
      expect(
        hostEl.querySelectorAll('[data-testid="pilot-video-controls"]'),
      ).toHaveLength(1);
      expect(
        hostEl.querySelector('[data-testid="pilot-video-status"]')?.textContent,
      ).toContain("Video: Live");
      expect(
        hostEl.querySelector('[data-testid="pilot-video-element"]'),
      ).not.toBeNull();
      expect(
        hostEl.querySelector('[data-testid="pilot-mode-label"]')?.textContent,
      ).toContain("Vehicle · Live Video + Horizon Inset");
      expect(
        hostEl.querySelector('[data-testid="layers-view-toggle"]'),
      ).toBeNull();
      expect(hostEl.querySelector('[data-testid="show-fleet-btn"]')).toBeNull();
      expect(
        hostEl.querySelector('[data-testid="optics-drawer-toggle"]'),
      ).not.toBeNull();

      // Swap to Split Horizon while video leads -> heading states Split Horizon + Live Video.
      viewportStore.setPilotLayout("split");
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="pilot-mode-label"]')?.textContent,
      ).toContain("Vehicle · Split Horizon + Live Video");
      viewportStore.setPilotLayout("map");
      flushSync();

      // Pointer drag over full-surface live video is a no-op on cameraPose and tether.
      viewportStore.tetherEntity(quad1.id);
      flushSync();
      const videoOverlayCanvas =
        hostEl.querySelector<HTMLCanvasElement>(".safety-hud-canvas")!;
      videoOverlayCanvas.dispatchEvent(
        new PointerEvent("pointerdown", {
          button: 0,
          clientX: 120,
          clientY: 120,
          pointerId: 1,
          bubbles: true,
        }),
      );
      videoOverlayCanvas.dispatchEvent(
        new PointerEvent("pointermove", {
          clientX: 220,
          clientY: 180,
          pointerId: 1,
          bubbles: true,
        }),
      );
      videoOverlayCanvas.dispatchEvent(
        new PointerEvent("pointerup", {
          button: 0,
          clientX: 220,
          clientY: 180,
          pointerId: 1,
          bubbles: true,
        }),
      );
      flushSync();
      expect(viewportStore.tetheredEntityId).toBe(quad1.id);
      expect(viewportStore.cameraPose).toBeNull();
      viewportStore.tetherEntity(null);
      flushSync();

      const mapToggle = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="pilot-surface-toggle"]',
      )!;
      expect(mapToggle.textContent?.trim()).toBe("Show Map");
      mapToggle.click();
      flushSync();
      expect(deletedSessions).toBe(0);
      expect(
        hostEl.querySelector('[data-testid="pilot-video-element"]'),
      ).toBeNull();
      expect(
        hostEl.querySelector('[data-testid="pilot-mode-label"]')?.textContent,
      ).toContain("Vehicle · Map + Horizon Inset");
      const restoredLayersBtn = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="layers-view-toggle"]',
      )!;
      expect(restoredLayersBtn).not.toBeNull();
      restoredLayersBtn.click();
      flushSync();
      const tiltBtnInMap = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="oblique-pitch-btn"]',
      )!;
      tiltBtnInMap.focus();
      expect(document.activeElement).toBe(tiltBtnInMap);

      expect(mapToggle.textContent?.trim()).toBe("Show Video");
      mapToggle.click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="pilot-video-element"]'),
      ).not.toBeNull();
      expect(
        hostEl.querySelector('[data-testid="layers-view-drawer"]'),
      ).toBeNull();
      // Focus inside unmounted map-only drawer recovers safely to optics-drawer-toggle (never document.body).
      expect(document.activeElement).toBe(
        hostEl.querySelector('[data-testid="optics-drawer-toggle"]'),
      );

      const pauseBtn = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="pilot-video-pause-btn"]',
      )!;
      expect(pauseBtn.textContent?.trim()).toBe("Pause Video");
      pauseBtn.click();
      flushSync();
      expect(deletedSessions).toBe(1);
      expect(
        hostEl.querySelector('[data-testid="pilot-video-status"]')?.textContent,
      ).toContain("Video: Paused");
      expect(
        hostEl.querySelector('[data-testid="pilot-video-element"]'),
      ).toBeNull();

      const resumeBtn = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="pilot-video-pause-btn"]',
      )!;
      expect(resumeBtn.textContent?.trim()).toBe("Resume Video");
      resumeBtn.click();
      await flushAsync();
      expect(
        hostEl.querySelector('[data-testid="pilot-video-status"]')?.textContent,
      ).toContain("Video: Live");

      // 3. Unconfigured Rover #2 displays Unavailable with no Pause/Resume button and tears down quad1's session.
      viewportStore.selectEntity(rover2.id);
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="pilot-video-status"]')?.textContent,
      ).toContain("Video: Unavailable");
      expect(
        hostEl.querySelector('[data-testid="pilot-video-pause-btn"]'),
      ).toBeNull();
      expect(deletedSessions).toBe(2);

      // 4. External contact and poisoned entity withhold ALL video controls and <video> surfaces across Vehicle and Fleet.
      for (const isolatedId of [contactId, poisonedId]) {
        viewportStore.selectEntity(isolatedId);
        viewportStore.setWorkspace("pilot");
        flushSync();
        expect(
          hostEl.querySelector('[data-testid="pilot-video-controls"]'),
        ).toBeNull();
        expect(hostEl.querySelector("video")).toBeNull();

        viewportStore.setWorkspace("cop");
        flushSync();
        expect(
          hostEl.querySelector('[data-testid="cop-video-controls"]'),
        ).toBeNull();
        expect(hostEl.querySelector("video")).toBeNull();
      }

      // 5. Diagnostics and Analysis suspend active WebRTC transport (status !== "live").
      viewportStore.selectEntity(quad1.id);
      viewportStore.setWorkspace("pilot");
      await flushAsync();
      expect(videoStore.status).toBe("live");
      viewportStore.setWorkspace("bench");
      flushSync();
      expect(videoStore.status).toBe("paused");
      expect(videoStore.mediaStream).toBeNull();
      viewportStore.setWorkspace("cortex");
      flushSync();
      expect(videoStore.status).toBe("paused");
    } finally {
      videoStore.dispose();
      unmount(app);
      hostEl.remove();
      telemetryStore.disconnect();
      skgStore.disconnect();
      vi.unstubAllGlobals();
      if (origSrcObject) {
        Object.defineProperty(
          HTMLMediaElement.prototype,
          "srcObject",
          origSrcObject,
        );
      } else {
        Reflect.deleteProperty(HTMLMediaElement.prototype, "srcObject");
      }
    }
  });

  // spec: cop-ui / Zero-dependency browser WHEP live video store, bandwidth-shedding pause control, and Pilot/COP workspace integration
  it("reacts to bare-sysid telemetry key collisions across transition events, negotiation, Live, capacity eviction, reset, and exact-key controls in mounted WorkspaceShell", async () => {
    const ws1Rig = new MockWebSocketRig();
    const ws2Rig = new MockWebSocketRig();
    const telemetryStore = createTelemetryStore({
      url: "ws://127.0.0.1:8081/ws",
      maxVehicles: 2,
      createSocket: ws1Rig.createSocket,
    });
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8082/ws",
      createSocket: ws2Rig.createSocket,
    });
    const viewportStore = createViewportStore({ skgStore });
    telemetryStore.connect();
    skgStore.connect();
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();

    // Graph initially contains ONLY port 14561 for sysid=1 (no second SKG entity).
    const keyA = "v4-127-0-0-1-p14561-s1";
    const keyB = "v4-127-0-0-1-p14562-s1";
    const keyRover2 = "v4-127-0-0-1-p14563-s2";
    const quadA = buildVehicleStoredPayload(
      1,
      { "dc.terms.title": "Quad-14561" },
      { endpoint: "127.0.0.1:14561" },
    );
    const quadExact = buildVehicleStoredPayload(
      2,
      { "dc.terms.title": "Rover-Exact-14563" },
      { endpoint: "127.0.0.1:14563" },
    );
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: quadA.id,
        revision: 1,
        payload: quadA,
      }),
    );
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: quadExact.id,
        revision: 2,
        payload: quadExact,
      }),
    );
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: 2,
      }),
    );

    const pushWs1Transition = (
      vkey: string,
      endpoint: string,
      sysid: number,
      kind: "heartbeat_edge" | "link_lost",
      ts: number,
    ) => {
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: `bbops.telemetry.events.${vkey}`,
          timestamp: ts,
          payload: {
            vehicle_key: vkey,
            endpoint,
            sysid,
            entity_id: `boxbotix.local.robotics.uxs.vehicle.${vkey}`,
            domain: "quadcopter",
            seq: 1,
            msg_id: 0,
            kind,
            reasons: ["authority"],
            armed: kind !== "link_lost",
            authority:
              kind === "link_lost" ? "mcu-failsafe" : "companion-teleop",
            companion_mode:
              kind === "link_lost" ? "hold-position" : "teleop-velocity",
            link_tier:
              kind === "link_lost" ? "mesh-supervisory" : "mesh-high-rate",
            flags: {
              clock_sync_locked: kind !== "link_lost",
              teleop_deadman_clamped: kind === "link_lost",
              crsf_link_healthy: kind !== "link_lost",
              companion_trunk_healthy: kind !== "link_lost",
            },
            failsafes: kind === "link_lost" ? 1 : 0,
            timestamp: ts,
          },
        }),
      );
    };

    const pushWs1Kinematics = (
      vkey: string,
      endpoint: string,
      sysid: number,
      ts: number,
    ) => {
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: `bbops.telemetry.${vkey}`,
          timestamp: ts,
          payload: {
            vehicle_key: vkey,
            endpoint,
            sysid,
            domain: "quadcopter",
            seq: 1,
            msg_id: 31,
            quat_wxyz: [1, 0, 0, 0],
            body_rates: [0, 0, 0],
            ned_xyz: [1, 2, -5],
            ned_vel: [0, 0, 0],
            lat_lon_alt: [37.7749, -122.4194, 25],
            has_global_pos: true,
            hdg_deg: 45,
            timestamp: ts,
          },
        }),
      );
    };

    const origSrcObject = Object.getOwnPropertyDescriptor(
      HTMLMediaElement.prototype,
      "srcObject",
    );
    const srcObjectMap = new WeakMap<HTMLMediaElement, MediaStream | null>();
    Object.defineProperty(HTMLMediaElement.prototype, "srcObject", {
      configurable: true,
      get(this: HTMLMediaElement) {
        return srcObjectMap.get(this) ?? null;
      },
      set(this: HTMLMediaElement, val: MediaStream | null) {
        srcObjectMap.set(this, val);
      },
    });

    let holdSetRemote = false;
    const heldSetRemoteQueue: Array<() => void> = [];
    class AmbiguityPeerConnection {
      static instances: AmbiguityPeerConnection[] = [];
      connectionState: RTCPeerConnectionState = "new";
      iceConnectionState: RTCIceConnectionState = "new";
      iceGatheringState: RTCIceGatheringState = "complete";
      localDescription: RTCSessionDescriptionInit | null = null;
      closed = false;
      stoppedTracks = 0;
      ontrack: ((ev: RTCTrackEvent) => void) | null = null;
      onconnectionstatechange: (() => void) | null = null;
      oniceconnectionstatechange: (() => void) | null = null;
      onicegatheringstatechange: (() => void) | null = null;
      private trackObj: {
        kind: string;
        readyState: string;
        onended: (() => void) | null;
        stop: () => void;
      } | null = null;

      constructor() {
        AmbiguityPeerConnection.instances.push(this);
      }
      addTransceiver(): RTCRtpTransceiver {
        return {} as RTCRtpTransceiver;
      }
      async createOffer(): Promise<RTCSessionDescriptionInit> {
        return { type: "offer", sdp: "v=0\r\nm=video 9 RTP/SAVPF 96\r\n" };
      }
      async setLocalDescription(d: RTCSessionDescriptionInit): Promise<void> {
        this.localDescription = d;
      }
      async setRemoteDescription(): Promise<void> {
        if (holdSetRemote) {
          await new Promise<void>((resolve) => {
            heldSetRemoteQueue.push(resolve);
          });
        }
        if (this.closed) {
          return;
        }
        const trackObj = {
          kind: "video",
          readyState: "live",
          onended: null as (() => void) | null,
          stop: () => {
            trackObj.readyState = "ended";
            this.stoppedTracks += 1;
          },
        };
        this.trackObj = trackObj;
        this.ontrack?.({
          track: this.trackObj as unknown as MediaStreamTrack,
          streams: [
            {
              id: `stream-${AmbiguityPeerConnection.instances.length}`,
            } as unknown as MediaStream,
          ],
        } as unknown as RTCTrackEvent);
        this.connectionState = "connected";
        this.iceConnectionState = "connected";
        this.onconnectionstatechange?.();
      }
      getReceivers(): RTCRtpReceiver[] {
        return this.trackObj
          ? ([{ track: this.trackObj }] as unknown as RTCRtpReceiver[])
          : [];
      }
      close(): void {
        this.closed = true;
        this.connectionState = "closed";
      }
    }

    let resolveDiscovery: ((resp: Response) => void) | null = null;
    const postUrls: string[] = [];
    const deletedUrls: string[] = [];
    vi.stubGlobal("RTCPeerConnection", AmbiguityPeerConnection);
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url === "/video/streams") {
          return new Promise<Response>((resolve) => {
            resolveDiscovery = resolve;
          });
        }
        if (init?.method === "POST") {
          postUrls.push(url);
          const idx = postUrls.length;
          return Promise.resolve(
            new Response("v=0\r\nm=video 9 RTP/SAVPF 96\r\n", {
              status: 201,
              headers: {
                "Content-Type": "application/sdp",
                Location: `/whep/session-${idx}`,
              },
            }),
          );
        }
        if (init?.method === "DELETE") {
          deletedUrls.push(url);
          return Promise.resolve(new Response(null, { status: 200 }));
        }
        return Promise.reject(new Error(`unexpected fetch ${url}`));
      }),
    );

    const flushAsync = async () => {
      await new Promise((r) => setTimeout(r, 15));
      flushSync();
    };

    // 1. Both sysid=1 links known via heartbeat_edge transitions BEFORE /video/streams resolves -> stays Unavailable with 0 POSTs.
    pushWs1Transition(keyA, "127.0.0.1:14561", 1, "heartbeat_edge", 1000);
    pushWs1Transition(keyB, "127.0.0.1:14562", 1, "heartbeat_edge", 1010);
    viewportStore.selectEntity(quadA.id);

    const videoStore = createVideoStreamStore();
    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);
    const app = mount(WorkspaceShell, {
      target: hostEl,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        videoStore,
      },
    });
    flushSync();

    resolveDiscovery!(
      new Response(
        JSON.stringify({
          streams: [
            {
              id: "whep-1",
              vehicle_key: "1",
              sysid: 1,
              has_endpoint: false,
              protocol: "whep",
              media_type: "video",
              whep_url: "http://127.0.0.1:8889/bare-1/whep",
              origin: "http://127.0.0.1:8889",
            },
            {
              id: `whep-${keyRover2}`,
              vehicle_key: keyRover2,
              sysid: 2,
              has_endpoint: true,
              protocol: "whep",
              media_type: "video",
              whep_url: "http://127.0.0.1:8889/exact-2/whep",
              origin: "http://127.0.0.1:8889",
            },
          ],
        }),
        { status: 200, headers: { "Content-Type": "application/json" } },
      ),
    );
    await flushAsync();

    try {
      expect(postUrls).toHaveLength(0);
      expect(videoStore.status).toBe("unavailable");
      expect(videoStore.hasConfiguredStream).toBe(false);
      expect(
        hostEl.querySelector('[data-testid="cop-video-status"]')?.textContent,
      ).toContain("Video: Unavailable");
      expect(
        hostEl.querySelector('[data-testid="cop-video-pause-btn"]'),
      ).toBeNull();

      // 2. telemetryStore.reset() clears the second link -> bare-1 starts negotiating;
      // colliding transition key arriving mid-negotiation (after Location stored) closes immediately + DELETEs once.
      holdSetRemote = true;
      telemetryStore.reset();
      telemetryStore.connect();
      ws1Rig.latest.serverOpen();
      await flushAsync();
      expect(postUrls).toHaveLength(1);
      expect(videoStore.status).toBe("connecting");
      const negotiatingPc = AmbiguityPeerConnection.instances[0]!;
      expect(negotiatingPc.closed).toBe(false);

      pushWs1Transition(keyA, "127.0.0.1:14561", 1, "heartbeat_edge", 2000);
      pushWs1Transition(keyB, "127.0.0.1:14562", 1, "link_lost", 2010);
      flushSync();
      expect(negotiatingPc.closed).toBe(true);
      expect(videoStore.status).toBe("unavailable");
      expect(videoStore.mediaStream).toBeNull();
      expect(deletedUrls).toEqual(["http://127.0.0.1:8889/whep/session-1"]);
      heldSetRemoteQueue.shift()?.();
      await flushAsync();
      expect(deletedUrls).toHaveLength(1);

      // 3. Capacity eviction (maxVehicles=2) evicts link_lost keyB when rover sysid=2 kinematics arrive -> bare-1 becomes unambiguous and reaches Live!
      holdSetRemote = false;
      pushWs1Kinematics(keyRover2, "127.0.0.1:14563", 2, 2020);
      await flushAsync();
      expect(postUrls).toHaveLength(2);
      expect(videoStore.status).toBe("live");
      expect(videoStore.mediaStream).not.toBeNull();
      expect(
        hostEl.querySelector('[data-testid="cop-video-element"]'),
      ).not.toBeNull();
      const livePc1 = AmbiguityPeerConnection.instances[1]!;

      // 4a. Kinematics collision during Live (with ZERO SKG update) immediately closes PC, stops track, clears media, shows Unavailable, and DELETEs session-2.
      pushWs1Kinematics(keyB, "127.0.0.1:14562", 1, 2030);
      flushSync();
      expect(livePc1.closed).toBe(true);
      expect(livePc1.stoppedTracks).toBeGreaterThanOrEqual(1);
      expect(videoStore.status).toBe("unavailable");
      expect(videoStore.mediaStream).toBeNull();
      expect(hostEl.querySelector("video")).toBeNull();
      expect(deletedUrls).toEqual([
        "http://127.0.0.1:8889/whep/session-1",
        "http://127.0.0.1:8889/whep/session-2",
      ]);

      // 4b. Reset back to Live, then transition-only collision (heartbeat_edge only, no kinematics) also closes immediately and stays Unavailable across Fleet -> Vehicle!
      telemetryStore.reset();
      telemetryStore.connect();
      ws1Rig.latest.serverOpen();
      await flushAsync();
      expect(postUrls).toHaveLength(3);
      expect(videoStore.status).toBe("live");
      const livePc2 = AmbiguityPeerConnection.instances[2]!;

      pushWs1Transition(keyB, "127.0.0.1:14562", 1, "heartbeat_edge", 3000);
      flushSync();
      expect(livePc2.closed).toBe(true);
      expect(videoStore.status).toBe("unavailable");
      expect(videoStore.mediaStream).toBeNull();
      expect(deletedUrls).toEqual([
        "http://127.0.0.1:8889/whep/session-1",
        "http://127.0.0.1:8889/whep/session-2",
        "http://127.0.0.1:8889/whep/session-3",
      ]);

      viewportStore.setWorkspace("pilot");
      flushSync();
      expect(videoStore.status).toBe("unavailable");
      expect(
        hostEl.querySelector('[data-testid="pilot-video-status"]')?.textContent,
      ).toContain("Video: Unavailable");
      expect(hostEl.querySelector("video")).toBeNull();

      // 5. Exact-key control: selecting quadExact (bound by exact endpoint key whep-v4-127-0-0-1-p14563-s2) stays Live even when a second sysid=2 peer arrives on port 14564!
      viewportStore.selectEntity(quadExact.id);
      await flushAsync();
      expect(postUrls).toHaveLength(4);
      expect(videoStore.status).toBe("live");
      const exactPc = AmbiguityPeerConnection.instances[3]!;
      pushWs1Kinematics(keyRover2, "127.0.0.1:14563", 2, 4000);
      pushWs1Kinematics("v4-127-0-0-1-p14564-s2", "127.0.0.1:14564", 2, 4010);
      pushWs1Transition(
        "v4-127-0-0-1-p14564-s2",
        "127.0.0.1:14564",
        2,
        "heartbeat_edge",
        4020,
      );
      await flushAsync();
      expect(exactPc.closed).toBe(false);
      expect(videoStore.status).toBe("live");
      expect(deletedUrls).toHaveLength(3);
    } finally {
      videoStore.dispose();
      unmount(app);
      hostEl.remove();
      telemetryStore.disconnect();
      skgStore.disconnect();
      vi.unstubAllGlobals();
      if (origSrcObject) {
        Object.defineProperty(
          HTMLMediaElement.prototype,
          "srcObject",
          origSrcObject,
        );
      } else {
        Reflect.deleteProperty(HTMLMediaElement.prototype, "srcObject");
      }
    }
  });

  // spec: cop-ui / Zero-dependency browser WHEP live video store, bandwidth-shedding pause control, and Pilot/COP workspace integration
  it("keeps WHEP failures latched across routine SKG refreshes in mounted WorkspaceShell and retries strictly on Resume, target change, or surface reactivation", async () => {
    vi.useFakeTimers();
    const ws1Rig = new MockWebSocketRig();
    const ws2Rig = new MockWebSocketRig();
    const telemetryStore = createTelemetryStore({
      url: "ws://127.0.0.1:8081/ws",
      createSocket: ws1Rig.createSocket,
    });
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8082/ws",
      createSocket: ws2Rig.createSocket,
    });
    const viewportStore = createViewportStore({ skgStore });
    telemetryStore.connect();
    skgStore.connect();
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();

    let kvRev = 1;
    const quad1 = buildVehicleStoredPayload(
      1,
      { "dc.terms.title": "Quad-1" },
      { endpoint: "127.0.0.1:14561" },
    );
    const rover2 = buildVehicleStoredPayload(
      2,
      { "dc.terms.title": "Rover-2" },
      { endpoint: "127.0.0.1:14562" },
    );
    for (const v of [quad1, rover2]) {
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: v.id,
          revision: kvRev++,
          payload: v,
        }),
      );
    }
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: kvRev++,
      }),
    );

    const pushFiveGraphRefreshes = () => {
      for (let i = 0; i < 5; i += 1) {
        const updatedRover = buildVehicleStoredPayload(
          2,
          {
            "dc.terms.title": "Rover-2",
            "uxs.kinematics.headingdeg": 10 + i,
          },
          {
            endpoint: "127.0.0.1:14562",
            observedAt: `2026-12-24T12:00:0${i + 2}.000Z`,
          },
        );
        ws2Rig.latest.serverMessage(
          JSON.stringify({
            type: "put",
            bucket: "ENTITY_STATES",
            key: updatedRover.id,
            revision: kvRev++,
            payload: updatedRover,
          }),
        );
        const updatedQuad = buildVehicleStoredPayload(
          1,
          {
            "dc.terms.title": "Quad-1",
            "uxs.kinematics.headingdeg": 100 + i,
          },
          {
            endpoint: "127.0.0.1:14561",
            observedAt: `2026-12-24T12:00:0${i + 2}.500Z`,
          },
        );
        ws2Rig.latest.serverMessage(
          JSON.stringify({
            type: "put",
            bucket: "ENTITY_STATES",
            key: updatedQuad.id,
            revision: kvRev++,
            payload: updatedQuad,
          }),
        );
        flushSync();
      }
    };

    const origSrcObject = Object.getOwnPropertyDescriptor(
      HTMLMediaElement.prototype,
      "srcObject",
    );
    const srcObjectMap = new WeakMap<HTMLMediaElement, MediaStream | null>();
    Object.defineProperty(HTMLMediaElement.prototype, "srcObject", {
      configurable: true,
      get(this: HTMLMediaElement) {
        return srcObjectMap.get(this) ?? null;
      },
      set(this: HTMLMediaElement, val: MediaStream | null) {
        srcObjectMap.set(this, val);
      },
    });

    type PostBehavior =
      | "http-503"
      | "reject-fetch"
      | "missing-location"
      | "reject-sdp"
      | "timeout"
      | "live";
    let postBehavior: PostBehavior = "http-503";

    class LifecyclePeerConnection {
      static instances: LifecyclePeerConnection[] = [];
      connectionState: RTCPeerConnectionState = "new";
      iceConnectionState: RTCIceConnectionState = "new";
      iceGatheringState: RTCIceGatheringState = "complete";
      localDescription: RTCSessionDescriptionInit | null = null;
      closed = false;
      track: {
        kind: string;
        readyState: "live" | "ended";
        onended: (() => void) | null;
        stop: () => void;
      } | null = null;
      ontrack: ((ev: RTCTrackEvent) => void) | null = null;
      onconnectionstatechange: (() => void) | null = null;
      oniceconnectionstatechange: (() => void) | null = null;
      onicegatheringstatechange: (() => void) | null = null;

      constructor() {
        LifecyclePeerConnection.instances.push(this);
      }
      addTransceiver(): RTCRtpTransceiver {
        return {} as RTCRtpTransceiver;
      }
      async createOffer(): Promise<RTCSessionDescriptionInit> {
        return { type: "offer", sdp: "v=0\r\nm=video 9 RTP/SAVPF 96\r\n" };
      }
      async setLocalDescription(d: RTCSessionDescriptionInit): Promise<void> {
        this.localDescription = d;
      }
      async setRemoteDescription(): Promise<void> {
        if (postBehavior === "reject-sdp") {
          throw new DOMException("Invalid SDP answer", "OperationError");
        }
        if (postBehavior === "timeout") {
          // Leave connectionState="new" with no track so 10 s negotiation timeout fires!
          return;
        }
        this.track = {
          kind: "video",
          readyState: "live",
          onended: null,
          stop() {
            this.readyState = "ended";
          },
        };
        this.ontrack?.({
          track: this.track as unknown as MediaStreamTrack,
          streams: [
            {
              id: `live-stream-${LifecyclePeerConnection.instances.length}`,
            } as unknown as MediaStream,
          ],
        } as unknown as RTCTrackEvent);
        this.connectionState = "connected";
        this.iceConnectionState = "connected";
        this.onconnectionstatechange?.();
      }
      getReceivers(): RTCRtpReceiver[] {
        return this.track
          ? ([{ track: this.track }] as unknown as RTCRtpReceiver[])
          : [];
      }
      close(): void {
        this.closed = true;
        this.connectionState = "closed";
      }
    }

    let postCount = 0;
    const deletedUrls: string[] = [];
    vi.stubGlobal("RTCPeerConnection", LifecyclePeerConnection);
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url === "/video/streams") {
          return new Response(
            JSON.stringify({
              streams: [
                {
                  id: "whep-v4-127-0-0-1-p14561-s1",
                  vehicle_key: "v4-127-0-0-1-p14561-s1",
                  sysid: 1,
                  has_endpoint: true,
                  protocol: "whep",
                  media_type: "video",
                  whep_url: "http://127.0.0.1:8889/quad1/whep",
                  origin: "http://127.0.0.1:8889",
                },
                {
                  id: "whep-v4-127-0-0-1-p14562-s2",
                  vehicle_key: "v4-127-0-0-1-p14562-s2",
                  sysid: 2,
                  has_endpoint: true,
                  protocol: "whep",
                  media_type: "video",
                  whep_url: "http://127.0.0.1:8889/rover2/whep",
                  origin: "http://127.0.0.1:8889",
                },
              ],
            }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          );
        }
        if (init?.method === "POST") {
          postCount += 1;
          const seq = postCount;
          if (postBehavior === "http-503") {
            return new Response("gateway unavailable", { status: 503 });
          }
          if (postBehavior === "reject-fetch") {
            throw new TypeError("Failed to fetch");
          }
          if (postBehavior === "missing-location") {
            return new Response("v=0\r\nm=video 9 RTP/SAVPF 96\r\n", {
              status: 201,
              headers: { "Content-Type": "application/sdp" },
            });
          }
          return new Response("v=0\r\nm=video 9 RTP/SAVPF 96\r\n", {
            status: 201,
            headers: {
              "Content-Type": "application/sdp",
              Location: `/whep/s-${seq}`,
            },
          });
        }
        if (init?.method === "DELETE") {
          deletedUrls.push(url);
          return new Response(null, { status: 200 });
        }
        throw new Error(`unexpected fetch ${url}`);
      }),
    );

    const flushMicro = async () => {
      for (let i = 0; i < 25; i += 1) {
        await Promise.resolve();
      }
      flushSync();
    };

    const videoStore = createVideoStreamStore();
    viewportStore.selectEntity(quad1.id);
    viewportStore.setWorkspace("pilot");

    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);
    const app = mount(WorkspaceShell, {
      target: hostEl,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        videoStore,
      },
    });
    await flushMicro();

    try {
      // 1. All 5 initial signaling/negotiation failure modes stay at strictly +1 POST across 5 SKG puts for rover2 + quad1!
      const initialFailureModes: PostBehavior[] = [
        "http-503",
        "reject-fetch",
        "missing-location",
        "reject-sdp",
        "timeout",
      ];
      let expectedPosts = 0;
      for (const [idx, mode] of initialFailureModes.entries()) {
        postBehavior = mode;
        if (idx > 0) {
          // Click explicit Resume Video button in mounted PilotWorkspace to trigger the next single attempt.
          const resumeBtn = hostEl.querySelector<HTMLButtonElement>(
            '[data-testid="pilot-video-pause-btn"]',
          )!;
          expect(resumeBtn.textContent?.trim()).toBe("Resume Video");
          resumeBtn.click();
        }
        expectedPosts += 1;
        await flushMicro();
        if (mode === "timeout") {
          expect(videoStore.status).toBe("connecting");
          vi.advanceTimersByTime(10_050);
          await flushMicro();
        }

        expect(postCount, `mode=${mode} before refreshes`).toBe(expectedPosts);
        expect(videoStore.status, `mode=${mode}`).toBe("unavailable");
        expect(
          hostEl.querySelector('[data-testid="pilot-video-status"]')
            ?.textContent,
          `mode=${mode}`,
        ).toContain("Video: Unavailable");
        expect(hostEl.querySelector("video"), `mode=${mode}`).toBeNull();

        // Five routine SKG puts on rover2 and quad1 (plus Fleet <-> Vehicle switch) MUST NOT trigger extra POSTs!
        pushFiveGraphRefreshes();
        await flushMicro();
        viewportStore.setWorkspace("cop");
        flushSync();
        await flushMicro();
        expect(
          hostEl.querySelector('[data-testid="cop-video-status"]')?.textContent,
          `mode=${mode} in Fleet`,
        ).toContain("Video: Unavailable");
        viewportStore.setWorkspace("pilot");
        flushSync();
        await flushMicro();
        expect(postCount, `mode=${mode} after refreshes`).toBe(expectedPosts);
        expect(videoStore.status, `mode=${mode} after refreshes`).toBe(
          "unavailable",
        );
      }

      // 2. Post-Live failure modes (peer failed, ICE disconnected, and track.onended) AFTER an intermediate Live SKG put:
      // none may bounce back to Live on flush or across 5 subsequent SKG puts, and each recovers via one of the 3 allowed triggers!
      postBehavior = "live";
      const postLiveCases: Array<{
        triggerFailure: (pc: LifecyclePeerConnection) => void;
        recoverVia: "resume-button" | "target-change" | "surface-reactivation";
      }> = [
        {
          triggerFailure: (pc) => {
            pc.connectionState = "failed";
            pc.onconnectionstatechange?.();
          },
          recoverVia: "resume-button",
        },
        {
          triggerFailure: (pc) => {
            pc.iceConnectionState = "disconnected";
            pc.oniceconnectionstatechange?.();
          },
          recoverVia: "target-change",
        },
        {
          triggerFailure: (pc) => {
            pc.track!.readyState = "ended";
            pc.track!.onended?.();
          },
          recoverVia: "surface-reactivation",
        },
      ];

      // First enter Live via Resume Video button.
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="pilot-video-pause-btn"]',
        )!
        .click();
      expectedPosts += 1;
      await flushMicro();
      expect(videoStore.status).toBe("live");
      expect(postCount).toBe(expectedPosts);

      for (const { triggerFailure, recoverVia } of postLiveCases) {
        // Deliver routine SKG refreshes WHILE Live (exercising the active-session guard inside WorkspaceShell's $effect!).
        pushFiveGraphRefreshes();
        await flushMicro();
        expect(videoStore.status).toBe("live");
        expect(postCount).toBe(expectedPosts);

        const activePc =
          LifecyclePeerConnection.instances[
            LifecyclePeerConnection.instances.length - 1
          ]!;
        const deletesBefore = deletedUrls.length;

        // Trigger runtime failure without operator input -> MUST stay Unavailable across flush AND across 5 more SKG refreshes!
        triggerFailure(activePc);
        flushSync();
        await flushMicro();
        expect(activePc.closed, `recoverVia=${recoverVia}`).toBe(true);
        expect(deletedUrls.length, `recoverVia=${recoverVia}`).toBe(
          deletesBefore + 1,
        );
        expect(videoStore.status, `recoverVia=${recoverVia}`).toBe(
          "unavailable",
        );
        expect(videoStore.mediaStream, `recoverVia=${recoverVia}`).toBeNull();
        expect(
          hostEl.querySelector("video"),
          `recoverVia=${recoverVia}`,
        ).toBeNull();
        expect(
          hostEl.querySelector('[data-testid="pilot-video-status"]')
            ?.textContent,
        ).toContain("Video: Unavailable");
        expect(postCount, `recoverVia=${recoverVia} post-failure flush`).toBe(
          expectedPosts,
        );

        pushFiveGraphRefreshes();
        await flushMicro();
        expect(
          postCount,
          `recoverVia=${recoverVia} after 5 graph refreshes`,
        ).toBe(expectedPosts);
        expect(videoStore.status).toBe("unavailable");

        // Now exercise the designated recovery trigger!
        if (recoverVia === "resume-button") {
          hostEl
            .querySelector<HTMLButtonElement>(
              '[data-testid="pilot-video-pause-btn"]',
            )!
            .click();
          expectedPosts += 1;
          await flushMicro();
        } else if (recoverVia === "target-change") {
          viewportStore.selectEntity(rover2.id);
          expectedPosts += 1;
          await flushMicro();
          expect(videoStore.status).toBe("live");
          viewportStore.selectEntity(quad1.id);
          expectedPosts += 1;
          await flushMicro();
        } else {
          // surface-reactivation: Vehicle -> Diagnostics (bench) -> Vehicle
          viewportStore.setWorkspace("bench");
          flushSync();
          await flushMicro();
          expect(postCount).toBe(expectedPosts);
          viewportStore.setWorkspace("pilot");
          expectedPosts += 1;
          flushSync();
          await flushMicro();
        }

        expect(videoStore.status, `recovered via ${recoverVia}`).toBe("live");
        expect(postCount, `recovered via ${recoverVia}`).toBe(expectedPosts);
        expect(
          hostEl.querySelector('[data-testid="pilot-video-element"]'),
        ).not.toBeNull();
      }
    } finally {
      videoStore.dispose();
      unmount(app);
      hostEl.remove();
      telemetryStore.disconnect();
      skgStore.disconnect();
      vi.unstubAllGlobals();
      vi.useRealTimers();
      if (origSrcObject) {
        Object.defineProperty(
          HTMLMediaElement.prototype,
          "srcObject",
          origSrcObject,
        );
      } else {
        Reflect.deleteProperty(HTMLMediaElement.prototype, "srcObject");
      }
    }
  });

  // spec: cop-ui / Gapless ENTITY_STATES SKG store, external contact separation, and GraphQL client
  // spec: cop-ui / Primary attitude HUD, 4-state ControlAuthority banner, and external contact UI isolation
  // spec: cop-ui / Fleet health readiness, per-vehicle observation freshness, and last-known fault retention
  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  it("carries <host:port> across Roster, headers, ControlPanel, and confirmations on collisions, aligns P2 readiness with Engage Teleop, releases once on Escape inside SITL drawer, and matches live-video stale lock copy to the 5 buttons across pending/Disarm/signing/P4 transitions (#137)", async () => {
    vi.useFakeTimers();
    let clockMs = Date.parse("2026-12-25T12:15:00.000Z");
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
      initialBackoffMs: 25,
      maxBackoffMs: 50,
      now: () => clockMs,
    });
    const viewportStore = createViewportStore({ skgStore });

    // Real reactive WHEP VideoStreamStore backed by in-memory stubbed WebRTC/fetch for v4-127-0-0-1-p14561-s1.
    const syntheticStream = { id: "whep-137" } as unknown as MediaStream;
    class StubWhepPeerConnection {
      connectionState: RTCPeerConnectionState = "new";
      iceConnectionState: RTCIceConnectionState = "new";
      iceGatheringState: RTCIceGatheringState = "complete";
      localDescription: RTCSessionDescriptionInit | null = null;
      ontrack: ((ev: RTCTrackEvent) => void) | null = null;
      onconnectionstatechange: (() => void) | null = null;
      oniceconnectionstatechange: (() => void) | null = null;
      onicegatheringstatechange: (() => void) | null = null;
      addTransceiver(): RTCRtpTransceiver {
        return {} as RTCRtpTransceiver;
      }
      async createOffer(): Promise<RTCSessionDescriptionInit> {
        return { type: "offer", sdp: "v=0\r\nm=video 9 RTP/SAVPF 96\r\n" };
      }
      async setLocalDescription(d: RTCSessionDescriptionInit): Promise<void> {
        this.localDescription = d;
      }
      async setRemoteDescription(): Promise<void> {
        this.ontrack?.({
          track: {
            kind: "video",
            readyState: "live",
            onended: null,
            stop: () => {},
          } as unknown as MediaStreamTrack,
          streams: [syntheticStream],
        } as unknown as RTCTrackEvent);
        this.connectionState = "connected";
        this.iceConnectionState = "connected";
        this.onconnectionstatechange?.();
      }
      getReceivers(): RTCRtpReceiver[] {
        return [];
      }
      close(): void {}
    }
    vi.stubGlobal("RTCPeerConnection", StubWhepPeerConnection);
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url === "/video/streams") {
          return new Response(
            JSON.stringify({
              streams: [
                {
                  id: "whep-v4-127-0-0-1-p14561-s1",
                  vehicle_key: "v4-127-0-0-1-p14561-s1",
                  sysid: 1,
                  has_endpoint: true,
                  protocol: "whep",
                  media_type: "video",
                  whep_url: "http://127.0.0.1:8889/quad1/whep",
                  origin: "http://127.0.0.1:8889",
                },
              ],
            }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          );
        }
        if (init?.method === "POST") {
          return new Response("v=0\r\nm=video 9 RTP/SAVPF 96\r\n", {
            status: 201,
            headers: {
              "Content-Type": "application/sdp",
              Location: "/quad1/whep/s1",
            },
          });
        }
        if (init?.method === "DELETE") {
          return new Response(null, { status: 200 });
        }
        throw new Error(`unexpected fetch ${url}`);
      }),
    );
    const videoStore = createVideoStreamStore();

    const teleopCalls: Array<Record<string, unknown>> = [];
    const commandCalls: Array<Record<string, unknown>> = [];
    let holdCommandPromise = false;
    const resolvers: {
      heldCommand:
        | ((res: {
            ok: true;
            result: {
              command_id: string;
              sysid: number;
              vehicle_id?: string;
              cmd_id: number;
              action: string;
              phase: "pending";
              detail: string;
              issued_ms: number;
            };
          }) => void)
        | null;
      stalledRenewal:
        | ((res: {
            ok: true;
            result: {
              sysid: number;
              vehicle_id?: string;
              lease_active: boolean;
              expires_ms: number;
            };
          }) => void)
        | null;
    } = {
      heldCommand: null,
      stalledRenewal: null,
    };
    let signingActiveOnHost = false;
    let signingHoldoffMs = 0;
    let signingClockLocked = true;
    let stallRenewal = false;
    let cmdSeq = 0;

    const controlClient = {
      async submitCommand(req: {
        sysid: number;
        vehicle_id?: string;
        action: string;
      }) {
        commandCalls.push({ ...req });
        cmdSeq += 1;
        const commandId = `boxbotix.local.robotics.uxs.command.s${req.sysid}t100nbootc${cmdSeq}`;
        const wire = {
          ok: true as const,
          result: {
            command_id: commandId,
            sysid: req.sysid,
            ...(req.vehicle_id ? { vehicle_id: req.vehicle_id } : {}),
            cmd_id: req.action === "disarm" ? 400 : 17,
            action: req.action,
            phase: "pending" as const,
            detail: "Awaiting #77 COMMAND_ACK",
            issued_ms: clockMs,
          },
        };
        if (holdCommandPromise) {
          return await new Promise<typeof wire>((resolve) => {
            resolvers.heldCommand = resolve;
          });
        }
        return wire;
      },
      async submitTeleop(req: {
        sysid: number;
        vehicle_id?: string;
        session?: string;
        seq?: number;
        engage?: boolean;
        stop?: boolean;
      }) {
        teleopCalls.push({ ...req });
        if (stallRenewal && !req.engage && !req.stop) {
          return await new Promise<{
            ok: true;
            result: {
              sysid: number;
              vehicle_id?: string;
              lease_active: boolean;
              expires_ms: number;
            };
          }>((resolve) => {
            resolvers.stalledRenewal = resolve;
          });
        }
        return {
          ok: true as const,
          result: {
            sysid: req.sysid,
            ...(req.vehicle_id ? { vehicle_id: req.vehicle_id } : {}),
            lease_active: !req.stop,
            expires_ms: clockMs + 240,
          },
        };
      },
      async getStatus(sysid?: number, vehicleId?: string) {
        return {
          ok: true as const,
          result: {
            signing_active: signingActiveOnHost,
            holdoff_ms: 5000,
            server_now_ms: clockMs,
            vehicles:
              sysid !== undefined
                ? [
                    {
                      ...(vehicleId ? { vehicle_id: vehicleId } : {}),
                      sysid,
                      signing_active: signingActiveOnHost,
                      clock_sync_locked: signingClockLocked,
                      link_lost: false,
                      holdoff_remaining_ms: signingHoldoffMs,
                    },
                  ]
                : [],
          },
        };
      },
    };

    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);
    const app = mount(WorkspaceShell, {
      target: hostEl,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        videoStore,
        controlClient: controlClient as never,
        now: () => clockMs,
      },
    });

    const flushMicro = async () => {
      for (let i = 0; i < 8; i += 1) {
        await Promise.resolve();
      }
      flushSync();
      await Promise.resolve();
      await Promise.resolve();
      flushSync();
    };

    const readEnabledButtonLabels = (): string[] => {
      const pairs: ReadonlyArray<[string, string]> = [
        ["cmd-arm", "Arm"],
        ["cmd-hold-position", "Hold Position"],
        ["cmd-mode-teleop", "Teleop Mode"],
        ["cmd-mode-autonomous", "Auto Mode"],
        ["cmd-disarm", "Disarm"],
      ];
      return pairs
        .filter(([tid]) => {
          const btn = hostEl.querySelector(
            `[data-testid="${tid}"]`,
          ) as HTMLButtonElement | null;
          return Boolean(btn && !btn.disabled);
        })
        .map(([, label]) => label);
    };

    try {
      Object.defineProperty(window, "innerWidth", {
        value: 1440,
        configurable: true,
      });
      Object.defineProperty(window, "innerHeight", {
        value: 900,
        configurable: true,
      });
      window.dispatchEvent(new Event("resize"));

      telemetryStore.connect();
      skgStore.connect();
      ws1Rig.latest.serverOpen();
      ws2Rig.latest.serverOpen();
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 0,
        }),
      );
      flushSync();

      // 1. Synced with zero vehicles -> Connected · waiting for vehicles (never Live (0) or FLEET NOMINAL).
      expect(
        hostEl.querySelector('[data-testid="stream-pill-telemetry"]')
          ?.textContent,
      ).toContain("Telemetry: Connected · waiting for vehicles");
      expect(
        hostEl.querySelector('[data-testid="fleet-health-badge"]')?.textContent,
      ).toContain("Connected · waiting for vehicles");

      // 2. Ingest two live vehicles colliding on sysid=1 across 127.0.0.1:14561 and 127.0.0.1:14562!
      const putVehicle = (
        endpoint: string,
        sysid: number,
        overrides: Record<string, unknown>,
        rev: number,
        obsMs = clockMs,
      ) => {
        const obsIso = new Date(obsMs).toISOString();
        const payload = buildVehicleStoredPayload(
          sysid,
          {
            "uxs.domain.kind": "quadcopter",
            "uxs.authority.state": "companion-teleop",
            "uxs.link.tier": "sitl-local",
            "uxs.health.armed": true,
            "uxs.health.crcerrors": 0,
            ...overrides,
          },
          { endpoint, observedAt: obsIso },
        );
        ws2Rig.latest.serverMessage(
          JSON.stringify({
            type: "put",
            bucket: "ENTITY_STATES",
            key: payload.id,
            revision: rev,
            payload,
          }),
        );
        return payload;
      };

      let rev = 1;
      const vehA = putVehicle(
        "127.0.0.1:14561",
        1,
        { "dc.terms.title": "UXS-1" },
        rev++,
      );
      const vehB = putVehicle(
        "127.0.0.1:14562",
        1,
        {
          "dc.terms.title": "UXS-1",
          "uxs.link.tier": "direct-bench",
          "uxs.health.armed": false,
        },
        rev++,
      );
      flushSync();

      expect(
        hostEl.querySelector('[data-testid="stream-pill-telemetry"]')
          ?.textContent,
      ).toContain("Telemetry: Live (2)");

      // Roster & Filmstrip disambiguate both #1 vehicles by <host:port>, placing <host:port> on its dedicated unclipped line.
      const rosterBtns = Array.from(
        hostEl.querySelectorAll('[data-testid="cop-roster-vehicle"]'),
      );
      expect(rosterBtns[0]?.textContent).toContain("#1 UXS-1");
      expect(
        rosterBtns[0]
          ?.querySelector('[data-testid="cop-roster-endpoint"]')
          ?.textContent?.trim(),
      ).toBe("127.0.0.1:14561");
      expect(rosterBtns[1]?.textContent).toContain("#1 UXS-1");
      expect(
        rosterBtns[1]
          ?.querySelector('[data-testid="cop-roster-endpoint"]')
          ?.textContent?.trim(),
      ).toBe("127.0.0.1:14562");

      // Select vehA in Fleet: ControlPanel is unmounted, so armed fresh P2 uses neutral "Manual mode selected" (unknown signing eligibility).
      viewportStore.selectEntity(vehA.id);
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="vehicle-authority-banner"]')
          ?.textContent,
      ).toContain("UXS #1 · 127.0.0.1:14561 · quadcopter");
      expect(
        hostEl
          .querySelector('[data-testid="authority-badge"]')
          ?.textContent?.trim(),
      ).toBe("Manual mode selected");
      expect(
        hostEl
          .querySelector('[data-testid="authority-badge"]')
          ?.getAttribute("title"),
      ).toBe("P2 CompanionTeleop · companion-teleop");
      expect(
        hostEl.querySelector('[data-testid="cop-summary-identity"]')
          ?.textContent,
      ).toContain("UXS #1 · 127.0.0.1:14561");

      // Diagnostics header, provenance, and draft summary carry <host:port> on collision.
      viewportStore.setWorkspace("bench");
      flushSync();
      (
        hostEl.querySelector(
          '[data-testid="bench-tuning-toggle"]',
        ) as HTMLButtonElement
      ).click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="bench-workspace"]')?.textContent,
      ).toContain("UXS #1 · 127.0.0.1:14561 · quadcopter");
      expect(
        hostEl.querySelector('[data-testid="bench-provenance-headline"]')
          ?.textContent,
      ).toContain("UXS #1 · 127.0.0.1:14561");
      expect(
        hostEl.querySelector('[data-testid="bench-change-summary"]')
          ?.textContent,
      ).toContain("Target UXS #1 · 127.0.0.1:14561 (quadcopter)");

      // 3. Switch to Vehicle (PilotWorkspace): check P2 authority vs actual Engage Teleop button across disarmed Bench, supervisory, signing warmup, ready, engaged, Escape inside SITL drawer, and renewal!
      viewportStore.selectEntity(vehB.id); // disarmed direct-bench P2
      viewportStore.setWorkspace("pilot");
      flushSync();
      await flushMicro();

      const engageBtn = () =>
        hostEl.querySelector(
          '[data-testid="teleop-engage-btn"]',
        ) as HTMLButtonElement | null;
      const topbarAuth = () =>
        hostEl
          .querySelector('[data-testid="authority-badge"]')
          ?.textContent?.trim() ?? "";

      // Disarmed Bench: Engage disabled -> "Manual mode selected · disarmed" (never "Manual control ready").
      expect(engageBtn()?.disabled).toBe(true);
      expect(topbarAuth()).toBe("Manual mode selected · disarmed");
      expect(
        hostEl.querySelector('[data-testid="vehicle-hud"]')?.textContent,
      ).toContain("SYS#1 · 127.0.0.1:14562 · quadcopter");
      expect(
        hostEl.querySelector('[data-testid="control-panel"]')?.textContent,
      ).toContain("UXS #1 · 127.0.0.1:14562 · quadcopter");

      // Supervisory P2 on vehB -> Engage collapsed -> "Manual mode selected · supervisory link".
      putVehicle(
        "127.0.0.1:14562",
        1,
        {
          "dc.terms.title": "UXS-1",
          "uxs.link.tier": "mesh-supervisory",
          "uxs.health.armed": true,
        },
        rev++,
      );
      flushSync();
      expect(engageBtn()).toBeNull();
      expect(topbarAuth()).toBe("Manual mode selected · supervisory link");

      // Switch to armed sitl-local vehA with host signing warmup active (after WS #1 reconnect re-fetches /control/status) -> Engage disabled -> "Manual mode selected · signing warmup".
      signingActiveOnHost = true;
      signingHoldoffMs = 3_000;
      viewportStore.selectEntity(vehA.id);
      ws1Rig.latest.serverDrop(1006, "reconnect");
      await vi.advanceTimersByTimeAsync(600);
      ws1Rig.latest.serverOpen();
      flushSync();
      await flushMicro();
      expect(engageBtn()?.disabled).toBe(true);
      expect(topbarAuth()).toBe("Manual mode selected · signing warmup");

      // Clear signing warmup -> Engage enabled -> "Manual control ready"!
      signingActiveOnHost = false;
      signingHoldoffMs = 0;
      ws1Rig.latest.serverDrop(1006, "reconnect");
      await vi.advanceTimersByTimeAsync(600);
      ws1Rig.latest.serverOpen();
      flushSync();
      await flushMicro();
      expect(engageBtn()?.disabled).toBe(false);
      expect(topbarAuth()).toBe("Manual control ready");

      // Engage teleop on vehA -> "Manual control active · Esc to release" in BOTH topbar and ControlPanel!
      engageBtn()!.click();
      await flushMicro();
      expect(
        hostEl
          .querySelector('[data-testid="control-panel"]')
          ?.getAttribute("data-engaged"),
      ).toBe("true");
      expect(topbarAuth()).toBe("Manual control active · Esc to release");
      expect(
        hostEl.querySelector('[data-testid="control-engagement-banner"]')
          ?.textContent,
      ).toContain("Manual control active · Esc to release");

      // Open SITL drawer, focus inside #sitl-lab-drawer, verify movement key 'w' outside padEl stays scoped (0 motion),
      // and press unmodified Escape inside #sitl-lab-drawer: releases teleop ONCE AND closes drawer + returns focus to sitl-lab-toggle!
      const sitlToggle = hostEl.querySelector(
        '[data-testid="sitl-lab-toggle"]',
      ) as HTMLButtonElement;
      sitlToggle.focus();
      sitlToggle.click();
      flushSync();
      const sitlDrawer = hostEl.querySelector(
        '[data-testid="sitl-lab-drawer"]',
      ) as HTMLElement;
      expect(sitlDrawer).not.toBeNull();
      const sitlBlackoutBtn = sitlDrawer.querySelector(
        '[data-testid="sitl-blackout-btn"]',
      ) as HTMLButtonElement;
      sitlBlackoutBtn.focus();
      expect(
        hostEl
          .querySelector('[data-testid="control-panel"]')
          ?.getAttribute("data-engaged"),
      ).toBe("true");

      // Movement key inside SITL drawer does NOT drive teleop axes.
      sitlBlackoutBtn.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "w",
          bubbles: true,
          cancelable: true,
        }),
      );
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="teleop-axes-readout"]')
          ?.textContent,
      ).toContain("vx: 0.0 m/s");

      const stopCountBeforeEsc = teleopCalls.filter(
        (c) => c.stop === true,
      ).length;
      const escInsideDrawer = new KeyboardEvent("keydown", {
        key: "Escape",
        bubbles: true,
        cancelable: true,
      });
      sitlBlackoutBtn.dispatchEvent(escInsideDrawer);
      await flushMicro();

      expect(teleopCalls.filter((c) => c.stop === true).length).toBe(
        stopCountBeforeEsc + 1,
      );
      expect(
        hostEl
          .querySelector('[data-testid="control-panel"]')
          ?.getAttribute("data-engaged"),
      ).toBe("false");
      expect(
        hostEl.querySelector('[data-testid="sitl-lab-drawer"]'),
      ).toBeNull();
      expect(document.activeElement).toBe(sitlToggle);
      expect(topbarAuth()).toBe("Manual control ready");

      // Re-engage and stall renewal past 240ms confirmed lease window -> leaseRenewalPending: "Manual mode selected · awaiting lease renewal".
      stallRenewal = true;
      engageBtn()!.click();
      await flushMicro();
      expect(topbarAuth()).toBe("Manual control active · Esc to release");
      clockMs += 250;
      await vi.advanceTimersByTimeAsync(250);
      flushSync();
      expect(topbarAuth()).toBe(
        "Manual mode selected · awaiting lease renewal",
      );
      stallRenewal = false;
      resolvers.stalledRenewal?.({
        ok: true,
        result: {
          sysid: 1,
          vehicle_id: "v4-127-0-0-1-p14561-s1",
          lease_active: true,
          expires_ms: clockMs + 240,
        },
      });
      await flushMicro();
      expect(topbarAuth()).toBe("Manual control active · Esc to release");

      // 4. Live WHEP video + observation_timeout before link_lost:
      //    - Active teleop zeros and disengages and requires explicit re-engagement;
      //    - Compare stale live-video message directly against the 5 buttons across:
      //      (a) armed idle, (b) during Disarm submission, (c) pending Disarm,
      //      (d) pending standard command armed vs disarmed + later #77 ACK without fabricated PREEMPTED,
      //      (e) signing blocking motion while Hold Position remains available.
      await flushMicro();
      expect(videoStore.status).toBe("live");
      clockMs += 6_000;
      await vi.advanceTimersByTimeAsync(1_050);
      flushSync();
      await flushMicro();

      // Teleop zeroed and disengaged on observation_timeout; vehA (sitl-local, 4s threshold) is stale (6s) while vehB (mesh-supervisory, 11s threshold) is still fresh -> Telemetry: Partial (1/2 live).
      expect(
        hostEl
          .querySelector('[data-testid="control-panel"]')
          ?.getAttribute("data-engaged"),
      ).toBe("false");
      expect(engageBtn()?.disabled).toBe(true);
      expect(topbarAuth()).toBe("Manual mode selected · vehicle data stale");
      expect(
        hostEl.querySelector('[data-testid="stream-pill-telemetry"]')
          ?.textContent,
      ).toContain("Telemetry: Partial (1/2 live)");

      const readLiveVideoNotices = () => ({
        banner:
          hostEl
            .querySelector('[data-testid="vehicle-freshness-badge"]')
            ?.textContent?.trim() ?? "",
        pilot:
          hostEl
            .querySelector('[data-testid="pilot-freshness-chip"]')
            ?.textContent?.trim() ?? "",
        pad:
          hostEl
            .querySelector('[data-testid="teleop-pad-hint"]')
            ?.textContent?.trim() ?? "",
      });

      // (a) Before Disarm submission (armed P2, observation_timeout, !linkLost): 4 buttons enabled -> exact match!
      expect(readEnabledButtonLabels()).toEqual([
        "Hold Position",
        "Teleop Mode",
        "Auto Mode",
        "Disarm",
      ]);
      expect(readLiveVideoNotices()).toEqual({
        banner:
          "Video live · vehicle data 6s old · manual control locked (Hold Position, Teleop Mode, Auto Mode, Disarm available)",
        pilot:
          "Video live · vehicle data 6s old · manual control locked (Hold Position, Teleop Mode, Auto Mode, Disarm available)",
        pad: "Video live · vehicle data 6s old · manual control locked (Hold Position, Teleop Mode, Auto Mode, Disarm available)",
      });

      // (b) During Disarm HTTP submission (submittingAction === "disarm") after 600 ms hold on stale Quadcopter: ALL 5 buttons disabled -> "controls locked"!
      const holdButtonFor600ms = async (btn: HTMLButtonElement) => {
        btn.dispatchEvent(
          new PointerEvent("pointerdown", {
            button: 0,
            isPrimary: true,
            pointerId: 91,
            bubbles: true,
          }),
        );
        flushSync();
        await vi.advanceTimersByTimeAsync(600);
        flushSync();
        window.dispatchEvent(
          new PointerEvent("pointerup", {
            button: 0,
            isPrimary: true,
            pointerId: 91,
            bubbles: true,
          }),
        );
        flushSync();
      };
      holdCommandPromise = true;
      await holdButtonFor600ms(
        hostEl.querySelector('[data-testid="cmd-disarm"]') as HTMLButtonElement,
      );
      flushSync();
      expect(readEnabledButtonLabels()).toEqual([]);
      expect(readLiveVideoNotices()).toEqual({
        banner: "Video live · vehicle data 6s old · controls locked",
        pilot: "Video live · vehicle data 6s old · controls locked",
        pad: "Video live · vehicle data 6s old · controls locked",
      });

      // (c) After Disarm HTTP submission resolves to pending (vehicle still armed): only Disarm enabled -> "(Disarm available)" while PENDING status with <host:port> is retained!
      holdCommandPromise = false;
      const disarmPendingId = `boxbotix.local.robotics.uxs.command.s1t100nbootc${cmdSeq}`;
      resolvers.heldCommand?.({
        ok: true,
        result: {
          command_id: disarmPendingId,
          sysid: 1,
          vehicle_id: "v4-127-0-0-1-p14561-s1",
          cmd_id: 400,
          action: "disarm",
          phase: "pending",
          detail: "Awaiting #77 COMMAND_ACK",
          issued_ms: clockMs,
        },
      });
      await flushMicro();
      expect(readEnabledButtonLabels()).toEqual(["Disarm"]);
      expect(readLiveVideoNotices().pad).toBe(
        "Video live · vehicle data 6s old · manual control locked (Disarm available)",
      );
      expect(
        hostEl.querySelector('[data-testid="control-command-status"]')
          ?.textContent,
      ).toContain("UXS #1 · 127.0.0.1:14561");
      expect(
        hostEl
          .querySelector('[data-testid="control-command-status"]')
          ?.getAttribute("data-phase"),
      ).toBe("pending");

      // Settle Disarm via #77 COMMAND_ACK (ackresult=0) on ENTITY_STATES -> COMMAND ACCEPTED with disambiguated target!
      const emitCommandEntity = (
        id: string,
        action: string,
        phase: string,
        ackResult: number,
        detail: string,
      ) => {
        const tsIso = new Date(clockMs).toISOString();
        ws2Rig.latest.serverMessage(
          JSON.stringify({
            type: "put",
            bucket: "ENTITY_STATES",
            key: id,
            revision: rev++,
            payload: {
              id,
              triples: [
                {
                  subject: id,
                  predicate: "uxs.command.sysid",
                  object: 1,
                  source: "control",
                  timestamp: tsIso,
                  confidence: 1,
                },
                {
                  subject: id,
                  predicate: "uxs.command.target",
                  object: vehA.id,
                  source: "control",
                  timestamp: tsIso,
                  confidence: 1,
                },
                {
                  subject: id,
                  predicate: "uxs.command.peer",
                  object: "127.0.0.1:14561",
                  source: "control",
                  timestamp: tsIso,
                  confidence: 1,
                },
                {
                  subject: id,
                  predicate: "uxs.command.cmdid",
                  object: action === "disarm" ? 400 : 17,
                  source: "control",
                  timestamp: tsIso,
                  confidence: 1,
                },
                {
                  subject: id,
                  predicate: "uxs.command.action",
                  object: action,
                  source: "control",
                  timestamp: tsIso,
                  confidence: 1,
                },
                {
                  subject: id,
                  predicate: "uxs.command.phase",
                  object: phase,
                  source: "control",
                  timestamp: tsIso,
                  confidence: 1,
                },
                {
                  subject: id,
                  predicate: "uxs.command.ackresult",
                  object: ackResult,
                  source: "control",
                  timestamp: tsIso,
                  confidence: 1,
                },
                {
                  subject: id,
                  predicate: "uxs.command.detail",
                  object: detail,
                  source: "control",
                  timestamp: tsIso,
                  confidence: 1,
                },
                {
                  subject: id,
                  predicate: "uxs.command.issuedms",
                  object: clockMs,
                  source: "control",
                  timestamp: tsIso,
                  confidence: 1,
                },
                {
                  subject: id,
                  predicate: "uxs.command.updatedms",
                  object: clockMs,
                  source: "control",
                  timestamp: tsIso,
                  confidence: 1,
                },
              ],
            },
          }),
        );
      };
      emitCommandEntity(disarmPendingId, "disarm", "confirmed", 0, "Accepted");
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="control-command-status"]')
          ?.textContent,
      ).toContain("COMMAND ACCEPTED");
      expect(
        hostEl.querySelector('[data-testid="control-command-target"]')
          ?.textContent,
      ).toContain("UXS #1 · 127.0.0.1:14561");

      // (d) Refresh vehA live, issue Hold Position (pending), then cross observation_timeout BEFORE link_lost,
      //     both while ARMED (only Disarm enabled) and while DISARMED (0 buttons enabled -> controls locked),
      //     and verify pending evidence settles to COMMAND ACCEPTED on later #77 ACK without fabricated PREEMPTED!
      putVehicle("127.0.0.1:14561", 1, { "dc.terms.title": "UXS-1" }, rev++);
      flushSync();
      (
        hostEl.querySelector(
          '[data-testid="cmd-hold-position"]',
        ) as HTMLButtonElement
      ).click();
      await flushMicro();
      const holdArmedId = `boxbotix.local.robotics.uxs.command.s1t100nbootc${cmdSeq}`;
      expect(
        hostEl
          .querySelector('[data-testid="control-command-status"]')
          ?.getAttribute("data-phase"),
      ).toBe("pending");

      clockMs += 6_000;
      await vi.advanceTimersByTimeAsync(1_050);
      flushSync();
      // Armed + pending Hold Position on observation_timeout: NOT preempted, only Disarm enabled; vehB (>11s) is now also stale -> (0/2 live)!
      expect(
        hostEl.querySelector('[data-testid="stream-pill-telemetry"]')
          ?.textContent,
      ).toContain("(0/2 live)");
      expect(
        hostEl
          .querySelector('[data-testid="control-command-status"]')
          ?.getAttribute("data-phase"),
      ).toBe("pending");
      expect(readEnabledButtonLabels()).toEqual(["Disarm"]);
      expect(readLiveVideoNotices().pad).toBe(
        "Video live · vehicle data 6s old · manual control locked (Disarm available)",
      );

      // Later #77 ACK resolves Hold Position to COMMAND ACCEPTED despite stale timeout!
      emitCommandEntity(
        holdArmedId,
        "hold-position",
        "confirmed",
        0,
        "Accepted",
      );
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="control-command-status"]')
          ?.textContent,
      ).toContain("COMMAND ACCEPTED");

      // Now disarmed + pending Hold Position across observation_timeout -> 0 buttons enabled -> "controls locked", then settles on ACK!
      putVehicle(
        "127.0.0.1:14561",
        1,
        { "dc.terms.title": "UXS-1", "uxs.health.armed": false },
        rev++,
      );
      flushSync();
      (
        hostEl.querySelector(
          '[data-testid="cmd-hold-position"]',
        ) as HTMLButtonElement
      ).click();
      await flushMicro();
      const holdDisarmedId = `boxbotix.local.robotics.uxs.command.s1t100nbootc${cmdSeq}`;
      clockMs += 6_000;
      await vi.advanceTimersByTimeAsync(1_050);
      flushSync();
      expect(
        hostEl
          .querySelector('[data-testid="control-command-status"]')
          ?.getAttribute("data-phase"),
      ).toBe("pending");
      expect(readEnabledButtonLabels()).toEqual([]);
      expect(readLiveVideoNotices().pad).toBe(
        "Video live · vehicle data 6s old · controls locked",
      );
      emitCommandEntity(
        holdDisarmedId,
        "hold-position",
        "confirmed",
        0,
        "Accepted",
      );
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="control-command-status"]')
          ?.textContent,
      ).toContain("COMMAND ACCEPTED");

      // (e) Signing blocking motion while Hold Position remains available: compare BOTH live-video notices AND signing banner promises against actual enabled buttons!
      signingActiveOnHost = true;
      signingHoldoffMs = 4_000;
      ws1Rig.latest.serverDrop(1006, "reconnect-signing");
      await vi.advanceTimersByTimeAsync(600);
      ws1Rig.latest.serverOpen();
      flushSync();
      await flushMicro();
      expect(readEnabledButtonLabels()).toEqual(["Hold Position"]);
      expect(readLiveVideoNotices().pad).toContain(
        "manual control locked (Hold Position available)",
      );
      const disarmedSigningBannerText =
        hostEl.querySelector('[data-testid="control-signing-gate-banner"]')
          ?.textContent ?? "";
      expect(disarmedSigningBannerText).toContain(
        "Hold Position remains available",
      );
      expect(disarmedSigningBannerText).not.toContain("Disarm");

      // Clock unlocked while armed -> Hold Position and Disarm remain available (matching enabled buttons).
      signingHoldoffMs = 0;
      signingClockLocked = false;
      putVehicle(
        "127.0.0.1:14561",
        1,
        {
          "dc.terms.title": "UXS-1",
          "uxs.health.armed": true,
          "uxs.health.flags": {
            clock_sync_locked: false,
            teleop_deadman_clamped: false,
            crsf_link_healthy: true,
            companion_trunk_healthy: true,
          },
        },
        rev++,
      );
      ws1Rig.latest.serverDrop(1006, "reconnect-clock-unlocked");
      await vi.advanceTimersByTimeAsync(600);
      ws1Rig.latest.serverOpen();
      flushSync();
      await flushMicro();
      expect(readEnabledButtonLabels()).toEqual(["Hold Position", "Disarm"]);
      expect(
        hostEl.querySelector('[data-testid="control-signing-gate-banner"]')
          ?.textContent,
      ).toContain("Hold Position and Disarm remain available");
      signingClockLocked = true;

      // 5. Fresh P4 burst keeps Telemetry: Live (2) while surfacing fleet fault & plain-English P4 (zero P0),
      //    followed by silence degrading Telemetry and retaining last-known P4 fault BOTH with and without live video!
      signingActiveOnHost = false;
      signingHoldoffMs = 0;
      putVehicle(
        "127.0.0.1:14561",
        1,
        {
          "dc.terms.title": "UXS-1",
          "uxs.authority.state": "mcu-failsafe",
          "uxs.health.armed": true,
          "uxs.health.failsafes": 1,
        },
        rev++,
      );
      putVehicle(
        "127.0.0.1:14562",
        1,
        {
          "dc.terms.title": "UXS-1",
          "uxs.link.tier": "direct-bench",
          "uxs.health.armed": false,
        },
        rev++,
      );
      flushSync();

      expect(
        hostEl.querySelector('[data-testid="stream-pill-telemetry"]')
          ?.textContent,
      ).toContain("Telemetry: Live (2)");
      expect(
        hostEl.querySelector('[data-testid="fleet-fault-badge"]')?.textContent,
      ).toContain("! 1 FLEET FAULT (UXS #1 · 127.0.0.1:14561 · P4)");
      expect(topbarAuth()).toBe(
        "Vehicle failsafe active · manual control unavailable",
      );
      expect(
        hostEl.querySelector('[data-testid="control-preemption-banner"]')
          ?.textContent,
      ).toContain("Vehicle failsafe active · manual control unavailable");
      expect(hostEl.textContent).not.toContain("P0 MCU FAILSAFE");

      // Emit link_lost on vehA while live video stays active -> Telemetry degrades to Partial (1/2 live),
      // ALL 5 buttons lock -> "Video live · vehicle data ... · controls locked", and P4 LAST KNOWN fault is retained!
      clockMs += 6_000;
      await vi.advanceTimersByTimeAsync(1_050);
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.v4-127-0-0-1-p14561-s1",
          timestamp: clockMs,
          payload: {
            vehicle_key: "v4-127-0-0-1-p14561-s1",
            endpoint: "127.0.0.1:14561",
            sysid: 1,
            entity_id: vehA.id,
            domain: "quadcopter",
            seq: 9,
            msg_id: 0,
            kind: "link_lost",
            reasons: ["link_timeout"],
            armed: true,
            authority: "mcu-failsafe",
            companion_mode: "hold-position",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: true,
              crsf_link_healthy: true,
              companion_trunk_healthy: false,
            },
            failsafes: 1,
            timestamp: clockMs,
          },
        }),
      );
      putVehicle(
        "127.0.0.1:14562",
        1,
        {
          "dc.terms.title": "UXS-1",
          "uxs.link.tier": "direct-bench",
          "uxs.health.armed": false,
        },
        rev++,
      );
      flushSync();

      expect(
        hostEl.querySelector('[data-testid="stream-pill-telemetry"]')
          ?.textContent,
      ).toContain("Telemetry: Partial (1/2 live)");
      expect(readEnabledButtonLabels()).toEqual([]);
      expect(readLiveVideoNotices().pad).toBe(
        "Video live · vehicle data 6s old · controls locked",
      );
      expect(
        hostEl.querySelector('[data-testid="fleet-fault-badge"]')?.textContent,
      ).toContain("LAST KNOWN");
      expect(topbarAuth()).toBe(
        "Vehicle failsafe active · manual control unavailable",
      );

      // Pause video -> retained P4 fault & LAST KNOWN · 7s ago remain visible without video!
      videoStore.pause();
      clockMs += 1_000;
      await vi.advanceTimersByTimeAsync(1_000);
      flushSync();
      await flushMicro();
      expect(videoStore.status).toBe("paused");
      expect(
        hostEl.querySelector('[data-testid="vehicle-freshness-badge"]')
          ?.textContent,
      ).toContain("LAST KNOWN · 7s ago");
      expect(
        hostEl.querySelector('[data-testid="fleet-fault-badge"]')?.textContent,
      ).toContain("LAST KNOWN");

      // 6. Round-2 review invariants (Findings 1-5):
      // Restore both colliding peers to fresh armed P2 sitl-local.
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.v4-127-0-0-1-p14561-s1",
          timestamp: clockMs,
          payload: {
            vehicle_key: "v4-127-0-0-1-p14561-s1",
            endpoint: "127.0.0.1:14561",
            sysid: 1,
            entity_id: vehA.id,
            domain: "quadcopter",
            seq: 10,
            msg_id: 0,
            kind: "link_restored",
            reasons: ["link_restored"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "teleop-velocity",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: clockMs,
          },
        }),
      );
      putVehicle(
        "127.0.0.1:14561",
        1,
        {
          "dc.terms.title": "UXS-1",
          "uxs.authority.state": "companion-teleop",
          "uxs.health.armed": true,
          "uxs.health.failsafes": 0,
        },
        rev++,
      );
      putVehicle(
        "127.0.0.1:14562",
        1,
        {
          "dc.terms.title": "UXS-1",
          "uxs.authority.state": "companion-teleop",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.health.failsafes": 0,
        },
        rev++,
      );
      viewportStore.selectEntity(vehA.id);
      viewportStore.setWorkspace("pilot");
      flushSync();
      await flushMicro();

      // (6A / Finding 3) Retained P4 latch on recovered armed P2 describes prior preemption in past tense alongside "Manual control ready"!
      expect(topbarAuth()).toBe("Manual control ready");
      expect(engageBtn()?.disabled).toBe(false);
      expect(
        hostEl.querySelector('[data-testid="control-preemption-banner"]')
          ?.textContent,
      ).toContain(
        "Prior vehicle failsafe cleared · manual control remained disengaged — click Engage Teleop to resume (P4 McuFailsafe)",
      );

      // (6B / Finding 1) Escape consumes pending toggle intent across BOTH initial intents (engage & disengage) and BOTH modalities (keyboard & pointer)!
      // Engage fresh session -> clears prior P4 latch.
      teleopCalls.length = 0;
      engageBtn()!.click();
      await flushMicro();
      const sessKbdEngage = String(
        teleopCalls.find((c) => c.engage === true)?.session ?? "",
      );
      expect(sessKbdEngage).toMatch(/^s1-e\d+-/);
      expect(
        hostEl.querySelector('[data-testid="control-preemption-banner"]'),
      ).toBeNull();

      // (i) Stalled renewal + keyboard Space held on Engage -> renewal resolves -> Escape while engaged -> Space keyup + click: 1 stop, zero re-engage!
      stallRenewal = true;
      clockMs += 250;
      await vi.advanceTimersByTimeAsync(250);
      flushSync();
      expect(topbarAuth()).toBe(
        "Manual mode selected · awaiting lease renewal",
      );
      expect(engageBtn()?.disabled).toBe(false);
      engageBtn()!.focus();
      engageBtn()!.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: " ",
          bubbles: true,
          cancelable: true,
        }),
      );
      stallRenewal = false;
      resolvers.stalledRenewal?.({
        ok: true,
        result: {
          sysid: 1,
          vehicle_id: "v4-127-0-0-1-p14561-s1",
          lease_active: true,
          expires_ms: clockMs + 240,
        },
      });
      await flushMicro();
      expect(topbarAuth()).toBe("Manual control active · Esc to release");

      const engagesBeforeEsc1 = teleopCalls.filter(
        (c) => c.engage === true,
      ).length;
      const stopsBeforeEsc1 = teleopCalls.filter((c) => c.stop === true).length;
      engageBtn()!.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Escape",
          bubbles: true,
          cancelable: true,
        }),
      );
      await flushMicro();
      const keyUpSpace1 = new KeyboardEvent("keyup", {
        key: " ",
        bubbles: true,
        cancelable: true,
      });
      engageBtn()!.dispatchEvent(keyUpSpace1);
      if (!keyUpSpace1.defaultPrevented) {
        engageBtn()!.click();
      }
      await flushMicro();
      expect(teleopCalls.filter((c) => c.stop === true)).toHaveLength(
        stopsBeforeEsc1 + 1,
      );
      expect(teleopCalls.filter((c) => c.engage === true)).toHaveLength(
        engagesBeforeEsc1,
      );
      expect(topbarAuth()).toBe("Manual control ready");

      // Fresh gesture engages next session cleanly!
      engageBtn()!.click();
      await flushMicro();
      const sessPtrEngage = String(
        teleopCalls.filter((c) => c.engage === true).at(-1)?.session ?? "",
      );
      expect(sessPtrEngage).not.toBe(sessKbdEngage);
      expect(topbarAuth()).toBe("Manual control active · Esc to release");

      // (ii) Stalled renewal + pointerdown on Engage -> renewal resolves -> Escape while engaged -> pointerup + click: 1 stop, zero re-engage!
      stallRenewal = true;
      clockMs += 250;
      await vi.advanceTimersByTimeAsync(250);
      flushSync();
      engageBtn()!.dispatchEvent(
        new PointerEvent("pointerdown", {
          button: 0,
          isPrimary: true,
          pointerId: 1,
          bubbles: true,
        }),
      );
      stallRenewal = false;
      resolvers.stalledRenewal?.({
        ok: true,
        result: {
          sysid: 1,
          vehicle_id: "v4-127-0-0-1-p14561-s1",
          lease_active: true,
          expires_ms: clockMs + 240,
        },
      });
      await flushMicro();
      expect(topbarAuth()).toBe("Manual control active · Esc to release");

      const engagesBeforeEsc2 = teleopCalls.filter(
        (c) => c.engage === true,
      ).length;
      const stopsBeforeEsc2 = teleopCalls.filter((c) => c.stop === true).length;
      window.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Escape",
          bubbles: true,
          cancelable: true,
        }),
      );
      await flushMicro();
      engageBtn()!.dispatchEvent(
        new PointerEvent("pointerup", {
          button: 0,
          isPrimary: true,
          pointerId: 1,
          bubbles: true,
        }),
      );
      engageBtn()!.dispatchEvent(
        new MouseEvent("click", {
          button: 0,
          detail: 1,
          bubbles: true,
          cancelable: true,
        }),
      );
      await flushMicro();
      expect(teleopCalls.filter((c) => c.stop === true)).toHaveLength(
        stopsBeforeEsc2 + 1,
      );
      expect(teleopCalls.filter((c) => c.engage === true)).toHaveLength(
        engagesBeforeEsc2,
      );
      expect(topbarAuth()).toBe("Manual control ready");

      // (iii) Confirmed lease + Space-down on Disengage -> Escape -> keyup: strictly 1 stop (with seq) and zero re-engage!
      engageBtn()!.click();
      await flushMicro();
      const sessKbdDisengage = String(
        teleopCalls.filter((c) => c.engage === true).at(-1)?.session ?? "",
      );
      const stopsBeforeDisEscKbd = teleopCalls.filter(
        (c) => c.stop === true,
      ).length;
      const engagesBeforeDisEscKbd = teleopCalls.filter(
        (c) => c.engage === true,
      ).length;
      engageBtn()!.focus();
      engageBtn()!.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: " ",
          bubbles: true,
          cancelable: true,
        }),
      );
      engageBtn()!.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Escape",
          bubbles: true,
          cancelable: true,
        }),
      );
      await flushMicro();
      const keyUpDisSpace = new KeyboardEvent("keyup", {
        key: " ",
        bubbles: true,
        cancelable: true,
      });
      engageBtn()!.dispatchEvent(keyUpDisSpace);
      if (!keyUpDisSpace.defaultPrevented) {
        engageBtn()!.click();
      }
      await flushMicro();
      const kbdStops = teleopCalls
        .slice(
          teleopCalls.findIndex(
            (c) => c.stop === true && c.session === sessKbdDisengage,
          ),
        )
        .filter((c) => c.stop === true);
      expect(teleopCalls.filter((c) => c.stop === true)).toHaveLength(
        stopsBeforeDisEscKbd + 1,
      );
      expect(kbdStops).toHaveLength(1);
      expect(typeof kbdStops[0]?.seq).toBe("number");
      expect(teleopCalls.filter((c) => c.engage === true)).toHaveLength(
        engagesBeforeDisEscKbd,
      );

      // (iv) Confirmed lease + pointerdown on Disengage -> Escape -> pointerup + click: strictly 1 stop (with seq) and zero re-engage!
      engageBtn()!.click();
      await flushMicro();
      const sessPtrDisengage = String(
        teleopCalls.filter((c) => c.engage === true).at(-1)?.session ?? "",
      );
      const stopsBeforeDisEscPtr = teleopCalls.filter(
        (c) => c.stop === true,
      ).length;
      const engagesBeforeDisEscPtr = teleopCalls.filter(
        (c) => c.engage === true,
      ).length;
      engageBtn()!.dispatchEvent(
        new PointerEvent("pointerdown", {
          button: 0,
          isPrimary: true,
          pointerId: 1,
          bubbles: true,
        }),
      );
      window.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Escape",
          bubbles: true,
          cancelable: true,
        }),
      );
      await flushMicro();
      engageBtn()!.dispatchEvent(
        new PointerEvent("pointerup", {
          button: 0,
          isPrimary: true,
          pointerId: 1,
          bubbles: true,
        }),
      );
      engageBtn()!.dispatchEvent(
        new MouseEvent("click", {
          button: 0,
          detail: 1,
          bubbles: true,
          cancelable: true,
        }),
      );
      await flushMicro();
      expect(teleopCalls.filter((c) => c.stop === true)).toHaveLength(
        stopsBeforeDisEscPtr + 1,
      );
      expect(
        teleopCalls.filter(
          (c) =>
            c.stop === true &&
            c.session === sessPtrDisengage &&
            typeof c.seq === "number",
        ),
      ).toHaveLength(1);
      expect(teleopCalls.filter((c) => c.engage === true)).toHaveLength(
        engagesBeforeDisEscPtr,
      );

      // (6C / Finding 2) Per-endpoint command attribution across scoped HTTP + unscoped graph row, unscoped historical rows,
      // and conflicting target vs peer metadata across pending, commit_unknown, and terminal rows while switching A -> B -> A!
      const emitCustomCommandRow = (opts: {
        id: string;
        action: string;
        phase: string;
        ackResult: number;
        issuedMs: number;
        target?: string;
        peer?: string;
      }) => {
        const tsIso = new Date(opts.issuedMs).toISOString();
        const triples: Array<Record<string, unknown>> = [
          {
            subject: opts.id,
            predicate: "uxs.command.sysid",
            object: 1,
            source: "control",
            timestamp: tsIso,
            confidence: 1,
          },
          {
            subject: opts.id,
            predicate: "uxs.command.cmdid",
            object: opts.action === "disarm" ? 400 : 17,
            source: "control",
            timestamp: tsIso,
            confidence: 1,
          },
          {
            subject: opts.id,
            predicate: "uxs.command.action",
            object: opts.action,
            source: "control",
            timestamp: tsIso,
            confidence: 1,
          },
          {
            subject: opts.id,
            predicate: "uxs.command.phase",
            object: opts.phase,
            source: "control",
            timestamp: tsIso,
            confidence: 1,
          },
          {
            subject: opts.id,
            predicate: "uxs.command.ackresult",
            object: opts.ackResult,
            source: "control",
            timestamp: tsIso,
            confidence: 1,
          },
          {
            subject: opts.id,
            predicate: "uxs.command.detail",
            object: `${opts.action}-${opts.phase}`,
            source: "control",
            timestamp: tsIso,
            confidence: 1,
          },
          {
            subject: opts.id,
            predicate: "uxs.command.issuedms",
            object: opts.issuedMs,
            source: "control",
            timestamp: tsIso,
            confidence: 1,
          },
          {
            subject: opts.id,
            predicate: "uxs.command.updatedms",
            object: opts.issuedMs,
            source: "control",
            timestamp: tsIso,
            confidence: 1,
          },
        ];
        if (opts.target !== undefined) {
          triples.push({
            subject: opts.id,
            predicate: "uxs.command.target",
            object: opts.target,
            source: "control",
            timestamp: tsIso,
            confidence: 1,
          });
        }
        if (opts.peer !== undefined) {
          triples.push({
            subject: opts.id,
            predicate: "uxs.command.peer",
            object: opts.peer,
            source: "control",
            timestamp: tsIso,
            confidence: 1,
          });
        }
        ws2Rig.latest.serverMessage(
          JSON.stringify({
            type: "put",
            bucket: "ENTITY_STATES",
            key: opts.id,
            revision: rev++,
            payload: { id: opts.id, triples },
          }),
        );
      };

      // (i) Scoped HTTP Disarm on A (:14561) whose ENTITY_STATES rows omit target and peer across pending -> commit_unknown -> confirmed:
      //     stays pinned to :14561 on A and withheld on B across A -> B -> A!
      clockMs += 100;
      putVehicle("127.0.0.1:14561", 1, { "dc.terms.title": "UXS-1" }, rev++);
      putVehicle("127.0.0.1:14562", 1, { "dc.terms.title": "UXS-1" }, rev++);
      viewportStore.selectEntity(vehA.id);
      flushSync();
      await holdButtonFor600ms(
        hostEl.querySelector('[data-testid="cmd-disarm"]') as HTMLButtonElement,
      );
      await flushMicro();
      const unscopedGraphKnownHttpId = `boxbotix.local.robotics.uxs.command.s1t100nbootc${cmdSeq}`;
      for (const [ph, ack] of [
        ["pending", -1],
        ["commit_unknown", -1],
        ["confirmed", 0],
      ] as const) {
        clockMs += 10;
        emitCustomCommandRow({
          id: unscopedGraphKnownHttpId,
          action: "disarm",
          phase: ph,
          ackResult: ack,
          issuedMs: clockMs,
        });
        flushSync();
        expect(
          hostEl
            .querySelector('[data-testid="control-command-status"]')
            ?.getAttribute("data-command-id"),
        ).toBe(unscopedGraphKnownHttpId);
        expect(
          hostEl
            .querySelector('[data-testid="control-command-status"]')
            ?.getAttribute("data-phase"),
        ).toBe(ph);
        expect(
          hostEl
            .querySelector('[data-testid="control-command-target"]')
            ?.textContent?.trim(),
        ).toBe("UXS #1 · 127.0.0.1:14561");

        viewportStore.selectEntity(vehB.id);
        flushSync();
        expect(
          hostEl.querySelector('[data-testid="control-command-status"]'),
        ).toBeNull();

        viewportStore.selectEntity(vehA.id);
        flushSync();
        expect(
          hostEl
            .querySelector('[data-testid="control-command-target"]')
            ?.textContent?.trim(),
        ).toBe("UXS #1 · 127.0.0.1:14561");
      }

      // (ii) Unscoped historical graph rows (unknown command ID, no target, no peer) across pending, commit_unknown, and confirmed:
      //      withheld on colliding peer B (and never falsely attributed to B or A)!
      for (const [idx, ph, ack] of [
        [1, "pending", -1],
        [2, "commit_unknown", -1],
        [3, "confirmed", 0],
      ] as const) {
        clockMs += 50;
        const histId = `boxbotix.local.robotics.uxs.command.s1t900nhistc${idx}`;
        emitCustomCommandRow({
          id: histId,
          action: "hold-position",
          phase: ph,
          ackResult: ack,
          issuedMs: clockMs,
        });
        viewportStore.selectEntity(vehB.id);
        flushSync();
        expect(
          hostEl.querySelector('[data-testid="control-command-status"]'),
        ).toBeNull();
        viewportStore.selectEntity(vehA.id);
        flushSync();
        expect(
          hostEl
            .querySelector('[data-testid="control-command-status"]')
            ?.getAttribute("data-command-id"),
        ).toBe(unscopedGraphKnownHttpId);
      }

      // (iii) Conflicting target (vehA.id = :14561) vs peer ("127.0.0.1:14562") across pending -> commit_unknown -> rejected:
      //       resolves consistently to peer :14562 for filtering, label, and tooltip!
      const conflictCmdId =
        "boxbotix.local.robotics.uxs.command.s1t999nconflictc1";
      for (const [ph, ack] of [
        ["pending", -1],
        ["commit_unknown", -1],
        ["rejected", 4],
      ] as const) {
        clockMs += 50;
        emitCustomCommandRow({
          id: conflictCmdId,
          action: "hold-position",
          phase: ph,
          ackResult: ack,
          issuedMs: clockMs,
          target: vehA.id,
          peer: "127.0.0.1:14562",
        });
        viewportStore.selectEntity(vehA.id);
        flushSync();
        expect(
          hostEl
            .querySelector('[data-testid="control-command-status"]')
            ?.getAttribute("data-command-id"),
        ).toBe(unscopedGraphKnownHttpId);

        viewportStore.selectEntity(vehB.id);
        flushSync();
        expect(
          hostEl
            .querySelector('[data-testid="control-command-status"]')
            ?.getAttribute("data-command-id"),
        ).toBe(conflictCmdId);
        expect(
          hostEl
            .querySelector('[data-testid="control-command-status"]')
            ?.getAttribute("data-phase"),
        ).toBe(ph);
        expect(
          hostEl
            .querySelector('[data-testid="control-command-target"]')
            ?.textContent?.trim(),
        ).toBe("UXS #1 · 127.0.0.1:14562");
      }

      // (6D / Finding 3) Causal WS1/WS2 observation ordering across selected & unselected peers:
      // Deliver newer WS1 disarmed P4 edge for selected A before WS2 updates, and WS1 P1 edge for unselected B!
      clockMs += 100;
      putVehicle("127.0.0.1:14561", 1, { "dc.terms.title": "UXS-1" }, rev++);
      putVehicle("127.0.0.1:14562", 1, { "dc.terms.title": "UXS-1" }, rev++);
      viewportStore.selectEntity(vehA.id);
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="fleet-nominal-badge"]')
          ?.textContent,
      ).toContain("FLEET NOMINAL (2)");

      clockMs += 20;
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.v4-127-0-0-1-p14561-s1",
          timestamp: clockMs,
          payload: {
            vehicle_key: "v4-127-0-0-1-p14561-s1",
            endpoint: "127.0.0.1:14561",
            sysid: 1,
            entity_id: vehA.id,
            domain: "quadcopter",
            seq: 21,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["authority_changed", "armed_changed"],
            armed: false,
            authority: "mcu-failsafe",
            companion_mode: "disarmed",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: true,
              crsf_link_healthy: true,
              companion_trunk_healthy: false,
            },
            failsafes: 2,
            timestamp: clockMs,
          },
        }),
      );
      flushSync();

      // Authority, armed badge, hidden preempted Arm button, enabled Hold Position, and fleet health all agree immediately before WS2 updates!
      expect(topbarAuth()).toBe(
        "Vehicle failsafe active · manual control unavailable",
      );
      expect(
        hostEl
          .querySelector('[data-testid="armed-badge"]')
          ?.textContent?.trim(),
      ).toBe("DISARMED");
      expect(hostEl.querySelector('[data-testid="cmd-arm"]')).toBeNull();
      expect(
        (
          hostEl.querySelector(
            '[data-testid="cmd-hold-position"]',
          ) as HTMLButtonElement
        ).disabled,
      ).toBe(false);
      expect(hostEl.querySelector('[data-testid="fleet-nominal-badge"]')).toBe(
        null,
      );
      expect(
        hostEl.querySelector('[data-testid="fleet-fault-badge"]')?.textContent,
      ).toContain("! 1 FLEET FAULT (UXS #1 · 127.0.0.1:14561 · P4)");

      // Unselected peer B receives a newer WS1 P1 CRSF override edge -> fleet fault count jumps to 2 immediately!
      clockMs += 20;
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.v4-127-0-0-1-p14562-s1",
          timestamp: clockMs,
          payload: {
            vehicle_key: "v4-127-0-0-1-p14562-s1",
            endpoint: "127.0.0.1:14562",
            sysid: 1,
            entity_id: vehB.id,
            domain: "quadcopter",
            seq: 22,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["authority_changed"],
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
            timestamp: clockMs,
          },
        }),
      );
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="fleet-fault-badge"]')?.textContent,
      ).toContain("! 2 FLEET FAULTS (UXS #1 · 127.0.0.1:14561 · P4)");

      // WS2-first newer armed P2 recovery on A + WS1-first armed P2 recovery on B -> FLEET NOMINAL (2) and past-tense preemption latches on both peers!
      clockMs += 40;
      putVehicle("127.0.0.1:14561", 1, { "dc.terms.title": "UXS-1" }, rev++);
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.v4-127-0-0-1-p14562-s1",
          timestamp: clockMs,
          payload: {
            vehicle_key: "v4-127-0-0-1-p14562-s1",
            endpoint: "127.0.0.1:14562",
            sysid: 1,
            entity_id: vehB.id,
            domain: "quadcopter",
            seq: 23,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["authority_changed"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "teleop-velocity",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: clockMs,
          },
        }),
      );
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="fleet-nominal-badge"]')
          ?.textContent,
      ).toContain("FLEET NOMINAL (2)");
      expect(topbarAuth()).toBe("Manual control ready");
      expect(
        hostEl.querySelector('[data-testid="control-preemption-banner"]')
          ?.textContent,
      ).toContain("Prior vehicle failsafe cleared");

      viewportStore.selectEntity(vehB.id);
      flushSync();
      expect(topbarAuth()).toBe("Manual control ready");
      expect(
        hostEl.querySelector('[data-testid="control-preemption-banner"]')
          ?.textContent,
      ).toContain("Prior RC pilot override ended");

      // (6E / Finding 4) Bare WS1 reconnect in mounted WorkspaceShell does NOT revive retained samples as Live!
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.v4-127-0-0-1-p14561-s1",
          payload: {
            vehicle_key: "v4-127-0-0-1-p14561-s1",
            endpoint: "127.0.0.1:14561",
            sysid: 1,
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
            timestamp: clockMs,
          },
        }),
      );
      clockMs += 50;
      ws1Rig.latest.serverDrop(1006, "both-drop-ws1");
      ws2Rig.latest.serverDrop(1006, "both-drop-ws2");
      clockMs += 600;
      await vi.advanceTimersByTimeAsync(600);
      ws1Rig.latest.serverOpen();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="stream-pill-telemetry"]')
          ?.textContent,
      ).toContain("(0/2 live)");

      // Reopen WS2 and delete vehB to test unique-peer endpoint tooltips + WS1-only sibling collision in Analysis (Finding 5)!
      ws2Rig.latest.serverOpen();
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "delete",
          bucket: "ENTITY_STATES",
          key: vehB.id,
          revision: rev++,
        }),
      );
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: rev++,
        }),
      );
      putVehicle(
        "127.0.0.1:14561",
        1,
        {
          "dc.terms.title": "Falcon",
          "uxs.authority.state": "mcu-failsafe",
          "uxs.health.failsafes": 1,
        },
        rev++,
      );
      // Clear retained WS1 keys by reconnecting telemetryStore to verify clean unique-peer hover tooltips first:
      telemetryStore.reset();
      telemetryStore.connect();
      ws1Rig.latest.serverOpen();
      viewportStore.selectEntity(vehA.id);
      viewportStore.setWorkspace("cop");
      flushSync();

      // Unique peer: compact visible label, <host:port> preserved in hover title across Filmstrip, Summary, Exceptions, Diagnostics, and Analysis!
      const uniqueFilmstripBtn = hostEl.querySelector(
        `[data-testid="filmstrip-item"][data-entity-id="${vehA.id}"]`,
      );
      expect(uniqueFilmstripBtn?.textContent).not.toContain("127.0.0.1:14561");
      expect(uniqueFilmstripBtn?.getAttribute("title")).toContain(
        "(127.0.0.1:14561)",
      );
      expect(
        hostEl
          .querySelector('[data-testid="cop-summary-identity"] strong')
          ?.getAttribute("title"),
      ).toBe("UXS #1 (127.0.0.1:14561)");

      (
        hostEl.querySelector(
          '[data-testid="cop-solo-tab-alerts"]',
        ) as HTMLButtonElement
      ).click();
      flushSync();
      const exceptionBtn = hostEl.querySelector(".exception-select");
      expect(exceptionBtn?.textContent).toContain("UXS #1");
      expect(exceptionBtn?.textContent).not.toContain("127.0.0.1:14561");
      expect(exceptionBtn?.getAttribute("title")).toBe(
        "UXS #1 (127.0.0.1:14561) · P4 McuFailsafe · mcu-failsafe",
      );

      viewportStore.setWorkspace("bench");
      flushSync();
      expect(
        hostEl
          .querySelector('[data-testid="bench-scope-target"]')
          ?.getAttribute("title"),
      ).toBe("UXS #1 · quadcopter (127.0.0.1:14561)");
      expect(
        hostEl
          .querySelector('[data-testid="bench-provenance-headline"]')
          ?.getAttribute("title"),
      ).toContain("(127.0.0.1:14561)");

      viewportStore.setWorkspace("cortex");
      flushSync();
      expect(
        hostEl
          .querySelector('[data-testid="cortex-target-context"]')
          ?.textContent?.trim(),
      ).toBe("UXS #1 (Falcon)");
      expect(
        hostEl
          .querySelector('[data-testid="cortex-target-context"]')
          ?.getAttribute("title"),
      ).toBe("UXS #1 (Falcon) (127.0.0.1:14561)");

      // Deliver a WS1-only sibling kinematics packet on 127.0.0.1:14599 (no SKG entity for :14599) -> Analysis immediately disambiguates UXS #1 · 127.0.0.1:14561!
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.v4-127-0-0-1-p14599-s1",
          payload: {
            vehicle_key: "v4-127-0-0-1-p14599-s1",
            endpoint: "127.0.0.1:14599",
            sysid: 1,
            domain: "quadcopter",
            seq: 1,
            msg_id: 32,
            quat_wxyz: [1, 0, 0, 0],
            has_attitude: true,
            body_rates: [0, 0, 0],
            ned_xyz: [3, 4, -12],
            has_local_pos: true,
            ned_vel: [0, 0, 0],
            lat_lon_alt: [37.775, -122.419, 22],
            has_global_pos: true,
            hdg_deg: 0,
            has_heading: true,
            timestamp: clockMs,
          },
        }),
      );
      flushSync();
      expect(
        hostEl
          .querySelector('[data-testid="cortex-target-context"]')
          ?.textContent?.trim(),
      ).toBe("UXS #1 · 127.0.0.1:14561 (Falcon)");

      // 7. Round-3 review sibling paths (Items 1-3 in mounted WorkspaceShell):
      // (7A / Item 3B & 3A & 3C) Clean single-peer WS2 endpoint (:14561) + legacy bare WS1 events.1 P4 edge,
      //     Clear Log + 105-event ring wrap + delayed older P2 edge retention, and bidirectional tier-overlay freshness parity!
      telemetryStore.reset();
      telemetryStore.connect();
      ws1Rig.latest.serverOpen();
      clockMs += 100;
      putVehicle(
        "127.0.0.1:14561",
        1,
        {
          "dc.terms.title": "UXS-1",
          "uxs.authority.state": "companion-teleop",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.health.failsafes": 0,
        },
        rev++,
      );
      viewportStore.selectEntity(vehA.id);
      viewportStore.setWorkspace("pilot");
      flushSync();
      await flushMicro();
      expect(topbarAuth()).toBe("Manual control ready");

      // Legacy bare WS1 subject bbops.telemetry.events.1 P4 edge on single WS2 endpoint vehicle A:
      // controller and display MUST agree on active P4 failsafe (never "Prior vehicle failsafe cleared" + "Manual control ready")!
      clockMs += 50;
      const legacyP4Ts = clockMs;
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.1",
          timestamp: legacyP4Ts,
          payload: {
            sysid: 1,
            entity_id: "boxbotix.local.robotics.uxs.vehicle.1",
            domain: "quadcopter",
            seq: 30,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["authority_changed"],
            armed: true,
            authority: "mcu-failsafe",
            companion_mode: "teleop-velocity",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 1,
            timestamp: legacyP4Ts,
          },
        }),
      );
      flushSync();
      expect(topbarAuth()).toBe(
        "Vehicle failsafe active · manual control unavailable",
      );
      expect(engageBtn()?.disabled).toBe(true);
      expect(
        hostEl.querySelector('[data-testid="fleet-fault-badge"]')?.textContent,
      ).toContain("! 1 FLEET FAULT (UXS #1 · P4)");
      expect(
        hostEl.querySelector('[data-testid="control-preemption-banner"]')
          ?.textContent,
      ).toContain("Vehicle failsafe active · manual control unavailable");

      // Sibling arrival (:14599 on WS1 and :14562 on WS2) and removal MUST NOT clear a bare-sysid P4 or P1 fault without a recovery packet!
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.v4-127-0-0-1-p14599-s1",
          payload: {
            vehicle_key: "v4-127-0-0-1-p14599-s1",
            endpoint: "127.0.0.1:14599",
            sysid: 1,
            domain: "quadcopter",
            seq: 1,
            msg_id: 32,
            quat_wxyz: [1, 0, 0, 0],
            has_attitude: true,
            body_rates: [0, 0, 0],
            ned_xyz: [3, 4, -12],
            has_local_pos: true,
            ned_vel: [0, 0, 0],
            lat_lon_alt: [37.775, -122.419, 22],
            has_global_pos: true,
            hdg_deg: 0,
            has_heading: true,
            timestamp: legacyP4Ts,
          },
        }),
      );
      putVehicle(
        "127.0.0.1:14562",
        1,
        {
          "dc.terms.title": "UXS-1",
          "uxs.authority.state": "companion-teleop",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.health.failsafes": 0,
        },
        rev++,
      );
      flushSync();
      expect(topbarAuth()).toBe(
        "Vehicle failsafe active · manual control unavailable",
      );
      expect(engageBtn()?.disabled).toBe(true);
      expect(
        hostEl.querySelector('[data-testid="fleet-fault-badge"]')?.textContent,
      ).toContain("! 2 FLEET FAULTS (UXS #1 · 127.0.0.1:14561 · P4)");

      // Remove sibling B (:14562): A remains locked in P4!
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "delete",
          bucket: "ENTITY_STATES",
          key: vehB.id,
          revision: rev++,
        }),
      );
      flushSync();
      expect(topbarAuth()).toBe(
        "Vehicle failsafe active · manual control unavailable",
      );
      expect(engageBtn()?.disabled).toBe(true);
      expect(
        hostEl.querySelector('[data-testid="fleet-fault-badge"]')?.textContent,
      ).toContain("! 1 FLEET FAULT (UXS #1 · 127.0.0.1:14561 · P4)");

      // Also verify bare-sysid P1 (direct-crsf-override) persists across sibling arrival and removal, then clears only on newer real recovery, followed by re-establishing P4 for the Clear Log / ring-wrap retention check!
      clockMs += 20;
      const legacyP1Ts = clockMs;
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.1",
          timestamp: legacyP1Ts,
          payload: {
            sysid: 1,
            entity_id: "boxbotix.local.robotics.uxs.vehicle.1",
            domain: "quadcopter",
            seq: 31,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["authority_changed"],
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
            timestamp: legacyP1Ts,
          },
        }),
      );
      putVehicle(
        "127.0.0.1:14562",
        1,
        {
          "dc.terms.title": "UXS-1",
          "uxs.authority.state": "companion-teleop",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.health.failsafes": 0,
        },
        rev++,
      );
      flushSync();
      expect(topbarAuth()).toBe("RC pilot override · ground station locked");
      expect(engageBtn()?.disabled).toBe(true);
      expect(
        hostEl.querySelector('[data-testid="fleet-fault-badge"]')?.textContent,
      ).toContain("! 2 FLEET FAULTS (UXS #1 · 127.0.0.1:14561 · P1)");
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "delete",
          bucket: "ENTITY_STATES",
          key: vehB.id,
          revision: rev++,
        }),
      );
      flushSync();
      expect(topbarAuth()).toBe("RC pilot override · ground station locked");
      expect(engageBtn()?.disabled).toBe(true);

      // Newer real recovery packet for A (:14561) clears the bare P1 fault on A!
      clockMs += 20;
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.v4-127-0-0-1-p14561-s1",
          timestamp: clockMs,
          payload: {
            vehicle_key: "v4-127-0-0-1-p14561-s1",
            endpoint: "127.0.0.1:14561",
            sysid: 1,
            entity_id: vehA.id,
            domain: "quadcopter",
            seq: 32,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["authority_changed"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "teleop-velocity",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: clockMs,
          },
        }),
      );
      flushSync();
      expect(topbarAuth()).toBe("Manual control ready");
      expect(engageBtn()?.disabled).toBe(false);
      expect(
        hostEl.querySelector('[data-testid="fleet-nominal-badge"]')
          ?.textContent,
      ).toContain("FLEET NOMINAL (1)");

      // Re-emit bare P4 on clean single-peer store to exercise Clear Log + 105-event ring wrap + delayed older P2 retention:
      telemetryStore.reset();
      telemetryStore.connect();
      ws1Rig.latest.serverOpen();
      flushSync();
      await flushMicro();
      clockMs += 20;
      const retainedP4Ts = clockMs;
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.1",
          timestamp: retainedP4Ts,
          payload: {
            sysid: 1,
            entity_id: "boxbotix.local.robotics.uxs.vehicle.1",
            domain: "quadcopter",
            seq: 33,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["authority_changed"],
            armed: true,
            authority: "mcu-failsafe",
            companion_mode: "teleop-velocity",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 1,
            timestamp: retainedP4Ts,
          },
        }),
      );
      flushSync();

      // Switch to Diagnostics (bench) and click "Clear Log", wrap 100-event ring with 105 statustext frames,
      // emit a delayed P2 edge 10 ms older than P4, then drop WS2 and advance 6s: P4 fault remains retained!
      viewportStore.setWorkspace("bench");
      flushSync();
      const clearLogBtn = Array.from(
        hostEl.querySelectorAll(
          '[data-testid="bench-event-console"] button',
        ) as NodeListOf<HTMLButtonElement>,
      ).find((b) => b.textContent?.trim() === "Clear Log");
      expect(clearLogBtn).toBeDefined();
      clearLogBtn!.click();
      flushSync();
      expect(telemetryStore.events).toHaveLength(0);
      for (let i = 0; i < 105; i += 1) {
        ws1Rig.latest.serverMessage(
          JSON.stringify({
            type: "data",
            subject: "bbops.telemetry.events.1",
            timestamp: retainedP4Ts + i,
            payload: {
              sysid: 1,
              entity_id: "boxbotix.local.robotics.uxs.vehicle.1",
              domain: "quadcopter",
              seq: 40 + i,
              msg_id: 253,
              kind: "statustext",
              reasons: ["statustext"],
              armed: true,
              authority: "mcu-failsafe",
              companion_mode: "teleop-velocity",
              link_tier: "sitl-local",
              flags: {
                clock_sync_locked: true,
                teleop_deadman_clamped: false,
                crsf_link_healthy: true,
                companion_trunk_healthy: true,
              },
              failsafes: 1,
              status_text: {
                severity: 6,
                text: `log-${i}`,
                id: 0,
                chunk_seq: 0,
              },
              timestamp: retainedP4Ts + i,
            },
          }),
        );
      }
      // Delayed older P2 edge (timestamp < retainedP4Ts):
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.1",
          timestamp: retainedP4Ts - 10,
          payload: {
            sysid: 1,
            entity_id: "boxbotix.local.robotics.uxs.vehicle.1",
            domain: "quadcopter",
            seq: 29,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["authority_changed"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "teleop-velocity",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: retainedP4Ts - 10,
          },
        }),
      );
      ws2Rig.latest.serverDrop(1006, "ws2-drop-retain-p4");
      clockMs += 6_000;
      await vi.advanceTimersByTimeAsync(6_000);
      viewportStore.setWorkspace("pilot");
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="fleet-fault-badge"]')?.textContent,
      ).toContain("! 1 FLEET FAULT (UXS #1 · P4) · LAST KNOWN");
      expect(topbarAuth()).toBe(
        "Vehicle failsafe active · manual control unavailable",
      );

      // Bidirectional WS2 <-> WS1 tier-transition freshness parity between topbar AuthorityBanner and PilotWorkspace at +6s:
      ws2Rig.latest.serverOpen();
      putVehicle(
        "127.0.0.1:14561",
        1,
        {
          "dc.terms.title": "UXS-1",
          "uxs.authority.state": "companion-teleop",
          "uxs.link.tier": "mesh-supervisory",
          "uxs.health.armed": true,
          "uxs.health.failsafes": 0,
        },
        rev++,
      );
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: rev++,
        }),
      );
      clockMs += 500;
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.v4-127-0-0-1-p14561-s1",
          timestamp: clockMs,
          payload: {
            vehicle_key: "v4-127-0-0-1-p14561-s1",
            endpoint: "127.0.0.1:14561",
            sysid: 1,
            entity_id: vehA.id,
            domain: "quadcopter",
            seq: 200,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["tier_changed"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "teleop-velocity",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: clockMs,
          },
        }),
      );
      clockMs += 6_000;
      await vi.advanceTimersByTimeAsync(6_000);
      flushSync();
      expect(
        hostEl
          .querySelector('[data-testid="vehicle-authority-banner"]')
          ?.getAttribute("data-stale"),
      ).toBe("true");
      expect(
        hostEl.querySelector('[data-testid="pilot-freshness-chip"]'),
      ).not.toBeNull();

      // Reverse direction: WS2 sitl-local + newer WS1 mesh-supervisory at +6s -> both AuthorityBanner and PilotWorkspace report fresh!
      putVehicle(
        "127.0.0.1:14561",
        1,
        {
          "dc.terms.title": "UXS-1",
          "uxs.authority.state": "companion-teleop",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.health.failsafes": 0,
        },
        rev++,
      );
      clockMs += 500;
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.v4-127-0-0-1-p14561-s1",
          timestamp: clockMs,
          payload: {
            vehicle_key: "v4-127-0-0-1-p14561-s1",
            endpoint: "127.0.0.1:14561",
            sysid: 1,
            entity_id: vehA.id,
            domain: "quadcopter",
            seq: 201,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["tier_changed"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "teleop-velocity",
            link_tier: "mesh-supervisory",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: clockMs,
          },
        }),
      );
      clockMs += 6_000;
      await vi.advanceTimersByTimeAsync(6_000);
      flushSync();
      expect(
        hostEl
          .querySelector('[data-testid="vehicle-authority-banner"]')
          ?.getAttribute("data-stale"),
      ).toBe("false");
      expect(
        hostEl.querySelector('[data-testid="pilot-freshness-chip"]'),
      ).toBeNull();

      // (7B / Item 2B) Reactive WS1-only sibling collision in Vehicle workspace:
      // With unique A (:14561) selected and showing a newer unscoped historical confirmation,
      // a WS1-only sibling packet on :14599 immediately hides the unscoped confirmation without any graph write!
      telemetryStore.reset();
      telemetryStore.connect();
      ws1Rig.latest.serverOpen();
      clockMs += 1_000;
      putVehicle(
        "127.0.0.1:14561",
        1,
        {
          "dc.terms.title": "UXS-1",
          "uxs.authority.state": "companion-teleop",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.health.failsafes": 0,
        },
        rev++,
      );
      const unscopedUniqueId =
        "boxbotix.local.robotics.uxs.command.s1t99999nuniquec1";
      emitCustomCommandRow({
        id: unscopedUniqueId,
        action: "hold-position",
        phase: "confirmed",
        ackResult: 0,
        issuedMs: clockMs,
      });
      flushSync();
      await flushMicro();
      expect(
        hostEl
          .querySelector('[data-testid="control-command-status"]')
          ?.getAttribute("data-command-id"),
      ).toBe(unscopedUniqueId);

      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.v4-127-0-0-1-p14599-s1",
          payload: {
            vehicle_key: "v4-127-0-0-1-p14599-s1",
            endpoint: "127.0.0.1:14599",
            sysid: 1,
            domain: "quadcopter",
            seq: 1,
            msg_id: 32,
            quat_wxyz: [1, 0, 0, 0],
            has_attitude: true,
            body_rates: [0, 0, 0],
            ned_xyz: [3, 4, -12],
            has_local_pos: true,
            ned_vel: [0, 0, 0],
            lat_lon_alt: [37.775, -122.419, 22],
            has_global_pos: true,
            hdg_deg: 0,
            has_heading: true,
            timestamp: clockMs,
          },
        }),
      );
      flushSync();
      expect(
        hostEl.querySelector(
          '[data-testid="control-panel"] .header-title strong',
        )?.textContent,
      ).toContain("UXS #1 · 127.0.0.1:14561");
      expect(
        hostEl
          .querySelector('[data-testid="control-command-status"]')
          ?.getAttribute("data-command-id"),
      ).not.toBe(unscopedUniqueId);

      // (7C / Item 2A & 2C) Re-introduce colliding peer B (:14562) and legacy vehicle.1 entity:
      // test same-ID settlement with conflicting peer B and with invalid scope + preemption, plus legacy vehicle.1 withholding!
      clockMs += 500;
      putVehicle(
        "127.0.0.1:14561",
        1,
        {
          "dc.terms.title": "UXS-1",
          "uxs.authority.state": "companion-teleop",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.health.failsafes": 0,
        },
        rev++,
      );
      putVehicle(
        "127.0.0.1:14562",
        1,
        {
          "dc.terms.title": "UXS-1",
          "uxs.authority.state": "companion-teleop",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.health.failsafes": 0,
        },
        rev++,
      );
      viewportStore.selectEntity(vehA.id);
      flushSync();

      // Submit optimistic Disarm on A, then settle THAT SAME command_id in graph with target: A and peer: B (:14562):
      // A must NOT display B's settlement, and B MUST display it!
      await holdButtonFor600ms(
        hostEl.querySelector('[data-testid="cmd-disarm"]') as HTMLButtonElement,
      );
      await flushMicro();
      const sameIdConflictToB = `boxbotix.local.robotics.uxs.command.s1t100nbootc${cmdSeq}`;
      clockMs += 10;
      emitCustomCommandRow({
        id: sameIdConflictToB,
        action: "disarm",
        phase: "confirmed",
        ackResult: 0,
        issuedMs: clockMs,
        target: vehA.id,
        peer: "127.0.0.1:14562",
      });
      flushSync();
      expect(
        hostEl
          .querySelector('[data-testid="control-command-status"]')
          ?.getAttribute("data-command-id"),
      ).not.toBe(sameIdConflictToB);
      viewportStore.selectEntity(vehB.id);
      flushSync();
      expect(
        hostEl
          .querySelector('[data-testid="control-command-status"]')
          ?.getAttribute("data-command-id"),
      ).toBe(sameIdConflictToB);
      expect(
        hostEl
          .querySelector('[data-testid="control-command-target"]')
          ?.textContent?.trim(),
      ).toBe("UXS #1 · 127.0.0.1:14562");

      // Submit optimistic Disarm on A, settle THAT SAME command_id with invalid peer ("bad-endpoint"), then trigger P1 preemption on A:
      // invalid-scope row is withheld on BOTH A and B and preemption does NOT fabricate PREEMPTED on A!
      viewportStore.selectEntity(vehA.id);
      flushSync();
      await holdButtonFor600ms(
        hostEl.querySelector('[data-testid="cmd-disarm"]') as HTMLButtonElement,
      );
      await flushMicro();
      const sameIdInvalidScope = `boxbotix.local.robotics.uxs.command.s1t100nbootc${cmdSeq}`;
      clockMs += 10;
      emitCustomCommandRow({
        id: sameIdInvalidScope,
        action: "disarm",
        phase: "pending",
        ackResult: -1,
        issuedMs: clockMs,
        target: vehA.id,
        peer: "bad-endpoint",
      });
      clockMs += 10;
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.v4-127-0-0-1-p14561-s1",
          timestamp: clockMs,
          payload: {
            vehicle_key: "v4-127-0-0-1-p14561-s1",
            endpoint: "127.0.0.1:14561",
            sysid: 1,
            entity_id: vehA.id,
            domain: "quadcopter",
            seq: 210,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["authority_changed"],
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
            timestamp: clockMs,
          },
        }),
      );
      flushSync();
      expect(
        hostEl
          .querySelector('[data-testid="control-command-status"]')
          ?.getAttribute("data-command-id"),
      ).not.toBe(sameIdInvalidScope);

      // Add legacy endpoint-less entity boxbotix.local.robotics.uxs.vehicle.1 alongside A and B:
      // selecting legacy vehicle.1 must withhold both B's scoped rows and unscoped rows across pending, commit_unknown, and confirmed!
      const legacyEntityId = "boxbotix.local.robotics.uxs.vehicle.1";
      const legacyIso = new Date(clockMs).toISOString();
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: legacyEntityId,
          revision: rev++,
          payload: {
            id: legacyEntityId,
            triples: [
              ["uxs.identity.sysid", 1],
              ["uxs.domain.kind", "quadcopter"],
              ["dc.terms.title", "Legacy-1"],
              ["uxs.authority.state", "companion-teleop"],
              ["uxs.companion.mode", "teleop-velocity"],
              ["uxs.link.tier", "sitl-local"],
              ["uxs.health.armed", true],
              ["uxs.health.clock_sync_locked", true],
              ["uxs.health.teleop_deadman_clamped", false],
              ["uxs.health.crsf_link_healthy", true],
              ["uxs.health.companion_trunk_healthy", true],
              ["uxs.health.failsafes", 0],
              ["uxs.health.crc_errors", 0],
            ].map(([predicate, object]) => ({
              subject: legacyEntityId,
              predicate,
              object,
              source: "mavlink",
              timestamp: legacyIso,
              confidence: 1,
            })),
          },
        }),
      );
      viewportStore.selectEntity(legacyEntityId);
      flushSync();
      for (const [idx, ph, ack] of [
        [1, "pending", -1],
        [2, "commit_unknown", -1],
        [3, "confirmed", 0],
      ] as const) {
        clockMs += 20;
        emitCustomCommandRow({
          id: `boxbotix.local.robotics.uxs.command.s1t99999nlegb${idx}`,
          action: "hold-position",
          phase: ph,
          ackResult: ack,
          issuedMs: clockMs,
          target: vehB.id,
          peer: "127.0.0.1:14562",
        });
        emitCustomCommandRow({
          id: `boxbotix.local.robotics.uxs.command.s1t99999nlegu${idx}`,
          action: "hold-position",
          phase: ph,
          ackResult: ack,
          issuedMs: clockMs + 1,
        });
        flushSync();
        expect(
          hostEl.querySelector('[data-testid="control-command-status"]'),
        ).toBeNull();
      }
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "delete",
          bucket: "ENTITY_STATES",
          key: legacyEntityId,
          revision: rev++,
        }),
      );

      // (7D / Item 1) Touch -> mouse compatibility events & independent overlapping keyboard + pointer presses on Engage/Disengage!
      clockMs += 50;
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.v4-127-0-0-1-p14561-s1",
          timestamp: clockMs,
          payload: {
            vehicle_key: "v4-127-0-0-1-p14561-s1",
            endpoint: "127.0.0.1:14561",
            sysid: 1,
            entity_id: vehA.id,
            domain: "quadcopter",
            seq: 220,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["authority_changed"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "teleop-velocity",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: clockMs,
          },
        }),
      );
      putVehicle(
        "127.0.0.1:14561",
        1,
        {
          "dc.terms.title": "UXS-1",
          "uxs.authority.state": "companion-teleop",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.health.failsafes": 0,
        },
        rev++,
      );
      putVehicle(
        "127.0.0.1:14562",
        1,
        {
          "dc.terms.title": "UXS-1",
          "uxs.authority.state": "companion-teleop",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.health.failsafes": 0,
        },
        rev++,
      );
      viewportStore.selectEntity(vehA.id);
      flushSync();
      await flushMicro();

      // (i) Touch pointerdown on A -> switch selection to B -> unrelated pointerup & secondary mouseup -> touch pointerup -> timer gap -> compatibility mousedown -> mouseup -> click: ZERO engage!
      teleopCalls.length = 0;
      engageBtn()!.dispatchEvent(
        new PointerEvent("pointerdown", {
          button: 0,
          isPrimary: true,
          pointerId: 7,
          pointerType: "touch",
          bubbles: true,
        }),
      );
      viewportStore.selectEntity(vehB.id);
      flushSync();
      // Unrelated second-finger release and secondary mouseup while primary touch pointerId=7 is still held:
      window.dispatchEvent(
        new PointerEvent("pointerup", {
          button: 0,
          isPrimary: false,
          pointerId: 99,
          pointerType: "touch",
          bubbles: true,
        }),
      );
      window.dispatchEvent(
        new MouseEvent("mouseup", { button: 2, bubbles: true }),
      );
      await vi.advanceTimersByTimeAsync(5);
      engageBtn()!.dispatchEvent(
        new PointerEvent("pointerup", {
          button: 0,
          isPrimary: true,
          pointerId: 7,
          pointerType: "touch",
          bubbles: true,
        }),
      );
      // Timer gap between touch pointerup and browser compatibility mouse events:
      await vi.advanceTimersByTimeAsync(10);
      engageBtn()!.dispatchEvent(
        new MouseEvent("mousedown", { button: 0, bubbles: true }),
      );
      engageBtn()!.dispatchEvent(
        new MouseEvent("mouseup", { button: 0, bubbles: true }),
      );
      engageBtn()!.dispatchEvent(
        new MouseEvent("click", {
          button: 0,
          detail: 1,
          bubbles: true,
          cancelable: true,
        }),
      );
      await flushMicro();
      expect(teleopCalls.filter((c) => c.engage === true)).toHaveLength(0);

      // Fresh primary pointer press on B engages B cleanly!
      engageBtn()!.dispatchEvent(
        new PointerEvent("pointerdown", {
          button: 0,
          isPrimary: true,
          pointerId: 8,
          pointerType: "touch",
          bubbles: true,
        }),
      );
      engageBtn()!.dispatchEvent(
        new PointerEvent("pointerup", {
          button: 0,
          isPrimary: true,
          pointerId: 8,
          pointerType: "touch",
          bubbles: true,
        }),
      );
      await vi.advanceTimersByTimeAsync(10);
      engageBtn()!.dispatchEvent(
        new MouseEvent("click", {
          button: 0,
          detail: 1,
          bubbles: true,
          cancelable: true,
        }),
      );
      await flushMicro();
      expect(teleopCalls.filter((c) => c.engage === true)).toHaveLength(1);
      expect(teleopCalls.at(-1)?.vehicle_id).toBe("v4-127-0-0-1-p14562-s1");
      expect(topbarAuth()).toBe("Manual control active · Esc to release");

      // (ii) While engaged on B: touch pointerdown -> Escape -> unrelated pointerup & secondary mouseup -> touch pointerup -> timer gap -> compatibility mousedown -> mouseup -> click: 1 stop, ZERO re-engage!
      const engagesBeforeTouchEsc = teleopCalls.filter(
        (c) => c.engage === true,
      ).length;
      const stopsBeforeTouchEsc = teleopCalls.filter(
        (c) => c.stop === true,
      ).length;
      engageBtn()!.dispatchEvent(
        new PointerEvent("pointerdown", {
          button: 0,
          isPrimary: true,
          pointerId: 9,
          pointerType: "touch",
          bubbles: true,
        }),
      );
      window.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Escape",
          bubbles: true,
          cancelable: true,
        }),
      );
      await flushMicro();
      window.dispatchEvent(
        new PointerEvent("pointerup", {
          button: 0,
          isPrimary: false,
          pointerId: 98,
          pointerType: "touch",
          bubbles: true,
        }),
      );
      window.dispatchEvent(
        new MouseEvent("mouseup", { button: 2, bubbles: true }),
      );
      await vi.advanceTimersByTimeAsync(5);
      engageBtn()!.dispatchEvent(
        new PointerEvent("pointerup", {
          button: 0,
          isPrimary: true,
          pointerId: 9,
          pointerType: "touch",
          bubbles: true,
        }),
      );
      await vi.advanceTimersByTimeAsync(10);
      engageBtn()!.dispatchEvent(
        new MouseEvent("mousedown", { button: 0, bubbles: true }),
      );
      engageBtn()!.dispatchEvent(
        new MouseEvent("mouseup", { button: 0, bubbles: true }),
      );
      engageBtn()!.dispatchEvent(
        new MouseEvent("click", {
          button: 0,
          detail: 1,
          bubbles: true,
          cancelable: true,
        }),
      );
      await flushMicro();
      expect(teleopCalls.filter((c) => c.stop === true)).toHaveLength(
        stopsBeforeTouchEsc + 1,
      );
      expect(teleopCalls.filter((c) => c.engage === true)).toHaveLength(
        engagesBeforeTouchEsc,
      );

      // (iii) Overlapping Space keydown + pointerdown while disengaged -> Escape -> release pointer + timer gap + compatibility mouse + click -> Space keyup: ZERO engage!
      engageBtn()!.focus();
      engageBtn()!.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: " ",
          bubbles: true,
          cancelable: true,
        }),
      );
      engageBtn()!.dispatchEvent(
        new PointerEvent("pointerdown", {
          button: 0,
          isPrimary: true,
          pointerId: 10,
          pointerType: "touch",
          bubbles: true,
        }),
      );
      window.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Escape",
          bubbles: true,
          cancelable: true,
        }),
      );
      await flushMicro();
      engageBtn()!.dispatchEvent(
        new PointerEvent("pointerup", {
          button: 0,
          isPrimary: true,
          pointerId: 10,
          pointerType: "touch",
          bubbles: true,
        }),
      );
      await vi.advanceTimersByTimeAsync(10);
      engageBtn()!.dispatchEvent(
        new MouseEvent("mousedown", { button: 0, bubbles: true }),
      );
      engageBtn()!.dispatchEvent(
        new MouseEvent("mouseup", { button: 0, bubbles: true }),
      );
      engageBtn()!.dispatchEvent(
        new MouseEvent("click", {
          button: 0,
          detail: 1,
          bubbles: true,
          cancelable: true,
        }),
      );
      const overlapUp1 = new KeyboardEvent("keyup", {
        key: " ",
        bubbles: true,
        cancelable: true,
      });
      engageBtn()!.dispatchEvent(overlapUp1);
      if (!overlapUp1.defaultPrevented) {
        engageBtn()!.click();
      }
      await flushMicro();
      expect(teleopCalls.filter((c) => c.engage === true)).toHaveLength(
        engagesBeforeTouchEsc,
      );

      // Reverse overlap order while engaged: pointerdown first + Space keydown -> Escape -> Space keyup first -> pointerup -> timer gap -> mousedown -> mouseup -> click: 1 stop, ZERO re-engage!
      engageBtn()!.click();
      await flushMicro();
      expect(topbarAuth()).toBe("Manual control active · Esc to release");
      const engagesBeforeOverlap2 = teleopCalls.filter(
        (c) => c.engage === true,
      ).length;
      const stopsBeforeOverlap2 = teleopCalls.filter(
        (c) => c.stop === true,
      ).length;
      engageBtn()!.focus();
      engageBtn()!.dispatchEvent(
        new PointerEvent("pointerdown", {
          button: 0,
          isPrimary: true,
          pointerId: 11,
          pointerType: "touch",
          bubbles: true,
        }),
      );
      engageBtn()!.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: " ",
          bubbles: true,
          cancelable: true,
        }),
      );
      window.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Escape",
          bubbles: true,
          cancelable: true,
        }),
      );
      await flushMicro();
      const overlapUp2 = new KeyboardEvent("keyup", {
        key: " ",
        bubbles: true,
        cancelable: true,
      });
      engageBtn()!.dispatchEvent(overlapUp2);
      if (!overlapUp2.defaultPrevented) {
        engageBtn()!.click();
      }
      engageBtn()!.dispatchEvent(
        new PointerEvent("pointerup", {
          button: 0,
          isPrimary: true,
          pointerId: 11,
          pointerType: "touch",
          bubbles: true,
        }),
      );
      await vi.advanceTimersByTimeAsync(10);
      engageBtn()!.dispatchEvent(
        new MouseEvent("mousedown", { button: 0, bubbles: true }),
      );
      engageBtn()!.dispatchEvent(
        new MouseEvent("mouseup", { button: 0, bubbles: true }),
      );
      engageBtn()!.dispatchEvent(
        new MouseEvent("click", {
          button: 0,
          detail: 1,
          bubbles: true,
          cancelable: true,
        }),
      );
      await flushMicro();
      expect(teleopCalls.filter((c) => c.stop === true)).toHaveLength(
        stopsBeforeOverlap2 + 1,
      );
      expect(teleopCalls.filter((c) => c.engage === true)).toHaveLength(
        engagesBeforeOverlap2,
      );
      expect(topbarAuth()).toBe("Manual control ready");

      // (iv) Drag-off + pad blur while engaged: suppressPadBlur does NOT outlive its press, so blurring padEl after dragging off Disengage still releases teleop;
      //      and a leftover cancelled intent from a drag-off neither swallows an assistive-technology click (detail === 0 with no key held) nor blocks a fresh pointerdown!
      engageBtn()!.click();
      await flushMicro();
      expect(topbarAuth()).toBe("Manual control active · Esc to release");
      const padNode = hostEl.querySelector(
        '[data-testid="teleop-velocity-pad"]',
      ) as HTMLElement;
      padNode.focus();
      const stopsBeforeDragOff = teleopCalls.filter(
        (c) => c.stop === true,
      ).length;
      engageBtn()!.dispatchEvent(
        new PointerEvent("pointerdown", {
          button: 0,
          isPrimary: true,
          pointerId: 12,
          bubbles: true,
        }),
      );
      // Drag off button and release on document.body (no click on engageBtn):
      document.body.dispatchEvent(
        new PointerEvent("pointerup", {
          button: 0,
          isPrimary: true,
          pointerId: 12,
          bubbles: true,
        }),
      );
      // Blurring padEl afterwards MUST release teleop!
      padNode.dispatchEvent(
        new FocusEvent("blur", { bubbles: false, relatedTarget: null }),
      );
      await flushMicro();
      expect(teleopCalls.filter((c) => c.stop === true)).toHaveLength(
        stopsBeforeDragOff + 1,
      );
      expect(topbarAuth()).toBe("Manual control ready");

      // Leftover cancelled intent after drag-off does NOT swallow assistive-technology click (detail === 0 with no key held):
      engageBtn()!.dispatchEvent(
        new PointerEvent("pointerdown", {
          button: 0,
          isPrimary: true,
          pointerId: 13,
          bubbles: true,
        }),
      );
      window.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Escape",
          bubbles: true,
          cancelable: true,
        }),
      );
      document.body.dispatchEvent(
        new PointerEvent("pointerup", {
          button: 0,
          isPrimary: true,
          pointerId: 13,
          bubbles: true,
        }),
      );
      engageBtn()!.click(); // detail === 0 with no key held
      await flushMicro();
      expect(topbarAuth()).toBe("Manual control active · Esc to release");

      // Release via Escape, create another leftover cancelled intent via drag-off, then start a fresh primary pointerdown -> engages cleanly!
      window.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Escape",
          bubbles: true,
          cancelable: true,
        }),
      );
      await flushMicro();
      expect(topbarAuth()).toBe("Manual control ready");
      engageBtn()!.dispatchEvent(
        new PointerEvent("pointerdown", {
          button: 0,
          isPrimary: true,
          pointerId: 14,
          bubbles: true,
        }),
      );
      window.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Escape",
          bubbles: true,
          cancelable: true,
        }),
      );
      document.body.dispatchEvent(
        new PointerEvent("pointerup", {
          button: 0,
          isPrimary: true,
          pointerId: 14,
          bubbles: true,
        }),
      );
      const engagesBeforeFreshAfterLeftover = teleopCalls.filter(
        (c) => c.engage === true,
      ).length;
      engageBtn()!.dispatchEvent(
        new PointerEvent("pointerdown", {
          button: 0,
          isPrimary: true,
          pointerId: 15,
          bubbles: true,
        }),
      );
      engageBtn()!.dispatchEvent(
        new PointerEvent("pointerup", {
          button: 0,
          isPrimary: true,
          pointerId: 15,
          bubbles: true,
        }),
      );
      engageBtn()!.dispatchEvent(
        new MouseEvent("click", {
          button: 0,
          detail: 1,
          bubbles: true,
          cancelable: true,
        }),
      );
      await flushMicro();
      expect(teleopCalls.filter((c) => c.engage === true)).toHaveLength(
        engagesBeforeFreshAfterLeftover + 1,
      );
      expect(topbarAuth()).toBe("Manual control active · Esc to release");
    } finally {
      unmount(app);
      hostEl.remove();
      videoStore.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
      vi.unstubAllGlobals();
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  it("enforces #138 600ms target-named Hold to Arm, shared gesture-lifetime transitions, touch-capture bounds cancellation, link_lost vs P1/P4 preemption focus recovery, and state-aware Disarm", async () => {
    vi.useFakeTimers();
    const baseMs = Date.parse("2026-12-25T20:00:00.000Z");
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
      initialBackoffMs: 25,
      maxBackoffMs: 50,
      now: () => clockMs,
    });
    const viewportStore = createViewportStore({ skgStore });
    viewportStore.setWorkspace("pilot");

    const commandCalls: Array<{
      sysid: number;
      vehicle_id?: string;
      action: string;
    }> = [];
    let cmdSeq = 0;
    const controlClient = {
      async submitCommand(req: {
        sysid: number;
        vehicle_id?: string;
        action: string;
      }) {
        commandCalls.push({ ...req });
        cmdSeq += 1;
        return {
          ok: true as const,
          result: {
            command_id: `boxbotix.local.robotics.uxs.command.s${req.sysid}t200nbootc${cmdSeq}`,
            sysid: req.sysid,
            ...(req.vehicle_id ? { vehicle_id: req.vehicle_id } : {}),
            cmd_id: req.action === "arm" || req.action === "disarm" ? 400 : 17,
            action: req.action,
            phase: "confirmed" as const,
            ack_result: 0,
            detail: "Accepted",
            issued_ms: clockMs,
          },
        };
      },
      async submitTeleop() {
        return {
          ok: true as const,
          result: { sysid: 1, lease_active: false },
        };
      },
    };

    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);
    const app = mount(WorkspaceShell, {
      target: hostEl,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        controlClient: controlClient as never,
        now: () => clockMs,
      },
    });

    const flushMicro = async () => {
      for (let i = 0; i < 6; i += 1) {
        await Promise.resolve();
      }
      flushSync();
    };

    let rev = 1;
    const putPeer = (
      endpoint: string,
      sysid: number,
      overrides: Partial<Record<string, unknown>>,
      opts: { observedOffsetMs?: number } = {},
    ) => {
      const obsIso = new Date(
        clockMs + (opts.observedOffsetMs ?? 0),
      ).toISOString();
      const stored = buildVehicleStoredPayload(sysid, overrides, {
        endpoint,
        observedAt: obsIso,
        updatedAt: obsIso,
      });
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: stored.id,
          revision: rev++,
          payload: stored,
        }),
      );
      return stored;
    };

    let ws1Seq = 0;
    const emitWs1Kinematics = (
      vkey: string,
      endpoint: string,
      sysid: number,
      ned: [number, number, number],
      vel: [number, number, number],
      msgId = 32,
    ) => {
      ws1Seq = (ws1Seq + 1) & 0xff;
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: `bbops.telemetry.${vkey}`,
          timestamp: clockMs,
          payload: {
            vehicle_key: vkey,
            endpoint,
            sysid,
            domain: "quadcopter",
            seq: ws1Seq,
            msg_id: msgId,
            quat_wxyz: [1, 0, 0, 0],
            has_attitude: true,
            body_rates: [0, 0, 0],
            ned_xyz: ned,
            has_local_pos: true,
            ned_vel: vel,
            lat_lon_alt: [37.7749, -122.4194, 20],
            has_global_pos: true,
            hdg_deg: 90,
            has_heading: true,
            timestamp: clockMs,
          },
        }),
      );
    };

    try {
      telemetryStore.connect();
      skgStore.connect();
      ws1Rig.latest.serverOpen();
      ws2Rig.latest.serverOpen();

      // Colliding sysid=1 endpoints: vehA (127.0.0.1:14561, disarmed P2 sitl-local) and vehB (127.0.0.1:14562, disarmed P2 direct-bench)
      const vehA = putPeer("127.0.0.1:14561", 1, {
        "dc.terms.title": "UXS-1",
        "uxs.domain.kind": "quadcopter",
        "uxs.authority.state": "companion-teleop",
        "uxs.mode.companion": "disarmed",
        "uxs.link.tier": "sitl-local",
        "uxs.health.armed": false,
      });
      const vehB = putPeer("127.0.0.1:14562", 1, {
        "dc.terms.title": "UXS-1",
        "uxs.domain.kind": "quadcopter",
        "uxs.authority.state": "companion-teleop",
        "uxs.mode.companion": "disarmed",
        "uxs.link.tier": "direct-bench",
        "uxs.health.armed": false,
      });
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: rev++,
        }),
      );
      viewportStore.selectEntity(vehA.id);
      flushSync();

      // Four-zone DOM separation check
      expect(
        hostEl.querySelector('[data-testid="control-discrete-strip"]'),
      ).not.toBeNull();
      expect(
        hostEl.querySelector('[data-testid="control-mode-group"]')?.textContent,
      ).toContain("Flight Mode");
      expect(
        hostEl.querySelector('[data-testid="control-teleop-section"]')
          ?.textContent,
      ).toContain("Manual Velocity Control");
      expect(
        hostEl.querySelector('[data-testid="control-hazard-slot"]'),
      ).not.toBeNull();

      const getArmBtn = () =>
        hostEl.querySelector(
          '[data-testid="cmd-arm"]',
        ) as HTMLButtonElement | null;
      const getDisarmBtn = () =>
        hostEl.querySelector('[data-testid="cmd-disarm"]') as HTMLButtonElement;
      const getHoldBtn = () =>
        hostEl.querySelector(
          '[data-testid="cmd-hold-position"]',
        ) as HTMLButtonElement;

      // 1. Colliding target label on Arm + 0 requests on single click, early release, Escape, blur, and touch slide-outside under implicit capture!
      expect(getArmBtn()?.textContent?.trim()).toBe(
        "Hold to Arm UXS #1 · 127.0.0.1:14561",
      );
      getArmBtn()!.click();
      getArmBtn()!.dispatchEvent(
        new MouseEvent("click", { detail: 1, bubbles: true }),
      );
      await flushMicro();
      expect(commandCalls).toHaveLength(0);

      // Early pointer release at 550 ms -> 0 requests!
      getArmBtn()!.dispatchEvent(
        new PointerEvent("pointerdown", {
          button: 0,
          isPrimary: true,
          pointerId: 1,
          bubbles: true,
        }),
      );
      flushSync();
      expect(getArmBtn()?.getAttribute("data-holding")).toBe("true");
      expect(
        hostEl
          .querySelector('[data-testid="cmd-arm-progress"]')
          ?.getAttribute("data-active"),
      ).toBe("true");
      await vi.advanceTimersByTimeAsync(550);
      window.dispatchEvent(
        new PointerEvent("pointerup", {
          button: 0,
          isPrimary: true,
          pointerId: 1,
          bubbles: true,
        }),
      );
      getArmBtn()!.dispatchEvent(
        new MouseEvent("click", { detail: 1, bubbles: true }),
      );
      await vi.advanceTimersByTimeAsync(200);
      await flushMicro();
      expect(commandCalls).toHaveLength(0);

      // Touch slide outside button bounds under implicit capture (no pointerleave!) at 250 ms with finger held down through 800 ms -> 0 requests!
      vi.spyOn(getArmBtn()!, "getBoundingClientRect").mockReturnValue({
        left: 100,
        top: 100,
        right: 260,
        bottom: 136,
        width: 160,
        height: 36,
        x: 100,
        y: 100,
        toJSON: () => ({}),
      });
      getArmBtn()!.dispatchEvent(
        new PointerEvent("pointerdown", {
          button: 0,
          isPrimary: true,
          pointerId: 7,
          pointerType: "touch",
          clientX: 150,
          clientY: 118,
          bubbles: true,
        }),
      );
      flushSync();
      expect(getArmBtn()?.getAttribute("data-holding")).toBe("true");
      await vi.advanceTimersByTimeAsync(250);
      window.dispatchEvent(
        new PointerEvent("pointermove", {
          isPrimary: true,
          pointerId: 7,
          pointerType: "touch",
          clientX: 275,
          clientY: 118,
          bubbles: true,
        }),
      );
      flushSync();
      expect(getArmBtn()?.getAttribute("data-holding")).toBe("false");
      await vi.advanceTimersByTimeAsync(550);
      window.dispatchEvent(
        new PointerEvent("pointerup", {
          button: 0,
          isPrimary: true,
          pointerId: 7,
          pointerType: "touch",
          clientX: 275,
          clientY: 118,
          bubbles: true,
        }),
      );
      await flushMicro();
      expect(commandCalls).toHaveLength(0);

      // Escape during keyboard Space hold cancels immediately with 0 requests (even as repeat keydowns fire and past 600 ms)!
      getArmBtn()!.focus();
      getArmBtn()!.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: " ",
          bubbles: true,
          cancelable: true,
        }),
      );
      flushSync();
      expect(getArmBtn()?.getAttribute("data-holding")).toBe("true");
      await vi.advanceTimersByTimeAsync(250);
      window.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Escape",
          bubbles: true,
          cancelable: true,
        }),
      );
      getArmBtn()!.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: " ",
          repeat: true,
          bubbles: true,
          cancelable: true,
        }),
      );
      flushSync();
      expect(getArmBtn()?.getAttribute("data-holding")).toBe("false");
      await vi.advanceTimersByTimeAsync(500);
      getArmBtn()!.dispatchEvent(
        new KeyboardEvent("keyup", {
          key: " ",
          bubbles: true,
          cancelable: true,
        }),
      );
      await flushMicro();
      expect(commandCalls).toHaveLength(0);

      // Blur during Enter hold cancels with 0 requests!
      getArmBtn()!.focus();
      getArmBtn()!.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Enter",
          bubbles: true,
          cancelable: true,
        }),
      );
      flushSync();
      expect(getArmBtn()?.getAttribute("data-holding")).toBe("true");
      await vi.advanceTimersByTimeAsync(200);
      getArmBtn()!.dispatchEvent(new FocusEvent("blur"));
      flushSync();
      expect(getArmBtn()?.getAttribute("data-holding")).toBe("false");
      await vi.advanceTimersByTimeAsync(500);
      await flushMicro();
      expect(commandCalls).toHaveLength(0);

      // Target replacement (vehicleKey switch vehA -> vehB) mid-hold across pointer, Space, and Enter sends 0 requests to either peer!
      for (const modality of ["pointer", "Space", "Enter"] as const) {
        viewportStore.selectEntity(vehA.id);
        flushSync();
        if (modality === "pointer") {
          getArmBtn()!.dispatchEvent(
            new PointerEvent("pointerdown", {
              button: 0,
              isPrimary: true,
              pointerId: 11,
              bubbles: true,
            }),
          );
        } else {
          getArmBtn()!.focus();
          getArmBtn()!.dispatchEvent(
            new KeyboardEvent("keydown", {
              key: modality === "Space" ? " " : "Enter",
              bubbles: true,
              cancelable: true,
            }),
          );
        }
        flushSync();
        expect(getArmBtn()?.getAttribute("data-holding")).toBe("true");
        await vi.advanceTimersByTimeAsync(250);
        viewportStore.selectEntity(vehB.id);
        flushSync();
        expect(getArmBtn()?.getAttribute("data-holding")).toBe("false");
        await vi.advanceTimersByTimeAsync(500);
        if (modality === "pointer") {
          window.dispatchEvent(
            new PointerEvent("pointerup", {
              button: 0,
              isPrimary: true,
              pointerId: 11,
              bubbles: true,
            }),
          );
          getArmBtn()!.dispatchEvent(
            new MouseEvent("click", { detail: 1, bubbles: true }),
          );
        } else {
          getArmBtn()!.dispatchEvent(
            new KeyboardEvent("keyup", {
              key: modality === "Space" ? " " : "Enter",
              bubbles: true,
              cancelable: true,
            }),
          );
        }
        await flushMicro();
        expect(commandCalls).toHaveLength(0);
      }

      // Full 600 ms Enter hold (with auto-repeats and delayed release at 800 ms) dispatches Arm strictly ONCE to vehA!
      viewportStore.selectEntity(vehA.id);
      flushSync();
      getArmBtn()!.focus();
      getArmBtn()!.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Enter",
          bubbles: true,
          cancelable: true,
        }),
      );
      await vi.advanceTimersByTimeAsync(300);
      getArmBtn()!.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Enter",
          repeat: true,
          bubbles: true,
          cancelable: true,
        }),
      );
      expect(commandCalls).toHaveLength(0);
      await vi.advanceTimersByTimeAsync(300);
      await flushMicro();
      expect(commandCalls).toEqual([
        {
          sysid: 1,
          vehicle_id: "v4-127-0-0-1-p14561-s1",
          action: "arm",
        },
      ]);
      getArmBtn()!.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Enter",
          repeat: true,
          bubbles: true,
          cancelable: true,
        }),
      );
      await vi.advanceTimersByTimeAsync(200);
      getArmBtn()!.dispatchEvent(
        new KeyboardEvent("keyup", {
          key: "Enter",
          bubbles: true,
          cancelable: true,
        }),
      );
      await flushMicro();
      expect(commandCalls).toHaveLength(1);

      // 2. link_lost while P2 remains selected keeps cmd-arm mounted and disabled/blocked, whereas P4/P1 hides cmd-arm and recovers focus!
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.v4-127-0-0-1-p14561-s1",
          timestamp: clockMs + 50,
          payload: {
            vehicle_key: "v4-127-0-0-1-p14561-s1",
            endpoint: "127.0.0.1:14561",
            sysid: 1,
            entity_id: vehA.id,
            domain: "quadcopter",
            seq: 30,
            msg_id: 0,
            kind: "link_lost",
            reasons: ["link_timeout"],
            armed: false,
            authority: "companion-teleop",
            companion_mode: "disarmed",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: clockMs + 50,
          },
        }),
      );
      flushSync();
      expect(getArmBtn()).not.toBeNull();
      expect(getArmBtn()!.disabled).toBe(true);

      // Restore link on vehA, focus cmd-arm, start a hold, and inject P4 preemption mid-hold:
      // cancels with 0 requests, hides cmd-arm, and recovers focus to enabled Hold Position (never document.body)!
      clockMs += 100;
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.v4-127-0-0-1-p14561-s1",
          timestamp: clockMs,
          payload: {
            vehicle_key: "v4-127-0-0-1-p14561-s1",
            endpoint: "127.0.0.1:14561",
            sysid: 1,
            entity_id: vehA.id,
            domain: "quadcopter",
            seq: 31,
            msg_id: 0,
            kind: "link_restored",
            reasons: ["link_restored"],
            armed: false,
            authority: "companion-teleop",
            companion_mode: "disarmed",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: clockMs,
          },
        }),
      );
      putPeer("127.0.0.1:14561", 1, {
        "dc.terms.title": "UXS-1",
        "uxs.domain.kind": "quadcopter",
        "uxs.authority.state": "companion-teleop",
        "uxs.mode.companion": "disarmed",
        "uxs.link.tier": "sitl-local",
        "uxs.health.armed": false,
      });
      flushSync();
      expect(getArmBtn()!.disabled).toBe(false);
      getArmBtn()!.focus();
      expect(document.activeElement).toBe(getArmBtn());
      getArmBtn()!.dispatchEvent(
        new PointerEvent("pointerdown", {
          button: 0,
          isPrimary: true,
          pointerId: 19,
          bubbles: true,
        }),
      );
      flushSync();
      expect(getArmBtn()?.getAttribute("data-holding")).toBe("true");
      await vi.advanceTimersByTimeAsync(200);
      clockMs += 20;
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.v4-127-0-0-1-p14561-s1",
          timestamp: clockMs,
          payload: {
            vehicle_key: "v4-127-0-0-1-p14561-s1",
            endpoint: "127.0.0.1:14561",
            sysid: 1,
            entity_id: vehA.id,
            domain: "quadcopter",
            seq: 32,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["authority_changed"],
            armed: false,
            authority: "mcu-failsafe",
            companion_mode: "disarmed",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: true,
              crsf_link_healthy: true,
              companion_trunk_healthy: false,
            },
            failsafes: 1,
            timestamp: clockMs,
          },
        }),
      );
      flushSync();
      expect(getArmBtn()).toBeNull();
      expect(document.activeElement).toBe(
        hostEl.querySelector('[data-testid="control-panel"]'),
      );
      expect(document.activeElement).not.toBe(getHoldBtn());
      window.dispatchEvent(
        new PointerEvent("pointerup", {
          button: 0,
          isPrimary: true,
          pointerId: 19,
          bubbles: true,
        }),
      );
      await vi.advanceTimersByTimeAsync(600);
      await flushMicro();
      expect(commandCalls).toHaveLength(1);

      // Held Enter on Arm across P4 removal recovers focus to non-actuating control-panel (never triggering Hold Position on Enter repeats),
      // and same-flush WS1 P4 -> P2 (and same-flush SKG P4 -> P2) during Enter on Arm latches P4 and sends ZERO Arm requests!
      clockMs += 50;
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.v4-127-0-0-1-p14561-s1",
          timestamp: clockMs,
          payload: {
            vehicle_key: "v4-127-0-0-1-p14561-s1",
            endpoint: "127.0.0.1:14561",
            sysid: 1,
            entity_id: vehA.id,
            domain: "quadcopter",
            seq: 33,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["authority_changed"],
            armed: false,
            authority: "companion-teleop",
            companion_mode: "disarmed",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 1,
            timestamp: clockMs,
          },
        }),
      );
      flushSync();
      getArmBtn()!.focus();
      getArmBtn()!.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Enter",
          bubbles: true,
          cancelable: true,
        }),
      );
      flushSync();
      expect(getArmBtn()?.getAttribute("data-holding")).toBe("true");
      await vi.advanceTimersByTimeAsync(150);
      clockMs += 20;
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.v4-127-0-0-1-p14561-s1",
          timestamp: clockMs,
          payload: {
            vehicle_key: "v4-127-0-0-1-p14561-s1",
            endpoint: "127.0.0.1:14561",
            sysid: 1,
            entity_id: vehA.id,
            domain: "quadcopter",
            seq: 34,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["authority_changed"],
            armed: false,
            authority: "mcu-failsafe",
            companion_mode: "disarmed",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: true,
              crsf_link_healthy: true,
              companion_trunk_healthy: false,
            },
            failsafes: 2,
            timestamp: clockMs,
          },
        }),
      );
      flushSync();
      expect(getArmBtn()).toBeNull();
      const panelEl = hostEl.querySelector(
        '[data-testid="control-panel"]',
      ) as HTMLElement;
      expect(document.activeElement).toBe(panelEl);
      const repeatOnFocusedTarget = new KeyboardEvent("keydown", {
        key: "Enter",
        repeat: true,
        bubbles: true,
        cancelable: true,
      });
      (document.activeElement as HTMLElement).dispatchEvent(
        repeatOnFocusedTarget,
      );
      if (
        !repeatOnFocusedTarget.defaultPrevented &&
        document.activeElement instanceof HTMLButtonElement
      ) {
        document.activeElement.click();
      }
      await vi.advanceTimersByTimeAsync(600);
      (document.activeElement as HTMLElement).dispatchEvent(
        new KeyboardEvent("keyup", {
          key: "Enter",
          bubbles: true,
          cancelable: true,
        }),
      );
      await flushMicro();
      expect(commandCalls).toHaveLength(1);

      // Same-flush WS1 P4 -> P2 AND same-flush SKG P4 -> P2 during Enter on Arm:
      for (const lane of ["ws1", "skg"] as const) {
        clockMs += 50;
        putPeer("127.0.0.1:14561", 1, {
          "dc.terms.title": "UXS-1",
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "disarmed",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": false,
        });
        ws1Rig.latest.serverMessage(
          JSON.stringify({
            type: "data",
            subject: "bbops.telemetry.events.v4-127-0-0-1-p14561-s1",
            timestamp: clockMs,
            payload: {
              vehicle_key: "v4-127-0-0-1-p14561-s1",
              endpoint: "127.0.0.1:14561",
              sysid: 1,
              entity_id: vehA.id,
              domain: "quadcopter",
              seq: lane === "ws1" ? 35 : 38,
              msg_id: 0,
              kind: "heartbeat_edge",
              reasons: ["authority_changed"],
              armed: false,
              authority: "companion-teleop",
              companion_mode: "disarmed",
              link_tier: "sitl-local",
              flags: {
                clock_sync_locked: true,
                teleop_deadman_clamped: false,
                crsf_link_healthy: true,
                companion_trunk_healthy: true,
              },
              failsafes: 2,
              timestamp: clockMs,
            },
          }),
        );
        flushSync();
        getArmBtn()!.focus();
        getArmBtn()!.dispatchEvent(
          new KeyboardEvent("keydown", {
            key: "Enter",
            bubbles: true,
            cancelable: true,
          }),
        );
        flushSync();
        expect(getArmBtn()?.getAttribute("data-holding")).toBe("true");
        await vi.advanceTimersByTimeAsync(200);
        if (lane === "ws1") {
          clockMs += 10;
          ws1Rig.latest.serverMessage(
            JSON.stringify({
              type: "data",
              subject: "bbops.telemetry.events.v4-127-0-0-1-p14561-s1",
              timestamp: clockMs,
              payload: {
                vehicle_key: "v4-127-0-0-1-p14561-s1",
                endpoint: "127.0.0.1:14561",
                sysid: 1,
                entity_id: vehA.id,
                domain: "quadcopter",
                seq: 36,
                msg_id: 0,
                kind: "heartbeat_edge",
                reasons: ["authority_changed"],
                armed: false,
                authority: "mcu-failsafe",
                companion_mode: "disarmed",
                link_tier: "sitl-local",
                flags: {
                  clock_sync_locked: true,
                  teleop_deadman_clamped: true,
                  crsf_link_healthy: true,
                  companion_trunk_healthy: false,
                },
                failsafes: 3,
                timestamp: clockMs,
              },
            }),
          );
          clockMs += 10;
          ws1Rig.latest.serverMessage(
            JSON.stringify({
              type: "data",
              subject: "bbops.telemetry.events.v4-127-0-0-1-p14561-s1",
              timestamp: clockMs,
              payload: {
                vehicle_key: "v4-127-0-0-1-p14561-s1",
                endpoint: "127.0.0.1:14561",
                sysid: 1,
                entity_id: vehA.id,
                domain: "quadcopter",
                seq: 37,
                msg_id: 0,
                kind: "heartbeat_edge",
                reasons: ["authority_changed"],
                armed: false,
                authority: "companion-teleop",
                companion_mode: "disarmed",
                link_tier: "sitl-local",
                flags: {
                  clock_sync_locked: true,
                  teleop_deadman_clamped: false,
                  crsf_link_healthy: true,
                  companion_trunk_healthy: true,
                },
                failsafes: 3,
                timestamp: clockMs,
              },
            }),
          );
        } else {
          clockMs += 10;
          putPeer("127.0.0.1:14561", 1, {
            "dc.terms.title": "UXS-1",
            "uxs.domain.kind": "quadcopter",
            "uxs.authority.state": "mcu-failsafe",
            "uxs.mode.companion": "disarmed",
            "uxs.link.tier": "sitl-local",
            "uxs.health.armed": false,
          });
          clockMs += 10;
          putPeer("127.0.0.1:14561", 1, {
            "dc.terms.title": "UXS-1",
            "uxs.domain.kind": "quadcopter",
            "uxs.authority.state": "companion-teleop",
            "uxs.mode.companion": "disarmed",
            "uxs.link.tier": "sitl-local",
            "uxs.health.armed": false,
          });
        }
        flushSync();
        expect(
          hostEl.querySelector('[data-testid="control-preemption-banner"]'),
        ).not.toBeNull();
        expect(getArmBtn()?.getAttribute("data-holding")).toBe("false");
        await vi.advanceTimersByTimeAsync(500);
        getArmBtn()!.dispatchEvent(
          new KeyboardEvent("keyup", {
            key: "Enter",
            bubbles: true,
            cancelable: true,
          }),
        );
        await flushMicro();
        expect(commandCalls).toHaveLength(1);
      }

      // 3. Shared gesture-lifetime rule on Disarm across BOTH transitions (hold -> instant and instant -> hold)
      //    and across pointer, Space, and Enter, plus target replacement!
      for (const modality of ["pointer", "Space", "Enter"] as const) {
        clockMs += 100;
        putPeer("127.0.0.1:14561", 1, {
          "dc.terms.title": "UXS-1",
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.kinematics.ned": [0, 0, -25],
          "uxs.kinematics.vx": 2,
          "uxs.kinematics.vy": 0,
          "uxs.kinematics.vz": 0,
        });
        emitWs1Kinematics(
          "v4-127-0-0-1-p14561-s1",
          "127.0.0.1:14561",
          1,
          [0, 0, -25],
          [2, 0, 0],
        );
        viewportStore.selectEntity(vehA.id);
        flushSync();
        expect(getDisarmBtn().getAttribute("data-hold-mode")).toBe("hold");
        expect(getDisarmBtn().textContent?.trim()).toBe(
          "Hold to Disarm (Cuts Motors)",
        );

        const countBefore = commandCalls.length;
        if (modality === "pointer") {
          getDisarmBtn().dispatchEvent(
            new PointerEvent("pointerdown", {
              button: 0,
              isPrimary: true,
              pointerId: 31,
              bubbles: true,
            }),
          );
        } else {
          getDisarmBtn().focus();
          getDisarmBtn().dispatchEvent(
            new KeyboardEvent("keydown", {
              key: modality === "Space" ? " " : "Enter",
              bubbles: true,
              cancelable: true,
            }),
          );
        }
        flushSync();
        expect(getDisarmBtn().getAttribute("data-holding")).toBe("true");
        await vi.advanceTimersByTimeAsync(200);
        clockMs += 200;
        emitWs1Kinematics(
          "v4-127-0-0-1-p14561-s1",
          "127.0.0.1:14561",
          1,
          [0, 0, -0.1],
          [0, 0, 0],
        );
        flushSync();
        expect(getDisarmBtn().getAttribute("data-hold-mode")).toBe("instant");
        expect(getDisarmBtn().textContent?.trim()).toBe("Disarm");

        await vi.advanceTimersByTimeAsync(100);
        clockMs += 100;
        if (modality === "pointer") {
          window.dispatchEvent(
            new PointerEvent("pointerup", {
              button: 0,
              isPrimary: true,
              pointerId: 31,
              bubbles: true,
            }),
          );
          getDisarmBtn().dispatchEvent(
            new MouseEvent("click", { detail: 1, bubbles: true }),
          );
        } else {
          getDisarmBtn().dispatchEvent(
            new KeyboardEvent("keyup", {
              key: modality === "Space" ? " " : "Enter",
              bubbles: true,
              cancelable: true,
            }),
          );
        }
        await vi.advanceTimersByTimeAsync(400);
        await flushMicro();
        expect(commandCalls).toHaveLength(countBefore);

        // Guarded press held past 600 ms across hold -> instant transition and released at 750 ms -> STRICTLY ONE request!
        emitWs1Kinematics(
          "v4-127-0-0-1-p14561-s1",
          "127.0.0.1:14561",
          1,
          [0, 0, -20],
          [1, 0, 0],
        );
        flushSync();
        expect(getDisarmBtn().getAttribute("data-hold-mode")).toBe("hold");
        if (modality === "pointer") {
          getDisarmBtn().dispatchEvent(
            new PointerEvent("pointerdown", {
              button: 0,
              isPrimary: true,
              pointerId: 32,
              bubbles: true,
            }),
          );
        } else {
          getDisarmBtn().focus();
          getDisarmBtn().dispatchEvent(
            new KeyboardEvent("keydown", {
              key: modality === "Space" ? " " : "Enter",
              bubbles: true,
              cancelable: true,
            }),
          );
        }
        await vi.advanceTimersByTimeAsync(200);
        clockMs += 200;
        emitWs1Kinematics(
          "v4-127-0-0-1-p14561-s1",
          "127.0.0.1:14561",
          1,
          [0, 0, 0],
          [0, 0, 0],
        );
        flushSync();
        expect(getDisarmBtn().getAttribute("data-hold-mode")).toBe("instant");
        await vi.advanceTimersByTimeAsync(400);
        clockMs += 400;
        await flushMicro();
        expect(commandCalls).toHaveLength(countBefore + 1);
        expect(commandCalls.at(-1)).toEqual({
          sysid: 1,
          vehicle_id: "v4-127-0-0-1-p14561-s1",
          action: "disarm",
        });
        await vi.advanceTimersByTimeAsync(150);
        if (modality === "pointer") {
          window.dispatchEvent(
            new PointerEvent("pointerup", {
              button: 0,
              isPrimary: true,
              pointerId: 32,
              bubbles: true,
            }),
          );
          getDisarmBtn().dispatchEvent(
            new MouseEvent("click", { detail: 1, bubbles: true }),
          );
        } else {
          getDisarmBtn().dispatchEvent(
            new KeyboardEvent("keyup", {
              key: modality === "Space" ? " " : "Enter",
              bubbles: true,
              cancelable: true,
            }),
          );
        }
        await flushMicro();
        expect(commandCalls).toHaveLength(countBefore + 1);
      }

      // Reverse transition (instant -> hold mid-press on pointer and Space) cancels instant press and requires a fresh 600 ms hold!
      for (const modality of ["pointer", "Space"] as const) {
        clockMs += 100;
        emitWs1Kinematics(
          "v4-127-0-0-1-p14561-s1",
          "127.0.0.1:14561",
          1,
          [0, 0, 0],
          [0, 0, 0],
        );
        flushSync();
        expect(getDisarmBtn().getAttribute("data-hold-mode")).toBe("instant");
        const countBefore = commandCalls.length;
        if (modality === "pointer") {
          getDisarmBtn().dispatchEvent(
            new PointerEvent("pointerdown", {
              button: 0,
              isPrimary: true,
              pointerId: 41,
              bubbles: true,
            }),
          );
        } else {
          getDisarmBtn().focus();
          getDisarmBtn().dispatchEvent(
            new KeyboardEvent("keydown", {
              key: " ",
              bubbles: true,
              cancelable: true,
            }),
          );
        }
        clockMs += 80;
        emitWs1Kinematics(
          "v4-127-0-0-1-p14561-s1",
          "127.0.0.1:14561",
          1,
          [0, 0, -3],
          [0, 0, -1.5],
        );
        flushSync();
        expect(getDisarmBtn().getAttribute("data-hold-mode")).toBe("hold");
        await vi.advanceTimersByTimeAsync(700);
        if (modality === "pointer") {
          window.dispatchEvent(
            new PointerEvent("pointerup", {
              button: 0,
              isPrimary: true,
              pointerId: 41,
              bubbles: true,
            }),
          );
          getDisarmBtn().dispatchEvent(
            new MouseEvent("click", { detail: 1, bubbles: true }),
          );
        } else {
          getDisarmBtn().dispatchEvent(
            new KeyboardEvent("keyup", {
              key: " ",
              bubbles: true,
              cancelable: true,
            }),
          );
        }
        await flushMicro();
        expect(commandCalls).toHaveLength(countBefore);
      }

      // Fresh instant activation on grounded Quadcopter across pointer, Space, and Enter dispatches immediately to the bound target!
      clockMs += 100;
      emitWs1Kinematics(
        "v4-127-0-0-1-p14561-s1",
        "127.0.0.1:14561",
        1,
        [0, 0, -0.2],
        [0.05, 0, 0],
      );
      flushSync();
      expect(getDisarmBtn().getAttribute("data-hold-mode")).toBe("instant");
      const beforeInstant = commandCalls.length;
      getDisarmBtn().dispatchEvent(
        new PointerEvent("pointerdown", {
          button: 0,
          isPrimary: true,
          pointerId: 51,
          bubbles: true,
        }),
      );
      window.dispatchEvent(
        new PointerEvent("pointerup", {
          button: 0,
          isPrimary: true,
          pointerId: 51,
          bubbles: true,
        }),
      );
      getDisarmBtn().dispatchEvent(
        new MouseEvent("click", { detail: 1, bubbles: true }),
      );
      await flushMicro();
      expect(commandCalls).toHaveLength(beforeInstant + 1);
      getDisarmBtn().focus();
      getDisarmBtn().dispatchEvent(
        new KeyboardEvent("keydown", {
          key: " ",
          bubbles: true,
          cancelable: true,
        }),
      );
      getDisarmBtn().dispatchEvent(
        new KeyboardEvent("keyup", {
          key: " ",
          bubbles: true,
          cancelable: true,
        }),
      );
      await flushMicro();
      expect(commandCalls).toHaveLength(beforeInstant + 2);
      getDisarmBtn().dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Enter",
          bubbles: true,
          cancelable: true,
        }),
      );
      getDisarmBtn().dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Enter",
          repeat: true,
          bubbles: true,
          cancelable: true,
        }),
      );
      getDisarmBtn().dispatchEvent(
        new KeyboardEvent("keyup", {
          key: "Enter",
          bubbles: true,
          cancelable: true,
        }),
      );
      await flushMicro();
      expect(commandCalls).toHaveLength(beforeInstant + 3);

      // Instant Space press cancelled by target replacement (vehA -> armed direct-bench vehB) before Space keyup sends ZERO requests to vehB!
      putPeer("127.0.0.1:14562", 1, {
        "dc.terms.title": "UXS-1",
        "uxs.domain.kind": "quadcopter",
        "uxs.authority.state": "companion-teleop",
        "uxs.mode.companion": "teleop-velocity",
        "uxs.link.tier": "direct-bench",
        "uxs.health.armed": true,
        "uxs.kinematics.ned": [0, 0, -30],
      });
      flushSync();
      const beforeTargetReplaceInstant = commandCalls.length;
      getDisarmBtn().focus();
      getDisarmBtn().dispatchEvent(
        new KeyboardEvent("keydown", {
          key: " ",
          bubbles: true,
          cancelable: true,
        }),
      );
      viewportStore.selectEntity(vehB.id);
      flushSync();
      expect(getDisarmBtn().getAttribute("data-hold-mode")).toBe("instant");
      getDisarmBtn().dispatchEvent(
        new KeyboardEvent("keyup", {
          key: " ",
          bubbles: true,
          cancelable: true,
        }),
      );
      await flushMicro();
      expect(commandCalls).toHaveLength(beforeTargetReplaceInstant);

      // Clicking disabled Disarm on airborne direct-bench vehB fires ZERO requests and renders hardware-switch reason,
      // whereas switching vehB to sitl-local Rover enables instant Disarm and fires immediately to vehB (:14562)!
      expect(getDisarmBtn().disabled).toBe(true);
      expect(
        hostEl.querySelector('[data-testid="control-arm-switch-reason"]')
          ?.textContent,
      ).toContain("Use RC hardware arm switch");
      getDisarmBtn().click();
      await flushMicro();
      expect(commandCalls).toHaveLength(beforeTargetReplaceInstant);

      putPeer("127.0.0.1:14562", 1, {
        "dc.terms.title": "UXS-1",
        "uxs.domain.kind": "rover",
        "uxs.authority.state": "companion-teleop",
        "uxs.mode.companion": "teleop-velocity",
        "uxs.link.tier": "sitl-local",
        "uxs.health.armed": true,
      });
      flushSync();
      expect(getDisarmBtn().disabled).toBe(false);
      expect(
        hostEl.querySelector('[data-testid="control-arm-switch-reason"]'),
      ).toBeNull();
      getDisarmBtn().click();
      await flushMicro();
      expect(commandCalls).toHaveLength(beforeTargetReplaceInstant + 1);
      expect(commandCalls.at(-1)).toEqual({
        sysid: 1,
        vehicle_id: "v4-127-0-0-1-p14562-s1",
        action: "disarm",
      });

      // 4. Armed P4 preemption mid-hold on Disarm (where emergency Disarm stays enabled!) cancels existing hold
      //    across pointer, Space, and Enter (including Enter when P2 returns before 600 ms expiry) with 0 calls,
      //    while a fresh post-edge P4 emergency Disarm hold dispatches strictly 1 call to the intended endpoint!
      viewportStore.selectEntity(vehA.id);
      for (const modality of ["pointer", "Space", "Enter"] as const) {
        clockMs += 100;
        putPeer("127.0.0.1:14561", 1, {
          "dc.terms.title": "UXS-1",
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.kinematics.ned": [0, 0, -25],
          "uxs.kinematics.vx": 2,
          "uxs.kinematics.vy": 0,
          "uxs.kinematics.vz": 0,
        });
        ws1Rig.latest.serverMessage(
          JSON.stringify({
            type: "data",
            subject: "bbops.telemetry.events.v4-127-0-0-1-p14561-s1",
            timestamp: clockMs,
            payload: {
              vehicle_key: "v4-127-0-0-1-p14561-s1",
              endpoint: "127.0.0.1:14561",
              sysid: 1,
              entity_id: vehA.id,
              domain: "quadcopter",
              seq: 40,
              msg_id: 0,
              kind: "heartbeat_edge",
              reasons: ["authority_changed"],
              armed: true,
              authority: "companion-teleop",
              companion_mode: "teleop-velocity",
              link_tier: "sitl-local",
              flags: {
                clock_sync_locked: true,
                teleop_deadman_clamped: false,
                crsf_link_healthy: true,
                companion_trunk_healthy: true,
              },
              failsafes: 3,
              timestamp: clockMs,
            },
          }),
        );
        emitWs1Kinematics(
          "v4-127-0-0-1-p14561-s1",
          "127.0.0.1:14561",
          1,
          [0, 0, -25],
          [2, 0, 0],
        );
        flushSync();
        const baselineCalls = commandCalls.length;
        if (modality === "pointer") {
          getDisarmBtn().dispatchEvent(
            new PointerEvent("pointerdown", {
              button: 0,
              isPrimary: true,
              pointerId: 61,
              bubbles: true,
            }),
          );
        } else {
          getDisarmBtn().focus();
          getDisarmBtn().dispatchEvent(
            new KeyboardEvent("keydown", {
              key: modality === "Space" ? " " : "Enter",
              bubbles: true,
              cancelable: true,
            }),
          );
        }
        flushSync();
        expect(getDisarmBtn().getAttribute("data-holding")).toBe("true");
        await vi.advanceTimersByTimeAsync(200);
        clockMs += 200;
        // Enter P4 McuFailsafe while armed (Disarm button remains enabled for emergency motor cutoff, but existing hold MUST end!)
        putPeer("127.0.0.1:14561", 1, {
          "dc.terms.title": "UXS-1",
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "mcu-failsafe",
          "uxs.mode.companion": "hold-position",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.kinematics.ned": [0, 0, -25],
          "uxs.kinematics.vx": 2,
          "uxs.kinematics.vy": 0,
          "uxs.kinematics.vz": 0,
        });
        flushSync();
        expect(getDisarmBtn().disabled).toBe(false);
        expect(getDisarmBtn().getAttribute("data-holding")).toBe("false");
        if (modality === "Enter") {
          // Return P2 before the original 600 ms expiry while Enter is still held:
          await vi.advanceTimersByTimeAsync(150);
          clockMs += 150;
          putPeer("127.0.0.1:14561", 1, {
            "dc.terms.title": "UXS-1",
            "uxs.domain.kind": "quadcopter",
            "uxs.authority.state": "companion-teleop",
            "uxs.mode.companion": "hold-position",
            "uxs.link.tier": "sitl-local",
            "uxs.health.armed": true,
            "uxs.kinematics.ned": [0, 0, -25],
            "uxs.kinematics.vx": 2,
            "uxs.kinematics.vy": 0,
            "uxs.kinematics.vz": 0,
          });
          flushSync();
        }
        await vi.advanceTimersByTimeAsync(500);
        clockMs += 500;
        if (modality === "pointer") {
          window.dispatchEvent(
            new PointerEvent("pointerup", {
              button: 0,
              isPrimary: true,
              pointerId: 61,
              bubbles: true,
            }),
          );
          getDisarmBtn().dispatchEvent(
            new MouseEvent("click", { detail: 1, bubbles: true }),
          );
        } else {
          getDisarmBtn().dispatchEvent(
            new KeyboardEvent("keyup", {
              key: modality === "Space" ? " " : "Enter",
              bubbles: true,
              cancelable: true,
            }),
          );
        }
        await flushMicro();
        expect(commandCalls).toHaveLength(baselineCalls);

        // Fresh eligible P4 emergency Disarm hold started AFTER entering P4 sends strictly 1 Disarm to vehA!
        clockMs += 50;
        putPeer("127.0.0.1:14561", 1, {
          "dc.terms.title": "UXS-1",
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "mcu-failsafe",
          "uxs.mode.companion": "hold-position",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.kinematics.ned": [0, 0, -25],
          "uxs.kinematics.vx": 2,
          "uxs.kinematics.vy": 0,
          "uxs.kinematics.vz": 0,
        });
        flushSync();
        if (modality === "pointer") {
          getDisarmBtn().dispatchEvent(
            new PointerEvent("pointerdown", {
              button: 0,
              isPrimary: true,
              pointerId: 62,
              bubbles: true,
            }),
          );
        } else {
          getDisarmBtn().focus();
          getDisarmBtn().dispatchEvent(
            new KeyboardEvent("keydown", {
              key: modality === "Space" ? " " : "Enter",
              bubbles: true,
              cancelable: true,
            }),
          );
        }
        flushSync();
        expect(getDisarmBtn().getAttribute("data-holding")).toBe("true");
        await vi.advanceTimersByTimeAsync(601);
        clockMs += 601;
        await flushMicro();
        expect(commandCalls).toHaveLength(baselineCalls + 1);
        expect(commandCalls.at(-1)).toEqual({
          sysid: 1,
          vehicle_id: "v4-127-0-0-1-p14561-s1",
          action: "disarm",
        });
        if (modality === "pointer") {
          window.dispatchEvent(
            new PointerEvent("pointerup", {
              button: 0,
              isPrimary: true,
              pointerId: 62,
              bubbles: true,
            }),
          );
          getDisarmBtn().dispatchEvent(
            new MouseEvent("click", { detail: 1, bubbles: true }),
          );
        } else {
          getDisarmBtn().dispatchEvent(
            new KeyboardEvent("keyup", {
              key: modality === "Space" ? " " : "Enter",
              bubbles: true,
              cancelable: true,
            }),
          );
        }
        await flushMicro();
        expect(commandCalls).toHaveLength(baselineCalls + 1);
      }

      // 5. Cancelled pointer retirement on window blur, button blur, and document hidden (lost outside release):
      //    late old click is rejected (0 calls), fresh 601 ms Enter on Arm succeeds (1 call), fresh first instant Disarm click succeeds (1 call),
      //    and an unrelated pointer click during an unreleased instant Space press never consumes or triggers against the Space press!
      for (const lossKind of [
        "window-blur",
        "button-blur",
        "hidden",
      ] as const) {
        clockMs += 100;
        putPeer("127.0.0.1:14561", 1, {
          "dc.terms.title": "UXS-1",
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "disarmed",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": false,
        });
        ws1Rig.latest.serverMessage(
          JSON.stringify({
            type: "data",
            subject: "bbops.telemetry.events.v4-127-0-0-1-p14561-s1",
            timestamp: clockMs,
            payload: {
              vehicle_key: "v4-127-0-0-1-p14561-s1",
              endpoint: "127.0.0.1:14561",
              sysid: 1,
              entity_id: vehA.id,
              domain: "quadcopter",
              seq: 45,
              msg_id: 0,
              kind: "heartbeat_edge",
              reasons: ["authority_changed"],
              armed: false,
              authority: "companion-teleop",
              companion_mode: "disarmed",
              link_tier: "sitl-local",
              flags: {
                clock_sync_locked: true,
                teleop_deadman_clamped: false,
                crsf_link_healthy: true,
                companion_trunk_healthy: true,
              },
              failsafes: 3,
              timestamp: clockMs,
            },
          }),
        );
        flushSync();
        const beforeArmLoss = commandCalls.length;
        getArmBtn()!.focus();
        getArmBtn()!.dispatchEvent(
          new PointerEvent("pointerdown", {
            button: 0,
            isPrimary: true,
            pointerId: 81,
            bubbles: true,
          }),
        );
        flushSync();
        expect(getArmBtn()?.getAttribute("data-holding")).toBe("true");
        if (lossKind === "window-blur") {
          window.dispatchEvent(new FocusEvent("blur"));
        } else if (lossKind === "button-blur") {
          getArmBtn()!.dispatchEvent(new FocusEvent("blur"));
        } else {
          Object.defineProperty(document, "visibilityState", {
            configurable: true,
            value: "hidden",
          });
          document.dispatchEvent(new Event("visibilitychange"));
          Object.defineProperty(document, "visibilityState", {
            configurable: true,
            value: "visible",
          });
          document.dispatchEvent(new Event("visibilitychange"));
        }
        flushSync();
        expect(getArmBtn()?.getAttribute("data-holding")).toBe("false");
        // No pointerup arrives (released outside window); late old click arrives -> 0 calls!
        getArmBtn()!.dispatchEvent(
          new MouseEvent("click", { detail: 1, bubbles: true }),
        );
        await vi.advanceTimersByTimeAsync(650);
        await flushMicro();
        expect(commandCalls).toHaveLength(beforeArmLoss);

        // Refocus and perform a fresh 601 ms Enter hold on enabled Arm -> strictly 1 call!
        getArmBtn()!.focus();
        getArmBtn()!.dispatchEvent(
          new KeyboardEvent("keydown", {
            key: "Enter",
            bubbles: true,
            cancelable: true,
          }),
        );
        flushSync();
        expect(getArmBtn()?.getAttribute("data-holding")).toBe("true");
        await vi.advanceTimersByTimeAsync(601);
        getArmBtn()!.dispatchEvent(
          new KeyboardEvent("keyup", {
            key: "Enter",
            bubbles: true,
            cancelable: true,
          }),
        );
        await flushMicro();
        expect(commandCalls).toHaveLength(beforeArmLoss + 1);
        expect(commandCalls.at(-1)).toEqual({
          sysid: 1,
          vehicle_id: "v4-127-0-0-1-p14561-s1",
          action: "arm",
        });

        // Now test lost release + late old click + fresh first click on instant Disarm!
        clockMs += 50;
        putPeer("127.0.0.1:14561", 1, {
          "dc.terms.title": "UXS-1",
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.kinematics.ned": [0, 0, -0.1],
          "uxs.kinematics.vx": 0,
          "uxs.kinematics.vy": 0,
          "uxs.kinematics.vz": 0,
        });
        ws1Rig.latest.serverMessage(
          JSON.stringify({
            type: "data",
            subject: "bbops.telemetry.events.v4-127-0-0-1-p14561-s1",
            timestamp: clockMs,
            payload: {
              vehicle_key: "v4-127-0-0-1-p14561-s1",
              endpoint: "127.0.0.1:14561",
              sysid: 1,
              entity_id: vehA.id,
              domain: "quadcopter",
              seq: 46,
              msg_id: 0,
              kind: "heartbeat_edge",
              reasons: ["armed_changed"],
              armed: true,
              authority: "companion-teleop",
              companion_mode: "teleop-velocity",
              link_tier: "sitl-local",
              flags: {
                clock_sync_locked: true,
                teleop_deadman_clamped: false,
                crsf_link_healthy: true,
                companion_trunk_healthy: true,
              },
              failsafes: 3,
              timestamp: clockMs,
            },
          }),
        );
        emitWs1Kinematics(
          "v4-127-0-0-1-p14561-s1",
          "127.0.0.1:14561",
          1,
          [0, 0, -0.1],
          [0, 0, 0],
        );
        flushSync();
        expect(getDisarmBtn().getAttribute("data-hold-mode")).toBe("instant");
        const beforeDisarmLoss = commandCalls.length;
        getDisarmBtn().focus();
        getDisarmBtn().dispatchEvent(
          new PointerEvent("pointerdown", {
            button: 0,
            isPrimary: true,
            pointerId: 82,
            bubbles: true,
          }),
        );
        if (lossKind === "window-blur") {
          window.dispatchEvent(new FocusEvent("blur"));
        } else if (lossKind === "button-blur") {
          getDisarmBtn().dispatchEvent(new FocusEvent("blur"));
        } else {
          Object.defineProperty(document, "visibilityState", {
            configurable: true,
            value: "hidden",
          });
          document.dispatchEvent(new Event("visibilitychange"));
          Object.defineProperty(document, "visibilityState", {
            configurable: true,
            value: "visible",
          });
          document.dispatchEvent(new Event("visibilitychange"));
        }
        // Unowned late click without pointerup/pointerdown MUST be rejected:
        getDisarmBtn().dispatchEvent(
          new MouseEvent("click", { detail: 1, bubbles: true }),
        );
        await flushMicro();
        expect(commandCalls).toHaveLength(beforeDisarmLoss);

        // Fresh pointerdown -> pointerup -> click on instant Disarm succeeds on the very first click!
        getDisarmBtn().dispatchEvent(
          new PointerEvent("pointerdown", {
            button: 0,
            isPrimary: true,
            pointerId: 83,
            bubbles: true,
          }),
        );
        window.dispatchEvent(
          new PointerEvent("pointerup", {
            button: 0,
            isPrimary: true,
            pointerId: 83,
            bubbles: true,
          }),
        );
        getDisarmBtn().dispatchEvent(
          new MouseEvent("click", { detail: 1, bubbles: true }),
        );
        await flushMicro();
        expect(commandCalls).toHaveLength(beforeDisarmLoss + 1);
        expect(commandCalls.at(-1)).toEqual({
          sysid: 1,
          vehicle_id: "v4-127-0-0-1-p14561-s1",
          action: "disarm",
        });
      }

      // Unrelated pointer click during an unreleased instant Space press MUST NOT fire or consume the Space press!
      const beforeCrossSource = commandCalls.length;
      getDisarmBtn().focus();
      getDisarmBtn().dispatchEvent(
        new KeyboardEvent("keydown", {
          key: " ",
          bubbles: true,
          cancelable: true,
        }),
      );
      getDisarmBtn().dispatchEvent(
        new MouseEvent("click", { detail: 1, bubbles: true }),
      );
      await flushMicro();
      expect(commandCalls).toHaveLength(beforeCrossSource);
      getDisarmBtn().dispatchEvent(
        new KeyboardEvent("keyup", {
          key: " ",
          bubbles: true,
          cancelable: true,
        }),
      );
      await flushMicro();
      expect(commandCalls).toHaveLength(beforeCrossSource + 1);

      // 6. SKG-only live local-position observation age (no fast WS1 sample):
      //    grounded #32 at t=0 + attitude update at +2000 ms without advancing #32 -> instant at +2500 ms, hold at +2501 ms!
      telemetryStore.reset();
      telemetryStore.connect();
      ws1Rig.latest.serverOpen();
      viewportStore.selectEntity(vehA.id);
      for (const totalElapsedMs of [2_500, 2_501] as const) {
        clockMs += 10_000;
        const tLocal0 = clockMs;
        putPeer("127.0.0.1:14561", 1, {
          "dc.terms.title": "UXS-1",
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.kinematics.ned": [0, 0, -0.1],
          "uxs.kinematics.vx": 0,
          "uxs.kinematics.vy": 0,
          "uxs.kinematics.vz": 0,
          "uxs.attitude.quaternion": [1, 0, 0, 0],
        });
        clockMs = tLocal0 + 2_000;
        const pose2sIso = new Date(clockMs).toISOString();
        const existingVeh = skgStore.getVehicle(vehA.id)!;
        ws2Rig.latest.serverMessage(
          JSON.stringify({
            type: "put",
            bucket: "ENTITY_STATES",
            key: vehA.id,
            revision: rev++,
            payload: {
              id: vehA.id,
              updated_at: pose2sIso,
              triples: existingVeh.triples.map((tr) =>
                tr.predicate === "uxs.attitude.quaternion"
                  ? {
                      ...tr,
                      object: [0.99, 0.14, 0, 0],
                      timestamp: pose2sIso,
                    }
                  : tr.predicate.startsWith("uxs.authority.") ||
                      tr.predicate.startsWith("uxs.mode.") ||
                      tr.predicate.startsWith("uxs.link.") ||
                      tr.predicate.startsWith("uxs.health.") ||
                      tr.predicate === "uxs.domain.kind"
                    ? { ...tr, timestamp: pose2sIso }
                    : tr,
              ),
            },
          }),
        );
        clockMs = tLocal0 + totalElapsedMs;
        flushSync();
        const beforeSkgAge = commandCalls.length;
        getDisarmBtn().focus();
        getDisarmBtn().dispatchEvent(
          new KeyboardEvent("keydown", {
            key: "Enter",
            bubbles: true,
            cancelable: true,
          }),
        );
        getDisarmBtn().dispatchEvent(
          new KeyboardEvent("keyup", {
            key: "Enter",
            bubbles: true,
            cancelable: true,
          }),
        );
        await flushMicro();
        if (totalElapsedMs === 2_500) {
          expect(commandCalls).toHaveLength(beforeSkgAge + 1);
          expect(commandCalls.at(-1)).toEqual({
            sysid: 1,
            vehicle_id: "v4-127-0-0-1-p14561-s1",
            action: "disarm",
          });
        } else {
          expect(commandCalls).toHaveLength(beforeSkgAge);
        }
      }
    } finally {
      unmount(app);
      hostEl.remove();
      telemetryStore.disconnect();
      skgStore.disconnect();
      vi.restoreAllMocks();
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  it("guards teleop toggle across all 10 pointer blur/hidden/Escape/switch cases, cancels holds null-safely across live delete/poison/replacement/snapshot removal, and cancels instant Disarm across same-flush WS1 instant->hold->instant (#138)", async () => {
    vi.useFakeTimers();
    const baseMs = Date.parse("2026-12-26T04:00:00.000Z");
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
      initialBackoffMs: 25,
      maxBackoffMs: 50,
      now: () => clockMs,
    });
    const viewportStore = createViewportStore({ skgStore });
    viewportStore.setWorkspace("pilot");

    const commandCalls: Array<{
      sysid: number;
      vehicle_id?: string;
      action: string;
    }> = [];
    const teleopCalls: Array<{
      sysid: number;
      vehicle_id?: string;
      session?: string;
      seq?: number;
      engage?: boolean;
      stop?: boolean;
    }> = [];
    let cmdSeq = 0;
    const controlClient = {
      async submitCommand(req: {
        sysid: number;
        vehicle_id?: string;
        action: string;
      }) {
        commandCalls.push({ ...req });
        cmdSeq += 1;
        return {
          ok: true as const,
          result: {
            command_id: `boxbotix.local.robotics.uxs.command.s${req.sysid}t300nbootc${cmdSeq}`,
            sysid: req.sysid,
            ...(req.vehicle_id ? { vehicle_id: req.vehicle_id } : {}),
            cmd_id: req.action === "arm" || req.action === "disarm" ? 400 : 17,
            action: req.action,
            phase: "confirmed" as const,
            ack_result: 0,
            detail: "Accepted",
            issued_ms: clockMs,
          },
        };
      },
      async submitTeleop(req: {
        sysid: number;
        vehicle_id?: string;
        session?: string;
        seq?: number;
        engage?: boolean;
        stop?: boolean;
      }) {
        teleopCalls.push({ ...req });
        return {
          ok: true as const,
          result: {
            sysid: req.sysid,
            ...(req.vehicle_id ? { vehicle_id: req.vehicle_id } : {}),
            lease_active: !req.stop,
            expires_ms: clockMs + 60_000,
          },
        };
      },
    };

    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);
    const app = mount(WorkspaceShell, {
      target: hostEl,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        controlClient: controlClient as never,
        now: () => clockMs,
      },
    });

    const flushMicro = async () => {
      for (let i = 0; i < 6; i += 1) {
        await Promise.resolve();
      }
      flushSync();
    };

    let rev = 1;
    const keyA = "v4-127-0-0-1-p14561-s1";
    const keyB = "v4-127-0-0-1-p14562-s1";
    const putPeer = (
      endpoint: string,
      sysid: number,
      overrides: Partial<Record<string, unknown>>,
      opts: { observedOffsetMs?: number } = {},
    ) => {
      const obsIso = new Date(
        clockMs + (opts.observedOffsetMs ?? 0),
      ).toISOString();
      const stored = buildVehicleStoredPayload(sysid, overrides, {
        endpoint,
        observedAt: obsIso,
        updatedAt: obsIso,
      });
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: stored.id,
          revision: rev++,
          payload: stored,
        }),
      );
      return stored;
    };

    let ws1Seq = 0;
    const emitWs1Kinematics = (
      vkey: string,
      endpoint: string,
      sysid: number,
      ned: [number, number, number],
      vel: [number, number, number],
      msgId = 32,
    ) => {
      ws1Seq = (ws1Seq + 1) & 0xff;
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: `bbops.telemetry.${vkey}`,
          timestamp: clockMs,
          payload: {
            vehicle_key: vkey,
            endpoint,
            sysid,
            domain: "quadcopter",
            seq: ws1Seq,
            msg_id: msgId,
            quat_wxyz: [1, 0, 0, 0],
            has_attitude: true,
            body_rates: [0, 0, 0],
            ned_xyz: ned,
            has_local_pos: true,
            ned_vel: vel,
            lat_lon_alt: [37.7749, -122.4194, 20],
            has_global_pos: true,
            hdg_deg: 90,
            has_heading: true,
            timestamp: clockMs,
          },
        }),
      );
    };

    try {
      telemetryStore.connect();
      skgStore.connect();
      ws1Rig.latest.serverOpen();
      ws2Rig.latest.serverOpen();

      const putReadyPair = () => {
        const a = putPeer("127.0.0.1:14561", 1, {
          "dc.terms.title": "UXS-1",
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.kinematics.ned": [0, 0, -2],
        });
        const b = putPeer("127.0.0.1:14562", 1, {
          "dc.terms.title": "UXS-1",
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "direct-bench",
          "uxs.health.armed": true,
          "uxs.kinematics.ned": [0, 0, -2],
        });
        return { a, b };
      };

      const initialPair = putReadyPair();
      const vehAId = initialPair.a.id;
      const vehBId = initialPair.b.id;
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: rev++,
        }),
      );
      viewportStore.selectEntity(vehAId);
      flushSync();

      const getPanel = () =>
        hostEl.querySelector(
          '[data-testid="control-panel"]',
        ) as HTMLElement | null;
      const getEngageBtn = () =>
        hostEl.querySelector(
          '[data-testid="teleop-engage-btn"]',
        ) as HTMLButtonElement;
      const getArmBtn = () =>
        hostEl.querySelector(
          '[data-testid="cmd-arm"]',
        ) as HTMLButtonElement | null;
      const getDisarmBtn = () =>
        hostEl.querySelector(
          '[data-testid="cmd-disarm"]',
        ) as HTMLButtonElement | null;

      let ptrId = 300;
      const engageOrDisengageViaModality = async (
        modality: "Enter" | "Space" | "assistive-click" | "fresh-pointer",
      ) => {
        const btn = getEngageBtn();
        if (modality === "assistive-click") {
          btn.click();
        } else if (modality === "Enter") {
          btn.focus();
          btn.dispatchEvent(
            new KeyboardEvent("keydown", {
              key: "Enter",
              bubbles: true,
              cancelable: true,
            }),
          );
          btn.click();
          btn.dispatchEvent(
            new KeyboardEvent("keyup", {
              key: "Enter",
              bubbles: true,
              cancelable: true,
            }),
          );
        } else if (modality === "Space") {
          btn.focus();
          btn.dispatchEvent(
            new KeyboardEvent("keydown", {
              key: " ",
              bubbles: true,
              cancelable: true,
            }),
          );
          const upEv = new KeyboardEvent("keyup", {
            key: " ",
            bubbles: true,
            cancelable: true,
          });
          btn.dispatchEvent(upEv);
          if (!upEv.defaultPrevented) {
            btn.click();
          }
        } else {
          const pid = ++ptrId;
          btn.dispatchEvent(
            new PointerEvent("pointerdown", {
              button: 0,
              isPrimary: true,
              pointerId: pid,
              bubbles: true,
            }),
          );
          btn.dispatchEvent(
            new PointerEvent("pointerup", {
              button: 0,
              isPrimary: true,
              pointerId: pid,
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
        }
        await flushMicro();
        await vi.advanceTimersByTimeAsync(0);
        flushSync();
      };

      const ensureDisengagedClean = async () => {
        if (getPanel()?.getAttribute("data-engaged") === "true") {
          window.dispatchEvent(
            new KeyboardEvent("keydown", {
              key: "Escape",
              bubbles: true,
              cancelable: true,
            }),
          );
          await flushMicro();
        }
        expect(getPanel()?.getAttribute("data-engaged")).toBe("false");
      };

      // -----------------------------------------------------------------------
      // 1. Teleop toggle 10-case late-release regression guard ({Engage, Disengage} x
      //    {normal, escape, window-blur, hidden-visible, escape-blur}) across
      //    {unchanged-A, switched-A-to-B} followed by next genuine activation
      //    ({Enter, Space, assistive-click, fresh-pointer}).
      // -----------------------------------------------------------------------
      for (const startState of ["Engage", "Disengage"] as const) {
        for (const interruption of [
          "normal",
          "escape",
          "window-blur",
          "hidden-visible",
          "escape-blur",
        ] as const) {
          for (const targetMode of [
            "unchanged-A",
            "switched-A-to-B",
          ] as const) {
            for (const nextModality of [
              "Enter",
              "Space",
              "assistive-click",
              "fresh-pointer",
            ] as const) {
              clockMs += 20;
              putReadyPair();
              await ensureDisengagedClean();
              viewportStore.selectEntity(vehAId);
              flushSync();

              let activeSessionA: string | null = null;
              if (startState === "Disengage") {
                await engageOrDisengageViaModality("assistive-click");
                expect(getPanel()?.getAttribute("data-engaged")).toBe("true");
                const lastEngage = teleopCalls
                  .filter((c) => c.engage === true)
                  .at(-1);
                expect(lastEngage?.vehicle_id).toBe(keyA);
                activeSessionA = String(lastEngage?.session ?? "");
                expect(activeSessionA.length).toBeGreaterThan(0);
              }

              const baselineIdx = teleopCalls.length;
              const pid = ++ptrId;
              getEngageBtn().focus();
              getEngageBtn().dispatchEvent(
                new PointerEvent("pointerdown", {
                  button: 0,
                  isPrimary: true,
                  pointerId: pid,
                  bubbles: true,
                }),
              );

              if (interruption === "escape") {
                window.dispatchEvent(
                  new KeyboardEvent("keydown", {
                    key: "Escape",
                    bubbles: true,
                    cancelable: true,
                  }),
                );
              } else if (interruption === "window-blur") {
                window.dispatchEvent(new FocusEvent("blur"));
              } else if (interruption === "hidden-visible") {
                Object.defineProperty(document, "visibilityState", {
                  configurable: true,
                  value: "hidden",
                });
                document.dispatchEvent(new Event("visibilitychange"));
                Object.defineProperty(document, "visibilityState", {
                  configurable: true,
                  value: "visible",
                });
                document.dispatchEvent(new Event("visibilitychange"));
              } else if (interruption === "escape-blur") {
                window.dispatchEvent(
                  new KeyboardEvent("keydown", {
                    key: "Escape",
                    bubbles: true,
                    cancelable: true,
                  }),
                );
                window.dispatchEvent(new FocusEvent("blur"));
              }
              await flushMicro();

              if (targetMode === "switched-A-to-B") {
                viewportStore.selectEntity(vehBId);
                flushSync();
                await flushMicro();
              }

              getEngageBtn().dispatchEvent(
                new PointerEvent("pointerup", {
                  button: 0,
                  isPrimary: true,
                  pointerId: pid,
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
              await flushMicro();

              const gestureCalls = teleopCalls.slice(baselineIdx);
              const gestureEngages = gestureCalls.filter(
                (c) => c.engage === true,
              );
              const gestureStops = gestureCalls.filter((c) => c.stop === true);

              if (interruption === "normal" && targetMode === "unchanged-A") {
                if (startState === "Engage") {
                  expect(gestureEngages).toHaveLength(1);
                  expect(gestureEngages[0]?.vehicle_id).toBe(keyA);
                  expect(gestureStops).toHaveLength(0);
                  expect(getPanel()?.getAttribute("data-engaged")).toBe("true");
                } else {
                  expect(gestureEngages).toHaveLength(0);
                  expect(gestureStops).toHaveLength(1);
                  expect(gestureStops[0]?.vehicle_id).toBe(keyA);
                  expect(gestureStops[0]?.session).toBe(activeSessionA);
                  expect(getPanel()?.getAttribute("data-engaged")).toBe(
                    "false",
                  );
                }
              } else if (startState === "Engage") {
                // Cancelled or target-switched Engage emits ZERO engage and ZERO stop requests!
                expect(gestureEngages).toHaveLength(0);
                expect(gestureStops).toHaveLength(0);
                expect(getPanel()?.getAttribute("data-engaged")).toBe("false");
              } else {
                // Cancelled or target-switched Disengage stops sessionA on keyA and NEVER engages A or B!
                expect(gestureEngages).toHaveLength(0);
                expect(gestureStops.length).toBeGreaterThanOrEqual(1);
                for (const st of gestureStops) {
                  expect(st.vehicle_id).toBe(keyA);
                  expect(st.session).toBe(activeSessionA);
                }
                if (interruption !== "normal" || targetMode === "unchanged-A") {
                  expect(gestureStops).toHaveLength(1);
                }
                expect(getPanel()?.getAttribute("data-engaged")).toBe("false");
              }

              // Follow immediately with the next genuine activation (Enter, Space, assistive .click(), or fresh pointer click)
              // on the currently selected target (A or B) and assert exact request kind, session ID, and destination!
              const expectedTargetKey =
                targetMode === "unchanged-A" ? keyA : keyB;
              const wasEngagedBeforeNext =
                getPanel()?.getAttribute("data-engaged") === "true";
              const engagedSessionBeforeNext = wasEngagedBeforeNext
                ? String(
                    teleopCalls.filter((c) => c.engage === true).at(-1)
                      ?.session ?? "",
                  )
                : null;
              const beforeNextIdx = teleopCalls.length;

              await engageOrDisengageViaModality(nextModality);
              const nextCalls = teleopCalls.slice(beforeNextIdx);
              const nextEngages = nextCalls.filter((c) => c.engage === true);
              const nextStops = nextCalls.filter((c) => c.stop === true);

              if (wasEngagedBeforeNext) {
                expect(nextEngages).toHaveLength(0);
                expect(nextStops).toHaveLength(1);
                expect(nextStops[0]?.vehicle_id).toBe(expectedTargetKey);
                expect(nextStops[0]?.session).toBe(engagedSessionBeforeNext);
                expect(getPanel()?.getAttribute("data-engaged")).toBe("false");
              } else {
                expect(nextStops).toHaveLength(0);
                expect(nextEngages).toHaveLength(1);
                expect(nextEngages[0]?.vehicle_id).toBe(expectedTargetKey);
                expect(
                  String(nextEngages[0]?.session ?? "").length,
                ).toBeGreaterThan(0);
                expect(getPanel()?.getAttribute("data-engaged")).toBe("true");
                const openedSession = String(nextEngages[0]?.session ?? "");
                const beforeCloseIdx = teleopCalls.length;
                await engageOrDisengageViaModality(nextModality);
                const closeCalls = teleopCalls.slice(beforeCloseIdx);
                expect(
                  closeCalls.filter((c) => c.engage === true),
                ).toHaveLength(0);
                const closeStops = closeCalls.filter((c) => c.stop === true);
                expect(closeStops).toHaveLength(1);
                expect(closeStops[0]?.vehicle_id).toBe(expectedTargetKey);
                expect(closeStops[0]?.session).toBe(openedSession);
                expect(getPanel()?.getAttribute("data-engaged")).toBe("false");
              }
            }
          }
        }
      }

      // -----------------------------------------------------------------------
      // 2. Null-safe active hold cancellation across live delete, live poisoned,
      //    live non-commandable (generic + external-contact) replacement, and
      //    reconnect synced snapshot omission (both with unmount and with
      //    immediate same-flush put recovery before flushSync), plus peer isolation!
      // -----------------------------------------------------------------------
      const putActionState = (action: "arm" | "disarm") => {
        clockMs += 50;
        const armed = action === "disarm";
        putPeer("127.0.0.1:14561", 1, {
          "dc.terms.title": "UXS-1",
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": armed ? "teleop-velocity" : "disarmed",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": armed,
          "uxs.kinematics.ned": [0, 0, -25],
          "uxs.kinematics.vx": 2,
          "uxs.kinematics.vy": 0,
          "uxs.kinematics.vz": 0,
        });
        putPeer("127.0.0.1:14562", 1, {
          "dc.terms.title": "UXS-1",
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": armed ? "teleop-velocity" : "disarmed",
          "uxs.link.tier": "direct-bench",
          "uxs.health.armed": armed,
          "uxs.kinematics.ned": [0, 0, -25],
        });
        if (armed) {
          emitWs1Kinematics(keyA, "127.0.0.1:14561", 1, [0, 0, -25], [2, 0, 0]);
        }
        viewportStore.selectEntity(vehAId);
        flushSync();
      };

      const startHoldOn = (
        action: "arm" | "disarm",
        modality: "Enter" | "Space" | "pointer",
      ): number => {
        const btn = action === "arm" ? getArmBtn()! : getDisarmBtn()!;
        expect(btn).not.toBeNull();
        expect(btn.getAttribute("data-hold-mode")).toBe("hold");
        const pid = ++ptrId;
        if (modality === "pointer") {
          btn.dispatchEvent(
            new PointerEvent("pointerdown", {
              button: 0,
              isPrimary: true,
              pointerId: pid,
              bubbles: true,
            }),
          );
        } else {
          btn.focus();
          btn.dispatchEvent(
            new KeyboardEvent("keydown", {
              key: modality === "Space" ? " " : "Enter",
              bubbles: true,
              cancelable: true,
            }),
          );
        }
        flushSync();
        expect(btn.getAttribute("data-holding")).toBe("true");
        return pid;
      };

      const releaseHoldOn = (
        action: "arm" | "disarm",
        modality: "Enter" | "Space" | "pointer",
        pid: number,
      ) => {
        const btn = action === "arm" ? getArmBtn() : getDisarmBtn();
        if (modality === "pointer") {
          window.dispatchEvent(
            new PointerEvent("pointerup", {
              button: 0,
              isPrimary: true,
              pointerId: pid,
              bubbles: true,
            }),
          );
          btn?.dispatchEvent(
            new MouseEvent("click", { detail: 1, bubbles: true }),
          );
        } else {
          (btn ?? window).dispatchEvent(
            new KeyboardEvent("keyup", {
              key: modality === "Space" ? " " : "Enter",
              bubbles: true,
              cancelable: true,
            }),
          );
        }
      };

      // Colliding peer isolation: deleting or poisoning unselected vehB mid-hold does NOT cancel vehA's hold!
      for (const peerFault of ["delete", "poisoned"] as const) {
        putActionState("arm");
        const beforePeerFault = commandCalls.length;
        const pid = startHoldOn("arm", "Enter");
        await vi.advanceTimersByTimeAsync(200);
        clockMs += 200;
        expect(() => {
          ws2Rig.latest.serverMessage(
            JSON.stringify(
              peerFault === "delete"
                ? {
                    type: "delete",
                    bucket: "ENTITY_STATES",
                    key: vehBId,
                    revision: rev++,
                  }
                : {
                    type: "poisoned",
                    bucket: "ENTITY_STATES",
                    key: vehBId,
                    revision: rev++,
                    error: "corrupt peer payload",
                  },
            ),
          );
        }).not.toThrow();
        flushSync();
        expect(getArmBtn()?.getAttribute("data-holding")).toBe("true");
        await vi.advanceTimersByTimeAsync(401);
        clockMs += 401;
        releaseHoldOn("arm", "Enter", pid);
        await flushMicro();
        expect(commandCalls).toHaveLength(beforePeerFault + 1);
        expect(commandCalls.at(-1)).toEqual({
          sysid: 1,
          vehicle_id: keyA,
          action: "arm",
        });
      }

      for (const action of ["arm", "disarm"] as const) {
        for (const modality of ["Enter", "Space", "pointer"] as const) {
          for (const removalKind of [
            "delete",
            "poisoned",
            "generic-replacement",
            "external-contact-replacement",
            "synced-snapshot-omission",
            "reconnect-synced-omission",
          ] as const) {
            for (const immediateSameFlushRecovery of [false, true] as const) {
              putActionState(action);
              const beforeRemovalCalls = commandCalls.length;
              const pid = startHoldOn(action, modality);
              await vi.advanceTimersByTimeAsync(200);
              clockMs += 200;

              if (removalKind === "reconnect-synced-omission") {
                ws2Rig.latest.serverDrop(1006, "reconnecting");
                await vi.advanceTimersByTimeAsync(40);
                clockMs += 40;
              }

              expect(() => {
                if (removalKind === "delete") {
                  ws2Rig.latest.serverMessage(
                    JSON.stringify({
                      type: "delete",
                      bucket: "ENTITY_STATES",
                      key: vehAId,
                      revision: rev++,
                    }),
                  );
                } else if (removalKind === "poisoned") {
                  ws2Rig.latest.serverMessage(
                    JSON.stringify({
                      type: "poisoned",
                      bucket: "ENTITY_STATES",
                      key: vehAId,
                      revision: rev++,
                      error: "corrupt target payload",
                    }),
                  );
                } else if (removalKind === "generic-replacement") {
                  const obsIso = new Date(clockMs).toISOString();
                  ws2Rig.latest.serverMessage(
                    JSON.stringify({
                      type: "put",
                      bucket: "ENTITY_STATES",
                      key: vehAId,
                      revision: rev++,
                      payload: {
                        id: vehAId,
                        updated_at: obsIso,
                        triples: [
                          {
                            subject: vehAId,
                            predicate: "dc.terms.title",
                            object: "Non-vehicle replacement",
                            source: "test",
                            timestamp: obsIso,
                            confidence: 1,
                          },
                        ],
                      },
                    }),
                  );
                } else if (removalKind === "external-contact-replacement") {
                  const obsIso = new Date(clockMs).toISOString();
                  ws2Rig.latest.serverMessage(
                    JSON.stringify({
                      type: "put",
                      bucket: "ENTITY_STATES",
                      key: vehAId,
                      revision: rev++,
                      payload: {
                        id: vehAId,
                        updated_at: obsIso,
                        triples: [
                          {
                            subject: vehAId,
                            predicate: "dc.terms.title",
                            object: "AIS Vessel",
                            source: "ais",
                            timestamp: obsIso,
                            confidence: 1,
                          },
                          {
                            subject: vehAId,
                            predicate: "cop.contact.source",
                            object: "ais",
                            source: "ais",
                            timestamp: obsIso,
                            confidence: 1,
                          },
                        ],
                      },
                    }),
                  );
                } else if (removalKind === "synced-snapshot-omission") {
                  ws2Rig.latest.serverMessage(
                    JSON.stringify({
                      type: "synced",
                      bucket: "ENTITY_STATES",
                      revision: rev++,
                    }),
                  );
                } else {
                  ws2Rig.latest.serverOpen();
                  const obsIso = new Date(clockMs).toISOString();
                  const onlyB = buildVehicleStoredPayload(
                    1,
                    {
                      "dc.terms.title": "UXS-1",
                      "uxs.domain.kind": "quadcopter",
                      "uxs.authority.state": "companion-teleop",
                      "uxs.mode.companion":
                        action === "disarm" ? "teleop-velocity" : "disarmed",
                      "uxs.link.tier": "direct-bench",
                      "uxs.health.armed": action === "disarm",
                    },
                    {
                      endpoint: "127.0.0.1:14562",
                      observedAt: obsIso,
                      updatedAt: obsIso,
                    },
                  );
                  ws2Rig.latest.serverMessage(
                    JSON.stringify({
                      type: "put",
                      bucket: "ENTITY_STATES",
                      key: onlyB.id,
                      revision: rev++,
                      payload: onlyB,
                    }),
                  );
                  ws2Rig.latest.serverMessage(
                    JSON.stringify({
                      type: "synced",
                      bucket: "ENTITY_STATES",
                      revision: rev++,
                    }),
                  );
                }

                if (immediateSameFlushRecovery) {
                  // Recover vehA synchronously in the SAME flush before flushSync() runs!
                  const armed = action === "disarm";
                  putPeer("127.0.0.1:14561", 1, {
                    "dc.terms.title": "UXS-1",
                    "uxs.domain.kind": "quadcopter",
                    "uxs.authority.state": "companion-teleop",
                    "uxs.mode.companion": armed
                      ? "teleop-velocity"
                      : "disarmed",
                    "uxs.link.tier": "sitl-local",
                    "uxs.health.armed": armed,
                    "uxs.kinematics.ned": [0, 0, -25],
                    "uxs.kinematics.vx": 2,
                    "uxs.kinematics.vy": 0,
                    "uxs.kinematics.vz": 0,
                  });
                }
              }).not.toThrow();

              expect(skgStore.synced).toBe(true);
              flushSync();

              if (immediateSameFlushRecovery) {
                const btnAfter =
                  action === "arm" ? getArmBtn() : getDisarmBtn();
                expect(btnAfter).not.toBeNull();
                expect(btnAfter?.getAttribute("data-holding")).toBe("false");
              }

              await vi.advanceTimersByTimeAsync(500);
              clockMs += 500;
              releaseHoldOn(action, modality, pid);
              await flushMicro();
              expect(commandCalls).toHaveLength(beforeRemovalCalls);

              // Recover (if not already recovered) and verify a fresh 600 ms press dispatches strictly 1 command to keyA!
              putActionState(action);
              const freshPid = startHoldOn(action, modality);
              await vi.advanceTimersByTimeAsync(601);
              clockMs += 601;
              releaseHoldOn(action, modality, freshPid);
              await flushMicro();
              expect(commandCalls).toHaveLength(beforeRemovalCalls + 1);
              expect(commandCalls.at(-1)).toEqual({
                sysid: 1,
                vehicle_id: keyA,
                action,
              });
            }
          }
        }
      }

      // -----------------------------------------------------------------------
      // 3. Synchronous WS1 instant -> hold -> instant inside a single flush
      //    cancels any bound instant Disarm press (pointer and Space, both with
      //    and without flush before release, and on pose-age >2500ms #31 -> #32),
      //    while preserving guarded-start (initialMode === "hold") release ownership!
      // -----------------------------------------------------------------------
      for (const modality of ["pointer", "Space"] as const) {
        for (const flushBeforeRelease of [true, false] as const) {
          clockMs += 100;
          putPeer("127.0.0.1:14561", 1, {
            "dc.terms.title": "UXS-1",
            "uxs.domain.kind": "quadcopter",
            "uxs.authority.state": "companion-teleop",
            "uxs.mode.companion": "teleop-velocity",
            "uxs.link.tier": "sitl-local",
            "uxs.health.armed": true,
            "uxs.kinematics.ned": [0, 0, -0.45],
            "uxs.kinematics.vx": 0,
            "uxs.kinematics.vy": 0,
            "uxs.kinematics.vz": 0,
          });
          emitWs1Kinematics(
            keyA,
            "127.0.0.1:14561",
            1,
            [0, 0, -0.45],
            [0, 0, 0],
          );
          viewportStore.selectEntity(vehAId);
          flushSync();
          expect(getDisarmBtn()?.getAttribute("data-hold-mode")).toBe(
            "instant",
          );

          const beforeFlipCalls = commandCalls.length;
          const pid = ++ptrId;
          if (modality === "pointer") {
            getDisarmBtn()!.dispatchEvent(
              new PointerEvent("pointerdown", {
                button: 0,
                isPrimary: true,
                pointerId: pid,
                bubbles: true,
              }),
            );
          } else {
            getDisarmBtn()!.focus();
            getDisarmBtn()!.dispatchEvent(
              new KeyboardEvent("keydown", {
                key: " ",
                bubbles: true,
                cancelable: true,
              }),
            );
          }

          // Deliver TWO accepted WS1 #32 samples (0.51 m "hold", then 0.48 m "instant", 50 ms apart)
          // BEFORE any Svelte flush!
          clockMs += 20;
          emitWs1Kinematics(
            keyA,
            "127.0.0.1:14561",
            1,
            [0, 0, -0.51],
            [0, 0, 0],
          );
          clockMs += 50;
          emitWs1Kinematics(
            keyA,
            "127.0.0.1:14561",
            1,
            [0, 0, -0.48],
            [0, 0, 0],
          );

          if (flushBeforeRelease) {
            flushSync();
            expect(getDisarmBtn()?.getAttribute("data-hold-mode")).toBe(
              "instant",
            );
          }

          releaseHoldOn("disarm", modality, pid);
          await flushMicro();
          expect(commandCalls).toHaveLength(beforeFlipCalls);
          expect(getDisarmBtn()?.getAttribute("data-hold-mode")).toBe(
            "instant",
          );

          // A fresh press at 0.48 m submits strictly 1 Disarm to keyA!
          const freshPid = ++ptrId;
          if (modality === "pointer") {
            getDisarmBtn()!.dispatchEvent(
              new PointerEvent("pointerdown", {
                button: 0,
                isPrimary: true,
                pointerId: freshPid,
                bubbles: true,
              }),
            );
          } else {
            getDisarmBtn()!.focus();
            getDisarmBtn()!.dispatchEvent(
              new KeyboardEvent("keydown", {
                key: " ",
                bubbles: true,
                cancelable: true,
              }),
            );
          }
          releaseHoldOn("disarm", modality, freshPid);
          await flushMicro();
          expect(commandCalls).toHaveLength(beforeFlipCalls + 1);
          expect(commandCalls.at(-1)).toEqual({
            sysid: 1,
            vehicle_id: keyA,
            action: "disarm",
          });
        }
      }

      // Sibling same-flush WS1 pose-age flip: #32 at t0 (0.45 m), instant press at t0 + 990 ms (<= 1000 ms WS1 threshold),
      // then #31 at t0 + 1010 ms ("hold" via >1000ms WS1 localPosAge) + fresh #32 at t0 + 1020 ms ("instant")
      // before one flush -> cancels old instant press (0 calls on release)!
      clockMs += 100;
      putPeer("127.0.0.1:14561", 1, {
        "dc.terms.title": "UXS-1",
        "uxs.domain.kind": "quadcopter",
        "uxs.authority.state": "companion-teleop",
        "uxs.mode.companion": "teleop-velocity",
        "uxs.link.tier": "sitl-local",
        "uxs.health.armed": true,
        "uxs.kinematics.ned": [0, 0, -0.45],
        "uxs.kinematics.vx": 0,
        "uxs.kinematics.vy": 0,
        "uxs.kinematics.vz": 0,
      });
      emitWs1Kinematics(
        keyA,
        "127.0.0.1:14561",
        1,
        [0, 0, -0.45],
        [0, 0, 0],
        32,
      );
      clockMs += 990;
      emitWs1Kinematics(
        keyA,
        "127.0.0.1:14561",
        1,
        [0, 0, -0.45],
        [0, 0, 0],
        31,
      );
      flushSync();
      expect(getDisarmBtn()?.getAttribute("data-hold-mode")).toBe("instant");
      const beforeAgeBounce = commandCalls.length;
      const agePid = ++ptrId;
      getDisarmBtn()!.dispatchEvent(
        new PointerEvent("pointerdown", {
          button: 0,
          isPrimary: true,
          pointerId: agePid,
          bubbles: true,
        }),
      );
      clockMs += 20; // t0 + 1010 ms (> 1000 ms WS1 localPosAge -> "hold")
      emitWs1Kinematics(
        keyA,
        "127.0.0.1:14561",
        1,
        [0, 0, -0.45],
        [0, 0, 0],
        31,
      );
      clockMs += 10; // t0 + 1020 ms (fresh #32 at 0.45 m -> "instant")
      emitWs1Kinematics(
        keyA,
        "127.0.0.1:14561",
        1,
        [0, 0, -0.45],
        [0, 0, 0],
        32,
      );
      flushSync();
      releaseHoldOn("disarm", "pointer", agePid);
      await flushMicro();
      expect(commandCalls).toHaveLength(beforeAgeBounce);

      // Guarded-start preservation: press started at 0.60 m ("hold") owns its release across
      // single-flush 0.60 m -> 0.45 m -> 0.55 m -> 0.45 m oscillation (early release -> 0 calls; >=600 ms + 750 ms release -> 1 call)!
      for (const modality of ["pointer", "Space", "Enter"] as const) {
        clockMs += 100;
        putPeer("127.0.0.1:14561", 1, {
          "dc.terms.title": "UXS-1",
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.kinematics.ned": [0, 0, -0.6],
        });
        emitWs1Kinematics(keyA, "127.0.0.1:14561", 1, [0, 0, -0.6], [0, 0, 0]);
        flushSync();
        const beforeEarlyGuarded = commandCalls.length;
        const earlyPid = startHoldOn("disarm", modality);
        clockMs += 20;
        emitWs1Kinematics(keyA, "127.0.0.1:14561", 1, [0, 0, -0.45], [0, 0, 0]);
        clockMs += 20;
        emitWs1Kinematics(keyA, "127.0.0.1:14561", 1, [0, 0, -0.55], [0, 0, 0]);
        clockMs += 20;
        emitWs1Kinematics(keyA, "127.0.0.1:14561", 1, [0, 0, -0.45], [0, 0, 0]);
        flushSync();
        await vi.advanceTimersByTimeAsync(300);
        clockMs += 300;
        releaseHoldOn("disarm", modality, earlyPid);
        await vi.advanceTimersByTimeAsync(400);
        await flushMicro();
        expect(commandCalls).toHaveLength(beforeEarlyGuarded);

        // Full >=600 ms hold across the same single-flush oscillation dispatches strictly 1 Disarm at 600 ms!
        clockMs += 50;
        emitWs1Kinematics(keyA, "127.0.0.1:14561", 1, [0, 0, -0.6], [0, 0, 0]);
        flushSync();
        const fullPid = startHoldOn("disarm", modality);
        clockMs += 20;
        emitWs1Kinematics(keyA, "127.0.0.1:14561", 1, [0, 0, -0.45], [0, 0, 0]);
        clockMs += 20;
        emitWs1Kinematics(keyA, "127.0.0.1:14561", 1, [0, 0, -0.55], [0, 0, 0]);
        clockMs += 20;
        emitWs1Kinematics(keyA, "127.0.0.1:14561", 1, [0, 0, -0.45], [0, 0, 0]);
        flushSync();
        await vi.advanceTimersByTimeAsync(601);
        clockMs += 601;
        await flushMicro();
        expect(commandCalls).toHaveLength(beforeEarlyGuarded + 1);
        expect(commandCalls.at(-1)).toEqual({
          sysid: 1,
          vehicle_id: keyA,
          action: "disarm",
        });
        await vi.advanceTimersByTimeAsync(150);
        clockMs += 150;
        releaseHoldOn("disarm", modality, fullPid);
        await flushMicro();
        expect(commandCalls).toHaveLength(beforeEarlyGuarded + 1);
      }
    } finally {
      unmount(app);
      hostEl.remove();
      telemetryStore.disconnect();
      skgStore.disconnect();
      vi.restoreAllMocks();
      vi.useRealTimers();
    }
  }, 30_000);

  // spec: cop-ui / Compact desktop viewport layout, persistent safety header, and non-modal Fleet panel controls
  // spec: cop-ui / Terrain-clamped geodesy, chase and cockpit camera choreography, and shareable URL view-state handoff
  // spec: cop-ui / Primary attitude HUD, 4-state ControlAuthority banner, and external contact UI isolation
  it("bounds collapsed-Inspector Show fleet URLs to fresh-load Inspector-open width without overriding explicit camera hashes and keeps PilotWorkspace toolbar mounted across standby, ownship, poisoned, and contact", () => {
    const originLla: [number, number, number] = [37.7749, -122.4194, 15];
    const westNed: [number, number, number] = [0, 0, -15];
    const eastNed: [number, number, number] = [0, 25_000, 0];
    const nowMs = Date.now();
    const isoNow = new Date(nowMs).toISOString();

    // Test both #cam= (anchored LLA) and #ned= (local-only without global LLA) Show fleet URL reload from collapsed Inspector (1002 px) into fresh-load open Inspector (698 px).
    for (const anchored of [true, false] as const) {
      const ws1 = new MockWebSocketRig();
      const ws2 = new MockWebSocketRig();
      const telemetryStore = createTelemetryStore({
        url: "ws://127.0.0.1:8081/ws",
        createSocket: ws1.createSocket,
      });
      const skgStore = createSkgStore({
        url: "ws://127.0.0.1:8082/ws",
        createSocket: ws2.createSocket,
      });
      const viewportStore = createViewportStore({ skgStore });
      telemetryStore.connect();
      skgStore.connect();
      ws1.latest.serverOpen();
      ws2.latest.serverOpen();

      const westLla = anchored ? localNedToLla(westNed, originLla)! : null;
      const eastLla = anchored ? localNedToLla(eastNed, originLla)! : null;
      const vehWest = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "geo.location.latitude": westLla ? westLla[0] : 0,
          "geo.location.longitude": westLla ? westLla[1] : 0,
          "geo.location.altitude": westLla ? westLla[2] : 0,
          "uxs.kinematics.ned": westNed,
        },
        { observedAt: isoNow, updatedAt: isoNow },
      );
      const vehEast = !anchored
        ? buildVehicleStoredPayload(
            2,
            {
              "uxs.domain.kind": "rover",
              "geo.location.latitude": 0,
              "geo.location.longitude": 0,
              "geo.location.altitude": 0,
              "uxs.kinematics.ned": eastNed,
            },
            { observedAt: isoNow, updatedAt: isoNow },
          )
        : null;
      const poisonedId = "boxbotix.local.robotics.uxs.vehicle.3";
      const contactId = "boxbotix.local.tak.cop.vessel.delta";

      const prevW = window.innerWidth;
      const prevH = window.innerHeight;
      Object.defineProperty(window, "innerWidth", {
        value: 1024,
        configurable: true,
      });
      Object.defineProperty(window, "innerHeight", {
        value: 768,
        configurable: true,
      });

      let mockCanvasWidth = 1002;
      const clientWidthSpy = vi
        .spyOn(HTMLElement.prototype, "clientWidth", "get")
        .mockImplementation(function (this: HTMLElement) {
          if (this.getAttribute("data-testid") === "tactical-viewport") {
            return mockCanvasWidth;
          }
          return 0;
        });
      const clientHeightSpy = vi
        .spyOn(HTMLElement.prototype, "clientHeight", "get")
        .mockImplementation(function (this: HTMLElement) {
          if (this.getAttribute("data-testid") === "tactical-viewport") {
            return 650;
          }
          return 0;
        });

      let latestHash = "";
      const hostEl = document.createElement("div");
      document.body.appendChild(hostEl);
      const app = mount(WorkspaceShell, {
        target: hostEl,
        props: {
          telemetryStore,
          skgStore,
          viewportStore,
          now: () => nowMs,
          onSyncHash: (h) => {
            latestHash = h;
          },
        },
      });
      flushSync();

      ws2.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: vehWest.id,
          revision: 1,
          payload: vehWest,
        }),
      );
      if (vehEast) {
        ws2.latest.serverMessage(
          JSON.stringify({
            type: "put",
            bucket: "ENTITY_STATES",
            key: vehEast.id,
            revision: 2,
            payload: vehEast,
          }),
        );
      }
      ws2.latest.serverMessage(
        JSON.stringify({
          type: "poisoned",
          bucket: "ENTITY_STATES",
          key: poisonedId,
          revision: 3,
          error: "corrupt frame",
        }),
      );
      ws2.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: contactId,
          revision: 4,
          payload: {
            id: contactId,
            triples: [
              {
                subject: contactId,
                predicate: "dc.terms.title",
                object: "Delta Vessel",
                source: "ais",
                timestamp: isoNow,
                confidence: 1,
              },
              {
                subject: contactId,
                predicate: "cop.contact.source",
                object: "ais",
                source: "ais",
                timestamp: isoNow,
                confidence: 1,
              },
              ...(eastLla
                ? [
                    {
                      subject: contactId,
                      predicate: "geo.location.latitude",
                      object: eastLla[0],
                      source: "ais",
                      timestamp: isoNow,
                      confidence: 1,
                    },
                    {
                      subject: contactId,
                      predicate: "geo.location.longitude",
                      object: eastLla[1],
                      source: "ais",
                      timestamp: isoNow,
                      confidence: 1,
                    },
                  ]
                : []),
            ],
          },
        }),
      );
      ws2.latest.serverMessage(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 4,
        }),
      );
      flushSync();

      // Collapse Inspector (canvas expands to 1002 px) while Roster stays closed, then click Show fleet!
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="cop-inspector-toggle"]',
        )!
        .click();
      flushSync();
      expect(
        hostEl
          .querySelector('[data-testid="cop-workspace"]')
          ?.getAttribute("data-inspector-open"),
      ).toBe("false");

      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="show-fleet-btn"]')!
        .click();
      flushSync();
      expect(latestHash).toContain(anchored ? "cam=" : "ned=");

      // Fresh same-window reload restores Inspector open (698 px canvas) WITHOUT overriding explicit camera hash!
      const restoredViewport = createViewportStore({
        skgStore,
        initialHash: latestHash,
      });
      expect(restoredViewport.hasExplicitCamera).toBe(true);
      const pose = restoredViewport.cameraPose!;
      expect(pose).not.toBeNull();
      const restoredCenterNed: [number, number] =
        anchored && pose.latDeg !== null && pose.lonDeg !== null
          ? (() => {
              const n = llaToLocalNed(
                [pose.latDeg, pose.lonDeg, originLla[2]],
                originLla,
              )!;
              return [n[0], n[1]];
            })()
          : [pose.northM, pose.eastM];

      const reloadAdapter = new NedGridAdapter({
        widthPx: 698,
        heightPx: 650,
        originLla: anchored ? originLla : null,
        centerNed: restoredCenterNed,
        zoomPxPerM: pose.zoomPxPerM,
      });
      for (const pt of [
        { ned: westNed, clampToGround: false },
        { ned: eastNed, clampToGround: true },
      ]) {
        const px = reloadAdapter.project(pt);
        expect(px.visible).toBe(true);
        expect(px.x).toBeGreaterThanOrEqual(48);
        expect(px.x).toBeLessThanOrEqual(698 - 48);
      }

      // Switch to Vehicle workspace and verify pilot-toolbar stays mounted across standby, ownship (map & split), poisoned, and contact with contact isolation!
      viewportStore.setWorkspace("pilot");
      for (const selId of [null, vehWest.id, poisonedId, contactId]) {
        viewportStore.selectEntity(selId);
        for (const layout of ["map", "split"] as const) {
          viewportStore.setPilotLayout(layout);
          flushSync();
          expect(
            hostEl.querySelector('[data-testid="pilot-toolbar"]'),
          ).not.toBeNull();
          if (selId === contactId) {
            expect(
              hostEl.querySelector('[data-testid="pilot-contact-isolation"]'),
            ).not.toBeNull();
            expect(
              hostEl.querySelector('[data-testid="pilot-video-controls"]'),
            ).toBeNull();
            expect(
              hostEl.querySelector('[data-testid="pilot-layout-toggle"]'),
            ).toBeNull();
            expect(
              hostEl.querySelector('[data-testid="authority-badge"]'),
            ).toBeNull();
            expect(
              hostEl.querySelector('[data-testid="armed-badge"]'),
            ).toBeNull();
          }
        }
      }

      clientWidthSpy.mockRestore();
      clientHeightSpy.mockRestore();

      unmount(app);
      hostEl.remove();
      telemetryStore.disconnect();
      skgStore.disconnect();
      Object.defineProperty(window, "innerWidth", {
        value: prevW,
        configurable: true,
      });
      Object.defineProperty(window, "innerHeight", {
        value: prevH,
        configurable: true,
      });
    }
  });

  // spec: cop-ui / Task-modal 4-workspace shell, invariant safety topbar, and Fleet Filmstrip
  it("renders whole telemetry and fleet-data stream stateLabel strings with zero .stream-sub-detail split across all-stale, partial, and reconnecting telemetry paired with synced, reconnecting, and offline fleet data", () => {
    vi.useFakeTimers();
    try {
      let nowMs = 1_766_000_000_000;
      vi.setSystemTime(nowMs);
      const ws1Rig = new MockWebSocketRig();
      const ws2Rig = new MockWebSocketRig();
      const telemetryStore = createTelemetryStore({
        now: () => nowMs,
        createSocket: ws1Rig.createSocket,
      });
      const skgStore = createSkgStore({
        now: () => nowMs,
        createSocket: ws2Rig.createSocket,
      });
      const viewportStore = createViewportStore({ skgStore });
      telemetryStore.connect();
      skgStore.connect();
      ws1Rig.latest.serverOpen();
      ws2Rig.latest.serverOpen();

      const hostEl = document.createElement("div");
      document.body.appendChild(hostEl);
      const app = mount(WorkspaceShell, {
        target: hostEl,
        props: {
          telemetryStore,
          skgStore,
          viewportStore,
          now: () => nowMs,
        },
      });

      const staleIso = new Date(nowMs - 754_000).toISOString(); // 12m 34s old
      const freshIso = new Date(nowMs).toISOString();
      for (let sysid = 6; sysid <= 12; sysid += 1) {
        const veh = buildVehicleStoredPayload(
          sysid,
          { "uxs.domain.kind": "quadcopter" },
          { observedAt: staleIso, updatedAt: staleIso },
        );
        ws2Rig.latest.serverMessage(
          JSON.stringify({
            type: "put",
            bucket: "ENTITY_STATES",
            key: veh.id,
            revision: sysid,
            payload: veh,
          }),
        );
      }
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 12,
        }),
      );
      for (let sysid = 1; sysid <= 5; sysid += 1) {
        const veh = buildVehicleStoredPayload(
          sysid,
          { "uxs.domain.kind": "quadcopter" },
          { observedAt: freshIso, updatedAt: freshIso },
        );
        ws2Rig.latest.serverMessage(
          JSON.stringify({
            type: "put",
            bucket: "ENTITY_STATES",
            key: veh.id,
            revision: 12 + sysid,
            payload: veh,
          }),
        );
        ws1Rig.latest.serverMessage(
          JSON.stringify({
            type: "data",
            subject: `bbops.telemetry.${sysid}`,
            timestamp: nowMs,
            payload: {
              sysid,
              domain: "quadcopter",
              seq: 1,
              msg_id: 31,
              quat_wxyz: [1, 0, 0, 0],
              body_rates: [0, 0, 0],
              ned_xyz: [0, 0, -10],
              ned_vel: [0, 0, 0],
              lat_lon_alt: [37.7749, -122.4194, 25],
              has_global_pos: true,
              hdg_deg: 0,
              timestamp: nowMs,
            },
          }),
        );
      }
      flushSync();

      const telPill = () =>
        hostEl.querySelector<HTMLElement>(
          '[data-testid="stream-pill-telemetry"]',
        )!;
      const fleetPill = () =>
        hostEl.querySelector<HTMLElement>('[data-testid="stream-pill-fleet"]')!;

      const assertWholePills = (expectedTel: string, expectedFleet: string) => {
        expect(hostEl.querySelector(".stream-sub-detail")).toBeNull();
        expect(telPill().textContent?.replace(/\s+/g, " ").trim()).toBe(
          expectedTel,
        );
        expect(fleetPill().textContent?.replace(/\s+/g, " ").trim()).toBe(
          expectedFleet,
        );
        expect(telPill().getAttribute("title")).toContain(expectedTel);
        expect(fleetPill().getAttribute("title")).toContain(expectedFleet);
      };

      // 1. Partial telemetry (5/12 live) against synced, reconnecting, and offline Fleet data.
      assertWholePills(
        "Telemetry: Partial (5/12 live)",
        "Fleet data: Live · synced (12)",
      );
      ws2Rig.latest.serverDrop(1006);
      flushSync();
      assertWholePills(
        "Telemetry: Partial (5/12 live)",
        "Fleet data: Reconnecting · last known",
      );
      skgStore.disconnect();
      flushSync();
      assertWholePills(
        "Telemetry: Partial (5/12 live)",
        "Fleet data: Offline · last known",
      );

      // 2. All-stale telemetry (0/12 live, 12m 34s old) against synced, reconnecting, and offline Fleet data.
      ws1Rig.latest.serverDrop(1006);
      telemetryStore.connect();
      ws1Rig.latest.serverOpen();
      skgStore.connect();
      ws2Rig.latest.serverOpen();
      for (let sysid = 1; sysid <= 12; sysid += 1) {
        const veh = buildVehicleStoredPayload(
          sysid,
          { "uxs.domain.kind": "quadcopter" },
          { observedAt: staleIso, updatedAt: staleIso },
        );
        ws2Rig.latest.serverMessage(
          JSON.stringify({
            type: "put",
            bucket: "ENTITY_STATES",
            key: veh.id,
            revision: 20 + sysid,
            payload: veh,
          }),
        );
      }
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 32,
        }),
      );
      flushSync();

      assertWholePills(
        "Telemetry: Vehicle data 12m 34s old (0/12 live)",
        "Fleet data: Live · synced (12)",
      );
      ws2Rig.latest.serverDrop(1006);
      flushSync();
      assertWholePills(
        "Telemetry: Vehicle data 12m 34s old (0/12 live)",
        "Fleet data: Reconnecting · last known",
      );
      skgStore.disconnect();
      flushSync();
      assertWholePills(
        "Telemetry: Vehicle data 12m 34s old (0/12 live)",
        "Fleet data: Offline · last known",
      );

      // 3. Reconnecting telemetry against synced, reconnecting, and offline Fleet data.
      ws1Rig.latest.serverDrop(1006);
      skgStore.connect();
      ws2Rig.latest.serverOpen();
      for (let sysid = 1; sysid <= 12; sysid += 1) {
        const veh = buildVehicleStoredPayload(
          sysid,
          { "uxs.domain.kind": "quadcopter" },
          { observedAt: staleIso, updatedAt: staleIso },
        );
        ws2Rig.latest.serverMessage(
          JSON.stringify({
            type: "put",
            bucket: "ENTITY_STATES",
            key: veh.id,
            revision: 40 + sysid,
            payload: veh,
          }),
        );
      }
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 52,
        }),
      );
      flushSync();

      assertWholePills(
        "Telemetry: Reconnecting…",
        "Fleet data: Live · synced (12)",
      );
      ws2Rig.latest.serverDrop(1006);
      flushSync();
      assertWholePills(
        "Telemetry: Reconnecting…",
        "Fleet data: Reconnecting · last known",
      );
      skgStore.disconnect();
      flushSync();
      assertWholePills(
        "Telemetry: Reconnecting…",
        "Fleet data: Offline · last known",
      );

      unmount(app);
      hostEl.remove();
      telemetryStore.disconnect();
      skgStore.disconnect();
    } finally {
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Three-step sans/mono typography, control-role grammar, WCAG 2.2 AA Dark and Daylight themes, target sizing, and single-task narrow layout
  it("syncs Daylight theme toggle and matchMedia listeners, switches single-task <=480px panes across Fleet/Vehicle/Analysis, shows VehicleHud in Controls, releases teleop on leaving Controls, and restores wide pilotLayout and headings above 480px", async () => {
    const prevWidth = window.innerWidth;
    const prevHeight = window.innerHeight;
    const setViewport = (w: number, h: number): void => {
      Object.defineProperty(window, "innerWidth", {
        configurable: true,
        writable: true,
        value: w,
      });
      Object.defineProperty(window, "innerHeight", {
        configurable: true,
        writable: true,
        value: h,
      });
      window.dispatchEvent(new Event("resize"));
      flushSync();
    };

    let contrastMatches = false;
    let motionMatches = false;
    const mqListeners = new Map<
      string,
      Set<(ev: MediaQueryListEvent) => void>
    >();
    const origMatchMedia = window.matchMedia;
    Object.defineProperty(window, "matchMedia", {
      configurable: true,
      writable: true,
      value: (query: string) => {
        if (!mqListeners.has(query)) {
          mqListeners.set(query, new Set());
        }
        return {
          media: query,
          get matches() {
            return query.includes("prefers-contrast")
              ? contrastMatches
              : query.includes("prefers-reduced-motion")
                ? motionMatches
                : false;
          },
          addEventListener: (
            _type: string,
            cb: (ev: MediaQueryListEvent) => void,
          ) => {
            mqListeners.get(query)!.add(cb);
          },
          removeEventListener: (
            _type: string,
            cb: (ev: MediaQueryListEvent) => void,
          ) => {
            mqListeners.get(query)!.delete(cb);
          },
        };
      },
    });

    const clockMs = Date.parse("2026-11-24T11:00:01.000Z");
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
    ws1Rig.latest.serverOpen();
    skgStore.connect();
    ws2Rig.latest.serverOpen();
    const quad1 = buildVehicleStoredPayload(
      1,
      {
        "uxs.domain.kind": "quadcopter",
        "uxs.authority.state": "companion-teleop",
        "uxs.mode.companion": "teleop-velocity",
        "uxs.link.tier": "direct-bench",
        "uxs.health.armed": true,
      },
      {
        observedAt: new Date(clockMs).toISOString(),
        updatedAt: new Date(clockMs).toISOString(),
      },
    );
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: quad1.id,
        revision: 1,
        payload: quad1,
      }),
    );
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: 1,
      }),
    );
    ws1Rig.latest.serverMessage(
      JSON.stringify({
        type: "data",
        subject: "bbops.telemetry.1",
        timestamp: clockMs,
        payload: {
          sysid: 1,
          domain: "quadcopter",
          seq: 1,
          msg_id: 30,
          quat_wxyz: [1, 0, 0, 0],
          has_attitude: true,
          body_rates: [0, 0, 0],
          ned_xyz: [0, 0, 0],
          has_local_pos: true,
          ned_vel: [0, 0, 0],
          lat_lon_alt: [30.2672, -97.7431, 0],
          has_global_pos: true,
          hdg_deg: 0,
          has_heading: true,
          timestamp: clockMs,
        },
      }),
    );

    interface RecordedTeleopCall {
      readonly session?: string;
      readonly seq?: number;
      readonly vx: number;
      readonly vy: number;
      readonly vz: number;
      readonly yaw_rate: number;
      readonly engage?: boolean;
      readonly stop?: boolean;
    }
    const teleopCalls: RecordedTeleopCall[] = [];
    let teleopResponder:
      | ((req: {
          sysid: number;
          session?: string;
          seq?: number;
          vx: number;
          vy: number;
          vz: number;
          yaw_rate: number;
          engage?: boolean;
          stop?: boolean;
        }) => Promise<{
          ok: true;
          result: { sysid: number; lease_active: boolean };
        }>)
      | null = null;
    const controlClient: ControlClient = {
      submitCommand: vi.fn().mockResolvedValue({
        ok: true,
        result: { command_id: 1, action: "hold-position", accepted: true },
      }),
      submitTeleop: vi.fn().mockImplementation(async (req) => {
        teleopCalls.push({
          session: req.session,
          seq: req.seq,
          vx: req.vx,
          vy: req.vy,
          vz: req.vz,
          yaw_rate: req.yaw_rate,
          engage: req.engage,
          stop: req.stop,
        });
        if (teleopResponder && !req.stop) {
          return teleopResponder(req);
        }
        return {
          ok: true,
          result: {
            sysid: req.sysid,
            lease_active: req.stop !== true,
          },
        };
      }),
    };

    const fakeStream = { id: "stream-1" } as unknown as MediaStream;
    let fakeVideoStatus: "live" | "unavailable" = "unavailable";
    const videoStore: VideoStreamStore = {
      get status() {
        return fakeVideoStatus;
      },
      get hasConfiguredStream() {
        return fakeVideoStatus === "live";
      },
      get mediaStream() {
        return fakeVideoStatus === "live" ? fakeStream : null;
      },
      setSurfaceActive: vi.fn(),
      reconcileSelection: vi.fn(),
      pause: vi.fn(),
      resume: vi.fn(),
      dispose: vi.fn(),
    };

    const viewportStore = createViewportStore({ skgStore });
    viewportStore.selectEntity(quad1.id);
    setViewport(1280, 800);

    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);
    const app = mount(WorkspaceShell, {
      target: hostEl,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        videoStore,
        controlClient,
        now: () => clockMs,
      },
    });
    flushSync();

    try {
      // 1. Theme toggle & OS matchMedia listeners sync document.documentElement.dataset.theme without URL hash churn.
      const shellEl = hostEl.querySelector<HTMLElement>(
        '[data-testid="workspace-shell"]',
      )!;
      const themeToggle = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="theme-toggle"]',
      )!;
      expect(shellEl.dataset.theme).toBe("dark");
      expect(document.documentElement.dataset.theme).toBe("dark");
      expect(themeToggle.getAttribute("aria-pressed")).toBe("false");

      // OS prefers-contrast: more flips default theme to daylight before any session override.
      contrastMatches = true;
      for (const cb of mqListeners.get("(prefers-contrast: more)") ?? []) {
        cb({ matches: true } as MediaQueryListEvent);
      }
      flushSync();
      expect(viewportStore.uiTheme).toBe("daylight");
      expect(document.documentElement.dataset.theme).toBe("daylight");
      expect(themeToggle.getAttribute("aria-pressed")).toBe("true");

      // Operator session toggle overrides OS prefers-contrast; prefers-reduced-motion syncs live.
      themeToggle.click();
      flushSync();
      expect(viewportStore.uiTheme).toBe("dark");
      expect(viewportStore.uiThemeOverride).toBe("dark");
      expect(viewportStore.toUrlHash()).toBe(`#sel=${quad1.id}`);

      motionMatches = true;
      for (const cb of mqListeners.get("(prefers-reduced-motion: reduce)") ??
        []) {
        cb({ matches: true } as MediaQueryListEvent);
      }
      flushSync();
      expect(viewportStore.prefersReducedMotion).toBe(true);

      // 2. Narrow <=480px single-task Fleet layout: Map active by default, Inspector & Roster hidden, Filmstrip hidden on Fleet.
      setViewport(390, 844);
      expect(
        hostEl.querySelector('[data-testid="cop-narrow-task-tabs"]'),
      ).not.toBeNull();
      expect(
        hostEl.querySelector('[data-testid="fleet-filmstrip"]'),
      ).toBeNull();
      expect(
        hostEl.querySelector<HTMLElement>(".cop-canvas-wrap")!.hidden,
      ).toBe(false);
      expect(
        hostEl.querySelector<HTMLElement>('[data-testid="cop-solo-rail"]')!
          .hidden,
      ).toBe(true);
      expect(
        hostEl.querySelector<HTMLElement>('[data-testid="cop-roster"]')!.hidden,
      ).toBe(true);

      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="cop-narrow-tab-inspector"]',
        )!
        .click();
      flushSync();
      expect(
        hostEl.querySelector<HTMLElement>(".cop-canvas-wrap")!.hidden,
      ).toBe(true);
      expect(
        hostEl.querySelector<HTMLElement>('[data-testid="cop-solo-rail"]')!
          .hidden,
      ).toBe(false);
      expect(
        hostEl.querySelector('[data-testid="cop-solo-tab-skg"]')?.textContent,
      ).toContain("Details");

      // Focus Map from narrow Inspector awaits DOM flush before focusing .safety-hud-canvas!
      const flushAsync = async () => {
        for (let i = 0; i < 8; i += 1) {
          await Promise.resolve();
        }
        flushSync();
        await Promise.resolve();
        await Promise.resolve();
        flushSync();
      };
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="cop-focus-map-btn"]')!
        .click();
      await flushAsync();
      expect(
        hostEl.querySelector<HTMLElement>(".cop-canvas-wrap")!.hidden,
      ).toBe(false);
      expect(
        hostEl.querySelector<HTMLElement>('[data-testid="cop-solo-rail"]')!
          .hidden,
      ).toBe(true);
      expect(document.activeElement).toBe(
        hostEl.querySelector(".safety-hud-canvas"),
      );

      // 3. Wide -> Narrow -> Wide Vehicle transitions: select Split layout at 1280x800, drop to 390x844, verify accurate narrow labels, single ControlPanel, VehicleHud in Controls, teleop release on leaving Controls, and wide Split restoration on return!
      setViewport(1280, 800);
      viewportStore.setWorkspace("pilot");
      viewportStore.setPilotLayout("split");
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="pilot-mode-label"]')?.textContent,
      ).toContain("Vehicle · Split Horizon + Map");
      expect(
        hostEl.querySelector('[data-testid="pilot-split-view"]'),
      ).not.toBeNull();

      setViewport(390, 844);
      expect(viewportStore.pilotLayout).toBe("split");
      expect(
        hostEl.querySelector('[data-testid="pilot-layout-toggle"]'),
      ).toBeNull();
      expect(
        hostEl
          .querySelector('[data-testid="pilot-mode-label"]')
          ?.textContent?.trim(),
      ).toBe("Vehicle · Map");
      expect(hostEl.querySelector('[data-testid="vehicle-hud"]')).toBeNull();
      expect(
        hostEl.querySelectorAll('[data-testid="control-panel"]'),
      ).toHaveLength(1);
      expect(
        hostEl
          .querySelector('[data-testid="control-panel"]')
          ?.getAttribute("data-compact-safety"),
      ).toBe("true");
      expect(
        hostEl.querySelector('[data-testid="cmd-hold-position"]'),
      ).not.toBeNull();
      expect(hostEl.querySelector('[data-testid="cmd-disarm"]')).not.toBeNull();
      expect(
        hostEl.querySelector('[data-testid="control-teleop-section"]'),
      ).toBeNull();

      // Live video on narrow Map / Video labels "Vehicle · Live Video" (never wide Horizon Inset / Split Horizon).
      fakeVideoStatus = "live";
      viewportStore.selectEntity(null);
      flushSync();
      viewportStore.selectEntity(quad1.id);
      flushSync();
      expect(
        hostEl
          .querySelector('[data-testid="pilot-mode-label"]')
          ?.textContent?.trim(),
      ).toBe("Vehicle · Live Video");

      // Switch to Controls tab -> VehicleHud mounts, full ControlPanel opens, engage teleop, then switch back to Map / Video -> teleop auto-disengages with zero-velocity frame!
      const flushMicro = async () => {
        for (let i = 0; i < 8; i += 1) {
          await Promise.resolve();
        }
        flushSync();
        await Promise.resolve();
        await Promise.resolve();
        flushSync();
      };

      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="pilot-narrow-tab-controls"]',
        )!
        .click();
      await flushMicro();
      expect(
        hostEl.querySelector('[data-testid="vehicle-hud"]'),
      ).not.toBeNull();
      expect(
        hostEl
          .querySelector('[data-testid="control-panel"]')
          ?.getAttribute("data-compact-safety"),
      ).toBe("false");
      const engageBtn = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="teleop-engage-btn"]',
      )!;
      expect(engageBtn.disabled).toBe(false);
      engageBtn.click();
      await flushMicro();
      expect(
        hostEl
          .querySelector('[data-testid="control-panel"]')
          ?.getAttribute("data-engaged"),
      ).toBe("true");

      const callsBeforeLeave = teleopCalls.length;
      const confirmedSession = teleopCalls.at(-1)?.session;
      expect(typeof confirmedSession).toBe("string");
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="pilot-narrow-tab-surface"]',
        )!
        .click();
      await flushMicro();
      expect(
        hostEl
          .querySelector('[data-testid="control-panel"]')
          ?.getAttribute("data-engaged"),
      ).toBe("false");
      const confirmedStops = teleopCalls
        .slice(callsBeforeLeave)
        .filter((c) => c.stop === true);
      expect(confirmedStops).toHaveLength(1);
      expect(confirmedStops[0]).toEqual({
        session: confirmedSession,
        seq: expect.any(Number),
        vx: 0,
        vy: 0,
        vz: 0,
        yaw_rate: 0,
        engage: undefined,
        stop: true,
      });

      // 3b. Delayed initial engage reply (45ms): leaving Controls via keyboard ArrowLeft BEFORE confirmation sends one session-specific stop:true and late reply after returning to Controls NEVER reactivates teleop!
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="pilot-narrow-tab-controls"]',
        )!
        .click();
      await flushMicro();
      let resolveDelayedEngage:
        | ((val: {
            ok: true;
            result: { sysid: number; lease_active: boolean };
          }) => void)
        | null = null;
      teleopResponder = () =>
        new Promise((resolve) => {
          resolveDelayedEngage = resolve;
        });
      const beforePendingIdx = teleopCalls.length;
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="teleop-engage-btn"]')!
        .click();
      flushSync();
      expect(teleopCalls).toHaveLength(beforePendingIdx + 1);
      const pendingSession = teleopCalls.at(-1)?.session;
      expect(teleopCalls.at(-1)?.engage).toBe(true);
      expect(
        hostEl
          .querySelector('[data-testid="control-panel"]')
          ?.getAttribute("data-engaged"),
      ).toBe("false");

      // Exit Controls -> Map / Video via keyboard ArrowLeft while initial reply is still pending!
      const controlsTabBtn = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="pilot-narrow-tab-controls"]',
      )!;
      controlsTabBtn.focus();
      controlsTabBtn.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "ArrowLeft",
          bubbles: true,
          cancelable: true,
        }),
      );
      await flushMicro();
      const pendingStops = teleopCalls
        .slice(beforePendingIdx + 1)
        .filter((c) => c.stop === true);
      expect(pendingStops).toHaveLength(1);
      expect(pendingStops[0]).toMatchObject({
        session: pendingSession,
        vx: 0,
        vy: 0,
        vz: 0,
        yaw_rate: 0,
        stop: true,
      });

      // Return to Controls and resolve the late initial reply -> stays disengaged!
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="pilot-narrow-tab-controls"]',
        )!
        .click();
      await flushMicro();
      resolveDelayedEngage!({
        ok: true,
        result: { sysid: 1, lease_active: true },
      });
      await flushMicro();
      expect(
        hostEl
          .querySelector('[data-testid="control-panel"]')
          ?.getAttribute("data-engaged"),
      ).toBe("false");
      teleopResponder = null;

      // 3c. Renewal grace (renewals stalled past 240ms confirmed deadline to 250ms where engaged===false and leaseRenewalPending===true):
      // exiting Controls sends one session-specific stop:true and resolving stalled renewals after returning to Controls NEVER reactivates teleop!
      vi.useFakeTimers();
      let fakePerfMs = 10_000;
      const perfSpy = vi
        .spyOn(performance, "now")
        .mockImplementation(() => fakePerfMs);
      try {
        const beforeGraceEngageIdx = teleopCalls.length;
        hostEl
          .querySelector<HTMLButtonElement>(
            '[data-testid="teleop-engage-btn"]',
          )!
          .click();
        await flushMicro();
        expect(
          hostEl
            .querySelector('[data-testid="control-panel"]')
            ?.getAttribute("data-engaged"),
        ).toBe("true");
        const graceSession = teleopCalls[beforeGraceEngageIdx]?.session;
        expect(typeof graceSession).toBe("string");

        const stalledRenewalResolvers: Array<
          (val: {
            ok: true;
            result: { sysid: number; lease_active: boolean };
          }) => void
        > = [];
        teleopResponder = () =>
          new Promise((resolve) => {
            stalledRenewalResolvers.push(resolve);
          });

        // Advance +50ms (renewal #1 stalls), +50ms (renewal #2 stalls), +150ms (250ms total > 240ms confirmed lease TTL -> renewal grace!).
        fakePerfMs += 50;
        await vi.advanceTimersByTimeAsync(50);
        fakePerfMs += 50;
        await vi.advanceTimersByTimeAsync(50);
        fakePerfMs += 150;
        await vi.advanceTimersByTimeAsync(150);
        flushSync();
        expect(stalledRenewalResolvers.length).toBeGreaterThanOrEqual(1);
        expect(
          hostEl
            .querySelector('[data-testid="control-panel"]')
            ?.getAttribute("data-engaged"),
        ).toBe("false");

        const beforeGraceExitIdx = teleopCalls.length;
        hostEl
          .querySelector<HTMLButtonElement>(
            '[data-testid="pilot-narrow-tab-surface"]',
          )!
          .click();
        await flushMicro();
        const graceStops = teleopCalls
          .slice(beforeGraceExitIdx)
          .filter((c) => c.stop === true);
        expect(graceStops).toHaveLength(1);
        expect(graceStops[0]).toMatchObject({
          session: graceSession,
          vx: 0,
          vy: 0,
          vz: 0,
          yaw_rate: 0,
          stop: true,
        });

        // Return to Controls and resolve all stalled renewals -> stays disengaged!
        hostEl
          .querySelector<HTMLButtonElement>(
            '[data-testid="pilot-narrow-tab-controls"]',
          )!
          .click();
        await flushMicro();
        for (const resolveRenewal of stalledRenewalResolvers) {
          resolveRenewal({
            ok: true,
            result: { sysid: 1, lease_active: true },
          });
        }
        await flushMicro();
        expect(
          hostEl
            .querySelector('[data-testid="control-panel"]')
            ?.getAttribute("data-engaged"),
        ).toBe("false");
      } finally {
        teleopResponder = null;
        perfSpy.mockRestore();
        vi.useRealTimers();
      }

      // 3d. Lights-Out + retained wide layout ("split" <-> "map") on narrow Controls & Map / Video + resize release!
      viewportStore.setLightsOut(true);
      flushSync();
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="teleop-engage-btn"]')!
        .click();
      await flushMicro();
      expect(
        hostEl
          .querySelector('[data-testid="control-panel"]')
          ?.getAttribute("data-engaged"),
      ).toBe("true");
      const lightsOutNarrowIdx = teleopCalls.length;
      // Switching retained wide layout split -> map while narrow Controls stays visible MUST NOT disengage teleop!
      viewportStore.setPilotLayout("map");
      await flushMicro();
      expect(
        hostEl
          .querySelector('[data-testid="control-panel"]')
          ?.getAttribute("data-engaged"),
      ).toBe("true");
      expect(
        teleopCalls.slice(lightsOutNarrowIdx).filter((c) => c.stop === true),
      ).toHaveLength(0);

      // Resizing narrow Controls -> wide 1280x800 while pilotLayout==="map" and lightsOut===true hides ControlPanel and disengages once!
      const resizeToWideHiddenIdx = teleopCalls.length;
      setViewport(1280, 800);
      await flushMicro();
      expect(
        teleopCalls.slice(resizeToWideHiddenIdx).filter((c) => c.stop === true),
      ).toHaveLength(1);

      // Narrow Map / Video keeps primary safety dock reachable WITH Lights-Out ON across both retained "map" and "split" wide layouts!
      setViewport(390, 844);
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="pilot-narrow-tab-surface"]',
        )!
        .click();
      flushSync();
      for (const retainedLayout of ["map", "split"] as const) {
        viewportStore.setPilotLayout(retainedLayout);
        flushSync();
        expect(
          hostEl
            .querySelector('[data-testid="control-panel"]')
            ?.getAttribute("data-compact-safety"),
        ).toBe("true");
        expect(
          hostEl.querySelector('[data-testid="cmd-hold-position"]'),
        ).not.toBeNull();
        expect(
          hostEl.querySelector('[data-testid="cmd-disarm"]'),
        ).not.toBeNull();
      }
      viewportStore.setLightsOut(false);
      flushSync();

      // Engage at wide 1280x800 Split, then resize down to 390x844 (Map / Video active) -> disengages with one session-specific stop:true!
      setViewport(1280, 800);
      await flushMicro();
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="teleop-engage-btn"]')!
        .click();
      await flushMicro();
      expect(
        hostEl
          .querySelector('[data-testid="control-panel"]')
          ?.getAttribute("data-engaged"),
      ).toBe("true");
      const beforeWideToNarrowIdx = teleopCalls.length;
      setViewport(390, 844);
      await flushMicro();
      expect(
        hostEl
          .querySelector('[data-testid="control-panel"]')
          ?.getAttribute("data-engaged"),
      ).toBe("false");
      expect(
        teleopCalls.slice(beforeWideToNarrowIdx).filter((c) => c.stop === true),
      ).toHaveLength(1);

      // Resize back above 480px -> restores wide Split layout and accurate "Vehicle · Split Horizon + Live Video" heading!
      setViewport(1280, 800);
      expect(
        hostEl.querySelector('[data-testid="pilot-narrow-task-tabs"]'),
      ).toBeNull();
      expect(
        hostEl.querySelector('[data-testid="pilot-split-view"]'),
      ).not.toBeNull();
      expect(
        hostEl
          .querySelector('[data-testid="pilot-mode-label"]')
          ?.textContent?.trim(),
      ).toBe("Vehicle · Split Horizon + Live Video");

      // 4. Narrow <=480px Analysis switches Matches / Graph / Fields one column at a time.
      setViewport(390, 844);
      viewportStore.setWorkspace("cortex");
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="cortex-narrow-task-tabs"]'),
      ).not.toBeNull();
      expect(
        hostEl.querySelector<HTMLElement>('[data-testid="cortex-hits-column"]')!
          .hidden,
      ).toBe(false);
      expect(
        hostEl.querySelector<HTMLElement>(
          '[data-testid="cortex-causal-subgraph"]',
        )!.hidden,
      ).toBe(true);
      expect(
        hostEl.querySelector<HTMLElement>(
          '[data-testid="cortex-provenance-column"]',
        )!.hidden,
      ).toBe(true);

      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="cortex-narrow-tab-fields"]',
        )!
        .click();
      flushSync();
      expect(
        hostEl.querySelector<HTMLElement>('[data-testid="cortex-hits-column"]')!
          .hidden,
      ).toBe(true);
      expect(
        hostEl.querySelector<HTMLElement>(
          '[data-testid="cortex-provenance-column"]',
        )!.hidden,
      ).toBe(false);
    } finally {
      unmount(app);
      hostEl.remove();
      telemetryStore.disconnect();
      skgStore.disconnect();
      Object.defineProperty(window, "matchMedia", {
        configurable: true,
        writable: true,
        value: origMatchMedia,
      });
      setViewport(prevWidth, prevHeight);
    }
  });

  // spec: cop-ui / Three-step sans/mono typography, control-role grammar, WCAG 2.2 AA Dark and Daylight themes, target sizing, and single-task narrow layout
  // spec: uxs-control / Lease-bound at-most-once #84 velocity teleop with LinkTier and authority safety gates
  it("clears held teleop movement across 390x844 <-> 1280x800 and map/split pad replacements across pointerup, pointercancel, and off-pad release while preserving stop:true on exit", async () => {
    const prevWidth = window.innerWidth;
    const prevHeight = window.innerHeight;
    const setViewport = (w: number, h: number): void => {
      Object.defineProperty(window, "innerWidth", {
        configurable: true,
        writable: true,
        value: w,
      });
      Object.defineProperty(window, "innerHeight", {
        configurable: true,
        writable: true,
        value: h,
      });
      window.dispatchEvent(new Event("resize"));
      flushSync();
    };

    vi.useFakeTimers();
    const baseMs = Date.parse("2026-11-24T11:05:00.000Z");
    vi.setSystemTime(baseMs);
    const nowClock = () => Date.now();

    const ws1Rig = new MockWebSocketRig();
    const ws2Rig = new MockWebSocketRig();
    const telemetryStore = createTelemetryStore({
      url: "ws://127.0.0.1:8081/ws",
      createSocket: ws1Rig.createSocket,
      now: nowClock,
    });
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8082/ws",
      createSocket: ws2Rig.createSocket,
      now: nowClock,
    });
    telemetryStore.connect();
    ws1Rig.latest.serverOpen();
    skgStore.connect();
    ws2Rig.latest.serverOpen();
    const pushFreshSnapshots = (rev: number): string => {
      const ts = nowClock();
      const iso = new Date(ts).toISOString();
      const quad = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "direct-bench",
          "uxs.health.armed": true,
        },
        { observedAt: iso, updatedAt: iso },
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: quad.id,
          revision: rev,
          payload: quad,
        }),
      );
      if (!skgStore.synced) {
        skgStore.ingestRawFrame(
          JSON.stringify({
            type: "synced",
            bucket: "ENTITY_STATES",
            revision: rev,
          }),
        );
      }
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.1",
          timestamp: ts,
          payload: {
            sysid: 1,
            domain: "quadcopter",
            seq: rev,
            msg_id: 30,
            quat_wxyz: [1, 0, 0, 0],
            has_attitude: true,
            body_rates: [0, 0, 0],
            ned_xyz: [0, 0, 0],
            has_local_pos: true,
            ned_vel: [0, 0, 0],
            lat_lon_alt: [30.2672, -97.7431, 0],
            has_global_pos: true,
            hdg_deg: 0,
            has_heading: true,
            timestamp: ts,
          },
        }),
      );
      flushSync();
      return quad.id;
    };
    const quadId = pushFreshSnapshots(1);

    interface TeleopRecord {
      readonly session?: string;
      readonly seq?: number;
      readonly vx: number;
      readonly vy: number;
      readonly vz: number;
      readonly yaw_rate: number;
      readonly engage?: boolean;
      readonly stop?: boolean;
    }
    const teleopCalls: TeleopRecord[] = [];
    const controlClient: ControlClient = {
      submitCommand: vi.fn().mockResolvedValue({
        ok: true,
        result: { command_id: 1, action: "hold-position", accepted: true },
      }),
      submitTeleop: vi.fn().mockImplementation(async (req) => {
        teleopCalls.push({
          session: req.session,
          seq: req.seq,
          vx: req.vx,
          vy: req.vy,
          vz: req.vz,
          yaw_rate: req.yaw_rate,
          engage: req.engage,
          stop: req.stop,
        });
        return {
          ok: true,
          result: { sysid: req.sysid, lease_active: !req.stop },
        };
      }),
    };

    const viewportStore = createViewportStore({ skgStore });
    viewportStore.selectEntity(quadId);
    viewportStore.setWorkspace("pilot");
    setViewport(390, 844);

    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);
    const app = mount(WorkspaceShell, {
      target: hostEl,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        controlClient,
        now: nowClock,
      },
    });
    flushSync();

    const flushMicro = async (): Promise<void> => {
      await vi.advanceTimersByTimeAsync(1);
      for (let i = 0; i < 6; i += 1) {
        await Promise.resolve();
      }
      flushSync();
    };

    let revSeq = 2;
    try {
      setViewport(390, 844);
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="pilot-narrow-tab-controls"]',
        )!
        .click();
      await flushMicro();

      // 8/8 combinations: both resize directions (390x844 <-> 1280x800) x map/split x pointerup/pointercancel,
      // plus wide 1280x800 map <-> split layout swaps while dragging!
      for (const direction of [
        "narrow-to-wide",
        "wide-to-narrow",
        "wide-swap",
      ] as const) {
        for (const pilotLayout of ["map", "split"] as const) {
          for (const endEvent of ["pointerup", "pointercancel"] as const) {
            pushFreshSnapshots(revSeq++);
            viewportStore.setLightsOut(false);
            viewportStore.setPilotLayout(pilotLayout);
            setViewport(390, 844);
            hostEl
              .querySelector<HTMLButtonElement>(
                '[data-testid="pilot-narrow-tab-controls"]',
              )
              ?.click();
            flushSync();
            if (direction !== "narrow-to-wide") {
              setViewport(1280, 800);
            }
            await flushMicro();

            if (
              hostEl
                .querySelector('[data-testid="control-panel"]')
                ?.getAttribute("data-engaged") !== "true"
            ) {
              hostEl
                .querySelector<HTMLButtonElement>(
                  '[data-testid="teleop-engage-btn"]',
                )!
                .click();
              await flushMicro();
            }
            expect(
              hostEl
                .querySelector('[data-testid="control-panel"]')
                ?.getAttribute("data-engaged"),
            ).toBe("true");

            const capturedPad = hostEl.querySelector<HTMLDivElement>(
              '[data-testid="teleop-velocity-pad"]',
            )!;
            expect(capturedPad).not.toBeNull();
            capturedPad.getBoundingClientRect = () => ({
              left: 0,
              top: 0,
              right: 100,
              bottom: 100,
              width: 100,
              height: 100,
              x: 0,
              y: 0,
              toJSON: () => ({}),
            });

            const dragStartIdx = teleopCalls.length;
            capturedPad.dispatchEvent(
              new PointerEvent("pointerdown", {
                bubbles: true,
                cancelable: true,
                button: 0,
                pointerId: 17,
                clientX: 50,
                clientY: 10,
              }),
            );
            await vi.advanceTimersByTimeAsync(60);
            pushFreshSnapshots(revSeq++);
            await flushMicro();

            // Prove vx=3.2 movement was actively transmitting before pad replacement!
            expect(
              teleopCalls.slice(dragStartIdx).some((c) => c.vx === 3.2),
              `${direction} ${pilotLayout} ${endEvent} active vx=3.2 before resize`,
            ).toBe(true);

            // Replace the active pad across the 480px breakpoint (or map<->split layout swap).
            const beforeReplaceIdx = teleopCalls.length;
            if (direction === "narrow-to-wide") {
              setViewport(1280, 800);
            } else if (direction === "wide-to-narrow") {
              setViewport(390, 844);
            } else {
              viewportStore.togglePilotLayout();
              flushSync();
            }
            await flushMicro();

            expect(capturedPad.isConnected).toBe(false);
            expect(
              hostEl
                .querySelector('[data-testid="control-panel"]')
                ?.getAttribute("data-engaged"),
            ).toBe("true");

            // Even before pointerup/pointercancel arrives, pad replacement immediately zeroes axes and renewals!
            await vi.advanceTimersByTimeAsync(160);
            pushFreshSnapshots(revSeq++);
            await flushMicro();
            const preReleaseCalls = teleopCalls.slice(beforeReplaceIdx);
            expect(
              preReleaseCalls.length,
              `${direction} ${pilotLayout} ${endEvent} pre-release zeroing & renewals`,
            ).toBeGreaterThanOrEqual(1);
            for (const c of preReleaseCalls) {
              expect(
                { vx: c.vx, vy: c.vy, vz: c.vz, yaw_rate: c.yaw_rate },
                `${direction} ${pilotLayout} ${endEvent} pre-release axes must be zero`,
              ).toEqual({ vx: 0, vy: 0, vz: 0, yaw_rate: 0 });
            }

            // Release or cancel pointer off-pad (targeting capturedPad if connected, else document.body) and advance another 160 ms of renewals.
            const afterReleaseIdx = teleopCalls.length;
            const releaseTarget = capturedPad.isConnected
              ? capturedPad
              : document.body;
            releaseTarget.dispatchEvent(
              new PointerEvent(endEvent, {
                bubbles: true,
                cancelable: true,
                button: 0,
                pointerId: 17,
                clientX: 260,
                clientY: 260,
              }),
            );
            await vi.advanceTimersByTimeAsync(160);
            pushFreshSnapshots(revSeq++);
            await flushMicro();

            const postReleaseCalls = teleopCalls.slice(afterReleaseIdx);
            expect(
              postReleaseCalls.length,
              `${direction} ${pilotLayout} ${endEvent} post-release renewals`,
            ).toBeGreaterThanOrEqual(1);
            for (const c of postReleaseCalls) {
              expect(
                { vx: c.vx, vy: c.vy, vz: c.vz, yaw_rate: c.yaw_rate },
                `${direction} ${pilotLayout} ${endEvent} post-release renewal axes must stay zero`,
              ).toEqual({ vx: 0, vy: 0, vz: 0, yaw_rate: 0 });
            }
          }
        }
      }

      // Actual exit while actively dragging (390x844 Controls -> Map / Video) still sends exactly one session-specific stop:true with zero axes!
      setViewport(390, 844);
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="pilot-narrow-tab-controls"]',
        )
        ?.click();
      await flushMicro();
      if (
        hostEl
          .querySelector('[data-testid="control-panel"]')
          ?.getAttribute("data-engaged") !== "true"
      ) {
        hostEl
          .querySelector<HTMLButtonElement>(
            '[data-testid="teleop-engage-btn"]',
          )!
          .click();
        await flushMicro();
      }
      const exitPad = hostEl.querySelector<HTMLDivElement>(
        '[data-testid="teleop-velocity-pad"]',
      )!;
      exitPad.getBoundingClientRect = () => ({
        left: 0,
        top: 0,
        right: 100,
        bottom: 100,
        width: 100,
        height: 100,
        x: 0,
        y: 0,
        toJSON: () => ({}),
      });
      exitPad.dispatchEvent(
        new PointerEvent("pointerdown", {
          bubbles: true,
          cancelable: true,
          button: 0,
          pointerId: 23,
          clientX: 50,
          clientY: 10,
        }),
      );
      await vi.advanceTimersByTimeAsync(60);
      await flushMicro();
      const beforeExitIdx = teleopCalls.length;
      const activeSessionBeforeExit = teleopCalls.at(-1)?.session;
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="pilot-narrow-tab-surface"]',
        )!
        .click();
      await flushMicro();
      const exitCalls = teleopCalls.slice(beforeExitIdx);
      expect(exitCalls).toHaveLength(1);
      expect(exitCalls[0]).toMatchObject({
        session: activeSessionBeforeExit,
        stop: true,
        vx: 0,
        vy: 0,
        vz: 0,
        yaw_rate: 0,
      });
      expect(
        hostEl
          .querySelector('[data-testid="control-panel"]')
          ?.getAttribute("data-engaged"),
      ).toBe("false");
    } finally {
      unmount(app);
      hostEl.remove();
      telemetryStore.disconnect();
      skgStore.disconnect();
      vi.useRealTimers();
      setViewport(prevWidth, prevHeight);
    }
  });

  // spec: cop-ui / Three-step sans/mono typography, control-role grammar, WCAG 2.2 AA Dark and Daylight themes, target sizing, and single-task narrow layout
  // spec: uxs-control / Lease-bound at-most-once #84 velocity teleop with LinkTier and authority safety gates
  it("emits strictly one same-session stop:true with zero axes and no preceding renewal when exiting active keyboard or pointer teleop via G/B/K hotkeys, WorkspaceShell unmount, or standalone ControlPanel unmount", async () => {
    const prevWidth = window.innerWidth;
    const prevHeight = window.innerHeight;
    const setViewport = (w: number, h: number): void => {
      Object.defineProperty(window, "innerWidth", {
        configurable: true,
        writable: true,
        value: w,
      });
      Object.defineProperty(window, "innerHeight", {
        configurable: true,
        writable: true,
        value: h,
      });
      window.dispatchEvent(new Event("resize"));
      flushSync();
    };

    vi.useFakeTimers();
    const baseMs = Date.parse("2026-11-24T11:20:00.000Z");
    vi.setSystemTime(baseMs);
    const nowClock = () => Date.now();

    const ws1Rig = new MockWebSocketRig();
    const ws2Rig = new MockWebSocketRig();
    const telemetryStore = createTelemetryStore({
      url: "ws://127.0.0.1:8081/ws",
      createSocket: ws1Rig.createSocket,
      now: nowClock,
    });
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8082/ws",
      createSocket: ws2Rig.createSocket,
      now: nowClock,
    });
    telemetryStore.connect();
    ws1Rig.latest.serverOpen();
    skgStore.connect();
    ws2Rig.latest.serverOpen();

    let revSeq = 1;
    const pushFreshSnapshots = (): string => {
      const rev = revSeq++;
      const ts = nowClock();
      const iso = new Date(ts).toISOString();
      const quad = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "uxs.link.tier": "direct-bench",
          "uxs.health.armed": true,
        },
        { observedAt: iso, updatedAt: iso },
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: quad.id,
          revision: rev,
          payload: quad,
        }),
      );
      if (!skgStore.synced) {
        skgStore.ingestRawFrame(
          JSON.stringify({
            type: "synced",
            bucket: "ENTITY_STATES",
            revision: rev,
          }),
        );
      }
      telemetryStore.ingestRawFrame(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.1",
          timestamp: ts,
          payload: {
            sysid: 1,
            domain: "quadcopter",
            seq: rev,
            msg_id: 30,
            quat_wxyz: [1, 0, 0, 0],
            has_attitude: true,
            body_rates: [0, 0, 0],
            ned_xyz: [0, 0, 0],
            has_local_pos: true,
            ned_vel: [0, 0, 0],
            lat_lon_alt: [30.2672, -97.7431, 0],
            has_global_pos: true,
            hdg_deg: 0,
            has_heading: true,
            timestamp: ts,
          },
        }),
      );
      flushSync();
      return quad.id;
    };

    interface RecordedTeleopFetch {
      readonly sysid: number;
      readonly session?: string;
      readonly seq?: number;
      readonly vx: number;
      readonly vy: number;
      readonly vz: number;
      readonly yaw_rate: number;
      readonly engage?: boolean;
      readonly stop?: boolean;
    }
    const teleopFetches: RecordedTeleopFetch[] = [];
    const recordingFetch: typeof fetch = async (input, init) => {
      const url = String(input);
      if (url.includes("/control/teleop")) {
        const body = JSON.parse(
          String(init?.body ?? "{}"),
        ) as RecordedTeleopFetch;
        teleopFetches.push(body);
        return new Response(
          JSON.stringify({
            ok: true,
            result: {
              sysid: body.sysid,
              lease_active: !body.stop,
            },
          }),
          {
            status: 200,
            headers: { "Content-Type": "application/json" },
          },
        );
      }
      if (url.includes("/control/status")) {
        return new Response(
          JSON.stringify({
            ok: true,
            result: {
              signing_active: false,
              holdoff_ms: 0,
              server_now_ms: nowClock(),
              vehicles: [],
            },
          }),
          {
            status: 200,
            headers: { "Content-Type": "application/json" },
          },
        );
      }
      return new Response(JSON.stringify({ streams: [] }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      });
    };
    const controlClient = createControlClient({ fetchImpl: recordingFetch });

    const flushMicro = async (): Promise<void> => {
      await vi.advanceTimersByTimeAsync(1);
      for (let i = 0; i < 6; i += 1) {
        await Promise.resolve();
      }
      flushSync();
    };

    const startInputAndConfirmMotion = async (
      rootEl: HTMLElement,
      inputKind: "keyboard" | "pointer",
    ): Promise<string> => {
      pushFreshSnapshots();
      const engageBtn = rootEl.querySelector<HTMLButtonElement>(
        '[data-testid="teleop-engage-btn"]',
      )!;
      expect(engageBtn).not.toBeNull();
      engageBtn.click();
      await flushMicro();
      expect(
        rootEl
          .querySelector('[data-testid="control-panel"]')
          ?.getAttribute("data-engaged"),
      ).toBe("true");

      const pad = rootEl.querySelector<HTMLDivElement>(
        '[data-testid="teleop-velocity-pad"]',
      )!;
      expect(pad).not.toBeNull();
      pad.getBoundingClientRect = () => ({
        left: 0,
        top: 0,
        right: 100,
        bottom: 100,
        width: 100,
        height: 100,
        x: 0,
        y: 0,
        toJSON: () => ({}),
      });
      pad.focus({ preventScroll: true });

      const startIdx = teleopFetches.length;
      if (inputKind === "keyboard") {
        pad.dispatchEvent(
          new KeyboardEvent("keydown", {
            key: "w",
            code: "KeyW",
            bubbles: true,
            cancelable: true,
          }),
        );
      } else {
        pad.dispatchEvent(
          new PointerEvent("pointerdown", {
            bubbles: true,
            cancelable: true,
            button: 0,
            pointerId: 31,
            clientX: 50,
            clientY: 10,
          }),
        );
      }
      await vi.advanceTimersByTimeAsync(60);
      pushFreshSnapshots();
      await flushMicro();

      const motionReqs = teleopFetches.slice(startIdx);
      expect(motionReqs.some((r) => r.vx > 0)).toBe(true);
      const activeSession = teleopFetches.at(-1)?.session;
      expect(typeof activeSession).toBe("string");
      return activeSession!;
    };

    const quadId = pushFreshSnapshots();
    const viewportStore = createViewportStore({ skgStore });
    viewportStore.selectEntity(quadId);
    viewportStore.setWorkspace("pilot");

    const onWindowKeyDown = (ev: KeyboardEvent): void => {
      handleViewportHotkey(
        {
          key: ev.key,
          code: ev.code,
          ctrlKey: ev.ctrlKey,
          metaKey: ev.metaKey,
          altKey: ev.altKey,
          shiftKey: ev.shiftKey,
          repeat: ev.repeat,
          defaultPrevented: ev.defaultPrevented,
          target: ev.target as HTMLElement | null,
          preventDefault: () => ev.preventDefault(),
        },
        viewportStore,
      );
    };
    window.addEventListener("keydown", onWindowKeyDown);

    try {
      // 1. All 24 workspace hotkey exits: 390x844 Controls & 1280x800 x map/split x keyboard/pointer x G/B/K!
      setViewport(1280, 800);
      const shellHost = document.createElement("div");
      document.body.appendChild(shellHost);
      const shellApp = mount(WorkspaceShell, {
        target: shellHost,
        props: {
          telemetryStore,
          skgStore,
          viewportStore,
          controlClient,
          now: nowClock,
        },
      });
      flushSync();

      try {
        for (const widthPx of [390, 1280] as const) {
          for (const pilotLayout of ["map", "split"] as const) {
            for (const inputKind of ["keyboard", "pointer"] as const) {
              for (const hotkey of [
                { key: "g", code: "KeyG", dest: "cop" },
                { key: "b", code: "KeyB", dest: "bench" },
                { key: "k", code: "KeyK", dest: "cortex" },
              ] as const) {
                viewportStore.setLightsOut(false);
                viewportStore.setPilotLayout(pilotLayout);
                viewportStore.setWorkspace("pilot");
                setViewport(widthPx, widthPx === 390 ? 844 : 800);
                if (widthPx === 390) {
                  shellHost
                    .querySelector<HTMLButtonElement>(
                      '[data-testid="pilot-narrow-tab-controls"]',
                    )!
                    .click();
                  flushSync();
                }
                await flushMicro();

                const activeSession = await startInputAndConfirmMotion(
                  shellHost,
                  inputKind,
                );
                const pad = shellHost.querySelector<HTMLDivElement>(
                  '[data-testid="teleop-velocity-pad"]',
                )!;
                const beforeExitIdx = teleopFetches.length;

                pad.dispatchEvent(
                  new KeyboardEvent("keydown", {
                    key: hotkey.key,
                    code: hotkey.code,
                    bubbles: true,
                    cancelable: true,
                  }),
                );
                await flushMicro();

                expect(viewportStore.workspace).toBe(hotkey.dest);
                const exitReqs = teleopFetches.slice(beforeExitIdx);
                expect(
                  exitReqs,
                  `hotkey=${hotkey.key} width=${widthPx} layout=${pilotLayout} input=${inputKind}`,
                ).toHaveLength(1);
                expect(exitReqs[0]).toMatchObject({
                  session: activeSession,
                  stop: true,
                  vx: 0,
                  vy: 0,
                  vz: 0,
                  yaw_rate: 0,
                });
              }
            }
          }
        }
      } finally {
        unmount(shellApp);
        shellHost.remove();
      }

      // 2. Direct WorkspaceShell unmount while holding KeyW and separately while dragging pad!
      for (const inputKind of ["keyboard", "pointer"] as const) {
        viewportStore.setLightsOut(false);
        viewportStore.setPilotLayout("split");
        viewportStore.setWorkspace("pilot");
        setViewport(1280, 800);

        const unmountHost = document.createElement("div");
        document.body.appendChild(unmountHost);
        const unmountApp = mount(WorkspaceShell, {
          target: unmountHost,
          props: {
            telemetryStore,
            skgStore,
            viewportStore,
            controlClient,
            now: nowClock,
          },
        });
        flushSync();
        await flushMicro();

        const activeSession = await startInputAndConfirmMotion(
          unmountHost,
          inputKind,
        );
        const beforeExitIdx = teleopFetches.length;
        unmount(unmountApp);
        unmountHost.remove();
        await flushMicro();

        const exitReqs = teleopFetches.slice(beforeExitIdx);
        expect(
          exitReqs,
          `WorkspaceShell unmount input=${inputKind}`,
        ).toHaveLength(1);
        expect(exitReqs[0]).toMatchObject({
          session: activeSession,
          stop: true,
          vx: 0,
          vy: 0,
          vz: 0,
          yaw_rate: 0,
        });
      }

      // 3. Unmounting a standalone ControlPanel that owns its controller while holding KeyW and separately while dragging pad!
      for (const inputKind of ["keyboard", "pointer"] as const) {
        pushFreshSnapshots();
        const vehicle = viewportStore.selectedCommandableVehicle!;
        expect(vehicle).not.toBeNull();
        const panelHost = document.createElement("div");
        document.body.appendChild(panelHost);
        const panelApp = mount(ControlPanel, {
          target: panelHost,
          props: {
            vehicle,
            telemetryStore,
            skgStore,
            client: controlClient,
            now: nowClock,
          },
        });
        flushSync();
        await flushMicro();

        const activeSession = await startInputAndConfirmMotion(
          panelHost,
          inputKind,
        );
        const beforeExitIdx = teleopFetches.length;
        unmount(panelApp);
        panelHost.remove();
        await flushMicro();

        const exitReqs = teleopFetches.slice(beforeExitIdx);
        expect(
          exitReqs,
          `standalone ControlPanel unmount input=${inputKind}`,
        ).toHaveLength(1);
        expect(exitReqs[0]).toMatchObject({
          session: activeSession,
          stop: true,
          vx: 0,
          vy: 0,
          vz: 0,
          yaw_rate: 0,
        });
      }
    } finally {
      window.removeEventListener("keydown", onWindowKeyDown);
      telemetryStore.disconnect();
      skgStore.disconnect();
      vi.useRealTimers();
      setViewport(prevWidth, prevHeight);
    }
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  it("disables non-SITL Arm/Disarm with hardware-switch reason while keeping sitl-local link_lost distinct, cancels active holds on non-SITL tier transition, and sends explicit 1/0 on sitl-crsf-override (#150)", async () => {
    vi.useFakeTimers();
    let clockMs = Date.parse("2026-12-28T14:00:00.000Z");
    vi.setSystemTime(clockMs);
    const nowClock = () => clockMs;
    const flushMicro = async () => {
      await Promise.resolve();
      await Promise.resolve();
    };

    const ws1Rig = new MockWebSocketRig();
    const telemetryStore = createTelemetryStore({
      url: "ws://127.0.0.1:8081/ws",
      createSocket: ws1Rig.createSocket,
      now: nowClock,
    });
    telemetryStore.connect();
    ws1Rig.latest.serverOpen();
    const skgStore = createSkgStore({ now: nowClock });
    skgStore.ingestRawFrame(
      JSON.stringify({ type: "synced", bucket: "ENTITY_STATES", revision: 1 }),
    );

    const commandCalls: ControlCommandRequest[] = [];
    let nextCmdSeq = 0;
    const controlClient: ControlClient = {
      async submitCommand(req) {
        commandCalls.push({ ...req });
        nextCmdSeq += 1;
        return {
          ok: true,
          result: {
            command_id: `boxbotix.bbops.robotics.uxs.command.s${req.sysid}c${nextCmdSeq}`,
            sysid: req.sysid,
            ...(req.vehicle_id ? { vehicle_id: req.vehicle_id } : {}),
            cmd_id: 31010,
            action: req.action,
            phase: "pending",
            ack_result: -1,
            detail: "Awaiting COMMAND_ACK",
            issued_ms: clockMs,
          },
        };
      },
      async submitTeleop(req) {
        return {
          ok: true,
          result: {
            sysid: req.sysid,
            lease_active: !req.stop,
            expires_ms: clockMs + 200,
          },
        };
      },
      async getStatus() {
        return {
          ok: true,
          result: {
            signing_active: false,
            holdoff_ms: 5000,
            server_now_ms: clockMs,
            vehicles: [],
          },
        };
      },
    };

    let rev = 2;
    const entityId =
      "boxbotix.bbops.robotics.uxs.vehicle.v4-127-0-0-1-p14571-s1";
    const putVehicle = (overrides: Record<string, unknown>) => {
      const iso = new Date(clockMs).toISOString();
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: entityId,
          revision: rev++,
          payload: buildVehicleStoredPayload(
            1,
            {
              "dc.terms.title": "Falcon",
              "uxs.vehicle.key": "v4-127-0-0-1-p14571-s1",
              "uxs.vehicle.endpoint": "127.0.0.1:14571",
              "uxs.domain.kind": "quadcopter",
              "uxs.authority.state": "companion-teleop",
              "uxs.mode.companion": "disarmed",
              "uxs.link.tier": "sitl-local",
              "uxs.health.armed": false,
              "uxs.kinematics.ned": [0, 0, -15],
              "uxs.kinematics.vel_ned": [0, 0, 0],
              "uxs.health.flags": {
                clock_sync_locked: true,
                teleop_deadman_clamped: false,
                crsf_link_healthy: true,
                companion_trunk_healthy: true,
              },
              ...overrides,
            },
            {
              org: "boxbotix",
              platform: "bbops",
              endpoint: "127.0.0.1:14571",
              observedAt: iso,
              updatedAt: iso,
            },
          ),
        }),
      );
    };

    putVehicle({});
    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);
    const getVehicle = () =>
      skgStore.getCommandableVehicle(
        "boxbotix.bbops.robotics.uxs.vehicle.v4-127-0-0-1-p14571-s1",
      )!;
    const makeFreshCtx = (): FleetFreshnessContext => ({
      telemetryStatus: "connected",
      skgStatus: "connected",
      skgSynced: true,
      nowMs: clockMs,
    });

    let panelApp: ReturnType<typeof mount> | null = null;
    const remountPanel = async () => {
      if (panelApp) {
        unmount(panelApp);
      }
      panelApp = mount(ControlPanel, {
        target: hostEl,
        props: {
          vehicle: getVehicle(),
          telemetryStore,
          skgStore,
          freshnessContext: makeFreshCtx(),
          client: controlClient,
          now: nowClock,
        },
      });
      flushSync();
      await flushMicro();
      flushSync();
    };

    try {
      // 1. Non-sitl-local link tiers disable Arm & Disarm with "Use RC hardware arm switch", title, aria-describedby,
      //    aligned disarmed pad/supervisory notices, and no armed-P4 emergency Disarm promise.
      for (const tier of [
        "direct-bench",
        "mesh-high-rate",
        "mesh-supervisory",
      ] as const) {
        clockMs += 50;
        vi.setSystemTime(clockMs);
        putVehicle({
          "uxs.link.tier": tier,
          "uxs.health.armed": false,
          "uxs.authority.state": "companion-teleop",
        });
        await remountPanel();

        const armBtn = hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="cmd-arm"]',
        )!;
        const disarmBtn = hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="cmd-disarm"]',
        )!;
        const reasonEl = hostEl.querySelector<HTMLElement>(
          '[data-testid="control-arm-switch-reason"]',
        );
        expect(armBtn.disabled).toBe(true);
        expect(disarmBtn.disabled).toBe(true);
        expect(armBtn.getAttribute("title")).toBe("Use RC hardware arm switch");
        expect(disarmBtn.getAttribute("title")).toBe(
          "Use RC hardware arm switch",
        );
        expect(armBtn.getAttribute("aria-describedby")).toBe(
          "control-arm-switch-reason",
        );
        expect(disarmBtn.getAttribute("aria-describedby")).toBe(
          "control-arm-switch-reason",
        );
        expect(reasonEl?.textContent?.trim()).toBe(
          "Use RC hardware arm switch",
        );
        expect(
          hostEl.querySelector('[data-testid="sitl-lab-section"]'),
        ).toBeNull();

        if (tier === "mesh-supervisory") {
          const supText =
            hostEl.querySelector('[data-testid="control-supervisory-only"]')
              ?.textContent ?? "";
          expect(supText).toContain("use RC hardware arm switch");
          expect(supText).not.toContain("or Disarm commands");
        } else {
          expect(
            hostEl.querySelector('[data-testid="teleop-pad-hint"]')
              ?.textContent,
          ).toContain("use RC hardware arm switch");
        }

        // Armed P4 on non-sitl-local hides Arm, keeps Disarm disabled, and omits "emergency Disarm remains available".
        clockMs += 50;
        vi.setSystemTime(clockMs);
        putVehicle({
          "uxs.link.tier": tier,
          "uxs.health.armed": true,
          "uxs.authority.state": "mcu-failsafe",
          "uxs.mode.companion": "hold-position",
        });
        await remountPanel();
        expect(hostEl.querySelector('[data-testid="cmd-arm"]')).toBeNull();
        expect(
          hostEl.querySelector<HTMLButtonElement>('[data-testid="cmd-disarm"]')
            ?.disabled,
        ).toBe(true);
        expect(
          hostEl.querySelector('[data-testid="control-preemption-banner"]')
            ?.textContent ?? "",
        ).not.toContain("emergency Disarm remains available");
      }
      expect(commandCalls).toHaveLength(0);

      // 2. sitl-local in link_lost disables Arm & Disarm WITHOUT claiming a hardware RC switch tier!
      clockMs += 50;
      vi.setSystemTime(clockMs);
      putVehicle({
        "uxs.link.tier": "sitl-local",
        "uxs.health.armed": false,
        "uxs.authority.state": "companion-teleop",
      });
      await remountPanel();
      expect(
        hostEl.querySelector('[data-testid="control-arm-switch-reason"]'),
      ).toBeNull();
      clockMs += 50;
      vi.setSystemTime(clockMs);
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.v4-127-0-0-1-p14571-s1",
          payload: {
            sysid: 1,
            vehicle_key: "v4-127-0-0-1-p14571-s1",
            endpoint: "127.0.0.1:14571",
            entity_id: getVehicle().id,
            domain: "quadcopter",
            seq: 1,
            msg_id: 0,
            kind: "link_lost",
            reasons: ["link_timeout"],
            armed: false,
            authority: "companion-teleop",
            companion_mode: "disarmed",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: clockMs,
          },
        }),
      );
      flushSync();
      expect(
        hostEl.querySelector<HTMLButtonElement>('[data-testid="cmd-arm"]')
          ?.disabled,
      ).toBe(true);
      expect(
        hostEl.querySelector<HTMLButtonElement>('[data-testid="cmd-disarm"]')
          ?.disabled,
      ).toBe(true);
      expect(
        hostEl.querySelector('[data-testid="control-arm-switch-reason"]'),
      ).toBeNull();

      // 3. Active 600ms Hold to Arm on sitl-local immediately cancels with 0 requests if LinkTier flips to direct-bench mid-hold!
      clockMs += 50;
      vi.setSystemTime(clockMs);
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.v4-127-0-0-1-p14571-s1",
          payload: {
            sysid: 1,
            vehicle_key: "v4-127-0-0-1-p14571-s1",
            endpoint: "127.0.0.1:14571",
            entity_id: getVehicle().id,
            domain: "quadcopter",
            seq: 2,
            msg_id: 0,
            kind: "link_restored",
            reasons: ["link_restored"],
            armed: false,
            authority: "companion-teleop",
            companion_mode: "disarmed",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: clockMs,
          },
        }),
      );
      putVehicle({
        "uxs.link.tier": "sitl-local",
        "uxs.health.armed": false,
        "uxs.authority.state": "companion-teleop",
      });
      await remountPanel();
      const liveArmBtn = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="cmd-arm"]',
      )!;
      expect(liveArmBtn.disabled).toBe(false);
      liveArmBtn.dispatchEvent(
        new PointerEvent("pointerdown", {
          button: 0,
          isPrimary: true,
          pointerId: 91,
          bubbles: true,
          cancelable: true,
        }),
      );
      flushSync();
      expect(liveArmBtn.getAttribute("data-holding")).toBe("true");

      clockMs += 200;
      vi.setSystemTime(clockMs);
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.v4-127-0-0-1-p14571-s1",
          payload: {
            sysid: 1,
            vehicle_key: "v4-127-0-0-1-p14571-s1",
            endpoint: "127.0.0.1:14571",
            entity_id: getVehicle().id,
            domain: "quadcopter",
            seq: 3,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["link_tier_changed"],
            armed: false,
            authority: "companion-teleop",
            companion_mode: "disarmed",
            link_tier: "direct-bench",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: clockMs,
          },
        }),
      );
      flushSync();
      expect(liveArmBtn.getAttribute("data-holding")).toBe("false");
      expect(liveArmBtn.disabled).toBe(true);
      await vi.advanceTimersByTimeAsync(700);
      window.dispatchEvent(
        new PointerEvent("pointerup", {
          button: 0,
          isPrimary: true,
          pointerId: 91,
          bubbles: true,
        }),
      );
      await flushMicro();
      expect(commandCalls).toHaveLength(0);

      // 4. SITL Fault Lab sitl-crsf-btn sends explicit param1: 1 to inject P1 and explicit param1: 0 (never -1) to restore P2!
      clockMs += 50;
      vi.setSystemTime(clockMs);
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.v4-127-0-0-1-p14571-s1",
          payload: {
            sysid: 1,
            vehicle_key: "v4-127-0-0-1-p14571-s1",
            endpoint: "127.0.0.1:14571",
            entity_id: getVehicle().id,
            domain: "quadcopter",
            seq: 4,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["link_tier_changed"],
            armed: true,
            authority: "companion-teleop",
            companion_mode: "teleop-velocity",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: clockMs,
          },
        }),
      );
      putVehicle({
        "uxs.link.tier": "sitl-local",
        "uxs.health.armed": true,
        "uxs.authority.state": "companion-teleop",
        "uxs.mode.companion": "teleop-velocity",
      });
      await remountPanel();

      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="sitl-lab-toggle"]')!
        .click();
      flushSync();
      const crsfBtn = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="sitl-crsf-btn"]',
      )!;
      expect(crsfBtn.textContent?.trim()).toBe("Inject P1 CRSF Override");
      crsfBtn.click();
      await flushMicro();
      expect(commandCalls).toHaveLength(1);
      expect(commandCalls[0]).toEqual({
        sysid: 1,
        vehicle_id: "v4-127-0-0-1-p14571-s1",
        action: "sitl-crsf-override",
        param1: 1,
      });

      // Transition to P1 direct-crsf-override -> button flips to "Restore P2 Teleop" and sends explicit param1: 0!
      clockMs += 50;
      vi.setSystemTime(clockMs);
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: "bbops.telemetry.events.v4-127-0-0-1-p14571-s1",
          payload: {
            sysid: 1,
            vehicle_key: "v4-127-0-0-1-p14571-s1",
            endpoint: "127.0.0.1:14571",
            entity_id: getVehicle().id,
            domain: "quadcopter",
            seq: 5,
            msg_id: 0,
            kind: "heartbeat_edge",
            reasons: ["authority_changed"],
            armed: true,
            authority: "direct-crsf-override",
            companion_mode: "hold-position",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: true,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 0,
            timestamp: clockMs,
          },
        }),
      );
      flushSync();
      expect(crsfBtn.textContent?.trim()).toBe("Restore P2 Teleop");
      crsfBtn.click();
      await flushMicro();
      expect(commandCalls).toHaveLength(2);
      expect(commandCalls[1]).toEqual({
        sysid: 1,
        vehicle_id: "v4-127-0-0-1-p14571-s1",
        action: "sitl-crsf-override",
        param1: 0,
      });
    } finally {
      if (panelApp) {
        unmount(panelApp);
      }
      hostEl.remove();
      telemetryStore.disconnect();
      skgStore.disconnect();
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Convex boustrophedon survey generation, 2D SITL mission planning drawer, and live progress overlay
  it("mounts MissionPlannerDrawer only on Vehicle map sharing PilotWorkspace controller, gates only Draw Area on originAnchored, isolates <vkey> transfers from SKG progress, and surfaces denials without retries", async () => {
    let clockMs = Date.parse("2026-12-30T16:00:00.000Z");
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
    const viewportStore = createViewportStore({ skgStore });
    telemetryStore.connect();
    skgStore.connect();
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();

    const obsIso = () => new Date(clockMs - 20).toISOString();
    let rev = 1;
    const quad1 = buildVehicleStoredPayload(
      1,
      {
        "uxs.domain.kind": "quadcopter",
        "uxs.link.tier": "sitl-local",
        "uxs.health.armed": true,
      },
      { vehicleKey: "v4-127-0-0-1-p14561-s1", observedAt: obsIso() },
    );
    const roverAKey = "v4-127-0-0-1-p14561-s2";
    const roverBKey = "v4-127-0-0-1-p14562-s2";
    const roverA = buildVehicleStoredPayload(
      2,
      {
        "uxs.domain.kind": "rover",
        "uxs.link.tier": "mesh-high-rate",
        "uxs.health.armed": true,
        "uxs.authority.state": "companion-teleop",
        "uxs.mode.companion": "teleop-velocity",
      },
      { vehicleKey: roverAKey, observedAt: obsIso() },
    );
    const roverB = buildVehicleStoredPayload(
      2,
      {
        "uxs.domain.kind": "rover",
        "uxs.link.tier": "sitl-local",
        "uxs.health.armed": true,
        "uxs.authority.state": "companion-teleop",
        "uxs.mode.companion": "teleop-velocity",
      },
      { vehicleKey: roverBKey, observedAt: obsIso() },
    );
    const boat3 = buildVehicleStoredPayload(
      3,
      {
        "uxs.domain.kind": "surface-boat",
        "uxs.link.tier": "sitl-local",
        "uxs.health.armed": true,
      },
      { vehicleKey: "v4-127-0-0-1-p14563-s3", observedAt: obsIso() },
    );
    const contactId = "boxbotix.local.cop.maritime.vessel.ais42";
    const contactPayload = {
      id: contactId,
      updated_at: obsIso(),
      triples: [
        {
          subject: contactId,
          predicate: "dc.terms.title",
          object: "Harbor Ferry",
          source: "ais",
          timestamp: obsIso(),
          confidence: 1,
        },
        {
          subject: contactId,
          predicate: "cop.contact.category",
          object: "maritime-ais",
          source: "ais",
          timestamp: obsIso(),
          confidence: 1,
        },
        {
          subject: contactId,
          predicate: "geo.location.latitude",
          object: 37.7752,
          source: "ais",
          timestamp: obsIso(),
          confidence: 1,
        },
        {
          subject: contactId,
          predicate: "geo.location.longitude",
          object: -122.419,
          source: "ais",
          timestamp: obsIso(),
          confidence: 1,
        },
      ],
    };

    for (const item of [quad1, roverA, roverB, boat3, contactPayload]) {
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: item.id,
          revision: rev++,
          payload: item,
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

    const uploads: ControlMissionUploadRequest[] = [];
    const clears: ControlMissionClearRequest[] = [];
    const commands: ControlCommandRequest[] = [];
    const teleops: ControlTeleopRequest[] = [];
    let failClearDenied = false;
    let nextCommandPhase: "confirmed" | "rejected" | "commit_unknown" =
      "confirmed";
    let nextCommandDetail = "accepted";

    const controlClient: ControlClient = {
      async uploadMission(req) {
        uploads.push(req);
        return {
          ok: true,
          result: {
            sysid: req.sysid ?? 2,
            vehicle_id: req.vehicle_id,
            count: req.items.length,
            commit_after: new Date(clockMs).toISOString(),
          },
        };
      },
      async clearMission(req) {
        clears.push(req);
        if (failClearDenied) {
          return {
            ok: false,
            error: {
              code: "mission_denied",
              message: "vehicle rejected mission clear: MAV_MISSION_DENIED",
              status: 409,
            },
          };
        }
        return {
          ok: true,
          result: {
            sysid: req.sysid ?? 2,
            vehicle_id: req.vehicle_id,
          },
        };
      },
      async submitTeleop(req) {
        teleops.push({ ...req });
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
      async submitCommand(req) {
        commands.push({ ...req });
        return {
          ok: true,
          result: {
            command_id: `boxbotix.local.robotics.uxs.command.n1c${commands.length}`,
            sysid: req.sysid,
            vehicle_id: req.vehicle_id,
            cmd_id: req.action === "mission-start" ? 300 : 193,
            action: req.action,
            phase: nextCommandPhase,
            ack_result: nextCommandPhase === "confirmed" ? 0 : 2,
            detail: nextCommandDetail,
            issued_ms: clockMs,
          },
        };
      },
    };

    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);
    const graphqlClient: GraphQLClient = {
      endpoint: "/graph-gateway/graphql",
      entity: vi.fn(),
      entitiesByPrefix: vi.fn(),
      entitiesByPredicate: vi.fn(),
      pathSearch: vi.fn(),
    };
    const app = mount(WorkspaceShell, {
      target: hostEl,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        graphqlClient,
        controlClient,
        now: () => clockMs,
      },
    });
    flushSync();

    const flushMicro = async () => {
      await Promise.resolve();
      await Promise.resolve();
      flushSync();
    };

    try {
      // 1. Fleet workspace (CopWorkspace) does NOT mount Mission toggle; Vehicle (PilotWorkspace) DOES.
      expect(
        hostEl.querySelector('[data-testid="mission-drawer-toggle"]'),
      ).toBeNull();

      viewportStore.setWorkspace("pilot");
      viewportStore.selectEntity(quad1.id);
      flushSync();

      const missionToggle = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="mission-drawer-toggle"]',
      );
      expect(missionToggle).not.toBeNull();

      // Mutual exclusion with Draw drawer + Escape focus return.
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="whiteboard-drawer-toggle"]',
        )!
        .click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="whiteboard-drawer"]'),
      ).not.toBeNull();
      missionToggle!.click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="whiteboard-drawer"]'),
      ).toBeNull();
      const drawer = hostEl.querySelector<HTMLElement>(
        '[data-testid="mission-drawer"]',
      );
      expect(drawer).not.toBeNull();

      // Read Plan is exposed (and disabled on Quadcopter #1); Set Current remains omitted.
      expect(drawer!.textContent).toContain("Read Plan");
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-read-btn"]',
        )?.disabled,
      ).toBe(true);
      expect(drawer!.textContent).not.toContain("Set Current");

      // Quadcopter #1 (sitl-local): explicit 2D-SITL denial reason + disabled controls.
      expect(
        hostEl.querySelector('[data-testid="mission-domain-denial-reason"]')
          ?.textContent,
      ).toContain("Quadcopter");
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-draw-area-btn"]',
        )?.disabled,
      ).toBe(true);

      // Escape inside drawer closes it and returns focus to mission-drawer-toggle.
      drawer!.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: "Escape",
          bubbles: true,
          cancelable: true,
        }),
      );
      flushSync();
      expect(hostEl.querySelector('[data-testid="mission-drawer"]')).toBeNull();
      expect(document.activeElement).toBe(missionToggle);

      // Re-open drawer: Rover A (mesh-high-rate) shows sitl-local tier denial; SurfaceBoat #3 (sitl-local) enables 2D mission planning.
      missionToggle!.click();
      viewportStore.selectEntity(roverA.id);
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="mission-tier-denial-reason"]')
          ?.textContent,
      ).toContain("sitl-local");
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-draw-area-btn"]',
        )?.disabled,
      ).toBe(true);

      viewportStore.selectEntity(boat3.id);
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="mission-domain-denial-reason"]'),
      ).toBeNull();
      expect(
        hostEl.querySelector('[data-testid="mission-tier-denial-reason"]'),
      ).toBeNull();

      // External contact and poisoned vehicle withhold mission buttons completely.
      viewportStore.selectEntity(contactId);
      flushSync();
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-drawer-toggle"]',
        )!
        .click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="mission-withheld-notice"]')
          ?.textContent,
      ).toContain("External COP contact");
      expect(
        hostEl.querySelector('[data-testid="mission-start-btn"]'),
      ).toBeNull();

      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "poisoned",
          bucket: "ENTITY_STATES",
          key: boat3.id,
          revision: rev++,
          error: "corrupt triple",
        }),
      );
      viewportStore.selectEntity(boat3.id);
      flushSync();
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-drawer-toggle"]',
        )!
        .click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="mission-withheld-notice"]')
          ?.textContent,
      ).toContain("poisoned");
      expect(
        hostEl.querySelector('[data-testid="mission-start-btn"]'),
      ).toBeNull();

      // 2. Colliding Rover B (sitl-local): engage teleop on PilotWorkspace's ControlPanel, then verify Mission drawer
      //    shares PilotWorkspace's actuationController (releasing teleop on Start), stages vertices on TacticalCanvas
      //    without deselecting Rover B or mutating COP_LAYERS URL hash, isolates <vkey> upload/clear from Rover A,
      //    and surfaces 409 MAV_MISSION_DENIED + commit_unknown with zero retries!
      viewportStore.selectEntity(roverB.id);
      flushSync();

      // Anchor TacticalCanvas origin via NedGridAdapter mount test for deterministic click projection + !originAnchored Pause invariant.
    } finally {
      unmount(app);
      hostEl.remove();
    }

    // Mount TacticalCanvas + shared ActuationController with NedGridAdapter to test real map click vertex placement without target deselection, <vkey>-isolated upload/clear, teleop release on Start, !originAnchored Pause safety invariant, 409 active-clear denial, and commit_unknown zero-retry banner.
    const rafHooks: { current: FrameRequestCallback | null } = {
      current: null,
    };
    const rafSpy = vi
      .spyOn(window, "requestAnimationFrame")
      .mockImplementation((cb) => {
        rafHooks.current = cb;
        return 1;
      });
    const cafSpy = vi
      .spyOn(window, "cancelAnimationFrame")
      .mockImplementation(() => {});

    const canvasHost = document.createElement("div");
    Object.defineProperty(canvasHost, "clientWidth", { value: 640 });
    Object.defineProperty(canvasHost, "clientHeight", { value: 480 });
    document.body.appendChild(canvasHost);

    const adapter = new NedGridAdapter({
      widthPx: 640,
      heightPx: 480,
      centerNed: [0, 0],
      zoomPxPerM: 4,
    });

    const sharedController = createActuationController({
      telemetryStore,
      skgStore,
      client: controlClient,
      now: () => clockMs,
    });

    viewportStore.selectEntity(roverB.id);
    const hashBeforeMission = viewportStore.toUrlHash();

    // Also upgrade roverA to sitl-local so we can verify colliding-peer <vkey> upload isolation between roverA and roverB!
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: roverA.id,
        revision: rev++,
        payload: buildVehicleStoredPayload(
          2,
          {
            "uxs.domain.kind": "rover",
            "uxs.link.tier": "sitl-local",
            "uxs.health.armed": true,
            "uxs.authority.state": "companion-teleop",
            "uxs.mode.companion": "teleop-velocity",
          },
          { vehicleKey: roverAKey, observedAt: obsIso() },
        ),
      }),
    );

    const canvasApp = mount(TacticalCanvas, {
      target: canvasHost,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        adapter,
        actuationController: sharedController,
        controlClient,
        now: () => clockMs,
      },
    });
    flushSync();

    try {
      const overlay =
        canvasHost.querySelector<HTMLCanvasElement>(".safety-hud-canvas")!;
      vi.spyOn(overlay, "getBoundingClientRect").mockReturnValue({
        left: 0,
        top: 0,
        right: 640,
        bottom: 480,
        width: 640,
        height: 480,
        x: 0,
        y: 0,
        toJSON: () => ({}),
      });

      // Run 1 rAF tick so reconcileSharedOriginAndStatuses anchors originAnchored=true from the co-registered SKG fleet poses!
      rafHooks.current?.(clockMs + 10);
      flushSync();

      expect(
        canvasHost
          .querySelector('[data-testid="tactical-viewport"]')
          ?.getAttribute("data-origin-anchored"),
      ).toBe("true");

      // Open Mission drawer on TacticalCanvas and click Draw Area.
      canvasHost
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-drawer-toggle"]',
        )!
        .click();
      flushSync();

      expect(
        canvasHost.querySelector('[data-testid="mission-target-label"]')
          ?.textContent,
      ).toContain("UXS #2 · 127.0.0.1:14562");

      canvasHost
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-draw-area-btn"]',
        )!
        .click();
      flushSync();

      // Click 4 convex corners on .safety-hud-canvas (~40m x 40m box around center (320, 240) at 4 px/m)
      // and verify clicks stage vertices WITHOUT changing selectedEntityId or mutating COP_LAYERS URL hashes!
      const clickCanvasAt = (x: number, y: number) => {
        overlay.dispatchEvent(
          new PointerEvent("pointerdown", {
            button: 0,
            clientX: x,
            clientY: y,
            pointerId: 1,
            bubbles: true,
          }),
        );
        overlay.dispatchEvent(
          new PointerEvent("pointerup", {
            button: 0,
            clientX: x,
            clientY: y,
            pointerId: 1,
            bubbles: true,
          }),
        );
      };
      clickCanvasAt(260, 180);
      clickCanvasAt(380, 180);
      clickCanvasAt(380, 300);
      clickCanvasAt(260, 300);
      flushSync();

      expect(viewportStore.selectedEntityId).toBe(roverB.id);
      expect(viewportStore.toUrlHash()).toBe(hashBeforeMission);
      expect(
        canvasHost.querySelector('[data-testid="mission-draft-summary"]')
          ?.textContent,
      ).toContain("4 corners placed");

      // Generate sweep + Upload Plan scopes strictly to roverBKey (never leaking to colliding peer roverAKey).
      canvasHost
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-generate-btn"]',
        )!
        .click();
      flushSync();
      expect(
        canvasHost.querySelector('[data-testid="mission-draft-summary"]')
          ?.textContent,
      ).toContain("waypoints staged");

      canvasHost
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      await flushMicro();
      expect(uploads).toHaveLength(1);
      expect(uploads[0]?.vehicle_id).toBe(roverBKey);
      expect(uploads[0]!.items.length).toBeGreaterThan(0);
      expect(
        canvasHost.querySelector('[data-testid="mission-transfer-status"]')
          ?.textContent,
      ).toContain("read-back confirmed");

      // Switch to colliding peer roverA: roverA has NO local upload or draft!
      viewportStore.selectEntity(roverA.id);
      flushSync();
      expect(
        canvasHost.querySelector('[data-testid="mission-target-label"]')
          ?.textContent,
      ).toContain("UXS #2 · 127.0.0.1:14561");
      expect(
        canvasHost.querySelector('[data-testid="mission-transfer-status"]')
          ?.textContent,
      ).toContain("No local plan upload");

      // Switch back to roverB, engage #84 teleop on sharedController, click Start -> releases teleop and sends 1 mission-start!
      viewportStore.selectEntity(roverB.id);
      flushSync();
      expect(
        await sharedController.engageTeleop(
          skgStore.getCommandableVehicle(roverB.id),
        ),
      ).toBe(true);
      expect(sharedController.engaged).toBe(true);

      canvasHost
        .querySelector<HTMLButtonElement>('[data-testid="mission-start-btn"]')!
        .click();
      await flushMicro();
      expect(sharedController.engaged).toBe(false);
      expect(commands.at(-1)).toMatchObject({
        sysid: 2,
        vehicle_id: roverBKey,
        action: "mission-start",
      });

      // Push WS #2 SKG active mission progress on roverB and render 1 rAF tick to exercise drawMissionOverlay.
      const postStartObsIso = new Date(clockMs + 20).toISOString();
      const uploadedRoverBCount = uploads[0]!.items.length;
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: roverB.id,
          revision: rev++,
          payload: {
            ...roverB,
            triples: [
              ...roverB.triples,
              {
                subject: roverB.id,
                predicate: "uxs.mission.state",
                object: "active",
                source: "mavlink",
                timestamp: postStartObsIso,
                confidence: 1,
              },
              {
                subject: roverB.id,
                predicate: "uxs.mission.seq",
                object: 1,
                source: "mavlink",
                timestamp: postStartObsIso,
                confidence: 1,
              },
              {
                subject: roverB.id,
                predicate: "uxs.mission.total",
                object: uploadedRoverBCount,
                source: "mavlink",
                timestamp: postStartObsIso,
                confidence: 1,
              },
              {
                subject: roverB.id,
                predicate: "uxs.mission.reachedseq",
                object: 0,
                source: "mavlink",
                timestamp: postStartObsIso,
                confidence: 1,
              },
            ],
          },
        }),
      );
      flushSync();
      rafHooks.current?.(clockMs + 16);

      expect(
        canvasHost.querySelector('[data-testid="mission-state-label"]')
          ?.textContent,
      ).toBe("Active");
      expect(
        canvasHost.querySelector('[data-testid="mission-waypoint-progress"]')
          ?.textContent,
      ).toContain(`WP 2 / ${uploadedRoverBCount}`);
      expect(
        canvasHost.querySelector('[data-testid="mission-reached-progress"]')
          ?.textContent,
      ).toContain("WP 1");

      // Attempting Clear Plan while Active surfaces 409 MAV_MISSION_DENIED in alert banner with plain-English pause-first guidance and raw wire code in title without clearing committedWaypoints.
      failClearDenied = true;
      canvasHost
        .querySelector<HTMLButtonElement>('[data-testid="mission-clear-btn"]')!
        .click();
      await flushMicro();
      const activeClearBanner = canvasHost.querySelector<HTMLElement>(
        '[data-testid="mission-error-banner"]',
      );
      expect(activeClearBanner?.getAttribute("role")).toBe("alert");
      expect(activeClearBanner?.textContent).toBe(
        "Vehicle denied the plan clear. A running mission must be paused first. Once Vehicle State is no longer Active, try the clear again.",
      );
      expect(activeClearBanner?.getAttribute("title")).toContain(
        "MAV_MISSION_DENIED",
      );

      // Dropped-ACK commit_unknown on Pause, Resume, and Start surfaces role="alert", COMMIT_UNKNOWN_BANNER_TEXT, wire <action>: commit_unknown in title, concrete Vehicle State guidance, and strictly 1 send each (zero #76 retries).
      nextCommandPhase = "commit_unknown";
      nextCommandDetail = "COMMAND_ACK timeout";
      const cmdsBeforePause = commands.length;
      canvasHost
        .querySelector<HTMLButtonElement>('[data-testid="mission-pause-btn"]')!
        .click();
      await flushMicro();
      expect(commands).toHaveLength(cmdsBeforePause + 1);
      expect(commands.at(-1)?.action).toBe("mission-pause");
      const pauseUnknownBanner = canvasHost.querySelector<HTMLElement>(
        '[data-testid="mission-commit-unknown-banner"]',
      );
      expect(pauseUnknownBanner?.getAttribute("role")).toBe("alert");
      expect(pauseUnknownBanner?.textContent).toBe(
        `${COMMIT_UNKNOWN_BANNER_TEXT} No confirmation arrived for Pause. Pause may have reached the vehicle. Check Vehicle State and motion on the HUD before sending another command. Use any available stop control if it must stop.`,
      );
      expect(pauseUnknownBanner?.getAttribute("title")).toBe(
        "mission-pause: commit_unknown (COMMAND_ACK timeout)",
      );

      // Advance roverB to paused so Resume is primary, and verify commit_unknown on Resume (1 send, title + guidance).
      clockMs += 10;
      const pausedObsIso = new Date(clockMs + 20).toISOString();
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: roverB.id,
          revision: rev++,
          payload: {
            ...roverB,
            triples: [
              ...roverB.triples,
              {
                subject: roverB.id,
                predicate: "uxs.mission.state",
                object: "paused",
                source: "mavlink",
                timestamp: pausedObsIso,
                confidence: 1,
              },
              {
                subject: roverB.id,
                predicate: "uxs.mission.seq",
                object: 1,
                source: "mavlink",
                timestamp: pausedObsIso,
                confidence: 1,
              },
              {
                subject: roverB.id,
                predicate: "uxs.mission.total",
                object: uploadedRoverBCount,
                source: "mavlink",
                timestamp: pausedObsIso,
                confidence: 1,
              },
            ],
          },
        }),
      );
      flushSync();
      nextCommandDetail = "";
      const cmdsBeforeResume = commands.length;
      canvasHost
        .querySelector<HTMLButtonElement>('[data-testid="mission-resume-btn"]')!
        .click();
      await flushMicro();
      expect(commands).toHaveLength(cmdsBeforeResume + 1);
      expect(commands.at(-1)?.action).toBe("mission-continue");
      const resumeUnknownBanner = canvasHost.querySelector<HTMLElement>(
        '[data-testid="mission-commit-unknown-banner"]',
      );
      expect(resumeUnknownBanner?.getAttribute("role")).toBe("alert");
      expect(resumeUnknownBanner?.textContent).toBe(
        `${COMMIT_UNKNOWN_BANNER_TEXT} No confirmation arrived for Resume. Resume may have reached the vehicle. Check Vehicle State and motion on the HUD before sending another command.`,
      );
      expect(resumeUnknownBanner?.getAttribute("title")).toBe(
        "mission-continue: commit_unknown",
      );

      // Open Restart mission… disclosure (or Start from Ready) and verify commit_unknown on Start (1 send, title + guidance).
      clockMs += 10;
      const readyObsIso = new Date(clockMs + 20).toISOString();
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: roverB.id,
          revision: rev++,
          payload: {
            ...roverB,
            triples: [
              ...roverB.triples,
              {
                subject: roverB.id,
                predicate: "uxs.mission.state",
                object: "not-started",
                source: "mavlink",
                timestamp: readyObsIso,
                confidence: 1,
              },
              {
                subject: roverB.id,
                predicate: "uxs.mission.seq",
                object: 0,
                source: "mavlink",
                timestamp: readyObsIso,
                confidence: 1,
              },
              {
                subject: roverB.id,
                predicate: "uxs.mission.total",
                object: uploadedRoverBCount,
                source: "mavlink",
                timestamp: readyObsIso,
                confidence: 1,
              },
            ],
          },
        }),
      );
      flushSync();
      nextCommandDetail = "ack dropped";
      const cmdsBeforeStart = commands.length;
      canvasHost
        .querySelector<HTMLButtonElement>('[data-testid="mission-start-btn"]')!
        .click();
      await flushMicro();
      expect(commands).toHaveLength(cmdsBeforeStart + 1);
      expect(commands.at(-1)?.action).toBe("mission-start");
      const startUnknownBanner = canvasHost.querySelector<HTMLElement>(
        '[data-testid="mission-commit-unknown-banner"]',
      );
      expect(startUnknownBanner?.getAttribute("role")).toBe("alert");
      expect(startUnknownBanner?.textContent).toBe(
        `${COMMIT_UNKNOWN_BANNER_TEXT} No confirmation arrived for Start. Start may have reached the vehicle. Check Vehicle State and motion on the HUD before sending another command.`,
      );
      expect(startUnknownBanner?.getAttribute("title")).toBe(
        "mission-start: commit_unknown (ack dropped)",
      );

      // Restore roverB to active so the subsequent !originAnchored Pause safety check exercises an active mission.
      clockMs += 10;
      const restoredActiveIso = new Date(clockMs + 20).toISOString();
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: roverB.id,
          revision: rev++,
          payload: {
            ...roverB,
            triples: [
              ...roverB.triples,
              {
                subject: roverB.id,
                predicate: "uxs.mission.state",
                object: "active",
                source: "mavlink",
                timestamp: restoredActiveIso,
                confidence: 1,
              },
              {
                subject: roverB.id,
                predicate: "uxs.mission.seq",
                object: 1,
                source: "mavlink",
                timestamp: restoredActiveIso,
                confidence: 1,
              },
              {
                subject: roverB.id,
                predicate: "uxs.mission.total",
                object: uploadedRoverBCount,
                source: "mavlink",
                timestamp: restoredActiveIso,
                confidence: 1,
              },
            ],
          },
        }),
      );
      flushSync();

      expect(viewportStore.toUrlHash()).toBe(hashBeforeMission);
    } finally {
      unmount(canvasApp);
      canvasHost.remove();
      rafSpy.mockRestore();
      cafSpy.mockRestore();
    }

    // Finally verify !originAnchored during an active mission disables ONLY Draw Area and NEVER disables Pause!
    const unanchoredHost = document.createElement("div");
    document.body.appendChild(unanchoredHost);
    const unanchoredApp = mount(MissionPlannerDrawer, {
      target: unanchoredHost,
      props: {
        open: true,
        drawerId: "unanchored-mission-drawer",
        selectedEntity: skgStore.getEntity(roverB.id),
        telemetryStore,
        skgStore,
        actuationController: sharedController,
        controlClient,
        originAnchored: false,
        drawActive: false,
        draftVertices: [],
        candidateWaypoints: [],
        candidateMeta: null,
        committedWaypoints: null,
        onToggleDraw: () => {},
        onClearDraft: () => {},
        onStageCandidate: () => {},
        onCommittedUpdate: () => {},
        onClose: () => {},
        now: () => clockMs,
      },
    });
    flushSync();

    try {
      expect(
        unanchoredHost.querySelector('[data-testid="mission-origin-reason"]'),
      ).not.toBeNull();
      expect(
        unanchoredHost.querySelector<HTMLButtonElement>(
          '[data-testid="mission-draw-area-btn"]',
        )?.disabled,
      ).toBe(true);
      expect(
        unanchoredHost.querySelector<HTMLButtonElement>(
          '[data-testid="mission-pause-btn"]',
        )?.disabled,
      ).toBe(false);
    } finally {
      unmount(unanchoredApp);
      unanchoredHost.remove();
      sharedController.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
    }
  });

  // spec: cop-ui / Convex boustrophedon survey generation, 2D SITL mission planning drawer, and live progress overlay
  it("isolates in-flight discrete command gates per <vkey> across MissionPlannerDrawer and ControlPanel, fences delayed transfers across delete/re-add and wire mismatches, and keeps confirmed uploads across unchanged no-mission KV replays while purging obsolete geometry on indeterminate failures, incompatible totals, offscreen pans, and unmeasured set-current jumps", async () => {
    let clockMs = Date.parse("2026-12-30T17:00:00.000Z");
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
    const viewportStore = createViewportStore({ skgStore });
    telemetryStore.connect();
    skgStore.connect();
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();

    const roverAKey = "v4-127-0-0-1-p14561-s2";
    const roverBKey = "v4-127-0-0-1-p14562-s2";
    const roverAId = `boxbotix.local.robotics.uxs.vehicle.${roverAKey}`;
    const roverBId = `boxbotix.local.robotics.uxs.vehicle.${roverBKey}`;
    const baseMissionObsIso = new Date(clockMs - 500).toISOString();
    let rev = 1;

    const putRover = (
      vehicleKey: string,
      predicates: Record<string, unknown>,
      missionObsIso = baseMissionObsIso,
    ) => {
      const obsIso = new Date(clockMs - 15).toISOString();
      const base = buildVehicleStoredPayload(
        2,
        {
          "uxs.domain.kind": "rover",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "geo.location.latitude": 37.7749,
          "geo.location.longitude": -122.4194,
          "geo.location.altitude": 0,
          ...predicates,
        },
        { vehicleKey, observedAt: obsIso },
      );
      const patchedTriples = base.triples.map((t) =>
        t.predicate.startsWith("uxs.mission.")
          ? { ...t, timestamp: missionObsIso }
          : t,
      );
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: base.id,
          revision: rev++,
          payload: { ...base, triples: patchedTriples },
        }),
      );
    };

    putRover(roverAKey, {
      "uxs.mission.state": "active",
      "uxs.mission.seq": 0,
      "uxs.mission.total": 4,
    });
    putRover(roverBKey, {
      "uxs.mission.state": "no-mission",
      "uxs.mission.seq": 0,
      "uxs.mission.total": 0,
    });
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: rev,
      }),
    );

    ws1Rig.latest.serverMessage(
      JSON.stringify({
        type: "kinematics",
        sysid: 2,
        vehicle_key: roverAKey,
        endpoint: "127.0.0.1:14561",
        seq: 1,
        timestamp_ms: clockMs - 10,
        ned: [0, 0, 0],
        vel: [0, 0, 0],
        att: [0, 0, 0],
      }),
    );
    ws1Rig.latest.serverMessage(
      JSON.stringify({
        type: "kinematics",
        sysid: 2,
        vehicle_key: roverBKey,
        endpoint: "127.0.0.1:14562",
        seq: 1,
        timestamp_ms: clockMs - 10,
        ned: [0, 12, 0],
        vel: [0, 0, 0],
        att: [0, 0, 0],
      }),
    );

    const pendingCommands: Array<{
      readonly req: ControlCommandRequest;
      resolve: (
        resp: Awaited<ReturnType<ControlClient["submitCommand"]>>,
      ) => void;
    }> = [];
    const pendingUploads: Array<{
      readonly req: ControlMissionUploadRequest;
      resolve: (
        resp: Awaited<ReturnType<NonNullable<ControlClient["uploadMission"]>>>,
      ) => void;
    }> = [];
    const pendingClears: Array<{
      readonly req: ControlMissionClearRequest;
      resolve: (
        resp: Awaited<ReturnType<NonNullable<ControlClient["clearMission"]>>>,
      ) => void;
    }> = [];

    let deferCommands = false;
    let deferUploads = false;
    let deferClears = false;
    let nextUploadOverride: Awaited<
      ReturnType<NonNullable<ControlClient["uploadMission"]>>
    > | null = null;
    let nextClearOverride: Awaited<
      ReturnType<NonNullable<ControlClient["clearMission"]>>
    > | null = null;
    const recordedUploads: ControlMissionUploadRequest[] = [];

    let nextUploadCommitOffsetMs = 0;
    const nextUploadCommitAfterIso = () => {
      const latestObsMs = skgStore.vehicles.reduce((acc, v) => {
        const obs = Date.parse(v.mission?.missionObservedAt ?? "");
        return Number.isFinite(obs) && obs > acc ? obs : acc;
      }, clockMs - 5);
      nextUploadCommitOffsetMs += 10;
      return new Date(
        Math.max(clockMs + nextUploadCommitOffsetMs, latestObsMs + 5),
      ).toISOString();
    };

    const controlClient: ControlClient = {
      async submitTeleop(req) {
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
        if (deferCommands) {
          return new Promise((resolve) => {
            pendingCommands.push({ req, resolve });
          });
        }
        return Promise.resolve({
          ok: true,
          result: {
            command_id: `boxbotix.local.robotics.uxs.command.n2c${rev++}`,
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
      uploadMission(req) {
        recordedUploads.push(req);
        if (deferUploads) {
          return new Promise((resolve) => {
            pendingUploads.push({ req, resolve });
          });
        }
        if (nextUploadOverride !== null) {
          const out = nextUploadOverride;
          nextUploadOverride = null;
          return Promise.resolve(out);
        }
        return Promise.resolve({
          ok: true,
          result: {
            sysid: req.sysid ?? 2,
            vehicle_id: req.vehicle_id,
            count: req.items.length,
            commit_after: nextUploadCommitAfterIso(),
          },
        });
      },
      clearMission(req) {
        if (deferClears) {
          return new Promise((resolve) => {
            pendingClears.push({ req, resolve });
          });
        }
        if (nextClearOverride !== null) {
          const out = nextClearOverride;
          nextClearOverride = null;
          return Promise.resolve(out);
        }
        return Promise.resolve({
          ok: true,
          result: {
            sysid: req.sysid ?? 2,
            vehicle_id: req.vehicle_id,
          },
        });
      },
    };

    // Recording 2D canvas spy to assert exact painted polylines, polygons, arcs, and colors on .safety-hud-canvas.
    interface PaintedStroke {
      readonly points: ReadonlyArray<readonly [number, number]>;
      readonly closed: boolean;
      readonly strokeStyle: string;
      readonly lineDash: readonly number[];
      readonly arcs: ReadonlyArray<{
        readonly x: number;
        readonly y: number;
        readonly r: number;
      }>;
    }
    interface PaintedFill {
      readonly fillStyle: string;
      readonly arcs: ReadonlyArray<{
        readonly x: number;
        readonly y: number;
        readonly r: number;
      }>;
    }
    const paintedStrokes: PaintedStroke[] = [];
    const paintedFills: PaintedFill[] = [];
    const createRecording2dCtx = (): CanvasRenderingContext2D => {
      let curPts: Array<readonly [number, number]> = [];
      let curArcs: Array<{ x: number; y: number; r: number }> = [];
      let curClosed = false;
      let curDash: number[] = [];
      const stack: Array<{
        strokeStyle: string;
        fillStyle: string;
        lineDash: number[];
      }> = [];
      const state: Record<string, unknown> = {
        strokeStyle: "#000000",
        fillStyle: "#000000",
        lineWidth: 1,
        globalAlpha: 1,
        font: "12px monospace",
        textAlign: "left",
        textBaseline: "alphabetic",
        save() {
          stack.push({
            strokeStyle: String(state.strokeStyle),
            fillStyle: String(state.fillStyle),
            lineDash: [...curDash],
          });
        },
        restore() {
          const top = stack.pop();
          if (top) {
            state.strokeStyle = top.strokeStyle;
            state.fillStyle = top.fillStyle;
            curDash = top.lineDash;
          }
        },
        clearRect() {
          paintedStrokes.length = 0;
          paintedFills.length = 0;
        },
        setLineDash(d: readonly number[]) {
          curDash = [...d];
        },
        getLineDash() {
          return [...curDash];
        },
        beginPath() {
          curPts = [];
          curArcs = [];
          curClosed = false;
        },
        moveTo(x: number, y: number) {
          curPts.push([x, y]);
        },
        lineTo(x: number, y: number) {
          curPts.push([x, y]);
        },
        closePath() {
          curClosed = true;
        },
        arc(x: number, y: number, r: number) {
          curArcs.push({ x, y, r });
        },
        stroke() {
          paintedStrokes.push({
            points: [...curPts],
            closed: curClosed,
            strokeStyle: String(state.strokeStyle).toLowerCase(),
            lineDash: [...curDash],
            arcs: [...curArcs],
          });
        },
        fill() {
          paintedFills.push({
            fillStyle: String(state.fillStyle).toLowerCase(),
            arcs: [...curArcs],
          });
        },
        measureText(text: string) {
          return { width: text.length * 7 };
        },
      };
      return new Proxy(state, {
        get(target, prop) {
          if (prop in target) {
            return target[prop as string];
          }
          return () => {};
        },
        set(target, prop, val) {
          target[prop as string] = val;
          return true;
        },
      }) as unknown as CanvasRenderingContext2D;
    };

    const recCtx = createRecording2dCtx();
    const noop2dCtx = new Proxy(
      {
        strokeStyle: "#000000",
        fillStyle: "#000000",
        lineWidth: 1,
        globalAlpha: 1,
        font: "12px monospace",
        measureText: (text: string) => ({ width: text.length * 7 }),
      },
      {
        get(target, prop) {
          return prop in target
            ? target[prop as keyof typeof target]
            : () => {};
        },
        set(target, prop, val) {
          (target as Record<string, unknown>)[prop as string] = val;
          return true;
        },
      },
    ) as unknown as CanvasRenderingContext2D;
    const getContextSpy = vi
      .spyOn(HTMLCanvasElement.prototype, "getContext")
      .mockImplementation(function (
        this: HTMLCanvasElement,
        contextId: string,
      ) {
        if (contextId !== "2d") {
          return null;
        }
        return this.classList.contains("safety-hud-canvas")
          ? recCtx
          : noop2dCtx;
      } as typeof HTMLCanvasElement.prototype.getContext);

    const rafHooks: { current: FrameRequestCallback | null } = {
      current: null,
    };
    const rafSpy = vi
      .spyOn(window, "requestAnimationFrame")
      .mockImplementation((cb) => {
        rafHooks.current = cb;
        return 1;
      });
    const cafSpy = vi
      .spyOn(window, "cancelAnimationFrame")
      .mockImplementation(() => {});

    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);
    const sharedController = createActuationController({
      telemetryStore,
      skgStore,
      client: controlClient,
      now: () => clockMs,
    });
    const adapter = new NedGridAdapter({
      widthPx: 640,
      heightPx: 480,
      zoomPxPerM: 4,
    });
    viewportStore.selectEntity(roverBId);

    const canvasApp = mount(TacticalCanvas, {
      target: hostEl,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        adapter,
        actuationController: sharedController,
        controlClient,
        now: () => clockMs,
      },
    });
    const panelHost = document.createElement("div");
    document.body.appendChild(panelHost);
    let panelEntityId = roverBId;
    const mountPanelFor = (entityId: string) =>
      mount(ControlPanel, {
        target: panelHost,
        props: {
          vehicle: skgStore.getCommandableVehicle(entityId)!,
          telemetryStore,
          skgStore,
          controller: sharedController,
          now: () => clockMs,
        },
      });
    let panelApp = mountPanelFor(panelEntityId);
    const switchSelectedPeer = (entityId: string) => {
      viewportStore.selectEntity(entityId);
      unmount(panelApp);
      panelEntityId = entityId;
      panelApp = mountPanelFor(entityId);
      sharedController.reconcileVehicle(
        skgStore.getCommandableVehicle(entityId),
      );
      flushSync();
    };
    const flushMicro = async () => {
      await Promise.resolve();
      await Promise.resolve();
      flushSync();
    };

    try {
      const overlay =
        hostEl.querySelector<HTMLCanvasElement>(".safety-hud-canvas")!;
      vi.spyOn(overlay, "getBoundingClientRect").mockReturnValue({
        left: 0,
        top: 0,
        right: 640,
        bottom: 480,
        width: 640,
        height: 480,
        x: 0,
        y: 0,
        toJSON: () => ({}),
      });
      const paintFrame = () => {
        clockMs += 10;
        rafHooks.current?.(clockMs);
        flushSync();
      };
      const clickCanvasAt = (x: number, y: number) => {
        overlay.dispatchEvent(
          new PointerEvent("pointerdown", {
            button: 0,
            clientX: x,
            clientY: y,
            pointerId: 1,
            bubbles: true,
          }),
        );
        overlay.dispatchEvent(
          new PointerEvent("pointerup", {
            button: 0,
            clientX: x,
            clientY: y,
            pointerId: 1,
            bubbles: true,
          }),
        );
      };

      paintFrame();
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-drawer-toggle"]',
        )!
        .click();
      flushSync();

      // --- Finding 5: 33-corner convex polygon + per-<vkey> Spacing/Heading isolation & candidate invalidation ---
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-draw-area-btn"]',
        )!
        .click();
      flushSync();

      for (let k = 0; k < 33; k += 1) {
        const theta = (k * 2 * Math.PI) / 33;
        clickCanvasAt(320 + Math.cos(theta) * 60, 240 - Math.sin(theta) * 60);
      }
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="mission-draft-summary"]')
          ?.textContent,
      ).toContain("33 corners placed (ready to generate)");

      const spacingEl = hostEl.querySelector<HTMLInputElement>(
        '[data-testid="mission-spacing-input"]',
      )!;
      const headingEl = hostEl.querySelector<HTMLInputElement>(
        '[data-testid="mission-heading-input"]',
      )!;
      spacingEl.value = "12";
      spacingEl.dispatchEvent(new Event("input", { bubbles: true }));
      headingEl.value = "0";
      headingEl.dispatchEvent(new Event("input", { bubbles: true }));
      flushSync();

      // Switch to colliding peer roverA: roverA keeps default 10m / 0deg while roverB preserves 12m / 0deg!
      switchSelectedPeer(roverAId);
      expect(
        hostEl.querySelector<HTMLInputElement>(
          '[data-testid="mission-spacing-input"]',
        )?.value,
      ).toBe("10");
      switchSelectedPeer(roverBId);
      expect(
        hostEl.querySelector<HTMLInputElement>(
          '[data-testid="mission-spacing-input"]',
        )?.value,
      ).toBe("12");

      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-generate-btn"]',
        )!
        .click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="mission-draft-summary"]')
          ?.textContent,
      ).toContain("waypoints staged");
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-upload-btn"]',
        )?.disabled,
      ).toBe(false);

      // Editing Heading 0 -> 90 immediately invalidates the old 0-deg candidate so Upload disables until regenerated!
      const hInput = hostEl.querySelector<HTMLInputElement>(
        '[data-testid="mission-heading-input"]',
      )!;
      hInput.value = "90";
      hInput.dispatchEvent(new Event("input", { bubbles: true }));
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="mission-draft-summary"]')
          ?.textContent,
      ).toContain("33 corners placed (ready to generate)");
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-upload-btn"]',
        )?.disabled,
      ).toBe(true);

      // Regenerate at 90 deg, then verify editing Spacing also invalidates candidate before final 12m @ 90deg generate.
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-generate-btn"]',
        )!
        .click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="mission-draft-summary"]')
          ?.textContent,
      ).toContain("12m @ 90°");
      const sInput = hostEl.querySelector<HTMLInputElement>(
        '[data-testid="mission-spacing-input"]',
      )!;
      sInput.value = "10";
      sInput.dispatchEvent(new Event("input", { bubbles: true }));
      flushSync();
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-upload-btn"]',
        )?.disabled,
      ).toBe(true);
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-generate-btn"]',
        )!
        .click();
      flushSync();

      // --- Finding 3B: Malformed / mismatched wire upload response rejected defense-in-depth ---
      nextUploadOverride = {
        ok: true,
        result: {
          vehicle_id: roverAKey,
          sysid: 2,
          count: 99,
          commit_after: nextUploadCommitAfterIso(),
        },
      };
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      await flushMicro();
      const malformedBanner = hostEl.querySelector<HTMLElement>(
        '[data-testid="mission-error-banner"]',
      );
      expect(malformedBanner?.getAttribute("role")).toBe("alert");
      expect(malformedBanner?.textContent).toContain(
        "Received an unreadable or mismatched mission response from the host",
      );
      expect(malformedBanner?.getAttribute("title")).toContain(
        "malformed_response",
      );
      expect(
        hostEl.querySelector('[data-testid="mission-transfer-status"]')
          ?.textContent,
      ).not.toContain("Uploaded 99 waypoints");
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-start-btn"]',
        )?.disabled,
      ).toBe(true);

      // --- Finding 2A: Confirmed upload survives unchanged no-mission KV snapshot replays at higher kvRevisions ---
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      await flushMicro();
      const uploadedEastboundCount = recordedUploads.at(-1)!.items.length;
      expect(uploadedEastboundCount).toBeGreaterThanOrEqual(4);
      expect(
        hostEl.querySelector('[data-testid="mission-transfer-status"]')
          ?.textContent,
      ).toContain(
        `Uploaded ${uploadedEastboundCount} waypoints (read-back confirmed)`,
      );

      // Replay unchanged no-mission snapshot twice (same missionObservedAt, higher kvRevision):
      // Start MUST stay enabled and TacticalCanvas MUST still paint all committed route legs!
      putRover(
        roverBKey,
        {
          "uxs.mission.state": "no-mission",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 0,
        },
        baseMissionObsIso,
      );
      putRover(
        roverBKey,
        {
          "uxs.mission.state": "no-mission",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 0,
        },
        baseMissionObsIso,
      );
      flushSync();
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-start-btn"]',
        )?.disabled,
      ).toBe(false);

      const countCommittedRemainingLegs = () =>
        paintedStrokes.filter(
          (s) =>
            s.strokeStyle === "#38bdf8" &&
            s.lineDash.length === 0 &&
            s.points.length === 2 &&
            s.arcs.length === 0,
        ).length;
      const countCommittedReachedLegs = () =>
        paintedStrokes.filter(
          (s) =>
            s.strokeStyle === "#818cf8" &&
            s.lineDash.length === 0 &&
            s.points.length === 2 &&
            s.arcs.length === 0,
        ).length;

      paintFrame();
      expect(countCommittedRemainingLegs()).toBe(uploadedEastboundCount - 1);

      // --- Finding 6B: Unmeasured set-current jump & partial-range completion use ONLY measured #46 reachedseq ---
      const activeObsIso = new Date(clockMs + 100).toISOString();
      putRover(
        roverBKey,
        {
          "uxs.mission.state": "active",
          "uxs.mission.seq": 2,
          "uxs.mission.total": uploadedEastboundCount,
        },
        activeObsIso,
      );
      paintFrame();
      expect(countCommittedReachedLegs()).toBe(0);
      expect(countCommittedRemainingLegs()).toBe(uploadedEastboundCount - 1);

      // Partial completion at reachedseq = 1 marks ONLY leg 0 -> 1 (#818cf8), leaving legs 1..N-2 remaining (#38bdf8)!
      const completeObsIso = new Date(clockMs + 200).toISOString();
      putRover(
        roverBKey,
        {
          "uxs.mission.state": "complete",
          "uxs.mission.seq": 1,
          "uxs.mission.total": uploadedEastboundCount,
          "uxs.mission.reachedseq": 1,
        },
        completeObsIso,
      );
      paintFrame();
      expect(countCommittedReachedLegs()).toBe(1);
      expect(countCommittedRemainingLegs()).toBe(uploadedEastboundCount - 2);

      // --- Finding 6A: Offscreen draft/candidate corners & viewport-crossing committed legs preserve exact geometry ---
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-clear-area-btn"]',
        )!
        .click();
      flushSync();
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-draw-area-btn"]',
        )!
        .click();
      flushSync();
      // Place 4 square corners spanning wide enough that panning shifts corners outside [-64, 704] and committed legs cross the viewport.
      clickCanvasAt(40, 140);
      clickCanvasAt(600, 140);
      clickCanvasAt(600, 340);
      clickCanvasAt(40, 340);
      flushSync();
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-generate-btn"]',
        )!
        .click();
      flushSync();
      const wideCandidateCount = recordedUploads.length;
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      await flushMicro();
      expect(recordedUploads.length).toBe(wideCandidateCount + 1);
      const widePlanWps = recordedUploads.at(-1)!.items;
      putRover(
        roverBKey,
        {
          "uxs.mission.state": "not-started",
          "uxs.mission.seq": 0,
          "uxs.mission.total": widePlanWps.length,
        },
        new Date(clockMs + 300).toISOString(),
      );

      // Zoom in 4x so corners & sweep endpoints project to x = -800 and x = +1440 (far outside [-64, 640+64])
      // while horizontal sweep legs cross the entire viewport!
      adapter.setCamera({ zoomPxPerM: 16 });
      paintFrame();

      // Draft polygon stroke (#818cf8, dashed [5,4], closed=true) MUST preserve all 4 vertices (never a 2- or 3-vertex shortcut chord!).
      const draftPolyStrokes = paintedStrokes.filter(
        (s) =>
          s.strokeStyle === "#818cf8" &&
          s.closed &&
          s.lineDash.length === 2 &&
          s.lineDash[0] === 5,
      );
      expect(draftPolyStrokes).toHaveLength(1);
      expect(draftPolyStrokes[0]!.points).toHaveLength(4);

      // Candidate polyline stroke (#a78bfa, dashed [6,4]) MUST connect every staged waypoint without skipping offscreen turnarounds!
      const candStrokes = paintedStrokes.filter(
        (s) =>
          s.strokeStyle === "#a78bfa" &&
          s.lineDash.length === 2 &&
          s.lineDash[0] === 6,
      );
      expect(candStrokes).toHaveLength(1);
      expect(candStrokes[0]!.points.length).toBeGreaterThanOrEqual(4);

      // Committed legs crossing the zoomed viewport (both endpoints outside [-64, 704]) MUST still paint!
      expect(countCommittedRemainingLegs()).toBe(widePlanWps.length - 1);
      adapter.setCamera({ zoomPxPerM: 4 });

      // --- Finding 2B: 504 indeterminate rotated replacement, 504 clear, and incompatible SKG total all purge obsolete route legs ---
      const rotatedInput = hostEl.querySelector<HTMLInputElement>(
        '[data-testid="mission-heading-input"]',
      )!;
      rotatedInput.value = "0";
      rotatedInput.dispatchEvent(new Event("input", { bubbles: true }));
      flushSync();
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-generate-btn"]',
        )!
        .click();
      flushSync();

      nextUploadOverride = {
        ok: false,
        error: {
          code: "mission_commit_unknown",
          message: "final ACK timed out before read-back matched",
          status: 504,
        },
      };
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      await flushMicro();
      paintFrame();
      expect(countCommittedRemainingLegs()).toBe(0);
      expect(
        hostEl.querySelector('[data-testid="mission-transfer-status"]')
          ?.textContent,
      ).toContain("indeterminate");

      // Re-confirm upload, then fail Clear Plan with 504 mission_commit_unknown -> purges committed route legs!
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      await flushMicro();
      paintFrame();
      expect(countCommittedRemainingLegs()).toBeGreaterThan(0);

      nextClearOverride = {
        ok: false,
        error: {
          code: "mission_commit_unknown",
          message: "clear ACK timed out",
          status: 504,
        },
      };
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-clear-btn"]')!
        .click();
      await flushMicro();
      paintFrame();
      expect(countCommittedRemainingLegs()).toBe(0);

      // Re-confirm upload, then emit SKG #42 with incompatible total = 2 (!== uploaded length) -> suppresses mismatched local geometry!
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      await flushMicro();
      paintFrame();
      expect(countCommittedRemainingLegs()).toBeGreaterThan(0);

      putRover(
        roverBKey,
        {
          "uxs.mission.state": "not-started",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 2,
        },
        new Date(clockMs + 400).toISOString(),
      );
      paintFrame();
      expect(countCommittedRemainingLegs()).toBe(0);
      expect(
        hostEl.querySelector('[data-testid="mission-transfer-status"]')
          ?.textContent,
      ).not.toContain("read-back confirmed");

      // --- Finding 3A: Delayed Upload & Clear completions/failures across vehicle delete + re-add in BOTH orders ---
      // Order 1: Delayed Upload #1 -> delete roverB -> re-add roverB -> start delayed Clear #2 -> resolve Upload #1
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-generate-btn"]',
        )!
        .click();
      flushSync();
      deferUploads = true;
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      flushSync();
      expect(pendingUploads).toHaveLength(1);
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-upload-btn"]',
        )?.textContent,
      ).toContain("Uploading…");

      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "delete",
          bucket: "ENTITY_STATES",
          key: roverBId,
          revision: rev++,
        }),
      );
      flushSync();
      putRover(
        roverBKey,
        {
          "uxs.mission.state": "not-started",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 4,
        },
        new Date(clockMs + 500).toISOString(),
      );
      viewportStore.selectEntity(roverBId);
      flushSync();

      deferUploads = false;
      deferClears = true;
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-clear-btn"]')!
        .click();
      flushSync();
      expect(pendingClears).toHaveLength(1);
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-clear-btn"]',
        )?.textContent,
      ).toContain("Clearing…");

      // Stale Upload #1 resolves while Clear #2 is in flight -> MUST NOT overwrite "Clearing…" or stage stale geometry!
      pendingUploads.shift()!.resolve({
        ok: true,
        result: {
          sysid: 2,
          vehicle_id: roverBKey,
          count: recordedUploads.at(-1)!.items.length,
          commit_after: nextUploadCommitAfterIso(),
        },
      });
      await flushMicro();
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-clear-btn"]',
        )?.textContent,
      ).toContain("Clearing…");
      expect(
        hostEl.querySelector('[data-testid="mission-transfer-status"]')
          ?.textContent,
      ).not.toContain("Uploaded");

      pendingClears.shift()!.resolve({
        ok: true,
        result: { sysid: 2, vehicle_id: roverBKey },
      });
      await flushMicro();
      deferClears = false;
      expect(
        hostEl.querySelector('[data-testid="mission-transfer-status"]')
          ?.textContent,
      ).toContain("Vehicle plan cleared (read-back confirmed)");

      // Order 2: Delayed Clear #1 -> delete roverB -> re-add roverB -> stage & start delayed Upload #2 -> fail stale Clear #1
      putRover(
        roverBKey,
        {
          "uxs.mission.state": "not-started",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 4,
        },
        new Date(clockMs + 600).toISOString(),
      );
      flushSync();
      deferClears = true;
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-clear-btn"]')!
        .click();
      flushSync();
      expect(pendingClears).toHaveLength(1);

      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "delete",
          bucket: "ENTITY_STATES",
          key: roverBId,
          revision: rev++,
        }),
      );
      flushSync();
      putRover(
        roverBKey,
        {
          "uxs.mission.state": "no-mission",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 0,
        },
        new Date(clockMs + 700).toISOString(),
      );
      viewportStore.selectEntity(roverBId);
      flushSync();

      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-draw-area-btn"]',
        )!
        .click();
      flushSync();
      clickCanvasAt(260, 180);
      clickCanvasAt(380, 180);
      clickCanvasAt(380, 300);
      clickCanvasAt(260, 300);
      flushSync();
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-generate-btn"]',
        )!
        .click();
      flushSync();

      deferClears = false;
      deferUploads = true;
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      flushSync();
      expect(pendingUploads).toHaveLength(1);
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-upload-btn"]',
        )?.textContent,
      ).toContain("Uploading…");

      // Stale Clear #1 fails with 504 while Upload #2 is in flight -> MUST NOT clear "Uploading…" or surface stale error!
      pendingClears.shift()!.resolve({
        ok: false,
        error: {
          code: "mission_commit_unknown",
          message: "stale clear timeout",
          status: 504,
        },
      });
      await flushMicro();
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-upload-btn"]',
        )?.textContent,
      ).toContain("Uploading…");
      expect(
        hostEl.querySelector('[data-testid="mission-error-banner"]'),
      ).toBeNull();

      pendingUploads.shift()!.resolve({
        ok: true,
        result: {
          sysid: 2,
          vehicle_id: roverBKey,
          count: recordedUploads.at(-1)!.items.length,
          commit_after: nextUploadCommitAfterIso(),
        },
      });
      await flushMicro();
      deferUploads = false;
      expect(
        hostEl.querySelector('[data-testid="mission-transfer-status"]')
          ?.textContent,
      ).toContain("read-back confirmed");

      // --- Finding 1: <vkey>-isolated discrete command gates across MissionPlannerDrawer AND ControlPanel ---
      putRover(
        roverBKey,
        {
          "uxs.mission.state": "active",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 4,
        },
        new Date(clockMs + 800).toISOString(),
      );
      putRover(
        roverAKey,
        {
          "uxs.mission.state": "active",
          "uxs.mission.seq": 1,
          "uxs.mission.total": 4,
        },
        new Date(clockMs + 800).toISOString(),
      );
      switchSelectedPeer(roverBId);

      // (a) Hold Pause HTTP response on roverB (14562), then switch to active roverA (14561):
      //     roverA's Mission Pause AND ControlPanel Hold Position MUST stay enabled!
      deferCommands = true;
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-pause-btn"]')!
        .click();
      flushSync();
      expect(pendingCommands).toHaveLength(1);
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-pause-btn"]',
        )?.disabled,
      ).toBe(true);

      switchSelectedPeer(roverAId);
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-pause-btn"]',
        )?.disabled,
      ).toBe(false);
      expect(
        panelHost.querySelector<HTMLButtonElement>(
          '[data-testid="cmd-hold-position"]',
        )?.disabled,
      ).toBe(false);
      expect(
        panelHost.querySelector<HTMLButtonElement>('[data-testid="cmd-disarm"]')
          ?.disabled,
      ).toBe(false);

      // Settle roverB's pending Pause.
      pendingCommands.shift()!.resolve({
        ok: true,
        result: {
          command_id: "boxbotix.local.robotics.uxs.command.n2p1",
          sysid: 2,
          vehicle_id: roverBKey,
          cmd_id: 193,
          action: "mission-pause",
          phase: "confirmed",
          ack_result: 0,
          detail: "paused",
          issued_ms: clockMs,
        },
      });
      await flushMicro();

      // (b) Put both peers in Ready ("not-started"), hold Start on roverB (14562), then switch to idle roverA (14561):
      //     roverA's Pause stays disabled (no phantom Start from roverB!), and roverA's Start + ControlPanel Hold stay enabled!
      putRover(
        roverBKey,
        {
          "uxs.mission.state": "not-started",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 4,
        },
        new Date(clockMs + 900).toISOString(),
      );
      putRover(
        roverAKey,
        {
          "uxs.mission.state": "not-started",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 4,
        },
        new Date(clockMs + 900).toISOString(),
      );
      switchSelectedPeer(roverBId);
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-start-btn"]')!
        .click();
      flushSync();
      expect(pendingCommands).toHaveLength(1);
      // On roverB itself, stop-exempt Pause IS enabled to supersede roverB's own in-flight Start!
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-pause-btn"]',
        )?.disabled,
      ).toBe(false);

      switchSelectedPeer(roverAId);
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-pause-btn"]',
        )?.disabled,
      ).toBe(true);
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-start-btn"]',
        )?.disabled,
      ).toBe(false);
      expect(
        panelHost.querySelector<HTMLButtonElement>(
          '[data-testid="cmd-hold-position"]',
        )?.disabled,
      ).toBe(false);
      expect(
        panelHost.querySelector<HTMLButtonElement>('[data-testid="cmd-disarm"]')
          ?.disabled,
      ).toBe(false);

      pendingCommands.shift()!.resolve({
        ok: true,
        result: {
          command_id: "boxbotix.local.robotics.uxs.command.n2s1",
          sysid: 2,
          vehicle_id: roverBKey,
          cmd_id: 300,
          action: "mission-start",
          phase: "confirmed",
          ack_result: 0,
          detail: "started",
          issued_ms: clockMs,
        },
      });
      await flushMicro();
      deferCommands = false;
    } finally {
      unmount(panelApp);
      panelHost.remove();
      unmount(canvasApp);
      hostEl.remove();
      getContextSpy.mockRestore();
      rafSpy.mockRestore();
      cafSpy.mockRestore();
      sharedController.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
    }
  });

  // spec: cop-ui / Convex boustrophedon survey generation, 2D SITL mission planning drawer, and live progress overlay
  it("retires prior route confirmation on post-mutation 4xx/2xx/5xx errors and poisoned-target completions while preserving deterministic active-run denials, scopes reached/active markers and Resume to post-upload SKG observations across same and different plan lengths on both sides of HTTP completion, and rejects blank numeric fields", async () => {
    let clockMs = Date.parse("2026-12-30T18:00:00.000Z");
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
    const viewportStore = createViewportStore({ skgStore });
    telemetryStore.connect();
    skgStore.connect();
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();

    const roverKey = "v4-127-0-0-1-p14562-s2";
    const roverId = `boxbotix.local.robotics.uxs.vehicle.${roverKey}`;
    let rev = 1;

    const putRoverMission = (
      missionPredicates: Record<string, unknown>,
      missionObsIso: string,
    ) => {
      const obsIso = new Date(clockMs - 10).toISOString();
      const base = buildVehicleStoredPayload(
        2,
        {
          "uxs.domain.kind": "rover",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "geo.location.latitude": 37.7749,
          "geo.location.longitude": -122.4194,
          "geo.location.altitude": 0,
          ...missionPredicates,
        },
        { vehicleKey: roverKey, observedAt: obsIso },
      );
      const patchedTriples = base.triples.map((t) =>
        t.predicate.startsWith("uxs.mission.")
          ? { ...t, timestamp: missionObsIso }
          : t,
      );
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: base.id,
          revision: rev++,
          payload: { ...base, triples: patchedTriples },
        }),
      );
    };

    const putPoisonedRover = () => {
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "poisoned",
          bucket: "ENTITY_STATES",
          key: roverId,
          revision: rev++,
          error: "corrupt kv record",
        }),
      );
    };

    putRoverMission(
      {
        "uxs.mission.state": "no-mission",
        "uxs.mission.seq": 0,
        "uxs.mission.total": 0,
      },
      new Date(clockMs - 500).toISOString(),
    );
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: rev,
      }),
    );
    ws1Rig.latest.serverMessage(
      JSON.stringify({
        type: "kinematics",
        sysid: 2,
        vehicle_key: roverKey,
        endpoint: "127.0.0.1:14562",
        seq: 1,
        timestamp_ms: clockMs - 5,
        ned: [0, 0, 0],
        vel: [0, 0, 0],
        att: [0, 0, 0],
      }),
    );

    const deferredUploads: Array<{
      readonly req: ControlMissionUploadRequest;
      resolve: (
        resp: Awaited<ReturnType<NonNullable<ControlClient["uploadMission"]>>>,
      ) => void;
    }> = [];
    const deferredClears: Array<{
      readonly req: ControlMissionClearRequest;
      resolve: (
        resp: Awaited<ReturnType<NonNullable<ControlClient["clearMission"]>>>,
      ) => void;
    }> = [];
    let deferUploads = false;
    let deferClears = false;
    let nextUploadResp: Awaited<
      ReturnType<NonNullable<ControlClient["uploadMission"]>>
    > | null = null;
    let nextClearResp: Awaited<
      ReturnType<NonNullable<ControlClient["clearMission"]>>
    > | null = null;
    const uploadedPlans: ControlMissionUploadRequest[] = [];

    let r2CommitClockMs = clockMs;
    const nextR2CommitAfterIso = () => {
      const latestObsMs = skgStore.vehicles.reduce((acc, v) => {
        const obs = Date.parse(v.mission?.missionObservedAt ?? "");
        return Number.isFinite(obs) && obs > acc ? obs : acc;
      }, r2CommitClockMs);
      r2CommitClockMs = latestObsMs + 25;
      return new Date(r2CommitClockMs).toISOString();
    };

    const controlClient: ControlClient = {
      async submitTeleop(req) {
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
      async submitCommand(req) {
        return {
          ok: true,
          result: {
            command_id: `boxbotix.local.robotics.uxs.command.r2c${rev++}`,
            sysid: req.sysid,
            vehicle_id: req.vehicle_id,
            cmd_id: req.action === "mission-start" ? 300 : 193,
            action: req.action,
            phase: "confirmed",
            ack_result: 0,
            detail: "accepted",
            issued_ms: clockMs,
          },
        };
      },
      uploadMission(req) {
        uploadedPlans.push(req);
        if (deferUploads) {
          return new Promise((resolve) => {
            deferredUploads.push({ req, resolve });
          });
        }
        if (nextUploadResp !== null) {
          const out = nextUploadResp;
          nextUploadResp = null;
          return Promise.resolve(out);
        }
        return Promise.resolve({
          ok: true,
          result: {
            sysid: req.sysid ?? 2,
            vehicle_id: req.vehicle_id,
            count: req.items.length,
            commit_after: nextR2CommitAfterIso(),
          },
        });
      },
      clearMission(req) {
        if (deferClears) {
          return new Promise((resolve) => {
            deferredClears.push({ req, resolve });
          });
        }
        if (nextClearResp !== null) {
          const out = nextClearResp;
          nextClearResp = null;
          return Promise.resolve(out);
        }
        return Promise.resolve({
          ok: true,
          result: {
            sysid: req.sysid ?? 2,
            vehicle_id: req.vehicle_id,
          },
        });
      },
    };

    interface PaintedStroke {
      readonly points: ReadonlyArray<readonly [number, number]>;
      readonly strokeStyle: string;
      readonly lineDash: readonly number[];
      readonly arcs: ReadonlyArray<{
        readonly x: number;
        readonly y: number;
        readonly r: number;
      }>;
    }
    const paintedStrokes: PaintedStroke[] = [];
    const createRecording2dCtx = (): CanvasRenderingContext2D => {
      let curPts: Array<readonly [number, number]> = [];
      let curArcs: Array<{ x: number; y: number; r: number }> = [];
      let curDash: number[] = [];
      const stack: Array<{ strokeStyle: string; lineDash: number[] }> = [];
      const state: Record<string, unknown> = {
        strokeStyle: "#000000",
        fillStyle: "#000000",
        lineWidth: 1,
        globalAlpha: 1,
        font: "12px monospace",
        save() {
          stack.push({
            strokeStyle: String(state.strokeStyle),
            lineDash: [...curDash],
          });
        },
        restore() {
          const top = stack.pop();
          if (top) {
            state.strokeStyle = top.strokeStyle;
            curDash = top.lineDash;
          }
        },
        clearRect() {
          paintedStrokes.length = 0;
        },
        setLineDash(d: readonly number[]) {
          curDash = [...d];
        },
        getLineDash() {
          return [...curDash];
        },
        beginPath() {
          curPts = [];
          curArcs = [];
        },
        moveTo(x: number, y: number) {
          curPts.push([x, y]);
        },
        lineTo(x: number, y: number) {
          curPts.push([x, y]);
        },
        arc(x: number, y: number, r: number) {
          curArcs.push({ x, y, r });
        },
        stroke() {
          paintedStrokes.push({
            points: [...curPts],
            strokeStyle: String(state.strokeStyle).toLowerCase(),
            lineDash: [...curDash],
            arcs: [...curArcs],
          });
        },
        measureText(text: string) {
          return { width: text.length * 7 };
        },
      };
      return new Proxy(state, {
        get(target, prop) {
          return prop in target ? target[prop as string] : () => {};
        },
        set(target, prop, val) {
          target[prop as string] = val;
          return true;
        },
      }) as unknown as CanvasRenderingContext2D;
    };

    const recCtx = createRecording2dCtx();
    const noop2dCtx = new Proxy(
      {
        strokeStyle: "#000000",
        fillStyle: "#000000",
        lineWidth: 1,
        globalAlpha: 1,
        font: "12px monospace",
        measureText: (text: string) => ({ width: text.length * 7 }),
      },
      {
        get(target, prop) {
          return prop in target
            ? target[prop as keyof typeof target]
            : () => {};
        },
        set(target, prop, val) {
          (target as Record<string, unknown>)[prop as string] = val;
          return true;
        },
      },
    ) as unknown as CanvasRenderingContext2D;
    const getContextSpy = vi
      .spyOn(HTMLCanvasElement.prototype, "getContext")
      .mockImplementation(function (
        this: HTMLCanvasElement,
        contextId: string,
      ) {
        if (contextId !== "2d") {
          return null;
        }
        return this.classList.contains("safety-hud-canvas")
          ? recCtx
          : noop2dCtx;
      } as typeof HTMLCanvasElement.prototype.getContext);
    const rafHooks: { current: FrameRequestCallback | null } = {
      current: null,
    };
    const rafSpy = vi
      .spyOn(window, "requestAnimationFrame")
      .mockImplementation((cb) => {
        rafHooks.current = cb;
        return 1;
      });
    const cafSpy = vi
      .spyOn(window, "cancelAnimationFrame")
      .mockImplementation(() => {});

    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);
    const controller = createActuationController({
      telemetryStore,
      skgStore,
      client: controlClient,
      now: () => clockMs,
    });
    const adapter = new NedGridAdapter({
      widthPx: 640,
      heightPx: 480,
      zoomPxPerM: 4,
    });
    viewportStore.selectEntity(roverId);

    const canvasApp = mount(TacticalCanvas, {
      target: hostEl,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        adapter,
        actuationController: controller,
        controlClient,
        now: () => clockMs,
      },
    });
    flushSync();

    try {
      const overlay =
        hostEl.querySelector<HTMLCanvasElement>(".safety-hud-canvas")!;
      vi.spyOn(overlay, "getBoundingClientRect").mockReturnValue({
        left: 0,
        top: 0,
        right: 640,
        bottom: 480,
        width: 640,
        height: 480,
        x: 0,
        y: 0,
        toJSON: () => ({}),
      });
      const paintFrame = () => {
        clockMs += 10;
        rafHooks.current?.(clockMs);
        flushSync();
      };
      const flushMicro = async () => {
        await Promise.resolve();
        await Promise.resolve();
        flushSync();
      };
      const clickCanvasAt = (x: number, y: number) => {
        overlay.dispatchEvent(
          new PointerEvent("pointerdown", {
            button: 0,
            clientX: x,
            clientY: y,
            pointerId: 1,
            bubbles: true,
          }),
        );
        overlay.dispatchEvent(
          new PointerEvent("pointerup", {
            button: 0,
            clientX: x,
            clientY: y,
            pointerId: 1,
            bubbles: true,
          }),
        );
      };
      const setField = (testId: string, val: string) => {
        const el = hostEl.querySelector<HTMLInputElement>(
          `[data-testid="${testId}"]`,
        )!;
        el.value = val;
        el.dispatchEvent(new Event("input", { bubbles: true }));
        flushSync();
      };
      const countRemainingLegs = () =>
        paintedStrokes.filter(
          (s) =>
            s.strokeStyle === "#38bdf8" &&
            s.lineDash.length === 0 &&
            s.points.length === 2 &&
            s.arcs.length === 0,
        ).length;
      const countReachedLegs = () =>
        paintedStrokes.filter(
          (s) =>
            s.strokeStyle === "#818cf8" &&
            s.lineDash.length === 0 &&
            s.points.length === 2 &&
            s.arcs.length === 0,
        ).length;
      const countActiveTargetRings = () =>
        paintedStrokes.filter(
          (s) =>
            s.strokeStyle === "#a78bfa" &&
            s.lineDash.length === 0 &&
            s.arcs.length === 1 &&
            s.arcs[0]!.r === 8,
        ).length;

      paintFrame();
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-drawer-toggle"]',
        )!
        .click();
      flushSync();

      // Draw a 58m x 58m square (232px x 232px at 4 px/m: 204..436, 124..356 -> 6 tracks = 12 waypoints at 10m spacing, 20 tracks = 40 waypoints at 3m spacing).
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-draw-area-btn"]',
        )!
        .click();
      flushSync();
      clickCanvasAt(204, 124);
      clickCanvasAt(436, 124);
      clickCanvasAt(436, 356);
      clickCanvasAt(204, 356);
      flushSync();

      // --- Non-blocking cleanup check: clearing Heading or Spacing rejects generation instead of silently coercing "" -> 0 ---
      setField("mission-spacing-input", "10");
      setField("mission-heading-input", "90");
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-generate-btn"]',
        )!
        .click();
      flushSync();
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-upload-btn"]',
        )?.disabled,
      ).toBe(false);

      setField("mission-heading-input", "");
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-upload-btn"]',
        )?.disabled,
      ).toBe(true);
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-generate-btn"]',
        )!
        .click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="mission-error-banner"]')
          ?.textContent,
      ).toContain("required numeric values");
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-upload-btn"]',
        )?.disabled,
      ).toBe(true);

      setField("mission-heading-input", "90");
      setField("mission-spacing-input", "   ");
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-generate-btn"]',
        )!
        .click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="mission-error-banner"]')
          ?.textContent,
      ).toContain("required numeric values");
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-upload-btn"]',
        )?.disabled,
      ).toBe(true);

      // --- Finding 1A: Post-mutation 4xx/2xx/5xx errors on equal-count replacement Upload AND Clear retire old legs & confirmation ---
      const stageAndConfirm90Deg12Wps = async () => {
        setField("mission-spacing-input", "10");
        setField("mission-heading-input", "90");
        hostEl
          .querySelector<HTMLButtonElement>(
            '[data-testid="mission-generate-btn"]',
          )!
          .click();
        flushSync();
        hostEl
          .querySelector<HTMLButtonElement>(
            '[data-testid="mission-upload-btn"]',
          )!
          .click();
        await flushMicro();
        const count = uploadedPlans.at(-1)!.items.length;
        expect(count).toBe(12);
        paintFrame();
        expect(countRemainingLegs()).toBe(11);
        expect(
          hostEl.querySelector('[data-testid="mission-transfer-status"]')
            ?.textContent,
        ).toContain("Uploaded 12 waypoints (read-back confirmed)");
      };

      const postMutationErrors: ReadonlyArray<{
        readonly code: string;
        readonly status: number;
        readonly message: string;
      }> = [
        {
          code: "vehicle_link_lost",
          status: 409,
          message: "link lost during read-back",
        },
        {
          code: "authority_preempted",
          status: 409,
          message: "CRSF override during read-back",
        },
        {
          code: "supervisory_link_tier",
          status: 403,
          message: "tier downgraded during read-back",
        },
        {
          code: "vehicle_peer_changed",
          status: 409,
          message: "pinned peer changed during read-back",
        },
        {
          code: "vehicle_not_admitted",
          status: 404,
          message: "session evicted during read-back",
        },
        {
          code: "signing_holdoff_active",
          status: 409,
          message: "signing warmup restarted during read-back",
        },
        {
          code: "clock_sync_unlocked",
          status: 409,
          message: "clock unlocked during read-back",
        },
        {
          code: "http_200",
          status: 200,
          message: "Control request failed (200)",
        },
        {
          code: "transport_unavailable",
          status: 503,
          message: "udp send failed",
        },
      ];

      for (const errCase of postMutationErrors) {
        // (i) Replacement upload 90 deg -> 270 deg (same 12 waypoints) failing with errCase MUST purge all 11 old legs!
        await stageAndConfirm90Deg12Wps();
        setField("mission-heading-input", "270");
        hostEl
          .querySelector<HTMLButtonElement>(
            '[data-testid="mission-generate-btn"]',
          )!
          .click();
        flushSync();
        nextUploadResp = { ok: false, error: errCase };
        hostEl
          .querySelector<HTMLButtonElement>(
            '[data-testid="mission-upload-btn"]',
          )!
          .click();
        await flushMicro();
        paintFrame();
        expect(countRemainingLegs()).toBe(0);
        expect(
          hostEl.querySelector('[data-testid="mission-transfer-status"]')
            ?.textContent,
        ).not.toContain("read-back confirmed");

        // (ii) Clear Plan failing with errCase MUST likewise purge all 11 old legs!
        await stageAndConfirm90Deg12Wps();
        nextClearResp = { ok: false, error: errCase };
        hostEl
          .querySelector<HTMLButtonElement>(
            '[data-testid="mission-clear-btn"]',
          )!
          .click();
        await flushMicro();
        paintFrame();
        expect(countRemainingLegs()).toBe(0);
        expect(
          hostEl.querySelector('[data-testid="mission-transfer-status"]')
            ?.textContent,
        ).not.toContain("read-back confirmed");
      }

      // Deterministic non-mutating active-run denial (409 mission_denied) on both replacement Upload and Clear MUST preserve the 11 old legs!
      await stageAndConfirm90Deg12Wps();
      setField("mission-heading-input", "270");
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-generate-btn"]',
        )!
        .click();
      flushSync();
      nextUploadResp = {
        ok: false,
        error: {
          code: "mission_denied",
          status: 409,
          message: "MAV_MISSION_DENIED",
        },
      };
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      await flushMicro();
      paintFrame();
      expect(countRemainingLegs()).toBe(11);
      expect(
        hostEl.querySelector('[data-testid="mission-transfer-status"]')
          ?.textContent,
      ).toContain("Uploaded 12 waypoints (read-back confirmed)");

      nextClearResp = {
        ok: false,
        error: {
          code: "mission_denied",
          status: 409,
          message: "MAV_MISSION_DENIED",
        },
      };
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-clear-btn"]')!
        .click();
      await flushMicro();
      paintFrame();
      expect(countRemainingLegs()).toBe(11);
      expect(
        hostEl.querySelector('[data-testid="mission-transfer-status"]')
          ?.textContent,
      ).toContain("Uploaded 12 waypoints (read-back confirmed)");

      // --- Finding 1B: Poisoned -> recovered history during in-flight replacement Upload AND in-flight Clear ---
      // (i) Replacement upload settles with 504 while poisoned, then healthy 12-item snapshot recovers -> old 11 legs MUST NOT return!
      setField("mission-heading-input", "270");
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-generate-btn"]',
        )!
        .click();
      flushSync();
      deferUploads = true;
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      flushSync();
      expect(deferredUploads).toHaveLength(1);

      putPoisonedRover();
      flushSync();
      expect(skgStore.getCommandableVehicle(roverId)).toBeNull();
      expect(skgStore.vehicles.some((v) => v.id === roverId)).toBe(true);

      deferredUploads.shift()!.resolve({
        ok: false,
        error: {
          code: "mission_commit_unknown",
          status: 504,
          message: "timed out while poisoned",
        },
      });
      await flushMicro();
      deferUploads = false;

      // Restore healthy 12-item snapshot: prior confirmation and 11 legs MUST remain retired!
      putRoverMission(
        {
          "uxs.mission.state": "not-started",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 12,
        },
        new Date(clockMs + 100).toISOString(),
      );
      paintFrame();
      expect(countRemainingLegs()).toBe(0);
      expect(
        hostEl.querySelector('[data-testid="mission-transfer-status"]')
          ?.textContent,
      ).not.toContain("read-back confirmed");

      // (ii) Clear settles with 504 while poisoned, then healthy 12-item snapshot recovers -> old 11 legs MUST NOT return!
      await stageAndConfirm90Deg12Wps();
      deferClears = true;
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-clear-btn"]')!
        .click();
      flushSync();
      expect(deferredClears).toHaveLength(1);

      putPoisonedRover();
      flushSync();
      deferredClears.shift()!.resolve({
        ok: false,
        error: {
          code: "mission_commit_unknown",
          status: 504,
          message: "clear timed out while poisoned",
        },
      });
      await flushMicro();
      deferClears = false;

      putRoverMission(
        {
          "uxs.mission.state": "not-started",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 12,
        },
        new Date(clockMs + 200).toISOString(),
      );
      paintFrame();
      expect(countRemainingLegs()).toBe(0);
      expect(
        hostEl.querySelector('[data-testid="mission-transfer-status"]')
          ?.textContent,
      ).not.toContain("read-back confirmed");

      // --- Finding 2: Scope reached/active markers and Resume to post-upload SKG observations across same (40) & different (12) lengths ---
      // Spacing = 3m on 60m box => 20 tracks = 40 waypoints; Spacing = 10m => 6 tracks = 12 waypoints!
      for (const stalePriorState of ["paused", "complete"] as const) {
        for (const [nextSpacing, expectedCount] of [
          ["3", 40], // same length as stale total=40!
          ["10", 12], // different length from stale total=40!
        ] as const) {
          const staleObsIso = new Date(clockMs + 500).toISOString();
          putRoverMission(
            {
              "uxs.mission.state": stalePriorState,
              "uxs.mission.seq": 1,
              "uxs.mission.total": 40,
              "uxs.mission.reachedseq": 1,
            },
            staleObsIso,
          );
          flushSync();

          // Timing A: Confirm replacement route BEFORE next #42 arrives on WS #2.
          setField("mission-spacing-input", nextSpacing);
          setField("mission-heading-input", "0");
          hostEl
            .querySelector<HTMLButtonElement>(
              '[data-testid="mission-generate-btn"]',
            )!
            .click();
          flushSync();
          hostEl
            .querySelector<HTMLButtonElement>(
              '[data-testid="mission-upload-btn"]',
            )!
            .click();
          await flushMicro();
          expect(uploadedPlans.at(-1)!.items).toHaveLength(expectedCount);

          paintFrame();
          // Fresh replacement geometry MUST draw all expectedCount - 1 legs as remaining (#38bdf8),
          // with ZERO reached legs (#818cf8), ZERO active target rings, and Resume DISABLED!
          expect(countRemainingLegs()).toBe(expectedCount - 1);
          expect(countReachedLegs()).toBe(0);
          expect(countActiveTargetRings()).toBe(0);
          expect(
            hostEl.querySelector<HTMLButtonElement>(
              '[data-testid="mission-resume-btn"]',
            )?.disabled,
          ).toBe(true);
          expect(
            hostEl.querySelector<HTMLButtonElement>(
              '[data-testid="mission-start-btn"]',
            )?.disabled,
          ).toBe(false);

          // Now deliver fresh #42 Ready (not-started, seq: 0, total: expectedCount):
          // clears stale Paused/Complete, keeps 0 reached legs, disables Resume, and paints active target ring on WP 1!
          const readyObsIso = new Date(clockMs + 600).toISOString();
          putRoverMission(
            {
              "uxs.mission.state": "not-started",
              "uxs.mission.seq": 0,
              "uxs.mission.total": expectedCount,
            },
            readyObsIso,
          );
          paintFrame();
          expect(countRemainingLegs()).toBe(expectedCount - 1);
          expect(countReachedLegs()).toBe(0);
          expect(countActiveTargetRings()).toBe(1);
          expect(
            hostEl.querySelector<HTMLButtonElement>(
              '[data-testid="mission-resume-btn"]',
            )?.disabled,
          ).toBe(true);

          // Subsequent measured #46 arrival (reachedseq = 1) restores reached leg 0 -> 1!
          const activeReachedIso = new Date(clockMs + 700).toISOString();
          putRoverMission(
            {
              "uxs.mission.state": "active",
              "uxs.mission.seq": 2,
              "uxs.mission.total": expectedCount,
              "uxs.mission.reachedseq": 1,
            },
            activeReachedIso,
          );
          paintFrame();
          expect(countReachedLegs()).toBe(1);
          expect(countRemainingLegs()).toBe(expectedCount - 2);
          // Stop control Pause remains enabled whenever SKG reports active!
          expect(
            hostEl.querySelector<HTMLButtonElement>(
              '[data-testid="mission-pause-btn"]',
            )?.disabled,
          ).toBe(false);

          // Timing B: Compatible #42 Ready (and measured progress) arrives DURING read-back BEFORE HTTP upload completion!
          const preReadbackObsIso = new Date(clockMs + 800).toISOString();
          putRoverMission(
            {
              "uxs.mission.state": stalePriorState,
              "uxs.mission.seq": 1,
              "uxs.mission.total": 40,
              "uxs.mission.reachedseq": 1,
            },
            preReadbackObsIso,
          );
          flushSync();

          setField("mission-spacing-input", nextSpacing);
          setField("mission-heading-input", "180");
          hostEl
            .querySelector<HTMLButtonElement>(
              '[data-testid="mission-generate-btn"]',
            )!
            .click();
          flushSync();

          deferUploads = true;
          hostEl
            .querySelector<HTMLButtonElement>(
              '[data-testid="mission-upload-btn"]',
            )!
            .click();
          flushSync();
          expect(deferredUploads).toHaveLength(1);

          // Compatible new observation arrives over WS #2 WHILE uploadMission is still in read-back!
          const commitAfterDuringReadback = new Date(
            clockMs + 850,
          ).toISOString();
          const duringReadbackObsIso = new Date(clockMs + 900).toISOString();
          putRoverMission(
            {
              "uxs.mission.state": "not-started",
              "uxs.mission.seq": 0,
              "uxs.mission.total": expectedCount,
            },
            duringReadbackObsIso,
          );
          flushSync();

          deferredUploads.shift()!.resolve({
            ok: true,
            result: {
              sysid: 2,
              vehicle_id: roverKey,
              count: expectedCount,
              commit_after: commitAfterDuringReadback,
            },
          });
          await flushMicro();
          deferUploads = false;

          paintFrame();
          // Compatible update during read-back MUST count immediately (WP 1 active target ring painted, 0 stale reached legs)!
          expect(countRemainingLegs()).toBe(expectedCount - 1);
          expect(countReachedLegs()).toBe(0);
          expect(countActiveTargetRings()).toBe(1);
        }
      }
    } finally {
      unmount(canvasApp);
      hostEl.remove();
      getContextSpy.mockRestore();
      rafSpy.mockRestore();
      cafSpy.mockRestore();
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
    }
  });

  // spec: cop-ui / Convex boustrophedon survey generation, 2D SITL mission planning drawer, and live progress overlay
  it("fences all 16 delayed old-plan transition histories via commit_after while attributing coalesced Ready->Active and unchanged Ready->Start->Active and dropping confirmed routes on fresh no-mission or mismatched total", async () => {
    let clockMs = Date.parse("2026-12-30T19:00:00.000Z");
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
    const viewportStore = createViewportStore({ skgStore });
    telemetryStore.connect();
    skgStore.connect();
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();

    const roverKey = "v4-127-0-0-1-p14562-s2";
    const roverId = `boxbotix.local.robotics.uxs.vehicle.${roverKey}`;
    let rev = 1;

    const putRoverMission = (
      missionPredicates: Record<string, unknown>,
      missionObsIso: string,
      reachedObsIso = missionObsIso,
    ) => {
      const obsIso = new Date(clockMs - 5).toISOString();
      const base = buildVehicleStoredPayload(
        2,
        {
          "uxs.domain.kind": "rover",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "teleop-velocity",
          "geo.location.latitude": 37.7749,
          "geo.location.longitude": -122.4194,
          "geo.location.altitude": 0,
          ...missionPredicates,
        },
        { vehicleKey: roverKey, observedAt: obsIso },
      );
      const patchedTriples = base.triples.map((t) => {
        if (t.predicate === "uxs.mission.reachedseq") {
          return { ...t, timestamp: reachedObsIso };
        }
        if (t.predicate.startsWith("uxs.mission.")) {
          return { ...t, timestamp: missionObsIso };
        }
        return t;
      });
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: base.id,
          revision: rev++,
          payload: { ...base, triples: patchedTriples },
        }),
      );
    };

    putRoverMission(
      {
        "uxs.mission.state": "no-mission",
        "uxs.mission.seq": 0,
        "uxs.mission.total": 65535,
      },
      new Date(clockMs - 500).toISOString(),
    );
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: rev,
      }),
    );
    ws1Rig.latest.serverMessage(
      JSON.stringify({
        type: "kinematics",
        sysid: 2,
        vehicle_key: roverKey,
        endpoint: "127.0.0.1:14562",
        seq: 1,
        timestamp_ms: clockMs - 5,
        ned: [0, 0, 0],
        vel: [0, 0, 0],
        att: [0, 0, 0],
      }),
    );

    const deferredUploads: Array<{
      readonly req: ControlMissionUploadRequest;
      resolve: (
        resp: Awaited<ReturnType<NonNullable<ControlClient["uploadMission"]>>>,
      ) => void;
    }> = [];
    let deferUploads = false;
    let nextCommitAfterIso = new Date(clockMs).toISOString();

    const controlClient: ControlClient = {
      async submitTeleop(req) {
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
      async submitCommand(req) {
        return {
          ok: true,
          result: {
            command_id: `boxbotix.local.robotics.uxs.command.r3c${rev++}`,
            sysid: req.sysid,
            vehicle_id: req.vehicle_id,
            cmd_id: req.action === "mission-start" ? 300 : 193,
            action: req.action,
            phase: "confirmed",
            ack_result: 0,
            detail: "accepted",
            issued_ms: clockMs,
          },
        };
      },
      uploadMission(req) {
        if (deferUploads) {
          return new Promise((resolve) => {
            deferredUploads.push({ req, resolve });
          });
        }
        return Promise.resolve({
          ok: true,
          result: {
            sysid: req.sysid ?? 2,
            vehicle_id: req.vehicle_id,
            count: req.items.length,
            commit_after: nextCommitAfterIso,
          },
        });
      },
      async clearMission(req) {
        return {
          ok: true,
          result: {
            sysid: req.sysid ?? 2,
            vehicle_id: req.vehicle_id,
          },
        };
      },
    };

    interface PaintedStroke {
      readonly points: ReadonlyArray<readonly [number, number]>;
      readonly strokeStyle: string;
      readonly lineDash: readonly number[];
      readonly arcs: ReadonlyArray<{
        readonly x: number;
        readonly y: number;
        readonly r: number;
      }>;
    }
    const paintedStrokes: PaintedStroke[] = [];
    const createRecording2dCtx = (): CanvasRenderingContext2D => {
      let curPts: Array<readonly [number, number]> = [];
      let curArcs: Array<{ x: number; y: number; r: number }> = [];
      let curDash: number[] = [];
      const stack: Array<{ strokeStyle: string; lineDash: number[] }> = [];
      const state: Record<string, unknown> = {
        strokeStyle: "#000000",
        fillStyle: "#000000",
        lineWidth: 1,
        font: "12px monospace",
        globalAlpha: 1,
        save() {
          stack.push({
            strokeStyle: String(state.strokeStyle),
            lineDash: [...curDash],
          });
        },
        restore() {
          const top = stack.pop();
          if (top) {
            state.strokeStyle = top.strokeStyle;
            curDash = top.lineDash;
          }
        },
        clearRect() {
          paintedStrokes.length = 0;
        },
        setLineDash(segments: readonly number[]) {
          curDash = [...segments];
        },
        getLineDash() {
          return [...curDash];
        },
        beginPath() {
          curPts = [];
          curArcs = [];
        },
        moveTo(x: number, y: number) {
          curPts.push([x, y]);
        },
        lineTo(x: number, y: number) {
          curPts.push([x, y]);
        },
        arc(x: number, y: number, r: number) {
          curArcs.push({ x, y, r });
        },
        stroke() {
          paintedStrokes.push({
            points: [...curPts],
            strokeStyle: String(state.strokeStyle).toLowerCase(),
            lineDash: [...curDash],
            arcs: [...curArcs],
          });
        },
        measureText(t: string) {
          return { width: t.length * 7 };
        },
      };
      return new Proxy(state, {
        get(target, prop) {
          return prop in target ? target[prop as string] : () => {};
        },
        set(target, prop, val) {
          target[prop as string] = val;
          return true;
        },
      }) as unknown as CanvasRenderingContext2D;
    };

    const origGetContext = HTMLCanvasElement.prototype.getContext;
    const getContextSpy = vi
      .spyOn(HTMLCanvasElement.prototype, "getContext")
      .mockImplementation(function (
        this: HTMLCanvasElement,
        contextId: string,
        options?: unknown,
      ) {
        if (
          contextId === "2d" &&
          this.classList.contains("safety-hud-canvas")
        ) {
          return createRecording2dCtx();
        }
        return origGetContext.call(
          this,
          contextId as never,
          options as never,
        ) as never;
      });

    const rafHooks: { current: FrameRequestCallback | null } = {
      current: null,
    };
    const rafSpy = vi
      .spyOn(window, "requestAnimationFrame")
      .mockImplementation((cb) => {
        rafHooks.current = cb;
        return 1;
      });
    const cafSpy = vi
      .spyOn(window, "cancelAnimationFrame")
      .mockImplementation(() => {});

    const hostEl = document.createElement("div");
    Object.defineProperty(hostEl, "clientWidth", { value: 640 });
    Object.defineProperty(hostEl, "clientHeight", { value: 480 });
    document.body.appendChild(hostEl);

    const adapter = new NedGridAdapter({
      widthPx: 640,
      heightPx: 480,
      centerNed: [0, 0],
      zoomPxPerM: 4,
    });
    const controller = createActuationController({
      telemetryStore,
      skgStore,
      client: controlClient,
      now: () => clockMs,
    });
    viewportStore.selectEntity(roverId);

    const canvasApp = mount(TacticalCanvas, {
      target: hostEl,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        adapter,
        actuationController: controller,
        controlClient,
        now: () => clockMs,
      },
    });
    flushSync();

    const flushMicro = async () => {
      await Promise.resolve();
      await Promise.resolve();
      flushSync();
    };
    const paintFrame = () => {
      paintedStrokes.length = 0;
      rafHooks.current?.((clockMs += 10));
      flushSync();
    };
    const countRemainingLegs = () =>
      paintedStrokes.filter(
        (s) =>
          s.strokeStyle === "#38bdf8" &&
          s.lineDash.length === 0 &&
          s.points.length === 2 &&
          s.arcs.length === 0,
      ).length;
    const countReachedLegs = () =>
      paintedStrokes.filter(
        (s) =>
          s.strokeStyle === "#818cf8" &&
          s.lineDash.length === 0 &&
          s.points.length === 2 &&
          s.arcs.length === 0,
      ).length;
    const countActiveTargetRings = () =>
      paintedStrokes.filter(
        (s) =>
          s.strokeStyle === "#a78bfa" &&
          s.lineDash.length === 0 &&
          s.arcs.some((a) => a.r === 8),
      ).length;

    try {
      const overlay =
        hostEl.querySelector<HTMLCanvasElement>(".safety-hud-canvas")!;
      vi.spyOn(overlay, "getBoundingClientRect").mockReturnValue({
        left: 0,
        top: 0,
        right: 640,
        bottom: 480,
        width: 640,
        height: 480,
        x: 0,
        y: 0,
        toJSON: () => ({}),
      });
      paintFrame();

      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-drawer-toggle"]',
        )!
        .click();
      flushSync();

      const clickCanvasAt = (x: number, y: number) => {
        overlay.dispatchEvent(
          new PointerEvent("pointerdown", {
            button: 0,
            clientX: x,
            clientY: y,
            pointerId: 1,
            bubbles: true,
          }),
        );
        overlay.dispatchEvent(
          new PointerEvent("pointerup", {
            button: 0,
            clientX: x,
            clientY: y,
            pointerId: 1,
            bubbles: true,
          }),
        );
      };

      // Place a 58m x 58m square (204..436 at 4 px/m => 12 waypoints at 10m spacing, 40 waypoints at 3m spacing).
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-draw-area-btn"]',
        )!
        .click();
      flushSync();
      clickCanvasAt(204, 124);
      clickCanvasAt(436, 124);
      clickCanvasAt(436, 356);
      clickCanvasAt(204, 356);
      flushSync();

      const setField = (testId: string, val: string) => {
        const el = hostEl.querySelector<HTMLInputElement>(
          `[data-testid="${testId}"]`,
        )!;
        el.value = val;
        el.dispatchEvent(new Event("input", { bubbles: true }));
      };

      // 1. All 16 reviewer histories:
      //    4 delayed old-plan transitions (Paused, Complete, #46 reached-only, Clear no-mission)
      //    x 2 count combinations (12 -> 12 equal count, 12 -> 40 different count)
      //    x 2 delivery timings (during read-back before HTTP completion, immediately after HTTP completion).
      type DelayedOldTransition =
        "paused" | "complete" | "reached-only-46" | "clear-no-mission";
      const delayedTransitions: readonly DelayedOldTransition[] = [
        "paused",
        "complete",
        "reached-only-46",
        "clear-no-mission",
      ];
      const countCombos = [
        { spacing: "10", expectedCount: 12 },
        { spacing: "3", expectedCount: 40 },
      ] as const;
      const deliveryTimings = [
        "before-http-completion",
        "after-http-completion",
      ] as const;

      let stepEpochMs = Date.parse("2026-12-30T19:05:00.000Z");
      let headingToggle = 0;

      for (const oldKind of delayedTransitions) {
        for (const { spacing, expectedCount } of countCombos) {
          for (const timing of deliveryTimings) {
            stepEpochMs += 10_000;
            clockMs = stepEpochMs;
            // Exercise old < commit_after <= Ready strictly INSIDE ONE MILLISECOND (.679),
            // plus true nanosecond equality (Ready === commit_after) on complete + before-http-completion!
            const baseSecPrefix = new Date(stepEpochMs)
              .toISOString()
              .replace(/\.\d{3}Z$/, "");
            const initialPlanObsIso = `${baseSecPrefix}.679050Z`;
            const delayedOldPlanObsIso = `${baseSecPrefix}.679178Z`;
            const commitAfterNano = `${baseSecPrefix}.679697Z`;
            const eventualReadyObsIso =
              oldKind === "complete" && timing === "before-http-completion"
                ? commitAfterNano
                : `${baseSecPrefix}.679736Z`;

            // Seed initial 12-item state at Upload start (prior plan active at seq=1, reachedseq=0).
            putRoverMission(
              {
                "uxs.mission.state": "active",
                "uxs.mission.seq": 1,
                "uxs.mission.total": 12,
                "uxs.mission.reachedseq": 0,
              },
              initialPlanObsIso,
            );
            flushSync();

            const deliverDelayedOldPlanTransition = () => {
              switch (oldKind) {
                case "paused":
                  putRoverMission(
                    {
                      "uxs.mission.state": "paused",
                      "uxs.mission.seq": 2,
                      "uxs.mission.total": 12,
                      "uxs.mission.reachedseq": 1,
                    },
                    delayedOldPlanObsIso,
                  );
                  break;
                case "complete":
                  putRoverMission(
                    {
                      "uxs.mission.state": "complete",
                      "uxs.mission.seq": 11,
                      "uxs.mission.total": 12,
                      "uxs.mission.reachedseq": 11,
                    },
                    delayedOldPlanObsIso,
                  );
                  break;
                case "reached-only-46":
                  // Tracker.applyMissionItemReached advances uxs.mission.reachedseq's timestamp
                  // while uxs.mission.{state,seq,total} keep the old plan's #42 timestamp (< commit_after).
                  putRoverMission(
                    {
                      "uxs.mission.state": "active",
                      "uxs.mission.seq": 1,
                      "uxs.mission.total": 12,
                      "uxs.mission.reachedseq": 3,
                    },
                    initialPlanObsIso,
                    `${baseSecPrefix}.679710Z`,
                  );
                  break;
                case "clear-no-mission":
                  putRoverMission(
                    {
                      "uxs.mission.state": "no-mission",
                      "uxs.mission.seq": 0,
                      "uxs.mission.total": 65535,
                    },
                    delayedOldPlanObsIso,
                  );
                  break;
              }
              flushSync();
            };

            headingToggle = headingToggle === 0 ? 90 : 0;
            setField("mission-spacing-input", spacing);
            setField("mission-heading-input", String(headingToggle));
            hostEl
              .querySelector<HTMLButtonElement>(
                '[data-testid="mission-generate-btn"]',
              )!
              .click();
            flushSync();

            if (timing === "before-http-completion") {
              deferUploads = true;
              hostEl
                .querySelector<HTMLButtonElement>(
                  '[data-testid="mission-upload-btn"]',
                )!
                .click();
              flushSync();
              expect(deferredUploads).toHaveLength(1);

              // Delayed old-plan transition arrives over WS #2 DURING read-back before HTTP 200!
              deliverDelayedOldPlanTransition();

              deferredUploads.shift()!.resolve({
                ok: true,
                result: {
                  sysid: 2,
                  vehicle_id: roverKey,
                  count: expectedCount,
                  commit_after: commitAfterNano,
                },
              });
              await flushMicro();
              deferUploads = false;
            } else {
              nextCommitAfterIso = commitAfterNano;
              hostEl
                .querySelector<HTMLButtonElement>(
                  '[data-testid="mission-upload-btn"]',
                )!
                .click();
              await flushMicro();

              // Delayed old-plan transition arrives over WS #2 AFTER HTTP 200 before new Ready!
              deliverDelayedOldPlanTransition();
            }

            // Interim assertions: confirmed route is retained, zero reached/active markers, Resume disabled, Start enabled!
            paintFrame();
            expect(
              hostEl.querySelector('[data-testid="mission-transfer-status"]')
                ?.textContent,
            ).toContain(
              `Uploaded ${expectedCount} waypoints (read-back confirmed)`,
            );
            expect(countRemainingLegs()).toBe(expectedCount - 1);
            expect(countReachedLegs()).toBe(0);
            expect(countActiveTargetRings()).toBe(0);
            expect(
              hostEl.querySelector('[data-testid="mission-reached-progress"]')
                ?.textContent,
            ).toBe("None");
            expect(
              hostEl.querySelector<HTMLButtonElement>(
                '[data-testid="mission-resume-btn"]',
              )?.disabled,
            ).toBe(true);
            expect(
              hostEl.querySelector<HTMLButtonElement>(
                '[data-testid="mission-start-btn"]',
              )?.disabled,
            ).toBe(false);

            // Eventual fresh #42 Ready arrives: route STILL renders and attributes WP 1 active target ring with 0 reached legs!
            putRoverMission(
              {
                "uxs.mission.state": "not-started",
                "uxs.mission.seq": 0,
                "uxs.mission.total": expectedCount,
              },
              eventualReadyObsIso,
            );
            paintFrame();
            expect(
              hostEl.querySelector('[data-testid="mission-transfer-status"]')
                ?.textContent,
            ).toContain(
              `Uploaded ${expectedCount} waypoints (read-back confirmed)`,
            );
            expect(countRemainingLegs()).toBe(expectedCount - 1);
            expect(countReachedLegs()).toBe(0);
            expect(countActiveTargetRings()).toBe(1);
            expect(
              hostEl.querySelector('[data-testid="mission-reached-progress"]')
                ?.textContent,
            ).toBe("None");
            expect(
              hostEl.querySelector<HTMLButtonElement>(
                '[data-testid="mission-resume-btn"]',
              )?.disabled,
            ).toBe(true);
            expect(
              hostEl.querySelector<HTMLButtonElement>(
                '[data-testid="mission-start-btn"]',
              )?.disabled,
            ).toBe(false);
          }
        }
      }

      // 2. Ready coalesced into fresh Active (SKG 4 Hz flush skips Ready and delivers fresh Active directly):
      stepEpochMs += 10_000;
      clockMs = stepEpochMs;
      nextCommitAfterIso = new Date(stepEpochMs).toISOString();
      setField("mission-spacing-input", "10");
      setField("mission-heading-input", "45");
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-generate-btn"]',
        )!
        .click();
      flushSync();
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      await flushMicro();
      const coalescedCount = 12;
      // Wait: 45 deg on 58m square has diagonal ~82m => 8 tracks = 16 waypoints; read actual uploaded count from transfer status!
      const statusAfter45 =
        hostEl.querySelector('[data-testid="mission-transfer-status"]')
          ?.textContent ?? "";
      const countMatch = /Uploaded (\d+) waypoints/.exec(statusAfter45);
      const actual45Count = Number(countMatch?.[1] ?? coalescedCount);
      expect(actual45Count).toBeGreaterThan(0);

      putRoverMission(
        {
          "uxs.mission.state": "active",
          "uxs.mission.seq": 2,
          "uxs.mission.total": actual45Count,
          "uxs.mission.reachedseq": 1,
        },
        new Date(stepEpochMs + 50).toISOString(),
      );
      paintFrame();
      expect(countReachedLegs()).toBe(1);
      expect(countRemainingLegs()).toBe(actual45Count - 2);
      expect(countActiveTargetRings()).toBe(1);
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-start-btn"]',
        )?.disabled,
      ).toBe(true);
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-pause-btn"]',
        )?.disabled,
      ).toBe(false);

      // 3. Unchanged equal-count Ready (not-started, seq=0, total=12, missionObservedAt < commit_after)
      //    followed by Start -> fresh Active (missionObservedAt >= commit_after) attributes progress!
      stepEpochMs += 10_000;
      clockMs = stepEpochMs;
      const priorReadyIso = new Date(stepEpochMs - 300).toISOString();
      putRoverMission(
        {
          "uxs.mission.state": "not-started",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 12,
        },
        priorReadyIso,
      );
      flushSync();

      nextCommitAfterIso = new Date(stepEpochMs).toISOString();
      setField("mission-spacing-input", "10");
      setField("mission-heading-input", "90");
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-generate-btn"]',
        )!
        .click();
      flushSync();
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      await flushMicro();

      // Equal-count Ready replaced identical Ready so missionObservedAt did not advance (stays not fresh):
      // route is kept (11 remaining legs, 0 active rings) and Start is enabled!
      paintFrame();
      expect(countRemainingLegs()).toBe(11);
      expect(countReachedLegs()).toBe(0);
      expect(countActiveTargetRings()).toBe(0);
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-start-btn"]',
        )?.disabled,
      ).toBe(false);

      // Operator clicks Start -> vehicle emits fresh Active (missionObservedAt >= commit_after): progress attributes!
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-start-btn"]')!
        .click();
      await flushMicro();
      putRoverMission(
        {
          "uxs.mission.state": "active",
          "uxs.mission.seq": 2,
          "uxs.mission.total": 12,
          "uxs.mission.reachedseq": 1,
        },
        new Date(stepEpochMs + 80).toISOString(),
      );
      paintFrame();
      expect(countReachedLegs()).toBe(1);
      expect(countRemainingLegs()).toBe(10);
      expect(countActiveTargetRings()).toBe(1);

      // 4. Fresh state="unknown" keeps the route and withholds progress;
      //    fresh "no-mission" and fresh mismatched total each drop the confirmed route!
      stepEpochMs += 10_000;
      clockMs = stepEpochMs;
      nextCommitAfterIso = new Date(stepEpochMs).toISOString();
      setField("mission-spacing-input", "10");
      setField("mission-heading-input", "0");
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-generate-btn"]',
        )!
        .click();
      flushSync();
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      await flushMicro();

      // (a) Fresh "unknown" state: keeps confirmed route, withholds progress & Resume!
      putRoverMission(
        {
          "uxs.mission.state": "unknown",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 0,
        },
        new Date(stepEpochMs + 40).toISOString(),
      );
      paintFrame();
      expect(countRemainingLegs()).toBe(11);
      expect(countReachedLegs()).toBe(0);
      expect(countActiveTargetRings()).toBe(0);
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-resume-btn"]',
        )?.disabled,
      ).toBe(true);

      // (b) Fresh "no-mission" (missionObservedAt >= commit_after): drops confirmed route immediately!
      putRoverMission(
        {
          "uxs.mission.state": "no-mission",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 65535,
        },
        new Date(stepEpochMs + 90).toISOString(),
      );
      paintFrame();
      expect(countRemainingLegs()).toBe(0);
      expect(
        hostEl.querySelector('[data-testid="mission-transfer-status"]')
          ?.textContent,
      ).not.toContain("read-back confirmed");

      // (c) Re-upload 12-waypoint plan, then deliver fresh mismatched total (total=4 !== 12): drops confirmed route!
      stepEpochMs += 10_000;
      clockMs = stepEpochMs;
      nextCommitAfterIso = new Date(stepEpochMs).toISOString();
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      await flushMicro();
      paintFrame();
      expect(countRemainingLegs()).toBe(11);

      putRoverMission(
        {
          "uxs.mission.state": "not-started",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 4,
        },
        new Date(stepEpochMs + 60).toISOString(),
      );
      paintFrame();
      expect(countRemainingLegs()).toBe(0);
      expect(
        hostEl.querySelector('[data-testid="mission-transfer-status"]')
          ?.textContent,
      ).not.toContain("read-back confirmed");

      // 5. Round-4 Finding 1 & Finding 2 direct loopback replays:
      //    (a) Exact captured 4-item Complete (.516645Z) -> replacement (.516909Z) -> Ready (.516957Z) inside .516 ms
      //        plus 12-item Clear (.679178Z) -> replacement (.679697Z) -> Ready (.679736Z) inside .679 ms:
      for (const delivery of ["during-readback", "after-http"] as const) {
        setField("mission-spacing-input", "10");
        setField("mission-heading-input", "0");
        hostEl
          .querySelector<HTMLButtonElement>(
            '[data-testid="mission-generate-btn"]',
          )!
          .click();
        flushSync();

        const oldComplete4Iso = "2026-12-31T00:35:58.516645Z";
        const commit516Iso = "2026-12-31T00:35:58.516909Z";
        const ready516Iso = "2026-12-31T00:35:58.516957Z";

        if (delivery === "during-readback") {
          deferUploads = true;
          hostEl
            .querySelector<HTMLButtonElement>(
              '[data-testid="mission-upload-btn"]',
            )!
            .click();
          flushSync();
          putRoverMission(
            {
              "uxs.mission.state": "complete",
              "uxs.mission.seq": 3,
              "uxs.mission.total": 4,
              "uxs.mission.reachedseq": 3,
            },
            oldComplete4Iso,
          );
          flushSync();
          deferredUploads.shift()!.resolve({
            ok: true,
            result: {
              sysid: 2,
              vehicle_id: roverKey,
              count: 12,
              commit_after: commit516Iso,
            },
          });
          await flushMicro();
          deferUploads = false;
        } else {
          nextCommitAfterIso = commit516Iso;
          hostEl
            .querySelector<HTMLButtonElement>(
              '[data-testid="mission-upload-btn"]',
            )!
            .click();
          await flushMicro();
          putRoverMission(
            {
              "uxs.mission.state": "complete",
              "uxs.mission.seq": 3,
              "uxs.mission.total": 4,
              "uxs.mission.reachedseq": 3,
            },
            oldComplete4Iso,
          );
          flushSync();
        }

        paintFrame();
        expect(countRemainingLegs()).toBe(11);
        expect(countReachedLegs()).toBe(0);
        expect(
          hostEl.querySelector('[data-testid="mission-reached-progress"]')
            ?.textContent,
        ).toBe("None");

        putRoverMission(
          {
            "uxs.mission.state": "not-started",
            "uxs.mission.seq": 0,
            "uxs.mission.total": 12,
          },
          ready516Iso,
        );
        paintFrame();
        expect(countRemainingLegs()).toBe(11);
        expect(countReachedLegs()).toBe(0);
        expect(countActiveTargetRings()).toBe(1);
      }

      //    (b) Finding 2: Paused at seq=2, reachedseq=1 (.088574Z, and same-ms .105120Z) -> upload 12-item route
      //        (commit_after=.105560Z) -> drop Ready #42 -> Start -> fresh Active seq=0 (.109313Z) while reachedseq=1
      //        remains at .088574Z / .105120Z: canvas paints 0 reached legs, drawer Last Reached shows "None" while
      //        targeting WP 1 / 12, Pause remains enabled, and subsequent fresh #46 arrival (>= commit_after, including
      //        exact boundary equality .105560Z and .250000Z) attributes reached progress!
      for (const staleReachedIso of [
        "2026-12-31T00:36:46.088574Z",
        "2026-12-31T00:36:46.105120Z",
      ]) {
        const pausedObsIso = "2026-12-31T00:36:46.090000Z";
        const replacementCommitIso = "2026-12-31T00:36:46.105560Z";
        const freshActiveIso = "2026-12-31T00:36:46.109313Z";

        putRoverMission(
          {
            "uxs.mission.state": "paused",
            "uxs.mission.seq": 2,
            "uxs.mission.total": 12,
            "uxs.mission.reachedseq": 1,
          },
          pausedObsIso,
          staleReachedIso,
        );
        flushSync();

        setField("mission-spacing-input", "10");
        setField("mission-heading-input", "90");
        hostEl
          .querySelector<HTMLButtonElement>(
            '[data-testid="mission-generate-btn"]',
          )!
          .click();
        flushSync();

        nextCommitAfterIso = replacementCommitIso;
        hostEl
          .querySelector<HTMLButtonElement>(
            '[data-testid="mission-upload-btn"]',
          )!
          .click();
        await flushMicro();

        // Replacement Ready #42 was dropped on UDP; Start produces fresh Active seq=0 (.109313Z)
        // while Tracker retains un-reset reachedseq=1 from staleReachedIso (< commit_after)!
        putRoverMission(
          {
            "uxs.mission.state": "active",
            "uxs.mission.seq": 0,
            "uxs.mission.total": 12,
            "uxs.mission.reachedseq": 1,
          },
          freshActiveIso,
          staleReachedIso,
        );
        paintFrame();

        expect(countRemainingLegs()).toBe(11);
        expect(countReachedLegs()).toBe(0);
        expect(countActiveTargetRings()).toBe(1);
        expect(
          hostEl.querySelector('[data-testid="mission-state-label"]')
            ?.textContent,
        ).toBe("Active");
        expect(
          hostEl.querySelector('[data-testid="mission-waypoint-progress"]')
            ?.textContent,
        ).toContain("WP 1 / 12");
        expect(
          hostEl.querySelector('[data-testid="mission-reached-progress"]')
            ?.textContent,
        ).toBe("None");
        // Stop control Pause MUST remain independent of reached attribution!
        expect(
          hostEl.querySelector<HTMLButtonElement>(
            '[data-testid="mission-pause-btn"]',
          )?.disabled,
        ).toBe(false);

        // Fresh #46 arrival at exact commit_after boundary (.105560Z, reachedseq=0, seq=1) attributes Last Reached = WP 1:
        putRoverMission(
          {
            "uxs.mission.state": "active",
            "uxs.mission.seq": 1,
            "uxs.mission.total": 12,
            "uxs.mission.reachedseq": 0,
          },
          freshActiveIso,
          replacementCommitIso,
        );
        paintFrame();
        expect(
          hostEl.querySelector('[data-testid="mission-reached-progress"]')
            ?.textContent,
        ).toBe("WP 1");
        expect(countReachedLegs()).toBe(0);
        expect(countActiveTargetRings()).toBe(1);

        // Fresh #46 arrival at WP 2 (.250000Z, reachedseq=1, seq=2) paints 1 reached leg and updates Last Reached = WP 2:
        putRoverMission(
          {
            "uxs.mission.state": "active",
            "uxs.mission.seq": 2,
            "uxs.mission.total": 12,
            "uxs.mission.reachedseq": 1,
          },
          "2026-12-31T00:36:46.250000Z",
          "2026-12-31T00:36:46.250000Z",
        );
        paintFrame();
        expect(countReachedLegs()).toBe(1);
        expect(countRemainingLegs()).toBe(10);
        expect(countActiveTargetRings()).toBe(1);
        expect(
          hostEl.querySelector('[data-testid="mission-reached-progress"]')
            ?.textContent,
        ).toBe("WP 2");
      }
    } finally {
      unmount(canvasApp);
      hostEl.remove();
      getContextSpy.mockRestore();
      rafSpy.mockRestore();
      cafSpy.mockRestore();
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
    }
  });

  // spec: cop-ui / Three-step sans/mono typography, control-role grammar, WCAG 2.2 AA Dark and Daylight themes, target sizing, and single-task narrow layout
  // spec: cop-ui / Convex boustrophedon survey generation, 2D SITL mission planning drawer, and live progress overlay
  it("leads Vehicle toolbar with Mission while keeping Fleet order and single-row focus scroll, preserves MissionPlannerDrawer inputs and in-flight transfer notices across map -> video -> map, and keeps Draw Area and active Pause in view without moving page scroll (#180)", async () => {
    let clockMs = Date.parse("2026-12-31T18:00:00.000Z");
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
    const viewportStore = createViewportStore({ skgStore });
    telemetryStore.connect();
    skgStore.connect();
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();

    const roverKey = "v4-127-0-0-1-p14562-s2";
    const roverId = `boxbotix.local.robotics.uxs.vehicle.${roverKey}`;
    let rev = 1;
    const putRover = (missionPredicates: Record<string, unknown>) => {
      const obsIso = new Date(clockMs - 5).toISOString();
      const base = buildVehicleStoredPayload(
        2,
        {
          "uxs.domain.kind": "rover",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.authority.state": "companion-teleop",
          "uxs.mode.companion": "autonomous-velocity",
          "geo.location.latitude": 37.7749,
          "geo.location.longitude": -122.4194,
          "geo.location.altitude": 0,
          ...missionPredicates,
        },
        { vehicleKey: roverKey, observedAt: obsIso },
      );
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: base.id,
          revision: rev++,
          payload: base,
        }),
      );
    };

    putRover({
      "uxs.mission.state": "not-started",
      "uxs.mission.seq": 0,
      "uxs.mission.total": 4,
    });
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: rev,
      }),
    );

    const deferredClears: Array<{
      readonly req: ControlMissionClearRequest;
      resolve: (
        resp: Awaited<ReturnType<NonNullable<ControlClient["clearMission"]>>>,
      ) => void;
    }> = [];

    const controlClient: ControlClient = {
      async submitTeleop(req) {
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
      async submitCommand(req) {
        return {
          ok: true,
          result: {
            command_id: `boxbotix.local.robotics.uxs.command.r180-${rev++}`,
            sysid: req.sysid,
            vehicle_id: req.vehicle_id,
            cmd_id: req.action === "mission-start" ? 300 : 193,
            action: req.action,
            phase: "confirmed",
            ack_result: 0,
            detail: "accepted",
            issued_ms: clockMs,
          },
        };
      },
      async uploadMission(req) {
        return {
          ok: true,
          result: {
            sysid: req.sysid ?? 2,
            vehicle_id: req.vehicle_id,
            count: req.items.length,
            commit_after: new Date(clockMs).toISOString(),
          },
        };
      },
      clearMission(req) {
        return new Promise((resolve) => {
          deferredClears.push({ req, resolve });
        });
      },
    };

    const origSrcObjectDesc = Object.getOwnPropertyDescriptor(
      HTMLMediaElement.prototype,
      "srcObject",
    );
    const assignedSrcMap = new WeakMap<HTMLMediaElement, unknown>();
    Object.defineProperty(HTMLMediaElement.prototype, "srcObject", {
      configurable: true,
      get(this: HTMLMediaElement) {
        return assignedSrcMap.get(this) ?? null;
      },
      set(this: HTMLMediaElement, v: unknown) {
        assignedSrcMap.set(this, v);
      },
    });
    const syntheticStream = { id: "whep-rover-2" } as unknown as MediaStream;
    const videoStore: VideoStreamStore = {
      status: "live",
      hasConfiguredStream: true,
      mediaStream: syntheticStream,
      setSurfaceActive() {},
      reconcileSelection() {},
      pause() {},
      resume() {},
      dispose() {},
    };

    const scrollIntoViewCalls: HTMLElement[] = [];
    const origScrollIntoView = HTMLElement.prototype.scrollIntoView;
    HTMLElement.prototype.scrollIntoView = function (this: HTMLElement) {
      scrollIntoViewCalls.push(this);
    };

    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);
    viewportStore.selectEntity(roverId);
    const shellApp = mount(WorkspaceShell, {
      target: hostEl,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        videoStore,
        controlClient,
        now: () => clockMs,
      },
    });
    flushSync();

    const flushMicro = async () => {
      await Promise.resolve();
      await Promise.resolve();
      flushSync();
    };

    try {
      // (a) Fleet (CopWorkspace) keeps Show fleet first and omits Mission; Vehicle (PilotWorkspace) puts Mission first and keeps native single-row focus scroll on Draw and Copilot.
      const fleetToolbarBtns = Array.from(
        hostEl.querySelectorAll<HTMLButtonElement>(
          ".viewport-toolbar-row button.chip",
        ),
      );
      expect(fleetToolbarBtns[0]?.getAttribute("data-testid")).toBe(
        "show-fleet-btn",
      );
      expect(
        hostEl.querySelector('[data-testid="mission-drawer-toggle"]'),
      ).toBeNull();

      viewportStore.setWorkspace("pilot");
      flushSync();
      // Live WHEP starts PilotWorkspace in video surface mode; switch to Show Map.
      const surfaceToggle = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="pilot-surface-toggle"]',
      )!;
      expect(surfaceToggle.textContent?.trim()).toBe("Show Map");
      surfaceToggle.click();
      flushSync();

      const vehicleToolbarBtns = Array.from(
        hostEl.querySelectorAll<HTMLButtonElement>(
          ".viewport-toolbar-row button.chip",
        ),
      );
      expect(vehicleToolbarBtns[0]?.getAttribute("data-testid")).toBe(
        "mission-drawer-toggle",
      );
      expect(vehicleToolbarBtns[1]?.getAttribute("data-testid")).toBe(
        "show-fleet-btn",
      );

      scrollIntoViewCalls.length = 0;
      const drawToggle = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="whiteboard-drawer-toggle"]',
      )!;
      const copilotToggle = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="copilot-drawer-toggle"]',
      )!;
      drawToggle.dispatchEvent(new FocusEvent("focusin", { bubbles: true }));
      copilotToggle.dispatchEvent(new FocusEvent("focusin", { bubbles: true }));
      expect(scrollIntoViewCalls).toEqual([drawToggle, copilotToggle]);

      // (b) Sibling close/drawer paths and map -> video -> map round trip cancel active missionDrawActive
      // while controller-scoped MissionPlannerDrawer preserves edited Spacing/Heading and completes in-flight clearMission with its resulting notice intact.
      expect(
        hostEl
          .querySelector('[data-testid="tactical-viewport"]')
          ?.getAttribute("data-origin-anchored"),
      ).toBe("true");
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-drawer-toggle"]',
        )!
        .click();
      flushSync();

      const armDrawAreaAndVerify = () => {
        const btn = hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-draw-area-btn"]',
        )!;
        expect(btn.disabled).toBe(false);
        btn.click();
        flushSync();
        expect(btn.getAttribute("aria-pressed")).toBe("true");
        expect(
          hostEl
            .querySelector('[data-testid="mission-drawer"]')
            ?.getAttribute("data-draw-active"),
        ).toBe("true");
      };

      // Sibling drawer open (Layers & View) cancels active Draw Area.
      armDrawAreaAndVerify();
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="layers-view-toggle"]')!
        .click();
      flushSync();
      expect(hostEl.querySelector('[data-testid="mission-drawer"]')).toBeNull();
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-drawer-toggle"]',
        )!
        .click();
      flushSync();
      expect(
        hostEl
          .querySelector('[data-testid="mission-draw-area-btn"]')
          ?.getAttribute("aria-pressed"),
      ).toBe("false");

      // Explicit Close cancels active Draw Area.
      armDrawAreaAndVerify();
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-drawer-close"]',
        )!
        .click();
      flushSync();
      expect(hostEl.querySelector('[data-testid="mission-drawer"]')).toBeNull();
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-drawer-toggle"]',
        )!
        .click();
      flushSync();
      expect(
        hostEl
          .querySelector('[data-testid="mission-draw-area-btn"]')
          ?.getAttribute("aria-pressed"),
      ).toBe("false");

      // Re-arm Draw Area before map -> video -> map round trip.
      armDrawAreaAndVerify();

      const spacingInput = hostEl.querySelector<HTMLInputElement>(
        '[data-testid="mission-spacing-input"]',
      )!;
      const headingInput = hostEl.querySelector<HTMLInputElement>(
        '[data-testid="mission-heading-input"]',
      )!;
      spacingInput.value = "14.5";
      spacingInput.dispatchEvent(new Event("input", { bubbles: true }));
      headingInput.value = "65";
      headingInput.dispatchEvent(new Event("input", { bubbles: true }));
      flushSync();

      // Start an in-flight Clear Plan transfer while Draw Area is still pressed before switching to Show Video.
      const clearPlanBtn = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="mission-clear-btn"]',
      )!;
      expect(clearPlanBtn.disabled).toBe(false);
      clearPlanBtn.click();
      flushSync();
      expect(deferredClears).toHaveLength(1);
      expect(clearPlanBtn.textContent?.trim()).toBe("Clearing…");
      expect(
        hostEl
          .querySelector('[data-testid="mission-draw-area-btn"]')
          ?.getAttribute("aria-pressed"),
      ).toBe("true");

      // Switch to Show Video (videoPrimary = true): drawer hides and toggle hides, but component stays mounted and cancels missionDrawActive!
      surfaceToggle.click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="pilot-video-element"]'),
      ).not.toBeNull();
      expect(hostEl.querySelector('[data-testid="mission-drawer"]')).toBeNull();
      expect(
        hostEl.querySelector('[data-testid="mission-drawer-toggle"]'),
      ).toBeNull();

      // Resolve the pending transfer while in Show Video, then switch back to Show Map.
      deferredClears[0]!.resolve({
        ok: true,
        result: { sysid: 2, vehicle_id: roverKey },
      });
      putRover({
        "uxs.mission.state": "no-mission",
        "uxs.mission.seq": 0,
        "uxs.mission.total": 65535,
      });
      await flushMicro();

      surfaceToggle.click();
      flushSync();
      const restoredDrawer = hostEl.querySelector<HTMLElement>(
        '[data-testid="mission-drawer"]',
      );
      expect(restoredDrawer).not.toBeNull();
      expect(restoredDrawer?.getAttribute("data-draw-active")).toBe("false");
      expect(
        hostEl
          .querySelector('[data-testid="mission-draw-area-btn"]')
          ?.getAttribute("aria-pressed"),
      ).toBe("false");
      expect(
        hostEl.querySelector<HTMLInputElement>(
          '[data-testid="mission-spacing-input"]',
        )?.value,
      ).toBe("14.5");
      expect(
        hostEl.querySelector<HTMLInputElement>(
          '[data-testid="mission-heading-input"]',
        )?.value,
      ).toBe("65");
      expect(
        hostEl
          .querySelector('[data-testid="mission-transfer-status"]')
          ?.textContent?.trim(),
      ).toBe("Vehicle plan cleared (read-back confirmed)");
    } finally {
      unmount(shellApp);
      hostEl.remove();
      HTMLElement.prototype.scrollIntoView = origScrollIntoView;
      if (origSrcObjectDesc) {
        Object.defineProperty(
          HTMLMediaElement.prototype,
          "srcObject",
          origSrcObjectDesc,
        );
      }
    }

    // (c) Execution-first DOM ordering (origin notice inside survey section) + compact drawing entry keeps Draw Area in view with page stationary, and active Pause stays in view across origin loss and entering Draw Area while active.
    putRover({
      "uxs.mission.state": "active",
      "uxs.mission.seq": 1,
      "uxs.mission.total": 6,
    });
    const sharedController = createActuationController({
      telemetryStore,
      skgStore,
      client: controlClient,
      now: () => clockMs,
    });

    const unanchoredHost = document.createElement("div");
    document.body.appendChild(unanchoredHost);
    const unanchoredApp = mount(MissionPlannerDrawer, {
      target: unanchoredHost,
      props: {
        open: true,
        drawerId: "reachability-180-unanchored-drawer",
        selectedEntity: skgStore.getEntity(roverId),
        telemetryStore,
        skgStore,
        actuationController: sharedController,
        controlClient,
        originAnchored: false,
        drawActive: false,
        draftVertices: [],
        candidateWaypoints: [],
        candidateMeta: null,
        committedWaypoints: null,
        onToggleDraw: () => {},
        onClearDraft: () => {},
        onStageCandidate: () => {},
        onCommittedUpdate: () => {},
        onClose: () => {},
        now: () => clockMs,
      },
    });
    flushSync();

    try {
      const unanchoredDrawer = unanchoredHost.querySelector<HTMLDivElement>(
        '[data-testid="mission-drawer"]',
      )!;
      const progressCard = unanchoredHost.querySelector<HTMLElement>(
        '[data-testid="mission-progress-card"]',
      )!;
      const unanchoredPauseBtn =
        unanchoredHost.querySelector<HTMLButtonElement>(
          '[data-testid="mission-pause-btn"]',
        )!;
      const originNotice = unanchoredHost.querySelector<HTMLElement>(
        '[data-testid="mission-origin-reason"]',
      )!;
      const unanchoredDrawBtn = unanchoredHost.querySelector<HTMLButtonElement>(
        '[data-testid="mission-draw-area-btn"]',
      )!;
      const unanchoredExecSection = unanchoredPauseBtn.closest<HTMLDivElement>(
        ".ms-execution-section",
      )!;

      // Execution precedes origin notice and survey controls even when originAnchored is false.
      expect(
        Boolean(
          progressCard.compareDocumentPosition(unanchoredPauseBtn) &
          Node.DOCUMENT_POSITION_FOLLOWING,
        ),
      ).toBe(true);
      expect(
        Boolean(
          unanchoredPauseBtn.compareDocumentPosition(originNotice) &
          Node.DOCUMENT_POSITION_FOLLOWING,
        ),
      ).toBe(true);
      expect(
        Boolean(
          originNotice.compareDocumentPosition(unanchoredDrawBtn) &
          Node.DOCUMENT_POSITION_FOLLOWING,
        ),
      ).toBe(true);
      expect(unanchoredPauseBtn.disabled).toBe(false);
      expect(unanchoredDrawBtn.disabled).toBe(true);
      expect(unanchoredDrawer.classList.contains("pause-pinned")).toBe(true);
      expect(unanchoredExecSection.classList.contains("sticky-active")).toBe(
        true,
      );
    } finally {
      unmount(unanchoredApp);
      unanchoredHost.remove();
    }

    const canvasHost = document.createElement("div");
    Object.defineProperty(canvasHost, "clientWidth", { value: 374 });
    Object.defineProperty(canvasHost, "clientHeight", { value: 360 });
    document.body.appendChild(canvasHost);
    const adapter = new NedGridAdapter({
      widthPx: 374,
      heightPx: 360,
      centerNed: [0, 0],
      zoomPxPerM: 4,
    });
    const scrollToSpy = vi
      .spyOn(window, "scrollTo")
      .mockImplementation(() => {});
    const scrollBySpy = vi
      .spyOn(window, "scrollBy")
      .mockImplementation(() => {});
    const canvasApp = mount(TacticalCanvas, {
      target: canvasHost,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        adapter,
        actuationController: sharedController,
        controlClient,
        now: () => clockMs,
      },
    });
    flushSync();

    try {
      canvasHost
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-drawer-toggle"]',
        )!
        .click();
      flushSync();

      const drawerEl = canvasHost.querySelector<HTMLDivElement>(
        '[data-testid="mission-drawer"]',
      )!;
      const closeBtn = canvasHost.querySelector<HTMLButtonElement>(
        '[data-testid="mission-drawer-close"]',
      )!;
      const liveProgressCard = canvasHost.querySelector<HTMLElement>(
        '[data-testid="mission-progress-card"]',
      )!;
      const pauseBtn = canvasHost.querySelector<HTMLButtonElement>(
        '[data-testid="mission-pause-btn"]',
      )!;
      const drawAreaBtn = canvasHost.querySelector<HTMLButtonElement>(
        '[data-testid="mission-draw-area-btn"]',
      )!;
      const execSection = pauseBtn.closest<HTMLDivElement>(
        ".ms-execution-section",
      )!;
      expect(drawAreaBtn.disabled).toBe(false);

      // Simulate 390x844 touch compact drawer layout (132px drawer height while pause-pinned & draw-active, 52px top+bottom sticky execution section, closeBtn at 6..50, drawAreaBtn at natural offset 210..254).
      let currentDrawerHeight = 190;
      Object.defineProperty(drawerEl, "clientHeight", {
        configurable: true,
        get: () => currentDrawerHeight,
      });
      Object.defineProperty(execSection, "offsetHeight", {
        configurable: true,
        get: () => 52,
      });
      const makeRect = (top: number, height: number): DOMRect =>
        ({
          top,
          bottom: top + height,
          left: 6,
          right: 368,
          width: 362,
          height,
          x: 6,
          y: top,
          toJSON: () => ({}),
        }) as DOMRect;
      vi.spyOn(drawerEl, "getBoundingClientRect").mockImplementation(() =>
        makeRect(300, currentDrawerHeight),
      );
      vi.spyOn(closeBtn, "getBoundingClientRect").mockImplementation(() =>
        makeRect(300 + 6 - drawerEl.scrollTop, 44),
      );
      vi.spyOn(liveProgressCard, "getBoundingClientRect").mockImplementation(
        () => makeRect(300 + 58 - drawerEl.scrollTop, 54),
      );
      vi.spyOn(pauseBtn, "getBoundingClientRect").mockImplementation(() => {
        const naturalTop = 300 + 116 - drawerEl.scrollTop;
        const maxStickyTop = 300 + currentDrawerHeight - 48;
        const top = execSection.classList.contains("sticky-active")
          ? Math.min(maxStickyTop, Math.max(304, naturalTop))
          : naturalTop;
        return makeRect(top, 44);
      });
      vi.spyOn(drawAreaBtn, "getBoundingClientRect").mockImplementation(() =>
        makeRect(300 + 210 - drawerEl.scrollTop, 44),
      );

      // At scrollTop = 0 while Active, Pause is immediately in view inside drawerEl.
      expect(pauseBtn.getBoundingClientRect().top).toBeGreaterThanOrEqual(
        drawerEl.getBoundingClientRect().top,
      );
      expect(pauseBtn.getBoundingClientRect().bottom).toBeLessThanOrEqual(
        drawerEl.getBoundingClientRect().bottom,
      );

      // Enter Draw Area while Active from scrollTop = 0 (below fold) AND from scrollTop = 200 (occluded under the 52px sticky Pause bar): both keep Pause and Draw Area simultaneously unobstructed in view with page scroll stationary!
      currentDrawerHeight = 132;
      drawAreaBtn.click();
      flushSync();
      await flushMicro();

      expect(drawerEl.classList.contains("draw-active")).toBe(true);
      let dr = drawerEl.getBoundingClientRect();
      let pr = pauseBtn.getBoundingClientRect();
      let dbr = drawAreaBtn.getBoundingClientRect();
      expect(pr.top).toBeGreaterThanOrEqual(dr.top);
      expect(pr.bottom).toBeLessThanOrEqual(dr.bottom);
      expect(dbr.top).toBeGreaterThanOrEqual(dr.top + 52);
      expect(dbr.bottom).toBeLessThanOrEqual(dr.bottom);

      // While remaining in compact draw-active (132px), check top (scrollTop = 0), middle (scrollTop = 60), and bottom (scrollTop = 200):
      // Pause remains inside [dr.top, dr.bottom] across all scroll positions, and at scrollTop = 0 Close sits unobstructed above bottom-clamped Pause!
      for (const pos of [0, 60, 200] as const) {
        drawerEl.scrollTop = pos;
        dr = drawerEl.getBoundingClientRect();
        pr = pauseBtn.getBoundingClientRect();
        expect(pr.top).toBeGreaterThanOrEqual(dr.top);
        expect(pr.bottom).toBeLessThanOrEqual(dr.bottom);
      }
      drawerEl.scrollTop = 0;
      const closeAtTop = closeBtn.getBoundingClientRect();
      pr = pauseBtn.getBoundingClientRect();
      expect(closeAtTop.top).toBeGreaterThanOrEqual(dr.top);
      expect(closeAtTop.bottom).toBeLessThanOrEqual(pr.top);

      // Focusing pre-execution content at scrollTop = 0 (occluded behind bottom-pinned Pause) and from scrollTop = 100 (above top) aligns it into the clear band above Pause.
      drawerEl.scrollTop = 0;
      liveProgressCard.dispatchEvent(
        new FocusEvent("focusin", { bubbles: true }),
      );
      expect(
        liveProgressCard.getBoundingClientRect().top,
      ).toBeGreaterThanOrEqual(dr.top);
      expect(
        liveProgressCard.getBoundingClientRect().bottom,
      ).toBeLessThanOrEqual(dr.bottom - 52);

      drawerEl.scrollTop = 100;
      liveProgressCard.dispatchEvent(
        new FocusEvent("focusin", { bubbles: true }),
      );
      expect(
        liveProgressCard.getBoundingClientRect().top,
      ).toBeGreaterThanOrEqual(dr.top);
      expect(
        liveProgressCard.getBoundingClientRect().bottom,
      ).toBeLessThanOrEqual(pauseBtn.getBoundingClientRect().top);

      drawerEl.scrollTop = 180;
      closeBtn.dispatchEvent(new FocusEvent("focusin", { bubbles: true }));
      expect(closeBtn.getBoundingClientRect().top).toBeGreaterThanOrEqual(
        dr.top,
      );
      expect(closeBtn.getBoundingClientRect().bottom).toBeLessThanOrEqual(
        drawerEl.getBoundingClientRect().bottom - 52,
      );

      // Exit Draw Area, scroll down to bottom of survey form (scrollTop = 200, placing drawAreaBtn at y = 310 underneath the 300..352 sticky Pause bar), and re-enter Draw Area -> pulls Draw Area down clear of the sticky Pause bar!
      drawAreaBtn.click();
      flushSync();
      expect(drawerEl.classList.contains("draw-active")).toBe(false);
      drawerEl.scrollTop = 200;
      expect(drawAreaBtn.getBoundingClientRect().top).toBeLessThan(dr.top + 52);

      drawAreaBtn.click();
      flushSync();
      await flushMicro();

      expect(drawerEl.classList.contains("draw-active")).toBe(true);
      dr = drawerEl.getBoundingClientRect();
      pr = pauseBtn.getBoundingClientRect();
      dbr = drawAreaBtn.getBoundingClientRect();
      expect(pr.top).toBeGreaterThanOrEqual(dr.top);
      expect(pr.bottom).toBeLessThanOrEqual(dr.bottom);
      expect(dbr.top).toBeGreaterThanOrEqual(dr.top + 52);
      expect(dbr.bottom).toBeLessThanOrEqual(dr.bottom);
      expect(scrollToSpy).not.toHaveBeenCalled();
      expect(scrollBySpy).not.toHaveBeenCalled();
      expect(window.scrollY).toBe(0);
    } finally {
      unmount(canvasApp);
      canvasHost.remove();
      scrollToSpy.mockRestore();
      scrollBySpy.mockRestore();
      sharedController.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
    }
  });

  // spec: cop-ui / Convex boustrophedon survey generation, 2D SITL mission planning drawer, and live progress overlay
  it("separates paused Resume from the vehicle-keyed native Restart mission… disclosure, keeps Pause visually distinct from Clear Plan and instant/stop-exempt, states every disabled execution reason visibly and via title/aria-describedby, and formats plain-English status and next-step denial banners (#181)", async () => {
    const flushMicro = async () => {
      await Promise.resolve();
      await Promise.resolve();
      flushSync();
    };
    let clockMs = Date.parse("2026-12-31T18:00:00.000Z");
    let perfMs = 1_000;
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

    const roverAKey = "v4-127-0-0-1-p14571-s2";
    const roverBKey = "v4-127-0-0-1-p14572-s2";
    const roverAId = `boxbotix.local.robotics.uxs.vehicle.${roverAKey}`;
    const roverBId = `boxbotix.local.robotics.uxs.vehicle.${roverBKey}`;
    let rev = 1;

    const putVehicle = (
      vehicleKey: string,
      predicates: Record<string, unknown>,
      obsMs = clockMs,
    ) => {
      const obsIso = new Date(obsMs).toISOString();
      const base = buildVehicleStoredPayload(
        2,
        {
          "uxs.domain.kind": "rover",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.health.clock_sync_locked": true,
          "uxs.authority.state": "companion-autonomous",
          "uxs.mode.companion": "autonomous-velocity",
          "geo.location.latitude": 37.7749,
          "geo.location.longitude": -122.4194,
          "geo.location.altitude": 0,
          ...predicates,
        },
        { vehicleKey, observedAt: obsIso },
      );
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: base.id,
          revision: rev++,
          payload: base,
        }),
      );
    };

    const emitKinematics = (
      vehicleKey: string,
      endpoint: string,
      tsMs = clockMs - 10,
    ) => {
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "kinematics",
          sysid: 2,
          vehicle_key: vehicleKey,
          endpoint,
          seq: rev++,
          timestamp_ms: tsMs,
          ned: [0, 0, 0],
          vel: [0, 0, 0],
          att: [0, 0, 0],
        }),
      );
    };

    putVehicle(roverAKey, {
      "uxs.mission.state": "paused",
      "uxs.mission.seq": 1,
      "uxs.mission.total": 4,
      "uxs.mission.reachedseq": 0,
    });
    putVehicle(roverBKey, {
      "uxs.mission.state": "paused",
      "uxs.mission.seq": 2,
      "uxs.mission.total": 4,
      "uxs.mission.reachedseq": 1,
    });
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: rev,
      }),
    );
    emitKinematics(roverAKey, "127.0.0.1:14571");
    emitKinematics(roverBKey, "127.0.0.1:14572");

    const submittedCommands: ControlCommandRequest[] = [];
    let deferCommands = false;
    const pendingCommands: Array<{
      readonly req: ControlCommandRequest;
      resolve: (
        resp: Awaited<ReturnType<ControlClient["submitCommand"]>>,
      ) => void;
    }> = [];
    let nextCommandOverride: Awaited<
      ReturnType<ControlClient["submitCommand"]>
    > | null = null;
    let deferUploads = false;
    const pendingUploads: Array<{
      resolve: (
        resp: Awaited<ReturnType<NonNullable<ControlClient["uploadMission"]>>>,
      ) => void;
    }> = [];
    let nextUploadResp: Awaited<
      ReturnType<NonNullable<ControlClient["uploadMission"]>>
    > | null = null;
    let nextClearResp: Awaited<
      ReturnType<NonNullable<ControlClient["clearMission"]>>
    > | null = null;

    let signingActiveOnHost = false;
    let holdoffRemainingMs = 0;
    let hostClockLocked = true;
    let deferStatus = false;
    const pendingStatuses: Array<{
      resolve: (
        resp: Awaited<ReturnType<NonNullable<ControlClient["getStatus"]>>>,
      ) => void;
    }> = [];

    let cmdSeq = 20;
    const controlClient: ControlClient = {
      submitCommand(req) {
        submittedCommands.push(req);
        if (deferCommands) {
          return new Promise((resolve) => {
            pendingCommands.push({ req, resolve });
          });
        }
        if (nextCommandOverride !== null) {
          const out = nextCommandOverride;
          nextCommandOverride = null;
          return Promise.resolve(out);
        }
        const seqId = cmdSeq++;
        clockMs += 10;
        return Promise.resolve({
          ok: true,
          result: {
            command_id: `boxbotix.local.robotics.uxs.command.s2t${seqId}nbootc${seqId}`,
            sysid: req.sysid,
            ...(req.vehicle_id !== undefined
              ? { vehicle_id: req.vehicle_id }
              : {}),
            cmd_id: req.action === "mission-start" ? 300 : 193,
            action: req.action,
            phase: "confirmed",
            ack_result: 0,
            detail: "Accepted by vehicle",
            issued_ms: clockMs,
          },
        });
      },
      submitTeleop(req) {
        return Promise.resolve({
          ok: true,
          result: {
            sysid: req.sysid,
            ...(req.vehicle_id !== undefined
              ? { vehicle_id: req.vehicle_id }
              : {}),
            lease_active: !req.stop,
            expires_ms: clockMs + 240,
          },
        });
      },
      getStatus(_sysid, vehicleId) {
        if (deferStatus && vehicleId !== undefined) {
          return new Promise((resolve) => {
            pendingStatuses.push({ resolve });
          });
        }
        const targetKey = vehicleId ?? roverAKey;
        return Promise.resolve({
          ok: true,
          result: {
            signing_active: signingActiveOnHost,
            holdoff_ms: 5_000,
            server_now_ms: clockMs,
            vehicles: signingActiveOnHost
              ? [
                  {
                    vehicle_id: targetKey,
                    sysid: 2,
                    signing_active: true,
                    clock_sync_locked: hostClockLocked,
                    link_lost: false,
                    holdoff_remaining_ms: holdoffRemainingMs,
                  },
                ]
              : [],
          },
        });
      },
      uploadMission(req) {
        if (deferUploads) {
          return new Promise((resolve) => {
            pendingUploads.push({ resolve });
          });
        }
        if (nextUploadResp !== null) {
          const out = nextUploadResp;
          nextUploadResp = null;
          return Promise.resolve(out);
        }
        return Promise.resolve({
          ok: true,
          result: {
            sysid: req.sysid ?? 2,
            ...(req.vehicle_id !== undefined
              ? { vehicle_id: req.vehicle_id }
              : {}),
            count: req.items.length,
            commit_after: new Date(clockMs).toISOString(),
          },
        });
      },
      clearMission(req) {
        if (nextClearResp !== null) {
          const out = nextClearResp;
          nextClearResp = null;
          return Promise.resolve(out);
        }
        return Promise.resolve({
          ok: true,
          result: {
            sysid: req.sysid ?? 2,
            ...(req.vehicle_id !== undefined
              ? { vehicle_id: req.vehicle_id }
              : {}),
          },
        });
      },
    };

    const controller = createActuationController({
      telemetryStore,
      skgStore,
      client: controlClient,
      now: () => clockMs,
      perfNow: () => perfMs,
    });
    await flushMicro();

    const sampleWaypoints: readonly MissionWaypoint[] = [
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
    ];

    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);

    const reactiveProps = new SvelteMap<string, unknown>([
      ["open", true],
      ["selectedId", roverAId],
      ["candidateWaypoints", [] as readonly MissionWaypoint[]],
      ["committedWaypoints", null as readonly MissionWaypoint[] | null],
      ["committedProgressAttributed", true],
    ]);

    const selectVehicle = (entityId: string) => {
      reactiveProps.set("selectedId", entityId);
      controller.reconcileVehicle(skgStore.getCommandableVehicle(entityId));
    };
    selectVehicle(roverAId);

    const app = mount(MissionPlannerDrawer, {
      target: hostEl,
      props: {
        get open() {
          return reactiveProps.get("open") as boolean;
        },
        drawerId: "m181-mission-drawer",
        get selectedEntity() {
          return skgStore.getEntity(reactiveProps.get("selectedId") as string);
        },
        telemetryStore,
        skgStore,
        actuationController: controller,
        controlClient,
        originAnchored: true,
        drawActive: false,
        draftVertices: [],
        get candidateWaypoints() {
          return reactiveProps.get(
            "candidateWaypoints",
          ) as readonly MissionWaypoint[];
        },
        candidateMeta: null,
        get committedWaypoints() {
          return reactiveProps.get("committedWaypoints") as
            readonly MissionWaypoint[] | null;
        },
        get committedProgressAttributed() {
          return reactiveProps.get("committedProgressAttributed") as boolean;
        },
        onToggleDraw: () => {},
        onClearDraft: () => {},
        onStageCandidate: (wps: readonly MissionWaypoint[]) => {
          reactiveProps.set("candidateWaypoints", wps);
        },
        onCommittedUpdate: (_vkey, wps) => {
          reactiveProps.set("committedWaypoints", wps);
        },
        onClose: () => {
          reactiveProps.set("open", false);
        },
        now: () => clockMs,
      },
    });
    flushSync();

    const assertButtonDisabledReason = (
      testId: string,
      expectedLabel: string,
      expectedSubstring: string,
    ) => {
      const btn = hostEl.querySelector<HTMLButtonElement>(
        `[data-testid="${testId}"]`,
      );
      expect(btn).not.toBeNull();
      expect(btn!.disabled).toBe(true);
      expect(btn!.title).toContain(expectedSubstring);
      const descId = btn!.getAttribute("aria-describedby");
      expect(descId).toBeTruthy();
      const reasonEl = hostEl.querySelector<HTMLElement>(`#${descId}`);
      expect(reasonEl).not.toBeNull();
      expect(reasonEl!.textContent).toContain(expectedLabel);
      expect(reasonEl!.textContent).toContain(expectedSubstring);
    };

    const assertButtonEnabledWithoutReason = (testId: string) => {
      const btn = hostEl.querySelector<HTMLButtonElement>(
        `[data-testid="${testId}"]`,
      );
      expect(btn).not.toBeNull();
      expect(btn!.disabled).toBe(false);
      expect(btn!.getAttribute("title")).toBeNull();
      expect(btn!.getAttribute("aria-describedby")).toBeNull();
    };

    try {
      // 1. Paused state on Rover A: Resume is sole primary continue button in execution row;
      //    Pause is visually distinct (.ms-pause-btn) and separated from Clear Plan;
      //    Restart mission… disclosure starts closed in a separate secondary row.
      const execRow = hostEl.querySelector<HTMLElement>(
        '[data-testid="mission-execution-row"]',
      )!;
      const planManageRow = hostEl.querySelector<HTMLElement>(
        '[data-testid="mission-plan-manage-row"]',
      )!;
      expect(execRow).not.toBeNull();
      expect(planManageRow).not.toBeNull();
      expect(
        execRow.querySelector('[data-testid="mission-clear-btn"]'),
      ).toBeNull();
      expect(
        planManageRow.querySelector('[data-testid="mission-clear-btn"]'),
      ).not.toBeNull();
      expect(
        execRow.querySelector('[data-testid="mission-start-btn"]'),
      ).toBeNull();

      const resumeBtn = execRow.querySelector<HTMLButtonElement>(
        '[data-testid="mission-resume-btn"]',
      )!;
      const pauseBtn = execRow.querySelector<HTMLButtonElement>(
        '[data-testid="mission-pause-btn"]',
      )!;
      expect(resumeBtn.classList.contains("ms-primary")).toBe(true);
      expect(resumeBtn.classList.contains("ms-exec-btn")).toBe(true);
      expect(pauseBtn.classList.contains("ms-pause-btn")).toBe(true);
      expect(pauseBtn.classList.contains("ms-exec-btn")).toBe(true);
      assertButtonEnabledWithoutReason("mission-resume-btn");
      assertButtonDisabledReason(
        "mission-pause-btn",
        "Pause",
        "Mission is already paused.",
      );

      let disclosure = hostEl.querySelector<HTMLDetailsElement>(
        '[data-testid="mission-restart-disclosure"]',
      )!;
      const summary = hostEl.querySelector<HTMLElement>(
        '[data-testid="mission-restart-summary"]',
      )!;
      expect(disclosure).not.toBeNull();
      expect(disclosure.open).toBe(false);
      expect(summary.textContent?.trim()).toBe("Restart mission…");

      // Opening disclosure sends NOTHING.
      disclosure.open = true;
      disclosure.dispatchEvent(new Event("toggle"));
      flushSync();
      expect(disclosure.open).toBe(true);
      expect(submittedCommands).toHaveLength(0);

      // Closing disclosure cancels and sends NOTHING.
      disclosure.open = false;
      disclosure.dispatchEvent(new Event("toggle"));
      flushSync();
      expect(disclosure.open).toBe(false);
      expect(submittedCommands).toHaveLength(0);

      // Reopen on Rover A, then switch to paused Rover B -> Rover B starts closed, and returning to Rover A remounts closed.
      disclosure.open = true;
      flushSync();
      expect(disclosure.open).toBe(true);

      selectVehicle(roverBId);
      flushSync();
      disclosure = hostEl.querySelector<HTMLDetailsElement>(
        '[data-testid="mission-restart-disclosure"]',
      )!;
      expect(disclosure.open).toBe(false);

      selectVehicle(roverAId);
      flushSync();
      disclosure = hostEl.querySelector<HTMLDetailsElement>(
        '[data-testid="mission-restart-disclosure"]',
      )!;
      expect(disclosure.open).toBe(false);

      // Reopen on Rover A, close drawer, and reopen drawer -> disclosure remounts closed.
      disclosure.open = true;
      flushSync();
      reactiveProps.set("open", false);
      flushSync();
      expect(hostEl.querySelector('[data-testid="mission-drawer"]')).toBeNull();
      reactiveProps.set("open", true);
      flushSync();
      disclosure = hostEl.querySelector<HTMLDetailsElement>(
        '[data-testid="mission-restart-disclosure"]',
      )!;
      expect(disclosure.open).toBe(false);

      // Reopen on Rover A, then lose eligibility (disarm) -> removes disclosure and shows disabled Restart from WP 1 with reason.
      disclosure.open = true;
      flushSync();
      putVehicle(roverAKey, {
        "uxs.health.armed": false,
        "uxs.mission.state": "paused",
        "uxs.mission.seq": 1,
        "uxs.mission.total": 4,
      });
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="mission-restart-disclosure"]'),
      ).toBeNull();
      assertButtonDisabledReason(
        "mission-start-btn",
        "Restart from WP 1",
        "Vehicle is not armed",
      );
      assertButtonDisabledReason(
        "mission-resume-btn",
        "Resume",
        "Vehicle is not armed",
      );

      // Re-arm Rover A -> disclosure returns CLOSED, never reopening automatically.
      putVehicle(roverAKey, {
        "uxs.health.armed": true,
        "uxs.mission.state": "paused",
        "uxs.mission.seq": 1,
        "uxs.mission.total": 4,
      });
      flushSync();
      disclosure = hostEl.querySelector<HTMLDetailsElement>(
        '[data-testid="mission-restart-disclosure"]',
      )!;
      expect(disclosure).not.toBeNull();
      expect(disclosure.open).toBe(false);

      // Explicit restart: open disclosure, click Restart from WP 1 -> dispatches mission-start ONCE,
      // removes open disclosure while pending, and keeps instant stop-exempt Pause enabled!
      deferCommands = true;
      disclosure.open = true;
      flushSync();
      const restartBtn = disclosure.querySelector<HTMLButtonElement>(
        '[data-testid="mission-start-btn"]',
      )!;
      expect(restartBtn.textContent?.trim()).toBe("Restart from WP 1");
      restartBtn.click();
      flushSync();

      expect(submittedCommands).toHaveLength(1);
      expect(submittedCommands[0]).toMatchObject({
        sysid: 2,
        vehicle_id: roverAKey,
        action: "mission-start",
      });
      expect(
        hostEl.querySelector('[data-testid="mission-restart-disclosure"]'),
      ).toBeNull();
      assertButtonDisabledReason(
        "mission-start-btn",
        "Restart from WP 1",
        "Command pending — awaiting vehicle confirmation.",
      );
      assertButtonDisabledReason(
        "mission-resume-btn",
        "Resume",
        "Command pending — awaiting vehicle confirmation.",
      );
      // Stop-exempt Pause is immediately enabled while mission-start is pending and fires instantly on 1 click!
      assertButtonEnabledWithoutReason("mission-pause-btn");
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-pause-btn"]')!
        .click();
      flushSync();
      expect(submittedCommands).toHaveLength(2);
      expect(submittedCommands[1]).toMatchObject({
        sysid: 2,
        vehicle_id: roverAKey,
        action: "mission-pause",
      });
      assertButtonDisabledReason(
        "mission-pause-btn",
        "Pause",
        "Pause command pending — awaiting vehicle confirmation.",
      );

      // Settle both pending commands and verify plain-English status banner with raw wire info in title.
      pendingCommands.shift()!.resolve({
        ok: true,
        result: {
          command_id: "boxbotix.local.robotics.uxs.command.s2t100nbootc10",
          sysid: 2,
          vehicle_id: roverAKey,
          cmd_id: 300,
          action: "mission-start",
          phase: "preempted",
          ack_result: -1,
          detail: "Superseded by mission-pause",
          issued_ms: clockMs,
        },
      });
      pendingCommands.shift()!.resolve({
        ok: true,
        result: {
          command_id: "boxbotix.local.robotics.uxs.command.s2t101nbootc11",
          sysid: 2,
          vehicle_id: roverAKey,
          cmd_id: 193,
          action: "mission-pause",
          phase: "confirmed",
          ack_result: 0,
          detail: "Accepted by vehicle",
          issued_ms: clockMs + 1,
        },
      });
      deferCommands = false;
      await flushMicro();
      flushSync();

      const pauseStatus = hostEl.querySelector<HTMLElement>(
        '[data-testid="mission-command-status"]',
      )!;
      expect(pauseStatus.getAttribute("role")).toBe("status");
      expect(pauseStatus.textContent).toBe(
        "Last confirmed command: Pause. Check Vehicle State for what the mission is doing now.",
      );
      expect(pauseStatus.textContent).not.toContain("mission-pause");
      expect(pauseStatus.getAttribute("title")).toContain(
        "mission-pause: confirmed",
      );

      // Replacement plan with stale paused progress preserves ordinary single-click Start in the primary execution row
      // while keeping confirmed command history fixed.
      reactiveProps.set("committedWaypoints", sampleWaypoints);
      reactiveProps.set("committedProgressAttributed", false);
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="mission-restart-disclosure"]'),
      ).toBeNull();
      expect(pauseStatus.textContent).toBe(
        "Last confirmed command: Pause. Check Vehicle State for what the mission is doing now.",
      );
      const ordinaryStartBtn = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="mission-execution-row"] [data-testid="mission-start-btn"]',
      )!;
      expect(ordinaryStartBtn).not.toBeNull();
      expect(ordinaryStartBtn.textContent?.trim()).toBe("Start");
      assertButtonEnabledWithoutReason("mission-start-btn");
      assertButtonDisabledReason(
        "mission-resume-btn",
        "Resume",
        "A new mission plan is loaded and has not been started.",
      );
      ordinaryStartBtn.click();
      await flushMicro();
      flushSync();
      expect(submittedCommands).toHaveLength(3);
      expect(submittedCommands[2]?.action).toBe("mission-start");
      const startConfirmedStatus = hostEl.querySelector<HTMLElement>(
        '[data-testid="mission-command-status"]',
      )!;
      expect(startConfirmedStatus.textContent).toBe(
        "Last confirmed command: Start. Check Vehicle State for what the mission is doing now.",
      );
      expect(startConfirmedStatus.getAttribute("title")).toContain(
        "mission-start: confirmed",
      );

      reactiveProps.set("committedWaypoints", null);
      reactiveProps.set("committedProgressAttributed", true);

      // 2. Disabled reasons matrix across no plan, not armed, signing warm-up/clock unlock, in-flight transfer, and link/authority states:
      // (a) No plan (armed):
      putVehicle(roverAKey, {
        "uxs.health.armed": true,
        "uxs.mission.state": "no-mission",
        "uxs.mission.seq": 0,
        "uxs.mission.total": 0,
      });
      flushSync();
      assertButtonDisabledReason(
        "mission-start-btn",
        "Start",
        "No mission plan is loaded.",
      );
      assertButtonDisabledReason(
        "mission-pause-btn",
        "Pause",
        "No mission plan is loaded.",
      );
      assertButtonDisabledReason(
        "mission-resume-btn",
        "Resume",
        "No mission plan is loaded.",
      );
      assertButtonDisabledReason(
        "mission-clear-btn",
        "Clear Plan",
        "No stored mission plan to clear.",
      );

      // (b) Not armed with Ready plan:
      putVehicle(roverAKey, {
        "uxs.health.armed": false,
        "uxs.mission.state": "not-started",
        "uxs.mission.seq": 0,
        "uxs.mission.total": 4,
      });
      flushSync();
      assertButtonDisabledReason(
        "mission-start-btn",
        "Start",
        "Vehicle is not armed.",
      );
      assertButtonDisabledReason(
        "mission-pause-btn",
        "Pause",
        "Mission is not running.",
      );
      assertButtonDisabledReason(
        "mission-resume-btn",
        "Resume",
        "Mission is not paused.",
      );
      assertButtonEnabledWithoutReason("mission-clear-btn");

      // (c) Signing status_pending, 5s warmup_holdoff, and clock_sync_unlocked on Active run (Pause stays stop-exempt!):
      putVehicle(roverAKey, {
        "uxs.health.armed": true,
        "uxs.mission.state": "active",
        "uxs.mission.seq": 1,
        "uxs.mission.total": 4,
      });
      flushSync();

      signingActiveOnHost = true;
      deferStatus = true;
      await controller.refreshSigningStatus();
      flushSync();
      assertButtonDisabledReason(
        "mission-start-btn",
        "Start",
        "Checking signed control warm-up status.",
      );
      assertButtonDisabledReason(
        "mission-resume-btn",
        "Resume",
        "Checking signed control warm-up status.",
      );
      assertButtonEnabledWithoutReason("mission-pause-btn");

      deferStatus = false;
      holdoffRemainingMs = 4_200;
      hostClockLocked = true;
      pendingStatuses.shift()!.resolve({
        ok: true,
        result: {
          signing_active: true,
          holdoff_ms: 5_000,
          server_now_ms: clockMs,
          vehicles: [
            {
              vehicle_id: roverAKey,
              sysid: 2,
              signing_active: true,
              clock_sync_locked: true,
              link_lost: false,
              holdoff_remaining_ms: 4_200,
            },
          ],
        },
      });
      await flushMicro();
      flushSync();
      assertButtonDisabledReason(
        "mission-start-btn",
        "Start",
        "Signed control 5-second warm-up is active.",
      );
      assertButtonDisabledReason(
        "mission-resume-btn",
        "Resume",
        "Signed control 5-second warm-up is active.",
      );
      assertButtonEnabledWithoutReason("mission-pause-btn");

      perfMs += 5_000;
      holdoffRemainingMs = 0;
      hostClockLocked = false;
      await controller.refreshSigningStatus(roverAKey);
      flushSync();
      assertButtonDisabledReason(
        "mission-start-btn",
        "Start",
        "Vehicle clock sync is unlocked.",
      );
      assertButtonDisabledReason(
        "mission-resume-btn",
        "Resume",
        "Vehicle clock sync is unlocked.",
      );
      assertButtonEnabledWithoutReason("mission-pause-btn");

      signingActiveOnHost = false;
      hostClockLocked = true;
      await controller.refreshSigningStatus();
      flushSync();

      // (d) In-flight plan upload during Active run disables Start/Resume/Clear Plan while keeping Pause stop-exempt enabled:
      reactiveProps.set("candidateWaypoints", sampleWaypoints);
      flushSync();
      deferUploads = true;
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      flushSync();
      assertButtonDisabledReason(
        "mission-start-btn",
        "Start",
        "Plan upload is in progress.",
      );
      assertButtonDisabledReason(
        "mission-resume-btn",
        "Resume",
        "Plan upload is in progress.",
      );
      assertButtonDisabledReason(
        "mission-clear-btn",
        "Clear Plan",
        "Plan upload is in progress.",
      );
      assertButtonEnabledWithoutReason("mission-pause-btn");

      // Active-run upload denial (409 mission_denied) renders fixed plain-English pause-before-upload guidance:
      deferUploads = false;
      pendingUploads.shift()!.resolve({
        ok: false,
        error: {
          code: "mission_denied",
          status: 409,
          message: "mission transfer denied by vehicle (MAV_MISSION_DENIED)",
        },
      });
      await flushMicro();
      flushSync();
      const uploadDeniedBanner = hostEl.querySelector<HTMLElement>(
        '[data-testid="mission-error-banner"]',
      )!;
      expect(uploadDeniedBanner.getAttribute("role")).toBe("alert");
      expect(uploadDeniedBanner.textContent).toBe(
        "Vehicle denied the plan upload. A running mission must be paused first. Once Vehicle State is no longer Active, try the upload again.",
      );
      expect(uploadDeniedBanner.getAttribute("title")).toContain(
        "MAV_MISSION_DENIED",
      );

      // (e) Wire COMMAND_ACK rejection on Pause renders fixed plain-English stop guidance:
      nextCommandOverride = {
        ok: true,
        result: {
          command_id: "boxbotix.local.robotics.uxs.command.s2t202nbootc50",
          sysid: 2,
          vehicle_id: roverAKey,
          cmd_id: 193,
          action: "mission-pause",
          phase: "rejected",
          ack_result: 2,
          detail: "Denied by vehicle",
          issued_ms: clockMs + 50,
        },
      };
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-pause-btn"]')!
        .click();
      await flushMicro();
      flushSync();
      const pauseRejectedBanner = hostEl.querySelector<HTMLElement>(
        '[data-testid="mission-error-banner"]',
      )!;
      expect(pauseRejectedBanner.textContent).toBe(
        "Vehicle denied Pause. The vehicle may still be moving. Check Vehicle State and motion on the HUD, and use any available stop control if it must stop.",
      );
      expect(pauseRejectedBanner.getAttribute("title")).toContain(
        "mission-pause: rejected (Denied by vehicle, ack=2)",
      );

      // (f) Link & authority states: P1 direct-crsf-override, P4 mcu-failsafe, link_lost, mesh-high-rate, and quadcopter:
      putVehicle(roverAKey, {
        "uxs.authority.state": "direct-crsf-override",
        "uxs.mission.state": "active",
        "uxs.mission.seq": 1,
        "uxs.mission.total": 4,
      });
      flushSync();
      assertButtonDisabledReason(
        "mission-start-btn",
        "Start",
        "RC pilot override is active.",
      );
      assertButtonDisabledReason(
        "mission-pause-btn",
        "Pause",
        "RC pilot override is active.",
      );

      putVehicle(roverAKey, {
        "uxs.authority.state": "mcu-failsafe",
        "uxs.health.armed": true,
        "uxs.mission.state": "active",
        "uxs.mission.seq": 1,
        "uxs.mission.total": 4,
      });
      flushSync();
      assertButtonDisabledReason(
        "mission-start-btn",
        "Start",
        "Vehicle failsafe is active.",
      );
      assertButtonDisabledReason(
        "mission-pause-btn",
        "Pause",
        "Vehicle failsafe is active.",
      );

      const lostTs = clockMs + 50;
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: `bbops.telemetry.events.${roverAKey}`,
          timestamp: lostTs,
          payload: {
            vehicle_key: roverAKey,
            endpoint: "127.0.0.1:14571",
            sysid: 2,
            entity_id: roverAId,
            domain: "rover",
            seq: rev++,
            msg_id: 0,
            kind: "link_lost",
            reasons: ["link_timeout"],
            armed: true,
            authority: "companion-autonomous",
            companion_mode: "autonomous-velocity",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: true,
              crsf_link_healthy: true,
              companion_trunk_healthy: false,
            },
            failsafes: 1,
            timestamp: lostTs,
          },
        }),
      );
      flushSync();
      assertButtonDisabledReason(
        "mission-start-btn",
        "Start",
        "Vehicle telemetry link is lost.",
      );
      assertButtonDisabledReason(
        "mission-pause-btn",
        "Pause",
        "Vehicle telemetry link is lost.",
      );
      assertButtonDisabledReason(
        "mission-resume-btn",
        "Resume",
        "Vehicle telemetry link is lost.",
      );

      const restoredTs = clockMs + 100;
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: `bbops.telemetry.events.${roverAKey}`,
          timestamp: restoredTs,
          payload: {
            vehicle_key: roverAKey,
            endpoint: "127.0.0.1:14571",
            sysid: 2,
            entity_id: roverAId,
            domain: "rover",
            seq: rev++,
            msg_id: 0,
            kind: "link_restored",
            reasons: ["link_restored"],
            armed: true,
            authority: "companion-autonomous",
            companion_mode: "autonomous-velocity",
            link_tier: "mesh-high-rate",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            },
            failsafes: 1,
            timestamp: restoredTs,
          },
        }),
      );
      putVehicle(
        roverAKey,
        {
          "uxs.link.tier": "mesh-high-rate",
          "uxs.mission.state": "not-started",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 4,
        },
        clockMs + 100,
      );
      emitKinematics(roverAKey, "127.0.0.1:14571", clockMs + 100);
      flushSync();
      assertButtonDisabledReason(
        "mission-start-btn",
        "Start",
        "requires a sitl-local link (current link: mesh-high-rate)",
      );

      putVehicle(
        roverAKey,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.link.tier": "sitl-local",
          "uxs.mission.state": "not-started",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 4,
        },
        clockMs + 200,
      );
      flushSync();
      assertButtonDisabledReason(
        "mission-start-btn",
        "Start",
        "2D survey missions support Rover and Surface Boat only",
      );
    } finally {
      unmount(app);
      hostEl.remove();
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
    }
  });

  // spec: cop-ui / Convex boustrophedon survey generation, 2D SITL mission planning drawer, and live progress overlay
  it("renders fixed outcome-only banner text across Active, pending-Pause, link-lost, and RC-override states and preserves Pause warnings across overlapping older Start, Restart, and Resume requests (#181)", async () => {
    let clockMs = Date.parse("2027-01-01T15:00:00.000Z");
    let rev = 1;
    let cmdSeq = 1;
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

    const roverKey = "v4-127-0-0-1-p14581-s2";
    const roverId = `boxbotix.local.robotics.uxs.vehicle.${roverKey}`;

    const putRover = (
      overrides: Record<string, unknown>,
      observedMs = clockMs,
    ) => {
      const payload = buildVehicleStoredPayload(
        2,
        {
          "uxs.domain.kind": "rover",
          "uxs.authority.state": "companion-autonomous",
          "uxs.mode.companion": "autonomous-velocity",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.health.clock_sync_locked": true,
          "uxs.mission.state": "active",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 4,
          ...overrides,
        },
        {
          vehicleKey: roverKey,
          endpoint: "127.0.0.1:14581",
          observedAt: new Date(observedMs).toISOString(),
        },
      );
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: payload.id,
          revision: rev++,
          payload,
        }),
      );
    };

    const emitKinematics = (ts = clockMs) => {
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: `bbops.telemetry.kinematics.${roverKey}`,
          timestamp: ts,
          payload: {
            vehicle_key: roverKey,
            endpoint: "127.0.0.1:14581",
            sysid: 2,
            domain: "rover",
            seq: rev++,
            msg_id: 30,
            timestamp: ts,
            attitude: {
              roll_rad: 0,
              pitch_rad: 0,
              yaw_rad: 0,
              rollspeed: 0,
              pitchspeed: 0,
              yawspeed: 0,
            },
            local_pos: { x: 0, y: 0, z: 0, vx: 0, vy: 0, vz: 0 },
            global_pos: {
              lat_deg: 47.6062,
              lon_deg: -122.3321,
              alt_msl_m: 12,
              relative_alt_m: 0,
              vx_mps: 0,
              vy_mps: 0,
              vz_mps: 0,
              hdg_deg: 90,
            },
          },
        }),
      );
    };

    const emitLinkEvent = (
      kind: "link_lost" | "link_restored",
      ts = (clockMs += 10),
    ) => {
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "data",
          subject: `bbops.telemetry.events.${roverKey}`,
          timestamp: ts,
          payload: {
            vehicle_key: roverKey,
            endpoint: "127.0.0.1:14581",
            sysid: 2,
            entity_id: roverId,
            domain: "rover",
            seq: rev++,
            msg_id: 0,
            kind,
            reasons: [kind === "link_lost" ? "link_timeout" : "link_restored"],
            armed: true,
            authority: "companion-autonomous",
            companion_mode: "autonomous-velocity",
            link_tier: "sitl-local",
            flags: {
              clock_sync_locked: true,
              teleop_deadman_clamped: kind === "link_lost",
              crsf_link_healthy: true,
              companion_trunk_healthy: kind !== "link_lost",
            },
            failsafes: kind === "link_lost" ? 1 : 0,
            timestamp: ts,
          },
        }),
      );
      if (kind === "link_restored") {
        emitKinematics(ts);
      }
    };

    putRover({});
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: rev++,
      }),
    );
    emitKinematics();

    const sampleWaypoints = [
      {
        seq: 0,
        frame: "global-relative-alt-int" as const,
        lat_e7: 476062000,
        lon_e7: -1223321000,
        alt_m: 0,
        accept_radius_m: 0,
        yaw_deg: null,
      },
      {
        seq: 1,
        frame: "global-relative-alt-int" as const,
        lat_e7: 476063000,
        lon_e7: -1223320000,
        alt_m: 0,
        accept_radius_m: 0,
        yaw_deg: null,
      },
    ];

    type FetchMode =
      | {
          readonly kind: "command_json";
          readonly phase:
            | "pending"
            | "confirmed"
            | "rejected"
            | "preempted"
            | "commit_unknown";
          readonly ackResult?: number;
          readonly detail?: string;
        }
      | { readonly kind: "truncated_200" }
      | { readonly kind: "network_error" }
      | {
          readonly kind: "http_error";
          readonly status: number;
          readonly code: string;
          readonly message: string;
        }
      | { readonly kind: "defer" };

    let fetchMode: FetchMode = {
      kind: "command_json",
      phase: "confirmed",
      ackResult: 0,
      detail: "Accepted by vehicle",
    };

    interface DeferredCall {
      readonly url: string;
      readonly body: Record<string, unknown>;
      readonly serverSeq: number;
      readonly issuedMs: number;
      readonly resolve: (resp: Response) => void;
      readonly reject: (err: unknown) => void;
    }
    const deferredCalls: DeferredCall[] = [];
    const fetchCalls: Array<{
      readonly url: string;
      readonly body: Record<string, unknown>;
    }> = [];

    const makeCommandResponse = (
      action: string,
      phase:
        "pending" | "confirmed" | "rejected" | "preempted" | "commit_unknown",
      ackResult?: number,
      detail = "",
      allocated?: { readonly serverSeq: number; readonly issuedMs: number },
    ) => {
      const issuedMs = allocated ? allocated.issuedMs : (clockMs += 10);
      const seq = allocated ? allocated.serverSeq : cmdSeq++;
      return new Response(
        JSON.stringify({
          ok: true,
          result: {
            command_id: `boxbotix.local.robotics.uxs.command.s2t500nbootc${seq}`,
            sysid: 2,
            vehicle_id: roverKey,
            cmd_id: action === "mission-start" ? 300 : 193,
            action,
            phase,
            ack_result: ackResult ?? (phase === "confirmed" ? 0 : -1),
            detail,
            issued_ms: issuedMs,
          },
        }),
        {
          status: 200,
          headers: { "Content-Type": "application/json" },
        },
      );
    };

    const makeTruncated200Response = () =>
      new Response('{"ok":true,"result":{"sysid":2', {
        status: 200,
        headers: { "Content-Type": "application/json" },
      });

    const realClient = createControlClient({
      fetchImpl: async (input, init) => {
        const url = typeof input === "string" ? input : input.toString();
        if (url.includes("/control/status")) {
          return new Response(
            JSON.stringify({
              ok: true,
              result: {
                signing_active: false,
                holdoff_ms: 5_000,
                server_now_ms: clockMs,
                vehicles: [],
              },
            }),
            {
              status: 200,
              headers: { "Content-Type": "application/json" },
            },
          );
        }
        const body =
          typeof init?.body === "string"
            ? (JSON.parse(init.body) as Record<string, unknown>)
            : {};
        fetchCalls.push({ url, body });
        if (fetchMode.kind === "network_error") {
          throw new TypeError("Failed to fetch");
        }
        if (fetchMode.kind === "truncated_200") {
          return makeTruncated200Response();
        }
        if (fetchMode.kind === "defer") {
          const serverSeq = cmdSeq++;
          const issuedMs = (clockMs += 10);
          return new Promise<Response>((resolve, reject) => {
            deferredCalls.push({
              url,
              body,
              serverSeq,
              issuedMs,
              resolve,
              reject,
            });
          });
        }
        if (fetchMode.kind === "http_error") {
          return new Response(
            JSON.stringify({
              ok: false,
              error: {
                code: fetchMode.code,
                message: fetchMode.message,
              },
            }),
            {
              status: fetchMode.status,
              headers: { "Content-Type": "application/json" },
            },
          );
        }
        const action = String(body.action ?? "mission-start");
        return makeCommandResponse(
          action,
          fetchMode.phase,
          fetchMode.ackResult,
          fetchMode.detail ?? "",
        );
      },
    });

    const controller = createActuationController({
      telemetryStore,
      skgStore,
      client: realClient,
      now: () => clockMs,
    });
    controller.reconcileVehicle(skgStore.getVehicle(roverId));
    await controller.refreshSigningStatus();

    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);
    const reactiveProps = new SvelteMap<string, unknown>([
      ["candidateWaypoints", sampleWaypoints],
      ["committedWaypoints", null],
      ["committedProgressAttributed", true],
    ]);

    const app = mount(MissionPlannerDrawer, {
      target: hostEl,
      props: {
        open: true,
        drawerId: "mission-drawer-r3-fixed-banners",
        get selectedEntity() {
          return skgStore.getEntity(roverId);
        },
        telemetryStore,
        skgStore,
        actuationController: controller,
        controlClient: realClient,
        originAnchored: true,
        drawActive: false,
        draftVertices: [],
        get candidateWaypoints() {
          return reactiveProps.get(
            "candidateWaypoints",
          ) as typeof sampleWaypoints;
        },
        candidateMeta: null,
        get committedWaypoints() {
          return reactiveProps.get("committedWaypoints") as
            typeof sampleWaypoints | null;
        },
        get committedProgressAttributed() {
          return reactiveProps.get("committedProgressAttributed") as boolean;
        },
        onToggleDraw: vi.fn(),
        onClearDraft: vi.fn(),
        onStageCandidate: vi.fn(),
        onCommittedUpdate: (_vkey, wps) => {
          reactiveProps.set("committedWaypoints", wps);
        },
        onClose: vi.fn(),
        now: () => clockMs,
      },
    });
    flushSync();

    const flushMicro = async () => {
      await new Promise((resolve) => setTimeout(resolve, 0));
      flushSync();
    };

    const cmdStatus = () =>
      hostEl.querySelector<HTMLElement>(
        '[data-testid="mission-command-status"]',
      );
    const unknownBanner = () =>
      hostEl.querySelector<HTMLElement>(
        '[data-testid="mission-commit-unknown-banner"]',
      );
    const errBanner = () =>
      hostEl.querySelector<HTMLElement>('[data-testid="mission-error-banner"]');

    const EXPECTED_PAUSE_NETWORK_ERR =
      "Lost connection or reply while sending Pause. Pause may have reached the vehicle. Check Vehicle State and motion on the HUD before sending another command. Use any available stop control if it must stop.";
    const EXPECTED_PAUSE_TRUNCATED_ERR =
      "Received an unreadable host response for Pause. Pause may have reached the vehicle. Check Vehicle State and motion on the HUD before sending another command. Use any available stop control if it must stop.";
    const EXPECTED_PAUSE_COMMIT_UNKNOWN = `${COMMIT_UNKNOWN_BANNER_TEXT} No confirmation arrived for Pause. Pause may have reached the vehicle. Check Vehicle State and motion on the HUD before sending another command. Use any available stop control if it must stop.`;
    const EXPECTED_CLEAR_DENIED =
      "Vehicle denied the plan clear. A running mission must be paused first. Once Vehicle State is no longer Active, try the clear again.";
    const EXPECTED_UPLOAD_DENIED =
      "Vehicle denied the plan upload. A running mission must be paused first. Once Vehicle State is no longer Active, try the upload again.";
    const EXPECTED_START_CONFIRMED =
      "Last confirmed command: Start. Check Vehicle State for what the mission is doing now.";
    const EXPECTED_PAUSE_PENDING =
      "Pause sent. Wait for the vehicle to confirm it.";

    try {
      // 1. Overlapping older Start, Restart (via open Restart mission… disclosure), or Resume left open,
      //    then instant Pause fails (network_error and truncated_200):
      //    The Pause warning MUST stay visible after the older reply succeeds OR fails, in EITHER arrival order, with 1 POST per click!
      const openerCases = [
        {
          label: "Start",
          initialState: "not-started",
          expectedAction: "mission-start",
          triggerOpen: () => {
            hostEl
              .querySelector<HTMLButtonElement>(
                '[data-testid="mission-execution-row"] [data-testid="mission-start-btn"]',
              )!
              .click();
          },
        },
        {
          label: "Restart",
          initialState: "paused",
          expectedAction: "mission-start",
          triggerOpen: () => {
            const disc = hostEl.querySelector<HTMLDetailsElement>(
              '[data-testid="mission-restart-disclosure"]',
            )!;
            disc.open = true;
            flushSync();
            disc
              .querySelector<HTMLButtonElement>(
                '[data-testid="mission-start-btn"]',
              )!
              .click();
          },
        },
        {
          label: "Resume",
          initialState: "paused",
          expectedAction: "mission-continue",
          triggerOpen: () => {
            hostEl
              .querySelector<HTMLButtonElement>(
                '[data-testid="mission-resume-btn"]',
              )!
              .click();
          },
        },
      ] as const;

      for (const opener of openerCases) {
        for (const pauseFailure of [
          "network_error",
          "truncated_200",
        ] as const) {
          const expectedPauseBanner =
            pauseFailure === "network_error"
              ? EXPECTED_PAUSE_NETWORK_ERR
              : EXPECTED_PAUSE_TRUNCATED_ERR;
          const expectedTitleCode =
            pauseFailure === "network_error" ? "network_error" : "http_200";

          for (const olderOutcome of [
            "confirmed",
            "network_error",
            "truncated_200",
          ] as const) {
            for (const order of ["pause_first", "older_first"] as const) {
              clockMs += 20;
              putRover(
                {
                  "uxs.authority.state": "companion-autonomous",
                  "uxs.health.armed": true,
                  "uxs.mission.state": opener.initialState,
                  "uxs.mission.seq": opener.initialState === "paused" ? 1 : 0,
                  "uxs.mission.total": 4,
                },
                clockMs,
              );
              flushSync();

              fetchMode = { kind: "defer" };
              const countBefore = fetchCalls.length;
              opener.triggerOpen();
              flushSync();
              expect(fetchCalls).toHaveLength(countBefore + 1);
              expect(fetchCalls.at(-1)?.body.action).toBe(
                opener.expectedAction,
              );
              const olderCall = deferredCalls.shift()!;

              // Stop-exempt Pause stays enabled while older Start/Restart/Resume POST is open:
              const pauseBtn = hostEl.querySelector<HTMLButtonElement>(
                '[data-testid="mission-pause-btn"]',
              )!;
              expect(pauseBtn.disabled).toBe(false);
              pauseBtn.click();
              flushSync();
              expect(fetchCalls).toHaveLength(countBefore + 2);
              expect(fetchCalls.at(-1)?.body.action).toBe("mission-pause");
              const pauseCall = deferredCalls.shift()!;

              const settlePause = async () => {
                if (pauseFailure === "network_error") {
                  pauseCall.reject(new TypeError("Failed to fetch"));
                } else {
                  pauseCall.resolve(makeTruncated200Response());
                }
                await flushMicro();
              };

              const settleOlder = async () => {
                if (olderOutcome === "confirmed") {
                  olderCall.resolve(
                    makeCommandResponse(
                      opener.expectedAction,
                      "confirmed",
                      0,
                      "Accepted by vehicle",
                      olderCall,
                    ),
                  );
                } else if (olderOutcome === "network_error") {
                  olderCall.reject(new TypeError("Failed to fetch"));
                } else {
                  olderCall.resolve(makeTruncated200Response());
                }
                await flushMicro();
              };

              if (order === "pause_first") {
                await settlePause();
                expect(errBanner()?.textContent).toBe(expectedPauseBanner);
                expect(errBanner()?.getAttribute("title")).toContain(
                  expectedTitleCode,
                );
                await settleOlder();
              } else {
                await settleOlder();
                await settlePause();
              }

              // Strictly 2 POSTs total (1 opener + 1 Pause), and the Pause warning stays visible!
              expect(fetchCalls).toHaveLength(countBefore + 2);
              expect(errBanner()?.getAttribute("role")).toBe("alert");
              expect(errBanner()?.textContent).toBe(expectedPauseBanner);
              expect(errBanner()?.getAttribute("title")).toContain(
                expectedTitleCode,
              );
              if (olderOutcome === "confirmed") {
                const expectedConfirmedName =
                  opener.expectedAction === "mission-continue"
                    ? "Resume"
                    : "Start";
                expect(cmdStatus()?.textContent).toBe(
                  `Last confirmed command: ${expectedConfirmedName}. Check Vehicle State for what the mission is doing now.`,
                );
              }
            }
          }
        }
      }

      // 2. Pause reaches commit_unknown while older Start, Restart, or Resume POST is open:
      //    The commit_unknown alert appears immediately while the older POST is open and stays visible after it settles!
      for (const opener of openerCases) {
        for (const olderSettle of ["confirmed", "network_error"] as const) {
          clockMs += 20;
          putRover(
            {
              "uxs.authority.state": "companion-autonomous",
              "uxs.health.armed": true,
              "uxs.mission.state": opener.initialState,
              "uxs.mission.seq": opener.initialState === "paused" ? 1 : 0,
              "uxs.mission.total": 4,
            },
            clockMs,
          );
          flushSync();

          fetchMode = { kind: "defer" };
          const countBefore = fetchCalls.length;
          opener.triggerOpen();
          flushSync();
          const olderCall = deferredCalls.shift()!;

          hostEl
            .querySelector<HTMLButtonElement>(
              '[data-testid="mission-pause-btn"]',
            )!
            .click();
          flushSync();
          const pauseCall = deferredCalls.shift()!;
          expect(fetchCalls).toHaveLength(countBefore + 2);

          // Resolve Pause with commit_unknown while olderCall is STILL open:
          pauseCall.resolve(
            makeCommandResponse(
              "mission-pause",
              "commit_unknown",
              -1,
              "COMMAND_ACK timeout",
              pauseCall,
            ),
          );
          await flushMicro();

          expect(unknownBanner()?.getAttribute("role")).toBe("alert");
          expect(unknownBanner()?.textContent).toBe(
            EXPECTED_PAUSE_COMMIT_UNKNOWN,
          );
          expect(unknownBanner()?.getAttribute("title")).toBe(
            "mission-pause: commit_unknown (COMMAND_ACK timeout)",
          );

          // Settle olderCall and confirm Pause's commit_unknown alert stays visible:
          if (olderSettle === "confirmed") {
            olderCall.resolve(
              makeCommandResponse(
                opener.expectedAction,
                "confirmed",
                0,
                "Accepted by vehicle",
                olderCall,
              ),
            );
          } else {
            olderCall.reject(new TypeError("Failed to fetch"));
          }
          await flushMicro();

          expect(unknownBanner()?.textContent).toBe(
            EXPECTED_PAUSE_COMMIT_UNKNOWN,
          );
          expect(unknownBanner()?.getAttribute("title")).toBe(
            "mission-pause: commit_unknown (COMMAND_ACK timeout)",
          );
        }
      }

      // 3. Denial and receipt text is identical when Active, with Pause awaiting its ACK (phase: "pending"),
      //    with the telemetry link lost, and under RC override (direct-crsf-override) — zero live-state branches:
      // (a) Confirmed Start receipt across Active, Complete, No Plan, link_lost, and RC override:
      clockMs += 20;
      putRover(
        {
          "uxs.authority.state": "companion-autonomous",
          "uxs.health.armed": true,
          "uxs.mission.state": "not-started",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 4,
        },
        clockMs,
      );
      flushSync();
      fetchMode = {
        kind: "command_json",
        phase: "confirmed",
        ackResult: 0,
        detail: "Accepted by vehicle",
      };
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-execution-row"] [data-testid="mission-start-btn"]',
        )!
        .click();
      await flushMicro();
      expect(cmdStatus()?.textContent).toBe(EXPECTED_START_CONFIRMED);

      putRover(
        { "uxs.mission.state": "active", "uxs.mission.seq": 1 },
        (clockMs += 10),
      );
      flushSync();
      expect(cmdStatus()?.textContent).toBe(EXPECTED_START_CONFIRMED);

      // Active + 409 Clear Plan denial and 409 Upload Plan denial:
      fetchMode = {
        kind: "http_error",
        status: 409,
        code: "mission_denied",
        message: "mission transfer denied by vehicle (MAV_MISSION_DENIED)",
      };
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-clear-btn"]')!
        .click();
      await flushMicro();
      expect(errBanner()?.textContent).toBe(EXPECTED_CLEAR_DENIED);
      expect(cmdStatus()?.textContent).toBe(EXPECTED_START_CONFIRMED);

      // Active + WS #1 link_lost: receipt and 409 clear denial stay identical!
      emitLinkEvent("link_lost");
      flushSync();
      expect(cmdStatus()?.textContent).toBe(EXPECTED_START_CONFIRMED);
      expect(errBanner()?.textContent).toBe(EXPECTED_CLEAR_DENIED);
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      await flushMicro();
      expect(errBanner()?.textContent).toBe(EXPECTED_UPLOAD_DENIED);
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-clear-btn"]')!
        .click();
      await flushMicro();
      expect(errBanner()?.textContent).toBe(EXPECTED_CLEAR_DENIED);

      // Active + P1 RC override (direct-crsf-override): receipt and 409 clear/upload denials stay identical!
      emitLinkEvent("link_restored");
      putRover(
        {
          "uxs.authority.state": "direct-crsf-override",
          "uxs.mission.state": "active",
          "uxs.mission.seq": 1,
          "uxs.mission.total": 4,
        },
        (clockMs += 10),
      );
      flushSync();
      expect(cmdStatus()?.textContent).toBe(EXPECTED_START_CONFIRMED);
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      await flushMicro();
      expect(errBanner()?.textContent).toBe(EXPECTED_UPLOAD_DENIED);
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-clear-btn"]')!
        .click();
      await flushMicro();
      expect(errBanner()?.textContent).toBe(EXPECTED_CLEAR_DENIED);

      // Active + Pause awaiting its wire ACK (HTTP returns phase: "pending"):
      // status shows "Pause sent. Wait for the vehicle to confirm it." while 409 clear and upload denials stay identical!
      putRover(
        {
          "uxs.authority.state": "companion-autonomous",
          "uxs.mission.state": "active",
          "uxs.mission.seq": 1,
          "uxs.mission.total": 4,
        },
        (clockMs += 10),
      );
      flushSync();
      fetchMode = {
        kind: "command_json",
        phase: "pending",
        ackResult: -1,
        detail: "awaiting COMMAND_ACK",
      };
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-pause-btn"]')!
        .click();
      await flushMicro();
      expect(cmdStatus()?.textContent).toBe(EXPECTED_PAUSE_PENDING);
      expect(cmdStatus()?.getAttribute("title")).toBe(
        "mission-pause: pending (awaiting COMMAND_ACK)",
      );

      fetchMode = {
        kind: "http_error",
        status: 409,
        code: "mission_denied",
        message: "mission transfer denied by vehicle (MAV_MISSION_DENIED)",
      };
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-clear-btn"]')!
        .click();
      await flushMicro();
      expect(cmdStatus()?.textContent).toBe(EXPECTED_PAUSE_PENDING);
      expect(errBanner()?.textContent).toBe(EXPECTED_CLEAR_DENIED);

      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      await flushMicro();
      expect(cmdStatus()?.textContent).toBe(EXPECTED_PAUSE_PENDING);
      expect(errBanner()?.textContent).toBe(EXPECTED_UPLOAD_DENIED);

      // 4. Fixed outcome table coverage for remaining outcomes (Start/Resume rejected & preempted, Pause preempted,
      //    Start/Resume unknown HTTP failures vs Upload/Clear transfer failures, transfer cancelled, clear timed out, vehicle_disarmed):
      // Clear timed out (504 mission_commit_unknown):
      fetchMode = {
        kind: "http_error",
        status: 504,
        code: "mission_commit_unknown",
        message: "clear read-back timed out",
      };
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-clear-btn"]')!
        .click();
      await flushMicro();
      expect(errBanner()?.textContent).toBe(
        "Plan clear timed out before read-back confirmation. The stored plan is uncertain. Check Vehicle State, and make sure the mission is not Active, before clearing again.",
      );

      // Transfer cancelled on upload and clear:
      fetchMode = {
        kind: "http_error",
        status: 409,
        code: "mission_cancelled",
        message: "MAV_MISSION_OPERATION_CANCELLED",
      };
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      await flushMicro();
      expect(errBanner()?.textContent).toBe(
        "Plan upload was cancelled because a mission started on the vehicle. A running mission must be paused first. Once Vehicle State is no longer Active, try the upload again.",
      );
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-clear-btn"]')!
        .click();
      await flushMicro();
      expect(errBanner()?.textContent).toBe(
        "Plan clear was cancelled because a mission started on the vehicle. A running mission must be paused first. Once Vehicle State is no longer Active, try the clear again.",
      );

      // vehicle_disarmed HTTP error:
      putRover(
        {
          "uxs.mission.state": "paused",
          "uxs.mission.seq": 1,
          "uxs.mission.total": 4,
        },
        (clockMs += 10),
      );
      // Settle prior pending command in actuationController by confirming Pause first:
      fetchMode = {
        kind: "command_json",
        phase: "confirmed",
        ackResult: 0,
        detail: "Accepted",
      };
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-pause-btn"]')!
        .click();
      // Pause is disabled when already paused; switch to active briefly to confirm Pause, then paused:
      putRover({ "uxs.mission.state": "active" }, (clockMs += 5));
      flushSync();
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-pause-btn"]')!
        .click();
      await flushMicro();
      putRover({ "uxs.mission.state": "paused" }, (clockMs += 5));
      flushSync();

      fetchMode = {
        kind: "http_error",
        status: 409,
        code: "vehicle_disarmed",
        message: "vehicle is disarmed",
      };
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-resume-btn"]')!
        .click();
      await flushMicro();
      expect(errBanner()?.textContent).toBe(
        "The vehicle is not armed. It must be armed before a mission can start or resume.",
      );

      // Start/Resume rejected and Pause/Resume preempted fixed copy (clear stored error via spacing edit first):
      putRover({ "uxs.mission.state": "paused" }, (clockMs += 10));
      flushSync();
      const spacingInput = hostEl.querySelector<HTMLInputElement>(
        '[data-testid="mission-spacing-input"]',
      )!;
      spacingInput.value = "12";
      spacingInput.dispatchEvent(new Event("input", { bubbles: true }));
      flushSync();

      fetchMode = {
        kind: "command_json",
        phase: "rejected",
        ackResult: 2,
        detail: "MAV_RESULT_DENIED",
      };
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-resume-btn"]')!
        .click();
      await flushMicro();
      expect(errBanner()?.textContent).toBe(
        "Vehicle denied Resume. Check Vehicle State and the reasons shown under the mission controls before trying again.",
      );

      // Transitioning to Ready/Disarmed/No Plan does not mutate the fixed Resume rejection banner:
      putRover(
        {
          "uxs.health.armed": false,
          "uxs.mission.state": "no-mission",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 0,
        },
        (clockMs += 10),
      );
      flushSync();
      expect(errBanner()?.textContent).toBe(
        "Vehicle denied Resume. Check Vehicle State and the reasons shown under the mission controls before trying again.",
      );

      // Preempted Pause (link loss & authority change) vs preempted Start:
      putRover(
        {
          "uxs.health.armed": true,
          "uxs.mission.state": "active",
          "uxs.mission.seq": 1,
          "uxs.mission.total": 4,
        },
        (clockMs += 10),
      );
      flushSync();
      fetchMode = {
        kind: "command_json",
        phase: "preempted",
        ackResult: -1,
        detail: "Preempted by vehicle link loss",
      };
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-pause-btn"]')!
        .click();
      await flushMicro();
      expect(cmdStatus()?.textContent).toBe(
        "Pause command was interrupted by telemetry link loss before confirmation. The vehicle may still be moving. Check Vehicle State and motion on the HUD, and use any available stop control if it must stop.",
      );

      putRover(
        {
          "uxs.mission.state": "not-started",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 4,
        },
        (clockMs += 10),
      );
      flushSync();
      fetchMode = {
        kind: "command_json",
        phase: "preempted",
        ackResult: -1,
        detail: "Preempted by direct-crsf-override",
      };
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-execution-row"] [data-testid="mission-start-btn"]',
        )!
        .click();
      await flushMicro();
      expect(cmdStatus()?.textContent).toBe(
        "Start command was interrupted by a control authority change before confirmation. Check Vehicle State and the reasons shown under the mission controls before trying again.",
      );

      // Execution vs transfer truncated_200 & network_error separation:
      fetchMode = { kind: "network_error" };
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-execution-row"] [data-testid="mission-start-btn"]',
        )!
        .click();
      await flushMicro();
      expect(errBanner()?.textContent).toBe(
        "Lost connection or reply while sending Start. Start may have reached the vehicle. Check Vehicle State and motion on the HUD before sending another command.",
      );

      reactiveProps.set("candidateWaypoints", sampleWaypoints);
      flushSync();
      fetchMode = { kind: "truncated_200" };
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      await flushMicro();
      expect(errBanner()?.textContent).toBe(
        "Received an unreadable or mismatched mission response from the host — vehicle plan state could not be verified. Check Vehicle State before uploading or clearing the plan again.",
      );
    } finally {
      unmount(app);
      hostEl.remove();
      controller.dispose();
      telemetryStore.disconnect();
      skgStore.disconnect();
    }
  });

  // spec: cop-ui / Convex boustrophedon survey generation, 2D SITL mission planning drawer, and live progress overlay
  it("restores stored vehicle routes once on selection across Active, Paused, Ready, and Complete states, preserves restored routes across Fleet/Vehicle and map/split remounts while keeping draft/editor state component-local, rejects out-of-range lat_e7/lon_e7 before publication, never auto-retries failed/indeterminate/empty read-backs, supports manual Read Plan recovery, and keeps Pause stop-exempt during in-flight downloads", async () => {
    let clockMs = Date.parse("2026-12-31T16:00:00.000Z");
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
    const viewportStore = createViewportStore({ skgStore });
    telemetryStore.connect();
    skgStore.connect();
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();

    const roverAKey = "v4-127-0-0-1-p14561-s2";
    const roverBKey = "v4-127-0-0-1-p14562-s2";
    const roverAId = `boxbotix.local.robotics.uxs.vehicle.${roverAKey}`;
    const roverBId = `boxbotix.local.robotics.uxs.vehicle.${roverBKey}`;
    let rev = 1;

    const putPeerMission = (
      vehicleKey: string,
      missionPredicates: Record<string, unknown>,
      missionObsIso: string,
      reachedObsIso = missionObsIso,
    ) => {
      const obsIso = new Date(clockMs - 10).toISOString();
      const base = buildVehicleStoredPayload(
        2,
        {
          "uxs.domain.kind": "rover",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.authority.state": "companion-autonomous",
          "uxs.mode.companion": "autonomous-velocity",
          "uxs.kinematics.ned": [1, 0, 0],
          "geo.location.latitude": 37.7749,
          "geo.location.longitude": -122.4194,
          "geo.location.altitude": 0,
          ...missionPredicates,
        },
        { vehicleKey, observedAt: obsIso },
      );
      const patchedTriples = base.triples.map((t) => {
        if (t.predicate === "uxs.mission.reachedseq") {
          return { ...t, timestamp: reachedObsIso };
        }
        if (t.predicate.startsWith("uxs.mission.")) {
          return { ...t, timestamp: missionObsIso };
        }
        return t;
      });
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: base.id,
          revision: rev++,
          payload: { ...base, triples: patchedTriples },
        }),
      );
    };

    const route4Wps = [
      {
        seq: 0,
        frame: "global-relative-alt-int" as const,
        lat_e7: 377_749_500,
        lon_e7: -1_224_193_500,
        alt_m: 0,
        accept_radius_m: 0,
        yaw_deg: null,
      },
      {
        seq: 1,
        frame: "global-relative-alt-int" as const,
        lat_e7: 377_750_000,
        lon_e7: -1_224_193_500,
        alt_m: 0,
        accept_radius_m: 0,
        yaw_deg: null,
      },
      {
        seq: 2,
        frame: "global-relative-alt-int" as const,
        lat_e7: 377_750_000,
        lon_e7: -1_224_193_000,
        alt_m: 0,
        accept_radius_m: 0,
        yaw_deg: null,
      },
      {
        seq: 3,
        frame: "global-relative-alt-int" as const,
        lat_e7: 377_749_500,
        lon_e7: -1_224_193_000,
        alt_m: 0,
        accept_radius_m: 0,
        yaw_deg: null,
      },
    ];
    const route3Wps = route4Wps.slice(0, 3);

    // Seed Rover A Active mid-run (WP 3 / 4, Last Reached WP 2 observed BEFORE #42)
    // and Rover B Paused mid-run (WP 3 / 3, Last Reached WP 2 observed BEFORE #42).
    putPeerMission(
      roverAKey,
      {
        "uxs.mission.state": "active",
        "uxs.mission.seq": 2,
        "uxs.mission.total": 4,
        "uxs.mission.reachedseq": 1,
      },
      "2026-12-31T15:59:55.200000000Z",
      "2026-12-31T15:59:50.100000000Z",
    );
    putPeerMission(
      roverBKey,
      {
        "uxs.mission.state": "paused",
        "uxs.mission.seq": 2,
        "uxs.mission.total": 3,
        "uxs.mission.reachedseq": 1,
      },
      "2026-12-31T15:59:58.500000000Z",
      "2026-12-31T15:59:45.000000000Z",
    );
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: rev,
      }),
    );

    for (const [vkey, ep] of [
      [roverAKey, "127.0.0.1:14561"],
      [roverBKey, "127.0.0.1:14562"],
    ] as const) {
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "kinematics",
          sysid: 2,
          vehicle_key: vkey,
          endpoint: ep,
          seq: 1,
          timestamp_ms: clockMs - 5,
          ned: [0, 0, 0],
          vel: [0, 0, 0],
          att: [0, 0, 0],
          lat_lon_alt: [37.7749, -122.4194, 0],
          has_global_pos: true,
        }),
      );
    }

    const downloadCalls: ControlMissionDownloadRequest[] = [];
    const commandCalls: ControlCommandRequest[] = [];
    const deferredDownloads: Array<{
      readonly req: ControlMissionDownloadRequest;
      resolve: (
        resp: ControlResponse<ControlMissionDownloadWireResult>,
      ) => void;
    }> = [];
    let deferDownloads = false;
    let nextDownloadResp: ControlResponse<ControlMissionDownloadWireResult> | null =
      null;

    // Route downloadMission through createControlClient's wire validator so HTTP JSON
    // validation (including inclusive / out-of-range lat_e7 & lon_e7) runs end-to-end!
    let nextRawDownloadJson: unknown = null;
    const wireValidatingClient = createControlClient({
      baseUrl: "http://127.0.0.1:18080",
      fetchImpl: (async (_url, init) => {
        const parsedReq = JSON.parse(
          String(init?.body ?? "{}"),
        ) as ControlMissionDownloadRequest;
        downloadCalls.push(parsedReq);
        if (nextRawDownloadJson !== null) {
          const body = nextRawDownloadJson;
          nextRawDownloadJson = null;
          return new Response(JSON.stringify(body), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          });
        }
        const items =
          parsedReq.vehicle_id === roverBKey ? route3Wps : route4Wps;
        return new Response(
          JSON.stringify({
            ok: true,
            result: {
              sysid: parsedReq.sysid ?? 2,
              vehicle_id: parsedReq.vehicle_id,
              count: items.length,
              items,
            },
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }) as typeof fetch,
    });

    const controlClient: ControlClient = {
      async submitTeleop(req) {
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
      async submitCommand(req) {
        commandCalls.push(req);
        return {
          ok: true,
          result: {
            command_id: `boxbotix.local.robotics.uxs.command.dl${rev++}`,
            sysid: req.sysid,
            vehicle_id: req.vehicle_id,
            cmd_id: req.action === "mission-pause" ? 193 : 300,
            action: req.action,
            phase: "confirmed",
            ack_result: 0,
            detail: "accepted",
            issued_ms: clockMs,
          },
        };
      },
      downloadMission(req) {
        if (deferDownloads) {
          downloadCalls.push(req);
          return new Promise((resolve) => {
            deferredDownloads.push({ req, resolve });
          });
        }
        if (nextDownloadResp !== null) {
          downloadCalls.push(req);
          const out = nextDownloadResp;
          nextDownloadResp = null;
          return Promise.resolve(out);
        }
        return wireValidatingClient.downloadMission!(req);
      },
      async clearMission(req) {
        return {
          ok: true,
          result: { sysid: req.sysid ?? 2, vehicle_id: req.vehicle_id },
        };
      },
    };

    interface PaintedStroke {
      readonly points: ReadonlyArray<readonly [number, number]>;
      readonly strokeStyle: string;
      readonly lineWidth: number;
      readonly lineDash: readonly number[];
      readonly arcs: ReadonlyArray<{
        readonly x: number;
        readonly y: number;
        readonly r: number;
      }>;
    }
    const paintedStrokes: PaintedStroke[] = [];
    const createRecording2dCtx = (): CanvasRenderingContext2D => {
      let curPts: Array<readonly [number, number]> = [];
      let curArcs: Array<{ x: number; y: number; r: number }> = [];
      let curDash: number[] = [];
      const stack: Array<{
        strokeStyle: string;
        lineWidth: number;
        lineDash: number[];
      }> = [];
      const state: Record<string, unknown> = {
        strokeStyle: "#000000",
        fillStyle: "#000000",
        lineWidth: 1,
        globalAlpha: 1,
        font: "12px monospace",
        save() {
          stack.push({
            strokeStyle: String(state.strokeStyle),
            lineWidth: Number(state.lineWidth),
            lineDash: [...curDash],
          });
        },
        restore() {
          const top = stack.pop();
          if (top) {
            state.strokeStyle = top.strokeStyle;
            state.lineWidth = top.lineWidth;
            curDash = top.lineDash;
          }
        },
        clearRect() {
          paintedStrokes.length = 0;
        },
        setLineDash(d: readonly number[]) {
          curDash = [...d];
        },
        getLineDash() {
          return [...curDash];
        },
        beginPath() {
          curPts = [];
          curArcs = [];
        },
        moveTo(x: number, y: number) {
          curPts.push([x, y]);
        },
        lineTo(x: number, y: number) {
          curPts.push([x, y]);
        },
        arc(x: number, y: number, r: number) {
          curArcs.push({ x, y, r });
        },
        stroke() {
          paintedStrokes.push({
            points: [...curPts],
            strokeStyle: String(state.strokeStyle).toLowerCase(),
            lineWidth: Number(state.lineWidth),
            lineDash: [...curDash],
            arcs: [...curArcs],
          });
        },
        measureText(text: string) {
          return { width: text.length * 7 };
        },
      };
      return new Proxy(state, {
        get(target, prop) {
          return prop in target ? target[prop as string] : () => {};
        },
        set(target, prop, val) {
          target[prop as string] = val;
          return true;
        },
      }) as unknown as CanvasRenderingContext2D;
    };

    const recCtx = createRecording2dCtx();
    const noop2dCtx = new Proxy(
      {
        strokeStyle: "#000000",
        fillStyle: "#000000",
        lineWidth: 1,
        globalAlpha: 1,
        font: "12px monospace",
        measureText: (text: string) => ({ width: text.length * 7 }),
      },
      {
        get(target, prop) {
          return prop in target
            ? target[prop as keyof typeof target]
            : () => {};
        },
        set(target, prop, val) {
          (target as Record<string, unknown>)[prop as string] = val;
          return true;
        },
      },
    ) as unknown as CanvasRenderingContext2D;
    const getContextSpy = vi
      .spyOn(HTMLCanvasElement.prototype, "getContext")
      .mockImplementation(function (
        this: HTMLCanvasElement,
        contextId: string,
      ) {
        if (contextId !== "2d") {
          return null;
        }
        return this.classList.contains("safety-hud-canvas")
          ? recCtx
          : noop2dCtx;
      } as typeof HTMLCanvasElement.prototype.getContext);
    let nextRafId = 1;
    const activeRafCallbacks = new Map<number, FrameRequestCallback>();
    const rafSpy = vi
      .spyOn(window, "requestAnimationFrame")
      .mockImplementation((cb) => {
        const id = nextRafId++;
        activeRafCallbacks.set(id, cb);
        return id;
      });
    const cafSpy = vi
      .spyOn(window, "cancelAnimationFrame")
      .mockImplementation((id) => {
        activeRafCallbacks.delete(id);
      });

    const missionPlanStore = createMissionPlanStore();

    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);
    const shellApp = mount(WorkspaceShell, {
      target: hostEl,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        controlClient,
        missionPlanStore,
        now: () => clockMs,
      },
    });
    flushSync();

    const flushMicro = async () => {
      await new Promise((resolve) => setTimeout(resolve, 0));
      flushSync();
    };
    const stubActiveOverlayRect = () => {
      for (const canvas of hostEl.querySelectorAll<HTMLCanvasElement>(
        "canvas",
      )) {
        vi.spyOn(canvas, "getBoundingClientRect").mockReturnValue({
          left: 0,
          top: 0,
          right: 640,
          bottom: 480,
          width: 640,
          height: 480,
          x: 0,
          y: 0,
          toJSON: () => ({}),
        });
      }
      return hostEl.querySelector<HTMLCanvasElement>(".safety-hud-canvas");
    };
    const paintFrame = () => {
      stubActiveOverlayRect();
      clockMs += 16;
      paintedStrokes.length = 0;
      for (const [id, cb] of [...activeRafCallbacks.entries()]) {
        activeRafCallbacks.delete(id);
        cb(clockMs);
      }
      flushSync();
    };
    const countRemainingLegs = () =>
      paintedStrokes.filter(
        (s) =>
          s.strokeStyle === "#38bdf8" &&
          s.lineWidth === 2.5 &&
          s.lineDash.length === 0 &&
          s.points.length === 2 &&
          s.arcs.length === 0,
      ).length;
    const countReachedLegs = () =>
      paintedStrokes.filter(
        (s) =>
          s.strokeStyle === "#818cf8" &&
          s.lineDash.length === 0 &&
          s.points.length === 2 &&
          s.arcs.length === 0,
      ).length;
    const countActiveTargetRings = () =>
      paintedStrokes.filter(
        (s) =>
          s.strokeStyle === "#a78bfa" &&
          s.lineDash.length === 0 &&
          s.arcs.length === 1 &&
          s.arcs[0]!.r === 8,
      ).length;

    try {
      // 1. Unselected Fleet startup: zero automatic downloads!
      await flushMicro();
      expect(downloadCalls).toHaveLength(0);

      // Select Rover A (Active, WP 3 / 4, Last Reached WP 2) on Fleet (CopWorkspace):
      // downloads once and draws 1 reached leg + 2 remaining legs + 1 active target ring!
      viewportStore.selectEntity(roverAId);
      flushSync();
      await flushMicro();
      expect(downloadCalls).toEqual([{ sysid: 2, vehicle_id: roverAKey }]);
      expect({
        committedCount:
          missionPlanStore.getCommitted(roverAKey)?.waypoints.length ?? null,
        notice: missionPlanStore.getTransferNotice(roverAKey),
        error: missionPlanStore.getTransferError(roverAKey),
      }).toEqual({ committedCount: 4, notice: null, error: null });
      paintFrame();
      expect(countReachedLegs()).toBe(1);
      expect(countRemainingLegs()).toBe(2);
      expect(countActiveTargetRings()).toBe(1);

      // 2. Switch Fleet -> Vehicle (PilotWorkspace) and toggle map <-> split layout:
      //    preserves restored route with ZERO extra downloadMission calls, while keeping
      //    unfinished draft vertices / candidates local to TacticalCanvas and survey inputs /
      //    local editing errors local to MissionPlannerDrawer!
      viewportStore.setWorkspace("pilot");
      viewportStore.setPilotLayout("split");
      flushSync();
      await flushMicro();
      expect(downloadCalls).toHaveLength(1);
      paintFrame();
      expect(countReachedLegs()).toBe(1);
      expect(countRemainingLegs()).toBe(2);
      expect(countActiveTargetRings()).toBe(1);

      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-drawer-toggle"]',
        )!
        .click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="mission-transfer-status"]')
          ?.textContent,
      ).toBe("Restored 4 waypoints from vehicle (read-back confirmed)");
      expect(
        hostEl.querySelector('[data-testid="mission-state-label"]')
          ?.textContent,
      ).toBe("Active");
      expect(
        hostEl.querySelector('[data-testid="mission-waypoint-progress"]')
          ?.textContent,
      ).toContain("WP 3 / 4");
      expect(
        hostEl.querySelector('[data-testid="mission-reached-progress"]')
          ?.textContent,
      ).toBe("WP 2");

      // Place a draft corner on TacticalCanvas and stage a local editing error + spacing input in MissionPlannerDrawer:
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-draw-area-btn"]',
        )!
        .click();
      flushSync();
      const splitOverlay = stubActiveOverlayRect()!;
      splitOverlay.dispatchEvent(
        new PointerEvent("pointerdown", {
          button: 0,
          clientX: 300,
          clientY: 220,
          pointerId: 1,
          bubbles: true,
        }),
      );
      splitOverlay.dispatchEvent(
        new PointerEvent("pointerup", {
          button: 0,
          clientX: 300,
          clientY: 220,
          pointerId: 1,
          bubbles: true,
        }),
      );
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="mission-draft-summary"]')
          ?.textContent,
      ).toContain("1 corner placed");

      const spacingEl = hostEl.querySelector<HTMLInputElement>(
        '[data-testid="mission-spacing-input"]',
      )!;
      spacingEl.value = "";
      spacingEl.dispatchEvent(new Event("input", { bubbles: true }));
      flushSync();
      // Place 2 more corners so Generate Sweep is clickable to trigger local editing error:
      for (const [cx, cy] of [
        [360, 220],
        [360, 280],
      ] as const) {
        splitOverlay.dispatchEvent(
          new PointerEvent("pointerdown", {
            button: 0,
            clientX: cx,
            clientY: cy,
            pointerId: 1,
            bubbles: true,
          }),
        );
        splitOverlay.dispatchEvent(
          new PointerEvent("pointerup", {
            button: 0,
            clientX: cx,
            clientY: cy,
            pointerId: 1,
            bubbles: true,
          }),
        );
      }
      flushSync();
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-generate-btn"]',
        )!
        .click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="mission-error-banner"]')
          ?.textContent,
      ).toContain("required numeric values");

      // Swap pilotLayout split -> map (remounting TacticalCanvas + MissionPlannerDrawer):
      // committed route & restored transfer status survive with 0 extra downloads, while unfinished draft/editor state resets!
      viewportStore.setPilotLayout("map");
      flushSync();
      await flushMicro();
      expect(downloadCalls).toHaveLength(1);
      paintFrame();
      expect(countReachedLegs()).toBe(1);
      expect(countRemainingLegs()).toBe(2);
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-drawer-toggle"]',
        )!
        .click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="mission-transfer-status"]')
          ?.textContent,
      ).toBe("Restored 4 waypoints from vehicle (read-back confirmed)");
      expect(
        hostEl.querySelector('[data-testid="mission-draft-summary"]')
          ?.textContent,
      ).toContain("Click Draw Area");
      expect(
        hostEl.querySelector<HTMLInputElement>(
          '[data-testid="mission-spacing-input"]',
        )?.value,
      ).toBe("10");
      expect(
        hostEl.querySelector('[data-testid="mission-error-banner"]'),
      ).toBeNull();

      // 3. Colliding peer Rover B (Paused, WP 3 / 3, Last Reached WP 2 with reachedObs < missionObs):
      //    restores 3-waypoint route once, enables Resume, and paints 1 reached + 1 remaining leg!
      viewportStore.selectEntity(roverBId);
      flushSync();
      await flushMicro();
      expect(downloadCalls).toHaveLength(2);
      expect(downloadCalls[1]).toEqual({ sysid: 2, vehicle_id: roverBKey });
      paintFrame();
      expect(countReachedLegs()).toBe(1);
      expect(countRemainingLegs()).toBe(1);
      expect(countActiveTargetRings()).toBe(1);
      expect(
        hostEl.querySelector('[data-testid="mission-transfer-status"]')
          ?.textContent,
      ).toBe("Restored 3 waypoints from vehicle (read-back confirmed)");
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-resume-btn"]',
        )?.disabled,
      ).toBe(false);

      // 4. Ready ("not-started") with stale pre-ready reachedseq + Complete state restoration:
      //    First transition Rover B through no-mission so auto-read latch resets cleanly.
      putPeerMission(
        roverBKey,
        {
          "uxs.mission.state": "no-mission",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 65535,
        },
        new Date(clockMs + 100).toISOString(),
      );
      flushSync();
      paintFrame();
      expect(countReachedLegs()).toBe(0);
      expect(countRemainingLegs()).toBe(0);
      expect(downloadCalls).toHaveLength(2);

      // Second station uploads a Ready 3-waypoint plan while stale reachedseq=1 remained earlier:
      putPeerMission(
        roverBKey,
        {
          "uxs.mission.state": "not-started",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 3,
          "uxs.mission.reachedseq": 1,
        },
        "2026-12-31T16:00:05.000000000Z",
        "2026-12-31T16:00:01.000000000Z",
      );
      flushSync();
      await flushMicro();
      expect(downloadCalls).toHaveLength(3);
      paintFrame();
      expect(countReachedLegs()).toBe(0);
      expect(countRemainingLegs()).toBe(2);
      expect(countActiveTargetRings()).toBe(1);
      expect(
        hostEl.querySelector('[data-testid="mission-reached-progress"]')
          ?.textContent,
      ).toBe("None");

      // Advance Rover B to Complete (seq=2, reachedseq=2): all 2 legs painted reached, 0 active rings!
      putPeerMission(
        roverBKey,
        {
          "uxs.mission.state": "complete",
          "uxs.mission.seq": 2,
          "uxs.mission.total": 3,
          "uxs.mission.reachedseq": 2,
        },
        "2026-12-31T16:00:10.000000000Z",
        "2026-12-31T16:00:10.000000000Z",
      );
      flushSync();
      paintFrame();
      expect(downloadCalls).toHaveLength(3);
      expect(countReachedLegs()).toBe(2);
      expect(countRemainingLegs()).toBe(0);
      expect(countActiveTargetRings()).toBe(0);

      // 5. Out-of-range lat_e7/lon_e7 rejected before route publication + non-retried failed (409/503/0),
      //    indeterminate (504/502), and count=0 read-backs across 4 Hz SKG updates, waypoint advances,
      //    and layout/workspace switches + manual Read Plan recovery!
      clockMs = Date.parse("2026-12-31T16:00:15.000Z");
      const resetRoverBForNewAutoAttempt = () => {
        putPeerMission(
          roverBKey,
          {
            "uxs.mission.state": "no-mission",
            "uxs.mission.seq": 0,
            "uxs.mission.total": 65535,
          },
          new Date((clockMs += 200)).toISOString(),
        );
        flushSync();
      };

      // (a) Out-of-range lat_e7 (-900000001, 900000001) and lon_e7 (-1800000001, 1800000001) rejected before route publication:
      for (const badCoordItem of [
        { ...route3Wps[0]!, lat_e7: MIN_MISSION_LAT_E7 - 1 },
        { ...route3Wps[0]!, lat_e7: MAX_MISSION_LAT_E7 + 1 },
        { ...route3Wps[0]!, lon_e7: MIN_MISSION_LON_E7 - 1 },
        { ...route3Wps[0]!, lon_e7: MAX_MISSION_LON_E7 + 1 },
      ]) {
        resetRoverBForNewAutoAttempt();
        nextRawDownloadJson = {
          ok: true,
          result: {
            sysid: 2,
            vehicle_id: roverBKey,
            count: 3,
            items: [badCoordItem, route3Wps[1]!, route3Wps[2]!],
          },
        };
        const beforeCount = downloadCalls.length;
        putPeerMission(
          roverBKey,
          {
            "uxs.mission.state": "active",
            "uxs.mission.seq": 0,
            "uxs.mission.total": 3,
          },
          new Date((clockMs += 200)).toISOString(),
        );
        flushSync();
        await flushMicro();
        expect(downloadCalls).toHaveLength(beforeCount + 1);
        paintFrame();
        // Rejected BEFORE route publication: zero painted legs, indeterminate notice + error banner!
        expect(countRemainingLegs()).toBe(0);
        expect(countReachedLegs()).toBe(0);
        expect(
          hostEl.querySelector('[data-testid="mission-transfer-status"]')
            ?.textContent,
        ).toContain("indeterminate");
        expect(
          hostEl.querySelector('[data-testid="mission-error-banner"]')
            ?.textContent,
        ).toContain("unreadable or mismatched plan read-back");
        expect(
          hostEl
            .querySelector('[data-testid="mission-error-banner"]')
            ?.getAttribute("title"),
        ).toContain("malformed_response");

        // Advance SKG waypoint seq 0 -> 1 -> 2 and swap workspace Fleet <-> Vehicle: MUST NOT auto-retry!
        putPeerMission(
          roverBKey,
          {
            "uxs.mission.state": "active",
            "uxs.mission.seq": 1,
            "uxs.mission.total": 3,
            "uxs.mission.reachedseq": 0,
          },
          new Date((clockMs += 250)).toISOString(),
        );
        flushSync();
        viewportStore.setWorkspace("cop");
        flushSync();
        viewportStore.setWorkspace("pilot");
        flushSync();
        await flushMicro();
        expect(downloadCalls).toHaveLength(beforeCount + 1);

        // Re-open Mission drawer after workspace round-trip and verify indeterminate notice & error persisted!
        hostEl
          .querySelector<HTMLButtonElement>(
            '[data-testid="mission-drawer-toggle"]',
          )!
          .click();
        flushSync();
        expect(
          hostEl.querySelector('[data-testid="mission-transfer-status"]')
            ?.textContent,
        ).toContain("indeterminate");
        expect(
          hostEl.querySelector('[data-testid="mission-error-banner"]')
            ?.textContent,
        ).toContain("unreadable or mismatched plan read-back");
        expect(
          hostEl
            .querySelector('[data-testid="mission-error-banner"]')
            ?.getAttribute("title"),
        ).toContain("malformed_response");
      }

      // (b) Non-retried 409, 503, 0 network_error, 504 mission_commit_unknown, and count === 0:
      for (const failureCase of [
        {
          kind: "err" as const,
          error: {
            code: "authority_preempted",
            status: 409,
            message: "RC override active",
          },
          expectedNoticeSubstr: "read-back failed",
        },
        {
          kind: "err" as const,
          error: {
            code: "transport_unavailable",
            status: 503,
            message: "UDP socket busy",
          },
          expectedNoticeSubstr: "read-back failed",
        },
        {
          kind: "err" as const,
          error: {
            code: "network_error",
            status: 0,
            message: "Failed to fetch",
          },
          expectedNoticeSubstr: "read-back failed",
        },
        {
          kind: "err" as const,
          error: {
            code: "mission_commit_unknown",
            status: 504,
            message: "timed out awaiting #73",
          },
          expectedNoticeSubstr: "read-back indeterminate",
        },
        {
          kind: "empty" as const,
          expectedNoticeSubstr: "0 waypoints",
        },
      ]) {
        resetRoverBForNewAutoAttempt();
        if (failureCase.kind === "err") {
          nextDownloadResp = { ok: false, error: failureCase.error };
        } else {
          nextDownloadResp = {
            ok: true,
            result: {
              sysid: 2,
              vehicle_id: roverBKey,
              count: 0,
              items: [],
            },
          };
        }
        const beforeCount = downloadCalls.length;
        putPeerMission(
          roverBKey,
          {
            "uxs.mission.state": "active",
            "uxs.mission.seq": 1,
            "uxs.mission.total": 3,
          },
          new Date((clockMs += 200)).toISOString(),
        );
        flushSync();
        await flushMicro();
        expect(downloadCalls).toHaveLength(beforeCount + 1);
        paintFrame();
        expect(countRemainingLegs()).toBe(0);
        expect(
          hostEl.querySelector('[data-testid="mission-transfer-status"]')
            ?.textContent,
        ).toContain(failureCase.expectedNoticeSubstr);

        // Subsequent 4 Hz SKG update advancing seq 1 -> 2 MUST NOT auto-retry!
        putPeerMission(
          roverBKey,
          {
            "uxs.mission.state": "active",
            "uxs.mission.seq": 2,
            "uxs.mission.total": 3,
            "uxs.mission.reachedseq": 1,
          },
          new Date((clockMs += 250)).toISOString(),
        );
        flushSync();
        await flushMicro();
        expect(downloadCalls).toHaveLength(beforeCount + 1);
      }

      // Manual Read Plan recovery after non-retried failure restores the 3-waypoint route on demand!
      const beforeManualCount = downloadCalls.length;
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-read-btn"]')!
        .click();
      await flushMicro();
      expect(downloadCalls).toHaveLength(beforeManualCount + 1);
      paintFrame();
      expect(countReachedLegs()).toBe(1);
      expect(countRemainingLegs()).toBe(1);
      expect(
        hostEl.querySelector('[data-testid="mission-transfer-status"]')
          ?.textContent,
      ).toBe("Restored 3 waypoints from vehicle (read-back confirmed)");
      expect(
        hostEl.querySelector('[data-testid="mission-error-banner"]'),
      ).toBeNull();

      // 6. Stop-exempt Pause while download is in flight + (vkey, token) poisoned/delete-readd fencing:
      resetRoverBForNewAutoAttempt();
      deferDownloads = true;
      putPeerMission(
        roverBKey,
        {
          "uxs.mission.state": "active",
          "uxs.mission.seq": 1,
          "uxs.mission.total": 3,
        },
        new Date((clockMs += 200)).toISOString(),
      );
      flushSync();
      expect(deferredDownloads).toHaveLength(1);
      expect(
        hostEl.querySelector('[data-testid="mission-transfer-status"]')
          ?.textContent,
      ).toBe("Reading plan from vehicle…");
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-read-btn"]',
        )?.textContent,
      ).toContain("Reading…");
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-read-btn"]',
        )?.disabled,
      ).toBe(true);
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-clear-btn"]',
        )?.disabled,
      ).toBe(true);

      // Stop-exempt Pause MUST remain ENABLED during in-flight download and transmit immediately!
      const pauseBtn = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="mission-pause-btn"]',
      )!;
      expect(pauseBtn.disabled).toBe(false);
      pauseBtn.click();
      await flushMicro();
      expect(commandCalls.at(-1)).toMatchObject({
        sysid: 2,
        vehicle_id: roverBKey,
        action: "mission-pause",
      });

      // Poison Rover B while download #1 is still in flight -> completion fences out route geometry!
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "poisoned",
          bucket: "ENTITY_STATES",
          key: roverBId,
          revision: rev++,
          error: "corrupt kv",
        }),
      );
      flushSync();
      deferredDownloads.shift()!.resolve({
        ok: true,
        result: {
          sysid: 2,
          vehicle_id: roverBKey,
          count: 3,
          items: route3Wps,
        },
      });
      await flushMicro();
      deferDownloads = false;

      // Recover healthy Rover B: poisoned download did not commit geometry AND stays latched without auto-retrying!
      const callsAfterPoison = downloadCalls.length;
      putPeerMission(
        roverBKey,
        {
          "uxs.mission.state": "paused",
          "uxs.mission.seq": 1,
          "uxs.mission.total": 3,
        },
        new Date((clockMs += 200)).toISOString(),
      );
      flushSync();
      await flushMicro();
      expect(downloadCalls).toHaveLength(callsAfterPoison);
      paintFrame();
      expect(countRemainingLegs()).toBe(0);

      // Delete + re-add while manual Read Plan is in flight fences stale completion against Clear Plan:
      deferDownloads = true;
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-read-btn"]')!
        .click();
      flushSync();
      expect(deferredDownloads).toHaveLength(1);

      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "delete",
          bucket: "ENTITY_STATES",
          key: roverBId,
          revision: rev++,
        }),
      );
      flushSync();
      putPeerMission(
        roverBKey,
        {
          "uxs.mission.state": "no-mission",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 65535,
        },
        new Date((clockMs += 200)).toISOString(),
      );
      viewportStore.selectEntity(roverBId);
      flushSync();

      // Stale pre-eviction download resolves after eviction/re-add -> dropped cleanly!
      deferredDownloads.shift()!.resolve({
        ok: true,
        result: {
          sysid: 2,
          vehicle_id: roverBKey,
          count: 3,
          items: route3Wps,
        },
      });
      await flushMicro();
      deferDownloads = false;
      paintFrame();
      expect(countRemainingLegs()).toBe(0);
    } finally {
      unmount(shellApp);
      hostEl.remove();
      getContextSpy.mockRestore();
      rafSpy.mockRestore();
      cafSpy.mockRestore();
      telemetryStore.disconnect();
      skgStore.disconnect();
    }
  });

  // spec: cop-ui / Convex boustrophedon survey generation, 2D SITL mission planning drawer, and live progress overlay
  it("preserves independent #42/#46 upload floors across Read Plan refreshes, keeps Pause warnings visible across auto/manual download failures, invalidates pre-clear reads across episode resets, reconciles MissionPlanStore in Diagnostics and Analysis, and renders download-specific 502 item/count guidance (#182)", async () => {
    let clockMs = Date.parse("2027-01-01T18:00:00.000Z");
    let rev = 1;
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
    const viewportStore = createViewportStore({ skgStore });
    telemetryStore.connect();
    skgStore.connect();
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();

    const roverAKey = "v4-127-0-0-1-p14601-s2";
    const roverBKey = "v4-127-0-0-1-p14602-s2";
    const roverAId = `boxbotix.local.robotics.uxs.vehicle.${roverAKey}`;
    const roverBId = `boxbotix.local.robotics.uxs.vehicle.${roverBKey}`;

    const putPeer = (
      vehicleKey: string,
      missionPredicates: Record<string, unknown>,
      missionObsIso: string,
      reachedObsIso = missionObsIso,
    ) => {
      const obsIso = new Date(clockMs - 5).toISOString();
      const base = buildVehicleStoredPayload(
        2,
        {
          "uxs.domain.kind": "rover",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.authority.state": "companion-autonomous",
          "uxs.mode.companion": "autonomous-velocity",
          "uxs.kinematics.ned": [1, 0, 0],
          "geo.location.latitude": 37.7749,
          "geo.location.longitude": -122.4194,
          "geo.location.altitude": 0,
          ...missionPredicates,
        },
        { vehicleKey, observedAt: obsIso },
      );
      const patchedTriples = base.triples.map((t) => {
        if (t.predicate === "uxs.mission.reachedseq") {
          return { ...t, timestamp: reachedObsIso };
        }
        if (t.predicate.startsWith("uxs.mission.")) {
          return { ...t, timestamp: missionObsIso };
        }
        return t;
      });
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: base.id,
          revision: rev++,
          payload: { ...base, triples: patchedTriples },
        }),
      );
    };

    const emitPeerKinematics = (vkey: string, ep: string) => {
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "kinematics",
          sysid: 2,
          vehicle_key: vkey,
          endpoint: ep,
          seq: rev++,
          timestamp_ms: clockMs - 2,
          ned: [0, 0, 0],
          vel: [0, 0, 0],
          att: [0, 0, 0],
          lat_lon_alt: [37.7749, -122.4194, 0],
          has_global_pos: true,
        }),
      );
    };

    const makeSquareWaypoints = (
      count: number,
      northOffsetE7: number,
      eastOffsetE7: number,
    ) =>
      Array.from({ length: count }, (_, idx) => ({
        seq: idx,
        frame: "global-relative-alt-int" as const,
        lat_e7: 377_749_000 + northOffsetE7 + idx * 1_500,
        lon_e7: -1_224_194_000 + eastOffsetE7 + (idx % 2) * 4_000,
        alt_m: 0,
        accept_radius_m: 0,
        yaw_deg: null,
      }));

    const plan3Old = makeSquareWaypoints(3, 3_000, 3_000);
    const plan3New = makeSquareWaypoints(3, -18_000, 24_000);
    const plan4Stale = makeSquareWaypoints(4, 6_000, 6_000);

    putPeer(
      roverAKey,
      {
        "uxs.mission.state": "no-mission",
        "uxs.mission.seq": 0,
        "uxs.mission.total": 65535,
      },
      "2027-01-01T18:00:00.000000000Z",
    );
    putPeer(
      roverBKey,
      {
        "uxs.mission.state": "paused",
        "uxs.mission.seq": 1,
        "uxs.mission.total": 3,
        "uxs.mission.reachedseq": 0,
      },
      "2027-01-01T17:59:55.000000000Z",
      "2027-01-01T17:59:50.000000000Z",
    );
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: rev,
      }),
    );
    emitPeerKinematics(roverAKey, "127.0.0.1:14601");
    emitPeerKinematics(roverBKey, "127.0.0.1:14602");

    const storedVehicleItems = new Map<string, readonly MissionWaypoint[]>([
      [roverAKey, []],
      [roverBKey, plan3Old],
    ]);
    let nextUploadCommitIso = "2027-01-01T18:00:10.000000000Z";
    const downloadCalls: ControlMissionDownloadRequest[] = [];
    const deferredDownloads: Array<{
      readonly req: ControlMissionDownloadRequest;
      resolve: (resp: Response) => void;
    }> = [];
    const deferredUploads: Array<{
      readonly req: ControlMissionUploadRequest;
      resolve: (
        resp: Awaited<ReturnType<NonNullable<ControlClient["uploadMission"]>>>,
      ) => void;
    }> = [];
    const deferredClears: Array<{
      readonly req: ControlMissionClearRequest;
      resolve: (
        resp: Awaited<ReturnType<NonNullable<ControlClient["clearMission"]>>>,
      ) => void;
    }> = [];
    const deferredCommands: Array<{
      readonly req: ControlCommandRequest;
      resolve: (
        resp: Awaited<ReturnType<ControlClient["submitCommand"]>>,
      ) => void;
    }> = [];

    let deferDownloads = false;
    let deferUploads = false;
    let deferClears = false;
    let deferCommands = false;
    let nextRawDownloadHttp: {
      readonly status: number;
      readonly body: unknown;
    } | null = null;

    const httpDownloadClient = createControlClient({
      baseUrl: "http://127.0.0.1:18080",
      fetchImpl: (async (_url, init) => {
        const parsedReq = JSON.parse(
          String(init?.body ?? "{}"),
        ) as ControlMissionDownloadRequest;
        downloadCalls.push(parsedReq);
        if (deferDownloads) {
          return new Promise<Response>((resolve) => {
            deferredDownloads.push({ req: parsedReq, resolve });
          });
        }
        if (nextRawDownloadHttp !== null) {
          const snap = nextRawDownloadHttp;
          nextRawDownloadHttp = null;
          return new Response(JSON.stringify(snap.body), {
            status: snap.status,
            headers: { "Content-Type": "application/json" },
          });
        }
        const items =
          storedVehicleItems.get(parsedReq.vehicle_id ?? roverAKey) ?? [];
        return new Response(
          JSON.stringify({
            ok: true,
            result: {
              sysid: parsedReq.sysid ?? 2,
              vehicle_id: parsedReq.vehicle_id,
              count: items.length,
              items,
            },
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }) as typeof fetch,
    });

    const controlClient: ControlClient = {
      async submitTeleop(req) {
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
        if (deferCommands) {
          return new Promise((resolve) => {
            deferredCommands.push({ req, resolve });
          });
        }
        return Promise.resolve({
          ok: true,
          result: {
            command_id: `boxbotix.local.robotics.uxs.command.r182h-${rev++}`,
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
      uploadMission(req) {
        if (deferUploads) {
          return new Promise((resolve) => {
            deferredUploads.push({ req, resolve });
          });
        }
        const vkey = req.vehicle_id ?? roverAKey;
        storedVehicleItems.set(vkey, req.items);
        return Promise.resolve({
          ok: true,
          result: {
            sysid: req.sysid ?? 2,
            vehicle_id: req.vehicle_id,
            count: req.items.length,
            commit_after: nextUploadCommitIso,
          },
        });
      },
      downloadMission(req) {
        return httpDownloadClient.downloadMission!(req);
      },
      clearMission(req) {
        if (deferClears) {
          return new Promise((resolve) => {
            deferredClears.push({ req, resolve });
          });
        }
        const vkey = req.vehicle_id ?? roverAKey;
        storedVehicleItems.set(vkey, []);
        return Promise.resolve({
          ok: true,
          result: { sysid: req.sysid ?? 2, vehicle_id: req.vehicle_id },
        });
      },
    };

    interface PaintedStroke {
      readonly points: ReadonlyArray<readonly [number, number]>;
      readonly strokeStyle: string;
      readonly lineWidth: number;
      readonly lineDash: readonly number[];
      readonly arcs: ReadonlyArray<{
        readonly x: number;
        readonly y: number;
        readonly r: number;
      }>;
    }
    const paintedStrokes: PaintedStroke[] = [];
    const createRecording2dCtx = (): CanvasRenderingContext2D => {
      let curPts: Array<readonly [number, number]> = [];
      let curArcs: Array<{ x: number; y: number; r: number }> = [];
      let curDash: number[] = [];
      const stack: Array<{
        strokeStyle: string;
        lineWidth: number;
        lineDash: number[];
      }> = [];
      const state: Record<string, unknown> = {
        strokeStyle: "#000000",
        fillStyle: "#000000",
        lineWidth: 1,
        globalAlpha: 1,
        font: "12px monospace",
        save() {
          stack.push({
            strokeStyle: String(state.strokeStyle),
            lineWidth: Number(state.lineWidth),
            lineDash: [...curDash],
          });
        },
        restore() {
          const top = stack.pop();
          if (top) {
            state.strokeStyle = top.strokeStyle;
            state.lineWidth = top.lineWidth;
            curDash = top.lineDash;
          }
        },
        clearRect() {
          paintedStrokes.length = 0;
        },
        setLineDash(d: readonly number[]) {
          curDash = [...d];
        },
        getLineDash() {
          return [...curDash];
        },
        beginPath() {
          curPts = [];
          curArcs = [];
        },
        moveTo(x: number, y: number) {
          curPts.push([x, y]);
        },
        lineTo(x: number, y: number) {
          curPts.push([x, y]);
        },
        arc(x: number, y: number, r: number) {
          curArcs.push({ x, y, r });
        },
        stroke() {
          paintedStrokes.push({
            points: [...curPts],
            strokeStyle: String(state.strokeStyle).toLowerCase(),
            lineWidth: Number(state.lineWidth),
            lineDash: [...curDash],
            arcs: [...curArcs],
          });
        },
        measureText(text: string) {
          return { width: text.length * 7 };
        },
      };
      return new Proxy(state, {
        get(target, prop) {
          return prop in target ? target[prop as string] : () => {};
        },
        set(target, prop, val) {
          target[prop as string] = val;
          return true;
        },
      }) as unknown as CanvasRenderingContext2D;
    };

    const recCtx = createRecording2dCtx();
    const noop2dCtx = new Proxy(
      {
        strokeStyle: "#000000",
        fillStyle: "#000000",
        lineWidth: 1,
        globalAlpha: 1,
        font: "12px monospace",
        measureText: (text: string) => ({ width: text.length * 7 }),
      },
      {
        get(target, prop) {
          return prop in target
            ? target[prop as keyof typeof target]
            : () => {};
        },
        set(target, prop, val) {
          (target as Record<string, unknown>)[prop as string] = val;
          return true;
        },
      },
    ) as unknown as CanvasRenderingContext2D;

    const getContextSpy = vi
      .spyOn(HTMLCanvasElement.prototype, "getContext")
      .mockImplementation(function (
        this: HTMLCanvasElement,
        contextId: string,
      ) {
        if (contextId !== "2d") {
          return null;
        }
        return this.classList.contains("safety-hud-canvas")
          ? recCtx
          : noop2dCtx;
      } as typeof HTMLCanvasElement.prototype.getContext);

    let nextRafId = 1;
    const activeRafCallbacks = new Map<number, FrameRequestCallback>();
    const rafSpy = vi
      .spyOn(window, "requestAnimationFrame")
      .mockImplementation((cb) => {
        const id = nextRafId++;
        activeRafCallbacks.set(id, cb);
        return id;
      });
    const cafSpy = vi
      .spyOn(window, "cancelAnimationFrame")
      .mockImplementation((id) => {
        activeRafCallbacks.delete(id);
      });

    const missionPlanStore = createMissionPlanStore();
    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);
    viewportStore.setWorkspace("pilot");
    viewportStore.setPilotLayout("map");
    viewportStore.selectEntity(roverAId);

    const shellApp = mount(WorkspaceShell, {
      target: hostEl,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        controlClient,
        missionPlanStore,
        now: () => clockMs,
      },
    });
    flushSync();

    const flushMicro = async () => {
      await new Promise((resolve) => setTimeout(resolve, 0));
      flushSync();
    };
    const stubOverlayRect = () => {
      for (const canvas of hostEl.querySelectorAll<HTMLCanvasElement>(
        "canvas",
      )) {
        vi.spyOn(canvas, "getBoundingClientRect").mockReturnValue({
          left: 0,
          top: 0,
          right: 800,
          bottom: 600,
          width: 800,
          height: 600,
          x: 0,
          y: 0,
          toJSON: () => ({}),
        });
      }
      return hostEl.querySelector<HTMLCanvasElement>(".safety-hud-canvas")!;
    };
    const paintFrame = () => {
      stubOverlayRect();
      clockMs += 16;
      paintedStrokes.length = 0;
      for (const [id, cb] of [...activeRafCallbacks.entries()]) {
        activeRafCallbacks.delete(id);
        cb(clockMs);
      }
      flushSync();
    };
    const getRemainingStrokes = () =>
      paintedStrokes.filter(
        (s) =>
          s.strokeStyle === "#38bdf8" &&
          s.lineWidth === 2.5 &&
          s.lineDash.length === 0 &&
          s.points.length === 2 &&
          s.arcs.length === 0,
      );
    const countRemainingLegs = () => getRemainingStrokes().length;
    const countReachedLegs = () =>
      paintedStrokes.filter(
        (s) =>
          s.strokeStyle === "#818cf8" &&
          s.lineDash.length === 0 &&
          s.points.length === 2 &&
          s.arcs.length === 0,
      ).length;
    const countActiveRings = () =>
      paintedStrokes.filter(
        (s) =>
          s.strokeStyle === "#a78bfa" &&
          s.lineDash.length === 0 &&
          s.arcs.length === 1 &&
          s.arcs[0]!.r === 8,
      ).length;

    const ensureMissionDrawerOpen = () => {
      if (!hostEl.querySelector('[data-testid="mission-drawer"]')) {
        hostEl
          .querySelector<HTMLButtonElement>(
            '[data-testid="mission-drawer-toggle"]',
          )!
          .click();
        flushSync();
      }
    };

    const drawAndUpload12WaypointSweep = async (
      headingDeg: string,
      commitIso: string,
    ) => {
      ensureMissionDrawerOpen();
      const clearAreaBtn = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="mission-clear-area-btn"]',
      )!;
      if (!clearAreaBtn.disabled) {
        clearAreaBtn.click();
        flushSync();
      }
      const drawBtn = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="mission-draw-area-btn"]',
      )!;
      if (drawBtn.getAttribute("aria-pressed") !== "true") {
        drawBtn.click();
        flushSync();
      }
      const overlay = stubOverlayRect();
      // 110px x 110px square at 4px/m (~27.5m x 27.5m); at 2.5m spacing yields 12 waypoints (6 tracks).
      for (const [cx, cy] of [
        [450, 220],
        [560, 220],
        [560, 330],
        [450, 330],
      ] as const) {
        overlay.dispatchEvent(
          new PointerEvent("pointerdown", {
            button: 0,
            clientX: cx,
            clientY: cy,
            pointerId: 1,
            bubbles: true,
          }),
        );
        overlay.dispatchEvent(
          new PointerEvent("pointerup", {
            button: 0,
            clientX: cx,
            clientY: cy,
            pointerId: 1,
            bubbles: true,
          }),
        );
      }
      flushSync();
      const spacingEl = hostEl.querySelector<HTMLInputElement>(
        '[data-testid="mission-spacing-input"]',
      )!;
      spacingEl.value = "5";
      spacingEl.dispatchEvent(new Event("input", { bubbles: true }));
      const headingEl = hostEl.querySelector<HTMLInputElement>(
        '[data-testid="mission-heading-input"]',
      )!;
      headingEl.value = headingDeg;
      headingEl.dispatchEvent(new Event("input", { bubbles: true }));
      flushSync();
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-generate-btn"]',
        )!
        .click();
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="mission-draft-summary"]')
          ?.textContent,
      ).toContain("12 waypoints staged");
      nextUploadCommitIso = commitIso;
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      await flushMicro();
      expect(
        hostEl.querySelector('[data-testid="mission-transfer-status"]')
          ?.textContent,
      ).toBe("Uploaded 12 waypoints (read-back confirmed)");
    };

    try {
      // =========================================================================
      // Finding 1: Independent #42 and #46 lower timestamp bounds across Read Plan
      // =========================================================================
      // Upload 1 (heading 0, commit_after = 18:00:10Z), then pause at seq=2, reachedseq=1:
      await drawAndUpload12WaypointSweep("0", "2027-01-01T18:00:10.000000000Z");
      putPeer(
        roverAKey,
        {
          "uxs.mission.state": "paused",
          "uxs.mission.seq": 2,
          "uxs.mission.total": 12,
          "uxs.mission.reachedseq": 1,
        },
        "2027-01-01T18:00:14.000000000Z",
        "2027-01-01T18:00:12.000000000Z",
      );
      flushSync();
      paintFrame();
      expect(countReachedLegs()).toBe(1);
      expect(countRemainingLegs()).toBe(10);
      expect(countActiveRings()).toBe(1);
      expect(
        hostEl.querySelector('[data-testid="mission-reached-progress"]')
          ?.textContent,
      ).toBe("WP 2");
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-resume-btn"]',
        )?.disabled,
      ).toBe(false);

      // Upload 2 (heading 90, 12 waypoints, commit_after = 18:00:20Z) while old #42 (18:00:14Z)
      // and old #46 (18:00:12Z) are still in SKG, then click Read Plan:
      await drawAndUpload12WaypointSweep(
        "90",
        "2027-01-01T18:00:20.000000000Z",
      );
      const uploadedHeading90FirstLeg = (() => {
        paintFrame();
        return getRemainingStrokes()[0]?.points;
      })();
      expect(countReachedLegs()).toBe(0);
      expect(countActiveRings()).toBe(0);

      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-read-btn"]')!
        .click();
      await flushMicro();
      paintFrame();
      expect(
        hostEl.querySelector('[data-testid="mission-transfer-status"]')
          ?.textContent,
      ).toBe("Restored 12 waypoints from vehicle (read-back confirmed)");
      expect(getRemainingStrokes()[0]?.points).toEqual(
        uploadedHeading90FirstLeg,
      );
      // Stale #42 and #46 from Upload 1 MUST stay withheld: Last Reached None, 0 reached legs, 0 active rings, Resume disabled!
      expect(
        hostEl.querySelector('[data-testid="mission-reached-progress"]')
          ?.textContent,
      ).toBe("None");
      expect(countReachedLegs()).toBe(0);
      expect(countRemainingLegs()).toBe(11);
      expect(countActiveRings()).toBe(0);
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-resume-btn"]',
        )?.disabled,
      ).toBe(true);
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-execution-row"] [data-testid="mission-start-btn"]',
        )?.disabled,
      ).toBe(false);

      // Fresh Active #42 (18:00:22Z > 18:00:20Z) with the SAME stale #46 (18:00:12Z < 18:00:20Z), then click Read Plan:
      putPeer(
        roverAKey,
        {
          "uxs.mission.state": "active",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 12,
          "uxs.mission.reachedseq": 1,
        },
        "2027-01-01T18:00:22.000000000Z",
        "2027-01-01T18:00:12.000000000Z",
      );
      flushSync();
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-read-btn"]')!
        .click();
      await flushMicro();
      paintFrame();
      expect(countActiveRings()).toBe(1);
      expect(countReachedLegs()).toBe(0);
      expect(countRemainingLegs()).toBe(11);
      expect(
        hostEl.querySelector('[data-testid="mission-reached-progress"]')
          ?.textContent,
      ).toBe("None");

      // Equality at the upload boundary: Upload 3 at 18:00:30Z, #42 and #46 arrive at exact 18:00:30Z, then Read Plan:
      await drawAndUpload12WaypointSweep(
        "180",
        "2027-01-01T18:00:30.000000000Z",
      );
      putPeer(
        roverAKey,
        {
          "uxs.mission.state": "active",
          "uxs.mission.seq": 2,
          "uxs.mission.total": 12,
          "uxs.mission.reachedseq": 1,
        },
        "2027-01-01T18:00:30.000000000Z",
        "2027-01-01T18:00:30.000000000Z",
      );
      flushSync();
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-read-btn"]')!
        .click();
      await flushMicro();
      paintFrame();
      expect(countActiveRings()).toBe(1);
      expect(countReachedLegs()).toBe(1);
      expect(
        hostEl.querySelector('[data-testid="mission-reached-progress"]')
          ?.textContent,
      ).toBe("WP 2");

      // First-read session without upload evidence on Rover B still attributes #46 < #42:
      viewportStore.selectEntity(roverBId);
      flushSync();
      await flushMicro();
      paintFrame();
      expect(countReachedLegs()).toBe(0);
      expect(countRemainingLegs()).toBe(2);
      expect(
        hostEl.querySelector('[data-testid="mission-reached-progress"]')
          ?.textContent,
      ).toBe("WP 1");

      // =========================================================================
      // Finding 2: Pause warning stays visible independently of auto/manual download failures & remounts
      // =========================================================================
      clockMs = Date.parse("2027-01-01T18:01:00.000Z");
      const EXPECTED_PAUSE_NET_WARN =
        "Lost connection or reply while sending Pause. Pause may have reached the vehicle. Check Vehicle State and motion on the HUD before sending another command. Use any available stop control if it must stop.";

      for (const readMode of ["auto", "manual"] as const) {
        for (const replyOrder of ["pause_first", "download_first"] as const) {
          // Reset Rover B cleanly through no-mission so auto-read is armed when readMode === "auto":
          putPeer(
            roverBKey,
            {
              "uxs.mission.state": "no-mission",
              "uxs.mission.seq": 0,
              "uxs.mission.total": 65535,
            },
            new Date((clockMs += 500)).toISOString(),
          );
          flushSync();

          deferDownloads = true;
          deferCommands = true;

          if (readMode === "auto") {
            putPeer(
              roverBKey,
              {
                "uxs.mission.state": "active",
                "uxs.mission.seq": 1,
                "uxs.mission.total": 3,
              },
              new Date((clockMs += 500)).toISOString(),
            );
            flushSync();
            expect(deferredDownloads).toHaveLength(1);
          } else {
            // Let auto-read settle 200 OK first, then trigger deferred manual Read Plan:
            deferDownloads = false;
            storedVehicleItems.set(roverBKey, plan3Old);
            putPeer(
              roverBKey,
              {
                "uxs.mission.state": "active",
                "uxs.mission.seq": 1,
                "uxs.mission.total": 3,
              },
              new Date((clockMs += 500)).toISOString(),
            );
            flushSync();
            await flushMicro();
            ensureMissionDrawerOpen();
            deferDownloads = true;
            hostEl
              .querySelector<HTMLButtonElement>(
                '[data-testid="mission-read-btn"]',
              )!
              .click();
            flushSync();
            expect(deferredDownloads).toHaveLength(1);
          }

          ensureMissionDrawerOpen();
          const pendingDl = deferredDownloads.shift()!;
          const pauseBtn = hostEl.querySelector<HTMLButtonElement>(
            '[data-testid="mission-pause-btn"]',
          )!;
          expect(pauseBtn.disabled).toBe(false);
          pauseBtn.click();
          flushSync();
          expect(deferredCommands).toHaveLength(1);
          const pendingPause = deferredCommands.shift()!;

          const failPause = async () => {
            pendingPause.resolve({
              ok: false,
              error: {
                code: "network_error",
                status: 0,
                message: "Failed to fetch",
              },
            });
            await flushMicro();
          };
          const failDownload504 = async () => {
            pendingDl.resolve(
              new Response(
                JSON.stringify({
                  ok: false,
                  error: {
                    code: "mission_commit_unknown",
                    message: "timed out awaiting #73",
                  },
                }),
                {
                  status: 504,
                  headers: { "Content-Type": "application/json" },
                },
              ),
            );
            await flushMicro();
          };

          if (replyOrder === "pause_first") {
            await failPause();
            await failDownload504();
          } else {
            await failDownload504();
            await failPause();
          }
          deferDownloads = false;
          deferCommands = false;

          expect(
            hostEl.querySelector('[data-testid="mission-error-banner"]')
              ?.textContent,
          ).toBe(EXPECTED_PAUSE_NET_WARN);
          expect(
            hostEl
              .querySelector('[data-testid="mission-error-banner"]')
              ?.getAttribute("title"),
          ).toContain("network_error");
          expect(
            hostEl.querySelector(
              '[data-testid="mission-transfer-error-banner"]',
            )?.textContent,
          ).toContain("Reading the plan from the vehicle timed out");
        }
      }

      // Clear Pause error via confirmed Pause: Pause warning clears while unverified download error stays until Read Plan recovers!
      putPeer(
        roverBKey,
        {
          "uxs.mission.state": "active",
          "uxs.mission.seq": 1,
          "uxs.mission.total": 3,
        },
        new Date((clockMs += 500)).toISOString(),
      );
      flushSync();
      ensureMissionDrawerOpen();
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-pause-btn"]')!
        .click();
      await flushMicro();
      expect(
        hostEl.querySelector('[data-testid="mission-error-banner"]')
          ?.textContent,
      ).toContain("Reading the plan from the vehicle timed out");
      expect(
        hostEl.querySelector('[data-testid="mission-error-banner"]')
          ?.textContent,
      ).not.toContain("Pause");
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-read-btn"]')!
        .click();
      await flushMicro();
      expect(
        hostEl.querySelector('[data-testid="mission-error-banner"]'),
      ).toBeNull();

      // =========================================================================
      // Finding 3: Fresh no-mission ends prior episode, invalidates outstanding reads,
      //            resets latch, allows one read for next plan, & keeps stale upload replay
      // =========================================================================
      for (const readMode of ["auto", "manual"] as const) {
        // 3A: Deferred 3-wp read -> newer measured no-mission -> resolve old read:
        putPeer(
          roverBKey,
          {
            "uxs.mission.state": "no-mission",
            "uxs.mission.seq": 0,
            "uxs.mission.total": 65535,
          },
          new Date((clockMs += 500)).toISOString(),
        );
        flushSync();

        storedVehicleItems.set(roverBKey, plan3Old);
        if (readMode === "auto") {
          deferDownloads = true;
          putPeer(
            roverBKey,
            {
              "uxs.mission.state": "active",
              "uxs.mission.seq": 0,
              "uxs.mission.total": 3,
            },
            new Date((clockMs += 500)).toISOString(),
          );
          flushSync();
        } else {
          deferDownloads = false;
          putPeer(
            roverBKey,
            {
              "uxs.mission.state": "active",
              "uxs.mission.seq": 0,
              "uxs.mission.total": 3,
            },
            new Date((clockMs += 500)).toISOString(),
          );
          flushSync();
          await flushMicro();
          ensureMissionDrawerOpen();
          deferDownloads = true;
          hostEl
            .querySelector<HTMLButtonElement>(
              '[data-testid="mission-read-btn"]',
            )!
            .click();
          flushSync();
        }
        expect(deferredDownloads).toHaveLength(1);
        const staleEpisodeDl1 = deferredDownloads.shift()!;

        // Deliver newer measured no-mission while read is still in flight:
        putPeer(
          roverBKey,
          {
            "uxs.mission.state": "no-mission",
            "uxs.mission.seq": 0,
            "uxs.mission.total": 65535,
          },
          new Date((clockMs += 500)).toISOString(),
        );
        flushSync();
        deferDownloads = false;

        // Resolve the old 3-wp read AFTER no-mission: MUST be dropped (0 legs, "No Plan", no "Restored 3 waypoints")!
        staleEpisodeDl1.resolve(
          new Response(
            JSON.stringify({
              ok: true,
              result: {
                sysid: 2,
                vehicle_id: roverBKey,
                count: 3,
                items: plan3Old,
              },
            }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          ),
        );
        await flushMicro();
        paintFrame();
        ensureMissionDrawerOpen();
        expect(
          hostEl.querySelector('[data-testid="mission-state-label"]')
            ?.textContent,
        ).toBe("No Plan");
        expect(
          hostEl.querySelector('[data-testid="mission-transfer-status"]')
            ?.textContent,
        ).not.toContain("Restored");
        expect(countRemainingLegs()).toBe(0);
        expect(countReachedLegs()).toBe(0);

        // 3B: Intervening NEW 3-point Ready plan (plan3New) after no-mission while Episode 1 read was in flight:
        storedVehicleItems.set(roverBKey, plan3Old);
        if (readMode === "auto") {
          deferDownloads = true;
          putPeer(
            roverBKey,
            {
              "uxs.mission.state": "active",
              "uxs.mission.seq": 0,
              "uxs.mission.total": 3,
            },
            new Date((clockMs += 500)).toISOString(),
          );
          flushSync();
        } else {
          deferDownloads = false;
          putPeer(
            roverBKey,
            {
              "uxs.mission.state": "active",
              "uxs.mission.seq": 0,
              "uxs.mission.total": 3,
            },
            new Date((clockMs += 500)).toISOString(),
          );
          flushSync();
          await flushMicro();
          ensureMissionDrawerOpen();
          deferDownloads = true;
          hostEl
            .querySelector<HTMLButtonElement>(
              '[data-testid="mission-read-btn"]',
            )!
            .click();
          flushSync();
        }
        expect(deferredDownloads).toHaveLength(1);
        const staleEpisodeDl2 = deferredDownloads.shift()!;

        // Fresh no-mission ends Episode 1, then Episode 2 arrives with a DIFFERENT 3-point Ready plan (plan3New):
        putPeer(
          roverBKey,
          {
            "uxs.mission.state": "no-mission",
            "uxs.mission.seq": 0,
            "uxs.mission.total": 65535,
          },
          new Date((clockMs += 500)).toISOString(),
        );
        flushSync();
        deferDownloads = false;
        storedVehicleItems.set(roverBKey, plan3New);
        const dlBeforeNewPlan = downloadCalls.length;
        putPeer(
          roverBKey,
          {
            "uxs.mission.state": "not-started",
            "uxs.mission.seq": 0,
            "uxs.mission.total": 3,
          },
          new Date((clockMs += 500)).toISOString(),
        );
        flushSync();
        // Resolve the old Episode 1 read with plan3Old while/after Episode 2 fetches plan3New:
        staleEpisodeDl2.resolve(
          new Response(
            JSON.stringify({
              ok: true,
              result: {
                sysid: 2,
                vehicle_id: roverBKey,
                count: 3,
                items: plan3Old,
              },
            }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          ),
        );
        await flushMicro();
        expect(downloadCalls).toHaveLength(dlBeforeNewPlan + 1);
        expect(missionPlanStore.getCommitted(roverBKey)?.waypoints).toEqual(
          plan3New,
        );
        paintFrame();
        expect(countRemainingLegs()).toBe(2);
      }

      // 3C: Manual Read Plan clicked while vehicle is ALREADY "No Plan" returning stale 4-point payload:
      putPeer(
        roverBKey,
        {
          "uxs.mission.state": "no-mission",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 65535,
        },
        new Date((clockMs += 500)).toISOString(),
      );
      flushSync();
      storedVehicleItems.set(roverBKey, plan4Stale);
      ensureMissionDrawerOpen();
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-read-btn"]')!
        .click();
      await flushMicro();
      paintFrame();
      expect(missionPlanStore.getCommitted(roverBKey)).toBeNull();
      expect(countRemainingLegs()).toBe(0);
      expect(
        hostEl.querySelector('[data-testid="mission-transfer-status"]')
          ?.textContent,
      ).toContain("indeterminate");

      // 3D: Stale pre-upload no-mission replay (< upload commit_after) preserves uploaded route:
      const uploadPreserveIso = new Date((clockMs += 1_000)).toISOString();
      await drawAndUpload12WaypointSweep("0", uploadPreserveIso);
      putPeer(
        roverBKey,
        {
          "uxs.mission.state": "no-mission",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 65535,
        },
        new Date(clockMs - 500).toISOString(),
      );
      flushSync();
      paintFrame();
      expect(missionPlanStore.getCommitted(roverBKey)?.waypoints.length).toBe(
        12,
      );
      expect(countRemainingLegs()).toBe(11);
      expect(
        hostEl.querySelector('[data-testid="mission-transfer-status"]')
          ?.textContent,
      ).toBe("Uploaded 12 waypoints (read-back confirmed)");

      // =========================================================================
      // Finding 4: WorkspaceShell reconciles MissionPlanStore across Diagnostics & Analysis
      //            (routes, latches, errors, and pending upload/read/clear tokens) + standalone canvas
      // =========================================================================
      for (const nonMapWs of ["bench", "cortex"] as const) {
        // (a) Eviction while in Diagnostics / Analysis clears cached route, latch, errors, and pending download token:
        viewportStore.setWorkspace("pilot");
        viewportStore.selectEntity(roverAId);
        flushSync();
        putPeer(
          roverAKey,
          {
            "uxs.mission.state": "no-mission",
            "uxs.mission.seq": 0,
            "uxs.mission.total": 65535,
          },
          new Date((clockMs += 1_000)).toISOString(),
        );
        flushSync();
        storedVehicleItems.set(roverAKey, plan3Old);
        putPeer(
          roverAKey,
          {
            "uxs.mission.state": "active",
            "uxs.mission.seq": 0,
            "uxs.mission.total": 3,
          },
          new Date((clockMs += 500)).toISOString(),
        );
        flushSync();
        await flushMicro();
        expect(missionPlanStore.getCommitted(roverAKey)?.waypoints).toEqual(
          plan3Old,
        );

        // Switch to Diagnostics ("bench") or Analysis ("cortex"), delete Rover A, confirm cleared immediately,
        // re-add Rover A with plan3New (same 3-waypoint count!), and return to Fleet ("cop"):
        viewportStore.setWorkspace(nonMapWs);
        flushSync();
        ws2Rig.latest.serverMessage(
          JSON.stringify({
            type: "delete",
            bucket: "ENTITY_STATES",
            key: roverAId,
            revision: rev++,
          }),
        );
        flushSync();
        expect(skgStore.getEntity(roverAId)).toBeNull();
        expect(missionPlanStore.getCommitted(roverAKey)).toBeNull();
        expect(missionPlanStore.isAutoReadLatched(roverAKey)).toBe(false);

        storedVehicleItems.set(roverAKey, plan3New);
        const dlBeforeReturn = downloadCalls.length;
        putPeer(
          roverAKey,
          {
            "uxs.mission.state": "active",
            "uxs.mission.seq": 0,
            "uxs.mission.total": 3,
          },
          new Date((clockMs += 500)).toISOString(),
        );
        emitPeerKinematics(roverAKey, "127.0.0.1:14601");
        flushSync();

        viewportStore.setWorkspace("cop");
        viewportStore.selectEntity(roverAId);
        flushSync();
        await flushMicro();
        expect(downloadCalls).toHaveLength(dlBeforeReturn + 1);
        expect(missionPlanStore.getCommitted(roverAKey)?.waypoints).toEqual(
          plan3New,
        );

        // (b) Pending pre-delete download, upload, and clear tokens invalidated on eviction while in Diagnostics / Analysis:
        for (const pendingKind of ["download", "upload", "clear"] as const) {
          viewportStore.setWorkspace("pilot");
          viewportStore.selectEntity(roverAId);
          flushSync();
          ensureMissionDrawerOpen();

          if (pendingKind === "download") {
            deferDownloads = true;
            hostEl
              .querySelector<HTMLButtonElement>(
                '[data-testid="mission-read-btn"]',
              )!
              .click();
            flushSync();
            expect(deferredDownloads).toHaveLength(1);
          } else if (pendingKind === "upload") {
            // Stage sweep, then defer upload:
            const drawBtn = hostEl.querySelector<HTMLButtonElement>(
              '[data-testid="mission-draw-area-btn"]',
            )!;
            if (drawBtn.getAttribute("aria-pressed") !== "true") {
              drawBtn.click();
              flushSync();
            }
            const overlay = stubOverlayRect();
            for (const [cx, cy] of [
              [450, 220],
              [560, 220],
              [560, 330],
              [450, 330],
            ] as const) {
              overlay.dispatchEvent(
                new PointerEvent("pointerdown", {
                  button: 0,
                  clientX: cx,
                  clientY: cy,
                  pointerId: 1,
                  bubbles: true,
                }),
              );
              overlay.dispatchEvent(
                new PointerEvent("pointerup", {
                  button: 0,
                  clientX: cx,
                  clientY: cy,
                  pointerId: 1,
                  bubbles: true,
                }),
              );
            }
            flushSync();
            hostEl
              .querySelector<HTMLButtonElement>(
                '[data-testid="mission-generate-btn"]',
              )!
              .click();
            flushSync();
            deferUploads = true;
            hostEl
              .querySelector<HTMLButtonElement>(
                '[data-testid="mission-upload-btn"]',
              )!
              .click();
            flushSync();
            expect(deferredUploads).toHaveLength(1);
          } else {
            putPeer(
              roverAKey,
              {
                "uxs.mission.state": "paused",
                "uxs.mission.seq": 0,
                "uxs.mission.total": 3,
              },
              new Date((clockMs += 500)).toISOString(),
            );
            flushSync();
            await flushMicro();
            ensureMissionDrawerOpen();
            deferClears = true;
            hostEl
              .querySelector<HTMLButtonElement>(
                '[data-testid="mission-clear-btn"]',
              )!
              .click();
            flushSync();
            expect(deferredClears).toHaveLength(1);
          }
          expect(missionPlanStore.getInFlightTransfer(roverAKey)).toBe(
            pendingKind,
          );

          // Switch to Diagnostics / Analysis, evict Rover A, re-add Rover A with no-mission, THEN resolve pre-delete response!
          viewportStore.setWorkspace(nonMapWs);
          flushSync();
          ws2Rig.latest.serverMessage(
            JSON.stringify({
              type: "delete",
              bucket: "ENTITY_STATES",
              key: roverAId,
              revision: rev++,
            }),
          );
          flushSync();
          expect(missionPlanStore.getInFlightTransfer(roverAKey)).toBeNull();

          putPeer(
            roverAKey,
            {
              "uxs.mission.state": "no-mission",
              "uxs.mission.seq": 0,
              "uxs.mission.total": 65535,
            },
            new Date((clockMs += 500)).toISOString(),
          );
          emitPeerKinematics(roverAKey, "127.0.0.1:14601");
          flushSync();

          if (pendingKind === "download") {
            deferDownloads = false;
            deferredDownloads.shift()!.resolve(
              new Response(
                JSON.stringify({
                  ok: true,
                  result: {
                    sysid: 2,
                    vehicle_id: roverAKey,
                    count: 3,
                    items: plan3Old,
                  },
                }),
                {
                  status: 200,
                  headers: { "Content-Type": "application/json" },
                },
              ),
            );
          } else if (pendingKind === "upload") {
            deferUploads = false;
            deferredUploads.shift()!.resolve({
              ok: true,
              result: {
                sysid: 2,
                vehicle_id: roverAKey,
                count: 12,
                commit_after: new Date((clockMs += 100)).toISOString(),
              },
            });
          } else {
            deferClears = false;
            deferredClears.shift()!.resolve({
              ok: false,
              error: {
                code: "mission_commit_unknown",
                status: 504,
                message: "clear timeout",
              },
            });
          }
          await flushMicro();

          // Pre-delete response MUST NOT commit waypoints, notices, errors, or latches while in Diagnostics / Analysis!
          expect(missionPlanStore.getCommitted(roverAKey)).toBeNull();
          expect(missionPlanStore.getTransferError(roverAKey)).toBeNull();
          expect(missionPlanStore.getTransferNotice(roverAKey)).toBeNull();
          expect(missionPlanStore.isAutoReadLatched(roverAKey)).toBe(false);
        }

        // (c) Fresh no-mission while in Diagnostics / Analysis retires route, download error/latch, and pending download token:
        viewportStore.setWorkspace("pilot");
        viewportStore.selectEntity(roverAId);
        flushSync();
        nextRawDownloadHttp = {
          status: 504,
          body: {
            ok: false,
            error: {
              code: "mission_commit_unknown",
              message: "timed out awaiting #44",
            },
          },
        };
        putPeer(
          roverAKey,
          {
            "uxs.mission.state": "active",
            "uxs.mission.seq": 0,
            "uxs.mission.total": 3,
          },
          new Date((clockMs += 500)).toISOString(),
        );
        flushSync();
        await flushMicro();
        expect(missionPlanStore.isAutoReadLatched(roverAKey)).toBe(true);
        expect(missionPlanStore.getTransferError(roverAKey)?.source).toBe(
          "download",
        );

        viewportStore.setWorkspace(nonMapWs);
        flushSync();
        putPeer(
          roverAKey,
          {
            "uxs.mission.state": "no-mission",
            "uxs.mission.seq": 0,
            "uxs.mission.total": 65535,
          },
          new Date((clockMs += 500)).toISOString(),
        );
        flushSync();
        expect(missionPlanStore.getCommitted(roverAKey)).toBeNull();
        expect(missionPlanStore.isAutoReadLatched(roverAKey)).toBe(false);
        expect(missionPlanStore.getTransferError(roverAKey)).toBeNull();
      }

      // =========================================================================
      // Finding 5: Real host 502 error envelopes on download (item & count codes)
      //            render read-back recovery guidance (never upload/overwrite instructions)
      // =========================================================================
      viewportStore.setWorkspace("pilot");
      viewportStore.selectEntity(roverAId);
      flushSync();
      ensureMissionDrawerOpen();

      for (const host502Case of [
        {
          code: "mission_invalid_param5_x",
          message:
            "vehicle returned out-of-range mission lat_e7 950000000 (MAV_MISSION_INVALID_PARAM5_X)",
          expectedSubstr:
            "Host rejected one or more downloaded waypoints from the vehicle as invalid or unsupported",
        },
        {
          code: "mission_count_exceeds_limit",
          message:
            "vehicle reported mission count 130 exceeding 128 limit (MAV_MISSION_NO_SPACE)",
          expectedSubstr:
            "Host rejected the vehicle's reported plan count as exceeding the 128-waypoint limit",
        },
      ] as const) {
        putPeer(
          roverAKey,
          {
            "uxs.mission.state": "no-mission",
            "uxs.mission.seq": 0,
            "uxs.mission.total": 65535,
          },
          new Date((clockMs += 500)).toISOString(),
        );
        flushSync();

        nextRawDownloadHttp = {
          status: 502,
          body: {
            ok: false,
            error: {
              code: host502Case.code,
              message: host502Case.message,
            },
          },
        };
        putPeer(
          roverAKey,
          {
            "uxs.mission.state": "active",
            "uxs.mission.seq": 0,
            "uxs.mission.total": 3,
          },
          new Date((clockMs += 500)).toISOString(),
        );
        flushSync();
        await flushMicro();
        ensureMissionDrawerOpen();

        const banner = hostEl.querySelector<HTMLElement>(
          '[data-testid="mission-error-banner"]',
        );
        expect(banner).not.toBeNull();
        expect(banner!.textContent).toContain(host502Case.expectedSubstr);
        expect(banner!.textContent).toContain("use Read Plan to try again");
        expect(banner!.textContent).not.toContain("Regenerate the sweep");
        expect(banner!.textContent).not.toContain("upload again");
        expect(banner!.getAttribute("title")).toBe(
          `${host502Case.message} (${host502Case.code})`,
        );
      }

      // Standalone TacticalCanvas mount (omitting missionPlanStore prop) retains local reconciliation:
      const standaloneHost = document.createElement("div");
      document.body.appendChild(standaloneHost);
      const standaloneViewport = createViewportStore({ skgStore });
      standaloneViewport.selectEntity(roverAId);
      storedVehicleItems.set(roverAKey, plan3New);
      putPeer(
        roverAKey,
        {
          "uxs.mission.state": "no-mission",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 65535,
        },
        new Date((clockMs += 500)).toISOString(),
      );
      flushSync();
      putPeer(
        roverAKey,
        {
          "uxs.mission.state": "active",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 3,
        },
        new Date((clockMs += 500)).toISOString(),
      );
      flushSync();
      const dlBeforeStandalone = downloadCalls.length;
      const standaloneCanvas = mount(TacticalCanvas, {
        target: standaloneHost,
        props: {
          instanceId: "standalone-182",
          telemetryStore,
          skgStore,
          viewportStore: standaloneViewport,
          controlClient,
          now: () => clockMs,
        },
      });
      try {
        flushSync();
        await flushMicro();
        expect(downloadCalls.length).toBeGreaterThanOrEqual(
          dlBeforeStandalone + 1,
        );
        ws2Rig.latest.serverMessage(
          JSON.stringify({
            type: "delete",
            bucket: "ENTITY_STATES",
            key: roverAId,
            revision: rev++,
          }),
        );
        flushSync();
        putPeer(
          roverAKey,
          {
            "uxs.mission.state": "active",
            "uxs.mission.seq": 0,
            "uxs.mission.total": 3,
          },
          new Date((clockMs += 500)).toISOString(),
        );
        flushSync();
        await flushMicro();
        expect(downloadCalls.length).toBeGreaterThanOrEqual(
          dlBeforeStandalone + 2,
        );
      } finally {
        unmount(standaloneCanvas);
        standaloneHost.remove();
      }
    } finally {
      unmount(shellApp);
      hostEl.remove();
      getContextSpy.mockRestore();
      rafSpy.mockRestore();
      cafSpy.mockRestore();
      telemetryStore.disconnect();
      skgStore.disconnect();
    }
  });

  // spec: cop-ui / Convex boustrophedon survey generation, 2D SITL mission planning drawer, and live progress overlay
  it("enforces independent #42/#46 timestamp bounds without geometry, requires positive plan or upload evidence for Start on #42 expiry/unknown/clear, preserves drawer-local Pause warnings across delayed graph confirmations in both delivery orders, and fences obsolete no-mission replays against newest accepted #42 across settled and pending reads (#182)", async () => {
    let clockMs = Date.parse("2027-01-02T14:00:00.000Z");
    let rev = 1;
    let cmdSeq = 1;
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
    const viewportStore = createViewportStore({ skgStore });
    telemetryStore.connect();
    skgStore.connect();
    ws1Rig.latest.serverOpen();
    ws2Rig.latest.serverOpen();

    const roverAKey = "v4-127-0-0-1-p14611-s2";
    const roverBKey = "v4-127-0-0-1-p14612-s2";
    const roverCKey = "v4-127-0-0-1-p14613-s2";
    const roverAId = `boxbotix.local.robotics.uxs.vehicle.${roverAKey}`;
    const roverBId = `boxbotix.local.robotics.uxs.vehicle.${roverBKey}`;
    const roverCId = `boxbotix.local.robotics.uxs.vehicle.${roverCKey}`;

    const putPeer = (
      vehicleKey: string,
      missionPredicates: Record<string, unknown>,
      missionObsIso: string,
      reachedObsIso = missionObsIso,
      missionConfidence = 1,
    ) => {
      const obsIso = new Date(clockMs - 5).toISOString();
      const base = buildVehicleStoredPayload(
        2,
        {
          "uxs.domain.kind": "rover",
          "uxs.link.tier": "sitl-local",
          "uxs.health.armed": true,
          "uxs.authority.state": "companion-autonomous",
          "uxs.mode.companion": "autonomous-velocity",
          "uxs.kinematics.ned": [1, 0, 0],
          "geo.location.latitude": 37.7749,
          "geo.location.longitude": -122.4194,
          "geo.location.altitude": 0,
          ...missionPredicates,
        },
        { vehicleKey, observedAt: obsIso },
      );
      const patchedTriples = base.triples.map((t) => {
        if (t.predicate === "uxs.mission.reachedseq") {
          return {
            ...t,
            timestamp: reachedObsIso,
            confidence: missionConfidence,
          };
        }
        if (t.predicate.startsWith("uxs.mission.")) {
          return {
            ...t,
            timestamp: missionObsIso,
            confidence: missionConfidence,
          };
        }
        return t;
      });
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: base.id,
          revision: rev++,
          payload: { ...base, triples: patchedTriples },
        }),
      );
    };

    const putCommandGraphEntity = (params: {
      readonly commandId: string;
      readonly vehicleKey: string;
      readonly endpoint: string;
      readonly action: string;
      readonly cmdId: number;
      readonly phase:
        "pending" | "confirmed" | "rejected" | "commit_unknown" | "preempted";
      readonly ackResult?: number;
      readonly detail?: string;
      readonly issuedMs: number;
      readonly updatedMs?: number;
    }) => {
      const targetEntityId = `boxbotix.local.robotics.uxs.vehicle.${params.vehicleKey}`;
      const tsIso = new Date(params.updatedMs ?? params.issuedMs).toISOString();
      ws2Rig.latest.serverMessage(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: params.commandId,
          revision: rev++,
          payload: {
            id: params.commandId,
            triples: [
              makeTriple(params.commandId, "uxs.command.sysid", 2, {
                timestamp: tsIso,
              }),
              makeTriple(
                params.commandId,
                "uxs.command.target",
                targetEntityId,
                { timestamp: tsIso },
              ),
              makeTriple(
                params.commandId,
                "uxs.command.peer",
                params.endpoint,
                {
                  timestamp: tsIso,
                },
              ),
              makeTriple(params.commandId, "uxs.command.cmdid", params.cmdId, {
                timestamp: tsIso,
              }),
              makeTriple(
                params.commandId,
                "uxs.command.action",
                params.action,
                { timestamp: tsIso },
              ),
              makeTriple(params.commandId, "uxs.command.phase", params.phase, {
                timestamp: tsIso,
              }),
              makeTriple(
                params.commandId,
                "uxs.command.ackresult",
                params.ackResult ?? (params.phase === "confirmed" ? 0 : -1),
                { timestamp: tsIso },
              ),
              makeTriple(
                params.commandId,
                "uxs.command.detail",
                params.detail ?? "",
                { timestamp: tsIso },
              ),
              makeTriple(
                params.commandId,
                "uxs.command.issuedms",
                params.issuedMs,
                { timestamp: tsIso },
              ),
              makeTriple(
                params.commandId,
                "uxs.command.updatedms",
                params.updatedMs ?? params.issuedMs,
                { timestamp: tsIso },
              ),
            ],
          },
        }),
      );
    };

    const emitPeerKinematics = (vkey: string, ep: string) => {
      ws1Rig.latest.serverMessage(
        JSON.stringify({
          type: "kinematics",
          sysid: 2,
          vehicle_key: vkey,
          endpoint: ep,
          seq: rev++,
          timestamp_ms: clockMs - 2,
          ned: [0, 0, 0],
          vel: [0, 0, 0],
          att: [0, 0, 0],
          lat_lon_alt: [37.7749, -122.4194, 0],
          has_global_pos: true,
        }),
      );
    };

    const makeSquareWaypoints = (
      count: number,
      northOffsetE7: number,
      eastOffsetE7: number,
    ) =>
      Array.from({ length: count }, (_, idx) => ({
        seq: idx,
        frame: "global-relative-alt-int" as const,
        lat_e7: 377_749_000 + northOffsetE7 + idx * 1_500,
        lon_e7: -1_224_194_000 + eastOffsetE7 + (idx % 2) * 4_000,
        alt_m: 0,
        accept_radius_m: 0,
        yaw_deg: null,
      }));

    const plan3A = makeSquareWaypoints(3, 3_000, 3_000);
    const plan3B = makeSquareWaypoints(3, -18_000, 24_000);

    putPeer(
      roverAKey,
      {
        "uxs.mission.state": "paused",
        "uxs.mission.seq": 2,
        "uxs.mission.total": 3,
        "uxs.mission.reachedseq": 1,
      },
      "2027-01-02T14:00:10.000000000Z",
      "2027-01-02T14:00:10.000000000Z",
    );
    putPeer(
      roverBKey,
      {
        "uxs.mission.state": "no-mission",
        "uxs.mission.seq": 0,
        "uxs.mission.total": 65535,
      },
      "2027-01-02T14:00:00.000000000Z",
    );
    putPeer(
      roverCKey,
      {
        "uxs.mission.state": "no-mission",
        "uxs.mission.seq": 0,
        "uxs.mission.total": 65535,
      },
      "2027-01-02T14:00:00.000000000Z",
    );
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: rev,
      }),
    );
    emitPeerKinematics(roverAKey, "127.0.0.1:14611");
    emitPeerKinematics(roverBKey, "127.0.0.1:14612");
    emitPeerKinematics(roverCKey, "127.0.0.1:14613");

    const storedVehicleItems = new Map<string, readonly MissionWaypoint[]>([
      [roverAKey, plan3A],
      [roverBKey, []],
      [roverCKey, []],
    ]);
    let nextUploadCommitIso = "2027-01-02T14:00:20.000000000Z";
    let nextUploadResp: Awaited<
      ReturnType<NonNullable<ControlClient["uploadMission"]>>
    > | null = null;
    const downloadCalls: ControlMissionDownloadRequest[] = [];
    const submittedCommands: ControlCommandRequest[] = [];
    const deferredDownloads: Array<{
      readonly req: ControlMissionDownloadRequest;
      resolve: (resp: Response) => void;
    }> = [];
    const deferredCommands: Array<{
      readonly req: ControlCommandRequest;
      resolve: (
        resp: Awaited<ReturnType<ControlClient["submitCommand"]>>,
      ) => void;
    }> = [];

    let deferDownloads = false;
    let deferCommands = false;
    let nextRawDownloadHttp: {
      readonly status: number;
      readonly body: unknown;
    } | null = null;
    let nextCommandResp: Awaited<
      ReturnType<ControlClient["submitCommand"]>
    > | null = null;

    const httpDownloadClient = createControlClient({
      baseUrl: "http://127.0.0.1:18080",
      fetchImpl: (async (_url, init) => {
        const parsedReq = JSON.parse(
          String(init?.body ?? "{}"),
        ) as ControlMissionDownloadRequest;
        downloadCalls.push(parsedReq);
        if (deferDownloads) {
          return new Promise<Response>((resolve) => {
            deferredDownloads.push({ req: parsedReq, resolve });
          });
        }
        if (nextRawDownloadHttp !== null) {
          const snap = nextRawDownloadHttp;
          nextRawDownloadHttp = null;
          return new Response(JSON.stringify(snap.body), {
            status: snap.status,
            headers: { "Content-Type": "application/json" },
          });
        }
        const items =
          storedVehicleItems.get(parsedReq.vehicle_id ?? roverAKey) ?? [];
        return new Response(
          JSON.stringify({
            ok: true,
            result: {
              vehicle_id: parsedReq.vehicle_id,
              sysid: parsedReq.sysid ?? 2,
              count: items.length,
              items,
            },
          }),
          {
            status: 200,
            headers: { "Content-Type": "application/json" },
          },
        );
      }) as typeof fetch,
    });

    const controlClient: ControlClient = {
      async submitCommand(req) {
        submittedCommands.push(req);
        if (deferCommands) {
          return new Promise((resolve) => {
            deferredCommands.push({ req, resolve });
          });
        }
        if (nextCommandResp !== null) {
          const snap = nextCommandResp;
          nextCommandResp = null;
          return snap;
        }
        const seq = cmdSeq++;
        return {
          ok: true,
          result: {
            command_id: `boxbotix.local.robotics.uxs.command.s2t700nr2c${seq}`,
            sysid: req.sysid,
            vehicle_id: req.vehicle_id,
            cmd_id: req.action === "mission-start" ? 300 : 193,
            action: req.action,
            phase: "confirmed",
            ack_result: 0,
            detail: "Accepted by vehicle",
            issued_ms: (clockMs += 10),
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
            expires_ms: clockMs + 300,
          },
        };
      },
      async uploadMission(req) {
        if (nextUploadResp !== null) {
          const snap = nextUploadResp;
          nextUploadResp = null;
          return snap;
        }
        storedVehicleItems.set(req.vehicle_id ?? roverAKey, req.items);
        return {
          ok: true,
          result: {
            vehicle_id: req.vehicle_id,
            sysid: req.sysid ?? 2,
            count: req.items.length,
            commit_after: nextUploadCommitIso,
          },
        };
      },
      downloadMission(req) {
        return httpDownloadClient.downloadMission!(req);
      },
      async clearMission(req) {
        storedVehicleItems.set(req.vehicle_id ?? roverAKey, []);
        return {
          ok: true,
          result: {
            vehicle_id: req.vehicle_id,
            sysid: req.sysid ?? 2,
          },
        };
      },
    };

    let nextRafId = 1;
    const activeRafCallbacks = new Map<number, FrameRequestCallback>();
    const rafSpy = vi
      .spyOn(window, "requestAnimationFrame")
      .mockImplementation((cb) => {
        const id = nextRafId++;
        activeRafCallbacks.set(id, cb);
        return id;
      });
    const cafSpy = vi
      .spyOn(window, "cancelAnimationFrame")
      .mockImplementation((id) => {
        activeRafCallbacks.delete(id);
      });
    const ctxOps: Array<{
      strokeStyle: string;
      lineWidth: number;
      dash: number[];
      kind: string;
    }> = [];
    let curStroke = "";
    let curLineWidth = 1;
    let curDash: number[] = [];
    const mock2d = {
      save: () => {},
      restore: () => {},
      clearRect: () => {},
      fillRect: () => {},
      strokeRect: () => {},
      beginPath: () => {},
      closePath: () => {},
      moveTo: () => {},
      lineTo: () => {},
      arc: () => {},
      fill: () => {},
      stroke: () => {
        ctxOps.push({
          strokeStyle: curStroke,
          lineWidth: curLineWidth,
          dash: [...curDash],
          kind: "stroke",
        });
      },
      setLineDash: (d: number[]) => {
        curDash = [...d];
      },
      setTransform: () => {},
      scale: () => {},
      translate: () => {},
      rotate: () => {},
      fillText: () => {},
      measureText: (txt: string) => ({ width: txt.length * 7 }),
      createLinearGradient: () => ({ addColorStop: () => {} }),
      createRadialGradient: () => ({ addColorStop: () => {} }),
      get strokeStyle() {
        return curStroke;
      },
      set strokeStyle(v: string) {
        curStroke = String(v);
      },
      get lineWidth() {
        return curLineWidth;
      },
      set lineWidth(v: number) {
        curLineWidth = Number(v);
      },
      fillStyle: "",
      font: "",
      textAlign: "left",
      textBaseline: "alphabetic",
      globalAlpha: 1,
    };
    const proxy2d = new Proxy(mock2d, {
      get(target, prop) {
        return prop in target ? target[prop as keyof typeof target] : () => {};
      },
      set(target, prop, val) {
        (target as Record<string, unknown>)[prop as string] = val;
        return true;
      },
    });
    const getContextSpy = vi
      .spyOn(HTMLCanvasElement.prototype, "getContext")
      .mockImplementation(((type: string) =>
        type === "2d"
          ? (proxy2d as unknown as CanvasRenderingContext2D)
          : null) as typeof HTMLCanvasElement.prototype.getContext);

    const flushMicro = async () => {
      await new Promise((resolve) => setTimeout(resolve, 0));
      flushSync();
    };

    const missionPlanStore = createMissionPlanStore();
    viewportStore.setWorkspace("pilot");
    viewportStore.setPilotLayout("map");
    viewportStore.selectEntity(roverAId);

    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);
    const shellApp = mount(WorkspaceShell, {
      target: hostEl,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        controlClient,
        missionPlanStore,
        now: () => clockMs,
      },
    });

    const getCanvasEl = () => {
      for (const canvas of hostEl.querySelectorAll<HTMLCanvasElement>(
        "canvas",
      )) {
        vi.spyOn(canvas, "getBoundingClientRect").mockReturnValue({
          left: 0,
          top: 0,
          right: 800,
          bottom: 600,
          width: 800,
          height: 600,
          x: 0,
          y: 0,
          toJSON: () => ({}),
        } as DOMRect);
      }
      return hostEl.querySelector<HTMLCanvasElement>(".safety-hud-canvas")!;
    };

    const paintFrame = () => {
      getCanvasEl();
      flushSync();
      ctxOps.length = 0;
      for (const [id, cb] of [...activeRafCallbacks.entries()]) {
        activeRafCallbacks.delete(id);
        cb(clockMs);
      }
      flushSync();
    };

    const countRemainingLegs = () =>
      ctxOps.filter(
        (op) =>
          op.kind === "stroke" &&
          op.strokeStyle === "#38bdf8" &&
          op.lineWidth === 2.5 &&
          op.dash.length === 0,
      ).length;

    const ensureMissionDrawerOpen = () => {
      if (!hostEl.querySelector('[data-testid="mission-drawer"]')) {
        hostEl
          .querySelector<HTMLButtonElement>(
            '[data-testid="mission-drawer-toggle"]',
          )!
          .click();
        flushSync();
      }
    };

    const clickCanvasAt = (x: number, y: number) => {
      const el = getCanvasEl();
      el.dispatchEvent(
        new PointerEvent("pointerdown", {
          button: 0,
          clientX: x,
          clientY: y,
          pointerId: 1,
          bubbles: true,
        }),
      );
      el.dispatchEvent(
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

    const setField = (testId: string, val: string) => {
      const input = hostEl.querySelector<HTMLInputElement>(
        `[data-testid="${testId}"]`,
      )!;
      input.value = val;
      input.dispatchEvent(new Event("input", { bubbles: true }));
      flushSync();
    };

    const drawAndStage12PointSweep = (headingDeg: string) => {
      ensureMissionDrawerOpen();
      if (hostEl.querySelector('[data-testid="mission-clear-area-btn"]')) {
        const clearArea = hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-clear-area-btn"]',
        )!;
        if (!clearArea.disabled) {
          clearArea.click();
          flushSync();
        }
      }
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-draw-area-btn"]',
        )!
        .click();
      flushSync();
      clickCanvasAt(345, 245);
      clickCanvasAt(455, 245);
      clickCanvasAt(455, 355);
      clickCanvasAt(345, 355);
      setField("mission-spacing-input", "5");
      setField("mission-heading-input", headingDeg);
      hostEl
        .querySelector<HTMLButtonElement>(
          '[data-testid="mission-generate-btn"]',
        )!
        .click();
      flushSync();
    };

    const countStartRequestsFor = (vehicleKey: string) =>
      submittedCommands.filter(
        (c) => c.vehicle_id === vehicleKey && c.action === "mission-start",
      ).length;

    try {
      await flushMicro();
      paintFrame();
      ensureMissionDrawerOpen();

      // =========================================================================
      // Round-2 Finding 1: Independent #42 and #46 bounds apply to Resume and
      //                    Last Reached even when Read Plan drops geometry
      //                    (differing SKG total, 504, and empty 0-item read),
      //                    dispatching zero Resume requests while keeping Pause available
      // =========================================================================
      expect(downloadCalls).toHaveLength(1);
      expect(
        hostEl.querySelector('[data-testid="mission-reached-progress"]')
          ?.textContent,
      ).toBe("WP 2");
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-resume-btn"]',
        )?.disabled,
      ).toBe(false);

      // (1a) Differing SKG total: paused 3-wp at t=10 (seq=2, reachedseq=1), upload 12-wp at commit_after t=20,
      //      then Read Plan before graph update returns 12 uploaded points (dropping geometry vs SKG total=3).
      nextUploadCommitIso = "2027-01-02T14:00:20.000000000Z";
      drawAndStage12PointSweep("0");
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      await flushMicro();
      expect(
        hostEl.querySelector('[data-testid="mission-reached-progress"]')
          ?.textContent,
      ).toBe("None");
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-resume-btn"]',
        )?.disabled,
      ).toBe(true);

      const cmdsBeforeRead1a = submittedCommands.length;
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-read-btn"]')!
        .click();
      await flushMicro();
      expect(missionPlanStore.getCommitted(roverAKey)).toBeNull();
      expect(
        hostEl.querySelector('[data-testid="mission-transfer-status"]')
          ?.textContent,
      ).toBe(
        "Vehicle plan read-back indeterminate — not retried automatically",
      );
      expect(
        hostEl.querySelector('[data-testid="mission-reached-progress"]')
          ?.textContent,
      ).toBe("None");
      const resumeBtn1a = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="mission-resume-btn"]',
      )!;
      expect(resumeBtn1a.disabled).toBe(true);
      resumeBtn1a.click();
      await flushMicro();
      expect(submittedCommands).toHaveLength(cmdsBeforeRead1a);

      // Keep Pause available even without geometry while #42 is unattributed (t=10 < t=20) if SKG reports Active:
      putPeer(
        roverAKey,
        {
          "uxs.mission.state": "active",
          "uxs.mission.seq": 2,
          "uxs.mission.total": 3,
          "uxs.mission.reachedseq": 1,
        },
        "2027-01-02T14:00:12.000000000Z",
        "2027-01-02T14:00:10.000000000Z",
      );
      flushSync();
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-pause-btn"]',
        )?.disabled,
      ).toBe(false);
      expect(
        hostEl.querySelector('[data-testid="mission-reached-progress"]')
          ?.textContent,
      ).toBe("None");

      // Independent #42 vs #46 advancement while geometry remains absent:
      // Fresh #42 paused at t=25 (>= t=20) with stale #46 at t=10 (< t=20) enables Resume while keeping Last Reached = None!
      putPeer(
        roverAKey,
        {
          "uxs.mission.state": "paused",
          "uxs.mission.seq": 2,
          "uxs.mission.total": 12,
          "uxs.mission.reachedseq": 1,
        },
        "2027-01-02T14:00:25.000000000Z",
        "2027-01-02T14:00:10.000000000Z",
      );
      flushSync();
      expect(missionPlanStore.getCommitted(roverAKey)).toBeNull();
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-resume-btn"]',
        )?.disabled,
      ).toBe(false);
      expect(
        hostEl.querySelector('[data-testid="mission-reached-progress"]')
          ?.textContent,
      ).toBe("None");

      // Fresh #46 at t=26 (>= t=20) now attributes Last Reached!
      putPeer(
        roverAKey,
        {
          "uxs.mission.state": "paused",
          "uxs.mission.seq": 2,
          "uxs.mission.total": 12,
          "uxs.mission.reachedseq": 1,
        },
        "2027-01-02T14:00:25.000000000Z",
        "2027-01-02T14:00:26.000000000Z",
      );
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="mission-reached-progress"]')
          ?.textContent,
      ).toBe("WP 2");

      // (1b) Same-count (12-wp -> 12-wp) replacement at commit_after t=40 followed by 504 Read Plan before graph update:
      nextUploadCommitIso = "2027-01-02T14:00:40.000000000Z";
      drawAndStage12PointSweep("90");
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      await flushMicro();
      nextRawDownloadHttp = {
        status: 504,
        body: {
          ok: false,
          error: {
            code: "mission_commit_unknown",
            message: "mission download read-back timed out",
          },
        },
      };
      const cmdsBeforeRead1b = submittedCommands.length;
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-read-btn"]')!
        .click();
      await flushMicro();
      expect(missionPlanStore.getCommitted(roverAKey)).toBeNull();
      expect(
        hostEl.querySelector('[data-testid="mission-reached-progress"]')
          ?.textContent,
      ).toBe("None");
      const resumeBtn1b = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="mission-resume-btn"]',
      )!;
      expect(resumeBtn1b.disabled).toBe(true);
      resumeBtn1b.click();
      await flushMicro();
      expect(submittedCommands).toHaveLength(cmdsBeforeRead1b);

      // (1c) Same-count (12-wp -> 12-wp) replacement at commit_after t=60 followed by empty (count=0) Read Plan:
      putPeer(
        roverAKey,
        {
          "uxs.mission.state": "paused",
          "uxs.mission.seq": 2,
          "uxs.mission.total": 12,
          "uxs.mission.reachedseq": 1,
        },
        "2027-01-02T14:00:50.000000000Z",
        "2027-01-02T14:00:50.000000000Z",
      );
      flushSync();
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-resume-btn"]',
        )?.disabled,
      ).toBe(false);
      expect(
        hostEl.querySelector('[data-testid="mission-reached-progress"]')
          ?.textContent,
      ).toBe("WP 2");

      nextUploadCommitIso = "2027-01-02T14:01:00.000000000Z";
      drawAndStage12PointSweep("180");
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      await flushMicro();
      storedVehicleItems.set(roverAKey, []);
      const cmdsBeforeRead1c = submittedCommands.length;
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-read-btn"]')!
        .click();
      await flushMicro();
      expect(missionPlanStore.getCommitted(roverAKey)).toBeNull();
      expect(
        hostEl.querySelector('[data-testid="mission-reached-progress"]')
          ?.textContent,
      ).toBe("None");
      const resumeBtn1c = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="mission-resume-btn"]',
      )!;
      expect(resumeBtn1c.disabled).toBe(true);
      resumeBtn1c.click();
      await flushMicro();
      expect(submittedCommands).toHaveLength(cmdsBeforeRead1c);

      // =========================================================================
      // Round-3 Finding 1: Start requires positive current plan or upload evidence
      //                    (hasConfirmedUpload), sending ZERO Start requests across:
      //                    (a) initial no-mission -> #42 expiry to unmeasured (confidence 0),
      //                    (b) measured "unknown" with total 0, and
      //                    (c) confirmed upload -> confirmed Clear Plan -> #42 expiry / unknown,
      //                    while retaining upload-before-first-#42 Start & stop-exempt Pause
      // =========================================================================
      viewportStore.selectEntity(roverCId);
      flushSync();
      ensureMissionDrawerOpen();
      expect(missionPlanStore.hasConfirmedUpload(roverCKey)).toBe(false);
      expect(countStartRequestsFor(roverCKey)).toBe(0);

      // (a) Armed local Rover C with initial no-mission and NO upload -> #42 expires to unmeasured (confidence 0):
      putPeer(
        roverCKey,
        {
          "uxs.mission.state": "no-mission",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 65535,
        },
        "2027-01-02T14:01:05.000000000Z",
        "2027-01-02T14:01:05.000000000Z",
        0,
      );
      emitPeerKinematics(roverCKey, "127.0.0.1:14613");
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="mission-state-label"]')
          ?.textContent,
      ).toBe("Awaiting telemetry");
      const startBtn3_1a = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="mission-start-btn"]',
      )!;
      expect(startBtn3_1a.disabled).toBe(true);
      expect(startBtn3_1a.title).toBe("No mission plan is loaded.");
      startBtn3_1a.click();
      await flushMicro();
      expect(countStartRequestsFor(roverCKey)).toBe(0);

      // (b) Measured "unknown" with total 0 and NO upload:
      putPeer(
        roverCKey,
        {
          "uxs.mission.state": "unknown",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 0,
        },
        "2027-01-02T14:01:06.000000000Z",
      );
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="mission-state-label"]')
          ?.textContent,
      ).toBe("Awaiting telemetry");
      const startBtn3_1b = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="mission-start-btn"]',
      )!;
      expect(startBtn3_1b.disabled).toBe(true);
      expect(startBtn3_1b.title).toBe("No mission plan is loaded.");
      startBtn3_1b.click();
      await flushMicro();
      expect(countStartRequestsFor(roverCKey)).toBe(0);

      // (c) Confirmed upload -> confirmed Clear Plan -> #42 expiry to unmeasured (confidence 0) & measured unknown (total 0):
      nextUploadCommitIso = "2027-01-02T14:01:10.000000000Z";
      drawAndStage12PointSweep("0");
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      await flushMicro();
      expect(missionPlanStore.hasConfirmedUpload(roverCKey)).toBe(true);

      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-clear-btn"]')!
        .click();
      await flushMicro();
      expect(missionPlanStore.hasConfirmedUpload(roverCKey)).toBe(false);

      // Expire #42 after Clear Plan to unmeasured (confidence 0):
      putPeer(
        roverCKey,
        {
          "uxs.mission.state": "no-mission",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 65535,
        },
        "2027-01-02T14:01:11.000000000Z",
        "2027-01-02T14:01:11.000000000Z",
        0,
      );
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="mission-state-label"]')
          ?.textContent,
      ).toBe("Awaiting telemetry");
      const startBtn3_1cExp = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="mission-start-btn"]',
      )!;
      expect(startBtn3_1cExp.disabled).toBe(true);
      expect(startBtn3_1cExp.title).toBe("No mission plan is loaded.");
      startBtn3_1cExp.click();
      await flushMicro();
      expect(countStartRequestsFor(roverCKey)).toBe(0);

      // Measured "unknown" (total 0) after Clear Plan also keeps Start disabled:
      putPeer(
        roverCKey,
        {
          "uxs.mission.state": "unknown",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 0,
        },
        "2027-01-02T14:01:12.000000000Z",
      );
      flushSync();
      const startBtn3_1cUnk = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="mission-start-btn"]',
      )!;
      expect(startBtn3_1cUnk.disabled).toBe(true);
      startBtn3_1cUnk.click();
      await flushMicro();
      expect(countStartRequestsFor(roverCKey)).toBe(0);

      // (d) Retain upload-before-first-#42 case (unmeasured #42 confidence 0):
      //     Confirmed upload enables BOTH Start and stop-exempt Pause before first #42 arrives
      //     (even if a 504 Read Plan drops local geometry while hasConfirmedUpload stays true),
      //     while an indeterminate 504 upload clears hasConfirmedUpload.
      putPeer(
        roverCKey,
        {
          "uxs.mission.state": "no-mission",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 65535,
        },
        "2027-01-02T14:01:13.000000000Z",
        "2027-01-02T14:01:13.000000000Z",
        0,
      );
      flushSync();
      nextUploadCommitIso = "2027-01-02T14:01:15.000000000Z";
      drawAndStage12PointSweep("45");
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      await flushMicro();
      expect(missionPlanStore.hasConfirmedUpload(roverCKey)).toBe(true);
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-start-btn"]',
        )!.disabled,
      ).toBe(false);
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-pause-btn"]',
        )!.disabled,
      ).toBe(false);

      // Drop geometry via 504 Read Plan while #42 is still unmeasured: hasConfirmedUpload keeps Start enabled,
      // and known progress floor keeps stop-exempt Pause enabled!
      nextRawDownloadHttp = {
        status: 504,
        body: {
          ok: false,
          error: {
            code: "mission_commit_unknown",
            message: "read-back timeout before first #42",
          },
        },
      };
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-read-btn"]')!
        .click();
      await flushMicro();
      expect(missionPlanStore.getCommitted(roverCKey)).toBeNull();
      expect(missionPlanStore.hasConfirmedUpload(roverCKey)).toBe(true);
      const startBtnPre42 = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="mission-start-btn"]',
      )!;
      expect(startBtnPre42.disabled).toBe(false);
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-pause-btn"]',
        )!.disabled,
      ).toBe(false);
      startBtnPre42.click();
      await flushMicro();
      expect(countStartRequestsFor(roverCKey)).toBe(1);

      // Indeterminate 504 upload clears hasConfirmedUpload so unmeasured #42 disables Start while floor keeps Pause stop-exempt:
      nextUploadResp = {
        ok: false,
        error: {
          code: "mission_commit_unknown",
          message: "upload timeout",
          status: 504,
        },
      };
      drawAndStage12PointSweep("90");
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-upload-btn"]')!
        .click();
      await flushMicro();
      expect(missionPlanStore.hasConfirmedUpload(roverCKey)).toBe(false);
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-start-btn"]',
        )!.disabled,
      ).toBe(true);
      expect(
        hostEl.querySelector<HTMLButtonElement>(
          '[data-testid="mission-pause-btn"]',
        )!.disabled,
      ).toBe(false);

      // =========================================================================
      // Round-3 Finding 2: Drawer-local Pause slot preserves newer Pause transport
      //                    warnings when an older Pause A confirmation arrives in
      //                    EITHER delivery order (before or 5s-delayed after Pause B,
      //                    even with confirmed Resume in the graph), using cmd_id 193,
      //                    alongside same-ID confirmation and older Start/Resume protection
      // =========================================================================
      clockMs = Date.parse("2027-01-02T14:02:00.000Z");
      viewportStore.selectEntity(roverAId);
      storedVehicleItems.set(roverAKey, plan3A);
      putPeer(
        roverAKey,
        {
          "uxs.mission.state": "no-mission",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 65535,
        },
        "2027-01-02T14:02:00.000000000Z",
      );
      flushSync();
      putPeer(
        roverAKey,
        {
          "uxs.mission.state": "active",
          "uxs.mission.seq": 1,
          "uxs.mission.total": 3,
          "uxs.mission.reachedseq": 0,
        },
        "2027-01-02T14:02:01.000000000Z",
        "2027-01-02T14:02:01.000000000Z",
      );
      emitPeerKinematics(roverAKey, "127.0.0.1:14611");
      flushSync();
      await flushMicro();
      ensureMissionDrawerOpen();

      for (const [orderIdx, deliveryOrder] of (
        ["pause_a_after_pause_b", "pause_a_before_pause_b"] as const
      ).entries()) {
        // Ensure active state and clean Pause warning via a confirmed Start/Pause setup:
        putPeer(
          roverAKey,
          {
            "uxs.mission.state": "active",
            "uxs.mission.seq": 1,
            "uxs.mission.total": 3,
            "uxs.mission.reachedseq": 0,
          },
          new Date((clockMs += 1_000)).toISOString(),
        );
        emitPeerKinematics(roverAKey, "127.0.0.1:14611");
        flushSync();

        const pauseAIssuedMs = clockMs;
        const pauseACmdId = `boxbotix.local.robotics.uxs.command.s2t700nr3pa${orderIdx}`;
        nextCommandResp = {
          ok: true,
          result: {
            command_id: pauseACmdId,
            sysid: 2,
            vehicle_id: roverAKey,
            cmd_id: 193,
            action: "mission-pause",
            phase: "confirmed",
            ack_result: 0,
            detail: "Accepted by vehicle",
            issued_ms: pauseAIssuedMs,
          },
        };
        hostEl
          .querySelector<HTMLButtonElement>(
            '[data-testid="mission-pause-btn"]',
          )!
          .click();
        await flushMicro();

        if (deliveryOrder === "pause_a_before_pause_b") {
          putCommandGraphEntity({
            commandId: pauseACmdId,
            vehicleKey: roverAKey,
            endpoint: "127.0.0.1:14611",
            action: "mission-pause",
            cmdId: 193,
            phase: "confirmed",
            ackResult: 0,
            detail: "Accepted by vehicle",
            issuedMs: pauseAIssuedMs,
            updatedMs: pauseAIssuedMs + 20,
          });
          flushSync();
        }

        // Transition to paused, resume motion (cmd_id 193) and record confirmed Resume in SKG graph:
        clockMs += 2_500;
        putPeer(
          roverAKey,
          {
            "uxs.mission.state": "paused",
            "uxs.mission.seq": 1,
            "uxs.mission.total": 3,
            "uxs.mission.reachedseq": 0,
          },
          new Date(clockMs).toISOString(),
        );
        emitPeerKinematics(roverAKey, "127.0.0.1:14611");
        flushSync();

        const resumeIssuedMs = (clockMs += 100);
        const resumeCmdId = `boxbotix.local.robotics.uxs.command.s2t700nr3rs${orderIdx}`;
        nextCommandResp = {
          ok: true,
          result: {
            command_id: resumeCmdId,
            sysid: 2,
            vehicle_id: roverAKey,
            cmd_id: 193,
            action: "mission-continue",
            phase: "confirmed",
            ack_result: 0,
            detail: "Accepted by vehicle",
            issued_ms: resumeIssuedMs,
          },
        };
        hostEl
          .querySelector<HTMLButtonElement>(
            '[data-testid="mission-resume-btn"]',
          )!
          .click();
        await flushMicro();

        putCommandGraphEntity({
          commandId: resumeCmdId,
          vehicleKey: roverAKey,
          endpoint: "127.0.0.1:14611",
          action: "mission-continue",
          cmdId: 193,
          phase: "confirmed",
          ackResult: 0,
          detail: "Accepted by vehicle",
          issuedMs: resumeIssuedMs,
          updatedMs: resumeIssuedMs + 15,
        });
        clockMs = pauseAIssuedMs + 5_000;
        putPeer(
          roverAKey,
          {
            "uxs.mission.state": "active",
            "uxs.mission.seq": 1,
            "uxs.mission.total": 3,
            "uxs.mission.reachedseq": 0,
          },
          new Date(clockMs).toISOString(),
        );
        emitPeerKinematics(roverAKey, "127.0.0.1:14611");
        flushSync();

        // Fail Pause B with a network error:
        nextCommandResp = {
          ok: false,
          error: {
            code: "network_error",
            message: "Failed to fetch Pause B",
            status: 0,
          },
        };
        hostEl
          .querySelector<HTMLButtonElement>(
            '[data-testid="mission-pause-btn"]',
          )!
          .click();
        await flushMicro();
        expect(
          hostEl.querySelector('[data-testid="mission-error-banner"]')
            ?.textContent,
        ).toContain("Pause may have reached the vehicle");

        if (deliveryOrder === "pause_a_after_pause_b") {
          // Deliver Pause A's 5-second-older confirmation AFTER Pause B failed (with newer confirmed Resume in graph):
          putCommandGraphEntity({
            commandId: pauseACmdId,
            vehicleKey: roverAKey,
            endpoint: "127.0.0.1:14611",
            action: "mission-pause",
            cmdId: 193,
            phase: "confirmed",
            ackResult: 0,
            detail: "Accepted by vehicle",
            issuedMs: pauseAIssuedMs,
            updatedMs: pauseAIssuedMs + 25,
          });
          flushSync();
        }

        // In BOTH delivery orders, Pause B's transport warning MUST stay visible!
        expect(
          hostEl.querySelector('[data-testid="mission-error-banner"]')
            ?.textContent,
        ).toContain("Pause may have reached the vehicle");

        // Next mission command sent by the operator clears Pause B's transport warning:
        hostEl
          .querySelector<HTMLButtonElement>(
            '[data-testid="mission-pause-btn"]',
          )!
          .click();
        await flushMicro();
        expect(
          hostEl.querySelector('[data-testid="mission-error-banner"]'),
        ).toBeNull();
      }

      // Also verify an older in-flight Start failure settling AFTER a newer Pause failure never replaces the Pause warning:
      putPeer(
        roverAKey,
        {
          "uxs.mission.state": "not-started",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 3,
        },
        new Date((clockMs += 500)).toISOString(),
      );
      emitPeerKinematics(roverAKey, "127.0.0.1:14611");
      flushSync();
      deferCommands = true;
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-start-btn"]')!
        .click();
      flushSync();
      expect(deferredCommands).toHaveLength(1);
      const olderStartReq = deferredCommands.shift()!;

      // Stop-exempt Pause is available while Start is pending:
      const stopExemptPauseBtn = hostEl.querySelector<HTMLButtonElement>(
        '[data-testid="mission-pause-btn"]',
      )!;
      expect(stopExemptPauseBtn.disabled).toBe(false);
      stopExemptPauseBtn.click();
      flushSync();
      expect(deferredCommands).toHaveLength(1);
      const newerPauseReq = deferredCommands.shift()!;
      deferCommands = false;

      newerPauseReq.resolve({
        ok: false,
        error: {
          code: "network_error",
          message: "Pause lost link",
          status: 0,
        },
      });
      await flushMicro();
      olderStartReq.resolve({
        ok: false,
        error: {
          code: "network_error",
          message: "Start lost link",
          status: 0,
        },
      });
      await flushMicro();
      expect(
        hostEl.querySelector('[data-testid="mission-error-banner"]')
          ?.textContent,
      ).toContain("Pause may have reached the vehicle");
      expect(
        hostEl.querySelector('[data-testid="mission-transfer-error-banner"]'),
      ).toBeNull();

      // Clear the Pause warning with operator Pause, then verify same-known-ID Pause commit_unknown (cmd_id 193)
      // reconciles ONLY when SKG confirms that exact command_id while mounted:
      putPeer(
        roverAKey,
        {
          "uxs.mission.state": "active",
          "uxs.mission.seq": 1,
          "uxs.mission.total": 3,
        },
        new Date((clockMs += 500)).toISOString(),
      );
      emitPeerKinematics(roverAKey, "127.0.0.1:14611");
      flushSync();

      const knownUnknownPauseIssuedMs = (clockMs += 50);
      const knownUnknownPauseId =
        "boxbotix.local.robotics.uxs.command.s2t700nr3known";
      nextCommandResp = {
        ok: true,
        result: {
          command_id: knownUnknownPauseId,
          sysid: 2,
          vehicle_id: roverAKey,
          cmd_id: 193,
          action: "mission-pause",
          phase: "commit_unknown",
          ack_result: -1,
          detail: "COMMAND_ACK timeout",
          issued_ms: knownUnknownPauseIssuedMs,
        },
      };
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-pause-btn"]')!
        .click();
      await flushMicro();
      expect(
        hostEl.querySelector('[data-testid="mission-error-banner"]'),
      ).toBeNull();
      expect(
        hostEl.querySelector('[data-testid="mission-commit-unknown-banner"]')
          ?.textContent,
      ).toContain("No confirmation arrived for Pause");

      // Unrelated older Pause command ID in SKG MUST NOT clear knownUnknownPauseId's commit_unknown banner:
      putCommandGraphEntity({
        commandId: "boxbotix.local.robotics.uxs.command.s2t700nr3other",
        vehicleKey: roverAKey,
        endpoint: "127.0.0.1:14611",
        action: "mission-pause",
        cmdId: 193,
        phase: "confirmed",
        ackResult: 0,
        detail: "Accepted by vehicle",
        issuedMs: knownUnknownPauseIssuedMs - 3_000,
        updatedMs: knownUnknownPauseIssuedMs - 2_900,
      });
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="mission-commit-unknown-banner"]')
          ?.textContent,
      ).toContain("No confirmation arrived for Pause");

      // Exact matching command_id confirmation reconciles commit_unknown to "Last confirmed command: Pause.":
      putCommandGraphEntity({
        commandId: knownUnknownPauseId,
        vehicleKey: roverAKey,
        endpoint: "127.0.0.1:14611",
        action: "mission-pause",
        cmdId: 193,
        phase: "confirmed",
        ackResult: 0,
        detail: "Accepted by vehicle",
        issuedMs: knownUnknownPauseIssuedMs,
        updatedMs: (clockMs += 20),
      });
      flushSync();
      expect(
        hostEl.querySelector('[data-testid="mission-commit-unknown-banner"]'),
      ).toBeNull();
      expect(
        hostEl.querySelector('[data-testid="mission-command-status"]')
          ?.textContent,
      ).toContain("Last confirmed command: Pause.");

      // =========================================================================
      // Round-2 & Round-3 Finding 3: Single newest-accepted #42 observation time
      //   - Zero-upload failed-read (504) episode survives stale t=0 replay and resets on fresh t=20 clear
      //   - Settled AND pending reads restored at paused t=10 -> active t=30 -> no-mission at t=5, t=10, t=20, t=30 -> active t=30:
      //       * strictly older (< t=30: t=5, t=10, t=20) never loses geometry or re-downloads (1 download, latch true)
      //       * equal timestamp tie (=== t=30 at newer KV revision) ends the episode and restores via 1 new read (2 downloads)
      //   - Confirmed Clear Plan sets newestAcceptedObsNs just past pre-clear observation (t + 1ns)
      // =========================================================================
      viewportStore.selectEntity(roverBId);
      flushSync();
      ensureMissionDrawerOpen();

      // (3a) Retained failed-read case: Rover B (zero local uploads) no-mission at t=0 -> paused at t=10 -> 504 automatic read,
      //      then replay t=0 no-mission at higher KV revision -> replay t=10 paused: strictly 1 download, warning kept!
      const t0Iso = "2027-01-02T14:00:00.000000000Z";
      const t10FailIso = "2027-01-02T14:03:10.000000000Z";
      const t20ClearIso = "2027-01-02T14:03:20.000000000Z";
      storedVehicleItems.set(roverBKey, plan3A);
      nextRawDownloadHttp = {
        status: 504,
        body: {
          ok: false,
          error: {
            code: "mission_commit_unknown",
            message: "auto read timeout on rover B",
          },
        },
      };
      const dlBefore3a = downloadCalls.length;
      putPeer(
        roverBKey,
        {
          "uxs.mission.state": "paused",
          "uxs.mission.seq": 1,
          "uxs.mission.total": 3,
          "uxs.mission.reachedseq": 0,
        },
        t10FailIso,
        t10FailIso,
      );
      flushSync();
      await flushMicro();
      expect(downloadCalls).toHaveLength(dlBefore3a + 1);
      expect(
        hostEl.querySelector('[data-testid="mission-error-banner"]')
          ?.textContent,
      ).toContain(
        "Reading the plan from the vehicle timed out before confirmation",
      );

      putPeer(
        roverBKey,
        {
          "uxs.mission.state": "no-mission",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 65535,
        },
        t0Iso,
      );
      flushSync();
      putPeer(
        roverBKey,
        {
          "uxs.mission.state": "paused",
          "uxs.mission.seq": 1,
          "uxs.mission.total": 3,
          "uxs.mission.reachedseq": 0,
        },
        t10FailIso,
        t10FailIso,
      );
      flushSync();
      await flushMicro();
      expect(downloadCalls).toHaveLength(dlBefore3a + 1);
      expect(
        hostEl.querySelector('[data-testid="mission-error-banner"]')
          ?.textContent,
      ).toContain(
        "Reading the plan from the vehicle timed out before confirmation",
      );

      // Fresh clear at t=20 resets latch & download error, and blocks pre-clear t=10 paused replay:
      putPeer(
        roverBKey,
        {
          "uxs.mission.state": "no-mission",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 65535,
        },
        t20ClearIso,
      );
      flushSync();
      expect(missionPlanStore.isAutoReadLatched(roverBKey)).toBe(false);
      expect(
        hostEl.querySelector('[data-testid="mission-error-banner"]'),
      ).toBeNull();
      putPeer(
        roverBKey,
        {
          "uxs.mission.state": "paused",
          "uxs.mission.seq": 1,
          "uxs.mission.total": 3,
          "uxs.mission.reachedseq": 0,
        },
        t10FailIso,
        t10FailIso,
      );
      flushSync();
      await flushMicro();
      expect(downloadCalls).toHaveLength(dlBefore3a + 1);

      // (3b) Reviewer matrix: settled AND pending reads across t=5, t=10, t=20 (strictly older < t=30)
      //      and t=30 (equal-timestamp tie at newer KV revision):
      let baseMin = 10;
      for (const readState of ["settled", "pending"] as const) {
        for (const replayCase of [
          { label: "t5", sec: 5, isRealClear: false },
          { label: "t10", sec: 10, isRealClear: false },
          { label: "t20", sec: 20, isRealClear: false },
          { label: "t30", sec: 30, isRealClear: true },
        ] as const) {
          baseMin += 1;
          const mm = String(baseMin).padStart(2, "0");
          const isoAtSec = (sec: number) =>
            `2027-01-02T14:${mm}:${String(sec).padStart(2, "0")}.000000000Z`;

          // Evict and re-add roverBKey so each matrix cell starts from a clean per-vehicle episode:
          ws2Rig.latest.serverMessage(
            JSON.stringify({
              type: "delete",
              bucket: "ENTITY_STATES",
              key: roverBId,
              revision: rev++,
            }),
          );
          flushSync();
          expect(missionPlanStore.getCommitted(roverBKey)).toBeNull();
          expect(missionPlanStore.getNewestAcceptedObsNs(roverBKey)).toBeNull();

          const dlStartCount = downloadCalls.length;
          storedVehicleItems.set(roverBKey, plan3A);
          emitPeerKinematics(roverBKey, "127.0.0.1:14612");

          if (readState === "settled") {
            deferDownloads = false;
            // Restore 3 points from paused at t=10:
            putPeer(
              roverBKey,
              {
                "uxs.mission.state": "paused",
                "uxs.mission.seq": 1,
                "uxs.mission.total": 3,
                "uxs.mission.reachedseq": 0,
              },
              isoAtSec(10),
              isoAtSec(10),
            );
            viewportStore.selectEntity(roverBId);
            flushSync();
            await flushMicro();
            expect(downloadCalls).toHaveLength(dlStartCount + 1);
            expect(missionPlanStore.getCommitted(roverBKey)?.waypoints).toEqual(
              plan3A,
            );

            // Advance to active at t=30:
            putPeer(
              roverBKey,
              {
                "uxs.mission.state": "active",
                "uxs.mission.seq": 1,
                "uxs.mission.total": 3,
                "uxs.mission.reachedseq": 0,
              },
              isoAtSec(30),
              isoAtSec(30),
            );
            flushSync();
            expect(missionPlanStore.getCommitted(roverBKey)?.waypoints).toEqual(
              plan3A,
            );

            // Deliver no-mission stamped replayCase.sec at a higher KV revision:
            putPeer(
              roverBKey,
              {
                "uxs.mission.state": "no-mission",
                "uxs.mission.seq": 0,
                "uxs.mission.total": 65535,
              },
              isoAtSec(replayCase.sec),
            );
            flushSync();
            paintFrame();

            if (!replayCase.isRealClear) {
              // Strictly older (t=5, t=10, t=20 < t=30): route is NEVER lost even during the stale replay!
              expect(
                missionPlanStore.getCommitted(roverBKey)?.waypoints,
              ).toEqual(plan3A);
              expect(countRemainingLegs()).toBeGreaterThan(0);

              // Replay active t=30: ends with plan3A intact, latch true, and strictly 1 download!
              putPeer(
                roverBKey,
                {
                  "uxs.mission.state": "active",
                  "uxs.mission.seq": 1,
                  "uxs.mission.total": 3,
                  "uxs.mission.reachedseq": 0,
                },
                isoAtSec(30),
                isoAtSec(30),
              );
              flushSync();
              await flushMicro();
              expect(
                missionPlanStore.getCommitted(roverBKey)?.waypoints,
              ).toEqual(plan3A);
              expect(missionPlanStore.isAutoReadLatched(roverBKey)).toBe(true);
              expect(downloadCalls).toHaveLength(dlStartCount + 1);
            } else {
              // Equal timestamp tie (t=30 at newer KV revision) is a real clear:
              expect(missionPlanStore.getCommitted(roverBKey)).toBeNull();
              expect(missionPlanStore.isAutoReadLatched(roverBKey)).toBe(false);
              expect(countRemainingLegs()).toBe(0);

              // Next active plan at t=30 comes back through ONE new automatic read (plan3B):
              storedVehicleItems.set(roverBKey, plan3B);
              putPeer(
                roverBKey,
                {
                  "uxs.mission.state": "active",
                  "uxs.mission.seq": 0,
                  "uxs.mission.total": 3,
                },
                isoAtSec(30),
                isoAtSec(30),
              );
              flushSync();
              await flushMicro();
              expect(downloadCalls).toHaveLength(dlStartCount + 2);
              expect(
                missionPlanStore.getCommitted(roverBKey)?.waypoints,
              ).toEqual(plan3B);
              expect(missionPlanStore.isAutoReadLatched(roverBKey)).toBe(true);
            }
          } else {
            // Pending read history: start deferred read at paused t=10, advance to active t=30,
            // deliver no-mission at replayCase.sec, and resolve the pending read DURING the replay!
            deferDownloads = true;
            putPeer(
              roverBKey,
              {
                "uxs.mission.state": "paused",
                "uxs.mission.seq": 1,
                "uxs.mission.total": 3,
                "uxs.mission.reachedseq": 0,
              },
              isoAtSec(10),
              isoAtSec(10),
            );
            viewportStore.selectEntity(roverBId);
            flushSync();
            expect(downloadCalls).toHaveLength(dlStartCount + 1);
            expect(deferredDownloads).toHaveLength(1);
            const pendingRead = deferredDownloads.shift()!;

            // Advance to active at t=30 while read is still in flight:
            putPeer(
              roverBKey,
              {
                "uxs.mission.state": "active",
                "uxs.mission.seq": 1,
                "uxs.mission.total": 3,
                "uxs.mission.reachedseq": 0,
              },
              isoAtSec(30),
              isoAtSec(30),
            );
            flushSync();

            // Deliver no-mission stamped replayCase.sec at a higher KV revision while read is pending:
            putPeer(
              roverBKey,
              {
                "uxs.mission.state": "no-mission",
                "uxs.mission.seq": 0,
                "uxs.mission.total": 65535,
              },
              isoAtSec(replayCase.sec),
            );
            flushSync();

            // Resolve the pending read response DURING the replay (before replaying active t=30):
            deferDownloads = false;
            pendingRead.resolve(
              new Response(
                JSON.stringify({
                  ok: true,
                  result: {
                    vehicle_id: roverBKey,
                    sysid: 2,
                    count: plan3A.length,
                    items: plan3A,
                  },
                }),
                {
                  status: 200,
                  headers: { "Content-Type": "application/json" },
                },
              ),
            );
            await flushMicro();

            if (!replayCase.isRealClear) {
              // Pending response MUST NOT be discarded during stale t=5, t=10, or t=20 replay!
              expect(
                missionPlanStore.getCommitted(roverBKey)?.waypoints,
              ).toEqual(plan3A);

              putPeer(
                roverBKey,
                {
                  "uxs.mission.state": "active",
                  "uxs.mission.seq": 1,
                  "uxs.mission.total": 3,
                  "uxs.mission.reachedseq": 0,
                },
                isoAtSec(30),
                isoAtSec(30),
              );
              flushSync();
              await flushMicro();
              expect(
                missionPlanStore.getCommitted(roverBKey)?.waypoints,
              ).toEqual(plan3A);
              expect(missionPlanStore.isAutoReadLatched(roverBKey)).toBe(true);
              expect(downloadCalls).toHaveLength(dlStartCount + 1);
            } else {
              // Equal-timestamp tie t=30 ended episode 1 (invalidating pendingRead) and reset latch:
              expect(missionPlanStore.getCommitted(roverBKey)).toBeNull();
              expect(missionPlanStore.isAutoReadLatched(roverBKey)).toBe(false);

              storedVehicleItems.set(roverBKey, plan3B);
              putPeer(
                roverBKey,
                {
                  "uxs.mission.state": "active",
                  "uxs.mission.seq": 0,
                  "uxs.mission.total": 3,
                },
                isoAtSec(30),
                isoAtSec(30),
              );
              flushSync();
              await flushMicro();
              expect(downloadCalls).toHaveLength(dlStartCount + 2);
              expect(
                missionPlanStore.getCommitted(roverBKey)?.waypoints,
              ).toEqual(plan3B);
              expect(missionPlanStore.isAutoReadLatched(roverBKey)).toBe(true);
            }
          }
        }
      }

      // (3c) Confirmed Clear Plan before SKG updates sets newestAcceptedObsNs just past pre-clear observation (t + 1ns),
      //      ignoring replayed pre-clear t=30 plan while allowing one read for a newer t=31 plan:
      const clearTestPreIso = "2027-01-02T14:40:30.000000000Z";
      const clearTestNewIso = "2027-01-02T14:40:31.000000000Z";
      storedVehicleItems.set(roverBKey, plan3A);
      putPeer(
        roverBKey,
        {
          "uxs.mission.state": "paused",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 3,
        },
        clearTestPreIso,
        clearTestPreIso,
      );
      flushSync();
      ensureMissionDrawerOpen();
      hostEl
        .querySelector<HTMLButtonElement>('[data-testid="mission-clear-btn"]')!
        .click();
      await flushMicro();
      expect(missionPlanStore.getCommitted(roverBKey)).toBeNull();

      const dlAfterConfirmedClear = downloadCalls.length;
      // Stale replay of pre-clear paused observation at clearTestPreIso (< clearTestPreIso + 1ns) MUST NOT auto-read:
      putPeer(
        roverBKey,
        {
          "uxs.mission.state": "paused",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 3,
        },
        clearTestPreIso,
        clearTestPreIso,
      );
      flushSync();
      await flushMicro();
      expect(downloadCalls).toHaveLength(dlAfterConfirmedClear);

      // Genuinely newer plan at clearTestNewIso triggers 1 automatic read:
      storedVehicleItems.set(roverBKey, plan3B);
      putPeer(
        roverBKey,
        {
          "uxs.mission.state": "paused",
          "uxs.mission.seq": 0,
          "uxs.mission.total": 3,
        },
        clearTestNewIso,
        clearTestNewIso,
      );
      flushSync();
      await flushMicro();
      expect(downloadCalls).toHaveLength(dlAfterConfirmedClear + 1);
      expect(missionPlanStore.getCommitted(roverBKey)?.waypoints).toEqual(
        plan3B,
      );
    } finally {
      unmount(shellApp);
      hostEl.remove();
      getContextSpy.mockRestore();
      rafSpy.mockRestore();
      cafSpy.mockRestore();
      telemetryStore.disconnect();
      skgStore.disconnect();
    }
  });
});
