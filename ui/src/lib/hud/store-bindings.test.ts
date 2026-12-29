// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { flushSync, mount, unmount } from "svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import CortexWorkspace from "../components/CortexWorkspace.svelte";
import VehicleHud from "../components/VehicleHud.svelte";
import { createGraphSearchClient } from "../cortex/search-client";
import type { GraphQLClient } from "../graphql";
import { type VehicleEntityState, createSkgStore } from "../stores/skg.svelte";
import type {
  TelemetryStore,
  VehicleKinematics,
  VehicleTelemetryLinkState,
} from "../stores/telemetry.svelte";
import {
  MockWebSocketRig,
  buildVehicleStoredPayload,
} from "../stores/test-helpers";
import { createViewportStore } from "../stores/viewport.svelte";
import {
  buildStoreVehicleCollisionIndex,
  getTelemetryVehicleKeysForSysId,
  resolveStoreVehiclePose,
} from "./store-bindings";
import { EMPTY_VEHICLE_COLLISION_INDEX } from "./view-model";

function makeKinematicsSnapshot(
  vehicleKey: string,
  sysid: number,
  timestamp: number,
  receivedAtMs: number,
  vx = 6.0,
): VehicleKinematics {
  return {
    vehicle_key: vehicleKey,
    endpoint: "127.0.0.1:14561",
    sysid,
    domain: "quadcopter",
    seq: 7,
    msg_id: 32,
    quat_wxyz: [1, 0, 0, 0],
    has_attitude: true,
    body_rates: [0, 0, 0],
    ned_xyz: [25, -12, -30],
    has_local_pos: true,
    ned_vel: [vx, 0, 0],
    lat_lon_alt: [37.775, -122.419, 48.5],
    has_global_pos: true,
    hdg_deg: 0,
    has_heading: true,
    timestamp,
    receivedAtMs,
  };
}

function makeStubTelemetryStore(
  overrides: Partial<TelemetryStore> = {},
): TelemetryStore {
  return {
    status: "connected",
    url: "ws://127.0.0.1:8080/ws/telemetry",
    vehicleCount: 1,
    events: [],
    reconnectCount: 0,
    lastDisconnectedAt: null,
    droppedOutOfOrderCount: 0,
    malformedFrameCount: 0,
    connect: () => undefined,
    disconnect: () => undefined,
    getKinematics: () => undefined,
    getLinkState: () => undefined,
    kinematicsEntries: function* () {},
    onKinematicsAccepted: () => () => undefined,
    ingestRawFrame: () => undefined,
    clearEvents: () => undefined,
    reset: () => undefined,
    ...overrides,
  };
}

describe("hud/store-bindings.ts shared collision & pose store helpers", () => {
  const mountedHosts: HTMLElement[] = [];

  afterEach(() => {
    while (mountedHosts.length > 0) {
      mountedHosts.pop()?.remove();
    }
  });

  // spec: cop-ui / Gapless ENTITY_STATES SKG store, external contact separation, and GraphQL client
  it("resolves telemetry keys via direct getVehicleKeysForSysId or kinematicsByKeyEntries fallback and disambiguates standalone CortexWorkspace collisions", async () => {
    expect(getTelemetryVehicleKeysForSysId(null, 1)).toBeUndefined();
    expect(getTelemetryVehicleKeysForSysId(undefined, 1)).toBeUndefined();
    expect(
      getTelemetryVehicleKeysForSysId(makeStubTelemetryStore(), 1),
    ).toBeUndefined();

    const directKeys = new Set(["v4-127-0-0-1-p14561-s1"]);
    const fallbackEntries: Array<[string, VehicleKinematics]> = [
      [
        "v4-127-0-0-1-p14561-s1",
        makeKinematicsSnapshot("v4-127-0-0-1-p14561-s1", 1, 1_000, 1_000),
      ],
      [
        "v4-127-0-0-1-p14562-s1",
        makeKinematicsSnapshot("v4-127-0-0-1-p14562-s1", 1, 1_000, 1_000),
      ],
      [
        "v4-127-0-0-1-p14563-s2",
        makeKinematicsSnapshot("v4-127-0-0-1-p14563-s2", 2, 1_000, 1_000),
      ],
    ];

    const directStore = makeStubTelemetryStore({
      getVehicleKeysForSysId: (sysid) =>
        sysid === 1 ? directKeys : new Set<string>(),
      kinematicsByKeyEntries: () => fallbackEntries[Symbol.iterator](),
    });
    expect(
      Array.from(getTelemetryVehicleKeysForSysId(directStore, 1)!),
    ).toEqual(["v4-127-0-0-1-p14561-s1"]);

    const fallbackOnlyStore = makeStubTelemetryStore({
      kinematicsByKeyEntries: () => fallbackEntries[Symbol.iterator](),
    });
    expect(
      Array.from(getTelemetryVehicleKeysForSysId(fallbackOnlyStore, 1)!),
    ).toEqual(["v4-127-0-0-1-p14561-s1", "v4-127-0-0-1-p14562-s1"]);
    expect(
      Array.from(getTelemetryVehicleKeysForSysId(fallbackOnlyStore, 2)!),
    ).toEqual(["v4-127-0-0-1-p14563-s2"]);

    // Seed SKG with a single sysid=1 peer (127.0.0.1:14561) while WS #1 fallback store also tracks 127.0.0.1:14562.
    const ws2Rig = new MockWebSocketRig();
    const nowMs = Date.parse("2026-12-28T20:00:00.000Z");
    const nowIso = new Date(nowMs).toISOString();
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8080/ws/graph",
      now: () => nowMs,
      createSocket: ws2Rig.createSocket,
    });
    skgStore.connect();
    ws2Rig.latest.serverOpen();
    const stored = buildVehicleStoredPayload(
      1,
      { "dc.terms.title": "Alpha Quad", "uxs.link.tier": "sitl-local" },
      {
        org: "boxbotix",
        platform: "bbops",
        endpoint: "127.0.0.1:14561",
        observedAt: nowIso,
        updatedAt: nowIso,
      },
    );
    const entityId = stored.id;
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: entityId,
        revision: 1,
        payload: stored,
      }),
    );
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: 1,
      }),
    );

    expect(
      buildStoreVehicleCollisionIndex(skgStore).collidingSysIds.has(1),
    ).toBe(false);
    expect(
      buildStoreVehicleCollisionIndex(
        skgStore,
        fallbackOnlyStore,
      ).collidingSysIds.has(1),
    ).toBe(true);

    // Mount standalone CortexWorkspace (no external collisionIndex) with telemetryStore -> disambiguates 127.0.0.1:14561!
    const viewportStore = createViewportStore({ skgStore });
    viewportStore.selectEntity(entityId);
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
      fetchImpl: (async (_input, init) => {
        const body = JSON.parse(String(init?.body ?? "{}")) as {
          verb?: string;
        };
        if (body.verb === "globalSearch" || body.verb === "localSearch") {
          return new Response(
            JSON.stringify({
              ok: true,
              verb: body.verb,
              result: {
                indexed_revision: 1,
                damaged_entities: 0,
                producer: "graph-query",
                data: {
                  text: {
                    matches: [
                      {
                        id: entityId,
                        label: "Alpha Quad",
                        score: 4.2,
                        entity: {},
                      },
                    ],
                  },
                },
              },
            }),
            { status: 200 },
          );
        }
        return new Response(
          JSON.stringify({
            ok: false,
            verb: body.verb ?? "semantic",
            error: {
              class: "invalid",
              code: "not_enabled",
              message: "embeddings disabled",
            },
          }),
          { status: 200 },
        );
      }) as typeof fetch,
    });

    const hostStandalone = document.createElement("div");
    document.body.appendChild(hostStandalone);
    mountedHosts.push(hostStandalone);
    const standaloneApp = mount(CortexWorkspace, {
      target: hostStandalone,
      props: {
        skgStore,
        telemetryStore: fallbackOnlyStore,
        viewportStore,
        graphqlClient: mockGraphql,
        searchClient: mockSearch,
      },
    });
    flushSync();
    expect(
      hostStandalone.querySelector('[data-testid="cortex-target-context"]')
        ?.textContent,
    ).toContain("127.0.0.1:14561");

    const spyTelemetry = makeStubTelemetryStore({
      getVehicleKeysForSysId: vi.fn(() => {
        throw new Error(
          "external collisionIndex must short-circuit store scan",
        );
      }),
    });
    const hostSupplied = document.createElement("div");
    document.body.appendChild(hostSupplied);
    mountedHosts.push(hostSupplied);
    const suppliedApp = mount(CortexWorkspace, {
      target: hostSupplied,
      props: {
        skgStore,
        telemetryStore: spyTelemetry,
        collisionIndex: EMPTY_VEHICLE_COLLISION_INDEX,
        viewportStore,
        graphqlClient: mockGraphql,
        searchClient: mockSearch,
      },
    });
    flushSync();
    expect(
      hostSupplied.querySelector('[data-testid="cortex-target-context"]')
        ?.textContent,
    ).not.toContain("127.0.0.1:14561");

    await unmount(suppliedApp);
    await unmount(standaloneApp);
    skgStore.disconnect();
  });

  // spec: cop-ui / Primary attitude HUD, 4-state ControlAuthority banner, and external contact UI isolation
  it("enforces hasCurrentSessionSample session-freshness fallback in resolveStoreVehiclePose and mounted VehicleHud", async () => {
    const ws2Rig = new MockWebSocketRig();
    const baseMs = Date.parse("2026-12-28T20:05:00.000Z");
    const staleObsIso = new Date(baseMs - 15_000).toISOString();
    let clockMs = baseMs;
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8080/ws/graph",
      now: () => clockMs,
      createSocket: ws2Rig.createSocket,
    });
    skgStore.connect();
    ws2Rig.latest.serverOpen();
    const stored = buildVehicleStoredPayload(
      1,
      { "dc.terms.title": "Alpha Quad", "uxs.link.tier": "sitl-local" },
      {
        org: "boxbotix",
        platform: "bbops",
        endpoint: "127.0.0.1:14561",
        observedAt: staleObsIso,
        updatedAt: staleObsIso,
      },
    );
    const entityId = stored.id;
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: entityId,
        revision: 1,
        payload: stored,
      }),
    );
    ws2Rig.latest.serverMessage(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: 1,
      }),
    );
    const vehicle = skgStore.getCommandableVehicle(
      entityId,
    ) as VehicleEntityState;
    expect(vehicle).not.toBeNull();

    const preReconnectSnap = makeKinematicsSnapshot(
      "v4-127-0-0-1-p14561-s1",
      1,
      baseMs - 100,
      baseMs - 100,
      9.0,
    );
    let sessionSampleFresh = false;
    const sampleOnlyTelemetryStore = makeStubTelemetryStore({
      getKinematics: (key) =>
        String(key).includes("v4-127-0-0-1-p14561-s1")
          ? preReconnectSnap
          : undefined,
      getLinkState: (): VehicleTelemetryLinkState => ({
        vehicleKey: "v4-127-0-0-1-p14561-s1",
        endpoint: "127.0.0.1:14561",
        sysid: 1,
        linkLost: false,
        linkLostAtMs: null,
        linkLostTimestamp: null,
        lastPacketTimestamp: baseMs - 100,
        lastPacketReceivedAtMs: baseMs - 100,
      }),
      // Deliberately omit hasCurrentSessionKinematics so the hasCurrentSessionSample fallback is exercised.
      hasCurrentSessionSample: () => sessionSampleFresh,
    });

    const stalePose = resolveStoreVehiclePose(
      vehicle,
      sampleOnlyTelemetryStore,
      {
        skgStatus: "disconnected",
        nowMs: clockMs,
      },
    );
    expect(stalePose.stale).toBe(true);

    // FreshnessContext override takes precedence when supplied.
    const ctxOverriddenPose = resolveStoreVehiclePose(
      vehicle,
      sampleOnlyTelemetryStore,
      {
        skgStatus: "disconnected",
        freshnessContext: {
          hasCurrentTelemetryKinematicsSample: () => true,
          nowMs: clockMs,
        },
      },
    );
    expect(ctxOverriddenPose.stale).toBe(false);

    // Mount VehicleHud with hasCurrentSessionSample === false -> must render STALE badge!
    const hudHost = document.createElement("div");
    document.body.appendChild(hudHost);
    mountedHosts.push(hudHost);
    const hudApp = mount(VehicleHud, {
      target: hudHost,
      props: {
        telemetryStore: sampleOnlyTelemetryStore,
        vehicle,
        skgStatus: "disconnected",
        now: () => clockMs,
      },
    });
    flushSync();

    expect(
      hudHost.querySelector('[data-testid="hud-stale-badge"]')?.textContent,
    ).toBe("STALE");

    // Once current-session WS #1 kinematics arrive (hasCurrentSessionSample === true), remounted VehicleHud clears STALE.
    await unmount(hudApp);
    sessionSampleFresh = true;
    clockMs = baseMs + 50;
    const freshHudApp = mount(VehicleHud, {
      target: hudHost,
      props: {
        telemetryStore: sampleOnlyTelemetryStore,
        vehicle,
        skgStatus: "disconnected",
        now: () => clockMs,
      },
    });
    flushSync();

    expect(hudHost.querySelector('[data-testid="hud-stale-badge"]')).toBeNull();
    expect(
      hudHost.querySelector('[data-testid="hud-readout-gs"] dd')?.textContent,
    ).toBe("9.0 m/s");

    await unmount(freshHudApp);
    skgStore.disconnect();
  });
});
