<!--
  SPDX-License-Identifier: MIT
  Copyright (c) 2026 boxbotix
-->
<script lang="ts">
  import { untrack } from "svelte";
  import { SvelteMap, SvelteSet } from "svelte/reactivity";
  import {
    type ActuationController,
    COMMIT_UNKNOWN_BANNER_TEXT,
    type ControlClient,
    type DiscreteCommandAction,
    createControlClient,
    isDefinitelyNonMutatingMissionRefusal,
    resolveCommandRecordEndpoint,
    resolveLiveActuationSafety,
    validateMissionClearResponse,
    validateMissionUploadResponse,
  } from "$lib/control/actuation.svelte";
  import type { GeoCoord } from "$lib/director/annotations";
  import {
    FLEET_FRESHNESS_TICK_MS,
    type FleetFreshnessContext,
    HUD_READOUT_THROTTLE_MS,
    doesVehicleCollide,
    formatVehicleTargetTag,
    shouldRefreshHudReadout,
  } from "$lib/hud/view-model";
  import {
    buildStoreVehicleCollisionIndex,
    resolveStoreVehiclePose,
  } from "$lib/hud/store-bindings";
  import {
    type MissionClosingTrackerState,
    evaluateMissionProgress,
  } from "$lib/mission/progress";
  import {
    type MissionWaypoint,
    generateConvexLawnmower,
  } from "$lib/mission/survey";
  import {
    type CopEntityState,
    type SkgStore,
    type VehicleEntityState,
    isCommandableVehicle,
    isExternalContactEntity,
    isVehicleEntity,
  } from "$lib/stores/skg.svelte";
  import type { TelemetryStore } from "$lib/stores/telemetry.svelte";
  import {
    type UxsMissionState,
    formatVehicleKey,
    isEndpointVehicleKey,
    resolveVehicleKey,
    telemetryLookupKey,
  } from "$lib/uxs";

  export interface MissionCandidateMeta {
    readonly trackCount: number;
    readonly includesBoundaryCircuit: boolean;
    readonly spacingM: number;
    readonly headingDeg: number;
  }

  export interface MissionCommittedUpdateMeta {
    readonly kind: "upload" | "clear" | "indeterminate";
    readonly count: number;
    readonly commitAfter?: string;
  }

  interface Props {
    open: boolean;
    drawerId: string;
    selectedEntity: CopEntityState | null;
    telemetryStore: TelemetryStore;
    skgStore: SkgStore;
    actuationController: ActuationController;
    controlClient?: ControlClient;
    freshnessContext?: FleetFreshnessContext;
    originAnchored: boolean;
    drawActive: boolean;
    draftVertices: readonly GeoCoord[];
    candidateWaypoints: readonly MissionWaypoint[];
    candidateMeta: MissionCandidateMeta | null;
    committedWaypoints: readonly MissionWaypoint[] | null;
    committedProgressAttributed?: boolean;
    committedReachedAttributed?: boolean;
    onToggleDraw: (next: boolean) => void;
    onClearDraft: () => void;
    onStageCandidate: (
      waypoints: readonly MissionWaypoint[],
      meta: MissionCandidateMeta | null,
    ) => void;
    onCommittedUpdate: (
      vkey: string,
      waypoints: readonly MissionWaypoint[] | null,
      meta: MissionCommittedUpdateMeta,
    ) => void;
    onClose: () => void;
    now?: () => number;
  }

  let {
    open,
    drawerId,
    selectedEntity,
    telemetryStore,
    skgStore,
    actuationController,
    controlClient,
    freshnessContext,
    originAnchored,
    drawActive,
    draftVertices,
    candidateWaypoints,
    candidateMeta,
    committedWaypoints,
    committedProgressAttributed = true,
    committedReachedAttributed = committedProgressAttributed,
    onToggleDraw,
    onClearDraft,
    onStageCandidate,
    onCommittedUpdate,
    onClose,
    now,
  }: Props = $props();

  const sampleNowMs = (): number =>
    now !== undefined ? now() : (freshnessContext?.nowMs ?? Date.now());

  const resolvedClient = $derived(controlClient ?? createControlClient());

  const DEFAULT_SPACING_INPUT = "10";
  const DEFAULT_HEADING_INPUT = "0";

  let nextTransferToken = 1;
  const activeTransferByKey = new SvelteMap<
    string,
    { readonly token: number; readonly kind: "upload" | "clear" }
  >();
  const surveyParamsByKey = new SvelteMap<
    string,
    { readonly spacingInput: string; readonly headingInput: string }
  >();
  const errorByKey = new SvelteMap<string, string | null>();
  const transferNoticeByKey = new SvelteMap<string, string | null>();
  // Non-reactive per-vehicle active-leg closing baselines so 20 Hz WS #1
  // kinematics track closest approach while closed without DOM $state churn.
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const closingTrackerByKey = new Map<string, MissionClosingTrackerState>();

  interface DrawerProgressView {
    readonly distanceText: string;
    readonly etaText: string;
    readonly warningMessage: string | null;
  }

  let progressView = $state<DrawerProgressView>({
    distanceText: "—",
    etaText: "—",
    warningMessage: null,
  });
  let lastProgressRefreshMs: number | null = null;
  let lastProgressDiscreteKey = "";

  $effect(() => {
    const liveKeys = new SvelteSet<string>();
    for (const v of skgStore.vehicles) {
      liveKeys.add(resolveVehicleKey(v));
    }
    for (const key of activeTransferByKey.keys()) {
      if (!liveKeys.has(key)) {
        activeTransferByKey.delete(key);
      }
    }
    for (const key of surveyParamsByKey.keys()) {
      if (!liveKeys.has(key)) {
        surveyParamsByKey.delete(key);
      }
    }
    for (const key of errorByKey.keys()) {
      if (!liveKeys.has(key)) {
        errorByKey.delete(key);
      }
    }
    for (const key of transferNoticeByKey.keys()) {
      if (!liveKeys.has(key)) {
        transferNoticeByKey.delete(key);
      }
    }
    for (const key of closingTrackerByKey.keys()) {
      if (!liveKeys.has(key)) {
        closingTrackerByKey.delete(key);
      }
    }
  });

  const commandableVehicle = $derived<VehicleEntityState | null>(
    isCommandableVehicle(selectedEntity) ? selectedEntity : null,
  );
  const isPoisonedVehicle = $derived(
    Boolean(
      selectedEntity !== null &&
      ((isVehicleEntity(selectedEntity) && selectedEntity.poisoned) ||
        selectedEntity.poisoned),
    ),
  );
  const isExternalContact = $derived(isExternalContactEntity(selectedEntity));

  const collisionIndex = $derived(
    freshnessContext?.collisionIndex ??
      buildStoreVehicleCollisionIndex(skgStore, telemetryStore),
  );

  const activeVkey = $derived(
    commandableVehicle ? resolveVehicleKey(commandableVehicle) : null,
  );

  const targetLabel = $derived(
    commandableVehicle
      ? formatVehicleTargetTag(commandableVehicle, collisionIndex)
      : null,
  );

  const liveSafety = $derived(
    commandableVehicle
      ? resolveLiveActuationSafety(
          commandableVehicle,
          telemetryStore,
          skgStore,
          freshnessContext,
          sampleNowMs(),
        )
      : null,
  );

  const is2DSupportedDomain = $derived(
    commandableVehicle !== null &&
      (commandableVehicle.domain === "rover" ||
        commandableVehicle.domain === "surface-boat"),
  );
  const effectiveLinkTier = $derived(
    liveSafety?.linkTier ?? commandableVehicle?.linkTier ?? null,
  );
  const isSitlLocal = $derived(effectiveLinkTier === "sitl-local");
  const isMissionEligible = $derived(is2DSupportedDomain && isSitlLocal);

  // Require originAnchored strictly for Draw Area vertex placement; losing
  // originAnchored MUST NEVER disable Pause, Start, Resume, or Clear.
  const canDrawArea = $derived(isMissionEligible && originAnchored);

  $effect(() => {
    if (drawActive && !canDrawArea) {
      onToggleDraw(false);
    }
  });

  const missionProgress = $derived(commandableVehicle?.mission ?? null);

  function formatMissionStateLabel(
    state: UxsMissionState | undefined,
    hasMission: boolean,
  ): string {
    if (!hasMission || !state || state === "unknown") {
      return "Awaiting telemetry";
    }
    switch (state) {
      case "no-mission":
        return "No Plan";
      case "not-started":
        return "Ready";
      case "active":
        return "Active";
      case "paused":
        return "Paused";
      case "complete":
        return "Complete";
    }
  }

  const missionStateLabel = $derived(
    formatMissionStateLabel(
      missionProgress?.state,
      missionProgress?.hasMission ?? false,
    ),
  );

  const missionWaypointLabel = $derived.by(() => {
    if (
      !missionProgress?.hasMission ||
      missionProgress.state === "no-mission" ||
      missionProgress.total <= 0 ||
      missionProgress.total > 128
    ) {
      return "—";
    }
    const displaySeq = Math.min(missionProgress.seq + 1, missionProgress.total);
    return `WP ${displaySeq} / ${missionProgress.total}`;
  });

  const missionReachedLabel = $derived.by(() => {
    if (
      (committedWaypoints !== null && !committedReachedAttributed) ||
      !missionProgress?.hasMissionReached ||
      missionProgress.reachedSeq < 0
    ) {
      return "None";
    }
    return `WP ${missionProgress.reachedSeq + 1}`;
  });

  function syncMissionProgress(forceImmediate: boolean): void {
    untrack(() => {
      const vehicle = commandableVehicle;
      const vkey = activeVkey;
      const nowMs = sampleNowMs();
      if (!vehicle || vkey === null) {
        lastProgressRefreshMs = null;
        lastProgressDiscreteKey = "";
        if (
          progressView.distanceText !== "—" ||
          progressView.etaText !== "—" ||
          progressView.warningMessage !== null
        ) {
          progressView = {
            distanceText: "—",
            etaText: "—",
            warningMessage: null,
          };
        }
        return;
      }

      const lookupKey = telemetryLookupKey(vehicle);
      const fastKin = telemetryStore.getKinematics(lookupKey);
      const safety = resolveLiveActuationSafety(
        vehicle,
        telemetryStore,
        skgStore,
        freshnessContext,
        nowMs,
      );
      const pose = safety.linkLost
        ? null
        : resolveStoreVehiclePose(vehicle, telemetryStore, {
            skgStatus: skgStore.status,
            freshnessContext,
            nowMs,
          });
      const rawSkgPoseIso =
        vehicle.poseObservedAt !== undefined
          ? vehicle.poseObservedAt
          : vehicle.observedAt;
      const skgPoseRefMs = rawSkgPoseIso
        ? Date.parse(rawSkgPoseIso)
        : Number.NaN;
      const skgPoseReceiptMs =
        vehicle.poseIngestedAtMs !== undefined
          ? vehicle.poseIngestedAtMs
          : (vehicle.ingestedAtMs ?? null);

      const evalRes = evaluateMissionProgress(
        {
          vehicleKey: vkey,
          mission: vehicle.mission,
          committedWaypoints,
          committedProgressAttributed,
          vehicleFresh: safety.fresh && !safety.linkLost,
          pose,
          nowMs,
          poseObservationRefMs:
            pose?.source === "ws1"
              ? (fastKin?.timestamp ?? null)
              : Number.isFinite(skgPoseRefMs)
                ? skgPoseRefMs
                : null,
          poseReceiptMs:
            pose?.source === "ws1"
              ? (fastKin?.receivedAtMs ?? null)
              : (skgPoseReceiptMs ?? null),
          localPosReceiptMs:
            pose?.source === "ws1"
              ? (fastKin?.local_pos_received_at_ms ?? null)
              : (vehicle.localPosIngestedAtMs ?? null),
          skgIngestedLive: vehicle.poseIngestedLive === true,
        },
        closingTrackerByKey.get(vkey) ?? null,
      );

      if (evalRes.nextTracker !== null) {
        closingTrackerByKey.set(vkey, evalRes.nextTracker);
      } else {
        closingTrackerByKey.delete(vkey);
      }

      if (!open) {
        return;
      }

      const warningMsg = evalRes.nonClosingWarning?.message ?? null;
      const discreteKey = `${vkey}|${vehicle.mission?.hasMission ?? false}|${vehicle.mission?.state ?? ""}|${vehicle.mission?.seq ?? -1}|${vehicle.mission?.total ?? 0}|${committedProgressAttributed}|${committedWaypoints !== null}|${evalRes.distanceText === "unknown"}|${evalRes.etaText === "unknown"}|${warningMsg !== null}`;
      const shouldForce =
        forceImmediate || discreteKey !== lastProgressDiscreteKey;

      if (
        shouldRefreshHudReadout(
          lastProgressRefreshMs,
          nowMs,
          shouldForce,
          HUD_READOUT_THROTTLE_MS,
        )
      ) {
        lastProgressDiscreteKey = discreteKey;
        lastProgressRefreshMs = nowMs;
        if (
          progressView.distanceText !== evalRes.distanceText ||
          progressView.etaText !== evalRes.etaText ||
          progressView.warningMessage !== warningMsg
        ) {
          progressView = {
            distanceText: evalRes.distanceText,
            etaText: evalRes.etaText,
            warningMessage: warningMsg,
          };
        }
      }
    });
  }

  $effect(() => {
    void open;
    void commandableVehicle;
    void activeVkey;
    void missionProgress;
    void committedWaypoints;
    void committedProgressAttributed;
    void freshnessContext?.nowMs;
    void telemetryStore.status;
    void skgStore.status;
    void skgStore.synced;
    void liveSafety?.fresh;
    void liveSafety?.linkLost;
    syncMissionProgress(true);
  });

  $effect(() => {
    const vehicle = commandableVehicle;
    const vkey = activeVkey;
    const shouldTrackKinematics =
      vehicle !== null &&
      vkey !== null &&
      (open || missionProgress?.state === "active");
    if (!shouldTrackKinematics || !telemetryStore.onKinematicsAccepted) {
      return;
    }
    const targetSysId = vehicle.sysid;
    const endpointQualified = isEndpointVehicleKey(vkey);
    const unsubscribe = telemetryStore.onKinematicsAccepted((kin) => {
      if (kin.sysid !== targetSysId) {
        return;
      }
      if (endpointQualified) {
        const kinKey =
          (typeof kin.vehicle_key === "string" && kin.vehicle_key.length > 0
            ? kin.vehicle_key
            : undefined) ??
          (typeof kin.endpoint === "string" && kin.endpoint.length > 0
            ? (formatVehicleKey(kin.endpoint, kin.sysid) ?? undefined)
            : undefined);
        if (kinKey !== undefined && kinKey !== vkey) {
          return;
        }
      }
      syncMissionProgress(false);
    });
    return () => {
      unsubscribe();
    };
  });

  $effect(() => {
    const hasExternalClockTick = freshnessContext?.nowMs !== undefined;
    const shouldRunFallbackTick =
      !hasExternalClockTick &&
      commandableVehicle !== null &&
      (open || missionProgress?.state === "active");
    if (!shouldRunFallbackTick) {
      return;
    }
    const timer = setInterval(() => {
      syncMissionProgress(true);
    }, FLEET_FRESHNESS_TICK_MS);
    return () => {
      clearInterval(timer);
    };
  });

  const activeSpacingInput = $derived(
    activeVkey !== null
      ? (surveyParamsByKey.get(activeVkey)?.spacingInput ??
          DEFAULT_SPACING_INPUT)
      : DEFAULT_SPACING_INPUT,
  );
  const activeHeadingInput = $derived(
    activeVkey !== null
      ? (surveyParamsByKey.get(activeVkey)?.headingInput ??
          DEFAULT_HEADING_INPUT)
      : DEFAULT_HEADING_INPUT,
  );

  const inFlightTransfer = $derived(
    activeVkey !== null
      ? (activeTransferByKey.get(activeVkey)?.kind ?? null)
      : null,
  );
  const localError = $derived(
    activeVkey !== null ? (errorByKey.get(activeVkey) ?? null) : null,
  );
  const transferNotice = $derived.by(() => {
    if (activeVkey === null) {
      return "No vehicle selected";
    }
    if (committedWaypoints !== null) {
      return `Uploaded ${committedWaypoints.length} waypoints (read-back confirmed)`;
    }
    const explicit = transferNoticeByKey.get(activeVkey);
    if (explicit) {
      return explicit;
    }
    return "No local plan upload in this session";
  });

  const latestMissionCommand = $derived.by(() => {
    const rec = actuationController.latestCommand;
    if (!rec || !commandableVehicle || activeVkey === null) {
      return null;
    }
    if (
      rec.action !== "mission-start" &&
      rec.action !== "mission-pause" &&
      rec.action !== "mission-continue"
    ) {
      return null;
    }
    const resolved = resolveCommandRecordEndpoint(rec);
    if (resolved.hasUnparseableScope) {
      return null;
    }
    if (resolved.vehicleKey !== null) {
      return resolved.vehicleKey === activeVkey ? rec : null;
    }
    if (doesVehicleCollide(commandableVehicle, collisionIndex)) {
      return null;
    }
    return rec.sysid === commandableVehicle.sysid ? rec : null;
  });

  const activeErrorText = $derived.by(() => {
    if (localError) {
      return localError;
    }
    if (latestMissionCommand?.phase === "rejected") {
      return (
        latestMissionCommand.detail ||
        `Vehicle rejected ${latestMissionCommand.action}`
      );
    }
    return null;
  });

  const commitUnknownActive = $derived(
    latestMissionCommand?.phase === "commit_unknown",
  );

  const signingMotionBlocked = $derived(
    activeVkey !== null &&
      actuationController.activeVehicleKey === activeVkey &&
      actuationController.signingMotionGateReason !== null,
  );

  const submittingActionForVehicle = $derived<DiscreteCommandAction | null>(
    activeVkey === null
      ? null
      : typeof actuationController.getSubmittingAction === "function"
        ? actuationController.getSubmittingAction(activeVkey)
        : actuationController.activeVehicleKey === activeVkey
          ? actuationController.submittingAction
          : null,
  );

  const hasInFlightCommandForVehicle = $derived(
    activeVkey === null
      ? false
      : typeof actuationController.hasSubmittingAction === "function"
        ? actuationController.hasSubmittingAction(activeVkey)
        : submittingActionForVehicle !== null,
  );

  const hasInFlightStartOrContinueForVehicle = $derived(
    activeVkey === null
      ? false
      : typeof actuationController.hasSubmittingAction === "function"
        ? actuationController.hasSubmittingAction(activeVkey, [
            "mission-start",
            "mission-continue",
          ])
        : submittingActionForVehicle === "mission-start" ||
          submittingActionForVehicle === "mission-continue",
  );

  const hasInFlightPauseForVehicle = $derived(
    activeVkey === null
      ? false
      : typeof actuationController.hasSubmittingAction === "function"
        ? actuationController.hasSubmittingAction(activeVkey, ["mission-pause"])
        : submittingActionForVehicle === "mission-pause",
  );

  const isAnyCommandPendingForVehicle = $derived(
    hasInFlightCommandForVehicle || latestMissionCommand?.phase === "pending",
  );

  const hasStoredOrUploadedMission = $derived(
    committedWaypoints !== null ||
      (missionProgress?.hasMission === true &&
        missionProgress.state !== "no-mission" &&
        missionProgress.total > 0 &&
        missionProgress.total <= 128),
  );

  const canUpload = $derived(
    isMissionEligible &&
      candidateWaypoints.length > 0 &&
      inFlightTransfer === null &&
      typeof resolvedClient.uploadMission === "function",
  );

  const canStart = $derived(
    Boolean(
      isMissionEligible &&
      liveSafety?.canIssueStandardCommand &&
      !liveSafety.isHardwarePreempted &&
      liveSafety.armed &&
      !signingMotionBlocked &&
      !isAnyCommandPendingForVehicle &&
      inFlightTransfer === null &&
      hasStoredOrUploadedMission &&
      (committedWaypoints !== null && !committedProgressAttributed
        ? true
        : missionProgress?.state !== "active"),
    ),
  );

  const canResume = $derived(
    Boolean(
      isMissionEligible &&
      liveSafety?.canIssueStandardCommand &&
      !liveSafety.isHardwarePreempted &&
      liveSafety.armed &&
      !signingMotionBlocked &&
      !isAnyCommandPendingForVehicle &&
      inFlightTransfer === null &&
      (committedWaypoints === null || committedProgressAttributed) &&
      missionProgress?.hasMission &&
      missionProgress.state === "paused",
    ),
  );

  const hasPendingStartOrContinue = $derived(
    hasInFlightStartOrContinueForVehicle ||
      (latestMissionCommand?.phase === "pending" &&
        (latestMissionCommand.action === "mission-start" ||
          latestMissionCommand.action === "mission-continue")),
  );

  // Stop-exempt Pause: never blocked by signing warmup, unlocked clock,
  // !originAnchored, inFlightTransfer, or a pending mission-continue/start.
  const canPause = $derived(
    Boolean(
      isMissionEligible &&
      liveSafety?.canIssueStandardCommand &&
      !hasInFlightPauseForVehicle &&
      (missionProgress?.state === "active" ||
        hasPendingStartOrContinue ||
        (!missionProgress?.hasMission && committedWaypoints !== null)),
    ),
  );

  // Keep Clear Plan enabled whenever a plan is uploaded or SKG reports a
  // stored/active mission so attempting clear during Active exercises and
  // surfaces the vehicle's 409 MAV_MISSION_DENIED rejection banner.
  const canClearPlan = $derived(
    Boolean(
      isMissionEligible &&
      inFlightTransfer === null &&
      typeof resolvedClient.clearMission === "function" &&
      (committedWaypoints !== null ||
        (missionProgress?.hasMission === true &&
          missionProgress.state !== "no-mission")),
    ),
  );

  function allocateTransferToken(
    vkey: string,
    kind: "upload" | "clear",
  ): number {
    const token = nextTransferToken;
    nextTransferToken += 1;
    activeTransferByKey.set(vkey, { token, kind });
    return token;
  }

  function handleSurveyParamInput(
    field: "spacing" | "heading",
    rawValue: string,
  ): void {
    if (activeVkey === null) {
      return;
    }
    const prev = surveyParamsByKey.get(activeVkey);
    const nextSpacing =
      field === "spacing"
        ? rawValue
        : (prev?.spacingInput ?? DEFAULT_SPACING_INPUT);
    const nextHeading =
      field === "heading"
        ? rawValue
        : (prev?.headingInput ?? DEFAULT_HEADING_INPUT);
    surveyParamsByKey.set(activeVkey, {
      spacingInput: nextSpacing,
      headingInput: nextHeading,
    });
    errorByKey.delete(activeVkey);
    if (candidateWaypoints.length > 0) {
      onStageCandidate([], null);
    }
  }

  function handleKeydown(ev: KeyboardEvent): void {
    if (
      ev.key === "Escape" &&
      !ev.repeat &&
      !ev.ctrlKey &&
      !ev.metaKey &&
      !ev.altKey &&
      !ev.shiftKey
    ) {
      ev.preventDefault();
      ev.stopPropagation();
      onClose();
    }
  }

  function handleGenerateSweep(): void {
    if (!commandableVehicle || activeVkey === null || !isMissionEligible) {
      return;
    }
    const rawSpacing = activeSpacingInput.trim();
    const rawHeading = activeHeadingInput.trim();
    if (rawSpacing.length === 0 || rawHeading.length === 0) {
      onStageCandidate([], null);
      errorByKey.set(
        activeVkey,
        "Track spacing and sweep heading are required numeric values.",
      );
      return;
    }
    const spacingM = Number(rawSpacing);
    const headingDeg = Number(rawHeading);
    const res = generateConvexLawnmower({
      vertices: draftVertices,
      spacingM,
      headingDeg,
    });
    if (!res.ok) {
      onStageCandidate([], null);
      errorByKey.set(activeVkey, res.message);
      return;
    }
    errorByKey.delete(activeVkey);
    if (drawActive) {
      onToggleDraw(false);
    }
    onStageCandidate(res.waypoints, {
      trackCount: res.trackCount,
      includesBoundaryCircuit: res.includesBoundaryCircuit,
      spacingM,
      headingDeg,
    });
  }

  async function handleUploadPlan(): Promise<void> {
    if (
      !commandableVehicle ||
      activeVkey === null ||
      !canUpload ||
      typeof resolvedClient.uploadMission !== "function"
    ) {
      return;
    }
    const targetKey = activeVkey;
    const targetId = commandableVehicle.id;
    const targetSysId = commandableVehicle.sysid;
    const itemsSnapshot = [...candidateWaypoints];
    const req = {
      sysid: targetSysId,
      ...(isEndpointVehicleKey(targetKey) ? { vehicle_id: targetKey } : {}),
      items: itemsSnapshot,
    };
    const token = allocateTransferToken(targetKey, "upload");
    errorByKey.delete(targetKey);
    try {
      const rawResp = await resolvedClient.uploadMission(req);
      const resp = validateMissionUploadResponse(rawResp, req);
      if (activeTransferByKey.get(targetKey)?.token !== token) {
        return;
      }
      const liveVehicle = skgStore.getCommandableVehicle(targetId);
      const targetUsable =
        liveVehicle !== null && resolveVehicleKey(liveVehicle) === targetKey;
      if (!targetUsable) {
        transferNoticeByKey.set(
          targetKey,
          "Vehicle plan state indeterminate after transfer",
        );
        onCommittedUpdate(targetKey, null, {
          kind: "indeterminate",
          count: 0,
        });
        if (!resp.ok) {
          errorByKey.set(
            targetKey,
            `${resp.error.message} (${resp.error.code})`,
          );
        }
        return;
      }
      if (resp.ok) {
        transferNoticeByKey.delete(targetKey);
        onCommittedUpdate(targetKey, itemsSnapshot, {
          kind: "upload",
          count: resp.result.count,
          commitAfter: resp.result.commit_after,
        });
      } else {
        if (!isDefinitelyNonMutatingMissionRefusal(resp.error)) {
          transferNoticeByKey.set(
            targetKey,
            "Vehicle plan state indeterminate after transfer failure",
          );
          onCommittedUpdate(targetKey, null, {
            kind: "indeterminate",
            count: 0,
          });
        }
        errorByKey.set(targetKey, `${resp.error.message} (${resp.error.code})`);
      }
    } finally {
      if (activeTransferByKey.get(targetKey)?.token === token) {
        activeTransferByKey.delete(targetKey);
      }
    }
  }

  async function handleClearPlan(): Promise<void> {
    if (
      !commandableVehicle ||
      activeVkey === null ||
      !canClearPlan ||
      typeof resolvedClient.clearMission !== "function"
    ) {
      return;
    }
    const targetKey = activeVkey;
    const targetId = commandableVehicle.id;
    const targetSysId = commandableVehicle.sysid;
    const req = {
      sysid: targetSysId,
      ...(isEndpointVehicleKey(targetKey) ? { vehicle_id: targetKey } : {}),
    };
    const token = allocateTransferToken(targetKey, "clear");
    errorByKey.delete(targetKey);
    try {
      const rawResp = await resolvedClient.clearMission(req);
      const resp = validateMissionClearResponse(rawResp, req);
      if (activeTransferByKey.get(targetKey)?.token !== token) {
        return;
      }
      const liveVehicle = skgStore.getCommandableVehicle(targetId);
      const targetUsable =
        liveVehicle !== null && resolveVehicleKey(liveVehicle) === targetKey;
      if (!targetUsable) {
        transferNoticeByKey.set(
          targetKey,
          "Vehicle plan state indeterminate after transfer",
        );
        onCommittedUpdate(targetKey, null, {
          kind: "indeterminate",
          count: 0,
        });
        if (!resp.ok) {
          errorByKey.set(
            targetKey,
            `${resp.error.message} (${resp.error.code})`,
          );
        }
        return;
      }
      if (resp.ok) {
        transferNoticeByKey.set(
          targetKey,
          "Vehicle plan cleared (read-back confirmed)",
        );
        onCommittedUpdate(targetKey, null, {
          kind: "clear",
          count: 0,
        });
      } else {
        if (!isDefinitelyNonMutatingMissionRefusal(resp.error)) {
          transferNoticeByKey.set(
            targetKey,
            "Vehicle plan state indeterminate after transfer failure",
          );
          onCommittedUpdate(targetKey, null, {
            kind: "indeterminate",
            count: 0,
          });
        }
        errorByKey.set(targetKey, `${resp.error.message} (${resp.error.code})`);
      }
    } finally {
      if (activeTransferByKey.get(targetKey)?.token === token) {
        activeTransferByKey.delete(targetKey);
      }
    }
  }

  async function handleDiscreteMissionAction(
    action: "mission-start" | "mission-pause" | "mission-continue",
  ): Promise<void> {
    if (!commandableVehicle || activeVkey === null) {
      return;
    }
    const targetKey = activeVkey;
    errorByKey.delete(targetKey);
    const resp = await actuationController.sendDiscreteCommand(
      commandableVehicle,
      action,
      {},
      freshnessContext,
    );
    if (!resp.ok) {
      errorByKey.set(targetKey, `${resp.error.message} (${resp.error.code})`);
    }
  }
</script>

{#if open}
  <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
  <div
    id={drawerId}
    class="mission-drawer"
    data-testid="mission-drawer"
    data-target-key={activeVkey ?? undefined}
    role="region"
    aria-label="Mission planning and survey controls"
    onkeydown={handleKeydown}
  >
    <div class="drawer-head">
      <div class="drawer-title-group">
        <span class="drawer-title">Mission &amp; 2D Survey</span>
        {#if targetLabel}
          <span class="drawer-target-pill" data-testid="mission-target-label">
            {targetLabel}
          </span>
        {/if}
      </div>
      <button
        type="button"
        class="ms-chip"
        data-testid="mission-drawer-close"
        onclick={onClose}
      >
        Close
      </button>
    </div>

    {#if !commandableVehicle}
      <p
        class="ms-withheld"
        data-testid="mission-withheld-notice"
        role="status"
      >
        {#if isPoisonedVehicle}
          Selected entity is poisoned — mission planning and actuation are
          withheld.
        {:else if isExternalContact}
          External COP contact selected — mission planning applies only to
          ownship UXS vehicles.
        {:else}
          Select an ownship Rover or Surface Boat to plan a 2D survey mission.
        {/if}
      </p>
    {:else}
      {#if !is2DSupportedDomain}
        <p
          class="ms-denial"
          data-testid="mission-domain-denial-reason"
          role="status"
        >
          2D SITL survey missions support Rover and Surface Boat only;
          Quadcopter 3D mission planning is disabled in M5.3.
        </p>
      {:else if !isSitlLocal}
        <p
          class="ms-denial"
          data-testid="mission-tier-denial-reason"
          role="status"
        >
          Mission planning and execution require a sitl-local link (current
          link: {effectiveLinkTier}).
        </p>
      {:else if !originAnchored}
        <p class="ms-note" data-testid="mission-origin-reason" role="status">
          Map geo-origin unanchored — awaiting vehicle position fix before
          placing survey vertices.
        </p>
      {/if}

      <div class="ms-progress-card" data-testid="mission-progress-card">
        <div class="ms-progress-row">
          <span>Vehicle State</span>
          <strong data-testid="mission-state-label">{missionStateLabel}</strong>
        </div>
        <div class="ms-progress-row">
          <span>Active Waypoint</span>
          <strong class="ms-mono" data-testid="mission-waypoint-progress">
            {missionWaypointLabel}
          </strong>
        </div>
        <div class="ms-progress-row">
          <span>Distance</span>
          <strong class="ms-mono" data-testid="mission-waypoint-distance">
            {progressView.distanceText}
          </strong>
        </div>
        <div class="ms-progress-row">
          <span>ETA</span>
          <strong class="ms-mono" data-testid="mission-waypoint-eta">
            {progressView.etaText}
          </strong>
        </div>
        <div class="ms-progress-row">
          <span>Last Reached</span>
          <strong class="ms-mono" data-testid="mission-reached-progress">
            {missionReachedLabel}
          </strong>
        </div>
        <div class="ms-transfer-line" data-testid="mission-transfer-status">
          {transferNotice}
        </div>
      </div>

      {#if progressView.warningMessage !== null}
        <p
          class="ms-warning"
          data-testid="mission-non-closing-warning"
          role="status"
        >
          {progressView.warningMessage}
        </p>
      {/if}

      <div class="ms-section">
        <div class="ms-section-head">Convex Lawnmower Area</div>
        <div class="ms-btn-row" role="group" aria-label="Survey polygon tools">
          <button
            type="button"
            class="ms-chip"
            data-testid="mission-draw-area-btn"
            aria-pressed={drawActive}
            disabled={!canDrawArea}
            onclick={() => {
              if (activeVkey !== null) {
                errorByKey.delete(activeVkey);
              }
              onToggleDraw(!drawActive);
            }}
          >
            {drawActive ? "Drawing Area" : "Draw Area"}
          </button>
          <button
            type="button"
            class="ms-chip"
            data-testid="mission-clear-area-btn"
            disabled={!isMissionEligible ||
              (draftVertices.length === 0 && candidateWaypoints.length === 0)}
            onclick={() => {
              if (activeVkey !== null) {
                errorByKey.delete(activeVkey);
              }
              onClearDraft();
            }}
          >
            Clear Area
          </button>
        </div>

        <p class="ms-status" data-testid="mission-draft-summary">
          {#if candidateWaypoints.length > 0}
            {`${candidateWaypoints.length} waypoints staged (${candidateMeta?.trackCount ?? 0} tracks${candidateMeta?.includesBoundaryCircuit ? " + boundary pass" : ""}${candidateMeta !== null ? ` · ${candidateMeta.spacingM}m @ ${candidateMeta.headingDeg}°` : ""})`}
          {:else if draftVertices.length === 0}
            Click Draw Area, then click 3+ convex corners on the map.
          {:else}
            {`${draftVertices.length} ${draftVertices.length === 1 ? "corner" : "corners"} placed (${draftVertices.length >= 3 ? "ready to generate" : "need 3+"})`}
          {/if}
        </p>

        <div class="ms-field-row">
          <label class="ms-field" for="{drawerId}-spacing">
            <span>Spacing (m)</span>
            <input
              id="{drawerId}-spacing"
              type="number"
              min="0.5"
              step="0.5"
              data-testid="mission-spacing-input"
              disabled={!isMissionEligible}
              value={activeSpacingInput}
              oninput={(ev) =>
                handleSurveyParamInput(
                  "spacing",
                  (ev.currentTarget as HTMLInputElement).value,
                )}
            />
          </label>
          <label class="ms-field" for="{drawerId}-heading">
            <span>Heading (°)</span>
            <input
              id="{drawerId}-heading"
              type="number"
              min="0"
              max="360"
              step="5"
              data-testid="mission-heading-input"
              disabled={!isMissionEligible}
              value={activeHeadingInput}
              oninput={(ev) =>
                handleSurveyParamInput(
                  "heading",
                  (ev.currentTarget as HTMLInputElement).value,
                )}
            />
          </label>
        </div>

        <div class="ms-btn-row">
          <button
            type="button"
            class="ms-chip"
            data-testid="mission-generate-btn"
            disabled={!isMissionEligible || draftVertices.length < 3}
            onclick={handleGenerateSweep}
          >
            Generate Sweep
          </button>
          <button
            type="button"
            class="ms-chip ms-primary"
            data-testid="mission-upload-btn"
            disabled={!canUpload}
            onclick={handleUploadPlan}
          >
            {inFlightTransfer === "upload" ? "Uploading…" : "Upload Plan"}
          </button>
        </div>
      </div>

      <div class="ms-section">
        <div class="ms-section-head">Mission Execution</div>
        <div
          class="ms-btn-row"
          role="group"
          aria-label="Mission execution actions"
        >
          <button
            type="button"
            class="ms-chip ms-primary"
            data-testid="mission-start-btn"
            disabled={!canStart}
            onclick={() => handleDiscreteMissionAction("mission-start")}
          >
            Start
          </button>
          <button
            type="button"
            class="ms-chip"
            data-testid="mission-pause-btn"
            disabled={!canPause}
            onclick={() => handleDiscreteMissionAction("mission-pause")}
          >
            Pause
          </button>
          <button
            type="button"
            class="ms-chip"
            data-testid="mission-resume-btn"
            disabled={!canResume}
            onclick={() => handleDiscreteMissionAction("mission-continue")}
          >
            Resume
          </button>
          <button
            type="button"
            class="ms-chip"
            data-testid="mission-clear-btn"
            disabled={!canClearPlan}
            onclick={handleClearPlan}
          >
            {inFlightTransfer === "clear" ? "Clearing…" : "Clear Plan"}
          </button>
        </div>

        {#if latestMissionCommand && latestMissionCommand.phase !== "rejected" && latestMissionCommand.phase !== "commit_unknown"}
          <p
            class="ms-cmd-status"
            data-testid="mission-command-status"
            role="status"
          >
            {#if latestMissionCommand.phase === "preempted"}
              Superseded: {latestMissionCommand.detail ||
                latestMissionCommand.action}
            {:else}
              {latestMissionCommand.action}: {latestMissionCommand.phase}
            {/if}
          </p>
        {/if}
      </div>

      {#if commitUnknownActive}
        <p
          class="ms-warning"
          data-testid="mission-commit-unknown-banner"
          role="alert"
        >
          {COMMIT_UNKNOWN_BANNER_TEXT}
        </p>
      {/if}

      {#if activeErrorText}
        <p class="ms-error" data-testid="mission-error-banner" role="alert">
          {activeErrorText}
        </p>
      {/if}
    {/if}
  </div>
{/if}

<style>
  .mission-drawer {
    position: absolute;
    top: calc(100% + 6px);
    left: 0;
    z-index: 6;
    width: min(340px, calc(100% - 8px));
    max-height: min(26rem, 66vh);
    overflow-y: auto;
    pointer-events: auto;
    background: var(--ui-surface-overlay, rgba(16, 23, 38, 0.94));
    border: 1px solid var(--ui-border-strong, #475569);
    border-radius: 6px;
    padding: 10px 12px;
    color: var(--ui-text-primary, #f1f5f9);
    font-family: var(--ui-font-sans);
    font-size: var(--ui-type-body, 13px);
    box-shadow: 0 10px 28px rgba(2, 6, 23, 0.35);
    display: flex;
    flex-direction: column;
    gap: 8px;
  }

  .drawer-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
  }

  .drawer-title-group {
    display: flex;
    align-items: center;
    gap: 6px;
    min-width: 0;
    flex-wrap: wrap;
  }

  .drawer-title {
    font-size: var(--ui-type-body, 13px);
    font-weight: 700;
    color: var(--ui-text-primary, #f1f5f9);
  }

  .drawer-target-pill {
    font-family: var(--ui-font-mono);
    font-variant-numeric: tabular-nums;
    font-size: var(--ui-type-meta, 12px);
    padding: 1px 6px;
    border-radius: 4px;
    background: var(--ui-surface-elevated, #172033);
    border: 1px solid var(--ui-border-subtle, #243248);
    color: var(--ui-text-secondary, #cbd5e1);
  }

  .ms-progress-card {
    display: flex;
    flex-direction: column;
    gap: 4px;
    padding: 7px 8px;
    border-radius: 5px;
    background: var(--ui-surface-inset, #0b111e);
    border: 1px solid var(--ui-border-subtle, #243248);
    font-size: var(--ui-type-meta, 12px);
  }

  .ms-progress-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    color: var(--ui-text-secondary, #cbd5e1);
  }

  .ms-progress-row strong {
    color: var(--ui-text-primary, #f1f5f9);
    font-weight: 700;
  }

  .ms-mono {
    font-family: var(--ui-font-mono);
    font-variant-numeric: tabular-nums;
  }

  .ms-transfer-line {
    margin-top: 2px;
    padding-top: 4px;
    border-top: 1px solid var(--ui-border-subtle, #243248);
    color: var(--ui-text-secondary, #cbd5e1);
    font-size: var(--ui-type-meta, 12px);
  }

  .ms-section {
    display: flex;
    flex-direction: column;
    gap: 6px;
    padding-top: 6px;
    border-top: 1px solid var(--ui-border-subtle, #243248);
  }

  .ms-section-head {
    font-size: var(--ui-type-meta, 12px);
    font-weight: 700;
    color: var(--ui-text-secondary, #cbd5e1);
  }

  .ms-btn-row {
    display: flex;
    flex-wrap: wrap;
    gap: 5px;
  }

  .ms-chip {
    background: var(--ui-surface-elevated, #172033);
    color: var(--ui-text-primary, #f1f5f9);
    border: 1px solid var(--ui-border-strong, #475569);
    border-radius: 5px;
    padding: 3px 8px;
    font: inherit;
    font-size: var(--ui-type-meta, 12px);
    font-weight: 600;
    cursor: pointer;
  }

  .ms-primary {
    border-color: var(--ui-border-interactive, #3b82f6);
    background: var(--ui-interactive-bg, rgba(59, 130, 246, 0.22));
    color: var(--ui-text-primary, #f1f5f9);
  }

  .ms-chip:disabled {
    opacity: 0.45;
    cursor: not-allowed;
  }

  .ms-field-row {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 6px;
  }

  .ms-field {
    display: flex;
    flex-direction: column;
    gap: 3px;
    font-size: var(--ui-type-meta, 12px);
    color: var(--ui-text-secondary, #cbd5e1);
  }

  .ms-field input {
    width: 100%;
    box-sizing: border-box;
    background: var(--ui-surface-inset, #0b111e);
    color: var(--ui-text-primary, #f1f5f9);
    border: 1px solid var(--ui-border-strong, #475569);
    border-radius: 5px;
    padding: 4px 7px;
    font-family: var(--ui-font-mono);
    font-variant-numeric: tabular-nums;
    font-size: var(--ui-type-body, 13px);
  }

  .ms-field input:disabled {
    opacity: 0.5;
    cursor: not-allowed;
  }

  .ms-status,
  .ms-withheld,
  .ms-cmd-status {
    margin: 0;
    font-size: var(--ui-type-meta, 12px);
    line-height: 1.35;
    color: var(--ui-text-secondary, #cbd5e1);
  }

  .ms-note {
    margin: 0;
    padding: 5px 7px;
    border-radius: 5px;
    font-size: var(--ui-type-meta, 12px);
    line-height: 1.35;
    color: var(--status-info-text, #7dd3fc);
    background: var(--status-info-bg, rgba(56, 189, 248, 0.16));
    border: 1px solid var(--status-info, #38bdf8);
  }

  .ms-warning {
    margin: 0;
    padding: 5px 7px;
    border-radius: 5px;
    font-size: var(--ui-type-meta, 12px);
    line-height: 1.35;
    color: var(--status-warning-text, #fbbf24);
    background: var(--status-warning-bg, rgba(245, 158, 11, 0.16));
    border: 1px solid var(--status-warning, #f59e0b);
  }

  .ms-denial,
  .ms-error {
    margin: 0;
    padding: 5px 7px;
    border-radius: 5px;
    font-size: var(--ui-type-meta, 12px);
    line-height: 1.35;
    color: var(--status-error-text, #fca5a5);
    background: var(--status-error-bg, rgba(239, 68, 68, 0.16));
    border: 1px solid var(--status-error, #ef4444);
  }
</style>
