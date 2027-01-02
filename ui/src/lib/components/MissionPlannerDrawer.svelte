<!--
  SPDX-License-Identifier: MIT
  Copyright (c) 2026 boxbotix
-->
<script lang="ts">
  import { tick } from "svelte";
  import { SvelteMap, SvelteSet } from "svelte/reactivity";
  import {
    type ActuationController,
    COMMIT_UNKNOWN_BANNER_TEXT,
    type ControlClient,
    type ControlErrorDetail,
    type DiscreteCommandAction,
    type MissionControlErrorSource,
    type MissionPlanStore,
    type MissionRouteSource,
    type MissionWireWaypoint,
    type VehicleCommandRecord,
    createControlClient,
    createMissionPlanStore,
    evaluateCommittedMissionEntry,
    evaluateMissionFloorAttribution,
    isCommandRecordOlderThanRetainedPause,
    isDefinitelyNonMutatingMissionRefusal,
    resolveCommandRecordEndpoint,
    resolveLiveActuationSafety,
    validateMissionClearResponse,
    validateMissionUploadResponse,
  } from "$lib/control/actuation.svelte";
  import type { GeoCoord } from "$lib/director/annotations";
  import {
    type FleetFreshnessContext,
    doesVehicleCollide,
    formatVehicleTargetTag,
  } from "$lib/hud/view-model";
  import { buildStoreVehicleCollisionIndex } from "$lib/hud/store-bindings";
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
    isEndpointVehicleKey,
    parseEndpointVehicleKey,
    resolveVehicleKey,
  } from "$lib/uxs";

  export interface MissionCandidateMeta {
    readonly trackCount: number;
    readonly includesBoundaryCircuit: boolean;
    readonly spacingM: number;
    readonly headingDeg: number;
  }

  export interface MissionCommittedUpdateMeta {
    readonly kind: "upload" | "download" | "clear" | "indeterminate";
    readonly count: number;
    readonly commitAfter?: string;
    readonly reachedCommitAfter?: string;
  }

  interface Props {
    open: boolean;
    drawerId: string;
    selectedEntity: CopEntityState | null;
    telemetryStore: TelemetryStore;
    skgStore: SkgStore;
    actuationController: ActuationController;
    controlClient?: ControlClient;
    missionPlanStore?: MissionPlanStore;
    freshnessContext?: FleetFreshnessContext;
    originAnchored: boolean;
    drawActive: boolean;
    draftVertices: readonly GeoCoord[];
    candidateWaypoints: readonly MissionWaypoint[];
    candidateMeta: MissionCandidateMeta | null;
    committedWaypoints: readonly MissionWireWaypoint[] | null;
    committedSource?: MissionRouteSource;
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
      waypoints: readonly MissionWireWaypoint[] | null,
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
    missionPlanStore,
    freshnessContext,
    originAnchored,
    drawActive,
    draftVertices,
    candidateWaypoints,
    candidateMeta,
    committedWaypoints,
    committedSource = "upload",
    committedProgressAttributed = true,
    committedReachedAttributed = committedProgressAttributed,
    onToggleDraw,
    onClearDraft,
    onStageCandidate,
    onCommittedUpdate,
    onClose,
    now = () => Date.now(),
  }: Props = $props();

  const resolvedClient = $derived(controlClient ?? createControlClient());
  const localMissionPlanStore = createMissionPlanStore();
  const resolvedMissionPlanStore = $derived(
    missionPlanStore ?? localMissionPlanStore,
  );

  const DEFAULT_SPACING_INPUT = "10";
  const DEFAULT_HEADING_INPUT = "0";

  interface DrawerErrorBanner {
    readonly text: string;
    readonly rawTitle?: string;
  }

  interface DisabledReasonGroup {
    readonly id: string;
    readonly labels: readonly string[];
    readonly reason: string;
  }

  const surveyParamsByKey = new SvelteMap<
    string,
    { readonly spacingInput: string; readonly headingInput: string }
  >();
  const editErrorByKey = new SvelteMap<string, DrawerErrorBanner | null>();

  $effect(() => resolvedMissionPlanStore.bindSkgStore(skgStore));

  $effect(() => {
    const vehicles = skgStore.vehicles;
    resolvedMissionPlanStore.reconcileVehicles(vehicles);
    resolvedMissionPlanStore.reconcileCommandEntities(skgStore);
    const liveKeys = new SvelteSet<string>();
    for (const v of vehicles) {
      liveKeys.add(resolveVehicleKey(v));
    }
    for (const key of surveyParamsByKey.keys()) {
      if (!liveKeys.has(key)) {
        surveyParamsByKey.delete(key);
      }
    }
    for (const key of editErrorByKey.keys()) {
      if (!liveKeys.has(key)) {
        editErrorByKey.delete(key);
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
          now(),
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
  // originAnchored MUST NEVER disable Pause, Start, Resume, Read Plan, or Clear Plan.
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

  const knownFloors = $derived(
    activeVkey !== null
      ? resolvedMissionPlanStore.getKnownFloors(activeVkey)
      : null,
  );
  const floorAttribution = $derived(
    activeVkey !== null
      ? evaluateMissionFloorAttribution(commandableVehicle, knownFloors)
      : { attributeProgress: true, attributeReached: true },
  );
  const effectiveProgressAttributed = $derived(
    committedWaypoints !== null
      ? committedProgressAttributed && floorAttribution.attributeProgress
      : floorAttribution.attributeProgress,
  );
  const effectiveReachedAttributed = $derived(
    committedWaypoints !== null
      ? committedReachedAttributed && floorAttribution.attributeReached
      : floorAttribution.attributeReached,
  );

  const missionReachedLabel = $derived.by(() => {
    if (
      !effectiveReachedAttributed ||
      !missionProgress?.hasMissionReached ||
      missionProgress.reachedSeq < 0
    ) {
      return "None";
    }
    return `WP ${missionProgress.reachedSeq + 1}`;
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
      ? resolvedMissionPlanStore.getInFlightTransfer(activeVkey)
      : null,
  );
  const localEditError = $derived(
    activeVkey !== null ? (editErrorByKey.get(activeVkey) ?? null) : null,
  );
  const transferError = $derived(
    activeVkey !== null
      ? resolvedMissionPlanStore.getTransferError(activeVkey)
      : null,
  );
  const pauseError = $derived(
    activeVkey !== null
      ? resolvedMissionPlanStore.getPauseError(activeVkey)
      : null,
  );
  const retainedPauseOutcome = $derived(
    activeVkey !== null
      ? resolvedMissionPlanStore.getPauseCommandOutcome(activeVkey)
      : null,
  );
  const effectiveCommittedSource = $derived<MissionRouteSource>(
    activeVkey !== null && missionPlanStore
      ? (missionPlanStore.getCommitted(activeVkey)?.source ?? committedSource)
      : committedSource,
  );
  const transferNotice = $derived.by(() => {
    if (activeVkey === null) {
      return "No vehicle selected";
    }
    if (inFlightTransfer === "download" && committedWaypoints === null) {
      return "Reading plan from vehicle…";
    }
    if (committedWaypoints !== null) {
      return effectiveCommittedSource === "download"
        ? `Restored ${committedWaypoints.length} waypoints from vehicle (read-back confirmed)`
        : `Uploaded ${committedWaypoints.length} waypoints (read-back confirmed)`;
    }
    const explicit = resolvedMissionPlanStore.getTransferNotice(activeVkey);
    if (explicit) {
      return explicit;
    }
    return "No local plan upload in this session";
  });

  const latestVehicleScopedCommand = $derived.by(() => {
    const rec = actuationController.latestCommand;
    if (!rec || !commandableVehicle || activeVkey === null) {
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

  const controllerLatestMissionCommand = $derived.by(() => {
    const rec = latestVehicleScopedCommand;
    if (
      !rec ||
      (rec.action !== "mission-start" &&
        rec.action !== "mission-pause" &&
        rec.action !== "mission-continue")
    ) {
      return null;
    }
    return rec;
  });

  const latestMissionCommand = $derived.by<VehicleCommandRecord | null>(() => {
    const ctrlRec = controllerLatestMissionCommand;
    const retained = retainedPauseOutcome;
    if (!retained) {
      return ctrlRec;
    }
    if (!ctrlRec) {
      return retained.record;
    }
    if (ctrlRec.id === retained.record.id) {
      if (ctrlRec.phase === "confirmed") {
        return ctrlRec;
      }
      if (ctrlRec.phase === "pending" && retained.record.phase !== "pending") {
        return retained.record;
      }
      return ctrlRec;
    }
    if (isCommandRecordOlderThanRetainedPause(ctrlRec, retained)) {
      return retained.record;
    }
    return ctrlRec;
  });

  const signingGateReason = $derived(
    activeVkey !== null &&
      (actuationController.activeVehicleKey === null ||
        actuationController.activeVehicleKey === activeVkey)
      ? actuationController.signingMotionGateReason
      : null,
  );

  const submittingActionForVehicle = $derived<DiscreteCommandAction | null>(
    activeVkey === null
      ? null
      : typeof actuationController.getSubmittingAction === "function"
        ? actuationController.getSubmittingAction(activeVkey)
        : actuationController.activeVehicleKey === null ||
            actuationController.activeVehicleKey === activeVkey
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
    hasInFlightCommandForVehicle ||
      latestVehicleScopedCommand?.phase === "pending" ||
      ((actuationController.activeVehicleKey === null ||
        actuationController.activeVehicleKey === activeVkey) &&
        actuationController.latestCommand?.phase === "pending"),
  );

  const hasKnownActivePlanFloor = $derived(
    Boolean(
      knownFloors?.progressFloorNs !== null &&
      knownFloors?.progressFloorNs !== undefined &&
      missionProgress?.state !== "no-mission",
    ),
  );

  const hasStoredOrUploadedMission = $derived(
    committedWaypoints !== null ||
      hasKnownActivePlanFloor ||
      (missionProgress?.hasMission === true &&
        missionProgress.state !== "no-mission" &&
        missionProgress.total > 0 &&
        missionProgress.total <= 128),
  );

  const isPausedOnCurrentPlan = $derived(
    Boolean(
      effectiveProgressAttributed &&
      missionProgress?.hasMission &&
      missionProgress.state === "paused",
    ),
  );

  const canUpload = $derived(
    isMissionEligible &&
      candidateWaypoints.length > 0 &&
      inFlightTransfer === null &&
      typeof resolvedClient.uploadMission === "function",
  );

  function resolveSharedMotionDisabledReason(): string | null {
    if (!is2DSupportedDomain) {
      return "2D survey missions support Rover and Surface Boat only.";
    }
    if (!isSitlLocal) {
      return `Mission execution requires a sitl-local link (current link: ${effectiveLinkTier ?? "unknown"}).`;
    }
    if (!liveSafety) {
      return "Vehicle telemetry is not ready.";
    }
    if (liveSafety.linkLost) {
      return "Vehicle telemetry link is lost.";
    }
    if (liveSafety.authority === "direct-crsf-override") {
      return "RC pilot override is active.";
    }
    if (liveSafety.authority === "mcu-failsafe") {
      return "Vehicle failsafe is active.";
    }
    if (!liveSafety.canIssueStandardCommand || liveSafety.isHardwarePreempted) {
      return "Vehicle is unavailable for mission commands.";
    }
    if (inFlightTransfer === "upload") {
      return "Plan upload is in progress.";
    }
    if (inFlightTransfer === "download") {
      return "Plan read-back is in progress.";
    }
    if (inFlightTransfer === "clear") {
      return "Plan clear is in progress.";
    }
    if (isAnyCommandPendingForVehicle) {
      return "Command pending — awaiting vehicle confirmation.";
    }
    if (signingGateReason !== null) {
      switch (signingGateReason) {
        case "status_pending":
          return "Checking signed control warm-up status.";
        case "warmup_holdoff":
          return "Signed control 5-second warm-up is active.";
        case "clock_sync_unlocked":
          return "Vehicle clock sync is unlocked.";
      }
    }
    return null;
  }

  const hasPendingStartOrContinue = $derived(
    hasInFlightStartOrContinueForVehicle ||
      (latestMissionCommand?.phase === "pending" &&
        (latestMissionCommand.action === "mission-start" ||
          latestMissionCommand.action === "mission-continue")),
  );

  // Stop-exempt Pause: never blocked by signing warmup, unlocked clock,
  // !originAnchored, inFlightTransfer, or a pending mission-continue/start.
  const pauseDisabledReason = $derived.by<string | null>(() => {
    if (!is2DSupportedDomain) {
      return "2D survey missions support Rover and Surface Boat only.";
    }
    if (!isSitlLocal) {
      return `Mission execution requires a sitl-local link (current link: ${effectiveLinkTier ?? "unknown"}).`;
    }
    if (!liveSafety) {
      return "Vehicle telemetry is not ready.";
    }
    if (liveSafety.linkLost) {
      return "Vehicle telemetry link is lost.";
    }
    if (liveSafety.authority === "direct-crsf-override") {
      return "RC pilot override is active.";
    }
    if (liveSafety.authority === "mcu-failsafe" && liveSafety.armed) {
      return "Vehicle failsafe is active.";
    }
    if (!liveSafety.canIssueStandardCommand) {
      return "Vehicle is unavailable for mission commands.";
    }
    if (hasInFlightPauseForVehicle) {
      return "Pause command pending — awaiting vehicle confirmation.";
    }
    if (!(
      missionProgress?.state === "active" ||
      hasPendingStartOrContinue ||
      (!missionProgress?.hasMission &&
        (committedWaypoints !== null || hasKnownActivePlanFloor))
    )) {
      if (missionProgress?.state === "paused" && effectiveProgressAttributed) {
        return "Mission is already paused.";
      }
      if (!hasStoredOrUploadedMission) {
        return "No mission plan is loaded.";
      }
      if (
        missionProgress?.state === "complete" &&
        effectiveProgressAttributed
      ) {
        return "Mission is already complete.";
      }
      return "Mission is not running.";
    }
    return null;
  });

  const canPause = $derived(pauseDisabledReason === null);

  const startDisabledReason = $derived.by<string | null>(() => {
    const sharedReason = resolveSharedMotionDisabledReason();
    if (sharedReason !== null) {
      return sharedReason;
    }
    if (effectiveProgressAttributed && missionProgress?.state === "active") {
      return "Mission is already running.";
    }
    if (!hasStoredOrUploadedMission) {
      return "No mission plan is loaded.";
    }
    if (!liveSafety?.armed) {
      return "Vehicle is not armed.";
    }
    return null;
  });

  const canStart = $derived(startDisabledReason === null);

  const resumeDisabledReason = $derived.by<string | null>(() => {
    const sharedReason = resolveSharedMotionDisabledReason();
    if (sharedReason !== null) {
      return sharedReason;
    }
    if (!isPausedOnCurrentPlan) {
      if (effectiveProgressAttributed && missionProgress?.state === "active") {
        return "Mission is already running.";
      }
      if (!hasStoredOrUploadedMission) {
        return "No mission plan is loaded.";
      }
      if (!effectiveProgressAttributed) {
        return "A new mission plan is loaded and has not been started.";
      }
      if (missionProgress?.state === "complete") {
        return "Mission is already complete.";
      }
      return "Mission is not paused.";
    }
    if (!liveSafety?.armed) {
      return "Vehicle is not armed.";
    }
    return null;
  });

  const canResume = $derived(resumeDisabledReason === null);

  const readPlanDisabledReason = $derived.by<string | null>(() => {
    if (!is2DSupportedDomain) {
      return "2D survey missions support Rover and Surface Boat only.";
    }
    if (!isSitlLocal) {
      return `Mission execution requires a sitl-local link (current link: ${effectiveLinkTier ?? "unknown"}).`;
    }
    if (typeof resolvedClient.downloadMission !== "function") {
      return "Plan read-back is unavailable on this control client.";
    }
    if (inFlightTransfer === "download") {
      return "Plan read-back is in progress.";
    }
    if (inFlightTransfer === "upload") {
      return "Plan upload is in progress.";
    }
    if (inFlightTransfer === "clear") {
      return "Plan clear is in progress.";
    }
    return null;
  });

  const canReadPlan = $derived(readPlanDisabledReason === null);

  // Keep Clear Plan enabled whenever a plan is uploaded or SKG reports a
  // stored/active mission so attempting clear during Active exercises and
  // surfaces the vehicle's 409 MAV_MISSION_DENIED rejection banner.
  const clearPlanDisabledReason = $derived.by<string | null>(() => {
    if (!is2DSupportedDomain) {
      return "2D survey missions support Rover and Surface Boat only.";
    }
    if (!isSitlLocal) {
      return `Mission execution requires a sitl-local link (current link: ${effectiveLinkTier ?? "unknown"}).`;
    }
    if (typeof resolvedClient.clearMission !== "function") {
      return "Plan clear is unavailable on this control client.";
    }
    if (inFlightTransfer === "clear") {
      return "Plan clear is in progress.";
    }
    if (inFlightTransfer === "upload") {
      return "Plan upload is in progress.";
    }
    if (inFlightTransfer === "download") {
      return "Plan read-back is in progress.";
    }
    if (!(
      committedWaypoints !== null ||
      (missionProgress?.hasMission === true &&
        missionProgress.state !== "no-mission")
    )) {
      return "No stored mission plan to clear.";
    }
    return null;
  });

  const canClearPlan = $derived(clearPlanDisabledReason === null);

  const disabledReasonMetadata = $derived.by(() => {
    const entries: ReadonlyArray<{
      readonly key: "start" | "pause" | "resume" | "read" | "clear";
      readonly label: string;
      readonly reason: string | null;
    }> = [
      {
        key: "start",
        label: isPausedOnCurrentPlan ? "Restart from WP 1" : "Start",
        reason: startDisabledReason,
      },
      { key: "pause", label: "Pause", reason: pauseDisabledReason },
      { key: "resume", label: "Resume", reason: resumeDisabledReason },
      { key: "read", label: "Read Plan", reason: readPlanDisabledReason },
      { key: "clear", label: "Clear Plan", reason: clearPlanDisabledReason },
    ];
    const groups: Array<{
      readonly id: string;
      readonly labels: string[];
      readonly reason: string;
    }> = [];
    const idByKey: Partial<
      Record<"start" | "pause" | "resume" | "read" | "clear", string>
    > = {};
    for (const entry of entries) {
      if (entry.reason === null) {
        continue;
      }
      let group = groups.find((g) => g.reason === entry.reason);
      if (!group) {
        group = {
          id: `${drawerId}-disabled-reason-${groups.length}`,
          labels: [],
          reason: entry.reason,
        };
        groups.push(group);
      }
      group.labels.push(entry.label);
      idByKey[entry.key] = group.id;
    }
    return {
      groups: groups as readonly DisabledReasonGroup[],
      idByKey,
    };
  });

  function formatMissionActionName(
    action: "mission-start" | "mission-pause" | "mission-continue",
  ): "Start" | "Pause" | "Resume" {
    switch (action) {
      case "mission-start":
        return "Start";
      case "mission-pause":
        return "Pause";
      case "mission-continue":
        return "Resume";
    }
  }

  function formatExecutionRejectedOrInterruptedText(
    action: "mission-start" | "mission-pause" | "mission-continue",
    whatHappened: string,
  ): string {
    if (action === "mission-pause") {
      return `${whatHappened}. The vehicle may still be moving. Check Vehicle State and motion on the HUD, and use any available stop control if it must stop.`;
    }
    return `${whatHappened}. Check Vehicle State and the reasons shown under the mission controls before trying again.`;
  }

  function formatExecutionUnknownOutcomeText(
    action: "mission-start" | "mission-pause" | "mission-continue",
    whatHappened: string,
  ): string {
    const actionLabel = formatMissionActionName(action);
    const pauseTail =
      action === "mission-pause"
        ? " Use any available stop control if it must stop."
        : "";
    return `${whatHappened}. ${actionLabel} may have reached the vehicle. Check Vehicle State and motion on the HUD before sending another command.${pauseTail}`;
  }

  function formatMissionControlError(
    source: MissionControlErrorSource,
    err: ControlErrorDetail,
  ): DrawerErrorBanner {
    const rawTitle = `${err.message} (${err.code})`;
    const execAction =
      source === "upload" || source === "download" || source === "clear"
        ? null
        : source;
    const execLabel =
      execAction !== null ? formatMissionActionName(execAction) : null;

    if (
      err.code === "malformed_response" ||
      err.code === "response_encode_error" ||
      err.code === "http_200" ||
      (err.status >= 200 && err.status < 300)
    ) {
      if (execAction !== null && execLabel !== null) {
        return {
          text: formatExecutionUnknownOutcomeText(
            execAction,
            `Received an unreadable host response for ${execLabel}`,
          ),
          rawTitle,
        };
      }
      if (source === "download") {
        return {
          text: "Received an unreadable or mismatched plan read-back from the host — vehicle plan state could not be verified and was not retried automatically. Check Vehicle State, then use Read Plan to try again.",
          rawTitle,
        };
      }
      return {
        text: "Received an unreadable or mismatched mission response from the host — vehicle plan state could not be verified. Check Vehicle State before uploading or clearing the plan again.",
        rawTitle,
      };
    }

    if (
      err.code === "network_error" ||
      err.code === "transport_unavailable" ||
      err.status === 0
    ) {
      if (execAction !== null && execLabel !== null) {
        return {
          text: formatExecutionUnknownOutcomeText(
            execAction,
            err.code === "transport_unavailable"
              ? `Control link transport failed while sending ${execLabel}`
              : `Lost connection or reply while sending ${execLabel}`,
          ),
          rawTitle,
        };
      }
      if (source === "download") {
        return {
          text: "Connection to the control service failed while reading the plan — read-back was not retried automatically. Check Vehicle State once connectivity recovers, then use Read Plan to try again.",
          rawTitle,
        };
      }
      return {
        text: `Connection to the control service failed during plan ${source} — vehicle plan state could not be verified. Check Vehicle State once connectivity recovers before uploading or clearing the plan.`,
        rawTitle,
      };
    }

    if (err.code === "mission_commit_unknown") {
      if (execAction !== null && execLabel !== null) {
        return {
          text: formatExecutionUnknownOutcomeText(
            execAction,
            `${execLabel} timed out before confirmation`,
          ),
          rawTitle,
        };
      }
      if (source === "download") {
        return {
          text: "Reading the plan from the vehicle timed out before confirmation and was not retried automatically. Check Vehicle State once the link is steady, then use Read Plan to try again.",
          rawTitle,
        };
      }
      return {
        text:
          source === "clear"
            ? "Plan clear timed out before read-back confirmation. The stored plan is uncertain. Check Vehicle State, and make sure the mission is not Active, before clearing again."
            : "Plan upload timed out before read-back confirmation. The stored plan is uncertain. Check Vehicle State once the link is steady before uploading the plan again.",
        rawTitle,
      };
    }

    switch (err.code) {
      case "mission_denied":
        if (source === "download") {
          return {
            text: "Vehicle denied reading the plan — read-back was not retried automatically. Check Vehicle State, then use Read Plan to try again.",
            rawTitle,
          };
        }
        if (source === "clear" || source === "upload") {
          return {
            text: `Vehicle denied the plan ${source}. A running mission must be paused first. Once Vehicle State is no longer Active, try the ${source} again.`,
            rawTitle,
          };
        }
        return {
          text: formatExecutionRejectedOrInterruptedText(
            execAction ?? "mission-pause",
            `Vehicle denied ${execLabel ?? "Pause"}`,
          ),
          rawTitle,
        };
      case "mission_transfer_in_flight":
        return {
          text: "Another plan transfer is already in progress on this vehicle. Wait for it to finish and check Vehicle State before acting.",
          rawTitle,
        };
      case "mission_cancelled": {
        if (source === "download") {
          return {
            text: "Reading the plan was cancelled on the vehicle and was not retried automatically. Check Vehicle State, then use Read Plan to try again.",
            rawTitle,
          };
        }
        const transferKind = source === "upload" ? "upload" : "clear";
        return {
          text: `Plan ${transferKind} was cancelled because a mission started on the vehicle. A running mission must be paused first. Once Vehicle State is no longer Active, try the ${transferKind} again.`,
          rawTitle,
        };
      }
      case "mission_no_space":
      case "mission_count_exceeds_limit":
        if (source === "download") {
          return {
            text: "Host rejected the vehicle's reported plan count as exceeding the 128-waypoint limit — vehicle plan state could not be verified and was not retried automatically. Check Vehicle State, then use Read Plan to try again.",
            rawTitle,
          };
        }
        return {
          text: "This plan has too many waypoints for the vehicle. Increase track spacing or draw a smaller area, regenerate the sweep, and upload again.",
          rawTitle,
        };
      case "mission_unsupported_frame":
      case "mission_unsupported":
      case "mission_invalid":
      case "mission_invalid_sequence":
      case "mission_invalid_param1":
      case "mission_invalid_param2":
      case "mission_invalid_param3":
      case "mission_invalid_param4":
      case "mission_invalid_param5_x":
      case "mission_invalid_param6_y":
      case "mission_invalid_param7":
      case "mission_error":
        if (source === "download") {
          return {
            text: "Host rejected one or more downloaded waypoints from the vehicle as invalid or unsupported — vehicle plan state could not be verified and was not retried automatically. Check Vehicle State, then use Read Plan to try again.",
            rawTitle,
          };
        }
        return {
          text: "Vehicle rejected one or more mission waypoints as invalid or unsupported. Regenerate the sweep and upload the rebuilt plan.",
          rawTitle,
        };
      case "vehicle_link_lost":
        return {
          text: "Vehicle telemetry link was lost. Wait for telemetry to recover and check Vehicle State before acting.",
          rawTitle,
        };
      case "vehicle_not_admitted":
      case "vehicle_peer_changed":
        return {
          text: "Vehicle connection changed during the request. Confirm the vehicle is selected and online and check Vehicle State before acting.",
          rawTitle,
        };
      case "authority_preempted":
        return {
          text: "Hardware pilot override or vehicle failsafe held control. Return control to the ground station and check Vehicle State before sending mission actions.",
          rawTitle,
        };
      case "supervisory_link_tier":
      case "sitl_only_action":
      case "unsigned_network_mission_unsupported":
        return {
          text: "Mission planning and execution require a local SITL Rover or Surface Boat link. Switch to an eligible sitl-local vehicle.",
          rawTitle,
        };
      case "signing_holdoff_active":
        return {
          text: "Signed control 5-second post-connect warm-up was active. Wait for the warm-up holdoff to finish, then check available mission actions.",
          rawTitle,
        };
      case "clock_sync_unlocked":
        return {
          text: "Vehicle clock sync was unlocked. Wait for clock sync to lock, then check available mission actions.",
          rawTitle,
        };
      case "vehicle_disarmed":
        return {
          text: "The vehicle is not armed. It must be armed before a mission can start or resume.",
          rawTitle,
        };
      case "invalid_json":
      case "request_too_large":
      case "method_not_allowed":
      case "invalid_request":
      case "invalid_vehicle":
      case "invalid_vehicle_id":
      case "invalid_sysid":
      case "ambiguous_vehicle_sysid":
        return {
          text: "Mission request could not be validated for the selected vehicle. Reselect the vehicle and check Vehicle State before acting.",
          rawTitle,
        };
      default:
        if (execAction !== null && execLabel !== null) {
          return {
            text: formatExecutionUnknownOutcomeText(
              execAction,
              `Could not verify ${execLabel} outcome from the host`,
            ),
            rawTitle,
          };
        }
        if (source === "download") {
          return {
            text: "Reading the plan from the vehicle could not be verified and was not retried automatically. Check Vehicle State, then use Read Plan to try again.",
            rawTitle,
          };
        }
        return {
          text: `Plan ${source} could not be verified. Check Vehicle State before uploading or clearing the plan again.`,
          rawTitle,
        };
    }
  }

  function formatRejectedMissionCommand(
    rec: VehicleCommandRecord,
  ): DrawerErrorBanner {
    const rawTitle = rec.detail
      ? `${rec.action}: rejected (${rec.detail}, ack=${rec.ackResult})`
      : `${rec.action}: rejected (ack=${rec.ackResult})`;
    const action =
      rec.action === "mission-start" ||
      rec.action === "mission-pause" ||
      rec.action === "mission-continue"
        ? rec.action
        : "mission-pause";
    const actionLabel = formatMissionActionName(action);
    let whatHappened: string;
    if (rec.ackResult === 1) {
      whatHappened = `Vehicle temporarily rejected ${actionLabel}`;
    } else if (rec.ackResult === 3) {
      whatHappened = `Vehicle reported ${actionLabel} unsupported`;
    } else if (rec.ackResult === 4) {
      whatHappened = `Vehicle failed to execute ${actionLabel}`;
    } else {
      whatHappened = `Vehicle denied ${actionLabel}`;
    }
    return {
      text: formatExecutionRejectedOrInterruptedText(action, whatHappened),
      rawTitle,
    };
  }

  const activePauseErrorBanner = $derived.by<DrawerErrorBanner | null>(() => {
    if (pauseError !== null) {
      return formatMissionControlError("mission-pause", pauseError);
    }
    if (retainedPauseOutcome?.record.phase === "rejected") {
      return formatRejectedMissionCommand(retainedPauseOutcome.record);
    }
    if (
      latestMissionCommand?.action === "mission-pause" &&
      latestMissionCommand.phase === "rejected"
    ) {
      return formatRejectedMissionCommand(latestMissionCommand);
    }
    return null;
  });

  const activeSecondaryErrorBanner = $derived.by<DrawerErrorBanner | null>(
    () => {
      if (localEditError !== null) {
        return localEditError;
      }
      if (transferError !== null) {
        return formatMissionControlError(
          transferError.source,
          transferError.error,
        );
      }
      if (
        latestMissionCommand?.phase === "rejected" &&
        latestMissionCommand.action !== "mission-pause"
      ) {
        return formatRejectedMissionCommand(latestMissionCommand);
      }
      return null;
    },
  );

  const formattedCommitUnknownBanner = $derived.by<{
    readonly text: string;
    readonly rawTitle: string;
  } | null>(() => {
    const rec =
      retainedPauseOutcome?.record.phase === "commit_unknown"
        ? retainedPauseOutcome.record
        : latestMissionCommand;
    if (!rec || rec.phase !== "commit_unknown") {
      return null;
    }
    const action =
      rec.action === "mission-start" ||
      rec.action === "mission-pause" ||
      rec.action === "mission-continue"
        ? rec.action
        : "mission-pause";
    const actionLabel = formatMissionActionName(action);
    const rawTitle = rec.detail
      ? `${rec.action}: ${rec.phase} (${rec.detail})`
      : `${rec.action}: ${rec.phase}`;
    return {
      text: `${COMMIT_UNKNOWN_BANNER_TEXT} ${formatExecutionUnknownOutcomeText(action, `No confirmation arrived for ${actionLabel}`)}`,
      rawTitle,
    };
  });

  const formattedMissionCommandStatus = $derived.by<{
    readonly text: string;
    readonly rawTitle: string;
  } | null>(() => {
    const rec = latestMissionCommand;
    if (!rec || rec.phase === "rejected" || rec.phase === "commit_unknown") {
      return null;
    }
    const action =
      rec.action === "mission-start" ||
      rec.action === "mission-pause" ||
      rec.action === "mission-continue"
        ? rec.action
        : "mission-pause";
    const actionLabel = formatMissionActionName(action);
    const rawTitle = rec.detail
      ? `${rec.action}: ${rec.phase} (${rec.detail})`
      : `${rec.action}: ${rec.phase}`;

    if (rec.phase === "pending") {
      return {
        text: `${actionLabel} sent. Wait for the vehicle to confirm it.`,
        rawTitle,
      };
    }

    if (rec.phase === "preempted") {
      const detail = rec.detail ?? "";
      let whatHappened: string;
      if (/link[ _-]lost|link loss/i.test(detail)) {
        whatHappened = `${actionLabel} command was interrupted by telemetry link loss before confirmation`;
      } else if (/superseded/i.test(detail)) {
        whatHappened = `${actionLabel} command was superseded before confirmation`;
      } else if (/preempted by/i.test(detail)) {
        whatHappened = `${actionLabel} command was interrupted by a control authority change before confirmation`;
      } else {
        whatHappened = `${actionLabel} command was interrupted before confirmation`;
      }
      return {
        text: formatExecutionRejectedOrInterruptedText(action, whatHappened),
        rawTitle,
      };
    }

    return {
      text: `Last confirmed command: ${actionLabel}. Check Vehicle State for what the mission is doing now.`,
      rawTitle,
    };
  });

  function clearActiveErrors(vkey: string): void {
    editErrorByKey.delete(vkey);
    resolvedMissionPlanStore.setTransferError(vkey, null);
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
    clearActiveErrors(activeVkey);
    if (candidateWaypoints.length > 0) {
      onStageCandidate([], null);
    }
  }

  let drawerEl: HTMLDivElement | undefined = $state();
  let executionSectionEl: HTMLDivElement | undefined = $state();
  let drawAreaBtnEl: HTMLButtonElement | undefined = $state();
  let wasDrawActive = false;

  function ensureControlVisibleInDrawer(target: HTMLElement): void {
    if (!drawerEl || !drawerEl.contains(target)) {
      return;
    }
    if (canPause && executionSectionEl && executionSectionEl.contains(target)) {
      return;
    }
    const stickyH =
      canPause && executionSectionEl ? executionSectionEl.offsetHeight : 0;
    const isBeforeSticky = Boolean(
      stickyH > 0 &&
      executionSectionEl &&
      target.compareDocumentPosition(executionSectionEl) &
        Node.DOCUMENT_POSITION_FOLLOWING,
    );
    const topInset = isBeforeSticky ? 0 : stickyH;
    const bottomInset = isBeforeSticky ? stickyH : 0;
    const clientH = drawerEl.clientHeight;
    const drawerRect = drawerEl.getBoundingClientRect();
    const targetRect = target.getBoundingClientRect();
    if (clientH > 0 && drawerRect.height > 0 && targetRect.height > 0) {
      const visibleTop = drawerRect.top + topInset + 2;
      const visibleBottom = drawerRect.bottom - bottomInset - 2;
      if (targetRect.top < visibleTop) {
        drawerEl.scrollTop = Math.max(
          0,
          drawerEl.scrollTop - (visibleTop - targetRect.top) - 4,
        );
      } else if (targetRect.bottom > visibleBottom) {
        drawerEl.scrollTop += targetRect.bottom - visibleBottom + 4;
      }
      return;
    }
    let offsetTop = 0;
    let cur: HTMLElement | null = target;
    while (cur && cur !== drawerEl) {
      offsetTop += cur.offsetTop;
      cur = cur.offsetParent as HTMLElement | null;
    }
    const targetH = target.offsetHeight;
    if (clientH > 0) {
      if (offsetTop < drawerEl.scrollTop + topInset) {
        drawerEl.scrollTop = Math.max(0, offsetTop - topInset - 4);
      } else if (
        offsetTop + targetH >
        drawerEl.scrollTop + clientH - bottomInset
      ) {
        drawerEl.scrollTop = offsetTop + targetH - clientH + bottomInset + 4;
      }
    } else if (offsetTop > 0) {
      drawerEl.scrollTop = Math.max(0, offsetTop - topInset - 4);
    }
  }

  function handleDrawerFocusIn(ev: FocusEvent): void {
    if (ev.target instanceof HTMLElement) {
      ensureControlVisibleInDrawer(ev.target);
    }
  }

  $effect(() => {
    const active = open && drawActive;
    if (active && !wasDrawActive) {
      wasDrawActive = true;
      void tick().then(() => {
        if (open && drawActive && drawAreaBtnEl) {
          ensureControlVisibleInDrawer(drawAreaBtnEl);
        }
      });
    } else if (!active && wasDrawActive) {
      wasDrawActive = false;
    }
  });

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
      editErrorByKey.set(activeVkey, {
        text: "Track spacing and sweep heading are required numeric values. Enter numbers in both fields, then click Generate Sweep.",
      });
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
      editErrorByKey.set(activeVkey, {
        text: res.message,
        rawTitle: res.code,
      });
      return;
    }
    clearActiveErrors(activeVkey);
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
    const store = resolvedMissionPlanStore;
    const client = resolvedClient;
    const hasSharedStore = Boolean(missionPlanStore);
    const skg = skgStore;
    const onCommitted = onCommittedUpdate;
    const itemsSnapshot = [...candidateWaypoints];
    const req = {
      sysid: targetSysId,
      ...(isEndpointVehicleKey(targetKey) ? { vehicle_id: targetKey } : {}),
      items: itemsSnapshot,
    };
    const token = store.beginTransfer(targetKey, "upload");
    clearActiveErrors(targetKey);
    try {
      const rawResp = await client.uploadMission!(req);
      const resp = validateMissionUploadResponse(rawResp, req);
      if (!store.isCurrentTransfer(targetKey, token)) {
        return;
      }
      const liveVehicle = skg.getCommandableVehicle(targetId);
      const targetUsable =
        liveVehicle !== null && resolveVehicleKey(liveVehicle) === targetKey;
      if (!targetUsable) {
        store.setAutoReadLatched(targetKey, true);
        if (!hasSharedStore) {
          localMissionPlanStore.setCommitted(targetKey, null);
        }
        store.setTransferNotice(
          targetKey,
          "Vehicle plan state indeterminate after transfer — re-upload or clear plan to resync",
        );
        onCommitted(targetKey, null, {
          kind: "indeterminate",
          count: 0,
        });
        if (!resp.ok) {
          store.setTransferError(targetKey, {
            source: "upload",
            error: resp.error,
          });
        }
        return;
      }
      if (resp.ok) {
        store.recordUploadCommitAfter(targetKey, resp.result.commit_after);
        if (!hasSharedStore) {
          const nextEntry = {
            waypoints: itemsSnapshot,
            commitAfter: resp.result.commit_after,
            reachedCommitAfter: resp.result.commit_after,
            source: "upload" as const,
          };
          localMissionPlanStore.setCommitted(
            targetKey,
            evaluateCommittedMissionEntry(nextEntry, liveVehicle).keepRoute
              ? nextEntry
              : null,
          );
        }
        store.setTransferNotice(targetKey, null);
        onCommitted(targetKey, itemsSnapshot, {
          kind: "upload",
          count: resp.result.count,
          commitAfter: resp.result.commit_after,
        });
      } else {
        if (!isDefinitelyNonMutatingMissionRefusal(resp.error)) {
          store.setAutoReadLatched(targetKey, true);
          if (!hasSharedStore) {
            localMissionPlanStore.setCommitted(targetKey, null);
          }
          store.setTransferNotice(
            targetKey,
            "Vehicle plan state indeterminate after transfer failure — re-upload or clear plan to resync",
          );
          onCommitted(targetKey, null, {
            kind: "indeterminate",
            count: 0,
          });
        }
        store.setTransferError(targetKey, {
          source: "upload",
          error: resp.error,
        });
      }
    } finally {
      store.endTransfer(targetKey, token);
    }
  }

  async function handleReadPlan(): Promise<void> {
    if (!commandableVehicle || activeVkey === null || !canReadPlan) {
      return;
    }
    const targetKey = activeVkey;
    const store = resolvedMissionPlanStore;
    const client = resolvedClient;
    const hasSharedStore = Boolean(missionPlanStore);
    const skg = skgStore;
    const onCommitted = onCommittedUpdate;
    editErrorByKey.delete(targetKey);
    await store.downloadPlan({
      vehicle: commandableVehicle,
      skgStore: skg,
      client,
      manual: true,
    });
    if (!hasSharedStore) {
      const entry = store.getCommitted(targetKey);
      if (entry !== null) {
        onCommitted(targetKey, entry.waypoints, {
          kind: "download",
          count: entry.waypoints.length,
          commitAfter: entry.commitAfter,
          reachedCommitAfter: entry.reachedCommitAfter,
        });
      } else {
        onCommitted(targetKey, null, {
          kind: "indeterminate",
          count: 0,
        });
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
    const preClearMissionObservedAt =
      commandableVehicle.mission?.missionObservedAt ?? null;
    const store = resolvedMissionPlanStore;
    const client = resolvedClient;
    const skg = skgStore;
    const onCommitted = onCommittedUpdate;
    const req = {
      sysid: targetSysId,
      ...(isEndpointVehicleKey(targetKey) ? { vehicle_id: targetKey } : {}),
    };
    const token = store.beginTransfer(targetKey, "clear");
    clearActiveErrors(targetKey);
    try {
      const rawResp = await client.clearMission!(req);
      const resp = validateMissionClearResponse(rawResp, req);
      if (!store.isCurrentTransfer(targetKey, token)) {
        return;
      }
      const liveVehicle = skg.getCommandableVehicle(targetId);
      const targetUsable =
        liveVehicle !== null && resolveVehicleKey(liveVehicle) === targetKey;
      if (!targetUsable) {
        store.setAutoReadLatched(targetKey, true);
        store.setTransferNotice(
          targetKey,
          "Vehicle plan state indeterminate after transfer — re-upload or clear plan to resync",
        );
        onCommitted(targetKey, null, {
          kind: "indeterminate",
          count: 0,
        });
        if (!resp.ok) {
          store.setTransferError(targetKey, {
            source: "clear",
            error: resp.error,
          });
        }
        return;
      }
      if (resp.ok) {
        store.recordClearConfirmed(
          targetKey,
          preClearMissionObservedAt,
          liveVehicle,
        );
        onCommitted(targetKey, null, {
          kind: "clear",
          count: 0,
        });
      } else {
        if (!isDefinitelyNonMutatingMissionRefusal(resp.error)) {
          store.setAutoReadLatched(targetKey, true);
          store.setTransferNotice(
            targetKey,
            "Vehicle plan state indeterminate after transfer failure — re-upload or clear plan to resync",
          );
          onCommitted(targetKey, null, {
            kind: "indeterminate",
            count: 0,
          });
        }
        store.setTransferError(targetKey, {
          source: "clear",
          error: resp.error,
        });
      }
    } finally {
      store.endTransfer(targetKey, token);
    }
  }

  async function handleDiscreteMissionAction(
    action: "mission-start" | "mission-pause" | "mission-continue",
  ): Promise<void> {
    if (!commandableVehicle || activeVkey === null) {
      return;
    }
    if (
      (action === "mission-pause" && !canPause) ||
      (action === "mission-start" && !canStart) ||
      (action === "mission-continue" && !canResume)
    ) {
      return;
    }
    const targetVehicle = commandableVehicle;
    const targetKey = activeVkey;
    const targetId = targetVehicle.id;
    const store = resolvedMissionPlanStore;
    const ctrl = actuationController;
    const skg = skgStore;
    const priorGraphCommandIds = store.collectVehicleCommandIds(
      skg,
      targetVehicle,
    );
    const cmdToken = store.beginMissionCommand(targetKey, action);
    if (action !== "mission-pause") {
      clearActiveErrors(targetKey);
    }
    try {
      const resp = await ctrl.sendDiscreteCommand(
        targetVehicle,
        action,
        {},
        freshnessContext,
      );
      if (!store.isCurrentMissionCommand(targetKey, cmdToken)) {
        return;
      }
      const liveVehicle = skg.getCommandableVehicle(targetId);
      if (
        liveVehicle === null ||
        resolveVehicleKey(liveVehicle) !== targetKey
      ) {
        return;
      }
      if (!resp.ok) {
        if (action === "mission-pause") {
          store.setPauseError(targetKey, resp.error, priorGraphCommandIds);
          const existingTransferErr = store.getTransferError(targetKey);
          if (
            existingTransferErr?.source === "mission-start" ||
            existingTransferErr?.source === "mission-continue"
          ) {
            store.setTransferError(targetKey, null);
          }
          return;
        }
        if (
          store.getPauseError(targetKey) !== null ||
          store.getPauseCommandOutcome(targetKey) !== null
        ) {
          return;
        }
        store.setTransferError(targetKey, {
          source: action,
          error: resp.error,
        });
        return;
      }
      if (action === "mission-pause") {
        const phase = resp.result.phase;
        if (phase === "confirmed") {
          store.setPauseError(targetKey, null);
          store.setPauseCommandOutcome(targetKey, null);
        } else if (
          phase === "rejected" ||
          phase === "commit_unknown" ||
          phase === "preempted"
        ) {
          // eslint-disable-next-line svelte/prefer-svelte-reactivity
          const priorWithoutSelf = new Set<string>(priorGraphCommandIds);
          priorWithoutSelf.delete(resp.result.command_id);
          const resolvedPeer = isEndpointVehicleKey(targetKey)
            ? parseEndpointVehicleKey(targetKey)?.endpoint
            : undefined;
          const wireAckResult =
            typeof resp.result.ack_result === "number" &&
            Number.isFinite(resp.result.ack_result)
              ? Math.trunc(resp.result.ack_result)
              : -1;
          store.setPauseCommandOutcome(targetKey, {
            record: {
              id: resp.result.command_id,
              sysid: resp.result.sysid,
              target: targetId,
              ...(resolvedPeer !== undefined ? { peer: resolvedPeer } : {}),
              ...(isEndpointVehicleKey(targetKey)
                ? { vehicleKey: targetKey }
                : {}),
              cmdId: resp.result.cmd_id,
              action: "mission-pause",
              phase,
              ackResult: wireAckResult,
              detail:
                resp.result.detail.length > 0
                  ? resp.result.detail
                  : phase === "commit_unknown"
                    ? COMMIT_UNKNOWN_BANNER_TEXT
                    : "",
              issuedMs: resp.result.issued_ms,
              updatedMs: resp.result.issued_ms,
              kvRevision: 0,
            },
            priorGraphIds: priorWithoutSelf,
          });
        }
      }
    } finally {
      store.endMissionCommand(targetKey, action, cmdToken);
    }
  }
</script>

{#if open}
  <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
  <div
    bind:this={drawerEl}
    id={drawerId}
    class="mission-drawer"
    class:draw-active={drawActive}
    class:pause-pinned={canPause}
    data-testid="mission-drawer"
    data-target-key={activeVkey ?? undefined}
    data-draw-active={drawActive ? "true" : "false"}
    role="region"
    aria-label="Mission planning and survey controls"
    onfocusin={handleDrawerFocusIn}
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
      {/if}

      <div class="ms-progress-card" data-testid="mission-progress-card">
        <div class="ms-progress-grid">
          <div class="ms-progress-row">
            <span>Vehicle State</span>
            <strong data-testid="mission-state-label"
              >{missionStateLabel}</strong
            >
          </div>
          <div class="ms-progress-row">
            <span>Active Waypoint</span>
            <strong class="ms-mono" data-testid="mission-waypoint-progress">
              {missionWaypointLabel}
            </strong>
          </div>
          <div class="ms-progress-row">
            <span>Last Reached</span>
            <strong class="ms-mono" data-testid="mission-reached-progress">
              {missionReachedLabel}
            </strong>
          </div>
        </div>
        <div
          class="ms-transfer-line"
          data-testid="mission-transfer-status"
          role="status"
        >
          {transferNotice}
        </div>
      </div>

      <div
        bind:this={executionSectionEl}
        class="ms-section ms-execution-section"
        class:sticky-active={canPause}
      >
        <div class="ms-section-head">Mission Execution</div>
        <div
          class="ms-exec-row"
          data-testid="mission-execution-row"
          role="group"
          aria-label="Mission execution actions"
        >
          {#if isPausedOnCurrentPlan}
            <button
              type="button"
              class="ms-exec-btn ms-primary"
              data-testid="mission-resume-btn"
              disabled={!canResume}
              title={resumeDisabledReason ?? undefined}
              aria-describedby={disabledReasonMetadata.idByKey.resume}
              onclick={() => handleDiscreteMissionAction("mission-continue")}
            >
              Resume
            </button>
            <button
              type="button"
              class="ms-exec-btn ms-pause-btn"
              data-testid="mission-pause-btn"
              disabled={!canPause}
              title={pauseDisabledReason ?? undefined}
              aria-describedby={disabledReasonMetadata.idByKey.pause}
              onclick={() => handleDiscreteMissionAction("mission-pause")}
            >
              Pause
            </button>
          {:else}
            <button
              type="button"
              class="ms-exec-btn ms-primary"
              data-testid="mission-start-btn"
              disabled={!canStart}
              title={startDisabledReason ?? undefined}
              aria-describedby={disabledReasonMetadata.idByKey.start}
              onclick={() => handleDiscreteMissionAction("mission-start")}
            >
              Start
            </button>
            <button
              type="button"
              class="ms-exec-btn ms-pause-btn"
              data-testid="mission-pause-btn"
              disabled={!canPause}
              title={pauseDisabledReason ?? undefined}
              aria-describedby={disabledReasonMetadata.idByKey.pause}
              onclick={() => handleDiscreteMissionAction("mission-pause")}
            >
              Pause
            </button>
            <button
              type="button"
              class="ms-chip"
              data-testid="mission-resume-btn"
              disabled={!canResume}
              title={resumeDisabledReason ?? undefined}
              aria-describedby={disabledReasonMetadata.idByKey.resume}
              onclick={() => handleDiscreteMissionAction("mission-continue")}
            >
              Resume
            </button>
          {/if}
        </div>
      </div>

      {#if isPausedOnCurrentPlan}
        <div class="ms-restart-row" data-testid="mission-restart-row">
          {#if canStart}
            {#key activeVkey}
              <details
                class="ms-restart-disclosure"
                data-testid="mission-restart-disclosure"
              >
                <summary
                  class="ms-restart-summary"
                  data-testid="mission-restart-summary"
                >
                  Restart mission…
                </summary>
                <div class="ms-restart-body">
                  <span class="ms-restart-hint">
                    Discards paused waypoint progress and restarts from WP 1.
                  </span>
                  <button
                    type="button"
                    class="ms-chip ms-restart-btn"
                    data-testid="mission-start-btn"
                    disabled={!canStart}
                    onclick={() => handleDiscreteMissionAction("mission-start")}
                  >
                    Restart from WP 1
                  </button>
                </div>
              </details>
            {/key}
          {:else}
            <button
              type="button"
              class="ms-chip"
              data-testid="mission-start-btn"
              disabled
              title={startDisabledReason ?? undefined}
              aria-describedby={disabledReasonMetadata.idByKey.start}
            >
              Restart from WP 1
            </button>
          {/if}
        </div>
      {/if}

      <div
        class="ms-plan-manage-row"
        data-testid="mission-plan-manage-row"
        role="group"
        aria-label="Stored vehicle plan actions"
      >
        <span class="ms-plan-manage-label">Vehicle Plan</span>
        <div class="ms-btn-row">
          <button
            type="button"
            class="ms-chip"
            data-testid="mission-read-btn"
            disabled={!canReadPlan}
            title={readPlanDisabledReason ?? undefined}
            aria-describedby={disabledReasonMetadata.idByKey.read}
            onclick={handleReadPlan}
          >
            {inFlightTransfer === "download" ? "Reading…" : "Read Plan"}
          </button>
          <button
            type="button"
            class="ms-chip"
            data-testid="mission-clear-btn"
            disabled={!canClearPlan}
            title={clearPlanDisabledReason ?? undefined}
            aria-describedby={disabledReasonMetadata.idByKey.clear}
            onclick={handleClearPlan}
          >
            {inFlightTransfer === "clear" ? "Clearing…" : "Clear Plan"}
          </button>
        </div>
      </div>

      {#if disabledReasonMetadata.groups.length > 0}
        <ul
          class="ms-reason-list"
          data-testid="mission-disabled-reasons"
          aria-label="Disabled mission action reasons"
        >
          {#each disabledReasonMetadata.groups as group (group.id)}
            <li id={group.id} data-testid="mission-disabled-reason-item">
              <strong>{group.labels.join(", ")}:</strong>
              {group.reason}
            </li>
          {/each}
        </ul>
      {/if}

      {#if formattedMissionCommandStatus}
        <p
          class="ms-cmd-status"
          data-testid="mission-command-status"
          title={formattedMissionCommandStatus.rawTitle}
          role="status"
        >
          {formattedMissionCommandStatus.text}
        </p>
      {/if}

      {#if formattedCommitUnknownBanner}
        <p
          class="ms-warning"
          data-testid="mission-commit-unknown-banner"
          title={formattedCommitUnknownBanner.rawTitle}
          role="alert"
        >
          {formattedCommitUnknownBanner.text}
        </p>
      {/if}

      {#if activePauseErrorBanner}
        <p
          class="ms-error"
          data-testid="mission-error-banner"
          title={activePauseErrorBanner.rawTitle}
          role="alert"
        >
          {activePauseErrorBanner.text}
        </p>
        {#if activeSecondaryErrorBanner}
          <p
            class="ms-error"
            data-testid="mission-transfer-error-banner"
            title={activeSecondaryErrorBanner.rawTitle}
            role="alert"
          >
            {activeSecondaryErrorBanner.text}
          </p>
        {/if}
      {:else if activeSecondaryErrorBanner}
        <p
          class="ms-error"
          data-testid="mission-error-banner"
          title={activeSecondaryErrorBanner.rawTitle}
          role="alert"
        >
          {activeSecondaryErrorBanner.text}
        </p>
      {/if}

      <div class="ms-section ms-survey-section">
        <div class="ms-section-head">Convex Lawnmower Area</div>
        {#if isMissionEligible && !originAnchored}
          <p class="ms-note" data-testid="mission-origin-reason" role="status">
            Map geo-origin unanchored — awaiting vehicle position fix before
            placing survey vertices.
          </p>
        {/if}
        <div class="ms-btn-row" role="group" aria-label="Survey polygon tools">
          <button
            bind:this={drawAreaBtnEl}
            type="button"
            class="ms-chip"
            data-testid="mission-draw-area-btn"
            aria-pressed={drawActive}
            disabled={!canDrawArea}
            onclick={() => {
              if (activeVkey !== null) {
                clearActiveErrors(activeVkey);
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
                clearActiveErrors(activeVkey);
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

  .mission-drawer > * {
    flex-shrink: 0;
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
    gap: 3px;
    padding: 5px 8px;
    border-radius: 5px;
    background: var(--ui-surface-inset, #0b111e);
    border: 1px solid var(--ui-border-subtle, #243248);
    font-size: var(--ui-type-meta, 12px);
  }

  .ms-progress-grid {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 3px 10px;
  }

  .ms-progress-row {
    display: inline-flex;
    align-items: baseline;
    gap: 5px;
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
    margin-top: 1px;
    padding-top: 3px;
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

  .mission-drawer.pause-pinned {
    scroll-padding-top: 56px;
    scroll-padding-bottom: 56px;
  }

  .ms-execution-section.sticky-active {
    position: sticky;
    top: 0;
    bottom: 0;
    z-index: 2;
    padding-block: 4px;
    background: var(--ui-surface-secondary, #101726);
    border-top: 1px solid var(--ui-border-subtle, #243248);
    border-bottom: 1px solid var(--ui-border-subtle, #243248);
  }

  .mission-drawer.draw-active
    .ms-execution-section.sticky-active
    .ms-section-head {
    display: none;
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

  .ms-exec-row {
    display: flex;
    flex-wrap: nowrap;
    align-items: center;
    gap: 6px;
  }

  .ms-exec-btn {
    flex: 1 1 0;
    min-width: 0;
    min-height: 32px;
    background: var(--ui-surface-elevated, #172033);
    color: var(--ui-text-primary, #f1f5f9);
    border: 1px solid var(--ui-border-strong, #475569);
    border-radius: 5px;
    padding: 5px 10px;
    font: inherit;
    font-size: var(--ui-type-meta, 12px);
    font-weight: 700;
    cursor: pointer;
  }

  .ms-pause-btn {
    border-width: 1.5px;
    border-color: var(--status-warning, #f59e0b);
    background: var(--status-warning-bg, rgba(245, 158, 11, 0.16));
    color: var(--status-warning-text, #fbbf24);
    font-weight: 800;
    letter-spacing: 0.01em;
  }

  .ms-chip {
    background: var(--ui-surface-elevated, #172033);
    color: var(--ui-text-primary, #f1f5f9);
    border: 1px solid var(--ui-border-strong, #475569);
    border-radius: 5px;
    min-height: 24px;
    padding: 3px 8px;
    font: inherit;
    font-size: var(--ui-type-meta, 12px);
    font-weight: 600;
    cursor: pointer;
  }

  @media (pointer: coarse), (max-width: 480px) {
    .ms-chip {
      min-height: 44px;
      padding: 6px 10px;
    }
  }

  .ms-primary {
    border-color: var(--ui-border-interactive, #3b82f6);
    background: var(--ui-interactive-bg, rgba(59, 130, 246, 0.22));
    color: var(--ui-text-primary, #f1f5f9);
  }

  .ms-chip:disabled,
  .ms-exec-btn:disabled {
    opacity: 0.45;
    cursor: not-allowed;
  }

  .ms-restart-row {
    display: flex;
    flex-direction: column;
    gap: 4px;
    padding-top: 5px;
    border-top: 1px dashed var(--ui-border-subtle, #243248);
  }

  .ms-restart-disclosure {
    margin: 0;
  }

  .ms-restart-summary {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    padding: 3px 8px;
    border-radius: 5px;
    border: 1px solid var(--ui-border-strong, #475569);
    background: var(--ui-surface-inset, #0b111e);
    color: var(--ui-text-secondary, #cbd5e1);
    font-size: var(--ui-type-meta, 12px);
    font-weight: 600;
    cursor: pointer;
    list-style: none;
    user-select: none;
  }

  .ms-restart-summary::-webkit-details-marker {
    display: none;
  }

  .ms-restart-summary::before {
    content: "▸";
    font-size: var(--ui-type-meta, 12px);
    line-height: 1;
  }

  .ms-restart-disclosure[open] > .ms-restart-summary::before {
    content: "▾";
  }

  .ms-restart-body {
    margin-top: 5px;
    padding: 6px 8px;
    border-radius: 5px;
    border: 1px solid var(--ui-border-subtle, #243248);
    background: var(--ui-surface-inset, #0b111e);
    display: flex;
    flex-direction: column;
    align-items: flex-start;
    gap: 5px;
  }

  .ms-restart-hint {
    font-size: var(--ui-type-meta, 12px);
    line-height: 1.3;
    color: var(--ui-text-secondary, #cbd5e1);
  }

  .ms-restart-btn {
    border-color: var(--status-warning, #f59e0b);
    background: var(--status-warning-bg, rgba(245, 158, 11, 0.16));
    color: var(--status-warning-text, #fbbf24);
  }

  .ms-plan-manage-row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 6px 8px;
    padding-top: 5px;
    border-top: 1px solid var(--ui-border-subtle, #243248);
  }

  .ms-plan-manage-label {
    font-size: var(--ui-type-meta, 12px);
    color: var(--ui-text-secondary, #cbd5e1);
    font-weight: 600;
  }

  .ms-reason-list {
    margin: 0;
    padding: 5px 7px 5px 18px;
    border-radius: 5px;
    background: var(--ui-surface-inset, #0b111e);
    border: 1px solid var(--ui-border-subtle, #243248);
    color: var(--ui-text-secondary, #cbd5e1);
    font-size: var(--ui-type-meta, 12px);
    line-height: 1.35;
    display: flex;
    flex-direction: column;
    gap: 2px;
  }

  .ms-reason-list strong {
    color: var(--ui-text-primary, #f1f5f9);
    font-weight: 700;
  }

  @media (pointer: coarse), (max-width: 480px) {
    .ms-exec-btn,
    .ms-restart-summary {
      min-height: 44px;
    }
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
