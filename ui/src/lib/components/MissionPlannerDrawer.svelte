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
    type VehicleCommandRecord,
    createControlClient,
    isDefinitelyNonMutatingMissionRefusal,
    resolveCommandRecordEndpoint,
    resolveLiveActuationSafety,
    validateMissionClearResponse,
    validateMissionUploadResponse,
  } from "$lib/control/actuation.svelte";
  import type { GeoCoord } from "$lib/director/annotations";
  import {
    type FleetFreshnessContext,
    deriveControlButtonEnablement,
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
    resolveVehicleKey,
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
    now = () => Date.now(),
  }: Props = $props();

  const resolvedClient = $derived(controlClient ?? createControlClient());

  const DEFAULT_SPACING_INPUT = "10";
  const DEFAULT_HEADING_INPUT = "0";

  interface DrawerErrorBanner {
    readonly text: string;
    readonly rawTitle?: string;
  }

  type MissionControlSource =
    "upload" | "clear" | "mission-start" | "mission-pause" | "mission-continue";

  type StoredDrawerError =
    | {
        readonly kind: "validation";
        readonly text: string;
        readonly rawTitle?: string;
      }
    | {
        readonly kind: "control";
        readonly source: MissionControlSource;
        readonly error: ControlErrorDetail;
        readonly priorCommandId?: string | null;
      };

  interface DisabledReasonGroup {
    readonly id: string;
    readonly labels: readonly string[];
    readonly reason: string;
  }

  let nextTransferToken = 1;
  const activeTransferByKey = new SvelteMap<
    string,
    { readonly token: number; readonly kind: "upload" | "clear" }
  >();
  const surveyParamsByKey = new SvelteMap<
    string,
    { readonly spacingInput: string; readonly headingInput: string }
  >();
  const errorByKey = new SvelteMap<string, StoredDrawerError | null>();
  const transferNoticeByKey = new SvelteMap<string, string | null>();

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

  const latestMissionCommand = $derived.by(() => {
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

  const submittingMissionAction = $derived<
    "mission-start" | "mission-pause" | "mission-continue" | null
  >(
    submittingActionForVehicle === "mission-start" ||
      submittingActionForVehicle === "mission-pause" ||
      submittingActionForVehicle === "mission-continue"
      ? submittingActionForVehicle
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

  const panelButtonStates = $derived(
    liveSafety
      ? deriveControlButtonEnablement({
          linkTier: liveSafety.linkTier,
          canIssueStandardCommand: liveSafety.canIssueStandardCommand,
          canEmergencyDisarm: liveSafety.canEmergencyDisarm,
          authorityPreempted: liveSafety.isHardwarePreempted,
          armed: liveSafety.armed,
          isCommandPending: isAnyCommandPendingForVehicle,
          submittingAction: submittingActionForVehicle,
          signingMotionBlocked: signingGateReason !== null,
        })
      : null,
  );

  const effectiveLocalError = $derived.by<StoredDrawerError | null>(() => {
    if (!localError) {
      return null;
    }
    if (
      localError.kind === "control" &&
      localError.source !== "upload" &&
      localError.source !== "clear" &&
      localError.priorCommandId !== undefined &&
      latestMissionCommand !== null &&
      latestMissionCommand.id !== localError.priorCommandId
    ) {
      return null;
    }
    return localError;
  });

  const hasStoredOrUploadedMission = $derived(
    committedWaypoints !== null ||
      (missionProgress?.hasMission === true &&
        missionProgress.state !== "no-mission" &&
        missionProgress.total > 0 &&
        missionProgress.total <= 128),
  );

  const isPausedOnCurrentPlan = $derived(
    Boolean(
      (committedWaypoints === null || committedProgressAttributed) &&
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
      return "2D survey missions support Rover and Surface Boat only — select a Rover or Surface Boat.";
    }
    if (!isSitlLocal) {
      return `Mission execution requires a sitl-local link (current link: ${effectiveLinkTier ?? "unknown"}).`;
    }
    if (!liveSafety) {
      return "Vehicle telemetry is not ready — wait for live vehicle state.";
    }
    if (liveSafety.linkLost) {
      return "Vehicle telemetry link lost — wait for link recovery.";
    }
    if (liveSafety.authority === "direct-crsf-override") {
      return "RC pilot override is active — return control to the ground station first.";
    }
    if (liveSafety.authority === "mcu-failsafe") {
      return "Vehicle failsafe is active — clear failsafe before running a mission.";
    }
    if (!liveSafety.canIssueStandardCommand || liveSafety.isHardwarePreempted) {
      return "Vehicle is unavailable for mission commands.";
    }
    if (inFlightTransfer === "upload") {
      return "Plan upload in progress — wait for read-back confirmation.";
    }
    if (inFlightTransfer === "clear") {
      return "Plan clear in progress — wait for confirmation.";
    }
    if (isAnyCommandPendingForVehicle) {
      return "Command pending — wait for vehicle confirmation.";
    }
    if (signingGateReason !== null) {
      switch (signingGateReason) {
        case "status_pending":
          return "Checking signed control warm-up — wait for status check.";
        case "warmup_holdoff":
          return "Signed control 5-second warm-up active — wait for holdoff to finish.";
        case "clock_sync_unlocked":
          return "Vehicle clock sync is unlocked — wait for clock sync lock.";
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
      return "2D survey missions support Rover and Surface Boat only — select a Rover or Surface Boat.";
    }
    if (!isSitlLocal) {
      return `Mission execution requires a sitl-local link (current link: ${effectiveLinkTier ?? "unknown"}).`;
    }
    if (!liveSafety) {
      return "Vehicle telemetry is not ready — wait for live vehicle state.";
    }
    if (liveSafety.linkLost) {
      return "Vehicle telemetry link lost — wait for link recovery.";
    }
    if (liveSafety.authority === "direct-crsf-override") {
      return "RC pilot override is active — pilot holds control.";
    }
    if (liveSafety.authority === "mcu-failsafe" && liveSafety.armed) {
      return panelButtonStates?.disarm
        ? "Vehicle failsafe is active — use emergency Disarm in Control Panel if needed."
        : "Vehicle failsafe is active — mission commands are unavailable.";
    }
    if (!liveSafety.canIssueStandardCommand) {
      return "Vehicle is unavailable for mission commands.";
    }
    if (hasInFlightPauseForVehicle) {
      return "Pause command pending — wait for vehicle confirmation.";
    }
    if (!(
      missionProgress?.state === "active" ||
      hasPendingStartOrContinue ||
      (!missionProgress?.hasMission && committedWaypoints !== null)
    )) {
      if (missionProgress?.state === "paused") {
        return "Mission is already paused.";
      }
      if (!hasStoredOrUploadedMission) {
        return canUpload
          ? "No mission plan loaded — click Upload Plan first."
          : "No mission plan loaded — draw, generate, and upload a plan first.";
      }
      if (missionProgress?.state === "complete") {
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
    if (
      !(committedWaypoints !== null && !committedProgressAttributed) &&
      missionProgress?.state === "active"
    ) {
      return canPause
        ? "Mission is already running — click Pause to hold position."
        : "Mission is already running.";
    }
    if (!hasStoredOrUploadedMission) {
      if (!liveSafety?.armed) {
        return panelButtonStates?.arm
          ? "Vehicle is not armed and no plan is loaded — upload a survey plan and arm the vehicle in Control Panel first."
          : "Vehicle is not armed and no plan is loaded — upload a survey plan and wait until the vehicle is armed first.";
      }
      return canUpload
        ? "No mission plan loaded — click Upload Plan first."
        : "No mission plan loaded — draw, generate, and upload a plan first.";
    }
    if (!liveSafety?.armed) {
      return panelButtonStates?.arm
        ? "Vehicle is not armed — arm the vehicle in Control Panel first."
        : "Vehicle is not armed — wait until arming is available in Control Panel.";
    }
    return null;
  });

  const canStart = $derived(startDisabledReason === null);

  const resumeDisabledReason = $derived.by<string | null>(() => {
    const sharedReason = resolveSharedMotionDisabledReason();
    if (sharedReason !== null) {
      return sharedReason;
    }
    const armAdvice = panelButtonStates?.arm
      ? "arm the vehicle in Control Panel first."
      : "wait until arming is available in Control Panel.";
    if (!isPausedOnCurrentPlan) {
      if (missionProgress?.state === "active") {
        return canPause
          ? "Mission is already running — click Pause to hold position."
          : "Mission is already running.";
      }
      if (!hasStoredOrUploadedMission) {
        if (!liveSafety?.armed) {
          return panelButtonStates?.arm
            ? "Vehicle is not armed and no plan is loaded — upload a survey plan and arm the vehicle in Control Panel first."
            : "Vehicle is not armed and no plan is loaded — upload a survey plan and wait until the vehicle is armed first.";
        }
        return canUpload
          ? "No mission plan loaded — click Upload Plan first."
          : "No mission plan loaded — draw, generate, and upload a plan first.";
      }
      if (!liveSafety?.armed) {
        if (committedWaypoints !== null && !committedProgressAttributed) {
          return `New plan uploaded and vehicle is not armed — ${armAdvice}`;
        }
        if (missionProgress?.state === "complete") {
          return `Mission is complete and vehicle is not armed — ${armAdvice}`;
        }
        return `Mission is not paused and vehicle is not armed — ${armAdvice}`;
      }
      if (canStart) {
        if (committedWaypoints !== null && !committedProgressAttributed) {
          return "New plan uploaded — click Start to run from WP 1.";
        }
        if (missionProgress?.state === "complete") {
          return "Mission is complete — click Start to run again from WP 1.";
        }
        return "Mission is not paused — click Start to begin from WP 1.";
      }
      return "Mission is not paused — check Vehicle State before starting.";
    }
    if (!liveSafety?.armed) {
      return `Vehicle is not armed — ${armAdvice}`;
    }
    return null;
  });

  const canResume = $derived(resumeDisabledReason === null);

  // Keep Clear Plan enabled whenever a plan is uploaded or SKG reports a
  // stored/active mission so attempting clear during Active exercises and
  // surfaces the vehicle's 409 MAV_MISSION_DENIED rejection banner.
  const clearPlanDisabledReason = $derived.by<string | null>(() => {
    if (!is2DSupportedDomain) {
      return "2D survey missions support Rover and Surface Boat only — select a Rover or Surface Boat.";
    }
    if (!isSitlLocal) {
      return `Mission execution requires a sitl-local link (current link: ${effectiveLinkTier ?? "unknown"}).`;
    }
    if (typeof resolvedClient.clearMission !== "function") {
      return "Plan clear is unavailable on this control client.";
    }
    if (inFlightTransfer === "clear") {
      return "Plan clear in progress — wait for confirmation.";
    }
    if (inFlightTransfer === "upload") {
      return "Plan upload in progress — wait for read-back confirmation.";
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
      readonly key: "start" | "pause" | "resume" | "clear";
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
      { key: "clear", label: "Clear Plan", reason: clearPlanDisabledReason },
    ];
    const groups: Array<{
      readonly id: string;
      readonly labels: string[];
      readonly reason: string;
    }> = [];
    const idByKey: Partial<
      Record<"start" | "pause" | "resume" | "clear", string>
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

  function joinNaturalOptions(options: readonly string[]): string {
    if (options.length <= 1) {
      return options[0] ?? "";
    }
    if (options.length === 2) {
      return `${options[0]} or ${options[1]}`;
    }
    return `${options.slice(0, -1).join(", ")}, or ${options[options.length - 1]}`;
  }

  const isMissionStillRunning = $derived(
    missionProgress?.state === "active" || hasPendingStartOrContinue,
  );

  const isPausePending = $derived(
    hasInFlightPauseForVehicle ||
      (latestMissionCommand?.action === "mission-pause" &&
        latestMissionCommand.phase === "pending"),
  );

  function describeStopNextSteps(): string {
    const stopOptions: string[] = [];
    if (canPause) {
      stopOptions.push("click Pause");
    }
    if (panelButtonStates?.holdPosition) {
      stopOptions.push("use Hold Position in Control Panel");
    }
    if (panelButtonStates?.disarm) {
      stopOptions.push("use Disarm in Control Panel");
    }
    if (stopOptions.length > 0) {
      return `Check Vehicle State (${missionStateLabel}) and vehicle motion on the HUD — ${joinNaturalOptions(stopOptions)} if an immediate stop is needed.`;
    }
    return `Check Vehicle State (${missionStateLabel}), vehicle motion on the HUD, and link or authority status before sending another command.`;
  }

  function describeAvailableMissionNextSteps(): string {
    if (!isMissionEligible) {
      return `Vehicle State is ${missionStateLabel} — mission controls are unavailable on this vehicle or link tier (see reason above).`;
    }
    if (isPausedOnCurrentPlan) {
      const actions: string[] = [];
      if (canResume) {
        actions.push("click Resume to continue");
      }
      if (canStart) {
        actions.push("open Restart mission… to restart from WP 1");
      }
      if (canClearPlan) {
        actions.push("click Clear Plan to remove the route");
      }
      if (actions.length > 0) {
        return `Vehicle State is Paused — ${joinNaturalOptions(actions)}.`;
      }
      if (!liveSafety?.armed) {
        return panelButtonStates?.arm
          ? "Vehicle State is Paused — arm the vehicle in Control Panel before continuing."
          : "Vehicle State is Paused — check disabled action reasons above and Control Panel readiness before continuing.";
      }
      return "Vehicle State is Paused — check disabled action reasons above before continuing.";
    }
    if (canPause && !canStart) {
      return `Vehicle State is ${missionStateLabel} — monitor waypoint progress or click Pause to hold position.`;
    }
    if (canStart) {
      const actions: string[] = ["click Start to run from WP 1"];
      if (canPause) {
        actions.push("click Pause to hold position");
      }
      if (canClearPlan) {
        actions.push("click Clear Plan to remove the route");
      }
      if (committedWaypoints !== null && !committedProgressAttributed) {
        return `Replacement plan uploaded (Vehicle State: ${missionStateLabel}) — ${joinNaturalOptions(actions)}.`;
      }
      return `Vehicle State is ${missionStateLabel} — ${joinNaturalOptions(actions)}.`;
    }
    if (!hasStoredOrUploadedMission) {
      if (canUpload) {
        if (!liveSafety?.armed) {
          return panelButtonStates?.arm
            ? `Vehicle State is ${missionStateLabel} — click Upload Plan to load the staged route, and arm the vehicle in Control Panel before starting.`
            : `Vehicle State is ${missionStateLabel} — click Upload Plan to load the staged route, and check disabled action reasons above before starting.`;
        }
        return `Vehicle State is ${missionStateLabel} — click Upload Plan to load the staged route.`;
      }
      if (!liveSafety?.armed && panelButtonStates?.arm) {
        return `Vehicle State is ${missionStateLabel} — draw, generate, and upload a survey plan and arm the vehicle in Control Panel before starting.`;
      }
      return `Vehicle State is ${missionStateLabel} — draw, generate, and upload a survey plan to run a mission.`;
    }
    if (!liveSafety?.armed) {
      if (panelButtonStates?.arm) {
        return `Vehicle State is ${missionStateLabel} — arm the vehicle in Control Panel before starting${canClearPlan ? ", or click Clear Plan to remove the route" : ""}.`;
      }
      return `Vehicle State is ${missionStateLabel} — check disabled action reasons above and Control Panel readiness before starting${canClearPlan ? ", or click Clear Plan to remove the route" : ""}.`;
    }
    if (canClearPlan) {
      return `Vehicle State is ${missionStateLabel} — check disabled action reasons above, or click Clear Plan to remove the route.`;
    }
    return `Check Vehicle State (${missionStateLabel}) and disabled action reasons above before acting.`;
  }

  function formatMissionControlError(
    source: MissionControlSource,
    err: ControlErrorDetail,
  ): DrawerErrorBanner {
    const rawTitle = `${err.message} (${err.code})`;
    const isTransfer = source === "upload" || source === "clear";
    const execLabel = isTransfer ? null : formatMissionActionName(source);

    if (
      err.code === "malformed_response" ||
      err.code === "response_encode_error" ||
      err.code === "http_200" ||
      (err.status >= 200 && err.status < 300)
    ) {
      if (execLabel !== null) {
        return {
          text: `Received an unreadable host response for ${execLabel} — command delivery could not be verified and the vehicle may already be acting on it. Check Vehicle State (${missionStateLabel}) and vehicle motion on the HUD before sending another command.`,
          rawTitle,
        };
      }
      return {
        text: `Received an unreadable or mismatched mission response from the host — vehicle plan state could not be verified. Check Vehicle State (${missionStateLabel}) before uploading or clearing the plan again.`,
        rawTitle,
      };
    }

    if (
      err.code === "network_error" ||
      err.code === "transport_unavailable" ||
      err.status === 0
    ) {
      if (execLabel !== null) {
        return {
          text:
            err.code === "transport_unavailable"
              ? `Control link transport failed while sending ${execLabel} — command delivery could not be verified. Check Vehicle State (${missionStateLabel}) and vehicle motion on the HUD before sending another command.`
              : `Lost connection or reply while sending ${execLabel} — the command may already have reached the vehicle. Check Vehicle State (${missionStateLabel}) and vehicle motion on the HUD before sending another command.`,
          rawTitle,
        };
      }
      return {
        text: `Connection to the control service failed during plan ${source} — vehicle plan state could not be verified. Check Vehicle State (${missionStateLabel}) once connectivity recovers before uploading or clearing the plan.`,
        rawTitle,
      };
    }

    if (err.code === "mission_commit_unknown") {
      if (execLabel !== null) {
        return {
          text: `${execLabel} timed out before confirmation — command outcome is uncertain. Check Vehicle State (${missionStateLabel}) and vehicle motion on the HUD before sending another command.`,
          rawTitle,
        };
      }
      return {
        text:
          source === "clear"
            ? `Plan clear timed out before read-back confirmation — vehicle plan state is uncertain. Check Vehicle State (${missionStateLabel})${isMissionStillRunning ? (canPause ? ", click Pause if running," : ", wait for Vehicle State to leave Active,") : ""} before clearing the plan again.`
            : `Plan upload timed out before read-back confirmation — vehicle plan state is uncertain. Check Vehicle State (${missionStateLabel}) once the link is steady before uploading the plan again.`,
        rawTitle,
      };
    }

    switch (err.code) {
      case "mission_denied":
        if (source === "clear") {
          if (isMissionStillRunning) {
            if (canPause && canClearPlan) {
              return {
                text: "Cannot clear the plan while the mission is running. Click Pause first, then click Clear Plan.",
                rawTitle,
              };
            }
            if (canPause) {
              return {
                text: "Cannot clear the plan while the mission is running. Click Pause first and wait for Vehicle State to leave Active before clearing the plan.",
                rawTitle,
              };
            }
            if (isPausePending) {
              return {
                text: "Cannot clear the plan while the mission is running. Pause is pending — wait for Vehicle State to leave Active before clearing the plan.",
                rawTitle,
              };
            }
            return {
              text: "Cannot clear the plan while the mission is running, and Pause is currently unavailable. Wait for Vehicle State to leave Active before clearing the plan.",
              rawTitle,
            };
          }
          if (canClearPlan) {
            return {
              text: `Vehicle denied the earlier plan clear while running. Vehicle State is now ${missionStateLabel} — click Clear Plan to remove the route.`,
              rawTitle,
            };
          }
          return {
            text: `Vehicle denied the earlier plan clear while running. Check Vehicle State (${missionStateLabel}) before clearing the plan.`,
            rawTitle,
          };
        }
        if (source === "upload") {
          if (isMissionStillRunning) {
            if (canPause && canUpload) {
              return {
                text: "Cannot upload a plan while the mission is running. Click Pause first, then click Upload Plan.",
                rawTitle,
              };
            }
            if (canPause) {
              return {
                text: "Cannot upload a plan while the mission is running. Click Pause first, then stage and generate a survey sweep before uploading.",
                rawTitle,
              };
            }
            if (isPausePending) {
              return {
                text: "Cannot upload a plan while the mission is running. Pause is pending — wait for Vehicle State to leave Active before uploading a plan.",
                rawTitle,
              };
            }
            return {
              text: "Cannot upload a plan while the mission is running, and Pause is currently unavailable. Wait for Vehicle State to leave Active before uploading a plan.",
              rawTitle,
            };
          }
          if (canUpload) {
            return {
              text: `Vehicle denied the earlier plan upload while running. Vehicle State is now ${missionStateLabel} — click Upload Plan to load the staged route.`,
              rawTitle,
            };
          }
          return {
            text: `Vehicle denied the earlier plan upload while running. Vehicle State is now ${missionStateLabel} — stage and generate a survey sweep before uploading.`,
            rawTitle,
          };
        }
        return {
          text: `Vehicle denied ${execLabel ?? "the mission request"}. ${execLabel === "Pause" ? describeStopNextSteps() : describeAvailableMissionNextSteps()}`,
          rawTitle,
        };
      case "mission_transfer_in_flight":
        return {
          text: "Another plan transfer is already in progress on this vehicle. Wait for it to finish and check Vehicle State before acting.",
          rawTitle,
        };
      case "mission_cancelled":
        if (isMissionStillRunning) {
          if (canPause) {
            return {
              text: "Plan transfer was cancelled because a mission started on the vehicle. Click Pause and wait for Vehicle State to leave Active before retrying the transfer.",
              rawTitle,
            };
          }
          if (isPausePending) {
            return {
              text: "Plan transfer was cancelled because a mission started on the vehicle. Pause is pending — wait for Vehicle State to leave Active before retrying the transfer.",
              rawTitle,
            };
          }
          return {
            text: "Plan transfer was cancelled because a mission started on the vehicle. Wait for Vehicle State to leave Active before retrying the transfer.",
            rawTitle,
          };
        }
        if (source === "upload") {
          return {
            text: canUpload
              ? `Plan upload was cancelled earlier while running. Vehicle State is now ${missionStateLabel} — click Upload Plan to load the staged route.`
              : `Plan upload was cancelled earlier while running. Vehicle State is now ${missionStateLabel} — stage and generate a survey sweep before uploading.`,
            rawTitle,
          };
        }
        return {
          text: canClearPlan
            ? `Plan clear was cancelled earlier while running. Vehicle State is now ${missionStateLabel} — click Clear Plan to remove the route.`
            : `Plan clear was cancelled earlier while running. Check Vehicle State (${missionStateLabel}) before clearing the plan.`,
          rawTitle,
        };
      case "mission_no_space":
      case "mission_count_exceeds_limit":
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
          text: panelButtonStates?.arm
            ? "Vehicle was not armed. Arm the vehicle in Control Panel and check Vehicle State before starting or resuming."
            : "Vehicle was not armed. Check Vehicle State and Control Panel readiness until the vehicle is armed before starting or resuming.",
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
        if (execLabel !== null) {
          return {
            text: `Could not verify ${execLabel} outcome from the host. Check Vehicle State (${missionStateLabel}) and vehicle motion on the HUD before sending another command.`,
            rawTitle,
          };
        }
        return {
          text: `Plan ${source} could not be verified. Check Vehicle State (${missionStateLabel}) before uploading or clearing the plan again.`,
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
    let rejectionLead: string;
    if (rec.ackResult === 1) {
      rejectionLead = `Vehicle temporarily rejected ${actionLabel}.`;
    } else if (rec.ackResult === 3) {
      rejectionLead = `Vehicle reported ${actionLabel} unsupported.`;
    } else if (rec.ackResult === 4) {
      rejectionLead = `Vehicle failed to execute ${actionLabel}.`;
    } else {
      rejectionLead = `Vehicle denied ${actionLabel}.`;
    }
    const nextStep =
      action === "mission-pause"
        ? describeStopNextSteps()
        : describeAvailableMissionNextSteps();
    return {
      text: `${rejectionLead} ${nextStep}`,
      rawTitle,
    };
  }

  const activeErrorBanner = $derived.by<DrawerErrorBanner | null>(() => {
    if (effectiveLocalError) {
      if (effectiveLocalError.kind === "validation") {
        return {
          text: effectiveLocalError.text,
          ...(effectiveLocalError.rawTitle !== undefined
            ? { rawTitle: effectiveLocalError.rawTitle }
            : {}),
        };
      }
      return formatMissionControlError(
        effectiveLocalError.source,
        effectiveLocalError.error,
      );
    }
    if (
      submittingMissionAction === null &&
      latestMissionCommand?.phase === "rejected"
    ) {
      return formatRejectedMissionCommand(latestMissionCommand);
    }
    return null;
  });

  const hasActiveExecutionControlError = $derived(
    effectiveLocalError !== null &&
      effectiveLocalError.kind === "control" &&
      effectiveLocalError.source !== "upload" &&
      effectiveLocalError.source !== "clear",
  );

  const formattedCommitUnknownBanner = $derived.by<{
    readonly text: string;
    readonly rawTitle: string;
  } | null>(() => {
    if (submittingMissionAction !== null || hasActiveExecutionControlError) {
      return null;
    }
    const rec = latestMissionCommand;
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
    const stopTail =
      action === "mission-pause" && panelButtonStates?.holdPosition
        ? ", or use Hold Position in Control Panel if an immediate stop is needed"
        : "";
    return {
      text: `${COMMIT_UNKNOWN_BANNER_TEXT} No confirmation arrived for ${actionLabel} — check Vehicle State (${missionStateLabel}) and vehicle motion on the HUD before sending another command${stopTail}.`,
      rawTitle,
    };
  });

  const formattedMissionCommandStatus = $derived.by<{
    readonly text: string;
    readonly rawTitle: string;
  } | null>(() => {
    if (submittingMissionAction !== null) {
      const submittingLabel = formatMissionActionName(submittingMissionAction);
      const rawTitle = `${submittingMissionAction}: pending`;
      if (submittingMissionAction === "mission-pause") {
        return {
          text: "Pause command sent — waiting for vehicle confirmation. Check Vehicle State and vehicle motion on the HUD.",
          rawTitle,
        };
      }
      return {
        text: canPause
          ? `${submittingLabel} command sent — waiting for vehicle confirmation, or click Pause to stop.`
          : `${submittingLabel} command sent — waiting for vehicle confirmation. Check Vehicle State on the drawer and HUD.`,
        rawTitle,
      };
    }
    const rec = latestMissionCommand;
    if (!rec || rec.phase === "rejected" || rec.phase === "commit_unknown") {
      return null;
    }
    if (effectiveLocalError !== null && rec.phase !== "pending") {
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
      if (action === "mission-pause") {
        return {
          text: "Pause command sent — waiting for vehicle confirmation. Check Vehicle State and vehicle motion on the HUD.",
          rawTitle,
        };
      }
      return {
        text: canPause
          ? `${actionLabel} command sent — waiting for vehicle confirmation, or click Pause to stop.`
          : `${actionLabel} command sent — waiting for vehicle confirmation. Check Vehicle State on the drawer and HUD.`,
        rawTitle,
      };
    }

    if (rec.phase === "preempted") {
      const detail = rec.detail ?? "";
      let interruptionLead: string;
      if (/link[ _-]lost|link loss/i.test(detail)) {
        interruptionLead = `${actionLabel} command was interrupted by telemetry link loss before confirmation.`;
      } else if (/superseded/i.test(detail)) {
        interruptionLead = `${actionLabel} command was superseded before confirmation.`;
      } else if (/preempted by/i.test(detail)) {
        interruptionLead = `${actionLabel} command was interrupted by a control authority change before confirmation.`;
      } else {
        interruptionLead = `${actionLabel} command was interrupted before confirmation.`;
      }
      const nextStep =
        action === "mission-pause"
          ? describeStopNextSteps()
          : describeAvailableMissionNextSteps();
      return {
        text: `${interruptionLead} ${nextStep}`,
        rawTitle,
      };
    }

    const receiptVerb =
      rec.ackResult === 0 ? "accepted by vehicle" : "confirmed";
    return {
      text: `${actionLabel} command ${receiptVerb}. ${describeAvailableMissionNextSteps()}`,
      rawTitle,
    };
  });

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
      errorByKey.set(activeVkey, {
        kind: "validation",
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
      errorByKey.set(activeVkey, {
        kind: "validation",
        text: res.message,
        rawTitle: res.code,
      });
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
          "Vehicle plan state indeterminate after transfer — re-upload or clear plan to resync",
        );
        onCommittedUpdate(targetKey, null, {
          kind: "indeterminate",
          count: 0,
        });
        if (!resp.ok) {
          errorByKey.set(targetKey, {
            kind: "control",
            source: "upload",
            error: resp.error,
          });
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
            "Vehicle plan state indeterminate after transfer failure — re-upload or clear plan to resync",
          );
          onCommittedUpdate(targetKey, null, {
            kind: "indeterminate",
            count: 0,
          });
        }
        errorByKey.set(targetKey, {
          kind: "control",
          source: "upload",
          error: resp.error,
        });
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
          "Vehicle plan state indeterminate after transfer — re-upload or clear plan to resync",
        );
        onCommittedUpdate(targetKey, null, {
          kind: "indeterminate",
          count: 0,
        });
        if (!resp.ok) {
          errorByKey.set(targetKey, {
            kind: "control",
            source: "clear",
            error: resp.error,
          });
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
            "Vehicle plan state indeterminate after transfer failure — re-upload or clear plan to resync",
          );
          onCommittedUpdate(targetKey, null, {
            kind: "indeterminate",
            count: 0,
          });
        }
        errorByKey.set(targetKey, {
          kind: "control",
          source: "clear",
          error: resp.error,
        });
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
    const priorCommandId = latestMissionCommand?.id ?? null;
    errorByKey.delete(targetKey);
    const resp = await actuationController.sendDiscreteCommand(
      commandableVehicle,
      action,
      {},
      freshnessContext,
    );
    if (!resp.ok) {
      if (
        activeVkey === targetKey &&
        (latestMissionCommand?.id ?? null) !== priorCommandId
      ) {
        return;
      }
      errorByKey.set(targetKey, {
        kind: "control",
        source: action,
        error: resp.error,
        priorCommandId,
      });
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

      {#if activeErrorBanner}
        <p
          class="ms-error"
          data-testid="mission-error-banner"
          title={activeErrorBanner.rawTitle}
          role="alert"
        >
          {activeErrorBanner.text}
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
    align-items: center;
    justify-content: space-between;
    gap: 8px;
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
