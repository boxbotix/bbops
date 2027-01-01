<!--
  SPDX-License-Identifier: MIT
  Copyright (c) 2026 Complete 360 Studio
  Copyright (c) 2026 boxbotix

  Provenance: Adapted from imperative DPR-aware requestAnimationFrame 2D canvas
  lifecycle in C360Studio/semboids ui/src/lib/components/FlockCanvas.svelte
  @ 37dbdb088438a2601c8556d012ab2c33bec85da2 (MIT).
-->
<script lang="ts">
  import { onMount, untrack, type Snippet } from "svelte";
  import { SvelteMap, SvelteSet } from "svelte/reactivity";
  import CopilotPanel from "$lib/components/CopilotPanel.svelte";
  import MissionPlannerDrawer, {
    type MissionCandidateMeta,
    type MissionCommittedUpdateMeta,
  } from "$lib/components/MissionPlannerDrawer.svelte";
  import WhiteboardTools, {
    type DrawToolMode,
  } from "$lib/components/WhiteboardTools.svelte";
  import {
    type ActuationController,
    type ControlClient,
    parseMissionTimestampNs,
  } from "$lib/control/actuation.svelte";
  import {
    ANNOTATION_PALETTE,
    type AnnotationClient,
    type GeoCoord,
    MAX_ANNOTATION_VERTICES,
    formatBearingDeg,
    formatRangeMeters,
  } from "$lib/director/annotations";
  import type { CopilotClient } from "$lib/director/copilot-client";
  import {
    buildStoreVehicleCollisionIndex,
    resolveStoreVehiclePose,
  } from "$lib/hud/store-bindings";
  import {
    type FleetFreshnessContext,
    type ResolvedVehiclePose,
    doesVehicleCollide,
    evaluateVehicleFreshness,
    overlayLatestTelemetryTransition,
    resolveVehicleEndpoint,
  } from "$lib/hud/view-model";
  import type { MissionWaypoint } from "$lib/mission/survey";
  import {
    type AnnotationEntityState,
    type CopViewshedGeometry,
    type SkgStore,
    type VehicleEntityState,
    deadReckonExternalContact,
    isCommandableVehicle,
  } from "$lib/stores/skg.svelte";
  import type { TelemetryStore } from "$lib/stores/telemetry.svelte";
  import { resolveVehicleKey, telemetryLookupKey } from "$lib/uxs";
  import {
    COP_LAYERS,
    DECLUTTER_LEVELS,
    FLIR_RAMPS,
    OPTICS_PRESETS,
    type ViewportStore,
  } from "$lib/stores/viewport.svelte";
  import { UXS_DOMAIN_KINDS } from "$lib/uxs";
  import type {
    ViewportAdapter,
    ViewportCameraState,
    WorldPoint,
  } from "$lib/viewport/adapter";
  import {
    MapLibreAdapter,
    mountMapLibreSurface,
  } from "$lib/viewport/maplibre-adapter";
  import {
    COCKPIT_CAMERA_PITCH_DEG,
    type ComputeFleetFitOptions,
    DEFAULT_ZOOM_PX_PER_M,
    type FleetFitPoint,
    OBLIQUE_CAMERA_PITCH_DEG,
    type TerrainClearanceReading,
    WakeTrailBook,
    anchorSharedFrameOrigin,
    computeCrabAngleVectors,
    computeFleetFitCamera,
    computeTerrainClearance,
    doesFleetCameraFit,
    llaToLocalNed,
    localNedToLla,
    resolveContactPalette,
    resolveDomainGlyphKind,
    resolveRangeRingLabelPosition,
    resolveVehicleSafetyTone,
    shouldClampDomainToGround,
  } from "$lib/viewport/ned-grid";
  import { OpticsCrossfadeMachine } from "$lib/viewport/optics/crossfade";
  import {
    type OpticsCssBox,
    type OpticsRendererStatus,
    type OpticsSourceElement,
    OpticsSurfaceRenderer,
  } from "$lib/viewport/optics/renderer";
  import {
    FLIR_RAMP_LABELS,
    OPTICS_CONTRAST_MAX,
    OPTICS_CONTRAST_MIN,
    OPTICS_GAIN_MAX,
    OPTICS_GAIN_MIN,
    OPTICS_PRESET_LABELS,
  } from "$lib/viewport/optics/shaders";
  import {
    type OverlayCandidate,
    type ScreenRect,
    computeRangeAndBearing,
    formatRangeBearingCallout,
    placeMissionRouteLabel,
    planScreenSpaceOverlays,
  } from "$lib/viewport/reticle-lod";
  import { resolveCanvasThemePalette } from "$lib/viewport/theme-palette";

  interface Props {
    telemetryStore: TelemetryStore;
    skgStore: SkgStore;
    viewportStore: ViewportStore;
    adapter?: ViewportAdapter;
    videoPrimary?: boolean;
    freshLoadWidthDeltaPx?: number;
    freshLoadHeightDeltaPx?: number;
    floatingOverlayInsets?: {
      readonly leftPx: number;
      readonly rightPx: number;
    };
    surfaceSlot?: Snippet;
    annotationClient?: AnnotationClient;
    copilotClient?: CopilotClient;
    actuationController?: ActuationController;
    controlClient?: ControlClient;
    freshnessContext?: FleetFreshnessContext;
    now?: () => number;
    onSyncHash?: (hash: string) => void;
    onPickEntity?: (entityId: string | null) => void;
  }

  let {
    telemetryStore,
    skgStore,
    viewportStore,
    adapter = new MapLibreAdapter(),
    videoPrimary = false,
    freshLoadWidthDeltaPx = 0,
    freshLoadHeightDeltaPx = 0,
    floatingOverlayInsets,
    surfaceSlot,
    annotationClient,
    copilotClient,
    actuationController,
    controlClient,
    freshnessContext,
    now = () => Date.now(),
    onSyncHash,
    onPickEntity,
  }: Props = $props();

  const DOMAIN_DISPLAY: Readonly<
    Record<
      (typeof UXS_DOMAIN_KINDS)[number],
      { readonly label: string; readonly tooltip: string }
    >
  > = {
    quadcopter: {
      label: "Quadcopter",
      tooltip: "Show or hide Quadcopter air vehicles on the map",
    },
    rover: {
      label: "Rover",
      tooltip: "Show or hide Rover ground vehicles on the map",
    },
    "surface-boat": {
      label: "Surface Boat",
      tooltip: "Show or hide Surface Boat maritime vessels on the map",
    },
  };

  const COP_LAYER_DISPLAY: Readonly<
    Record<
      (typeof COP_LAYERS)[number],
      { readonly label: string; readonly tooltip: string }
    >
  > = {
    vehicles: {
      label: "Vehicles",
      tooltip: "Show or hide ownship UXS vehicle symbols on the map",
    },
    contacts: {
      label: "Contacts",
      tooltip: "Show or hide external AIS and TAK contact tracks on the map",
    },
    trails: {
      label: "Trails",
      tooltip: "Show or hide recent vehicle wake and breadcrumb trails",
    },
    grid: {
      label: "Grid",
      tooltip: "Show or hide concentric range rings and cardinal axes",
    },
    alerts: {
      label: "Alerts",
      tooltip: "Show or hide fault and caution halos around vehicles",
    },
    annotations: {
      label: "Annotations",
      tooltip:
        "Show or hide shared tactical pins, lines, polygons, and measurements",
    },
  };

  const DECLUTTER_DISPLAY: Readonly<
    Record<
      (typeof DECLUTTER_LEVELS)[number],
      { readonly label: string; readonly tooltip: string }
    >
  > = {
    none: {
      label: "All labels",
      tooltip: "Show all vehicle and contact callout labels (0% declutter)",
    },
    minimal: {
      label: "Key labels",
      tooltip:
        "Hide overlapping secondary labels while keeping selected and faulted callouts (50% declutter)",
    },
    tactical: {
      label: "Minimal labels",
      tooltip:
        "Suppress routine callouts so only selected, followed, and faulted vehicles display labels (100% declutter)",
    },
  };

  const instanceId = $props.id();
  const initialAdapterCam = untrack(() => adapter.getCamera());

  let containerEl: HTMLDivElement | undefined = $state();
  let viewportSurfaceEl: HTMLDivElement | undefined = $state();
  let mapContainerEl: HTMLDivElement | undefined = $state();
  let surfaceCanvasEl: HTMLCanvasElement | undefined = $state();
  let opticsCanvasEl: HTMLCanvasElement | undefined = $state();
  let gridLabelsCanvasEl: HTMLCanvasElement | undefined = $state();
  let overlayCanvasEl: HTMLCanvasElement | undefined = $state();
  let toolbarEl: HTMLDivElement | undefined = $state();
  let layersToggleEl: HTMLButtonElement | undefined = $state();
  let opticsToggleEl: HTMLButtonElement | undefined = $state();
  let opticsDrawerEl: HTMLDivElement | undefined = $state();
  let whiteboardToggleEl: HTMLButtonElement | undefined = $state();
  let copilotToggleEl: HTMLButtonElement | undefined = $state();
  let missionToggleEl: HTMLButtonElement | undefined = $state();
  let originAnchored = $state(false);
  let localPosVehicleIdsCsv = $state("");
  let staleVehicleIdsCsv = $state("");
  let webglMapActive = $state(false);
  let canvasMeasured = $state(false);
  let measuredCanvasWidthPx = $state(640);
  let measuredCanvasHeightPx = $state(240);
  let measuredToolbarBottomPx = $state(44);
  let layersDrawerOpen = $state(false);
  let opticsDrawerOpen = $state(false);
  let whiteboardDrawerOpen = $state(false);
  let copilotDrawerOpen = $state(false);
  let missionDrawerOpen = $state(false);
  let missionDrawActive = $state(false);
  let drawMode = $state<DrawToolMode>("select");
  let draftPoints = $state.raw<readonly GeoCoord[]>([]);

  interface MissionCommittedEntry {
    readonly waypoints: readonly MissionWaypoint[];
    readonly commitAfter: string;
  }

  const missionDraftByKey = new SvelteMap<string, readonly GeoCoord[]>();
  const missionCandidateByKey = new SvelteMap<
    string,
    {
      readonly waypoints: readonly MissionWaypoint[];
      readonly meta: MissionCandidateMeta;
    }
  >();
  const missionCommittedByKey = new SvelteMap<string, MissionCommittedEntry>();

  interface MissionCommittedEvaluation {
    readonly keepRoute: boolean;
    readonly attributeProgress: boolean;
    readonly attributeReached: boolean;
  }

  function evaluateCommittedMissionEntry(
    committed: MissionCommittedEntry,
    vehicle: VehicleEntityState | null,
  ): MissionCommittedEvaluation {
    const commitAfterNs = parseMissionTimestampNs(committed.commitAfter);
    if (commitAfterNs === null) {
      return {
        keepRoute: false,
        attributeProgress: false,
        attributeReached: false,
      };
    }
    if (!vehicle || vehicle.poisoned || vehicle.mission?.hasMission !== true) {
      return {
        keepRoute: true,
        attributeProgress: false,
        attributeReached: false,
      };
    }
    const m = vehicle.mission;
    const obsNs = parseMissionTimestampNs(m.missionObservedAt);
    const isFresh = obsNs !== null && obsNs >= commitAfterNs;
    if (!isFresh) {
      return {
        keepRoute: true,
        attributeProgress: false,
        attributeReached: false,
      };
    }
    if (m.state === "unknown") {
      return {
        keepRoute: true,
        attributeProgress: false,
        attributeReached: false,
      };
    }
    if (m.state === "no-mission" || m.total !== committed.waypoints.length) {
      return {
        keepRoute: false,
        attributeProgress: false,
        attributeReached: false,
      };
    }
    const reachedObsNs =
      m.hasMissionReached === true
        ? parseMissionTimestampNs(m.missionReachedObservedAt)
        : null;
    const isReachedFresh =
      reachedObsNs !== null &&
      reachedObsNs >= commitAfterNs &&
      m.reachedSeq >= 0 &&
      m.reachedSeq < committed.waypoints.length;
    return {
      keepRoute: true,
      attributeProgress: true,
      attributeReached: isReachedFresh,
    };
  }

  const selectedMissionEntity = $derived(
    viewportStore.selectedEntityId
      ? skgStore.getEntity(viewportStore.selectedEntityId)
      : null,
  );
  const selectedCommandableMissionVehicle = $derived(
    isCommandableVehicle(selectedMissionEntity) ? selectedMissionEntity : null,
  );
  const activeMissionVkey = $derived(
    selectedCommandableMissionVehicle
      ? resolveVehicleKey(selectedCommandableMissionVehicle)
      : null,
  );
  const activeMissionDraftVertices = $derived(
    activeMissionVkey !== null
      ? (missionDraftByKey.get(activeMissionVkey) ?? [])
      : [],
  );
  const activeMissionCandidate = $derived(
    activeMissionVkey !== null
      ? (missionCandidateByKey.get(activeMissionVkey) ?? null)
      : null,
  );
  const activeMissionEvaluation = $derived.by(() => {
    if (activeMissionVkey === null) {
      return null;
    }
    const entry = missionCommittedByKey.get(activeMissionVkey) ?? null;
    if (entry === null) {
      return null;
    }
    const evalRes = evaluateCommittedMissionEntry(
      entry,
      selectedCommandableMissionVehicle,
    );
    if (!evalRes.keepRoute) {
      return null;
    }
    return {
      entry,
      attributeProgress: evalRes.attributeProgress,
      attributeReached: evalRes.attributeReached,
    };
  });
  const activeMissionCommitted = $derived(
    activeMissionEvaluation?.entry ?? null,
  );
  const activeMissionProgressAttributed = $derived(
    activeMissionEvaluation === null
      ? true
      : activeMissionEvaluation.attributeProgress,
  );
  const activeMissionReachedAttributed = $derived(
    activeMissionEvaluation === null
      ? true
      : activeMissionEvaluation.attributeReached,
  );

  $effect(() => {
    if (videoPrimary && missionDrawActive) {
      missionDrawActive = false;
    }
  });

  $effect(() => {
    const liveKeys = new SvelteSet<string>();
    for (const v of skgStore.vehicles) {
      const vkey = resolveVehicleKey(v);
      liveKeys.add(vkey);
      const committed = missionCommittedByKey.get(vkey);
      if (committed !== undefined && !v.poisoned) {
        if (!evaluateCommittedMissionEntry(committed, v).keepRoute) {
          missionCommittedByKey.delete(vkey);
        }
      }
    }
    for (const key of missionDraftByKey.keys()) {
      if (!liveKeys.has(key)) {
        missionDraftByKey.delete(key);
      }
    }
    for (const key of missionCandidateByKey.keys()) {
      if (!liveKeys.has(key)) {
        missionCandidateByKey.delete(key);
      }
    }
    for (const key of missionCommittedByKey.keys()) {
      if (!liveKeys.has(key)) {
        missionCommittedByKey.delete(key);
      }
    }
  });
  let opticsOverlayActive = $state(false);
  let opticsSourceIsSurfaceCanvas = $state(false);
  let fullSurfaceVideoActive = $state(false);
  let opticsRendererStatus = $state<OpticsRendererStatus>("idle");
  let availableMapLayers = $state.raw<readonly string[]>([]);
  let activeClearance = $state.raw<TerrainClearanceReading | null>(null);
  let wheelSettleTimer: ReturnType<typeof setTimeout> | null = null;
  let autoFitConsumed =
    initialAdapterCam.centerNed[0] !== 0 ||
    initialAdapterCam.centerNed[1] !== 0 ||
    initialAdapterCam.zoomPxPerM !== DEFAULT_ZOOM_PX_PER_M;
  interface PendingFitVerification {
    readonly kind: "initial-autofit" | "show-fleet";
    readonly points: readonly FleetFitPoint[];
    expectedCameraPose: ViewportStore["cameraPose"];
    readonly expectedHashRevision: number;
    readonly expectedPitchDeg: number;
    readonly expectedCockpitLock: boolean;
    readonly expectedChaseLock: boolean;
    lastSignature: string;
  }
  let pendingFitVerification: PendingFitVerification | null = null;
  let appliedHashRevision = 0;
  let lastHydratedAdapter: ViewportAdapter | null = null;
  let pendingGeoCenter: {
    readonly latDeg: number;
    readonly lonDeg: number;
  } | null = null;

  const wakeTrails = new WakeTrailBook();

  interface RenderedHitTarget {
    entityId: string;
    x: number;
    y: number;
    radiusPx: number;
  }

  let hitTargets: RenderedHitTarget[] = [];
  let isDragging = false;
  let dragMoved = false;
  let isCanvasPanning = $state(false);
  let lastPointerX = 0;
  let lastPointerY = 0;

  const missionDrawCursorActive = $derived(
    missionDrawerOpen &&
      !videoPrimary &&
      missionDrawActive &&
      originAnchored &&
      activeMissionVkey !== null,
  );

  function resolveVehiclePose(
    v: VehicleEntityState,
    nowMs = now(),
  ): ResolvedVehiclePose {
    return resolveStoreVehiclePose(v, telemetryStore, {
      skgStatus: skgStore.status,
      nowMs,
    });
  }

  let lastSessionKey: string | null = null;

  function reconcileSharedOriginAndStatuses(
    vehicles: readonly VehicleEntityState[],
    nowMs = now(),
  ): Map<string, ResolvedVehiclePose> {
    const sessionKey = `${skgStore.url}|${telemetryStore.url}`;
    if (lastSessionKey !== null && lastSessionKey !== sessionKey) {
      wakeTrails.clear();
    }
    lastSessionKey = sessionKey;
    // eslint-disable-next-line svelte/prefer-svelte-reactivity
    const poses = new Map<string, ResolvedVehiclePose>();
    const staleIds: string[] = [];
    const localPosIds: string[] = [];
    for (const v of vehicles) {
      const pose = resolveVehiclePose(v, nowMs);
      poses.set(v.id, pose);
      if (pose.stale) {
        staleIds.push(v.id);
      }
      if (pose.hasLocalPos) {
        localPosIds.push(v.id);
      }
    }
    const anchored = anchorSharedFrameOrigin(adapter, poses.values(), {
      sessionKey,
    });
    if (originAnchored !== anchored) {
      originAnchored = anchored;
    }
    const nextLocalPosCsv = localPosIds.join(",");
    if (localPosVehicleIdsCsv !== nextLocalPosCsv) {
      localPosVehicleIdsCsv = nextLocalPosCsv;
    }
    const nextStaleCsv = staleIds.join(",");
    if (staleVehicleIdsCsv !== nextStaleCsv) {
      staleVehicleIdsCsv = nextStaleCsv;
    }
    return poses;
  }

  const hasWithheldContacts = $derived(
    !videoPrimary &&
      !originAnchored &&
      skgStore.externalContacts.some((contact) => contact.location !== null),
  );

  const showGeographicMap = $derived(
    webglMapActive && originAnchored && !videoPrimary,
  );
  const gridAboveOptics = $derived(
    showGeographicMap &&
      !opticsSourceIsSurfaceCanvas &&
      !fullSurfaceVideoActive &&
      !videoPrimary,
  );

  function collectEligibleFleetFitPoints(
    vehicles: readonly VehicleEntityState[],
    poses: ReadonlyMap<string, ResolvedVehiclePose>,
    nowMs = now(),
  ): FleetFitPoint[] {
    const pts: FleetFitPoint[] = [];
    if (viewportStore.isLayerVisible("vehicles")) {
      for (const v of vehicles) {
        if (!viewportStore.isDomainVisible(v.domain)) {
          continue;
        }
        const snap = poses.get(v.id) ?? resolveVehiclePose(v, nowMs);
        if (snap.hasLocalPos) {
          const clampToGround = shouldClampDomainToGround(v.domain);
          const terrainM =
            !clampToGround && adapter instanceof MapLibreAdapter
              ? adapter.queryTerrainElevationM({
                  ned: snap.ned,
                  clampToGround,
                })
              : null;
          pts.push({
            ned: snap.ned,
            clampToGround,
            ...(terrainM !== null ? { terrainElevationM: terrainM } : {}),
          });
        }
      }
    }
    const originLla = adapter.getCamera().originLla;
    if (viewportStore.isLayerVisible("contacts") && originLla !== null) {
      for (const contact of skgStore.externalContacts) {
        const dr = deadReckonExternalContact(contact, nowMs);
        if (dr.location) {
          const lla = [
            dr.location.latitude,
            dr.location.longitude,
            dr.location.altitude,
          ] as const;
          const clampToGround = dr.location.altitude === null;
          const terrainM =
            !clampToGround && adapter instanceof MapLibreAdapter
              ? adapter.queryTerrainElevationM({
                  lla,
                  clampToGround,
                })
              : null;
          pts.push({
            lla,
            clampToGround,
            ...(terrainM !== null ? { terrainElevationM: terrainM } : {}),
          });
        }
      }
    }
    return pts;
  }

  const hasFrameableFleetPoints = $derived.by(() => {
    void localPosVehicleIdsCsv;
    void originAnchored;
    void viewportStore.visibleLayers;
    void viewportStore.domainFilter;
    const vehicles = skgStore.vehicles;
    const contacts = skgStore.externalContacts;
    if (viewportStore.isLayerVisible("vehicles")) {
      for (const v of vehicles) {
        if (
          viewportStore.isDomainVisible(v.domain) &&
          resolveVehiclePose(v).hasLocalPos
        ) {
          return true;
        }
      }
    }
    if (viewportStore.isLayerVisible("contacts") && originAnchored) {
      for (const c of contacts) {
        if (c.location !== null) {
          return true;
        }
      }
    }
    return false;
  });

  function measureFleetFitInsets(): {
    topPx: number;
    rightPx: number;
    bottomPx: number;
    leftPx: number;
  } {
    const toolbarBottomPx =
      toolbarEl && toolbarEl.offsetHeight > 0
        ? toolbarEl.offsetTop + toolbarEl.offsetHeight
        : 44;
    return {
      topPx: Math.max(76, toolbarBottomPx + 28),
      rightPx: 48,
      bottomPx: 48,
      leftPx: 48,
    };
  }

  function withFleetFitOptions<T>(
    points: readonly FleetFitPoint[],
    targetBearingRad: number,
    targetPitchDeg: number,
    fn: (options: ComputeFleetFitOptions, prevCam: ViewportCameraState) => T,
  ): T {
    const { widthPx, heightPx } = adapter.getViewportSize();
    const fitWidthPx = Math.max(
      64,
      Math.min(widthPx, widthPx + freshLoadWidthDeltaPx),
    );
    const fitHeightPx = Math.max(
      64,
      Math.min(heightPx, heightPx + freshLoadHeightDeltaPx),
    );
    const prevCam = adapter.getCamera();
    const enrichedPoints =
      adapter instanceof MapLibreAdapter
        ? points.map((pt) => {
            if (pt.clampToGround) {
              return pt;
            }
            const elev = adapter.queryTerrainElevationM(toFitWorldPoint(pt));
            if (elev !== null) {
              return { ...pt, terrainElevationM: elev };
            }
            if (pt.terrainElevationM !== undefined) {
              return {
                ...(pt.ned ? { ned: pt.ned } : {}),
                ...(pt.lla ? { lla: pt.lla } : {}),
                clampToGround: pt.clampToGround,
              };
            }
            return pt;
          })
        : points;
    try {
      return fn(
        {
          points: enrichedPoints,
          widthPx: fitWidthPx,
          heightPx: fitHeightPx,
          bearingRad: targetBearingRad,
          pitchDeg: targetPitchDeg,
          originLla: prevCam.originLla,
          insets: measureFleetFitInsets(),
          adapterEvaluator: {
            adapterWidthPx: widthPx,
            adapterHeightPx: heightPx,
            project: (candidate, worldPoint) => {
              adapter.setCamera({
                centerNed: candidate.centerNed,
                zoomPxPerM: candidate.zoomPxPerM,
                bearingRad: targetBearingRad,
                pitchDeg: targetPitchDeg,
              });
              return adapter.project(worldPoint);
            },
          },
        },
        prevCam,
      );
    } finally {
      adapter.setCamera({
        centerNed: prevCam.centerNed,
        zoomPxPerM: prevCam.zoomPxPerM,
        bearingRad: prevCam.bearingRad,
        pitchDeg: prevCam.pitchDeg,
      });
    }
  }

  function computeBoundedFleetFit(
    points: readonly FleetFitPoint[],
    targetBearingRad: number,
    targetPitchDeg: number,
  ) {
    return withFleetFitOptions(
      points,
      targetBearingRad,
      targetPitchDeg,
      (options) => computeFleetFitCamera(options),
    );
  }

  const hasFloatingCorridor = $derived(
    floatingOverlayInsets !== undefined &&
      measuredCanvasWidthPx -
        12 -
        floatingOverlayInsets.leftPx -
        floatingOverlayInsets.rightPx >=
        240,
  );

  function cloneFitPoints(
    points: readonly FleetFitPoint[],
  ): readonly FleetFitPoint[] {
    return points.map((pt) => ({
      ...(pt.ned ? { ned: [pt.ned[0], pt.ned[1], pt.ned[2]] as const } : {}),
      ...(pt.lla ? { lla: [pt.lla[0], pt.lla[1], pt.lla[2]] as const } : {}),
      clampToGround: pt.clampToGround,
      ...(pt.terrainElevationM !== undefined
        ? { terrainElevationM: pt.terrainElevationM }
        : {}),
    }));
  }

  function toFitWorldPoint(pt: FleetFitPoint): WorldPoint {
    return {
      ...(pt.ned ? { ned: [pt.ned[0], pt.ned[1], pt.ned[2]] } : {}),
      ...(pt.lla ? { lla: [pt.lla[0], pt.lla[1], pt.lla[2]] } : {}),
      clampToGround: pt.clampToGround,
    };
  }

  function computeFitEnvironmentSignature(
    points: readonly FleetFitPoint[],
  ): string {
    const cam = adapter.getCamera();
    const isMapLibre = adapter instanceof MapLibreAdapter;
    const webgl = isMapLibre && adapter.isWebGLMounted() ? "1" : "0";
    const origin =
      cam.originLla !== null
        ? `${cam.originLla[0].toFixed(6)},${cam.originLla[1].toFixed(6)},${cam.originLla[2].toFixed(2)}`
        : "none";
    const dem = isMapLibre && adapter.hasTerrainDemLoaded() ? "1" : "0";
    const terrainSamples = isMapLibre
      ? points
          .map((pt) => {
            const elev = adapter.queryTerrainElevationM(toFitWorldPoint(pt));
            return elev !== null ? elev.toFixed(2) : "null";
          })
          .join(",")
      : "";
    return `w=${webgl}|o=${origin}|d=${dem}|t=${terrainSamples}`;
  }

  function armPendingFitVerification(
    kind: "initial-autofit" | "show-fleet",
    points: readonly FleetFitPoint[],
  ): void {
    const snap = cloneFitPoints(points);
    pendingFitVerification = {
      kind,
      points: snap,
      expectedCameraPose: viewportStore.cameraPose,
      expectedHashRevision: viewportStore.hashRevision,
      expectedPitchDeg: viewportStore.pitchDeg,
      expectedCockpitLock: viewportStore.cockpitLock,
      expectedChaseLock: viewportStore.chaseLock,
      lastSignature: computeFitEnvironmentSignature(snap),
    };
  }

  function revalidatePendingFit(): void {
    const pending = pendingFitVerification;
    if (!pending || !canvasMeasured || videoPrimary) {
      return;
    }
    if (
      viewportStore.tetheredEntityId !== null ||
      viewportStore.hashRevision !== pending.expectedHashRevision ||
      viewportStore.cameraPose !== pending.expectedCameraPose ||
      viewportStore.pitchDeg !== pending.expectedPitchDeg ||
      viewportStore.cockpitLock !== pending.expectedCockpitLock ||
      viewportStore.chaseLock !== pending.expectedChaseLock ||
      (pending.kind === "initial-autofit" && viewportStore.hasExplicitCamera)
    ) {
      pendingFitVerification = null;
      return;
    }

    const nextSig = computeFitEnvironmentSignature(pending.points);
    if (nextSig === pending.lastSignature) {
      return;
    }
    pending.lastSignature = nextSig;

    const targetBearingRad =
      pending.kind === "show-fleet"
        ? ((viewportStore.cameraPose?.bearingDeg ?? 0) * Math.PI) / 180
        : adapter.getCamera().bearingRad;
    const targetPitchDeg = resolveEffectivePitchDeg();
    const stillFits = withFleetFitOptions(
      pending.points,
      targetBearingRad,
      targetPitchDeg,
      (options, prevCam) =>
        doesFleetCameraFit(options, {
          centerNed: prevCam.centerNed,
          zoomPxPerM: prevCam.zoomPxPerM,
        }),
    );
    if (stillFits) {
      return;
    }

    const refit = computeBoundedFleetFit(
      pending.points,
      targetBearingRad,
      targetPitchDeg,
    );
    if (!refit) {
      return;
    }
    adapter.setCamera({
      centerNed: refit.centerNed,
      zoomPxPerM: refit.zoomPxPerM,
      bearingRad: targetBearingRad,
      pitchDeg: targetPitchDeg,
    });
    if (pending.kind === "show-fleet") {
      syncSettledCameraPose();
      pending.expectedCameraPose = viewportStore.cameraPose;
    }
    pending.lastSignature = computeFitEnvironmentSignature(pending.points);
  }

  function maybeRunInitialAutoFit(
    vehicles: readonly VehicleEntityState[],
    poses: ReadonlyMap<string, ResolvedVehiclePose>,
    nowMs = now(),
  ): void {
    if (!canvasMeasured || videoPrimary) {
      return;
    }
    if (
      viewportStore.hasExplicitCamera ||
      viewportStore.tetheredEntityId !== null ||
      viewportStore.cameraPose !== null
    ) {
      autoFitConsumed = true;
      if (pendingFitVerification?.kind === "initial-autofit") {
        pendingFitVerification = null;
      }
      return;
    }
    if (autoFitConsumed) {
      revalidatePendingFit();
      return;
    }
    const points = collectEligibleFleetFitPoints(vehicles, poses, nowMs);
    if (points.length === 0) {
      return;
    }
    const cam = adapter.getCamera();
    const fit = computeBoundedFleetFit(
      points,
      cam.bearingRad,
      resolveEffectivePitchDeg(),
    );
    if (!fit) {
      return;
    }
    autoFitConsumed = true;
    adapter.setCamera({
      centerNed: fit.centerNed,
      zoomPxPerM: fit.zoomPxPerM,
    });
    armPendingFitVerification("initial-autofit", points);
  }

  function handleShowFleet(): void {
    if (videoPrimary) {
      return;
    }
    const nowMs = now();
    const vehicles = skgStore.vehicles;
    const poses = reconcileSharedOriginAndStatuses(vehicles, nowMs);
    const points = collectEligibleFleetFitPoints(vehicles, poses, nowMs);
    if (points.length === 0) {
      return;
    }
    autoFitConsumed = true;
    pendingFitVerification = null;
    pendingGeoCenter = null;
    if (wheelSettleTimer !== null) {
      clearTimeout(wheelSettleTimer);
      wheelSettleTimer = null;
    }
    if (viewportStore.tetheredEntityId !== null) {
      viewportStore.tetherEntity(null);
    }
    const storedFreeBearingDeg = viewportStore.cameraPose?.bearingDeg ?? 0;
    const targetBearingRad = (storedFreeBearingDeg * Math.PI) / 180;
    const targetPitchDeg = resolveEffectivePitchDeg();
    const fit = computeBoundedFleetFit(
      points,
      targetBearingRad,
      targetPitchDeg,
    );
    if (!fit) {
      return;
    }
    adapter.setCamera({
      centerNed: fit.centerNed,
      zoomPxPerM: fit.zoomPxPerM,
      bearingRad: targetBearingRad,
      pitchDeg: targetPitchDeg,
    });
    syncSettledCameraPose();
    armPendingFitVerification("show-fleet", points);
  }

  function roundWrappedBearingDeg(deg: number): number {
    if (!Number.isFinite(deg)) {
      return 0;
    }
    let wrapped = ((((deg + 180) % 360) + 360) % 360) - 180;
    if (wrapped <= -180) {
      wrapped += 360;
    }
    const rounded = Math.round(wrapped * 100) / 100;
    if (rounded <= -180) {
      return 180;
    }
    return Object.is(rounded, -0) ? 0 : rounded;
  }

  function resolveEffectivePitchDeg(): number {
    if (viewportStore.cockpitLock) {
      return COCKPIT_CAMERA_PITCH_DEG;
    }
    return viewportStore.pitchDeg;
  }

  function syncSettledCameraPose(): void {
    const cam = adapter.getCamera();
    if (viewportStore.tetheredEntityId !== null) {
      // Persist user-controlled follow zoom on settle without freezing dynamic vehicle coordinates.
      viewportStore.setCameraPose({
        northM: 0,
        eastM: 0,
        zoomPxPerM: cam.zoomPxPerM,
        bearingDeg: 0,
      });
      onSyncHash?.(viewportStore.toUrlHash());
      return;
    }
    const bearingDeg = viewportStore.cameraPose?.bearingDeg ?? 0;
    if (cam.originLla !== null) {
      const centerLla = localNedToLla(
        [cam.centerNed[0], cam.centerNed[1], 0],
        cam.originLla,
      );
      if (centerLla) {
        viewportStore.setCameraPose({
          latDeg: centerLla[0],
          lonDeg: centerLla[1],
          zoomPxPerM: cam.zoomPxPerM,
          bearingDeg,
        });
        onSyncHash?.(viewportStore.toUrlHash());
        return;
      }
    }
    if (pendingGeoCenter !== null) {
      viewportStore.setCameraPose({
        latDeg: pendingGeoCenter.latDeg,
        lonDeg: pendingGeoCenter.lonDeg,
        zoomPxPerM: cam.zoomPxPerM,
        bearingDeg,
      });
      onSyncHash?.(viewportStore.toUrlHash());
      return;
    }
    viewportStore.setCameraPose({
      northM: cam.centerNed[0],
      eastM: cam.centerNed[1],
      zoomPxPerM: cam.zoomPxPerM,
      bearingDeg,
    });
    onSyncHash?.(viewportStore.toUrlHash());
  }

  function updateTrackedClearance(
    vehicles: readonly VehicleEntityState[],
    poses: ReadonlyMap<string, ResolvedVehiclePose>,
  ): void {
    const focusId =
      viewportStore.tetheredEntityId ?? viewportStore.selectedEntityId;
    if (!focusId) {
      if (activeClearance !== null) {
        activeClearance = null;
      }
      return;
    }
    const vehicle = vehicles.find((item) => item.id === focusId);
    if (!vehicle) {
      if (activeClearance !== null) {
        activeClearance = null;
      }
      return;
    }
    const snap = poses.get(vehicle.id) ?? resolveVehiclePose(vehicle);
    const terrainM =
      adapter instanceof MapLibreAdapter
        ? adapter.queryTerrainElevationM({
            ned: snap.hasLocalPos ? snap.ned : undefined,
            lla: snap.lla ?? undefined,
          })
        : null;
    const next = computeTerrainClearance({
      altMslM: snap.lla ? snap.lla[2] : null,
      relAltM: snap.hasLocalPos ? -snap.ned[2] : null,
      terrainElevationM: terrainM,
    });
    if (
      activeClearance?.kind !== next.kind ||
      activeClearance.label !== next.label
    ) {
      activeClearance = next;
    }
  }

  function hydrateParsedHashOnce(): void {
    const rev = viewportStore.hashRevision;
    if (rev === appliedHashRevision && adapter === lastHydratedAdapter) {
      return;
    }
    appliedHashRevision = rev;
    lastHydratedAdapter = adapter;
    const targetPose = viewportStore.cameraPose;
    if (rev === 0 && targetPose === null) {
      return;
    }
    if (wheelSettleTimer !== null) {
      clearTimeout(wheelSettleTimer);
      wheelSettleTimer = null;
    }

    const zoomPxPerM =
      targetPose !== null ? targetPose.zoomPxPerM : DEFAULT_ZOOM_PX_PER_M;

    if (viewportStore.tetheredEntityId !== null) {
      pendingGeoCenter = null;
      adapter.setCamera({ zoomPxPerM });
      return;
    }

    const cam = adapter.getCamera();
    if (
      targetPose !== null &&
      targetPose.latDeg !== null &&
      targetPose.lonDeg !== null
    ) {
      if (cam.originLla !== null) {
        const ned = llaToLocalNed(
          [targetPose.latDeg, targetPose.lonDeg, cam.originLla[2]],
          cam.originLla,
        );
        pendingGeoCenter = null;
        adapter.setCamera({
          ...(ned ? { centerNed: [ned[0], ned[1]] } : {}),
          zoomPxPerM,
        });
      } else {
        pendingGeoCenter = {
          latDeg: targetPose.latDeg,
          lonDeg: targetPose.lonDeg,
        };
        adapter.setCamera({ zoomPxPerM });
      }
      return;
    }

    pendingGeoCenter = null;
    adapter.setCamera({
      centerNed:
        targetPose !== null ? [targetPose.northM, targetPose.eastM] : [0, 0],
      zoomPxPerM,
    });
  }

  function applyTetherAndChase(
    vehicles: readonly VehicleEntityState[],
    poses: ReadonlyMap<string, ResolvedVehiclePose>,
  ): void {
    hydrateParsedHashOnce();

    const effectivePitchDeg = resolveEffectivePitchDeg();
    const tetherId = viewportStore.tetheredEntityId;
    const headingLocked = viewportStore.chaseLock || viewportStore.cockpitLock;

    if (!tetherId) {
      const cam = adapter.getCamera();
      let resolvedCenterNed: [number, number] | undefined;
      if (pendingGeoCenter !== null && cam.originLla !== null) {
        const target = pendingGeoCenter;
        pendingGeoCenter = null;
        const ned = llaToLocalNed(
          [target.latDeg, target.lonDeg, cam.originLla[2]],
          cam.originLla,
        );
        if (ned) {
          resolvedCenterNed = [ned[0], ned[1]];
        }
      }
      const storedFreeBearingDeg = viewportStore.cameraPose?.bearingDeg ?? 0;
      const currentBearingDeg = (cam.bearingRad * 180) / Math.PI;
      const bearingChanged =
        roundWrappedBearingDeg(currentBearingDeg) !==
        roundWrappedBearingDeg(storedFreeBearingDeg);
      const pitchChanged = (cam.pitchDeg ?? 0) !== effectivePitchDeg;
      if (resolvedCenterNed !== undefined || bearingChanged || pitchChanged) {
        adapter.setCamera({
          ...(resolvedCenterNed ? { centerNed: resolvedCenterNed } : {}),
          ...(bearingChanged
            ? { bearingRad: (storedFreeBearingDeg * Math.PI) / 180 }
            : {}),
          pitchDeg: effectivePitchDeg,
        });
      }
      updateTrackedClearance(vehicles, poses);
      return;
    }

    pendingGeoCenter = null;
    const vehicle = vehicles.find((item) => item.id === tetherId);
    if (vehicle) {
      const snap = poses.get(vehicle.id) ?? resolveVehiclePose(vehicle);
      if (snap.hasLocalPos) {
        adapter.setCamera({
          centerNed: [snap.ned[0], snap.ned[1]],
          bearingRad: headingLocked && snap.hasHeading ? snap.headingRad : 0,
          pitchDeg: effectivePitchDeg,
        });
      } else {
        adapter.setCamera({
          bearingRad: headingLocked && snap.hasHeading ? snap.headingRad : 0,
          pitchDeg: effectivePitchDeg,
        });
      }
      updateTrackedClearance(vehicles, poses);
      return;
    }

    const contact = skgStore.externalContacts.find(
      (item) => item.id === tetherId,
    );
    if (contact?.location) {
      const worldPt: WorldPoint = {
        lla: [
          contact.location.latitude,
          contact.location.longitude,
          contact.location.altitude,
        ],
        clampToGround: contact.location.altitude === null,
      };
      adapter.flyTo(worldPt);
      adapter.setCamera({
        ...(!headingLocked ? { bearingRad: 0 } : {}),
        pitchDeg: effectivePitchDeg,
      });
      updateTrackedClearance(vehicles, poses);
      return;
    }

    const cam = adapter.getCamera();
    if (
      (!headingLocked && cam.bearingRad !== 0) ||
      (cam.pitchDeg ?? 0) !== effectivePitchDeg
    ) {
      adapter.setCamera({
        ...(!headingLocked ? { bearingRad: 0 } : {}),
        pitchDeg: effectivePitchDeg,
      });
    }
    updateTrackedClearance(vehicles, poses);
  }

  $effect(() => {
    const vehicles = skgStore.vehicles;
    void canvasMeasured;
    void webglMapActive;
    void videoPrimary;
    void telemetryStore.status;
    void skgStore.status;
    void skgStore.externalContacts.length;
    void viewportStore.hashRevision;
    void viewportStore.cameraPose;
    void viewportStore.hasExplicitCamera;
    void viewportStore.selectedEntityId;
    void viewportStore.tetheredEntityId;
    void viewportStore.chaseLock;
    void viewportStore.pitchDeg;
    void viewportStore.cockpitLock;
    void viewportStore.visibleLayers;
    void viewportStore.domainFilter;
    const poses = reconcileSharedOriginAndStatuses(vehicles);
    applyTetherAndChase(vehicles, poses);
    maybeRunInitialAutoFit(vehicles, poses);
    revalidatePendingFit();
  });

  let hadMapOnlyToolbarFocus = false;
  let wasVideoPrimary = false;

  $effect.pre(() => {
    void videoPrimary;
    if (typeof document === "undefined" || !toolbarEl) {
      hadMapOnlyToolbarFocus = false;
      return;
    }
    const active = document.activeElement;
    const inToolbar = Boolean(active && toolbarEl.contains(active));
    const inOptics = Boolean(
      active &&
      (active === opticsToggleEl ||
        (opticsDrawerEl && opticsDrawerEl.contains(active))),
    );
    hadMapOnlyToolbarFocus = inToolbar && !inOptics;
  });

  $effect(() => {
    if (videoPrimary && !wasVideoPrimary) {
      wasVideoPrimary = true;
      isDragging = false;
      dragMoved = false;
      isCanvasPanning = false;
      hitTargets = [];
      wakeTrails.clear();
      layersDrawerOpen = false;
      whiteboardDrawerOpen = false;
      copilotDrawerOpen = false;
      const { widthPx, heightPx } = adapter.getViewportSize();
      const dpr =
        typeof window !== "undefined"
          ? Math.max(1, window.devicePixelRatio || 1)
          : 1;
      if (surfaceCanvasEl) {
        resetAndClearCanvas(surfaceCanvasEl, widthPx, heightPx, dpr);
      }
      if (overlayCanvasEl) {
        resetAndClearCanvas(overlayCanvasEl, widthPx, heightPx, dpr);
      }
      if (
        hadMapOnlyToolbarFocus ||
        (typeof document !== "undefined" &&
          document.activeElement === document.body &&
          hadMapOnlyToolbarFocus)
      ) {
        (opticsToggleEl ?? overlayCanvasEl)?.focus({ preventScroll: true });
      }
    } else if (!videoPrimary && wasVideoPrimary) {
      wasVideoPrimary = false;
    }
  });

  $effect(() => {
    const activeLayers = viewportStore.activeMapLayers;
    if (adapter instanceof MapLibreAdapter) {
      adapter.setActiveLayers(
        activeLayers !== null ? new Set(activeLayers) : null,
      );
      availableMapLayers = adapter.getAvailableLayerIds();
      untrack(() => {
        const vehicles = skgStore.vehicles;
        const poses = reconcileSharedOriginAndStatuses(vehicles);
        updateTrackedClearance(vehicles, poses);
      });
    }
  });

  function computeGridGeometry(widthPx: number, heightPx: number) {
    const cam = adapter.getCamera();
    const rawStepM = 90 / cam.zoomPxPerM;
    const mag = Math.pow(10, Math.floor(Math.log10(Math.max(1, rawStepM))));
    const norm = rawStepM / mag;
    const ringStepM = norm < 2 ? mag : norm < 5 ? 2 * mag : 5 * mag;
    const cx = widthPx * 0.5;
    const cy = heightPx * 0.5;
    const maxRadiusPx = Math.hypot(cx, cy);
    const toolbarBottomPx =
      toolbarEl && toolbarEl.offsetHeight > 0
        ? toolbarEl.offsetTop + toolbarEl.offsetHeight
        : 46;
    const northCourse = adapter.screenCourseRad(0);
    const eastCourse = adapter.screenCourseRad(Math.PI * 0.5);
    const axisLen = Math.min(widthPx, heightPx) * 0.46;
    return {
      cam,
      ringStepM,
      cx,
      cy,
      maxRadiusPx,
      toolbarBottomPx,
      northCourse,
      eastCourse,
      axisLen,
    };
  }

  function drawGridLabels(
    ctx: CanvasRenderingContext2D,
    widthPx: number,
    heightPx: number,
  ): void {
    const palette = resolveCanvasThemePalette(viewportStore.uiTheme);
    const {
      cam,
      ringStepM,
      cx,
      cy,
      maxRadiusPx,
      toolbarBottomPx,
      northCourse,
      axisLen,
    } = computeGridGeometry(widthPx, heightPx);

    ctx.save();
    ctx.font = "12px ui-monospace, SFMono-Regular, Menlo, monospace";
    ctx.textAlign = "left";
    ctx.textBaseline = "alphabetic";
    for (
      let ringM = ringStepM;
      ringM * cam.zoomPxPerM < maxRadiusPx;
      ringM += ringStepM
    ) {
      const rPx = ringM * cam.zoomPxPerM;
      const labelPos = resolveRangeRingLabelPosition(
        cx,
        cy,
        rPx,
        widthPx,
        heightPx,
        toolbarBottomPx,
      );
      if (labelPos) {
        const ringLabel = `${ringM}m`;
        const textW = Math.max(
          ringLabel.length * 7.2,
          ctx.measureText?.(ringLabel)?.width ?? ringLabel.length * 7.2,
        );
        ctx.fillStyle = palette.gridRangeLabelBg;
        ctx.fillRect(labelPos.x - 2, labelPos.y - 11, textW + 4, 14);
        ctx.fillStyle = palette.gridRangeLabelText;
        ctx.fillText(ringLabel, labelPos.x, labelPos.y);
      }
    }

    const nx = cx + Math.sin(northCourse) * (axisLen - 10);
    const rawNy = cy - Math.cos(northCourse) * (axisLen - 10);
    const ny = Math.max(toolbarBottomPx + 14, rawNy);
    ctx.fillStyle = palette.gridRangeLabelBg;
    ctx.fillRect(nx - 9, ny - 9, 18, 18);
    ctx.fillStyle = palette.gridNorthText;
    ctx.font = "bold 12px ui-monospace, SFMono-Regular, Menlo, monospace";
    ctx.textAlign = "center";
    ctx.textBaseline = "middle";
    ctx.fillText("N", nx, ny);
    ctx.restore();
  }

  function drawSurfaceGrid(
    ctx: CanvasRenderingContext2D,
    widthPx: number,
    heightPx: number,
    includeLabels = gridAboveOptics,
  ): void {
    const palette = resolveCanvasThemePalette(viewportStore.uiTheme);
    ctx.clearRect(0, 0, widthPx, heightPx);
    if (!showGeographicMap) {
      ctx.fillStyle = palette.gridSurfaceFill;
      ctx.fillRect(0, 0, widthPx, heightPx);
    }

    if (!viewportStore.isLayerVisible("grid")) {
      return;
    }

    const {
      cam,
      ringStepM,
      cx,
      cy,
      maxRadiusPx,
      northCourse,
      eastCourse,
      axisLen,
    } = computeGridGeometry(widthPx, heightPx);

    ctx.save();
    ctx.strokeStyle =
      showGeographicMap && opticsOverlayActive
        ? "rgba(148, 163, 184, 0.52)"
        : showGeographicMap
          ? "rgba(28, 36, 50, 0.72)"
          : palette.gridRingStroke;
    ctx.lineWidth = 1;

    for (
      let ringM = ringStepM;
      ringM * cam.zoomPxPerM < maxRadiusPx;
      ringM += ringStepM
    ) {
      const rPx = ringM * cam.zoomPxPerM;
      ctx.beginPath();
      ctx.arc(cx, cy, rPx, 0, Math.PI * 2);
      ctx.stroke();
    }

    // Cardinal North/East crosshair rotated by camera bearing.
    ctx.strokeStyle =
      showGeographicMap && opticsOverlayActive
        ? "rgba(96, 165, 250, 0.55)"
        : webglMapActive
          ? "rgba(33, 56, 86, 0.72)"
          : palette.gridAxisStroke;
    ctx.beginPath();
    ctx.moveTo(
      cx - Math.sin(northCourse) * axisLen,
      cy + Math.cos(northCourse) * axisLen,
    );
    ctx.lineTo(
      cx + Math.sin(northCourse) * axisLen,
      cy - Math.cos(northCourse) * axisLen,
    );
    ctx.moveTo(
      cx - Math.sin(eastCourse) * axisLen,
      cy + Math.cos(eastCourse) * axisLen,
    );
    ctx.lineTo(
      cx + Math.sin(eastCourse) * axisLen,
      cy - Math.cos(eastCourse) * axisLen,
    );
    ctx.stroke();
    ctx.restore();

    if (includeLabels) {
      drawGridLabels(ctx, widthPx, heightPx);
    }
  }

  function drawDomainGlyph(
    ctx: CanvasRenderingContext2D,
    kind: ReturnType<typeof resolveDomainGlyphKind>,
    screenHeadingRad: number,
    hasHeading: boolean,
    strokeHex: string,
    fillHex: string,
  ): void {
    ctx.save();
    if (hasHeading) {
      ctx.rotate(screenHeadingRad);
    }
    ctx.strokeStyle = strokeHex;
    ctx.fillStyle = fillHex;
    ctx.lineWidth = 2;

    if (kind === "quadcopter") {
      const arm = 9;
      ctx.beginPath();
      ctx.moveTo(-arm, -arm);
      ctx.lineTo(arm, arm);
      ctx.moveTo(arm, -arm);
      ctx.lineTo(-arm, arm);
      ctx.stroke();
      for (const [rx, ry] of [
        [-arm, -arm],
        [arm, -arm],
        [-arm, arm],
        [arm, arm],
      ] as const) {
        ctx.beginPath();
        ctx.arc(rx, ry, 4, 0, Math.PI * 2);
        ctx.fill();
        ctx.stroke();
      }
      if (hasHeading) {
        // Forward nose chevron.
        ctx.beginPath();
        ctx.moveTo(0, -15);
        ctx.lineTo(4, -8);
        ctx.lineTo(-4, -8);
        ctx.closePath();
        ctx.fill();
        ctx.stroke();
      }
    } else if (kind === "rover") {
      ctx.beginPath();
      ctx.rect(-8, -11, 16, 22);
      ctx.fill();
      ctx.stroke();
      // Left & right treads (+ forward turret line only when heading is measured).
      ctx.beginPath();
      ctx.moveTo(-11, -10);
      ctx.lineTo(-11, 10);
      ctx.moveTo(11, -10);
      ctx.lineTo(11, 10);
      if (hasHeading) {
        ctx.moveTo(0, 0);
        ctx.lineTo(0, -16);
      }
      ctx.stroke();
    } else if (kind === "surface-boat") {
      if (hasHeading) {
        // Pointed displacement hull (bow at -y).
        ctx.beginPath();
        ctx.moveTo(0, -15);
        ctx.lineTo(8, -2);
        ctx.lineTo(7, 12);
        ctx.lineTo(-7, 12);
        ctx.lineTo(-8, -2);
        ctx.closePath();
        ctx.fill();
        ctx.stroke();
      } else {
        ctx.beginPath();
        ctx.arc(0, 0, 10, 0, Math.PI * 2);
        ctx.fill();
        ctx.stroke();
      }
    }
    ctx.restore();
  }

  function drawReticle(
    ctx: CanvasRenderingContext2D,
    x: number,
    y: number,
    boxHalfPx: number,
    showBox: boolean,
    isSelected: boolean,
    isTethered: boolean,
    boxStrokeHex: string,
    selectedStrokeHex = "#f8fafc",
    tetherStrokeHex = "#38bdf8",
  ): void {
    ctx.save();
    if (showBox) {
      ctx.strokeStyle = isSelected ? selectedStrokeHex : boxStrokeHex;
      ctx.lineWidth = isSelected ? 1.6 : 1.1;
      const r = isSelected ? Math.max(20, boxHalfPx) : boxHalfPx;
      const tick = Math.max(4, Math.min(7, Math.round(r * 0.32)));
      ctx.beginPath();
      // Screen-space corner brackets ("inverted CV" bounding box reticle)
      ctx.moveTo(x - r, y - r + tick);
      ctx.lineTo(x - r, y - r);
      ctx.lineTo(x - r + tick, y - r);
      ctx.moveTo(x + r - tick, y - r);
      ctx.lineTo(x + r, y - r);
      ctx.lineTo(x + r, y - r + tick);
      ctx.moveTo(x - r, y + r - tick);
      ctx.lineTo(x - r, y + r);
      ctx.lineTo(x - r + tick, y + r);
      ctx.moveTo(x + r - tick, y + r);
      ctx.lineTo(x + r, y + r);
      ctx.lineTo(x + r, y + r - tick);
      ctx.stroke();
    }
    if (isTethered) {
      ctx.strokeStyle = tetherStrokeHex;
      ctx.lineWidth = 1.4;
      ctx.setLineDash([4, 3]);
      ctx.beginPath();
      ctx.arc(x, y, Math.max(25, boxHalfPx + 5), 0, Math.PI * 2);
      ctx.stroke();
    }
    ctx.restore();
  }

  function drawCompactSymbol(
    ctx: CanvasRenderingContext2D,
    isOwnship: boolean,
    strokeHex: string,
    fillHex: string,
  ): void {
    ctx.save();
    ctx.strokeStyle = strokeHex;
    ctx.fillStyle = fillHex;
    ctx.lineWidth = 1.6;
    ctx.beginPath();
    if (isOwnship) {
      ctx.arc(0, 0, 5.5, 0, Math.PI * 2);
    } else {
      ctx.moveTo(0, -6);
      ctx.lineTo(6, 0);
      ctx.lineTo(0, 6);
      ctx.lineTo(-6, 0);
      ctx.closePath();
    }
    ctx.fill();
    ctx.stroke();
    ctx.restore();
  }

  function drawSafetyHudOverlay(
    ctx: CanvasRenderingContext2D,
    widthPx: number,
    heightPx: number,
    poses: ReadonlyMap<string, ResolvedVehiclePose>,
    nowMs = now(),
  ): void {
    ctx.clearRect(0, 0, widthPx, heightPx);
    const nextHits: RenderedHitTarget[] = [];
    // eslint-disable-next-line svelte/prefer-svelte-reactivity
    const activeIds = new Set<string>();

    const vehicles = skgStore.vehicles;

    const declutterDensity = viewportStore.declutterDensity;
    const showTrails = viewportStore.isLayerVisible("trails");
    const showContacts = viewportStore.isLayerVisible("contacts");
    const showVehicles = viewportStore.isLayerVisible("vehicles");
    const showAlerts = viewportStore.isLayerVisible("alerts");
    const cam = adapter.getCamera();

    // Reference NED and identity for screen-space range/bearing callouts (positioned tethered/selected ownship else camera center).
    const canvasCollisionIndex = buildStoreVehicleCollisionIndex(
      skgStore,
      telemetryStore,
    );
    const refEntityId =
      viewportStore.tetheredEntityId ?? viewportStore.selectedEntityId;
    const refPose = refEntityId ? poses.get(refEntityId) : undefined;
    const activeRefVehicle =
      refEntityId && refPose?.hasLocalPos
        ? (vehicles.find((v) => v.id === refEntityId) ?? null)
        : null;
    const refNed: [number, number] =
      activeRefVehicle && refPose
        ? [refPose.ned[0], refPose.ned[1]]
        : [cam.centerNed[0], cam.centerNed[1]];
    const activeRefEndpoint = activeRefVehicle
      ? resolveVehicleEndpoint(activeRefVehicle)
      : null;
    const activeRefLabel = activeRefVehicle
      ? activeRefEndpoint &&
        doesVehicleCollide(activeRefVehicle, canvasCollisionIndex)
        ? `#${activeRefVehicle.sysid} (${activeRefEndpoint})`
        : `#${activeRefVehicle.sysid}`
      : null;

    function drawViewshedRings(
      ctx2d: CanvasRenderingContext2D,
      rings: unknown,
      fillStyle: string,
      strokeStyle: string,
      closeRing: boolean,
    ): void {
      if (!Array.isArray(rings)) {
        return;
      }
      for (const ring of rings) {
        if (!Array.isArray(ring) || ring.length < 2) {
          continue;
        }
        ctx2d.beginPath();
        let started = false;
        let visibleCount = 0;
        for (const pt of ring) {
          if (
            !Array.isArray(pt) ||
            typeof pt[0] !== "number" ||
            typeof pt[1] !== "number"
          ) {
            continue;
          }
          const alt = typeof pt[2] === "number" ? pt[2] : null;
          const p = adapter.project({
            lla: [pt[1], pt[0], alt],
            clampToGround: alt === null,
          });
          if (p.visible) {
            visibleCount += 1;
          }
          if (!started) {
            ctx2d.moveTo(p.x, p.y);
            started = true;
          } else {
            ctx2d.lineTo(p.x, p.y);
          }
        }
        if (started && visibleCount > 0) {
          if (closeRing) {
            ctx2d.closePath();
            ctx2d.fillStyle = fillStyle;
            ctx2d.fill();
          }
          ctx2d.strokeStyle = strokeStyle;
          ctx2d.lineWidth = 1.25;
          ctx2d.stroke();
        }
      }
    }

    function drawContactViewshed(
      ctx2d: CanvasRenderingContext2D,
      viewshed: CopViewshedGeometry,
      stale: boolean,
    ): void {
      // Strictly non-safety cyan/slate palette (red/amber/green reserved for UXS vehicles).
      const fillStyle = stale
        ? "rgba(148, 163, 184, 0.08)"
        : "rgba(34, 211, 238, 0.14)";
      const strokeStyle = stale
        ? "rgba(148, 163, 184, 0.35)"
        : "rgba(34, 211, 238, 0.65)";
      switch (viewshed.type) {
        case "Polygon":
          drawViewshedRings(
            ctx2d,
            viewshed.coordinates,
            fillStyle,
            strokeStyle,
            true,
          );
          break;
        case "MultiPolygon":
          if (Array.isArray(viewshed.coordinates)) {
            for (const poly of viewshed.coordinates) {
              drawViewshedRings(ctx2d, poly, fillStyle, strokeStyle, true);
            }
          }
          break;
        case "LineString":
          drawViewshedRings(
            ctx2d,
            [viewshed.coordinates],
            fillStyle,
            strokeStyle,
            false,
          );
          break;
        case "MultiLineString":
          drawViewshedRings(
            ctx2d,
            viewshed.coordinates,
            fillStyle,
            strokeStyle,
            false,
          );
          break;
        default:
          break;
      }
    }

    const themePalette = resolveCanvasThemePalette(viewportStore.uiTheme);
    function measureHudBackingWidth(
      ctx2d: CanvasRenderingContext2D,
      text: string,
      hasAccent: boolean,
    ): number {
      const measuredW = ctx2d.measureText?.(text)?.width ?? text.length * 7.2;
      return Math.max(text.length * 7.0, measuredW) + (hasAccent ? 8 : 6);
    }
    function drawHudTextBacking(
      ctx2d: CanvasRenderingContext2D,
      text: string,
      x: number,
      baselineY: number,
      accentHex?: string,
    ): void {
      const boxW = measureHudBackingWidth(ctx2d, text, Boolean(accentHex));
      ctx2d.fillStyle = themePalette.hudCalloutBg;
      ctx2d.fillRect(x - 3, baselineY - 11, boxW, 14);
      if (accentHex) {
        ctx2d.fillStyle = accentHex;
        ctx2d.fillRect(x - 3, baselineY - 11, 2, 14);
      }
    }
    interface ContactDrawRecord {
      readonly contact: (typeof skgStore.externalContacts)[number];
      readonly dr: ReturnType<typeof deadReckonExternalContact>;
      readonly anchorPoint: WorldPoint;
      readonly proj: ReturnType<ViewportAdapter["project"]>;
      readonly palette: ReturnType<typeof resolveContactPalette>;
      readonly isStale: boolean;
      readonly label: string;
    }

    interface VehicleDrawRecord {
      readonly vehicle: VehicleEntityState;
      readonly snap: ResolvedVehiclePose;
      readonly clampVehicle: boolean;
      readonly vehicleAnchor: WorldPoint;
      readonly proj: ReturnType<ViewportAdapter["project"]>;
      readonly tone: ReturnType<typeof resolveVehicleSafetyTone>;
      readonly callsign: string;
      readonly crab: ReturnType<typeof computeCrabAngleVectors>;
      readonly telemetryLine: string;
    }

    const contactRecords: ContactDrawRecord[] = [];
    const vehicleRecords: VehicleDrawRecord[] = [];
    const overlayCandidates: OverlayCandidate[] = [];

    if (showContacts) {
      const frameNowMs = now();
      for (const contact of skgStore.externalContacts) {
        activeIds.add(contact.id);
        const dr = deadReckonExternalContact(contact, frameNowMs);
        const loc = dr.location;
        if (!loc) {
          continue;
        }
        const isStale = dr.freshness.stale;
        if (contact.viewshed) {
          ctx.save();
          drawContactViewshed(ctx, contact.viewshed, isStale);
          ctx.restore();
        }
        const anchorPoint: WorldPoint = {
          lla: [loc.latitude, loc.longitude, loc.altitude],
          clampToGround: loc.altitude === null,
        };
        const proj = adapter.project(anchorPoint);
        if (!proj.visible) {
          continue;
        }
        const palette = resolveContactPalette(dr.freshness.status);
        const baseLabel = contact.title ?? contact.contactType ?? "CONTACT";
        const label = isStale ? `${baseLabel} [STALE]` : baseLabel;
        const contactNed =
          cam.originLla !== null
            ? llaToLocalNed(
                [loc.latitude, loc.longitude, loc.altitude],
                cam.originLla,
              )
            : null;
        const rb = contactNed
          ? computeRangeAndBearing(refNed, [contactNed[0], contactNed[1]])
          : { rangeM: proj.rangeM, bearingDeg: 0 };
        const contactRangeBearingOverride =
          activeRefLabel !== null && contactNed !== null
            ? `from ${activeRefLabel} · ${formatRangeBearingCallout(rb.rangeM, rb.bearingDeg)}`
            : undefined;

        contactRecords.push({
          contact,
          dr,
          anchorPoint,
          proj,
          palette,
          isStale,
          label,
        });
        overlayCandidates.push({
          entityId: contact.id,
          isOwnship: false,
          safetyTone: palette.tone,
          isSelected: viewportStore.selectedEntityId === contact.id,
          isTethered: viewportStore.tetheredEntityId === contact.id,
          isStale,
          x: proj.x,
          y: proj.y,
          visible: proj.visible,
          rangeM: rb.rangeM,
          bearingDeg: rb.bearingDeg,
          physicalRadiusM: contact.uncertaintyMeters ?? 6,
          primaryLabel: label,
          ...(contactRangeBearingOverride !== undefined
            ? { rangeBearingLabel: contactRangeBearingOverride }
            : {}),
        });
      }
    }

    if (showVehicles) {
      const hasLiveSkgSession =
        skgStore.status !== "disconnected" ||
        skgStore.lastSyncedRevision !== null;
      const safetyEvents =
        telemetryStore.safetyEventsSnapshot?.() ?? telemetryStore.events;
      for (const vehicle of vehicles) {
        if (!viewportStore.isDomainVisible(vehicle.domain)) {
          continue;
        }
        const snap = poses.get(vehicle.id) ?? resolveVehiclePose(vehicle);
        if (!snap.hasLocalPos) {
          continue;
        }
        activeIds.add(vehicle.id);
        wakeTrails.record(vehicle.id, snap.ned);

        const clampVehicle = shouldClampDomainToGround(vehicle.domain);
        const vehicleAnchor: WorldPoint = {
          ned: snap.ned,
          clampToGround: clampVehicle,
        };
        const proj = adapter.project(vehicleAnchor);
        if (!proj.visible) {
          continue;
        }
        const effectiveVehicle = overlayLatestTelemetryTransition(
          vehicle,
          safetyEvents,
          canvasCollisionIndex,
        );
        const vehicleFreshness = evaluateVehicleFreshness(effectiveVehicle, {
          telemetryLink: telemetryStore.getLinkState(
            telemetryLookupKey(effectiveVehicle),
          ),
          telemetryStatus: telemetryStore.status,
          skgStatus: hasLiveSkgSession ? skgStore.status : undefined,
          skgSynced: hasLiveSkgSession ? skgStore.synced : undefined,
          nowMs,
        });
        const tone = resolveVehicleSafetyTone(effectiveVehicle, {
          isStale: snap.stale || !vehicleFreshness.fresh,
        });
        const callsign = snap.stale
          ? `#${vehicle.sysid} ${vehicle.domain} · STALE`
          : `#${vehicle.sysid} ${vehicle.domain}`;
        const crab = computeCrabAngleVectors(
          snap.headingRad,
          snap.vel[0],
          snap.vel[1],
        );
        const telemetryLine = `${crab.groundspeedMps.toFixed(1)}m/s · ${(-snap.ned[2]).toFixed(1)}m`;
        const rb = computeRangeAndBearing(refNed, [snap.ned[0], snap.ned[1]]);
        const isReferenceVehicle = activeRefVehicle?.id === vehicle.id;
        const vehicleRangeBearingOverride = isReferenceVehicle
          ? ""
          : activeRefLabel !== null
            ? `from ${activeRefLabel} · ${formatRangeBearingCallout(rb.rangeM, rb.bearingDeg)}`
            : undefined;

        vehicleRecords.push({
          vehicle,
          snap,
          clampVehicle,
          vehicleAnchor,
          proj,
          tone,
          callsign,
          crab,
          telemetryLine,
        });
        overlayCandidates.push({
          entityId: vehicle.id,
          isOwnship: true,
          safetyTone: tone.tone,
          isSelected: viewportStore.selectedEntityId === vehicle.id,
          isTethered: viewportStore.tetheredEntityId === vehicle.id,
          isStale: snap.stale,
          x: proj.x,
          y: proj.y,
          visible: proj.visible,
          rangeM: rb.rangeM,
          bearingDeg: rb.bearingDeg,
          physicalRadiusM: 4,
          primaryLabel: callsign,
          secondaryLabel: telemetryLine,
          ...(vehicleRangeBearingOverride !== undefined
            ? { rangeBearingLabel: vehicleRangeBearingOverride }
            : {}),
        });
      }
    }

    function projectGeoLonLat(
      lon: number,
      lat: number,
    ): { x: number; y: number; visible: boolean } | null {
      const origin = cam.originLla ?? [0, 0, 0];
      const ned = llaToLocalNed([lat, lon, origin[2]], origin);
      if (!ned) {
        return null;
      }
      const p = adapter.project({ ned, clampToGround: true });
      return { x: p.x, y: p.y, visible: p.visible };
    }

    function drawAnnotationsOverlay(ctx2d: CanvasRenderingContext2D): void {
      if (viewportStore.isLayerVisible("annotations")) {
        for (const ann of skgStore.annotations) {
          if (!ann.geometry) {
            continue;
          }
          const palette = ANNOTATION_PALETTE[ann.annotationKind];
          ctx2d.save();
          ctx2d.strokeStyle = palette.strokeHex;
          ctx2d.fillStyle = palette.fillRgba;
          ctx2d.lineWidth = 2;

          let labelAnchor: { x: number; y: number } | null = null;
          if (ann.geometry.type === "Point") {
            const p = projectGeoLonLat(
              ann.geometry.coordinates[0],
              ann.geometry.coordinates[1],
            );
            if (p && p.visible) {
              ctx2d.beginPath();
              ctx2d.moveTo(p.x, p.y - 8);
              ctx2d.lineTo(p.x + 7, p.y);
              ctx2d.lineTo(p.x, p.y + 8);
              ctx2d.lineTo(p.x - 7, p.y);
              ctx2d.closePath();
              ctx2d.fill();
              ctx2d.stroke();
              labelAnchor = { x: p.x + 10, y: p.y - 6 };
            }
          } else if (ann.geometry.type === "LineString") {
            const pts = ann.geometry.coordinates
              .map((c) => projectGeoLonLat(c[0], c[1]))
              .filter(
                (p): p is { x: number; y: number; visible: boolean } =>
                  p !== null && p.visible,
              );
            if (pts.length >= 2) {
              ctx2d.setLineDash(
                ann.annotationKind === "measure" ? [5, 3] : [8, 4],
              );
              ctx2d.beginPath();
              ctx2d.moveTo(pts[0]!.x, pts[0]!.y);
              for (let i = 1; i < pts.length; i += 1) {
                ctx2d.lineTo(pts[i]!.x, pts[i]!.y);
              }
              ctx2d.stroke();
              ctx2d.setLineDash([]);
              if (ann.annotationKind === "measure") {
                const a = pts[0]!;
                const b = pts[pts.length - 1]!;
                const angle = Math.atan2(b.y - a.y, b.x - a.x);
                ctx2d.beginPath();
                ctx2d.moveTo(b.x, b.y);
                ctx2d.lineTo(
                  b.x - 10 * Math.cos(angle - 0.4),
                  b.y - 10 * Math.sin(angle - 0.4),
                );
                ctx2d.moveTo(b.x, b.y);
                ctx2d.lineTo(
                  b.x - 10 * Math.cos(angle + 0.4),
                  b.y - 10 * Math.sin(angle + 0.4),
                );
                ctx2d.stroke();
                labelAnchor = {
                  x: (a.x + b.x) * 0.5 + 8,
                  y: (a.y + b.y) * 0.5 - 8,
                };
              } else {
                labelAnchor = { x: pts[0]!.x + 8, y: pts[0]!.y - 8 };
              }
            }
          } else if (ann.geometry.type === "Polygon") {
            const ring = ann.geometry.coordinates[0] ?? [];
            const pts = ring
              .map((c) => projectGeoLonLat(c[0], c[1]))
              .filter(
                (p): p is { x: number; y: number; visible: boolean } =>
                  p !== null && p.visible,
              );
            if (pts.length >= 3) {
              ctx2d.setLineDash([6, 4]);
              ctx2d.beginPath();
              ctx2d.moveTo(pts[0]!.x, pts[0]!.y);
              for (let i = 1; i < pts.length; i += 1) {
                ctx2d.lineTo(pts[i]!.x, pts[i]!.y);
              }
              ctx2d.closePath();
              ctx2d.fill();
              ctx2d.stroke();
              ctx2d.setLineDash([]);
              const cx = pts.reduce((s, p) => s + p.x, 0) / pts.length;
              const cy = pts.reduce((s, p) => s + p.y, 0) / pts.length;
              labelAnchor = { x: cx, y: cy };
            }
          }

          if (labelAnchor) {
            const parts: string[] = [ann.title ?? ann.annotationKind];
            if (ann.rangeMeters !== null) {
              parts.push(formatRangeMeters(ann.rangeMeters));
            }
            if (ann.bearingDeg !== null) {
              parts.push(formatBearingDeg(ann.bearingDeg));
            }
            const labelText = parts.join(" · ");
            ctx2d.font = "600 12px ui-monospace, SFMono-Regular, monospace";
            drawHudTextBacking(
              ctx2d,
              labelText,
              labelAnchor.x,
              labelAnchor.y,
              palette.strokeHex,
            );
            ctx2d.fillStyle = themePalette.hudCalloutPrimaryText;
            ctx2d.fillText(labelText, labelAnchor.x + 2, labelAnchor.y);
          }
          ctx2d.restore();
        }
      }

      if (draftPoints.length > 0 && drawMode !== "select") {
        const palette = ANNOTATION_PALETTE[drawMode];
        const pts = draftPoints
          .map((pt) => projectGeoLonLat(pt.lon, pt.lat))
          .filter(
            (p): p is { x: number; y: number; visible: boolean } =>
              p !== null && p.visible,
          );
        if (pts.length > 0) {
          ctx2d.save();
          ctx2d.strokeStyle = palette.strokeHex;
          ctx2d.fillStyle = palette.fillRgba;
          ctx2d.lineWidth = 2;
          ctx2d.setLineDash([4, 3]);
          if (pts.length >= 2) {
            ctx2d.beginPath();
            ctx2d.moveTo(pts[0]!.x, pts[0]!.y);
            for (let i = 1; i < pts.length; i += 1) {
              ctx2d.lineTo(pts[i]!.x, pts[i]!.y);
            }
            if (drawMode === "polygon" && pts.length >= 3) {
              ctx2d.closePath();
              ctx2d.fill();
            }
            ctx2d.stroke();
          }
          ctx2d.setLineDash([]);
          for (const p of pts) {
            ctx2d.beginPath();
            ctx2d.arc(p.x, p.y, 4, 0, Math.PI * 2);
            ctx2d.fillStyle = palette.strokeHex;
            ctx2d.fill();
          }
          ctx2d.restore();
        }
      }
    }

    drawAnnotationsOverlay(ctx);

    const overlayPlan = planScreenSpaceOverlays(overlayCandidates, {
      declutterDensity,
      zoomPxPerM: cam.zoomPxPerM,
    });

    function drawMissionOverlay(ctx2d: CanvasRenderingContext2D): void {
      if (actuationController === undefined || activeMissionVkey === null) {
        return;
      }
      // Strictly non-safety sky/indigo/violet tokens from Dark/Daylight CanvasThemePalette (#ef4444/#f59e0b/#22c55e banned).
      const DRAFT_STROKE_HEX = themePalette.missionDraftStroke;
      const DRAFT_FILL_RGBA = themePalette.missionDraftFill;
      const CANDIDATE_STROKE_HEX = themePalette.missionCandidateStroke;
      const COMMITTED_REMAINING_HEX =
        themePalette.missionCommittedRemainingStroke;
      const COMMITTED_REACHED_HEX = themePalette.missionCommittedReachedStroke;
      const COMMITTED_ACTIVE_RING_HEX =
        themePalette.missionCommittedActiveRingStroke;

      const isFiniteProj = (
        p: { x: number; y: number; visible: boolean } | null,
      ): p is { x: number; y: number; visible: boolean } =>
        p !== null && Number.isFinite(p.x) && Number.isFinite(p.y);

      const calloutObstacles: ScreenRect[] = [];
      const symbolObstacles: ScreenRect[] = [];
      ctx2d.save();
      ctx2d.font = "12px ui-monospace, SFMono-Regular, Menlo, monospace";
      for (const rec of contactRecords) {
        const plan = overlayPlan.byEntityId.get(rec.contact.id);
        if (!plan || !plan.showCallout) {
          continue;
        }
        const labelX = rec.proj.x + plan.boxHalfPx + 5;
        calloutObstacles.push({
          x: labelX - 3,
          y: rec.proj.y - 13,
          width: measureHudBackingWidth(ctx2d, rec.label, false),
          height: 14,
        });
        const isSelected = viewportStore.selectedEntityId === rec.contact.id;
        if (
          (plan.showSecondaryLine || isSelected) &&
          plan.rangeBearingLabel !== ""
        ) {
          calloutObstacles.push({
            x: labelX - 3,
            y: rec.proj.y + 1,
            width: measureHudBackingWidth(ctx2d, plan.rangeBearingLabel, false),
            height: 14,
          });
        }
      }
      for (const rec of vehicleRecords) {
        const plan = overlayPlan.byEntityId.get(rec.vehicle.id);
        if (!plan) {
          continue;
        }
        const isSelected = viewportStore.selectedEntityId === rec.vehicle.id;
        const r = isSelected ? Math.max(20, plan.boxHalfPx) : plan.boxHalfPx;
        symbolObstacles.push({
          x: rec.proj.x - r,
          y: rec.proj.y - r,
          width: r * 2,
          height: r * 2,
        });
        if (!plan.showCallout) {
          continue;
        }
        const labelX = rec.proj.x + plan.boxHalfPx + 5;
        calloutObstacles.push({
          x: labelX - 3,
          y: rec.proj.y - 15,
          width: measureHudBackingWidth(ctx2d, rec.callsign, false),
          height: 14,
        });
        if (plan.showSecondaryLine) {
          calloutObstacles.push({
            x: labelX - 3,
            y: rec.proj.y - 1,
            width: measureHudBackingWidth(ctx2d, rec.telemetryLine, false),
            height: 14,
          });
          if (plan.rangeBearingLabel !== "") {
            calloutObstacles.push({
              x: labelX - 3,
              y: rec.proj.y + 13,
              width: measureHudBackingWidth(
                ctx2d,
                plan.rangeBearingLabel,
                false,
              ),
              height: 14,
            });
          }
        } else if (plan.rangeBearingLabel !== "") {
          calloutObstacles.push({
            x: labelX - 3,
            y: rec.proj.y - 1,
            width: measureHudBackingWidth(ctx2d, plan.rangeBearingLabel, false),
            height: 14,
          });
        }
      }
      ctx2d.restore();

      let selectedVehicleProj: {
        x: number;
        y: number;
        visible: boolean;
      } | null = null;
      if (selectedCommandableMissionVehicle !== null) {
        const snap =
          poses.get(selectedCommandableMissionVehicle.id) ??
          resolveVehiclePose(selectedCommandableMissionVehicle, nowMs);
        if (snap.hasLocalPos) {
          const vp = adapter.project({
            ned: snap.ned,
            clampToGround: shouldClampDomainToGround(
              selectedCommandableMissionVehicle.domain,
            ),
          });
          if (isFiniteProj(vp)) {
            selectedVehicleProj = vp;
          }
        }
      }

      const toolbarBottomPx =
        toolbarEl && toolbarEl.offsetHeight > 0
          ? toolbarEl.offsetTop + toolbarEl.offsetHeight
          : measuredToolbarBottomPx;

      function drawSegmentDirectionChevron(
        a: { x: number; y: number },
        b: { x: number; y: number },
        strokeHex: string,
        lineWidth = 2,
      ): void {
        const dx = b.x - a.x;
        const dy = b.y - a.y;
        if (Math.hypot(dx, dy) < 18) {
          return;
        }
        const mx = (a.x + b.x) * 0.5;
        const my = (a.y + b.y) * 0.5;
        const angle = Math.atan2(dy, dx);
        const tipX = mx + Math.cos(angle) * 3.5;
        const tipY = my + Math.sin(angle) * 3.5;
        const wingLen = 6.5;
        const spread = 0.5;
        ctx2d.save();
        ctx2d.setLineDash([]);
        ctx2d.strokeStyle = strokeHex;
        ctx2d.lineWidth = lineWidth;
        ctx2d.beginPath();
        ctx2d.moveTo(
          tipX - wingLen * Math.cos(angle - spread),
          tipY - wingLen * Math.sin(angle - spread),
        );
        ctx2d.lineTo(tipX, tipY);
        ctx2d.lineTo(
          tipX - wingLen * Math.cos(angle + spread),
          tipY - wingLen * Math.sin(angle + spread),
        );
        ctx2d.stroke();
        ctx2d.restore();
      }

      function drawVehicleLeadInLine(
        firstWp: { x: number; y: number; visible: boolean } | null,
        strokeHex: string,
      ): void {
        if (selectedVehicleProj === null || !isFiniteProj(firstWp)) {
          return;
        }
        if (
          Math.hypot(
            firstWp.x - selectedVehicleProj.x,
            firstWp.y - selectedVehicleProj.y,
          ) <= 4
        ) {
          return;
        }
        ctx2d.save();
        ctx2d.strokeStyle = strokeHex;
        ctx2d.lineWidth = 1.75;
        ctx2d.setLineDash([4, 4]);
        ctx2d.beginPath();
        ctx2d.moveTo(selectedVehicleProj.x, selectedVehicleProj.y);
        ctx2d.lineTo(firstWp.x, firstWp.y);
        ctx2d.stroke();
        ctx2d.restore();
        drawSegmentDirectionChevron(
          selectedVehicleProj,
          firstWp,
          strokeHex,
          1.75,
        );
      }

      function drawTerminalWaypointSymbol(
        p: { x: number; y: number },
        kind: "start" | "end" | "both",
        strokeHex: string,
      ): void {
        ctx2d.save();
        ctx2d.setLineDash([]);
        ctx2d.fillStyle = themePalette.hudCalloutBg;
        ctx2d.strokeStyle = strokeHex;
        ctx2d.lineWidth = 2;
        if (kind === "end" || kind === "both") {
          const half = kind === "both" ? 5.2 : 4.5;
          ctx2d.beginPath();
          ctx2d.moveTo(p.x - half, p.y - half);
          ctx2d.lineTo(p.x + half, p.y - half);
          ctx2d.lineTo(p.x + half, p.y + half);
          ctx2d.lineTo(p.x - half, p.y + half);
          ctx2d.closePath();
          ctx2d.fill();
          ctx2d.stroke();
        }
        if (kind === "start" || kind === "both") {
          const rad = kind === "both" ? 3.8 : 5.5;
          ctx2d.beginPath();
          ctx2d.moveTo(p.x, p.y - rad);
          ctx2d.lineTo(p.x + rad, p.y);
          ctx2d.lineTo(p.x, p.y + rad);
          ctx2d.lineTo(p.x - rad, p.y);
          ctx2d.closePath();
          ctx2d.fill();
          ctx2d.stroke();
        }
        ctx2d.restore();
      }

      function drawPlacedMissionBadge(
        anchor: { x: number; y: number },
        text: string,
        accentHex: string,
      ): void {
        ctx2d.save();
        ctx2d.font = "600 12px ui-monospace, SFMono-Regular, monospace";
        const boxW = measureHudBackingWidth(ctx2d, text, true);
        const placed = placeMissionRouteLabel({
          anchorX: anchor.x,
          anchorY: anchor.y,
          boxWidthPx: boxW,
          boxHeightPx: 14,
          calloutObstacles,
          symbolObstacles,
          viewportWidthPx: widthPx,
          viewportHeightPx: heightPx,
          minTopPx: toolbarBottomPx + 4,
        });
        calloutObstacles.push(placed.rect);
        drawHudTextBacking(ctx2d, text, placed.x, placed.baselineY, accentHex);
        ctx2d.fillStyle = themePalette.hudCalloutPrimaryText;
        ctx2d.fillText(text, placed.x + 2, placed.baselineY);
        ctx2d.restore();
      }

      if (missionDrawerOpen && activeMissionDraftVertices.length > 0) {
        const draftPts = activeMissionDraftVertices.map((pt) =>
          projectGeoLonLat(pt.lon, pt.lat),
        );
        const finiteDraftPts = draftPts.filter(isFiniteProj);
        if (
          finiteDraftPts.length === activeMissionDraftVertices.length &&
          finiteDraftPts.length > 0
        ) {
          ctx2d.save();
          ctx2d.strokeStyle = DRAFT_STROKE_HEX;
          ctx2d.fillStyle = DRAFT_FILL_RGBA;
          ctx2d.lineWidth = 2;
          ctx2d.setLineDash([5, 4]);
          if (finiteDraftPts.length >= 2) {
            ctx2d.beginPath();
            ctx2d.moveTo(finiteDraftPts[0]!.x, finiteDraftPts[0]!.y);
            for (let i = 1; i < finiteDraftPts.length; i += 1) {
              ctx2d.lineTo(finiteDraftPts[i]!.x, finiteDraftPts[i]!.y);
            }
            if (finiteDraftPts.length >= 3) {
              ctx2d.closePath();
              ctx2d.fill();
            }
            ctx2d.stroke();
          }
          ctx2d.setLineDash([]);
          for (const p of finiteDraftPts) {
            if (!p.visible) continue;
            ctx2d.beginPath();
            ctx2d.arc(p.x, p.y, 4, 0, Math.PI * 2);
            ctx2d.fillStyle = DRAFT_STROKE_HEX;
            ctx2d.fill();
          }
          ctx2d.restore();
        }
      }

      if (
        missionDrawerOpen &&
        activeMissionCandidate !== null &&
        activeMissionCandidate.waypoints.length > 0
      ) {
        const candPts = activeMissionCandidate.waypoints.map((wp) =>
          projectGeoLonLat(wp.lon_e7 / 1e7, wp.lat_e7 / 1e7),
        );
        if (candPts.some(isFiniteProj)) {
          drawVehicleLeadInLine(candPts[0] ?? null, CANDIDATE_STROKE_HEX);
          ctx2d.save();
          ctx2d.strokeStyle = CANDIDATE_STROKE_HEX;
          ctx2d.lineWidth = 2;
          ctx2d.setLineDash([6, 4]);
          if (candPts.length >= 2) {
            ctx2d.beginPath();
            let penDown = false;
            for (const p of candPts) {
              if (!isFiniteProj(p)) {
                penDown = false;
                continue;
              }
              if (!penDown) {
                ctx2d.moveTo(p.x, p.y);
                penDown = true;
              } else {
                ctx2d.lineTo(p.x, p.y);
              }
            }
            ctx2d.stroke();
          }
          ctx2d.setLineDash([]);
          for (let i = 0; i + 1 < candPts.length; i += 1) {
            const a = candPts[i] ?? null;
            const b = candPts[i + 1] ?? null;
            if (isFiniteProj(a) && isFiniteProj(b)) {
              drawSegmentDirectionChevron(a, b, CANDIDATE_STROKE_HEX, 1.8);
            }
          }
          const candLastIdx = candPts.length - 1;
          for (let idx = 0; idx < candPts.length; idx += 1) {
            const p = candPts[idx] ?? null;
            if (!isFiniteProj(p) || !p.visible) continue;
            if (idx === 0 && candLastIdx === 0) {
              drawTerminalWaypointSymbol(p, "both", CANDIDATE_STROKE_HEX);
            } else if (idx === 0) {
              drawTerminalWaypointSymbol(p, "start", CANDIDATE_STROKE_HEX);
            } else if (idx === candLastIdx) {
              drawTerminalWaypointSymbol(p, "end", CANDIDATE_STROKE_HEX);
            }
            ctx2d.beginPath();
            ctx2d.arc(
              p.x,
              p.y,
              idx === 0 || idx === candLastIdx ? 2.5 : 3,
              0,
              Math.PI * 2,
            );
            ctx2d.fillStyle = CANDIDATE_STROKE_HEX;
            ctx2d.fill();
          }
          const candFirst = candPts[0] ?? null;
          const candLast = candPts[candLastIdx] ?? null;
          if (candPts.length === 1) {
            if (isFiniteProj(candFirst) && candFirst.visible) {
              drawPlacedMissionBadge(
                candFirst,
                "START/END",
                CANDIDATE_STROKE_HEX,
              );
            }
          } else {
            if (isFiniteProj(candFirst) && candFirst.visible) {
              drawPlacedMissionBadge(candFirst, "START", CANDIDATE_STROKE_HEX);
            }
            if (isFiniteProj(candLast) && candLast.visible) {
              drawPlacedMissionBadge(candLast, "END", CANDIDATE_STROKE_HEX);
            }
          }
          ctx2d.restore();
        }
      }

      if (
        viewportStore.isLayerVisible("vehicles") &&
        activeMissionCommitted !== null &&
        activeMissionCommitted.waypoints.length > 0 &&
        selectedCommandableMissionVehicle !== null
      ) {
        const committedWps = activeMissionCommitted.waypoints;
        const projected = committedWps.map((wp) =>
          projectGeoLonLat(wp.lon_e7 / 1e7, wp.lat_e7 / 1e7),
        );
        const m = selectedCommandableMissionVehicle.mission;
        const progressAttributed = activeMissionProgressAttributed;
        const reachedAttributed = activeMissionReachedAttributed;
        const isComplete =
          progressAttributed &&
          m?.hasMission === true &&
          m.state === "complete";
        const activeSeq =
          progressAttributed &&
          m?.hasMission === true &&
          (m.state === "active" ||
            m.state === "paused" ||
            m.state === "not-started")
            ? m.seq
            : -1;
        // Reached progression derives strictly from measured #46 MISSION_ITEM_REACHED
        // (`uxs.mission.reachedseq`) independently fresh (>= commit_after) for the
        // confirmed plan, never inferred from activeSeq - 1, complete, or a pre-upload #46.
        const highestReached =
          reachedAttributed &&
          m?.hasMission === true &&
          m.state !== "no-mission" &&
          m.hasMissionReached === true &&
          m.reachedSeq >= 0
            ? m.reachedSeq
            : -1;

        if (highestReached < 0 && !isComplete) {
          drawVehicleLeadInLine(projected[0] ?? null, COMMITTED_REMAINING_HEX);
        }

        ctx2d.save();
        for (let i = 0; i + 1 < projected.length; i += 1) {
          const a = projected[i] ?? null;
          const b = projected[i + 1] ?? null;
          if (!isFiniteProj(a) || !isFiniteProj(b)) {
            continue;
          }
          const segReached = i + 1 <= highestReached;
          const segStroke = segReached
            ? COMMITTED_REACHED_HEX
            : COMMITTED_REMAINING_HEX;
          ctx2d.beginPath();
          ctx2d.moveTo(a.x, a.y);
          ctx2d.lineTo(b.x, b.y);
          ctx2d.strokeStyle = segStroke;
          ctx2d.lineWidth = segReached ? 2 : 2.5;
          ctx2d.stroke();
          drawSegmentDirectionChevron(a, b, segStroke, segReached ? 1.8 : 2);
        }

        const lastIdx = projected.length - 1;
        const badgesToPlace: Array<{
          readonly anchor: { x: number; y: number };
          readonly text: string;
          readonly accentHex: string;
          readonly priority: number;
        }> = [];

        for (let idx = 0; idx < projected.length; idx += 1) {
          const p = projected[idx] ?? null;
          if (!isFiniteProj(p) || !p.visible) {
            continue;
          }
          const isTarget = !isComplete && idx === activeSeq;
          const isReached = idx <= highestReached;
          const wpStroke = isReached
            ? COMMITTED_REACHED_HEX
            : COMMITTED_REMAINING_HEX;
          const isStart = idx === 0;
          const isEnd = idx === lastIdx;
          if (isTarget) {
            ctx2d.beginPath();
            ctx2d.arc(p.x, p.y, 8, 0, Math.PI * 2);
            ctx2d.strokeStyle = COMMITTED_ACTIVE_RING_HEX;
            ctx2d.lineWidth = 2;
            ctx2d.stroke();
          }
          if (isStart && isEnd) {
            drawTerminalWaypointSymbol(p, "both", wpStroke);
          } else if (isStart) {
            drawTerminalWaypointSymbol(p, "start", wpStroke);
          } else if (isEnd) {
            drawTerminalWaypointSymbol(p, "end", wpStroke);
          }
          ctx2d.beginPath();
          ctx2d.arc(
            p.x,
            p.y,
            isStart || isEnd ? 2.6 : isTarget ? 4.5 : 3.8,
            0,
            Math.PI * 2,
          );
          ctx2d.fillStyle = wpStroke;
          ctx2d.fill();

          if (isStart && isEnd) {
            badgesToPlace.push({
              anchor: p,
              text: isTarget ? "WP 1 · START/END" : "START/END",
              accentHex: wpStroke,
              priority: 0,
            });
          } else if (isStart) {
            badgesToPlace.push({
              anchor: p,
              text: isTarget ? "WP 1 · START" : "START",
              accentHex: wpStroke,
              priority: isTarget ? 0 : 1,
            });
          } else if (isEnd) {
            badgesToPlace.push({
              anchor: p,
              text: isTarget ? `WP ${idx + 1} · END` : "END",
              accentHex: wpStroke,
              priority: isTarget ? 0 : 2,
            });
          } else if (isTarget) {
            badgesToPlace.push({
              anchor: p,
              text: `WP ${idx + 1}`,
              accentHex: wpStroke,
              priority: 0,
            });
          }
        }

        badgesToPlace.sort((a, b) => a.priority - b.priority);
        for (const badge of badgesToPlace) {
          drawPlacedMissionBadge(badge.anchor, badge.text, badge.accentHex);
        }
        ctx2d.restore();
      }
    }

    drawMissionOverlay(ctx);

    // 1. Render external COP contacts (non-safety palette, scale-aware LOD, reticles & range/bearing callouts).
    for (const rec of contactRecords) {
      const { contact, anchorPoint, proj, palette, isStale, label } = rec;
      const plan = overlayPlan.byEntityId.get(contact.id);
      if (!plan) {
        continue;
      }

      ctx.save();
      if (isStale) {
        ctx.globalAlpha = 0.48;
      }
      if (
        plan.lod === "articulated" &&
        contact.uncertaintyMeters !== null &&
        contact.uncertaintyMeters > 0
      ) {
        ctx.strokeStyle = isStale
          ? "rgba(148, 163, 184, 0.22)"
          : "rgba(34, 211, 238, 0.25)";
        ctx.lineWidth = 1;
        ctx.setLineDash([3, 3]);
        ctx.beginPath();
        ctx.arc(
          proj.x,
          proj.y,
          Math.max(12, contact.uncertaintyMeters * cam.zoomPxPerM),
          0,
          Math.PI * 2,
        );
        ctx.stroke();
        ctx.setLineDash([]);
      }

      if (
        plan.showVectors &&
        contact.courseDeg !== undefined &&
        contact.courseDeg !== null &&
        contact.speedMps !== undefined &&
        contact.speedMps !== null &&
        contact.speedMps > 0
      ) {
        const screenRad = adapter.screenCourseRad(
          (contact.courseDeg * Math.PI) / 180,
          anchorPoint,
        );
        const vecLen = Math.min(34, 14 + contact.speedMps * 0.4);
        const vxPx = Math.sin(screenRad) * vecLen;
        const vyPx = -Math.cos(screenRad) * vecLen;
        ctx.strokeStyle = palette.strokeHex;
        ctx.lineWidth = 1.75;
        ctx.beginPath();
        ctx.moveTo(proj.x, proj.y);
        ctx.lineTo(proj.x + vxPx, proj.y + vyPx);
        ctx.stroke();
      }

      if (plan.lod === "articulated") {
        ctx.strokeStyle = palette.strokeHex;
        ctx.fillStyle = palette.fillHex;
        ctx.lineWidth = 2;
        ctx.beginPath();
        ctx.moveTo(proj.x, proj.y - 10);
        ctx.lineTo(proj.x + 10, proj.y);
        ctx.lineTo(proj.x, proj.y + 10);
        ctx.lineTo(proj.x - 10, proj.y);
        ctx.closePath();
        ctx.fill();
        ctx.stroke();
      } else {
        ctx.save();
        ctx.translate(proj.x, proj.y);
        drawCompactSymbol(ctx, false, palette.strokeHex, palette.fillHex);
        ctx.restore();
      }

      ctx.globalAlpha = 1;
      const isSelected = viewportStore.selectedEntityId === contact.id;
      const isTethered = viewportStore.tetheredEntityId === contact.id;
      drawReticle(
        ctx,
        proj.x,
        proj.y,
        plan.boxHalfPx,
        plan.showReticleBox,
        isSelected,
        isTethered,
        palette.strokeHex,
        themePalette.hudReticleSelectedStroke,
        themePalette.hudTetherStroke,
      );

      if (plan.showCallout) {
        const labelX = proj.x + plan.boxHalfPx + 5;
        ctx.font = "12px ui-monospace, SFMono-Regular, Menlo, monospace";
        drawHudTextBacking(ctx, label, labelX, proj.y - 2);
        ctx.fillStyle = isStale
          ? themePalette.textMuted
          : themePalette.hudCalloutSecondaryText;
        ctx.fillText(label, labelX, proj.y - 2);
        if (
          (plan.showSecondaryLine || isSelected) &&
          plan.rangeBearingLabel !== ""
        ) {
          drawHudTextBacking(ctx, plan.rangeBearingLabel, labelX, proj.y + 12);
          ctx.fillStyle = themePalette.textMuted;
          ctx.fillText(plan.rangeBearingLabel, labelX, proj.y + 12);
        }
      }
      ctx.restore();

      nextHits.push({
        entityId: contact.id,
        x: proj.x,
        y: proj.y,
        radiusPx: plan.lod === "articulated" ? 18 : 14,
      });
    }

    // 2. Render controllable UXS vehicles (reserved safety palette, wake trail, scale-aware LOD, crab vectors & reticles).
    for (const rec of vehicleRecords) {
      const {
        vehicle,
        snap,
        clampVehicle,
        vehicleAnchor,
        proj,
        tone,
        callsign,
        crab,
        telemetryLine,
      } = rec;
      const plan = overlayPlan.byEntityId.get(vehicle.id);
      if (!plan) {
        continue;
      }

      if (showTrails && (plan.lod === "articulated" || plan.protected)) {
        const trail = wakeTrails.getTrail(vehicle.id);
        if (trail.length >= 2) {
          ctx.save();
          ctx.strokeStyle = "rgba(96, 165, 250, 0.36)";
          ctx.lineWidth = 1.5;
          ctx.beginPath();
          let started = false;
          for (const pt of trail) {
            const tp = adapter.project({
              ned: [pt.northM, pt.eastM, pt.downM],
              clampToGround: clampVehicle,
            });
            if (!started) {
              ctx.moveTo(tp.x, tp.y);
              started = true;
            } else {
              ctx.lineTo(tp.x, tp.y);
            }
          }
          ctx.stroke();
          ctx.restore();
        }
      }

      const bowScreenRad = adapter.screenCourseRad(
        snap.headingRad,
        vehicleAnchor,
      );

      // Bow heading solid vector + USV/cross-wind velocity-over-ground split vector.
      if (plan.showVectors) {
        ctx.save();
        if (snap.hasHeading) {
          const bowLenPx = 28;
          ctx.strokeStyle = tone.strokeHex;
          ctx.lineWidth = 1.6;
          ctx.beginPath();
          ctx.moveTo(proj.x, proj.y);
          ctx.lineTo(
            proj.x + Math.sin(bowScreenRad) * bowLenPx,
            proj.y - Math.cos(bowScreenRad) * bowLenPx,
          );
          ctx.stroke();
        }

        if (
          crab.hasCourseSplit &&
          (!snap.hasHeading ||
            vehicle.domain === "surface-boat" ||
            Math.abs(crab.crabAngleRad) > 0.05)
        ) {
          const cogScreenRad = adapter.screenCourseRad(
            crab.courseOverGroundRad,
            vehicleAnchor,
          );
          const cogLenPx = Math.min(48, 22 + crab.groundspeedMps * 4);
          ctx.strokeStyle = "#38bdf8";
          ctx.lineWidth = 1.6;
          ctx.setLineDash([4, 3]);
          ctx.beginPath();
          ctx.moveTo(proj.x, proj.y);
          ctx.lineTo(
            proj.x + Math.sin(cogScreenRad) * cogLenPx,
            proj.y - Math.cos(cogScreenRad) * cogLenPx,
          );
          ctx.stroke();
          ctx.setLineDash([]);
        }
        ctx.restore();
      }

      // Alert halo when failsafe / preemption is active and alerts layer is visible.
      if (showAlerts && (tone.tone === "error" || tone.tone === "warning")) {
        ctx.save();
        ctx.strokeStyle = tone.strokeHex;
        ctx.globalAlpha = 0.55;
        ctx.lineWidth = 2;
        ctx.beginPath();
        ctx.arc(proj.x, proj.y, 22, 0, Math.PI * 2);
        ctx.stroke();
        ctx.restore();
      }

      if (snap.stale) {
        ctx.save();
        ctx.strokeStyle = themePalette.hudStaleRingStroke;
        ctx.lineWidth = 1.4;
        ctx.setLineDash([3, 3]);
        ctx.beginPath();
        ctx.arc(proj.x, proj.y, 18, 0, Math.PI * 2);
        ctx.stroke();
        ctx.restore();
      }

      ctx.save();
      ctx.translate(proj.x, proj.y);
      if (plan.lod === "articulated") {
        drawDomainGlyph(
          ctx,
          resolveDomainGlyphKind(vehicle.domain),
          bowScreenRad,
          snap.hasHeading,
          tone.strokeHex,
          tone.fillHex,
        );
      } else {
        drawCompactSymbol(ctx, true, tone.strokeHex, tone.fillHex);
      }
      ctx.restore();

      const isSelected = viewportStore.selectedEntityId === vehicle.id;
      const isTethered = viewportStore.tetheredEntityId === vehicle.id;
      drawReticle(
        ctx,
        proj.x,
        proj.y,
        plan.boxHalfPx,
        plan.showReticleBox,
        isSelected,
        isTethered,
        tone.strokeHex,
        themePalette.hudReticleSelectedStroke,
        themePalette.hudTetherStroke,
      );

      if (plan.showCallout) {
        const labelX = proj.x + plan.boxHalfPx + 5;
        ctx.save();
        ctx.font = "12px ui-monospace, SFMono-Regular, Menlo, monospace";
        drawHudTextBacking(ctx, callsign, labelX, proj.y - 4);
        ctx.fillStyle = snap.stale
          ? themePalette.hudCalloutSecondaryText
          : themePalette.hudCalloutPrimaryText;
        ctx.fillText(callsign, labelX, proj.y - 4);
        if (plan.showSecondaryLine) {
          drawHudTextBacking(ctx, telemetryLine, labelX, proj.y + 10);
          ctx.fillStyle = themePalette.textMuted;
          ctx.fillText(telemetryLine, labelX, proj.y + 10);
          if (plan.rangeBearingLabel !== "") {
            drawHudTextBacking(
              ctx,
              plan.rangeBearingLabel,
              labelX,
              proj.y + 24,
            );
            ctx.fillStyle = themePalette.textMuted;
            ctx.fillText(plan.rangeBearingLabel, labelX, proj.y + 24);
          }
        } else if (plan.rangeBearingLabel !== "") {
          drawHudTextBacking(ctx, plan.rangeBearingLabel, labelX, proj.y + 10);
          ctx.fillStyle = themePalette.textMuted;
          ctx.fillText(plan.rangeBearingLabel, labelX, proj.y + 10);
        }
        ctx.restore();
      }

      nextHits.push({
        entityId: vehicle.id,
        x: proj.x,
        y: proj.y,
        radiusPx: plan.lod === "articulated" ? 20 : 15,
      });
    }

    wakeTrails.pruneExcept(activeIds);
    hitTargets = nextHits;
  }

  function get2dContext(
    canvas: HTMLCanvasElement,
  ): CanvasRenderingContext2D | null {
    const isJsdom =
      typeof navigator !== "undefined" && /jsdom/i.test(navigator.userAgent);
    const isMockedContext =
      typeof canvas.getContext === "function" && "mock" in canvas.getContext;
    if (isJsdom && !isMockedContext) {
      return null;
    }
    try {
      return canvas.getContext("2d");
    } catch {
      return null;
    }
  }

  function resetAndClearCanvas(
    canvas: HTMLCanvasElement,
    widthPx: number,
    heightPx: number,
    dpr: number,
  ): void {
    const targetW = Math.max(1, Math.floor(widthPx * dpr));
    const targetH = Math.max(1, Math.floor(heightPx * dpr));
    // Bounce dimensions through 0x0 so headless Linux SwiftShader OOP-R tears down
    // any cached GPU CanvasResourceProvider snapshot instead of short-circuiting
    // same-size width assignment.
    canvas.width = 0;
    canvas.height = 0;
    canvas.width = targetW;
    canvas.height = targetH;
    const ctx = get2dContext(canvas);
    ctx?.setTransform?.(1, 0, 0, 1, 0, 0);
    ctx?.clearRect?.(0, 0, targetW, targetH);
    ctx?.setTransform?.(dpr, 0, 0, dpr, 0, 0);
  }

  function resizeCanvases(): void {
    if (!containerEl || !surfaceCanvasEl || !overlayCanvasEl) {
      return;
    }
    const rect = containerEl.getBoundingClientRect();
    const innerWidth = containerEl.clientWidth || rect.width || 640;
    const innerHeight = containerEl.clientHeight || rect.height || 420;
    const widthPx = Math.max(1, Math.floor(innerWidth));
    const heightPx = Math.max(1, Math.floor(innerHeight));
    const dpr = Math.max(1, window.devicePixelRatio || 1);
    if (measuredCanvasWidthPx !== widthPx) {
      measuredCanvasWidthPx = widthPx;
    }
    if (measuredCanvasHeightPx !== heightPx) {
      measuredCanvasHeightPx = heightPx;
    }
    if (toolbarEl) {
      const tbRect = toolbarEl.getBoundingClientRect();
      const rawBottom =
        toolbarEl.offsetHeight > 0
          ? toolbarEl.offsetTop + toolbarEl.offsetHeight
          : tbRect.height > 0 && rect.height > 0
            ? Math.max(0, tbRect.bottom - rect.top)
            : 0;
      if (rawBottom > 0) {
        const nextToolbarBottom = Math.ceil(rawBottom);
        if (measuredToolbarBottomPx !== nextToolbarBottom) {
          measuredToolbarBottomPx = nextToolbarBottom;
        }
      }
    }

    adapter.setViewportSize(widthPx, heightPx);

    for (const canvas of [
      surfaceCanvasEl,
      overlayCanvasEl,
      ...(gridLabelsCanvasEl ? [gridLabelsCanvasEl] : []),
    ]) {
      const targetW = Math.floor(widthPx * dpr);
      const targetH = Math.floor(heightPx * dpr);
      if (canvas.width !== targetW || canvas.height !== targetH) {
        canvas.width = targetW;
        canvas.height = targetH;
      }
      get2dContext(canvas)?.setTransform(dpr, 0, 0, dpr, 0, 0);
    }
    if (opticsCanvasEl) {
      const targetW = Math.floor(widthPx * dpr);
      const targetH = Math.floor(heightPx * dpr);
      if (
        opticsCanvasEl.width !== targetW ||
        opticsCanvasEl.height !== targetH
      ) {
        opticsCanvasEl.width = targetW;
        opticsCanvasEl.height = targetH;
      }
    }
  }

  interface ResolvedOpticsInputs {
    readonly source: OpticsSourceElement | null;
    readonly backdropSource: HTMLCanvasElement | null;
    readonly videoBox: OpticsCssBox | null;
    readonly coversFullSurface: boolean;
  }

  function resolveBackdropCanvas(): HTMLCanvasElement | null {
    if (videoPrimary) {
      return null;
    }
    if (showGeographicMap && adapter instanceof MapLibreAdapter) {
      const mapCanvas = adapter.getCanvas();
      if (mapCanvas && mapCanvas.width > 0 && mapCanvas.height > 0) {
        return mapCanvas;
      }
    }
    return surfaceCanvasEl ?? null;
  }

  function measureSlotVideoState(): {
    readonly videoEl: HTMLVideoElement;
    readonly videoBox: OpticsCssBox | null;
    readonly coversFullSurface: boolean;
  } | null {
    const slotVideo =
      viewportSurfaceEl?.querySelector<HTMLVideoElement>("video") ?? null;
    if (
      !slotVideo ||
      slotVideo.readyState < 2 ||
      slotVideo.videoWidth <= 0 ||
      slotVideo.videoHeight <= 0
    ) {
      return null;
    }
    const surfaceRect = viewportSurfaceEl?.getBoundingClientRect?.();
    const videoRect = slotVideo.getBoundingClientRect?.();
    if (
      !surfaceRect ||
      !videoRect ||
      surfaceRect.width <= 0 ||
      surfaceRect.height <= 0 ||
      videoRect.width <= 0 ||
      videoRect.height <= 0
    ) {
      return { videoEl: slotVideo, videoBox: null, coversFullSurface: true };
    }
    const relLeft = videoRect.left - surfaceRect.left;
    const relTop = videoRect.top - surfaceRect.top;
    const coversFullSurface =
      relLeft <= 1 &&
      relTop <= 1 &&
      videoRect.width >= surfaceRect.width - 2 &&
      videoRect.height >= surfaceRect.height - 2;
    return {
      videoEl: slotVideo,
      videoBox: {
        surfaceWidth: surfaceRect.width,
        surfaceHeight: surfaceRect.height,
        videoLeft: relLeft,
        videoTop: relTop,
        videoWidth: videoRect.width,
        videoHeight: videoRect.height,
      },
      coversFullSurface,
    };
  }

  function resolveOpticsInputs(): ResolvedOpticsInputs {
    const backdrop = resolveBackdropCanvas();
    const videoState = measureSlotVideoState();
    if (videoState) {
      return {
        source: videoState.videoEl,
        backdropSource: backdrop,
        videoBox: videoState.videoBox,
        coversFullSurface: videoState.coversFullSurface,
      };
    }
    return {
      source: backdrop,
      backdropSource: null,
      videoBox: null,
      coversFullSurface: false,
    };
  }

  $effect(() => {
    if (
      layersDrawerOpen ||
      opticsDrawerOpen ||
      whiteboardDrawerOpen ||
      copilotDrawerOpen ||
      missionDrawerOpen
    ) {
      resizeCanvases();
    }
  });

  onMount(() => {
    resizeCanvases();
    canvasMeasured = true;
    const observer =
      typeof ResizeObserver !== "undefined"
        ? new ResizeObserver(() => resizeCanvases())
        : null;
    if (observer && containerEl) {
      observer.observe(containerEl);
    }
    if (observer && toolbarEl) {
      observer.observe(toolbarEl);
    }

    let unmounted = false;
    let disposeMapLibre: (() => void) | null = null;
    if (adapter instanceof MapLibreAdapter && adapter.isWebGLMounted()) {
      const currentLayers = viewportStore.activeMapLayers;
      adapter.setActiveLayers(
        currentLayers !== null ? new Set(currentLayers) : null,
      );
      webglMapActive = true;
      availableMapLayers = adapter.getAvailableLayerIds();
    } else if (adapter instanceof MapLibreAdapter && mapContainerEl) {
      const initialLayers = viewportStore.activeMapLayers;
      adapter.setActiveLayers(
        initialLayers !== null ? new Set(initialLayers) : null,
      );
      void mountMapLibreSurface({
        container: mapContainerEl,
        adapter,
      })
        .then((cleanup) => {
          if (unmounted) {
            cleanup?.();
            return;
          }
          disposeMapLibre = cleanup;
          const latestLayers = viewportStore.activeMapLayers;
          adapter.setActiveLayers(
            latestLayers !== null ? new Set(latestLayers) : null,
          );
          webglMapActive = cleanup !== null && adapter.isWebGLMounted();
          availableMapLayers = adapter.getAvailableLayerIds();
        })
        .catch(() => {
          webglMapActive = false;
        });
    }

    let surfaceDirty = false;
    let gridLabelsDirty = false;
    let overlayDirty = false;
    let rafId = 0;
    const opticsCrossfade = new OpticsCrossfadeMachine({
      initialPreset: viewportStore.opticsPreset,
      initialRamp: viewportStore.flirRamp,
    });
    const opticsRenderer = opticsCanvasEl
      ? new OpticsSurfaceRenderer(opticsCanvasEl)
      : null;

    let lastRenderedVideoPrimary = false;
    const renderTick = (rafTimestampMs = now()): void => {
      const tickNowMs = now();
      const vehicles = skgStore.vehicles;
      const poses = reconcileSharedOriginAndStatuses(vehicles, tickNowMs);
      applyTetherAndChase(vehicles, poses);
      maybeRunInitialAutoFit(vehicles, poses, tickNowMs);
      revalidatePendingFit();
      if (surfaceCanvasEl && overlayCanvasEl) {
        const { widthPx, heightPx } = adapter.getViewportSize();
        const dpr = Math.max(1, window.devicePixelRatio || 1);
        const enteringVideoPrimary = videoPrimary && !lastRenderedVideoPrimary;
        const exitingVideoPrimary = !videoPrimary && lastRenderedVideoPrimary;
        lastRenderedVideoPrimary = videoPrimary;
        if (exitingVideoPrimary) {
          surfaceDirty = false;
          gridLabelsDirty = false;
          overlayDirty = false;
        }

        const liveSlotVideo = measureSlotVideoState();
        const nextFullVideo = Boolean(liveSlotVideo?.coversFullSurface);
        if (fullSurfaceVideoActive !== nextFullVideo) {
          fullSurfaceVideoActive = nextFullVideo;
        }

        const liveBackdrop = resolveBackdropCanvas();
        const liveGridAboveOptics =
          showGeographicMap &&
          liveBackdrop !== null &&
          liveBackdrop !== surfaceCanvasEl &&
          !nextFullVideo &&
          !videoPrimary;

        const hasSurfaceDraw =
          !videoPrimary &&
          (!showGeographicMap || viewportStore.isLayerVisible("grid"));
        if (hasSurfaceDraw) {
          const surfaceCtx = get2dContext(surfaceCanvasEl);
          if (surfaceCtx) {
            if (!surfaceDirty) {
              surfaceCtx.setTransform?.(dpr, 0, 0, dpr, 0, 0);
              surfaceDirty = true;
            }
            drawSurfaceGrid(surfaceCtx, widthPx, heightPx, liveGridAboveOptics);
          }
        } else if (surfaceDirty || enteringVideoPrimary) {
          surfaceDirty = false;
          resetAndClearCanvas(surfaceCanvasEl, widthPx, heightPx, dpr);
        }

        if (gridLabelsCanvasEl) {
          const hasSeparateGridLabels =
            !videoPrimary &&
            !nextFullVideo &&
            !liveGridAboveOptics &&
            viewportStore.isLayerVisible("grid");
          if (hasSeparateGridLabels) {
            const labelsCtx = get2dContext(gridLabelsCanvasEl);
            if (labelsCtx) {
              if (!gridLabelsDirty) {
                labelsCtx.setTransform?.(dpr, 0, 0, dpr, 0, 0);
                gridLabelsDirty = true;
              }
              labelsCtx.clearRect(0, 0, widthPx, heightPx);
              drawGridLabels(labelsCtx, widthPx, heightPx);
            }
          } else if (gridLabelsDirty || enteringVideoPrimary) {
            gridLabelsDirty = false;
            resetAndClearCanvas(gridLabelsCanvasEl, widthPx, heightPx, dpr);
          }
        }

        if (opticsRenderer) {
          const reducedMotion = viewportStore.prefersReducedMotion;
          opticsCrossfade.setTarget(
            viewportStore.opticsPreset,
            viewportStore.flirRamp,
            rafTimestampMs,
            { reducedMotion },
          );
          const opticsFrame = opticsCrossfade.step(rafTimestampMs, {
            reducedMotion,
          });
          const opticsInputs = opticsFrame.active
            ? resolveOpticsInputs()
            : {
                source: null,
                backdropSource: null,
                videoBox: null,
                coversFullSurface: false,
              };
          const nextSourceIsSurfaceCanvas =
            liveBackdrop === surfaceCanvasEl ||
            (opticsInputs.source !== null &&
              opticsInputs.source === surfaceCanvasEl) ||
            (!opticsInputs.coversFullSurface &&
              opticsInputs.backdropSource !== null &&
              opticsInputs.backdropSource === surfaceCanvasEl);
          if (opticsSourceIsSurfaceCanvas !== nextSourceIsSurfaceCanvas) {
            opticsSourceIsSurfaceCanvas = nextSourceIsSurfaceCanvas;
          }
          const rendered = opticsRenderer.render({
            source: opticsInputs.source,
            backdropSource: opticsInputs.backdropSource,
            videoBox: opticsInputs.videoBox,
            frame: opticsFrame,
            contrast: viewportStore.opticsContrast,
            gain: viewportStore.opticsGain,
            timeSec: rafTimestampMs * 0.001,
          });
          const nextStatus = opticsRenderer.getStatus();
          if (opticsRendererStatus !== nextStatus) {
            opticsRendererStatus = nextStatus;
          }
          if (opticsOverlayActive !== rendered) {
            opticsOverlayActive = rendered;
          }
        }

        const hasAnnotationDraw =
          (viewportStore.isLayerVisible("annotations") &&
            skgStore.annotations.length > 0) ||
          (drawMode !== "select" && draftPoints.length > 0);
        const hasMissionDraw =
          actuationController !== undefined &&
          activeMissionVkey !== null &&
          ((missionDrawerOpen &&
            (activeMissionDraftVertices.length > 0 ||
              (activeMissionCandidate?.waypoints.length ?? 0) > 0)) ||
            (viewportStore.isLayerVisible("vehicles") &&
              (activeMissionCommitted?.waypoints.length ?? 0) > 0));
        const hasOverlayDraw =
          !videoPrimary &&
          (viewportStore.isLayerVisible("contacts") ||
            viewportStore.isLayerVisible("vehicles") ||
            hasAnnotationDraw ||
            hasMissionDraw);
        if (hasOverlayDraw) {
          const overlayCtx = get2dContext(overlayCanvasEl);
          if (overlayCtx) {
            if (!overlayDirty) {
              overlayCtx.setTransform?.(dpr, 0, 0, dpr, 0, 0);
              overlayDirty = true;
            }
            drawSafetyHudOverlay(
              overlayCtx,
              widthPx,
              heightPx,
              poses,
              tickNowMs,
            );
          }
        } else {
          wakeTrails.clear();
          hitTargets = [];
          if (overlayDirty || enteringVideoPrimary) {
            overlayDirty = false;
            resetAndClearCanvas(overlayCanvasEl, widthPx, heightPx, dpr);
          }
        }
      }
      rafId = window.requestAnimationFrame(renderTick);
    };
    rafId = window.requestAnimationFrame(renderTick);

    return () => {
      unmounted = true;
      if (wheelSettleTimer !== null) {
        clearTimeout(wheelSettleTimer);
        wheelSettleTimer = null;
      }
      window.cancelAnimationFrame(rafId);
      observer?.disconnect();
      opticsRenderer?.dispose();
      opticsOverlayActive = false;
      opticsRendererStatus = "disposed";
      disposeMapLibre?.();
      if (adapter instanceof MapLibreAdapter) {
        adapter.dispose();
      }
      webglMapActive = false;
    };
  });

  function findHitEntity(localX: number, localY: number): string | null {
    let bestId: string | null = null;
    let bestDist = Number.POSITIVE_INFINITY;
    for (const target of hitTargets) {
      const d = Math.hypot(localX - target.x, localY - target.y);
      if (d <= target.radiusPx && d < bestDist) {
        bestDist = d;
        bestId = target.entityId;
      }
    }
    return bestId;
  }

  function handlePointerDown(ev: PointerEvent): void {
    if (videoPrimary || ev.button !== 0 || !overlayCanvasEl) {
      return;
    }
    overlayCanvasEl.focus?.({ preventScroll: true });
    isDragging = true;
    dragMoved = false;
    lastPointerX = ev.clientX;
    lastPointerY = ev.clientY;
    overlayCanvasEl.setPointerCapture?.(ev.pointerId);
  }

  function handlePointerMove(ev: PointerEvent): void {
    if (videoPrimary || !isDragging) {
      return;
    }
    const dx = ev.clientX - lastPointerX;
    const dy = ev.clientY - lastPointerY;
    if (!dragMoved) {
      if (Math.hypot(dx, dy) <= 3) {
        return;
      }
      dragMoved = true;
      isCanvasPanning = true;
      autoFitConsumed = true;
      pendingFitVerification = null;
      pendingGeoCenter = null;
      if (viewportStore.tetheredEntityId !== null) {
        viewportStore.tetherEntity(null);
        onSyncHash?.(viewportStore.toUrlHash());
      }
    }
    lastPointerX = ev.clientX;
    lastPointerY = ev.clientY;

    const { widthPx, heightPx } = adapter.getViewportSize();
    const nextCenter = adapter.unproject(
      widthPx * 0.5 - dx,
      heightPx * 0.5 - dy,
    );
    adapter.setCamera({ centerNed: [nextCenter.ned[0], nextCenter.ned[1]] });
  }

  function handlePointerCancel(): void {
    isDragging = false;
    dragMoved = false;
    isCanvasPanning = false;
  }

  function handlePointerUp(ev: PointerEvent): void {
    if (videoPrimary || !isDragging || !overlayCanvasEl) {
      isDragging = false;
      dragMoved = false;
      isCanvasPanning = false;
      return;
    }
    const wasDragMoved = dragMoved;
    isDragging = false;
    dragMoved = false;
    isCanvasPanning = false;
    overlayCanvasEl.releasePointerCapture?.(ev.pointerId);
    if (wasDragMoved) {
      syncSettledCameraPose();
      return;
    }
    const rect = overlayCanvasEl.getBoundingClientRect();
    const localX = ev.clientX - rect.left;
    const localY = ev.clientY - rect.top;
    if (
      missionDrawerOpen &&
      !videoPrimary &&
      missionDrawActive &&
      originAnchored &&
      activeMissionVkey !== null
    ) {
      const cam = adapter.getCamera();
      if (cam.originLla !== null) {
        const world = adapter.unproject(localX, localY);
        const lla = localNedToLla(
          [world.ned[0], world.ned[1], 0],
          cam.originLla,
        );
        if (lla) {
          const prev = missionDraftByKey.get(activeMissionVkey) ?? [];
          missionDraftByKey.set(activeMissionVkey, [
            ...prev,
            { lat: lla[0], lon: lla[1] },
          ]);
          missionCandidateByKey.delete(activeMissionVkey);
        }
      }
      return;
    }
    if (whiteboardDrawerOpen && !videoPrimary && drawMode !== "select") {
      const world = adapter.unproject(localX, localY);
      const cam = adapter.getCamera();
      const origin = cam.originLla ?? [0, 0, 0];
      const lla = localNedToLla([world.ned[0], world.ned[1], 0], origin);
      if (lla) {
        const pt: GeoCoord = { lat: lla[0], lon: lla[1] };
        if (drawMode === "pin") {
          draftPoints = [pt];
        } else if (drawMode === "measure") {
          draftPoints = draftPoints.length >= 2 ? [pt] : [...draftPoints, pt];
        } else if (draftPoints.length < MAX_ANNOTATION_VERTICES - 1) {
          draftPoints = [...draftPoints, pt];
        }
      }
      return;
    }
    const hitId = findHitEntity(localX, localY);
    viewportStore.selectEntity(hitId);
    onPickEntity?.(hitId);
    onSyncHash?.(viewportStore.toUrlHash());
  }

  function handleDoubleClick(ev: MouseEvent): void {
    if (videoPrimary || !overlayCanvasEl) {
      return;
    }
    const rect = overlayCanvasEl.getBoundingClientRect();
    const hitId = findHitEntity(ev.clientX - rect.left, ev.clientY - rect.top);
    if (hitId) {
      autoFitConsumed = true;
      pendingFitVerification = null;
      viewportStore.selectEntity(hitId);
      viewportStore.tetherEntity(hitId);
      onPickEntity?.(hitId);
      onSyncHash?.(viewportStore.toUrlHash());
    }
  }

  function handleWheel(ev: WheelEvent): void {
    if (videoPrimary) {
      return;
    }
    ev.preventDefault();
    autoFitConsumed = true;
    pendingFitVerification = null;
    const cam = adapter.getCamera();
    const factor = ev.deltaY < 0 ? 1.15 : 1 / 1.15;
    adapter.setCamera({ zoomPxPerM: cam.zoomPxPerM * factor });
    if (wheelSettleTimer !== null) {
      clearTimeout(wheelSettleTimer);
    }
    wheelSettleTimer = setTimeout(() => {
      wheelSettleTimer = null;
      syncSettledCameraPose();
    }, 180);
  }

  function toggleDomain(domain: (typeof UXS_DOMAIN_KINDS)[number]): void {
    const current = viewportStore.domainFilter;
    const next = current.includes(domain)
      ? current.filter((d) => d !== domain)
      : [...current, domain];
    viewportStore.setDomainFilter(next);
    onSyncHash?.(viewportStore.toUrlHash());
  }

  function closeLayersDrawer(): void {
    layersDrawerOpen = false;
    layersToggleEl?.focus({ preventScroll: true });
  }

  function closeOpticsDrawer(): void {
    opticsDrawerOpen = false;
    opticsToggleEl?.focus({ preventScroll: true });
  }

  function closeWhiteboardDrawer(): void {
    whiteboardDrawerOpen = false;
    whiteboardToggleEl?.focus({ preventScroll: true });
  }

  function closeCopilotDrawer(): void {
    copilotDrawerOpen = false;
    copilotToggleEl?.focus({ preventScroll: true });
  }

  function closeMissionDrawer(): void {
    missionDrawerOpen = false;
    missionDrawActive = false;
    missionToggleEl?.focus({ preventScroll: true });
  }

  function handleToolbarRowFocusIn(ev: FocusEvent): void {
    const target = ev.target;
    if (
      target instanceof HTMLElement &&
      !target.closest('[data-testid="layers-view-drawer"]')
    ) {
      target.scrollIntoView?.({ block: "nearest", inline: "nearest" });
    }
  }

  function handleDrawerFocusIn(ev: FocusEvent): void {
    const target = ev.target;
    if (target instanceof HTMLElement) {
      target.scrollIntoView?.({ block: "nearest", inline: "nearest" });
    }
  }

  function focusAnnotation(ann: AnnotationEntityState): void {
    if (!ann.location) {
      return;
    }
    autoFitConsumed = true;
    pendingFitVerification = null;
    viewportStore.tetherEntity(null);
    viewportStore.setCameraPose({
      latDeg: ann.location.latitude,
      lonDeg: ann.location.longitude,
      zoomPxPerM: viewportStore.cameraPose?.zoomPxPerM ?? DEFAULT_ZOOM_PX_PER_M,
      bearingDeg: viewportStore.cameraPose?.bearingDeg ?? 0,
    });
    onSyncHash?.(viewportStore.toUrlHash());
  }

  function handleLayersEscapeKeydown(ev: KeyboardEvent): void {
    if (
      layersDrawerOpen &&
      ev.key === "Escape" &&
      !ev.defaultPrevented &&
      !ev.repeat &&
      !ev.ctrlKey &&
      !ev.metaKey &&
      !ev.altKey &&
      !ev.shiftKey
    ) {
      ev.preventDefault();
      ev.stopPropagation();
      closeLayersDrawer();
    }
  }

  function handleOpticsEscapeKeydown(ev: KeyboardEvent): void {
    if (
      opticsDrawerOpen &&
      ev.key === "Escape" &&
      !ev.defaultPrevented &&
      !ev.repeat &&
      !ev.ctrlKey &&
      !ev.metaKey &&
      !ev.altKey &&
      !ev.shiftKey
    ) {
      ev.preventDefault();
      ev.stopPropagation();
      closeOpticsDrawer();
    }
  }

  function handleWhiteboardEscapeKeydown(ev: KeyboardEvent): void {
    if (
      whiteboardDrawerOpen &&
      ev.key === "Escape" &&
      !ev.defaultPrevented &&
      !ev.repeat &&
      !ev.ctrlKey &&
      !ev.metaKey &&
      !ev.altKey &&
      !ev.shiftKey
    ) {
      ev.preventDefault();
      ev.stopPropagation();
      closeWhiteboardDrawer();
    }
  }

  function handleCopilotEscapeKeydown(ev: KeyboardEvent): void {
    if (
      copilotDrawerOpen &&
      ev.key === "Escape" &&
      !ev.defaultPrevented &&
      !ev.repeat &&
      !ev.ctrlKey &&
      !ev.metaKey &&
      !ev.altKey &&
      !ev.shiftKey
    ) {
      ev.preventDefault();
      ev.stopPropagation();
      closeCopilotDrawer();
    }
  }

  function handleMissionEscapeKeydown(ev: KeyboardEvent): void {
    if (
      missionDrawerOpen &&
      ev.key === "Escape" &&
      !ev.repeat &&
      !ev.ctrlKey &&
      !ev.metaKey &&
      !ev.altKey &&
      !ev.shiftKey
    ) {
      ev.preventDefault();
      ev.stopPropagation();
      closeMissionDrawer();
    }
  }
</script>

<div
  class="tactical-viewport"
  class:has-floating-corridor={hasFloatingCorridor}
  bind:this={containerEl}
  style:--tactical-canvas-h="{measuredCanvasHeightPx}px"
  style:--tactical-toolbar-bottom="{measuredToolbarBottomPx}px"
  style:--drawer-safe-left="{floatingOverlayInsets?.leftPx ?? 0}px"
  style:--drawer-safe-right="{floatingOverlayInsets?.rightPx ?? 0}px"
  data-testid="tactical-viewport"
  data-origin-anchored={originAnchored ? "true" : "false"}
  data-stale-vehicles={staleVehicleIdsCsv}
>
  <div
    bind:this={viewportSurfaceEl}
    class="viewport-surface"
    data-layer="viewport-surface"
  >
    <div
      bind:this={mapContainerEl}
      class="maplibre-host"
      data-testid="maplibre-surface-host"
      data-webgl-active={webglMapActive ? "true" : "false"}
      data-geo-visible={showGeographicMap ? "true" : "false"}
      aria-hidden="true"
    ></div>
    <canvas
      bind:this={surfaceCanvasEl}
      class="surface-grid-canvas"
      data-testid="surface-grid-canvas"
      data-grid-layer={gridAboveOptics ? "above-optics" : "below-optics"}
      style:visibility={showGeographicMap &&
      !viewportStore.isLayerVisible("grid")
        ? "hidden"
        : undefined}
      aria-hidden="true"
    ></canvas>
    {#if surfaceSlot}
      {@render surfaceSlot()}
    {/if}
    <canvas
      bind:this={opticsCanvasEl}
      class="optics-surface-canvas"
      data-testid="optics-surface-canvas"
      data-layer="viewport-optics-pass"
      data-optics-preset={viewportStore.opticsPreset}
      data-optics-ramp={viewportStore.flirRamp}
      data-optics-active={opticsOverlayActive ? "true" : "false"}
      data-optics-status={opticsRendererStatus}
      style:visibility={opticsOverlayActive ? "visible" : "hidden"}
      aria-hidden="true"
    ></canvas>
    <canvas
      bind:this={gridLabelsCanvasEl}
      class="surface-grid-labels-canvas"
      data-testid="surface-grid-labels-canvas"
      style:visibility={!videoPrimary &&
      !fullSurfaceVideoActive &&
      !gridAboveOptics &&
      viewportStore.isLayerVisible("grid")
        ? "visible"
        : "hidden"}
      aria-hidden="true"
    ></canvas>
  </div>

  <canvas
    bind:this={overlayCanvasEl}
    class="safety-hud-canvas"
    class:video-primary={videoPrimary}
    class:draw-cursor={missionDrawCursorActive}
    class:is-panning={isCanvasPanning}
    data-layer="safety-hud-overlay"
    data-hud-empty={!viewportStore.isLayerVisible("contacts") &&
    !viewportStore.isLayerVisible("vehicles") &&
    !(
      viewportStore.isLayerVisible("annotations") &&
      skgStore.annotations.length > 0
    ) &&
    !(drawMode !== "select" && draftPoints.length > 0) &&
    !(
      actuationController !== undefined &&
      activeMissionVkey !== null &&
      missionDrawerOpen &&
      (activeMissionDraftVertices.length > 0 ||
        (activeMissionCandidate?.waypoints.length ?? 0) > 0)
    )
      ? "true"
      : "false"}
    tabindex="-1"
    aria-label="Multi-domain tactical COP canvas"
    onpointerdown={handlePointerDown}
    onpointermove={handlePointerMove}
    onpointerup={handlePointerUp}
    onpointercancel={handlePointerCancel}
    ondblclick={handleDoubleClick}
    onwheel={handleWheel}
  ></canvas>

  {#if hasWithheldContacts}
    <div
      class="mixed-frame-notice"
      data-testid="mixed-frame-withheld"
      role="status"
    >
      Contacts withheld: awaiting verified vehicle (NED, LLA) origin
    </div>
  {/if}

  {#if activeClearance !== null && !videoPrimary}
    <div
      class="terrain-clearance-pill"
      data-testid="terrain-clearance-pill"
      data-clearance-kind={activeClearance.kind}
      role="status"
    >
      {activeClearance.label}
    </div>
  {/if}

  <div
    class="viewport-toolbar"
    bind:this={toolbarEl}
    data-testid="viewport-toolbar"
    role="toolbar"
    aria-label="COP tactical controls"
    onfocusin={(ev) => {
      const target = ev.target;
      if (
        target instanceof HTMLElement &&
        target.closest(
          ".layers-view-drawer, .optics-drawer, .whiteboard-drawer, .copilot-drawer",
        )
      ) {
        target.scrollIntoView?.({ block: "nearest", inline: "nearest" });
      }
    }}
  >
    <div class="viewport-toolbar-row" onfocusin={handleToolbarRowFocusIn}>
      {#if !videoPrimary && actuationController}
        <div class="chip-group">
          <button
            bind:this={missionToggleEl}
            type="button"
            class="chip"
            data-testid="mission-drawer-toggle"
            aria-expanded={missionDrawerOpen}
            aria-controls="{instanceId}-mission-drawer"
            aria-pressed={missionDrawerOpen || missionDrawActive}
            title="Open 2D SITL mission planning, convex lawnmower survey generator, and live mission controls"
            onclick={() => {
              const next = !missionDrawerOpen;
              missionDrawerOpen = next;
              if (next) {
                layersDrawerOpen = false;
                opticsDrawerOpen = false;
                whiteboardDrawerOpen = false;
                copilotDrawerOpen = false;
              } else {
                missionDrawActive = false;
              }
            }}
            onkeydown={handleMissionEscapeKeydown}
          >
            Mission
          </button>
        </div>
      {/if}

      {#if !videoPrimary}
        <div class="chip-group" role="group" aria-label="Camera tracking">
          <button
            type="button"
            class="chip"
            data-testid="show-fleet-btn"
            disabled={!hasFrameableFleetPoints}
            title="Fit all visible positioned vehicles and contacts into view"
            onclick={handleShowFleet}
          >
            Show fleet
          </button>
          <button
            type="button"
            class="chip"
            aria-pressed={viewportStore.tetheredEntityId !== null}
            aria-keyshortcuts={viewportStore.characterShortcutsEnabled
              ? "T"
              : undefined}
            disabled={viewportStore.selectedEntityId === null &&
              viewportStore.tetheredEntityId === null}
            title={viewportStore.characterShortcutsEnabled
              ? "Follow selected entity with camera (T)"
              : "Follow selected entity with camera"}
            onclick={() => {
              viewportStore.tetherEntity(
                viewportStore.tetheredEntityId !== null
                  ? null
                  : viewportStore.selectedEntityId,
              );
              onSyncHash?.(viewportStore.toUrlHash());
            }}
          >
            {viewportStore.characterShortcutsEnabled ? "Tether [T]" : "Tether"}
          </button>
          <button
            type="button"
            class="chip"
            aria-pressed={viewportStore.chaseLock}
            aria-keyshortcuts={viewportStore.characterShortcutsEnabled
              ? "C"
              : undefined}
            disabled={viewportStore.selectedEntityId === null &&
              viewportStore.tetheredEntityId === null}
            title={viewportStore.characterShortcutsEnabled
              ? "Lock camera heading behind followed entity (C)"
              : "Lock camera heading behind followed entity"}
            onclick={() => {
              viewportStore.setChaseLock(!viewportStore.chaseLock);
              onSyncHash?.(viewportStore.toUrlHash());
            }}
          >
            {viewportStore.characterShortcutsEnabled ? "Chase [C]" : "Chase"}
          </button>
          <button
            type="button"
            class="chip"
            data-testid="cockpit-lock-btn"
            aria-pressed={viewportStore.cockpitLock}
            disabled={viewportStore.selectedEntityId === null &&
              viewportStore.tetheredEntityId === null}
            title="First-person 60-degree forward camera view from followed entity"
            onclick={() => {
              viewportStore.setCockpitLock(!viewportStore.cockpitLock);
              onSyncHash?.(viewportStore.toUrlHash());
            }}
          >
            Cockpit
          </button>
          <button
            type="button"
            class="chip"
            data-testid="north-up-btn"
            aria-label="North-Up reset"
            title="Reset camera heading to North-Up and tilt to flat 0 degrees"
            onclick={() => {
              viewportStore.resetNorthUp();
              onSyncHash?.(viewportStore.toUrlHash());
            }}
          >
            North-Up
          </button>
        </div>
      {/if}

      <div class="chip-group optics-group">
        {#if !videoPrimary}
          <button
            bind:this={layersToggleEl}
            type="button"
            class="chip"
            data-testid="layers-view-toggle"
            aria-expanded={layersDrawerOpen}
            aria-controls="{instanceId}-layers-view-drawer"
            title="Open vehicle domain filters, map layers, label declutter presets, and camera tilt"
            onclick={() => {
              const next = !layersDrawerOpen;
              layersDrawerOpen = next;
              if (next) {
                opticsDrawerOpen = false;
                whiteboardDrawerOpen = false;
                copilotDrawerOpen = false;
                missionDrawerOpen = false;
                missionDrawActive = false;
              }
            }}
            onkeydown={handleLayersEscapeKeydown}
          >
            Layers &amp; View
          </button>

          {#if layersDrawerOpen}
            <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
            <div
              id="{instanceId}-layers-view-drawer"
              class="layers-view-drawer"
              data-testid="layers-view-drawer"
              role="region"
              aria-label="Layers and view controls"
              onfocusin={handleDrawerFocusIn}
              onkeydown={handleLayersEscapeKeydown}
            >
              <div class="optics-drawer-head">
                <span class="optics-drawer-title">Layers &amp; View</span>
                <button
                  type="button"
                  class="chip"
                  data-testid="layers-view-close"
                  title="Close Layers and View panel (Escape)"
                  onclick={closeLayersDrawer}
                >
                  Close
                </button>
              </div>

              <div class="layers-section">
                <span class="drawer-group-heading">Vehicle Domains</span>
                <div
                  class="optics-row"
                  role="group"
                  aria-label="UXS domain filter"
                >
                  {#each UXS_DOMAIN_KINDS as domain (domain)}
                    <button
                      type="button"
                      class="chip"
                      data-domain={domain}
                      aria-pressed={viewportStore.isDomainVisible(domain)}
                      title={DOMAIN_DISPLAY[domain].tooltip}
                      onclick={() => toggleDomain(domain)}
                    >
                      {DOMAIN_DISPLAY[domain].label}
                    </button>
                  {/each}
                </div>
              </div>

              <div class="layers-section">
                <span class="drawer-group-heading">Map Layers</span>
                <div
                  class="optics-row"
                  role="group"
                  aria-label="Tactical layers"
                >
                  {#each COP_LAYERS as layer (layer)}
                    <button
                      type="button"
                      class="chip"
                      data-layer-id={layer}
                      aria-pressed={viewportStore.isLayerVisible(layer)}
                      title={COP_LAYER_DISPLAY[layer].tooltip}
                      onclick={() => {
                        viewportStore.toggleLayer(layer);
                        onSyncHash?.(viewportStore.toUrlHash());
                      }}
                    >
                      {COP_LAYER_DISPLAY[layer].label}
                    </button>
                  {/each}
                </div>
              </div>

              {#if availableMapLayers.length > 1}
                <div class="layers-section">
                  <span class="drawer-group-heading">
                    Basemap &amp; OGC Layers
                  </span>
                  <div
                    class="optics-row"
                    role="group"
                    data-testid="map-layers-group"
                    aria-label="Basemap and OGC layers"
                  >
                    {#each availableMapLayers as mapLayerId (mapLayerId)}
                      <button
                        type="button"
                        class="chip"
                        aria-pressed={viewportStore.isMapLayerVisible(
                          mapLayerId,
                        )}
                        title={`Show or hide basemap layer ${mapLayerId}`}
                        onclick={() => {
                          viewportStore.toggleMapLayer(
                            mapLayerId,
                            availableMapLayers,
                          );
                          onSyncHash?.(viewportStore.toUrlHash());
                        }}
                      >
                        {mapLayerId}
                      </button>
                    {/each}
                  </div>
                </div>
              {/if}

              <div class="layers-section">
                <span class="drawer-group-heading">Label Declutter</span>
                <div
                  class="optics-row"
                  role="group"
                  data-testid="declutter-group"
                  aria-label="HUD declutter"
                  aria-describedby={viewportStore.characterShortcutsEnabled
                    ? `${instanceId}-declutter-shortcut`
                    : undefined}
                >
                  {#if viewportStore.characterShortcutsEnabled}
                    <span
                      id="{instanceId}-declutter-shortcut"
                      class="sr-only"
                      data-testid="declutter-shortcut-hint"
                    >
                      Press H to cycle HUD declutter levels
                    </span>
                  {/if}
                  {#each DECLUTTER_LEVELS as level (level)}
                    <button
                      type="button"
                      class="chip"
                      data-declutter-level={level}
                      aria-pressed={viewportStore.declutter === level}
                      title={viewportStore.characterShortcutsEnabled
                        ? `${DECLUTTER_DISPLAY[level].tooltip} (H cycles density)`
                        : DECLUTTER_DISPLAY[level].tooltip}
                      onclick={() => {
                        viewportStore.setDeclutter(level);
                        onSyncHash?.(viewportStore.toUrlHash());
                      }}
                    >
                      {DECLUTTER_DISPLAY[level].label}
                    </button>
                  {/each}
                </div>
              </div>

              <div class="layers-section">
                <span class="drawer-group-heading">Camera Tilt</span>
                <div class="optics-row" role="group" aria-label="Camera tilt">
                  <button
                    type="button"
                    class="chip"
                    data-testid="oblique-pitch-btn"
                    aria-pressed={!viewportStore.cockpitLock &&
                      viewportStore.pitchDeg === OBLIQUE_CAMERA_PITCH_DEG}
                    title="Tilt map camera between flat 0-degree overhead and 35-degree oblique perspective"
                    onclick={() => {
                      viewportStore.toggleObliquePitch();
                      onSyncHash?.(viewportStore.toUrlHash());
                    }}
                  >
                    35° Tilt
                  </button>
                </div>
              </div>
            </div>
          {/if}
        {/if}

        <button
          bind:this={opticsToggleEl}
          type="button"
          class="chip"
          data-testid="optics-drawer-toggle"
          aria-expanded={opticsDrawerOpen}
          aria-controls="{instanceId}-optics-drawer"
          aria-pressed={viewportStore.opticsPreset !== "normal"}
          aria-keyshortcuts={viewportStore.characterShortcutsEnabled
            ? "O"
            : undefined}
          title={viewportStore.characterShortcutsEnabled
            ? "Open sensor optics presets, FLIR thermal ramps, contrast, gain, and fine declutter slider (O cycles presets)"
            : "Open sensor optics presets, FLIR thermal ramps, contrast, gain, and fine declutter slider"}
          onclick={() => {
            const next = !opticsDrawerOpen;
            opticsDrawerOpen = next;
            if (next) {
              layersDrawerOpen = false;
              whiteboardDrawerOpen = false;
              copilotDrawerOpen = false;
              missionDrawerOpen = false;
              missionDrawActive = false;
            }
          }}
          onkeydown={handleOpticsEscapeKeydown}
        >
          Optics: {OPTICS_PRESET_LABELS[
            viewportStore.opticsPreset
          ]}{viewportStore.characterShortcutsEnabled ? " [O]" : ""}
        </button>

        {#if !videoPrimary}
          <button
            bind:this={whiteboardToggleEl}
            type="button"
            class="chip"
            data-testid="whiteboard-drawer-toggle"
            aria-expanded={whiteboardDrawerOpen}
            aria-controls="{instanceId}-whiteboard-drawer"
            aria-pressed={whiteboardDrawerOpen || drawMode !== "select"}
            title="Open tactical map drawing, measurement, and shared annotations"
            onclick={() => {
              const next = !whiteboardDrawerOpen;
              whiteboardDrawerOpen = next;
              if (next) {
                layersDrawerOpen = false;
                opticsDrawerOpen = false;
                copilotDrawerOpen = false;
                missionDrawerOpen = false;
                missionDrawActive = false;
              }
            }}
            onkeydown={handleWhiteboardEscapeKeydown}
          >
            Draw{skgStore.annotations.length > 0
              ? ` (${skgStore.annotations.length})`
              : ""}
          </button>
          <button
            bind:this={copilotToggleEl}
            type="button"
            class="chip"
            data-testid="copilot-drawer-toggle"
            aria-expanded={copilotDrawerOpen}
            aria-controls="{instanceId}-copilot-drawer"
            aria-pressed={copilotDrawerOpen}
            title="Open tactical Copilot viewport query panel"
            onclick={() => {
              const next = !copilotDrawerOpen;
              copilotDrawerOpen = next;
              if (next) {
                layersDrawerOpen = false;
                opticsDrawerOpen = false;
                whiteboardDrawerOpen = false;
                missionDrawerOpen = false;
                missionDrawActive = false;
              }
            }}
            onkeydown={handleCopilotEscapeKeydown}
          >
            Copilot
          </button>
        {/if}
      </div>
    </div>

    {#if opticsDrawerOpen}
      <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
      <div
        bind:this={opticsDrawerEl}
        id="{instanceId}-optics-drawer"
        class="optics-drawer"
        data-testid="optics-drawer"
        role="region"
        aria-label="Sensor optics and LOD declutter controls"
        onfocusin={handleDrawerFocusIn}
        onkeydown={handleOpticsEscapeKeydown}
      >
        <div class="optics-drawer-head">
          <span class="optics-drawer-title">Camera &amp; Map Optics</span>
          <button
            type="button"
            class="chip"
            data-testid="optics-drawer-close"
            title="Close Sensor Optics panel (Escape)"
            onclick={closeOpticsDrawer}
          >
            Close
          </button>
        </div>

        <div class="optics-row" role="group" aria-label="Optics preset">
          {#each OPTICS_PRESETS as preset, idx (preset)}
            <button
              type="button"
              class="chip"
              data-testid={`optics-preset-${preset}`}
              aria-pressed={viewportStore.opticsPreset === preset}
              aria-keyshortcuts={viewportStore.characterShortcutsEnabled
                ? `Shift+${idx + 1}`
                : undefined}
              title={viewportStore.characterShortcutsEnabled
                ? `Apply ${OPTICS_PRESET_LABELS[preset]} sensor optics preset (Shift+${idx + 1})`
                : `Apply ${OPTICS_PRESET_LABELS[preset]} sensor optics preset`}
              onclick={() => {
                viewportStore.setOpticsPreset(preset);
                onSyncHash?.(viewportStore.toUrlHash());
              }}
            >
              {OPTICS_PRESET_LABELS[
                preset
              ]}{viewportStore.characterShortcutsEnabled
                ? ` [⇧${idx + 1}]`
                : ""}
            </button>
          {/each}
        </div>

        <div class="optics-row" role="group" aria-label="FLIR thermal ramp">
          <span class="optics-label">FLIR Ramp</span>
          {#each FLIR_RAMPS as ramp (ramp)}
            <button
              type="button"
              class="chip"
              data-testid={`flir-ramp-${ramp}`}
              disabled={viewportStore.opticsPreset !== "flir"}
              aria-pressed={viewportStore.flirRamp === ramp}
              title={`Select ${FLIR_RAMP_LABELS[ramp]} thermal color ramp`}
              onclick={() => {
                viewportStore.setFlirRamp(ramp);
                onSyncHash?.(viewportStore.toUrlHash());
              }}
            >
              {FLIR_RAMP_LABELS[ramp]}
            </button>
          {/each}
        </div>

        <label class="optics-slider-row" for="{instanceId}-optics-contrast">
          <span class="optics-label">Contrast</span>
          <input
            id="{instanceId}-optics-contrast"
            data-testid="optics-contrast-slider"
            type="range"
            min={OPTICS_CONTRAST_MIN}
            max={OPTICS_CONTRAST_MAX}
            step="0.05"
            value={viewportStore.opticsContrast}
            oninput={(ev) => {
              viewportStore.setOpticsContrast(
                Number((ev.currentTarget as HTMLInputElement).value),
              );
              onSyncHash?.(viewportStore.toUrlHash());
            }}
          />
          <span class="optics-value"
            >{viewportStore.opticsContrast.toFixed(2)}x</span
          >
        </label>

        <label class="optics-slider-row" for="{instanceId}-optics-gain">
          <span class="optics-label">Gain</span>
          <input
            id="{instanceId}-optics-gain"
            data-testid="optics-gain-slider"
            type="range"
            min={OPTICS_GAIN_MIN}
            max={OPTICS_GAIN_MAX}
            step="0.05"
            value={viewportStore.opticsGain}
            oninput={(ev) => {
              viewportStore.setOpticsGain(
                Number((ev.currentTarget as HTMLInputElement).value),
              );
              onSyncHash?.(viewportStore.toUrlHash());
            }}
          />
          <span class="optics-value"
            >{viewportStore.opticsGain.toFixed(2)}x</span
          >
        </label>

        <label class="optics-slider-row" for="{instanceId}-declutter-density">
          <span class="optics-label">Declutter</span>
          <input
            id="{instanceId}-declutter-density"
            data-testid="declutter-density-slider"
            type="range"
            min="0"
            max="100"
            step="1"
            value={viewportStore.declutterDensity}
            oninput={(ev) => {
              viewportStore.setDeclutterDensity(
                Number((ev.currentTarget as HTMLInputElement).value),
              );
              onSyncHash?.(viewportStore.toUrlHash());
            }}
          />
          <span class="optics-value">{viewportStore.declutterDensity}%</span>
        </label>
      </div>
    {/if}

    <WhiteboardTools
      open={whiteboardDrawerOpen && !videoPrimary}
      {drawMode}
      {draftPoints}
      annotations={skgStore.annotations}
      {originAnchored}
      {annotationClient}
      drawerId="{instanceId}-whiteboard-drawer"
      onSelectMode={(nextMode) => {
        if (nextMode !== drawMode) {
          drawMode = nextMode;
          draftPoints = [];
        }
      }}
      onClearDraft={() => {
        draftPoints = [];
      }}
      onFocusAnnotation={focusAnnotation}
      onClose={closeWhiteboardDrawer}
    />

    <CopilotPanel
      open={copilotDrawerOpen && !videoPrimary}
      drawerId="{instanceId}-copilot-drawer"
      {copilotClient}
      onClose={closeCopilotDrawer}
    />

    {#if actuationController}
      <MissionPlannerDrawer
        open={missionDrawerOpen && !videoPrimary}
        drawerId="{instanceId}-mission-drawer"
        selectedEntity={selectedMissionEntity}
        {telemetryStore}
        {skgStore}
        {actuationController}
        {controlClient}
        {freshnessContext}
        {originAnchored}
        drawActive={missionDrawActive}
        draftVertices={activeMissionDraftVertices}
        candidateWaypoints={activeMissionCandidate?.waypoints ?? []}
        candidateMeta={activeMissionCandidate?.meta ?? null}
        committedWaypoints={activeMissionCommitted?.waypoints ?? null}
        committedProgressAttributed={activeMissionProgressAttributed}
        committedReachedAttributed={activeMissionReachedAttributed}
        onToggleDraw={(next) => {
          missionDrawActive = next;
        }}
        onUndoDraftCorner={() => {
          if (activeMissionVkey === null) {
            return;
          }
          const prev = missionDraftByKey.get(activeMissionVkey) ?? [];
          if (prev.length <= 1) {
            missionDraftByKey.delete(activeMissionVkey);
          } else {
            missionDraftByKey.set(activeMissionVkey, prev.slice(0, -1));
          }
          missionCandidateByKey.delete(activeMissionVkey);
        }}
        onClearDraft={() => {
          if (activeMissionVkey !== null) {
            missionDraftByKey.delete(activeMissionVkey);
            missionCandidateByKey.delete(activeMissionVkey);
          }
          missionDrawActive = false;
        }}
        onStageCandidate={(waypoints, meta) => {
          if (activeMissionVkey === null) {
            return;
          }
          if (waypoints.length > 0 && meta !== null) {
            missionCandidateByKey.set(activeMissionVkey, { waypoints, meta });
          } else {
            missionCandidateByKey.delete(activeMissionVkey);
          }
        }}
        onCommittedUpdate={(
          vkey: string,
          waypoints: readonly MissionWaypoint[] | null,
          meta: MissionCommittedUpdateMeta,
        ) => {
          if (
            waypoints !== null &&
            waypoints.length > 0 &&
            typeof meta.commitAfter === "string"
          ) {
            const liveVeh =
              skgStore.vehicles.find((v) => resolveVehicleKey(v) === vkey) ??
              null;
            const nextEntry: MissionCommittedEntry = {
              waypoints,
              commitAfter: meta.commitAfter,
            };
            if (
              liveVeh !== null &&
              !liveVeh.poisoned &&
              evaluateCommittedMissionEntry(nextEntry, liveVeh).keepRoute
            ) {
              missionCommittedByKey.set(vkey, nextEntry);
            } else {
              missionCommittedByKey.delete(vkey);
            }
          } else {
            missionCommittedByKey.delete(vkey);
          }
          if (
            meta.kind === "upload" &&
            meta.submittedWaypoints !== undefined &&
            missionCandidateByKey.get(vkey)?.waypoints ===
              meta.submittedWaypoints
          ) {
            missionDraftByKey.delete(vkey);
            missionCandidateByKey.delete(vkey);
            if (activeMissionVkey === vkey && missionDrawActive) {
              missionDrawActive = false;
            }
          }
        }}
        onClose={closeMissionDrawer}
        {now}
      />
    {/if}
  </div>
</div>

<style>
  .tactical-viewport {
    position: relative;
    flex: 1 1 auto;
    width: 100%;
    height: 100%;
    min-height: 240px;
    overflow: hidden;
    background: var(--ui-surface-primary, #090d16);
    border: 1px solid var(--ui-border-subtle, #1e293b);
    border-radius: 6px;
  }

  .viewport-surface {
    position: absolute;
    inset: 0;
    z-index: 1;
    isolation: isolate;
  }

  .maplibre-host,
  .maplibre-host :global(.maplibregl-canvas-container),
  .maplibre-host :global(canvas) {
    position: absolute;
    inset: 0;
    width: 100%;
    height: 100%;
    display: block;
  }

  .maplibre-host[data-geo-visible="false"] {
    visibility: hidden;
    opacity: 0;
  }

  .surface-grid-canvas,
  .optics-surface-canvas,
  .surface-grid-labels-canvas,
  .safety-hud-canvas {
    position: absolute;
    inset: 0;
    width: 100%;
    height: 100%;
    display: block;
  }

  .optics-surface-canvas {
    z-index: 2;
    pointer-events: none;
  }

  .surface-grid-canvas[data-grid-layer="above-optics"],
  .surface-grid-labels-canvas {
    z-index: 3;
    pointer-events: none;
  }

  .safety-hud-canvas {
    z-index: 2;
    cursor: grab;
    touch-action: none;
  }

  .safety-hud-canvas.draw-cursor {
    cursor: crosshair;
  }

  .safety-hud-canvas.video-primary {
    cursor: default;
    pointer-events: none;
  }

  .safety-hud-canvas[data-hud-empty="true"]:not(:focus-visible) {
    opacity: 0;
  }

  .safety-hud-canvas:focus-visible {
    outline-offset: -2px;
  }

  .safety-hud-canvas:active,
  .safety-hud-canvas.is-panning {
    cursor: grabbing;
  }

  .safety-hud-canvas.draw-cursor:active:not(.is-panning) {
    cursor: crosshair;
  }

  .mixed-frame-notice,
  .terrain-clearance-pill {
    position: absolute;
    bottom: 8px;
    z-index: 3;
    padding: 3px 8px;
    background: var(--ui-surface-overlay, rgba(16, 23, 38, 0.94));
    border: 1px solid var(--ui-border-strong, #475569);
    border-radius: 4px;
    color: var(--ui-text-secondary, #cbd5e1);
    font-family: var(--ui-font-sans);
    font-size: var(--ui-type-meta, 12px);
    pointer-events: none;
  }

  .mixed-frame-notice {
    left: 8px;
  }

  .terrain-clearance-pill {
    right: 8px;
    font-family: var(--ui-font-mono);
    font-variant-numeric: tabular-nums;
  }

  .viewport-toolbar {
    position: absolute;
    top: 6px;
    left: 6px;
    right: 6px;
    z-index: 6;
    pointer-events: none;
  }

  .viewport-toolbar-row {
    display: flex;
    flex-wrap: nowrap;
    align-items: center;
    gap: 4px;
    max-width: 100%;
    overflow-x: auto;
    scrollbar-width: thin;
    pointer-events: auto;
  }

  .chip-group {
    display: inline-flex;
    flex-wrap: nowrap;
    flex-shrink: 0;
    gap: 4px;
    padding: 3px;
    background: var(--ui-surface-overlay, rgba(16, 23, 38, 0.94));
    border: 1px solid var(--ui-border-subtle, #243248);
    border-radius: 6px;
    pointer-events: auto;
  }

  .sr-only {
    position: absolute;
    width: 1px;
    height: 1px;
    padding: 0;
    margin: -1px;
    overflow: hidden;
    clip-path: inset(50%);
    white-space: nowrap;
    border: 0;
  }

  .chip {
    flex-shrink: 0;
    white-space: nowrap;
    border-radius: 5px;
    padding: 3px 7px;
    font-size: var(--ui-type-meta, 12px);
    font-family: var(--ui-font-sans);
    font-weight: 600;
    cursor: pointer;
  }

  .chip:not([aria-pressed]) {
    background: var(--ui-surface-elevated, #172033);
    color: var(--ui-text-primary, #f1f5f9);
    border: 1px solid var(--ui-border-strong, #475569);
  }

  .chip[aria-pressed="false"] {
    background: var(--ui-surface-inset, #0b111e);
    color: var(--ui-text-secondary, #cbd5e1);
    border: 1px solid var(--ui-border-strong, #475569);
  }

  .chip[aria-pressed="true"] {
    color: var(--ui-text-primary, #f1f5f9);
    background: var(--ui-interactive-bg, rgba(59, 130, 246, 0.22));
    border: 1px solid var(--ui-border-interactive, #3b82f6);
  }

  .chip:disabled {
    opacity: 0.45;
    cursor: not-allowed;
  }

  .layers-view-drawer {
    position: absolute;
    top: calc(100% + 4px);
    left: 0;
    z-index: 5;
    box-sizing: border-box;
    width: min(350px, calc(100% - 4px));
    max-height: max(
      48px,
      calc(
        var(--tactical-canvas-h, 240px) - var(--tactical-toolbar-bottom, 44px) -
          12px
      )
    );
    overflow-y: auto;
    overscroll-behavior: contain;
    display: flex;
    flex-direction: column;
    gap: 8px;
    padding: 8px 10px;
    background: var(--ui-surface-overlay, rgba(16, 23, 38, 0.96));
    border: 1px solid var(--ui-border-strong, #475569);
    border-radius: 6px;
    pointer-events: auto;
    font-family: var(--ui-font-sans);
    font-size: var(--ui-type-meta, 12px);
    color: var(--ui-text-primary, #f1f5f9);
  }

  .layers-section {
    display: flex;
    flex-direction: column;
    gap: 4px;
  }

  .drawer-group-heading {
    font-size: var(--ui-type-meta, 12px);
    font-weight: 700;
    color: var(--ui-text-secondary, #cbd5e1);
  }

  .optics-drawer {
    position: absolute;
    top: calc(100% + 4px);
    right: 0;
    z-index: 5;
    box-sizing: border-box;
    width: min(320px, calc(100% - 4px));
    max-height: max(
      48px,
      calc(
        var(--tactical-canvas-h, 240px) - var(--tactical-toolbar-bottom, 44px) -
          12px
      )
    );
    overflow-y: auto;
    overscroll-behavior: contain;
    display: flex;
    flex-direction: column;
    gap: 6px;
    padding: 8px 10px;
    background: var(--ui-surface-overlay, rgba(16, 23, 38, 0.96));
    border: 1px solid var(--ui-border-strong, #475569);
    border-radius: 6px;
    pointer-events: auto;
    font-family: var(--ui-font-sans);
    font-size: var(--ui-type-meta, 12px);
    color: var(--ui-text-primary, #f1f5f9);
  }

  .viewport-toolbar :global(.whiteboard-drawer),
  .viewport-toolbar :global(.copilot-drawer),
  .viewport-toolbar :global(.mission-drawer) {
    top: calc(100% + 4px);
    max-height: max(
      48px,
      calc(
        var(--tactical-canvas-h, 240px) - var(--tactical-toolbar-bottom, 44px) -
          12px
      )
    );
    overscroll-behavior: contain;
    box-sizing: border-box;
  }

  .tactical-viewport.has-floating-corridor .layers-view-drawer,
  .tactical-viewport.has-floating-corridor .optics-drawer,
  .tactical-viewport.has-floating-corridor
    .viewport-toolbar
    :global(.whiteboard-drawer),
  .tactical-viewport.has-floating-corridor
    .viewport-toolbar
    :global(.copilot-drawer),
  .tactical-viewport.has-floating-corridor
    .viewport-toolbar
    :global(.mission-drawer) {
    left: var(--drawer-safe-left, 0px);
    right: auto;
    width: min(
      350px,
      calc(100% - var(--drawer-safe-left, 0px) - var(--drawer-safe-right, 0px))
    );
  }

  @media (max-width: 480px) {
    .layers-view-drawer,
    .optics-drawer,
    .viewport-toolbar :global(.whiteboard-drawer),
    .viewport-toolbar :global(.copilot-drawer),
    .viewport-toolbar :global(.mission-drawer),
    .tactical-viewport.has-floating-corridor .layers-view-drawer,
    .tactical-viewport.has-floating-corridor .optics-drawer,
    .tactical-viewport.has-floating-corridor
      .viewport-toolbar
      :global(.whiteboard-drawer),
    .tactical-viewport.has-floating-corridor
      .viewport-toolbar
      :global(.copilot-drawer),
    .tactical-viewport.has-floating-corridor
      .viewport-toolbar
      :global(.mission-drawer) {
      left: 0;
      right: 0;
      width: 100%;
      max-height: max(
        48px,
        calc(
          var(--tactical-canvas-h, 240px) -
            var(--tactical-toolbar-bottom, 58px) - 12px
        )
      );
      overflow-y: auto;
    }
  }

  @media (max-width: 480px), (max-height: 540px) {
    .tactical-viewport .viewport-toolbar :global(.mission-drawer.draw-active),
    .tactical-viewport.has-floating-corridor
      .viewport-toolbar
      :global(.mission-drawer.draw-active) {
      padding-block: 6px;
      max-height: min(
        88px,
        max(
          56px,
          calc(
            (
                var(--tactical-canvas-h, 240px) -
                  var(--tactical-toolbar-bottom, 58px) - 12px
              ) *
              0.48
          )
        )
      );
    }

    .tactical-viewport
      .viewport-toolbar
      :global(.mission-drawer.draw-active.pause-pinned),
    .tactical-viewport.has-floating-corridor
      .viewport-toolbar
      :global(.mission-drawer.draw-active.pause-pinned) {
      max-height: min(
        134px,
        max(
          116px,
          calc(
            (
                var(--tactical-canvas-h, 240px) -
                  var(--tactical-toolbar-bottom, 58px) - 12px
              ) *
              0.56
          )
        )
      );
    }
  }

  .optics-drawer-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
  }

  .optics-drawer-title {
    font-size: var(--ui-type-body, 13px);
    font-weight: 700;
    color: var(--ui-text-primary, #f1f5f9);
  }

  .optics-row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 4px;
  }

  .optics-slider-row {
    display: grid;
    grid-template-columns: 68px 1fr 48px;
    align-items: center;
    gap: 6px;
  }

  .optics-label {
    color: var(--ui-text-secondary, #cbd5e1);
    font-size: var(--ui-type-meta, 12px);
  }

  .optics-value {
    text-align: right;
    font-family: var(--ui-font-mono);
    font-variant-numeric: tabular-nums;
    color: var(--ui-text-primary, #f1f5f9);
    font-size: var(--ui-type-meta, 12px);
  }
</style>
