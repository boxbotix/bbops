// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { MultiDirectedGraph } from "graphology";
import { flushSync, mount, unmount } from "svelte";
import { describe, expect, it, vi } from "vitest";
import SkgPane from "../components/SkgPane.svelte";
import type { GraphQLClient, PathSearchResult } from "../graphql";
import {
  type CopEntityState,
  type VehicleEntityState,
  createSkgStore,
} from "../stores/skg.svelte";
import {
  type TransitionEvent,
  createTelemetryStore,
} from "../stores/telemetry.svelte";
import { createViewportStore } from "../stores/viewport.svelte";
import {
  SKG_EDGE_PALETTE,
  SKG_HOVER_PILL_FILL,
  SKG_HOVER_TEXT_HEX,
  SKG_NODE_PALETTE,
  buildSkgTopologyModel,
  computeClampedLabelPlacement,
  drawSkgNodeHover,
  drawSkgNodeLabel,
  formatEntityTriples,
  formatTransitionEvent,
  syncTopologyToGraph,
} from "./graphology-adapter";
import {
  LayoutController,
  installSigmaCameraMotionPolicy,
  isSigmaContainerMeasurable,
  resetSigmaCamera,
  zoomInSigmaCamera,
  zoomOutSigmaCamera,
} from "./sigma-layout";
import {
  computeWcagContrastRatio,
  resolveCanvasThemePalette,
} from "../viewport/theme-palette";

function parseHexRgb(hex: string): [number, number, number] {
  const clean = hex.replace(/^#/, "");
  expect(clean).toHaveLength(6);
  return [
    Number.parseInt(clean.slice(0, 2), 16),
    Number.parseInt(clean.slice(2, 4), 16),
    Number.parseInt(clean.slice(4, 6), 16),
  ];
}

function isReservedSafetyHue(hex: string): boolean {
  const [r, g, b] = parseHexRgb(hex);
  const isRed = r > g + 40 && r > b + 40;
  const isAmber = r > 200 && g > 110 && b < 70;
  const isGreen = g > b + 25 && g > r + 40;
  return isRed || isAmber || isGreen;
}

function makeVehicle(sysid: number, peerEntityId?: string): VehicleEntityState {
  const id = `boxbotix.local.robotics.uxs.vehicle.${sysid}`;
  return {
    id,
    kind: "uxs-vehicle",
    title: `USV-${sysid}`,
    org: "boxbotix",
    platform: "local",
    sysid,
    domain: "surface-boat",
    authority: "companion-autonomous",
    companionMode: "autonomous-velocity",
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
      maxLoopDtUs: 1200,
      rttUs: 350,
    },
    attitudeQuaternion: [1, 0, 0, 0],
    attitudeRates: [0, 0, 0],
    ned: [sysid * 10, sysid * 5, 0],
    velocityNed: [1.2, 0.4, 0],
    headingDeg: 45,
    location: { latitude: 30.2672, longitude: -97.7431, altitude: 150 },
    kvRevision: 1,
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
    triples: [
      {
        subject: id,
        predicate: "uxs.authority.state",
        object: "companion-autonomous",
        source: "mavlink-ingest",
        timestamp: "2026-11-24T12:00:01Z",
        confidence: 1,
      },
      ...(peerEntityId
        ? [
            {
              subject: id,
              predicate: "cop.mission.assigned_sector",
              object: peerEntityId,
              source: "mission-planner",
              timestamp: "2026-11-24T12:00:00Z",
              confidence: 0.95,
            },
          ]
        : []),
    ],
  };
}

describe("SKG topology Graphology adapter, triple inspector, and transition timeline", () => {
  // spec: cop-ui / Live SKG topology graph, triple inspector, and transition event timeline
  it("projects SKG entities and pathSearch edges with non-safety palette tokens and position-preserving sync", () => {
    for (const hex of [
      ...Object.values(SKG_NODE_PALETTE),
      ...Object.values(SKG_EDGE_PALETTE),
    ]) {
      expect(isReservedSafetyHue(hex)).toBe(false);
    }

    const sectorId = "boxbotix.local.cop.geo.sector.bravo";
    const contactEntity: CopEntityState = {
      id: "boxbotix.local.tak.cot.contact.c1",
      kind: "external-contact",
      title: "Track-C1",
      contactType: "a-u-S",
      location: { latitude: 30.27, longitude: -97.74, altitude: 0 },
      kvRevision: 1,
      updatedAt: null,
      poisoned: false,
      poisonError: null,
      indexingProfile: null,
      source: "tak-bridge",
      observedAt: null,
      receivedAt: null,
      expiresAt: null,
      uncertaintyMeters: 15,
      feedStatus: "live",
      triples: [],
    };
    const v1 = makeVehicle(1, sectorId);

    const pathExpansion: PathSearchResult = {
      entities: [
        { id: v1.id, depth: 0 },
        { id: sectorId, depth: 1 },
        { id: contactEntity.id, depth: 2 },
      ],
      paths: [
        [
          {
            from: v1.id,
            predicate: "cop.mission.assigned_sector",
            to: sectorId,
          },
          {
            from: sectorId,
            predicate: "cop.sector.contains_contact",
            to: contactEntity.id,
          },
        ],
      ],
      truncated: false,
    };

    const model = buildSkgTopologyModel([v1, contactEntity], [pathExpansion]);
    expect(model.nodes.map((n) => n.id)).toEqual([
      sectorId,
      v1.id,
      contactEntity.id,
    ]);
    expect(model.edges).toHaveLength(2);
    for (const node of model.nodes) {
      expect(isReservedSafetyHue(node.color)).toBe(false);
    }
    for (const edge of model.edges) {
      expect(isReservedSafetyHue(edge.color)).toBe(false);
    }

    // Sync into Graphology and verify existing (x, y) coordinates survive 4 Hz attribute refreshes.
    const graph = new MultiDirectedGraph();
    const firstSync = syncTopologyToGraph(graph, model);
    expect(firstSync.structureChanged).toBe(true);
    expect(graph.order).toBe(3);
    expect(graph.size).toBe(2);

    graph.setNodeAttribute(v1.id, "x", 42.5);
    graph.setNodeAttribute(v1.id, "y", -19.25);

    const secondSync = syncTopologyToGraph(graph, model);
    expect(secondSync.structureChanged).toBe(false);
    expect(graph.getNodeAttribute(v1.id, "x")).toBe(42.5);
    expect(graph.getNodeAttribute(v1.id, "y")).toBe(-19.25);

    // Expanding a brand-new neighbor seeds near v1's existing (42.5, -19.25) position.
    const relayId = "boxbotix.local.mesh.halow.relay.node9";
    const expandedModel = buildSkgTopologyModel(
      [v1, contactEntity],
      [
        pathExpansion,
        {
          entities: [{ id: relayId, depth: 1 }],
          paths: [
            [{ from: v1.id, predicate: "uxs.link.via_relay", to: relayId }],
          ],
          truncated: false,
        },
      ],
    );
    const thirdSync = syncTopologyToGraph(graph, expandedModel);
    expect(thirdSync.structureChanged).toBe(true);
    const relayX = graph.getNodeAttribute(relayId, "x") as number;
    const relayY = graph.getNodeAttribute(relayId, "y") as number;
    expect(Math.hypot(relayX - 42.5, relayY - -19.25)).toBeCloseTo(4, 5);
  });

  // spec: cop-ui / Live SKG topology graph, triple inspector, and transition event timeline
  it("formats sorted entity triples, Lane 3 transition events, and SkgPane jsdom node selection/2-hop expansion", async () => {
    const sectorId = "boxbotix.local.cop.geo.sector.bravo";
    const v1 = makeVehicle(1, sectorId);
    const rows = formatEntityTriples(v1);
    expect(rows.map((r) => r.predicate)).toEqual([
      "cop.mission.assigned_sector",
      "uxs.authority.state",
    ]);
    expect(rows[0]?.confidencePct).toBe("95%");
    expect(rows[1]?.objectText).toBe("companion-autonomous");

    const baseEv: TransitionEvent = {
      sysid: 1,
      entity_id: v1.id,
      domain: "surface-boat",
      seq: 12,
      msg_id: 253,
      kind: "statustext",
      reasons: ["statustext"],
      armed: true,
      authority: "direct-crsf-override",
      prev_authority: "companion-teleop",
      companion_mode: "teleop-velocity",
      link_tier: "mesh-high-rate",
      flags: {
        clock_sync_locked: true,
        teleop_deadman_clamped: true,
        crsf_link_healthy: true,
        companion_trunk_healthy: true,
      },
      failsafes: 1,
      status_text: {
        severity: 2,
        text: "EKF yaw reset",
        id: 0,
        chunk_seq: 0,
      },
      timestamp: 1700000000000,
    };

    const statusFmt = formatTransitionEvent(baseEv);
    expect(statusFmt.severity).toBe("error");
    expect(statusFmt.detail).toBe("EKF yaw reset");

    const edgeFmt = formatTransitionEvent({
      ...baseEv,
      kind: "heartbeat_edge",
      reasons: ["crsf_preempt"],
    });
    expect(edgeFmt.severity).toBe("warning");
    expect(edgeFmt.detail).toContain(
      "companion-teleop -> direct-crsf-override",
    );

    const failsafeFmt = formatTransitionEvent({
      ...baseEv,
      kind: "failsafe_increment",
    });
    expect(failsafeFmt.severity).toBe("error");
    expect(failsafeFmt.headline).toContain("FAILSAFE #1");

    // Mount SkgPane in jsdom and verify fallback node click + 2-hop GraphQL expansion.
    const skgStore = createSkgStore();
    skgStore.entities.set(v1.id, v1);
    const telemetryStore = createTelemetryStore();
    const viewportStore = createViewportStore({ skgStore });

    const neighborId = "boxbotix.local.mesh.halow.relay.node3";
    const pathSearchMock = vi.fn().mockResolvedValue({
      data: {
        entities: [
          { id: v1.id, depth: 0 },
          { id: neighborId, depth: 1 },
        ],
        paths: [
          [{ from: v1.id, predicate: "uxs.link.via_relay", to: neighborId }],
        ],
        truncated: false,
      },
      damagedEntities: 0,
    });
    const graphqlClient: GraphQLClient = {
      endpoint: "/graph-gateway/graphql",
      entity: vi.fn(),
      entitiesByPrefix: vi.fn(),
      entitiesByPredicate: vi.fn(),
      pathSearch: pathSearchMock,
    };

    const host = document.createElement("div");
    document.body.appendChild(host);
    const app = mount(SkgPane, {
      target: host,
      props: { skgStore, telemetryStore, viewportStore, graphqlClient },
    });
    flushSync();

    const fallback = host.querySelector(
      '[data-testid="skg-topology-fallback"]',
    );
    expect(fallback).not.toBeNull();
    const nodeButtons = fallback!.querySelectorAll("button.node-item");
    expect(nodeButtons.length).toBeGreaterThanOrEqual(2);

    const v1Btn = Array.from(nodeButtons).find((btn) =>
      btn.textContent?.includes("surface-boat#1"),
    ) as HTMLButtonElement | undefined;
    expect(v1Btn).toBeDefined();
    v1Btn!.click();
    flushSync();
    expect(viewportStore.selectedEntityId).toBe(v1.id);
    expect(
      host.querySelector('[data-testid="skg-triple-inspector"]')?.textContent,
    ).toContain("uxs.authority.state");

    const expandBtn = Array.from(host.querySelectorAll("button.ctrl-btn")).find(
      (btn) => btn.textContent?.includes("2-Hop"),
    ) as HTMLButtonElement | undefined;
    expect(expandBtn).toBeDefined();
    expandBtn!.click();
    await vi.waitFor(() => {
      expect(pathSearchMock).toHaveBeenCalledWith({
        startEntity: v1.id,
        direction: "both",
        maxDepth: 2,
        maxNodes: 50,
      });
      flushSync();
      expect(fallback!.textContent).toContain("relay:node3");
    });

    unmount(app);
    host.remove();
  });

  // spec: cop-ui / Live SKG topology graph, triple inspector, and transition event timeline
  it("supports multiple predicates between the same ordered (source, target) pair across MultiDirectedGraph and SkgPane syncs", () => {
    const sectorId = "boxbotix.local.cop.geo.sector.bravo";
    const v1FirstSync = makeVehicle(1, sectorId);
    const v1SecondSync: VehicleEntityState = {
      ...v1FirstSync,
      kvRevision: 2,
      triples: [
        ...v1FirstSync.triples,
        {
          subject: v1FirstSync.id,
          predicate: "cop.comms.relay_target",
          object: sectorId,
          source: "mesh-router",
          timestamp: "2026-11-24T12:00:02Z",
          confidence: 0.9,
        },
      ],
    };

    const graph = new MultiDirectedGraph();
    expect(graph.multi).toBe(true);
    expect(graph.type).toBe("directed");

    const pass1 = syncTopologyToGraph(
      graph,
      buildSkgTopologyModel([v1FirstSync], []),
    );
    expect(pass1.structureChanged).toBe(true);
    expect(graph.size).toBe(1);

    const pass2 = syncTopologyToGraph(
      graph,
      buildSkgTopologyModel([v1SecondSync], []),
    );
    expect(pass2.structureChanged).toBe(true);
    expect(graph.size).toBe(2);
    expect(graph.areNeighbors(v1FirstSync.id, sectorId)).toBe(true);
    expect(
      graph
        .edges(v1FirstSync.id, sectorId)
        .map((edgeKey) => graph.getEdgeAttribute(edgeKey, "label"))
        .sort(),
    ).toEqual(["cop.comms.relay_target", "cop.mission.assigned_sector"]);

    // Also exercise mounted SkgPane across 2 live skgStore updates + node selection.
    const skgStore = createSkgStore();
    skgStore.entities.set(v1FirstSync.id, v1FirstSync);
    const telemetryStore = createTelemetryStore();
    const viewportStore = createViewportStore({ skgStore });
    const graphqlClient: GraphQLClient = {
      endpoint: "/graph-gateway/graphql",
      entity: vi.fn(),
      entitiesByPrefix: vi.fn(),
      entitiesByPredicate: vi.fn(),
      pathSearch: vi.fn(),
    };

    const host = document.createElement("div");
    document.body.appendChild(host);
    const app = mount(SkgPane, {
      target: host,
      props: { skgStore, telemetryStore, viewportStore, graphqlClient },
    });
    flushSync();
    expect(host.textContent).toContain("2N · 1E");

    skgStore.entities.set(v1SecondSync.id, v1SecondSync);
    viewportStore.selectEntity(v1SecondSync.id);
    flushSync();
    expect(host.textContent).toContain("2N · 2E");

    unmount(app);
    host.remove();
  });

  // spec: cop-ui / Live SKG topology graph, triple inspector, and transition event timeline
  it("renders collision-free Triple Inspector rows with Timestamp column when multiple assertions share predicate and timestamp", () => {
    const base = makeVehicle(2);
    const multiSourceVehicle: VehicleEntityState = {
      ...base,
      triples: [
        {
          subject: base.id,
          predicate: "cop.intel.observation",
          object: "wake-plume-bearing-085",
          source: "sensor-alpha",
          timestamp: "2026-11-24T12:00:00Z",
          confidence: 0.9,
        },
        {
          subject: base.id,
          predicate: "cop.intel.observation",
          object: "acoustic-contact-bearing-087",
          source: "sensor-bravo",
          timestamp: "2026-11-24T12:00:00Z",
          confidence: 0.85,
        },
        {
          subject: base.id,
          predicate: "cop.intel.note",
          object: "first unclocked operator tag",
          source: "operator-1",
          timestamp: "",
          confidence: 1,
        },
        {
          subject: base.id,
          predicate: "cop.intel.note",
          object: "second unclocked operator tag",
          source: "operator-2",
          timestamp: "",
          confidence: 1,
        },
      ],
    };

    const skgStore = createSkgStore();
    skgStore.entities.set(multiSourceVehicle.id, multiSourceVehicle);
    const telemetryStore = createTelemetryStore();
    const viewportStore = createViewportStore({ skgStore });
    viewportStore.selectEntity(multiSourceVehicle.id);
    const graphqlClient: GraphQLClient = {
      endpoint: "/graph-gateway/graphql",
      entity: vi.fn(),
      entitiesByPrefix: vi.fn(),
      entitiesByPredicate: vi.fn(),
      pathSearch: vi.fn(),
    };

    const host = document.createElement("div");
    document.body.appendChild(host);
    const app = mount(SkgPane, {
      target: host,
      props: { skgStore, telemetryStore, viewportStore, graphqlClient },
    });
    flushSync();

    const inspector = host.querySelector(
      '[data-testid="skg-triple-inspector"]',
    );
    expect(inspector).not.toBeNull();
    const headers = Array.from(inspector!.querySelectorAll("thead th")).map(
      (th) => th.textContent?.trim(),
    );
    expect(headers).toEqual(["Field", "Value", "Source", "Timestamp"]);

    const bodyRows = Array.from(inspector!.querySelectorAll("tbody tr"));
    expect(bodyRows).toHaveLength(4);
    const tableText = inspector!.querySelector("tbody")?.textContent ?? "";
    expect(tableText).toContain("sensor-alpha");
    expect(tableText).toContain("sensor-bravo");
    expect(tableText).toContain("2026-11-24T12:00:00Z");
    expect(tableText).toContain("operator-1");
    expect(tableText).toContain("operator-2");
    expect(tableText).toContain("unknown");

    unmount(app);
    host.remove();
  });

  // spec: cop-ui / Full-stack headless browser COP end-to-end verification and visual legibility
  it("renders high-contrast dark SKG hover pills without #ffffff fills and clamps or truncates wide node labels inside the stage", () => {
    expect(SKG_HOVER_PILL_FILL).toBe("#0f172a");
    expect(SKG_HOVER_TEXT_HEX).toBe("#f8fafc");
    expect(isReservedSafetyHue(SKG_HOVER_PILL_FILL)).toBe(false);

    // Interior node places label to the right of the disc.
    const interior = computeClampedLabelPlacement(120, 90, 9, 88, 11, 360);
    expect(interior.side).toBe("right");
    expect(interior.boxX + interior.boxWidth).toBeLessThanOrEqual(356);

    // Right-edge node flips label left of the disc so boxX + boxWidth stays inside stageWidthPx - 4.
    const rightEdge = computeClampedLabelPlacement(338, 90, 9, 112, 11, 360);
    expect(rightEdge.side).toBe("left");
    expect(rightEdge.boxX).toBeGreaterThanOrEqual(4);
    expect(rightEdge.boxX + rightEdge.boxWidth).toBeLessThanOrEqual(356);

    // Label wider than the entire 360px stage (440px) never overflows [4, 356].
    const widerPlacement = computeClampedLabelPlacement(
      180,
      90,
      9,
      440,
      11,
      360,
    );
    expect(widerPlacement.boxX).toBeGreaterThanOrEqual(4);
    expect(widerPlacement.boxX + widerPlacement.boxWidth).toBeLessThanOrEqual(
      356,
    );

    const fillStylesUsed: string[] = [];
    const drawnLabels: Array<{ text: string; x: number; y: number }> = [];
    const drawnRects: Array<{ x: number; y: number; w: number; h: number }> =
      [];
    let currentFill = "#000000";

    const mockCtx = {
      canvas: { clientWidth: 360, width: 720 },
      font: "",
      lineWidth: 1,
      strokeStyle: "",
      get fillStyle() {
        return currentFill;
      },
      set fillStyle(val: string) {
        currentFill = val;
        fillStylesUsed.push(val.toLowerCase());
      },
      save: vi.fn(),
      restore: vi.fn(),
      beginPath: vi.fn(),
      arc: vi.fn(),
      fill: vi.fn(),
      stroke: vi.fn(),
      measureText: (txt: string) => ({ width: Array.from(txt).length * 7 }),
      fillRect: (x: number, y: number, w: number, h: number) => {
        drawnRects.push({ x, y, w, h });
      },
      strokeRect: vi.fn(),
      fillText: (text: string, x: number, y: number) => {
        drawnLabels.push({ text, x, y });
      },
    } as unknown as CanvasRenderingContext2D;

    const settings = {
      labelSize: 11,
      labelFont: "monospace",
      labelWeight: "600",
      labelColor: { color: "#e2e8f0" },
    };

    drawSkgNodeLabel(
      mockCtx,
      {
        x: 342,
        y: 80,
        size: 9,
        label: "quadcopter#1 [companion-teleop]",
        color: "#06b6d4",
      },
      settings,
    );
    expect(drawnLabels).toHaveLength(1);
    expect(drawnLabels[0]!.x).toBeLessThan(342);

    drawSkgNodeHover(
      mockCtx,
      {
        x: 342,
        y: 80,
        size: 9,
        label: "quadcopter#1 [companion-teleop]",
        color: "#06b6d4",
      },
      settings,
    );
    expect(drawnRects).toHaveLength(1);
    expect(drawnRects[0]!.x).toBeGreaterThanOrEqual(4);
    expect(drawnRects[0]!.x + drawnRects[0]!.w).toBeLessThanOrEqual(356);
    expect(fillStylesUsed).toContain("#0f172a");
    expect(fillStylesUsed).toContain("#f8fafc");
    expect(fillStylesUsed).not.toContain("#fff");
    expect(fillStylesUsed).not.toContain("#ffffff");

    // External contact title wider than the 360px stage (66 chars * 7px = 462px) at left, center, and right coordinates.
    const wideContactTitle =
      "AIS Maritime Contact Vessel Harbor-77 Long-Range Patrol Track Alpha";
    expect(Array.from(wideContactTitle).length * 7).toBeGreaterThan(360);

    for (const nodeX of [18, 180, 342]) {
      drawnLabels.length = 0;
      drawnRects.length = 0;

      drawSkgNodeLabel(
        mockCtx,
        {
          x: nodeX,
          y: 110,
          size: 8,
          label: wideContactTitle,
          color: "#a855f7",
        },
        settings,
      );
      expect(drawnLabels).toHaveLength(1);
      const normalLabel = drawnLabels[0]!;
      expect(normalLabel.text.endsWith("…")).toBe(true);
      const normalWidth = Array.from(normalLabel.text).length * 7;
      expect(normalLabel.x).toBeGreaterThanOrEqual(4);
      expect(normalLabel.x + normalWidth).toBeLessThanOrEqual(356);

      drawSkgNodeHover(
        mockCtx,
        {
          x: nodeX,
          y: 110,
          size: 8,
          label: wideContactTitle,
          color: "#a855f7",
        },
        settings,
      );
      expect(drawnRects).toHaveLength(1);
      expect(drawnLabels).toHaveLength(2);
      const pill = drawnRects[0]!;
      const hoverLabel = drawnLabels[1]!;
      expect(pill.x).toBeGreaterThanOrEqual(4);
      expect(pill.x + pill.w).toBeLessThanOrEqual(356);
      expect(hoverLabel.text.endsWith("…")).toBe(true);
      const hoverWidth = Array.from(hoverLabel.text).length * 7;
      expect(hoverLabel.x).toBeGreaterThanOrEqual(pill.x);
      expect(hoverLabel.x + hoverWidth).toBeLessThanOrEqual(pill.x + pill.w);
    }
  });

  // spec: cop-ui / Three-step sans/mono typography, control-role grammar, WCAG 2.2 AA Dark and Daylight themes, target sizing, and single-task narrow layout
  it("skips ForceAtlas2 worker startup under reducedMotion while retaining seeded coordinates and paints >= 4.5:1 Sigma labels and hover pills in both Dark and Daylight themes", async () => {
    const sectorId = "boxbotix.local.cop.geo.sector.bravo";
    const v1 = makeVehicle(1, sectorId);
    const model = buildSkgTopologyModel([v1], []);
    const graph = new MultiDirectedGraph();
    syncTopologyToGraph(graph, model);
    const seededV1 = {
      x: graph.getNodeAttribute(v1.id, "x") as number,
      y: graph.getNodeAttribute(v1.id, "y") as number,
    };
    const seededSector = {
      x: graph.getNodeAttribute(sectorId, "x") as number,
      y: graph.getNodeAttribute(sectorId, "y") as number,
    };

    const runningTransitions: boolean[] = [];
    const controller = new LayoutController((running) => {
      runningTransitions.push(running);
    });

    // When Worker + URL.createObjectURL exist, normal motion starts the FA2 worker, whereas reducedMotion stops any active worker and skips worker creation while retaining seeded positions untouched.
    let workerConstructions = 0;
    let workerTerminations = 0;
    class FakeWorker {
      onmessage: ((ev: MessageEvent) => void) | null = null;
      constructor(_url: string | URL) {
        workerConstructions += 1;
      }
      postMessage(): void {}
      addEventListener(): void {}
      removeEventListener(): void {}
      terminate(): void {
        workerTerminations += 1;
      }
    }
    const origCreateObjectURL = URL.createObjectURL;
    const origRevokeObjectURL = URL.revokeObjectURL;
    URL.createObjectURL = vi.fn(() => "blob:bbops-fa2-test");
    URL.revokeObjectURL = vi.fn();
    vi.stubGlobal("Worker", FakeWorker);
    try {
      expect(controller.start(graph, 3000, { reducedMotion: false })).toBe(
        true,
      );
      expect(workerConstructions).toBe(1);
      expect(runningTransitions).toEqual([true]);

      expect(controller.start(graph, 3000, { reducedMotion: true })).toBe(
        false,
      );
      expect(workerConstructions).toBe(1);
      expect(workerTerminations).toBe(1);
      expect(runningTransitions).toEqual([true, false]);
      expect(graph.getNodeAttribute(v1.id, "x")).toBe(seededV1.x);
      expect(graph.getNodeAttribute(v1.id, "y")).toBe(seededV1.y);
      expect(graph.getNodeAttribute(sectorId, "x")).toBe(seededSector.x);
      expect(graph.getNodeAttribute(sectorId, "y")).toBe(seededSector.y);
    } finally {
      controller.stop();
      vi.unstubAllGlobals();
      URL.createObjectURL = origCreateObjectURL;
      URL.revokeObjectURL = origRevokeObjectURL;
    }

    // Verify actual painted fillStyle pairs for drawSkgNodeLabel and drawSkgNodeHover in Dark and Daylight themes.
    for (const theme of ["dark", "daylight"] as const) {
      const palette = resolveCanvasThemePalette(theme);
      let activeFill = "#000000";
      const rectFills: string[] = [];
      const textFills: string[] = [];
      const ctx = {
        canvas: { clientWidth: 360, width: 720 },
        font: "",
        lineWidth: 1,
        strokeStyle: "",
        get fillStyle() {
          return activeFill;
        },
        set fillStyle(val: string) {
          activeFill = val.toLowerCase();
        },
        save: vi.fn(),
        restore: vi.fn(),
        beginPath: vi.fn(),
        arc: vi.fn(),
        fill: vi.fn(),
        stroke: vi.fn(),
        measureText: (txt: string) => ({ width: Array.from(txt).length * 7 }),
        fillRect: () => {
          rectFills.push(activeFill);
        },
        strokeRect: vi.fn(),
        fillText: () => {
          textFills.push(activeFill);
        },
      } as unknown as CanvasRenderingContext2D;

      drawSkgNodeLabel(
        ctx,
        { x: 120, y: 90, size: 8, label: "quadcopter#1", color: "#3b82f6" },
        {
          labelSize: 12,
          labelFont: "sans-serif",
          labelWeight: "600",
          labelColor: { color: palette.sigmaLabelText },
        },
        theme,
      );
      expect(textFills).toHaveLength(1);
      expect(
        computeWcagContrastRatio(textFills[0]!, palette.sigmaStageBg),
      ).toBeGreaterThanOrEqual(4.5);

      textFills.length = 0;
      drawSkgNodeHover(
        ctx,
        { x: 120, y: 90, size: 8, label: "quadcopter#1", color: "#3b82f6" },
        {
          labelSize: 12,
          labelFont: "sans-serif",
          labelWeight: "600",
          labelColor: { color: palette.sigmaLabelText },
        },
        theme,
      );
      expect(rectFills).toHaveLength(1);
      expect(textFills).toHaveLength(1);
      expect(rectFills[0]).not.toBe("#ffffff");
      expect(
        computeWcagContrastRatio(textFills[0]!, rectFills[0]!),
      ).toBeGreaterThanOrEqual(4.5);
    }

    // Real installed Sigma Camera under fixed clock: reduced-motion snaps buttons, wheel (250ms), and double-click/tap (200ms) finitely on frame 1 (zero NaN), normal motion animates across rAF, and live reduced-motion flip cancels and snaps mid-animation!
    const hadWebGL = "WebGLRenderingContext" in globalThis;
    const hadWebGL2 = "WebGL2RenderingContext" in globalThis;
    if (!hadWebGL) {
      vi.stubGlobal("WebGLRenderingContext", class {});
    }
    if (!hadWebGL2) {
      vi.stubGlobal("WebGL2RenderingContext", class {});
    }
    const { Camera } = await import("sigma");
    let fakeNowMs = 1_700_000_000_000;
    const nowSpy = vi.spyOn(Date, "now").mockImplementation(() => fakeNowMs);
    const rafQueue: FrameRequestCallback[] = [];
    const rafSpy = vi
      .spyOn(globalThis, "requestAnimationFrame")
      .mockImplementation((cb) => {
        rafQueue.push(cb);
        return rafQueue.length;
      });
    const cafSpy = vi
      .spyOn(globalThis, "cancelAnimationFrame")
      .mockImplementation(() => {});

    try {
      let reduced = true;
      const cam = new Camera();
      const policy = installSigmaCameraMotionPolicy(cam, () => reduced)!;
      expect(policy).not.toBeNull();

      // 1. Buttons (+, -, Fit) under reduced motion with fixed Date.now -> finite first-frame state, zero rAF, zero NaN!
      zoomInSigmaCamera(cam, true, 150);
      expect(cam.isAnimated()).toBe(false);
      expect(Number.isFinite(cam.ratio)).toBe(true);
      expect(cam.ratio).toBeCloseTo(1 / 1.5, 6);

      zoomOutSigmaCamera(cam, true, 150);
      expect(cam.isAnimated()).toBe(false);
      expect(cam.ratio).toBeCloseTo(1, 6);

      // 2. Wheel (250ms) and double-click/double-tap (200ms) gesture calls into cam.animate(...) under reduced motion -> immediate finite snap!
      void cam.animate(
        { x: 0.32, y: 0.68, ratio: 0.45 },
        { duration: 250, easing: "quadraticOut" },
      );
      expect(cam.isAnimated()).toBe(false);
      expect(cam.getState()).toMatchObject({
        x: 0.32,
        y: 0.68,
        ratio: 0.45,
        angle: 0,
      });

      void cam.animate(
        { x: 0.6, y: 0.4, ratio: 0.25 },
        { duration: 200, easing: "quadraticInOut" },
      );
      expect(cam.isAnimated()).toBe(false);
      expect(cam.getState()).toMatchObject({
        x: 0.6,
        y: 0.4,
        ratio: 0.25,
      });

      // Even an explicit duration: 0 call produces a finite ratio (never 0/0 NaN!).
      void cam.animate({ ratio: 0.8 }, { duration: 0 });
      expect(Number.isFinite(cam.ratio)).toBe(true);
      expect(cam.ratio).toBeCloseTo(0.8, 6);

      resetSigmaCamera(cam, true, 180);
      expect(cam.getState()).toEqual({ x: 0.5, y: 0.5, ratio: 1, angle: 0 });

      // 3. Normal motion animates progressively over rAF, and flipping prefersReducedMotion live snaps immediately to the target!
      reduced = false;
      rafQueue.length = 0;
      zoomInSigmaCamera(cam, false, 200);
      expect(cam.isAnimated()).toBe(true);
      expect(cam.ratio).toBeCloseTo(1, 6);

      fakeNowMs += 50;
      rafQueue.shift()?.(fakeNowMs);
      expect(cam.isAnimated()).toBe(true);
      expect(cam.ratio).toBeLessThan(1);
      expect(cam.ratio).toBeGreaterThan(1 / 1.5);

      // Live prefers-reduced-motion flip mid-animation cancels rAF and settles directly on 1 / 1.5!
      reduced = true;
      policy.syncReducedMotion(true);
      expect(cam.isAnimated()).toBe(false);
      expect(cam.ratio).toBeCloseTo(1 / 1.5, 6);

      // Container measurability guard rejects [hidden] ancestors so hidden graphs never initialize or refresh Sigma.
      const hiddenParent = document.createElement("section");
      hiddenParent.hidden = true;
      const childHost = document.createElement("div");
      hiddenParent.appendChild(childHost);
      expect(isSigmaContainerMeasurable(childHost)).toBe(false);
      hiddenParent.hidden = false;
      expect(isSigmaContainerMeasurable(childHost)).toBe(true);

      policy.dispose();
    } finally {
      nowSpy.mockRestore();
      rafSpy.mockRestore();
      cafSpy.mockRestore();
      if (!hadWebGL || !hadWebGL2) {
        vi.unstubAllGlobals();
      }
    }
  });

  // spec: cop-ui / Three-step sans/mono typography, control-role grammar, WCAG 2.2 AA Dark and Daylight themes, target sizing, and single-task narrow layout
  it("settles an in-flight 250 ms Sigma camera zoom immediately when prefersReducedMotion flips true on mounted SkgPane", async () => {
    const hadWebGL = "WebGLRenderingContext" in globalThis;
    const hadWebGL2 = "WebGL2RenderingContext" in globalThis;
    if (!hadWebGL) {
      vi.stubGlobal("WebGLRenderingContext", class {});
    }
    if (!hadWebGL2) {
      vi.stubGlobal("WebGL2RenderingContext", class {});
    }
    const { Camera } = await import("sigma");

    let clockMs = 8_000;
    const nowSpy = vi.spyOn(Date, "now").mockImplementation(() => clockMs);
    let nextRafId = 1;
    const rafQueue = new Map<number, FrameRequestCallback>();
    const rafSpy = vi
      .spyOn(globalThis, "requestAnimationFrame")
      .mockImplementation((cb: FrameRequestCallback) => {
        const id = nextRafId++;
        rafQueue.set(id, cb);
        return id;
      });
    const cafSpy = vi
      .spyOn(globalThis, "cancelAnimationFrame")
      .mockImplementation((id: number) => {
        rafQueue.delete(id);
      });

    const skgStore = createSkgStore();
    const telemetryStore = createTelemetryStore();
    const viewportStore = createViewportStore({ skgStore });
    viewportStore.setPrefersReducedMotion(false);

    const realCamera = new Camera();
    class CameraBackedSigma {
      getCamera() {
        return realCamera;
      }
      refresh(): void {}
      kill(): void {}
      on(): void {}
      setSetting(): void {}
    }

    const mockGraphql: GraphQLClient = {
      endpoint: "/graph-gateway/graphql",
      entity: vi.fn(),
      entitiesByPrefix: vi.fn(),
      entitiesByPredicate: vi.fn(),
      pathSearch: vi.fn(),
    };

    const hostEl = document.createElement("div");
    document.body.appendChild(hostEl);
    const app = mount(SkgPane, {
      target: hostEl,
      props: {
        skgStore,
        telemetryStore,
        viewportStore,
        graphqlClient: mockGraphql,
        probeWebGL: () => true,
        loadSigma: async () =>
          CameraBackedSigma as unknown as NonNullable<
            Parameters<typeof SkgPane>[1]["loadSigma"]
          > extends () => Promise<infer C>
            ? C
            : never,
      },
    });
    flushSync();

    try {
      await vi.waitFor(() => {
        flushSync();
        expect(
          hostEl
            .querySelector('[data-testid="skg-sigma-stage"]')
            ?.getAttribute("data-sigma-ready"),
        ).toBe("true");
      });

      realCamera.animate({ ratio: 0.6 }, { duration: 250 });
      expect(realCamera.isAnimated()).toBe(true);
      expect(realCamera.getState().ratio).toBe(1);
      expect(rafQueue.size).toBeGreaterThan(0);

      // Flip prefersReducedMotion -> true on mounted SkgPane without calling policy.syncReducedMotion manually!
      viewportStore.setPrefersReducedMotion(true);
      flushSync();

      expect(realCamera.isAnimated()).toBe(false);
      expect(realCamera.getState().ratio).toBeCloseTo(0.6, 6);
      expect(rafQueue.size).toBe(0);
    } finally {
      unmount(app);
      hostEl.remove();
      nowSpy.mockRestore();
      rafSpy.mockRestore();
      cafSpy.mockRestore();
      if (!hadWebGL || !hadWebGL2) {
        vi.unstubAllGlobals();
      }
    }
  });

  // spec: cop-ui / Latest-wins kinematic store and bounded transition event ring buffer
  it("formats mission_current_edge and mission_item_reached transition events as non-safety nominal rows", () => {
    const baseEvent: Omit<TransitionEvent, "kind" | "mission"> = {
      sysid: 2,
      entity_id: "boxbotix.local.robotics.uxs.vehicle.2",
      domain: "rover",
      seq: 14,
      msg_id: 42,
      reasons: ["mission_current_edge"],
      armed: true,
      authority: "companion-autonomous",
      companion_mode: "autonomous-velocity",
      link_tier: "sitl-local",
      flags: {
        clock_sync_locked: true,
        teleop_deadman_clamped: false,
        crsf_link_healthy: true,
        companion_trunk_healthy: true,
      },
      failsafes: 0,
      timestamp: 1_732_500_000_000,
    };

    const currentRow = formatTransitionEvent({
      ...baseEvent,
      kind: "mission_current_edge",
      mission: { state: "active", seq: 1, total: 4, reached_seq: 0 },
    });
    expect(currentRow.severity).toBe("nominal");
    expect(currentRow.headline).toBe("SYS#2 MISSION");
    expect(currentRow.detail).toContain("active · WP 2/4");
    expect(currentRow.detail).toContain("(mission_current_edge)");

    const emptyRow = formatTransitionEvent({
      ...baseEvent,
      kind: "mission_current_edge",
      mission: { state: "no-mission", seq: 0, total: 65535, reached_seq: -1 },
    });
    expect(emptyRow.severity).toBe("nominal");
    expect(emptyRow.detail).toContain("no-mission");
    expect(emptyRow.detail).not.toContain("65535");

    const reachedRow = formatTransitionEvent({
      ...baseEvent,
      msg_id: 46,
      reasons: ["mission_item_reached"],
      kind: "mission_item_reached",
      mission: { state: "active", seq: 2, total: 4, reached_seq: 1 },
    });
    expect(reachedRow.severity).toBe("nominal");
    expect(reachedRow.headline).toBe("SYS#2 WP REACHED");
    expect(reachedRow.detail).toContain("active · WP 2");
  });
});
