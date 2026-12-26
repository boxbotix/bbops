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
  import CopilotPanel from "$lib/components/CopilotPanel.svelte";
  import WhiteboardTools, {
    type DrawToolMode,
  } from "$lib/components/WhiteboardTools.svelte";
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
    type ResolvedVehiclePose,
    buildVehicleCollisionIndex,
    evaluateVehicleFreshness,
    overlayLatestTelemetryTransition,
    resolveLiveVehiclePose,
  } from "$lib/hud/view-model";
  import {
    type AnnotationEntityState,
    type CopViewshedGeometry,
    type SkgStore,
    type VehicleEntityState,
    deadReckonExternalContact,
  } from "$lib/stores/skg.svelte";
  import type { TelemetryStore } from "$lib/stores/telemetry.svelte";
  import { telemetryLookupKey } from "$lib/uxs";
  import {
    COP_LAYERS,
    DECLUTTER_LEVELS,
    FLIR_RAMPS,
    OPTICS_PRESETS,
    type ViewportStore,
  } from "$lib/stores/viewport.svelte";
  import { UXS_DOMAIN_KINDS } from "$lib/uxs";
  import type { ViewportAdapter, WorldPoint } from "$lib/viewport/adapter";
  import {
    MapLibreAdapter,
    mountMapLibreSurface,
  } from "$lib/viewport/maplibre-adapter";
  import {
    COCKPIT_CAMERA_PITCH_DEG,
    DEFAULT_ZOOM_PX_PER_M,
    OBLIQUE_CAMERA_PITCH_DEG,
    type TerrainClearanceReading,
    WakeTrailBook,
    anchorSharedFrameOrigin,
    computeCrabAngleVectors,
    computeTerrainClearance,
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
    computeRangeAndBearing,
    planScreenSpaceOverlays,
  } from "$lib/viewport/reticle-lod";

  interface Props {
    telemetryStore: TelemetryStore;
    skgStore: SkgStore;
    viewportStore: ViewportStore;
    adapter?: ViewportAdapter;
    surfaceSlot?: Snippet;
    annotationClient?: AnnotationClient;
    copilotClient?: CopilotClient;
    now?: () => number;
    onSyncHash?: (hash: string) => void;
    onPickEntity?: (entityId: string | null) => void;
  }

  let {
    telemetryStore,
    skgStore,
    viewportStore,
    adapter = new MapLibreAdapter(),
    surfaceSlot,
    annotationClient,
    copilotClient,
    now = () => Date.now(),
    onSyncHash,
    onPickEntity,
  }: Props = $props();

  const instanceId = $props.id();

  let containerEl: HTMLDivElement | undefined = $state();
  let viewportSurfaceEl: HTMLDivElement | undefined = $state();
  let mapContainerEl: HTMLDivElement | undefined = $state();
  let surfaceCanvasEl: HTMLCanvasElement | undefined = $state();
  let opticsCanvasEl: HTMLCanvasElement | undefined = $state();
  let overlayCanvasEl: HTMLCanvasElement | undefined = $state();
  let toolbarEl: HTMLDivElement | undefined = $state();
  let opticsToggleEl: HTMLButtonElement | undefined = $state();
  let whiteboardToggleEl: HTMLButtonElement | undefined = $state();
  let copilotToggleEl: HTMLButtonElement | undefined = $state();
  let originAnchored = $state(false);
  let staleVehicleIdsCsv = $state("");
  let webglMapActive = $state(false);
  let opticsDrawerOpen = $state(false);
  let whiteboardDrawerOpen = $state(false);
  let copilotDrawerOpen = $state(false);
  let drawMode = $state<DrawToolMode>("select");
  let draftPoints = $state.raw<readonly GeoCoord[]>([]);
  let opticsOverlayActive = $state(false);
  let opticsSourceIsSurfaceCanvas = $state(false);
  let fullSurfaceVideoActive = $state(false);
  let opticsRendererStatus = $state<OpticsRendererStatus>("idle");
  let availableMapLayers = $state.raw<readonly string[]>([]);
  let activeClearance = $state.raw<TerrainClearanceReading | null>(null);
  let wheelSettleTimer: ReturnType<typeof setTimeout> | null = null;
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
  let lastPointerX = 0;
  let lastPointerY = 0;

  function resolveVehiclePose(
    v: VehicleEntityState,
    nowMs = now(),
  ): ResolvedVehiclePose {
    const lookupKey = telemetryLookupKey(v);
    return resolveLiveVehiclePose(v, {
      fast: telemetryStore.getKinematics(lookupKey),
      telemetryLink: telemetryStore.getLinkState(lookupKey),
      telemetryStatus: telemetryStore.status,
      telemetryLastDisconnectedAt: telemetryStore.lastDisconnectedAt,
      telemetryKinematicsSessionFresh:
        telemetryStore.hasCurrentSessionKinematics
          ? telemetryStore.hasCurrentSessionKinematics(lookupKey)
          : telemetryStore.hasCurrentSessionSample?.(lookupKey),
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
    for (const v of vehicles) {
      const pose = resolveVehiclePose(v, nowMs);
      poses.set(v.id, pose);
      if (pose.stale) {
        staleIds.push(v.id);
      }
    }
    const anchored = anchorSharedFrameOrigin(adapter, poses.values(), {
      sessionKey,
    });
    if (originAnchored !== anchored) {
      originAnchored = anchored;
    }
    const nextStaleCsv = staleIds.join(",");
    if (staleVehicleIdsCsv !== nextStaleCsv) {
      staleVehicleIdsCsv = nextStaleCsv;
    }
    return poses;
  }

  const hasWithheldContacts = $derived(
    !originAnchored &&
      skgStore.externalContacts.some((contact) => contact.location !== null),
  );

  const showGeographicMap = $derived(webglMapActive && originAnchored);
  const gridAboveOptics = $derived(
    showGeographicMap &&
      !opticsSourceIsSurfaceCanvas &&
      !fullSurfaceVideoActive,
  );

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
    void telemetryStore.status;
    void skgStore.status;
    void skgStore.externalContacts.length;
    void viewportStore.hashRevision;
    void viewportStore.cameraPose;
    void viewportStore.selectedEntityId;
    void viewportStore.tetheredEntityId;
    void viewportStore.chaseLock;
    void viewportStore.pitchDeg;
    void viewportStore.cockpitLock;
    const poses = reconcileSharedOriginAndStatuses(vehicles);
    applyTetherAndChase(vehicles, poses);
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

  function drawSurfaceGrid(
    ctx: CanvasRenderingContext2D,
    widthPx: number,
    heightPx: number,
  ): void {
    ctx.clearRect(0, 0, widthPx, heightPx);
    if (!showGeographicMap) {
      ctx.fillStyle = "#090d16";
      ctx.fillRect(0, 0, widthPx, heightPx);
    }

    if (!viewportStore.isLayerVisible("grid")) {
      return;
    }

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

    ctx.save();
    ctx.strokeStyle =
      showGeographicMap && opticsOverlayActive
        ? "rgba(148, 163, 184, 0.52)"
        : showGeographicMap
          ? "rgba(28, 36, 50, 0.72)"
          : "rgba(51, 65, 85, 0.45)";
    ctx.lineWidth = 1;
    ctx.font = "11px ui-monospace, SFMono-Regular, Menlo, monospace";
    ctx.fillStyle =
      showGeographicMap && opticsOverlayActive
        ? "rgba(148, 163, 184, 0.88)"
        : "rgba(148, 163, 184, 0.72)";

    for (
      let ringM = ringStepM;
      ringM * cam.zoomPxPerM < maxRadiusPx;
      ringM += ringStepM
    ) {
      const rPx = ringM * cam.zoomPxPerM;
      ctx.beginPath();
      ctx.arc(cx, cy, rPx, 0, Math.PI * 2);
      ctx.stroke();
      const labelPos = resolveRangeRingLabelPosition(
        cx,
        cy,
        rPx,
        widthPx,
        heightPx,
        toolbarBottomPx,
      );
      if (labelPos) {
        ctx.fillText(`${ringM}m`, labelPos.x, labelPos.y);
      }
    }

    // Cardinal North/East crosshair rotated by camera bearing.
    const northCourse = adapter.screenCourseRad(0);
    const eastCourse = adapter.screenCourseRad(Math.PI * 0.5);
    const axisLen = Math.min(widthPx, heightPx) * 0.46;

    ctx.strokeStyle =
      showGeographicMap && opticsOverlayActive
        ? "rgba(96, 165, 250, 0.55)"
        : webglMapActive
          ? "rgba(33, 56, 86, 0.72)"
          : "rgba(96, 165, 250, 0.28)";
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

    // North arrow marker on outer ring, kept below toolbar band.
    const nx = cx + Math.sin(northCourse) * (axisLen - 10);
    const rawNy = cy - Math.cos(northCourse) * (axisLen - 10);
    const ny = Math.max(toolbarBottomPx + 14, rawNy);
    ctx.fillStyle = "#60a5fa";
    ctx.font = "bold 12px ui-monospace, SFMono-Regular, Menlo, monospace";
    ctx.textAlign = "center";
    ctx.textBaseline = "middle";
    ctx.fillText("N", nx, ny);
    ctx.restore();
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
  ): void {
    ctx.save();
    if (showBox) {
      ctx.strokeStyle = isSelected ? "#f8fafc" : boxStrokeHex;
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
      ctx.strokeStyle = "#38bdf8";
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

    // Reference NED for screen-space range/bearing callouts (tethered/selected ownship else camera center).
    let refNed: [number, number] = [cam.centerNed[0], cam.centerNed[1]];
    const refEntityId =
      viewportStore.tetheredEntityId ?? viewportStore.selectedEntityId;
    if (refEntityId) {
      const refPose = poses.get(refEntityId);
      if (refPose?.hasLocalPos) {
        refNed = [refPose.ned[0], refPose.ned[1]];
      }
    }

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

    // Pre-project visible contacts & vehicles to build one priority-ordered LOD/AABB plan.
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
        });
      }
    }

    if (showVehicles) {
      const hasLiveSkgSession =
        skgStore.status !== "disconnected" ||
        skgStore.lastSyncedRevision !== null;
      const safetyEvents =
        telemetryStore.safetyEventsSnapshot?.() ?? telemetryStore.events;
      const canvasCollisionIndex = buildVehicleCollisionIndex(
        skgStore.entities.values(),
        (sysid) => telemetryStore.getVehicleKeysForSysId?.(sysid),
      );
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
            ctx2d.font = "600 11px ui-monospace, SFMono-Regular, monospace";
            ctx2d.fillStyle = palette.labelHex;
            ctx2d.fillText(parts.join(" · "), labelAnchor.x, labelAnchor.y);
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
      );

      if (plan.showCallout) {
        const labelX = proj.x + plan.boxHalfPx + 5;
        ctx.fillStyle = isStale ? "#94a3b8" : "#cbd5e1";
        ctx.font = "11px ui-monospace, SFMono-Regular, Menlo, monospace";
        ctx.fillText(label, labelX, proj.y - 2);
        if (plan.showSecondaryLine || isSelected) {
          ctx.fillStyle = "#94a3b8";
          ctx.fillText(plan.rangeBearingLabel, labelX, proj.y + 11);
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
        ctx.strokeStyle = "#94a3b8";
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
      );

      if (plan.showCallout) {
        const labelX = proj.x + plan.boxHalfPx + 5;
        ctx.save();
        ctx.fillStyle = snap.stale ? "#cbd5e1" : "#e2e8f0";
        ctx.font = "11px ui-monospace, SFMono-Regular, Menlo, monospace";
        ctx.fillText(callsign, labelX, proj.y - 4);
        ctx.fillStyle = "#94a3b8";
        if (plan.showSecondaryLine) {
          ctx.fillText(telemetryLine, labelX, proj.y + 10);
          ctx.fillText(plan.rangeBearingLabel, labelX, proj.y + 23);
        } else {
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

    adapter.setViewportSize(widthPx, heightPx);

    for (const canvas of [surfaceCanvasEl, overlayCanvasEl]) {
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

  onMount(() => {
    resizeCanvases();
    const observer =
      typeof ResizeObserver !== "undefined" && containerEl
        ? new ResizeObserver(() => resizeCanvases())
        : null;
    if (observer && containerEl) {
      observer.observe(containerEl);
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
    let overlayDirty = false;
    let rafId = 0;
    const opticsCrossfade = new OpticsCrossfadeMachine({
      initialPreset: viewportStore.opticsPreset,
      initialRamp: viewportStore.flirRamp,
    });
    const opticsRenderer = opticsCanvasEl
      ? new OpticsSurfaceRenderer(opticsCanvasEl)
      : null;

    const renderTick = (rafTimestampMs = now()): void => {
      const tickNowMs = now();
      const vehicles = skgStore.vehicles;
      const poses = reconcileSharedOriginAndStatuses(vehicles, tickNowMs);
      applyTetherAndChase(vehicles, poses);
      if (surfaceCanvasEl && overlayCanvasEl) {
        const { widthPx, heightPx } = adapter.getViewportSize();
        const dpr = Math.max(1, window.devicePixelRatio || 1);

        const hasSurfaceDraw =
          !showGeographicMap || viewportStore.isLayerVisible("grid");
        if (hasSurfaceDraw) {
          const surfaceCtx = get2dContext(surfaceCanvasEl);
          if (surfaceCtx) {
            if (!surfaceDirty) {
              surfaceCtx.setTransform?.(dpr, 0, 0, dpr, 0, 0);
              surfaceDirty = true;
            }
            drawSurfaceGrid(surfaceCtx, widthPx, heightPx);
          }
        } else if (surfaceDirty) {
          surfaceDirty = false;
          get2dContext(surfaceCanvasEl)?.clearRect(0, 0, widthPx, heightPx);
          // Reset HTMLCanvasElement backing store once on transition to empty so
          // headless Linux SwiftShader discards cached CanvasResourceProvider snapshots.
          surfaceCanvasEl.width = surfaceCanvasEl.width;
        }

        const liveSlotVideo = measureSlotVideoState();
        const nextFullVideo = Boolean(liveSlotVideo?.coversFullSurface);
        if (fullSurfaceVideoActive !== nextFullVideo) {
          fullSurfaceVideoActive = nextFullVideo;
        }

        if (opticsRenderer) {
          opticsCrossfade.setTarget(
            viewportStore.opticsPreset,
            viewportStore.flirRamp,
            rafTimestampMs,
          );
          const opticsFrame = opticsCrossfade.step(rafTimestampMs);
          const opticsInputs = opticsFrame.active
            ? resolveOpticsInputs()
            : {
                source: null,
                backdropSource: null,
                videoBox: null,
                coversFullSurface: false,
              };
          const nextSourceIsSurfaceCanvas =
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
        const hasOverlayDraw =
          viewportStore.isLayerVisible("contacts") ||
          viewportStore.isLayerVisible("vehicles") ||
          hasAnnotationDraw;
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
          if (overlayDirty) {
            overlayDirty = false;
            get2dContext(overlayCanvasEl)?.clearRect(0, 0, widthPx, heightPx);
            overlayCanvasEl.width = overlayCanvasEl.width;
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
    if (ev.button !== 0 || !overlayCanvasEl) {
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
    if (!isDragging) {
      return;
    }
    const dx = ev.clientX - lastPointerX;
    const dy = ev.clientY - lastPointerY;
    if (!dragMoved) {
      if (Math.hypot(dx, dy) <= 3) {
        return;
      }
      dragMoved = true;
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

  function handlePointerUp(ev: PointerEvent): void {
    if (!isDragging || !overlayCanvasEl) {
      return;
    }
    isDragging = false;
    overlayCanvasEl.releasePointerCapture?.(ev.pointerId);
    if (dragMoved) {
      syncSettledCameraPose();
      return;
    }
    const rect = overlayCanvasEl.getBoundingClientRect();
    const localX = ev.clientX - rect.left;
    const localY = ev.clientY - rect.top;
    if (drawMode !== "select") {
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
    if (!overlayCanvasEl) {
      return;
    }
    const rect = overlayCanvasEl.getBoundingClientRect();
    const hitId = findHitEntity(ev.clientX - rect.left, ev.clientY - rect.top);
    if (hitId) {
      viewportStore.selectEntity(hitId);
      viewportStore.tetherEntity(hitId);
      onPickEntity?.(hitId);
      onSyncHash?.(viewportStore.toUrlHash());
    }
  }

  function handleWheel(ev: WheelEvent): void {
    ev.preventDefault();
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

  function closeOpticsDrawer(): void {
    opticsDrawerOpen = false;
    opticsToggleEl?.focus({ preventScroll: true });
  }

  function closeWhiteboardDrawer(): void {
    whiteboardDrawerOpen = false;
    drawMode = "select";
    draftPoints = [];
    whiteboardToggleEl?.focus({ preventScroll: true });
  }

  function closeCopilotDrawer(): void {
    copilotDrawerOpen = false;
    copilotToggleEl?.focus({ preventScroll: true });
  }

  function focusAnnotation(ann: AnnotationEntityState): void {
    if (!ann.location) {
      return;
    }
    viewportStore.tetherEntity(null);
    viewportStore.setCameraPose({
      latDeg: ann.location.latitude,
      lonDeg: ann.location.longitude,
      zoomPxPerM: viewportStore.cameraPose?.zoomPxPerM ?? DEFAULT_ZOOM_PX_PER_M,
      bearingDeg: viewportStore.cameraPose?.bearingDeg ?? 0,
    });
    onSyncHash?.(viewportStore.toUrlHash());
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
</script>

<div
  class="tactical-viewport"
  bind:this={containerEl}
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
  </div>

  <canvas
    bind:this={overlayCanvasEl}
    class="safety-hud-canvas"
    data-layer="safety-hud-overlay"
    data-hud-empty={!viewportStore.isLayerVisible("contacts") &&
    !viewportStore.isLayerVisible("vehicles") &&
    !(
      viewportStore.isLayerVisible("annotations") &&
      skgStore.annotations.length > 0
    ) &&
    !(drawMode !== "select" && draftPoints.length > 0)
      ? "true"
      : "false"}
    tabindex="-1"
    aria-label="Multi-domain tactical COP canvas"
    onpointerdown={handlePointerDown}
    onpointermove={handlePointerMove}
    onpointerup={handlePointerUp}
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

  {#if activeClearance !== null}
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
  >
    <div class="chip-group" role="group" aria-label="UXS domain filter">
      {#each UXS_DOMAIN_KINDS as domain (domain)}
        <button
          type="button"
          class="chip"
          aria-pressed={viewportStore.isDomainVisible(domain)}
          onclick={() => toggleDomain(domain)}
        >
          {domain}
        </button>
      {/each}
    </div>

    <div class="chip-group" role="group" aria-label="Tactical layers">
      {#each COP_LAYERS as layer (layer)}
        <button
          type="button"
          class="chip"
          aria-pressed={viewportStore.isLayerVisible(layer)}
          onclick={() => {
            viewportStore.toggleLayer(layer);
            onSyncHash?.(viewportStore.toUrlHash());
          }}
        >
          {layer}
        </button>
      {/each}
    </div>

    {#if availableMapLayers.length > 1}
      <div
        class="chip-group"
        role="group"
        data-testid="map-layers-group"
        aria-label="Basemap and OGC layers"
      >
        {#each availableMapLayers as mapLayerId (mapLayerId)}
          <button
            type="button"
            class="chip"
            aria-pressed={viewportStore.isMapLayerVisible(mapLayerId)}
            onclick={() => {
              viewportStore.toggleMapLayer(mapLayerId, availableMapLayers);
              onSyncHash?.(viewportStore.toUrlHash());
            }}
          >
            {mapLayerId}
          </button>
        {/each}
      </div>
    {/if}

    <div class="chip-group">
      <div class="sub-group" role="group" aria-label="Camera tracking">
        <button
          type="button"
          class="chip"
          aria-pressed={viewportStore.tetheredEntityId !== null}
          aria-keyshortcuts={viewportStore.characterShortcutsEnabled
            ? "T"
            : undefined}
          disabled={viewportStore.selectedEntityId === null &&
            viewportStore.tetheredEntityId === null}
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
          data-testid="oblique-pitch-btn"
          aria-label="Oblique 35 degree tilt"
          aria-pressed={!viewportStore.cockpitLock &&
            viewportStore.pitchDeg === OBLIQUE_CAMERA_PITCH_DEG}
          onclick={() => {
            viewportStore.toggleObliquePitch();
            onSyncHash?.(viewportStore.toUrlHash());
          }}
        >
          35°
        </button>
        <button
          type="button"
          class="chip"
          data-testid="north-up-btn"
          aria-label="North-Up reset"
          onclick={() => {
            viewportStore.resetNorthUp();
            onSyncHash?.(viewportStore.toUrlHash());
          }}
        >
          North-Up
        </button>
      </div>
      <div
        class="sub-group"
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
            aria-pressed={viewportStore.declutter === level}
            title={`HUD declutter: ${level}`}
            onclick={() => {
              viewportStore.setDeclutter(level);
              onSyncHash?.(viewportStore.toUrlHash());
            }}
          >
            {level}
          </button>
        {/each}
      </div>
      <div class="sub-group optics-group">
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
          onclick={() => {
            const next = !opticsDrawerOpen;
            opticsDrawerOpen = next;
            if (next) {
              whiteboardDrawerOpen = false;
              copilotDrawerOpen = false;
            }
          }}
          onkeydown={handleOpticsEscapeKeydown}
        >
          Optics: {OPTICS_PRESET_LABELS[
            viewportStore.opticsPreset
          ]}{viewportStore.characterShortcutsEnabled ? " [O]" : ""}
        </button>
        <button
          bind:this={whiteboardToggleEl}
          type="button"
          class="chip"
          data-testid="whiteboard-drawer-toggle"
          aria-expanded={whiteboardDrawerOpen}
          aria-controls="{instanceId}-whiteboard-drawer"
          aria-pressed={whiteboardDrawerOpen || drawMode !== "select"}
          onclick={() => {
            const next = !whiteboardDrawerOpen;
            whiteboardDrawerOpen = next;
            if (next) {
              opticsDrawerOpen = false;
              copilotDrawerOpen = false;
            } else {
              drawMode = "select";
              draftPoints = [];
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
          onclick={() => {
            const next = !copilotDrawerOpen;
            copilotDrawerOpen = next;
            if (next) {
              opticsDrawerOpen = false;
              whiteboardDrawerOpen = false;
            }
          }}
          onkeydown={handleCopilotEscapeKeydown}
        >
          Copilot
        </button>
      </div>
    </div>

    {#if opticsDrawerOpen}
      <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
      <div
        id="{instanceId}-optics-drawer"
        class="optics-drawer"
        data-testid="optics-drawer"
        role="region"
        aria-label="Sensor optics and LOD declutter controls"
        onkeydown={handleOpticsEscapeKeydown}
      >
        <div class="optics-drawer-head">
          <span class="optics-drawer-title">SENSOR OPTICS &amp; LOD</span>
          <button
            type="button"
            class="chip"
            data-testid="optics-drawer-close"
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
      open={whiteboardDrawerOpen}
      {drawMode}
      {draftPoints}
      annotations={skgStore.annotations}
      {originAnchored}
      {annotationClient}
      drawerId="{instanceId}-whiteboard-drawer"
      onSelectMode={(nextMode) => {
        drawMode = nextMode;
        draftPoints = [];
      }}
      onClearDraft={() => {
        draftPoints = [];
      }}
      onFocusAnnotation={focusAnnotation}
      onClose={closeWhiteboardDrawer}
    />

    <CopilotPanel
      open={copilotDrawerOpen}
      drawerId="{instanceId}-copilot-drawer"
      {copilotClient}
      onClose={closeCopilotDrawer}
    />
  </div>
</div>

<style>
  .tactical-viewport {
    position: relative;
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

  .surface-grid-canvas[data-grid-layer="above-optics"] {
    z-index: 3;
    pointer-events: none;
  }

  .safety-hud-canvas {
    z-index: 2;
    cursor: grab;
    touch-action: none;
  }

  .safety-hud-canvas[data-hud-empty="true"]:not(:focus-visible) {
    opacity: 0;
  }

  .safety-hud-canvas:focus-visible {
    outline-offset: -2px;
  }

  .safety-hud-canvas:active {
    cursor: grabbing;
  }

  .mixed-frame-notice,
  .terrain-clearance-pill {
    position: absolute;
    bottom: 8px;
    z-index: 3;
    padding: 3px 8px;
    background: var(--ui-surface-overlay, rgba(16, 23, 38, 0.9));
    border: 1px solid var(--ui-border-strong, #334155);
    border-radius: 4px;
    color: var(--ui-text-secondary, #94a3b8);
    font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
    font-size: 11px;
    pointer-events: none;
  }

  .mixed-frame-notice {
    left: 8px;
  }

  .terrain-clearance-pill {
    right: 8px;
  }

  .viewport-toolbar {
    position: absolute;
    top: 8px;
    left: 8px;
    right: 8px;
    z-index: 3;
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
    pointer-events: none;
  }

  .chip-group {
    display: inline-flex;
    flex-wrap: wrap;
    gap: 4px;
    padding: 4px;
    background: var(--ui-surface-overlay, rgba(16, 23, 38, 0.88));
    border: 1px solid var(--ui-border-subtle, #1e293b);
    border-radius: 6px;
    pointer-events: auto;
  }

  .sub-group {
    display: inline-flex;
    flex-wrap: wrap;
    gap: 4px;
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
    background: transparent;
    color: var(--ui-text-secondary, #94a3b8);
    border: 1px solid transparent;
    border-radius: 4px;
    padding: 2px 7px;
    font-size: 11px;
    font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
    cursor: pointer;
  }

  .chip[aria-pressed="true"] {
    color: var(--ui-text-primary, #e2e8f0);
    background: rgba(59, 130, 246, 0.22);
    border-color: var(--ui-border-interactive, #3b82f6);
  }

  .chip:disabled {
    opacity: 0.4;
    cursor: not-allowed;
  }

  .optics-drawer {
    position: absolute;
    top: calc(100% + 6px);
    right: 0;
    z-index: 5;
    width: min(320px, calc(100% - 8px));
    display: flex;
    flex-direction: column;
    gap: 6px;
    padding: 8px 10px;
    background: var(--ui-surface-overlay, rgba(16, 23, 38, 0.94));
    border: 1px solid var(--ui-border-strong, #334155);
    border-radius: 6px;
    pointer-events: auto;
    font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
    font-size: 11px;
    color: var(--ui-text-primary, #e2e8f0);
  }

  .optics-drawer-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
  }

  .optics-drawer-title {
    font-size: 10px;
    font-weight: 700;
    letter-spacing: 0.04em;
    color: var(--ui-text-secondary, #94a3b8);
  }

  .optics-row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 4px;
  }

  .optics-slider-row {
    display: grid;
    grid-template-columns: 64px 1fr 44px;
    align-items: center;
    gap: 6px;
  }

  .optics-label {
    color: var(--ui-text-secondary, #94a3b8);
    font-size: 10px;
  }

  .optics-value {
    text-align: right;
    color: var(--ui-text-primary, #e2e8f0);
    font-size: 10px;
  }
</style>
