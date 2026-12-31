<!--
  SPDX-License-Identifier: MIT
  Copyright (c) 2026 boxbotix
-->
<script lang="ts">
  import { onMount, tick } from "svelte";
  import {
    type ActuationController,
    COMMIT_UNKNOWN_BANNER_TEXT,
    type ControlClient,
    type DiscreteCommandAction,
    type DiscreteCommandPhase,
    type LiveActuationSafety,
    type TeleopFrame,
    createActuationController,
    resolveCommandRecordEndpoint,
    resolveLiveActuationSafety,
  } from "$lib/control/actuation.svelte";
  import { buildStoreVehicleCollisionIndex } from "$lib/hud/store-bindings";
  import {
    type ActiveVehicleControlPanelState,
    type DisarmGuardMode,
    type FleetFreshnessContext,
    HARDWARE_ARM_SWITCH_REASON,
    HOLD_CONFIRM_DURATION_MS,
    type P2ReadinessState,
    type VehicleCollisionIndex,
    deriveControlButtonEnablement,
    formatAuthorityBadge,
    formatCompactObservationAge,
    formatLiveVideoStaleCopy,
    formatVehicleTargetTag,
    resolveVehicleEndpoint,
  } from "$lib/hud/view-model";
  import {
    isVehicleEntity,
    type SkgStore,
    type VehicleEntityState,
  } from "$lib/stores/skg.svelte";
  import type { TelemetryStore } from "$lib/stores/telemetry.svelte";
  import {
    type ControlAuthority,
    formatVehicleKey,
    isEndpointVehicleKey,
    parseVehicleEntityId,
    resolveVehicleKey,
  } from "$lib/uxs";

  interface Props {
    vehicle: VehicleEntityState;
    telemetryStore: TelemetryStore;
    skgStore: SkgStore;
    freshnessContext?: FleetFreshnessContext;
    collisionIndex?: VehicleCollisionIndex | null;
    videoLive?: boolean;
    compactSafetyOnly?: boolean;
    onControlStateChange?: (
      next: ActiveVehicleControlPanelState | null,
    ) => void;
    client?: ControlClient;
    controller?: ActuationController;
    now?: () => number;
  }

  let {
    vehicle,
    telemetryStore,
    skgStore,
    freshnessContext,
    collisionIndex = null,
    videoLive = false,
    compactSafetyOnly = false,
    onControlStateChange,
    client,
    controller: externalController,
    now,
  }: Props = $props();

  let ownedController: ActuationController | null = null;
  function getPanelController(): ActuationController {
    if (!ownedController) {
      ownedController = createActuationController({
        telemetryStore,
        skgStore,
        client,
        now,
      });
    }
    return ownedController;
  }

  const controller = $derived(externalController ?? getPanelController());

  let ws1GuardFlipTick = $state(0);

  const safety = $derived.by(() => {
    void ws1GuardFlipTick;
    return resolveLiveActuationSafety(
      vehicle,
      telemetryStore,
      skgStore,
      freshnessContext,
      now?.(),
    );
  });

  const vehicleKey = $derived(resolveVehicleKey(vehicle));

  const canUseBodyNed = $derived(
    controller.activeVehicleKey === vehicleKey
      ? controller.hasAttitude
      : safety.hasAttitude,
  );

  const signingMotionBlocked = $derived(
    controller.signingMotionGateReason !== null,
  );

  let trackedVehicleKey: string | null = null;
  $effect(() => {
    const current = readCurrentVehicleProp();
    const nextVehicleKey = current ? resolveVehicleKey(current) : null;
    if (
      trackedVehicleKey !== null &&
      nextVehicleKey !== null &&
      trackedVehicleKey !== nextVehicleKey
    ) {
      if (pendingToggleIntent?.kind === "engage") {
        pendingToggleIntent = {
          kind: "cancelled",
          vehicleKey: pendingToggleIntent.vehicleKey,
          sysid: pendingToggleIntent.sysid,
          session: null,
        };
        if (engagePointerId !== null) {
          pointerIntentConsumed = true;
        }
        if (activeButtonKey !== null) {
          buttonKeyConsumed = true;
        }
        suppressPadBlur = false;
      }
    }
    trackedVehicleKey = nextVehicleKey;
    controller.reconcileVehicle(current, freshnessContext);
  });

  let panelSectionEl: HTMLElement | undefined = $state();
  let armBtnEl: HTMLButtonElement | undefined = $state();
  let disarmBtnEl: HTMLButtonElement | undefined = $state();
  let teleopSectionEl: HTMLDivElement | undefined = $state();
  let sitlSectionEl: HTMLDivElement | undefined = $state();
  let padEl: HTMLDivElement | undefined = $state();
  $effect(() => {
    const currentPad = padEl;
    if (!currentPad) {
      return;
    }
    return () => {
      activePointerId = null;
      controller.resetStickState();
    };
  });
  let engageBtnEl: HTMLButtonElement | undefined = $state();
  let frameSelectEl: HTMLSelectElement | undefined = $state();
  let sitlToggleEl: HTMLButtonElement | undefined = $state();
  let sitlDrawerEl: HTMLDivElement | undefined = $state();
  let sitlLabOpen = $state(false);
  let currentNorthMps = $state("1.5");
  let currentEastMps = $state("1.2");
  let activePointerId: number | null = null;
  let engagePointerId: number | null = null;
  let pointerIntentConsumed = false;
  let suppressPadBlur = false;
  let activeButtonKey: string | null = null;
  let buttonKeyConsumed = false;
  let buttonKeyReleased = false;
  let pendingToggleIntent: {
    readonly kind: "disengage" | "engage" | "cancelled";
    readonly vehicleKey: string;
    readonly sysid: number;
    readonly session: string | null;
  } | null = null;

  type GuardedAction = "arm" | "disarm";

  interface BoundActionPress {
    readonly id: number;
    readonly action: GuardedAction;
    readonly entityId: string;
    readonly vehicleKey: string;
    readonly sysid: number;
    readonly initialMode: DisarmGuardMode;
    readonly source: "pointer" | "keyboard";
    readonly pointerId: number | null;
    readonly key: "Enter" | "Space" | null;
    lastSeenAuthority: ControlAuthority;
    lastSeenLinkLost: boolean;
    settled: "active" | "cancelled" | "completed";
    released: boolean;
    deadlineTimer: ReturnType<typeof setTimeout> | null;
  }

  let pressSeq = 0;
  let activePress = $state<BoundActionPress | null>(null);
  let lastObservedDisarmMode: DisarmGuardMode | null = null;

  function clearPressDeadline(press: BoundActionPress | null): void {
    if (press && press.deadlineTimer !== null) {
      clearTimeout(press.deadlineTimer);
      press.deadlineTimer = null;
    }
  }

  function cancelBoundPress(press = activePress): void {
    if (!press) {
      return;
    }
    clearPressDeadline(press);
    if (press.settled === "active") {
      press.settled = "cancelled";
    }
  }

  function retireBoundPress(press = activePress): void {
    if (!press) {
      return;
    }
    cancelBoundPress(press);
    press.released = true;
    if (activePress === press) {
      activePress = null;
    }
  }

  function isPointerOutsideActionButton(
    action: GuardedAction,
    ev: Pick<MouseEvent, "clientX" | "clientY">,
  ): boolean {
    const targetBtn = action === "arm" ? armBtnEl : disarmBtnEl;
    if (!targetBtn) {
      return true;
    }
    const rect = targetBtn.getBoundingClientRect();
    if (rect.width <= 0 || rect.height <= 0) {
      return false;
    }
    return (
      ev.clientX < rect.left ||
      ev.clientX > rect.right ||
      ev.clientY < rect.top ||
      ev.clientY > rect.bottom
    );
  }

  function normalizeActionHoldKey(key: string): "Enter" | "Space" | null {
    if (key === "Enter") {
      return "Enter";
    }
    if (key === " " || key === "Spacebar") {
      return "Space";
    }
    return null;
  }

  function readCurrentVehicleProp(): VehicleEntityState | null {
    const current = (vehicle as VehicleEntityState | null | undefined) ?? null;
    return current !== null && isVehicleEntity(current) ? current : null;
  }

  function resolveLatestTargetVehicle(
    expectedEntityId?: string,
  ): VehicleEntityState | null {
    const current = readCurrentVehicleProp();
    if (
      current === null ||
      (expectedEntityId !== undefined && current.id !== expectedEntityId)
    ) {
      return null;
    }
    if (skgStore.getEntity) {
      const rawFromStore = skgStore.getEntity(current.id);
      if (rawFromStore === null) {
        return null;
      }
      if (rawFromStore !== undefined) {
        return isVehicleEntity(rawFromStore) && !rawFromStore.poisoned
          ? rawFromStore
          : null;
      }
    }
    return current.poisoned ? null : current;
  }

  function evaluateFreshActionEligibility(
    action: GuardedAction,
    liveSafetyOverride?: LiveActuationSafety,
    expectedEntityId?: string,
  ): {
    readonly eligible: boolean;
    readonly mode: DisarmGuardMode;
    readonly liveSafety: LiveActuationSafety | null;
    readonly targetVehicle: VehicleEntityState | null;
  } {
    const latestVehicle = resolveLatestTargetVehicle(expectedEntityId);
    if (!latestVehicle) {
      return {
        eligible: false,
        mode: "hold",
        liveSafety: null,
        targetVehicle: null,
      };
    }
    const liveSafety =
      liveSafetyOverride ??
      resolveLiveActuationSafety(
        latestVehicle,
        telemetryStore,
        skgStore,
        freshnessContext,
        now?.(),
      );
    const targetVkey = resolveVehicleKey(latestVehicle);
    const targetSubmittingAction =
      typeof controller.getSubmittingAction === "function"
        ? controller.getSubmittingAction(targetVkey)
        : controller.activeVehicleKey === null ||
            controller.activeVehicleKey === targetVkey
          ? controller.submittingAction
          : null;
    const targetHasSubmitting =
      typeof controller.hasSubmittingAction === "function"
        ? controller.hasSubmittingAction(targetVkey)
        : targetSubmittingAction !== null;
    const targetLatestPending =
      (controller.activeVehicleKey === null ||
        controller.activeVehicleKey === targetVkey) &&
      controller.latestCommand?.phase === "pending";
    const livePending = targetHasSubmitting || targetLatestPending;
    const liveButtons = deriveControlButtonEnablement({
      linkTier: liveSafety.linkTier,
      canIssueStandardCommand: liveSafety.canIssueStandardCommand,
      canEmergencyDisarm: liveSafety.canEmergencyDisarm,
      authorityPreempted: liveSafety.isHardwarePreempted,
      armed: liveSafety.armed,
      isCommandPending: livePending,
      submittingAction: targetSubmittingAction,
      signingMotionBlocked: controller.signingMotionGateReason !== null,
    });
    if (action === "arm") {
      return {
        eligible: liveButtons.arm && !liveSafety.isHardwarePreempted,
        mode: "hold",
        liveSafety,
        targetVehicle: latestVehicle,
      };
    }
    return {
      eligible: liveButtons.disarm,
      mode: liveSafety.disarmGuard.mode,
      liveSafety,
      targetVehicle: latestVehicle,
    };
  }

  function observeTargetSafetyForActivePress(
    liveSafetyOverride?: LiveActuationSafety,
  ): void {
    const press = activePress;
    if (!press || press.settled !== "active") {
      return;
    }
    const latestVehicle = resolveLatestTargetVehicle(press.entityId);
    if (
      !latestVehicle ||
      resolveVehicleKey(latestVehicle) !== press.vehicleKey
    ) {
      cancelBoundPress(press);
      return;
    }
    const live = evaluateFreshActionEligibility(
      press.action,
      liveSafetyOverride,
      press.entityId,
    );
    if (!live.liveSafety) {
      cancelBoundPress(press);
      return;
    }
    const enteredHardwarePreempt =
      (live.liveSafety.authority === "direct-crsf-override" ||
        live.liveSafety.authority === "mcu-failsafe") &&
      live.liveSafety.authority !== press.lastSeenAuthority;
    const enteredLinkLost = live.liveSafety.linkLost && !press.lastSeenLinkLost;
    press.lastSeenAuthority = live.liveSafety.authority;
    press.lastSeenLinkLost = live.liveSafety.linkLost;
    if (
      enteredHardwarePreempt ||
      enteredLinkLost ||
      !live.eligible ||
      (press.action === "disarm" &&
        press.initialMode === "instant" &&
        live.mode === "hold")
    ) {
      cancelBoundPress(press);
    }
  }

  function completeGuardedHold(pressId: number): void {
    if (
      activePress === null ||
      activePress.id !== pressId ||
      activePress.initialMode !== "hold" ||
      activePress.settled !== "active" ||
      activePress.released
    ) {
      return;
    }
    activePress.deadlineTimer = null;
    observeTargetSafetyForActivePress();
    if (activePress === null || activePress.settled !== "active") {
      return;
    }
    const live = evaluateFreshActionEligibility(
      activePress.action,
      undefined,
      activePress.entityId,
    );
    if (
      !live.targetVehicle ||
      resolveVehicleKey(live.targetVehicle) !== activePress.vehicleKey ||
      !live.eligible
    ) {
      activePress.settled = "cancelled";
      return;
    }
    activePress.settled = "completed";
    sendAction(activePress.action, undefined, live.targetVehicle);
  }

  function onActionPointerDown(action: GuardedAction, ev: PointerEvent): void {
    if (ev.button !== 0 || !ev.isPrimary) {
      return;
    }
    if (activePress !== null && !activePress.released) {
      return;
    }
    clearPressDeadline(activePress);
    const live = evaluateFreshActionEligibility(action);
    if (!live.eligible || !live.liveSafety || !live.targetVehicle) {
      activePress = null;
      return;
    }
    const id = ++pressSeq;
    const deadlineTimer =
      live.mode === "hold"
        ? setTimeout(() => {
            completeGuardedHold(id);
          }, HOLD_CONFIRM_DURATION_MS)
        : null;
    activePress = {
      id,
      action,
      entityId: live.targetVehicle.id,
      vehicleKey: resolveVehicleKey(live.targetVehicle),
      sysid: live.targetVehicle.sysid,
      initialMode: live.mode,
      source: "pointer",
      pointerId: ev.pointerId,
      key: null,
      lastSeenAuthority: live.liveSafety.authority,
      lastSeenLinkLost: live.liveSafety.linkLost,
      settled: "active",
      released: false,
      deadlineTimer,
    };
  }

  function onActionPointerLeave(action: GuardedAction, ev: PointerEvent): void {
    if (
      activePress !== null &&
      !activePress.released &&
      activePress.action === action &&
      activePress.source === "pointer" &&
      ev.pointerId === activePress.pointerId
    ) {
      cancelBoundPress(activePress);
    }
  }

  function onActionKeyDown(action: GuardedAction, ev: KeyboardEvent): void {
    if (ev.ctrlKey || ev.metaKey || ev.altKey || ev.shiftKey) {
      return;
    }
    const normKey = normalizeActionHoldKey(ev.key);
    if (normKey === null) {
      return;
    }
    const live = evaluateFreshActionEligibility(action);
    // Prevent native activation on Enter/Space (including repeats) so guarded holds
    // never fire instant clicks and instant activations dispatch deterministically once.
    ev.preventDefault();
    if (ev.repeat || (activePress !== null && !activePress.released)) {
      return;
    }
    clearPressDeadline(activePress);
    if (!live.eligible || !live.liveSafety || !live.targetVehicle) {
      activePress = null;
      return;
    }
    const targetKey = resolveVehicleKey(live.targetVehicle);
    const id = ++pressSeq;
    if (live.mode === "instant" && normKey === "Enter") {
      activePress = {
        id,
        action,
        entityId: live.targetVehicle.id,
        vehicleKey: targetKey,
        sysid: live.targetVehicle.sysid,
        initialMode: "instant",
        source: "keyboard",
        pointerId: null,
        key: "Enter",
        lastSeenAuthority: live.liveSafety.authority,
        lastSeenLinkLost: live.liveSafety.linkLost,
        settled: "completed",
        released: false,
        deadlineTimer: null,
      };
      sendAction(action, undefined, live.targetVehicle);
      return;
    }
    const deadlineTimer =
      live.mode === "hold"
        ? setTimeout(() => {
            completeGuardedHold(id);
          }, HOLD_CONFIRM_DURATION_MS)
        : null;
    activePress = {
      id,
      action,
      entityId: live.targetVehicle.id,
      vehicleKey: targetKey,
      sysid: live.targetVehicle.sysid,
      initialMode: live.mode,
      source: "keyboard",
      pointerId: null,
      key: normKey,
      lastSeenAuthority: live.liveSafety.authority,
      lastSeenLinkLost: live.liveSafety.linkLost,
      settled: "active",
      released: false,
      deadlineTimer,
    };
  }

  function handleActionKeyUp(ev: KeyboardEvent): void {
    if (
      activePress === null ||
      activePress.source !== "keyboard" ||
      activePress.released
    ) {
      return;
    }
    const normKey = normalizeActionHoldKey(ev.key);
    if (normKey === null || normKey !== activePress.key) {
      return;
    }
    ev.preventDefault();
    observeTargetSafetyForActivePress();
    const press = activePress;
    if (!press) {
      return;
    }
    clearPressDeadline(press);
    press.released = true;
    activePress = null;
    if (
      normKey === "Space" &&
      press.initialMode === "instant" &&
      press.settled === "active"
    ) {
      const live = evaluateFreshActionEligibility(
        press.action,
        undefined,
        press.entityId,
      );
      if (
        live.targetVehicle !== null &&
        resolveVehicleKey(live.targetVehicle) === press.vehicleKey &&
        live.eligible &&
        live.mode === "instant"
      ) {
        sendAction(press.action, undefined, live.targetVehicle);
      }
    }
  }

  function onActionBlur(action: GuardedAction): void {
    if (activePress !== null && activePress.action === action) {
      retireBoundPress(activePress);
    }
  }

  function onActionClick(action: GuardedAction, ev: MouseEvent): void {
    if (ev.detail === 0) {
      if (
        activePress !== null &&
        activePress.released &&
        activePress.source === "pointer"
      ) {
        clearPressDeadline(activePress);
        activePress = null;
      }
      if (activePress !== null) {
        return;
      }
      const live = evaluateFreshActionEligibility(action);
      if (
        action === "disarm" &&
        live.targetVehicle !== null &&
        live.eligible &&
        live.mode === "instant"
      ) {
        sendAction("disarm", undefined, live.targetVehicle);
      }
      return;
    }
    if (
      activePress === null ||
      activePress.source !== "pointer" ||
      !activePress.released
    ) {
      return;
    }
    observeTargetSafetyForActivePress();
    const bound = activePress;
    clearPressDeadline(bound);
    activePress = null;
    if (
      bound === null ||
      bound.action !== action ||
      bound.settled !== "active"
    ) {
      return;
    }
    const live = evaluateFreshActionEligibility(
      action,
      undefined,
      bound.entityId,
    );
    if (
      live.targetVehicle !== null &&
      resolveVehicleKey(live.targetVehicle) === bound.vehicleKey &&
      live.eligible &&
      live.mode === "instant"
    ) {
      sendAction(action, undefined, live.targetVehicle);
    }
  }

  function cancelPendingToggleIntent(): void {
    if (pendingToggleIntent !== null) {
      pendingToggleIntent = {
        kind: "cancelled",
        vehicleKey: pendingToggleIntent.vehicleKey,
        sysid: pendingToggleIntent.sysid,
        session: null,
      };
    }
    if (engagePointerId !== null) {
      pointerIntentConsumed = true;
    }
    if (activeButtonKey !== null) {
      buttonKeyConsumed = true;
    }
    suppressPadBlur = false;
  }

  $effect.pre(() => {
    if (compactSafetyOnly) {
      cancelPendingToggleIntent();
      if (controller.hasTeleopSession) {
        void controller.disengageTeleop({ sendZero: true });
      }
    }
  });

  $effect(() => {
    if (!safety.isSitlLocal && sitlLabOpen) {
      sitlLabOpen = false;
    }
  });

  $effect(() => {
    lastObservedDisarmMode = safety.disarmGuard.mode;
  });

  let armHadFocusBeforePreemptHide = false;
  let teleopHadFocusBeforeSupervisoryCollapse = false;
  let sitlHadFocusBeforeTierHide = false;
  $effect.pre(() => {
    if (
      typeof document === "undefined" ||
      !(document.activeElement instanceof Node)
    ) {
      return;
    }
    const activeNode = document.activeElement;
    if (
      safety.isHardwarePreempted &&
      armBtnEl &&
      armBtnEl.contains(activeNode)
    ) {
      armHadFocusBeforePreemptHide = true;
    }
    if (
      safety.isSupervisoryOnly &&
      teleopSectionEl &&
      teleopSectionEl.contains(activeNode)
    ) {
      teleopHadFocusBeforeSupervisoryCollapse = true;
    }
    if (
      !safety.isSitlLocal &&
      sitlSectionEl &&
      sitlSectionEl.contains(activeNode)
    ) {
      sitlHadFocusBeforeTierHide = true;
    }
  });

  $effect(() => {
    if (safety.isHardwarePreempted && armHadFocusBeforePreemptHide) {
      armHadFocusBeforePreemptHide = false;
      panelSectionEl?.focus({ preventScroll: true });
    } else if (!safety.isHardwarePreempted) {
      armHadFocusBeforePreemptHide = false;
    }
    if (safety.isSupervisoryOnly && teleopHadFocusBeforeSupervisoryCollapse) {
      teleopHadFocusBeforeSupervisoryCollapse = false;
      panelSectionEl?.focus({ preventScroll: true });
    } else if (!safety.isSupervisoryOnly) {
      teleopHadFocusBeforeSupervisoryCollapse = false;
    }
    if (!safety.isSitlLocal && sitlHadFocusBeforeTierHide) {
      sitlHadFocusBeforeTierHide = false;
      panelSectionEl?.focus({ preventScroll: true });
    } else if (safety.isSitlLocal) {
      sitlHadFocusBeforeTierHide = false;
    }
  });

  onMount(() => {
    const onWindowEscapeCapture = (ev: KeyboardEvent): void => {
      if (
        ev.key !== "Escape" ||
        ev.repeat ||
        ev.ctrlKey ||
        ev.metaKey ||
        ev.altKey ||
        ev.shiftKey
      ) {
        return;
      }
      const hadActiveActionHold =
        activePress !== null &&
        !activePress.released &&
        activePress.settled === "active";
      if (hadActiveActionHold) {
        cancelBoundPress(activePress);
      }
      if (!controller.engaged && !controller.hasTeleopSession) {
        cancelPendingToggleIntent();
        if (hadActiveActionHold) {
          ev.preventDefault();
          ev.stopPropagation();
        }
        return;
      }
      const targetNode = ev.target instanceof Node ? ev.target : null;
      const insideSitlDrawer = Boolean(
        sitlLabOpen && targetNode && sitlDrawerEl?.contains(targetNode),
      );
      ev.preventDefault();
      if (!insideSitlDrawer) {
        ev.stopPropagation();
      }
      cancelPendingToggleIntent();
      void controller.disengageTeleop({ sendZero: true });
    };
    const onWindowBlur = (): void => {
      retireBoundPress(activePress);
      cancelPendingToggleIntent();
      controller.handleFocusLoss();
    };
    const onWindowKeyUp = (ev: KeyboardEvent): void => {
      handleActionKeyUp(ev);
      if (
        activeButtonKey !== null &&
        !buttonKeyReleased &&
        isSameEngageButtonKey(ev.key, activeButtonKey)
      ) {
        onEngageButtonKeyUp(ev);
      }
      controller.handlePadKeyUp(ev);
    };
    const onWindowPointerMove = (ev: PointerEvent): void => {
      if (
        activePress === null ||
        activePress.released ||
        activePress.settled !== "active" ||
        activePress.source !== "pointer" ||
        ev.pointerId !== activePress.pointerId
      ) {
        return;
      }
      if (isPointerOutsideActionButton(activePress.action, ev)) {
        cancelBoundPress(activePress);
      }
    };
    const onWindowPointerEnd = (ev: PointerEvent): void => {
      if (
        activePress !== null &&
        !activePress.released &&
        activePress.source === "pointer" &&
        ev.pointerId === activePress.pointerId
      ) {
        if (
          ev.type === "pointercancel" ||
          activePress.initialMode === "hold" ||
          activePress.settled !== "active" ||
          ((ev.clientX !== 0 || ev.clientY !== 0) &&
            isPointerOutsideActionButton(activePress.action, ev))
        ) {
          cancelBoundPress(activePress);
          activePress.released = true;
          activePress = null;
        } else {
          activePress.released = true;
        }
      }
      if (activePointerId !== null && ev.pointerId === activePointerId) {
        finishPadPointer(ev);
      } else if (activePointerId === null && controller.pointerDragging) {
        controller.releasePadPointer();
      }
      if (engagePointerId === null || ev.pointerId !== engagePointerId) {
        return;
      }
      engagePointerId = null;
      if (activeButtonKey === null) {
        suppressPadBlur = false;
      }
      if (ev.type === "pointercancel") {
        pointerIntentConsumed = false;
        if (activeButtonKey === null) {
          pendingToggleIntent = null;
        }
      }
    };
    const onVisibilityChange = (): void => {
      if (
        typeof document !== "undefined" &&
        document.visibilityState === "hidden"
      ) {
        retireBoundPress(activePress);
        cancelPendingToggleIntent();
        controller.handleFocusLoss();
      }
    };
    const unsubscribeTransitions =
      telemetryStore.onTransitionEvent?.((ev) => {
        if (!activePress || activePress.settled !== "active") {
          return;
        }
        const evKey =
          (typeof ev.vehicle_key === "string" && ev.vehicle_key.length > 0
            ? ev.vehicle_key
            : undefined) ??
          parseVehicleEntityId(ev.entity_id)?.vehicleKey ??
          (typeof ev.endpoint === "string" && ev.endpoint.length > 0
            ? (formatVehicleKey(ev.endpoint, ev.sysid) ?? undefined)
            : undefined) ??
          String(ev.sysid);
        if (
          isEndpointVehicleKey(evKey) &&
          isEndpointVehicleKey(activePress.vehicleKey)
        ) {
          if (evKey !== activePress.vehicleKey) {
            return;
          }
        } else if (ev.sysid !== activePress.sysid) {
          return;
        }
        observeTargetSafetyForActivePress();
      }) ?? null;
    const unsubscribeSkgUpdates =
      skgStore.onEntityUpdated?.((ent, entityId) => {
        const press = activePress;
        if (!press || press.settled !== "active") {
          return;
        }
        if (
          entityId !== press.entityId &&
          (ent === null ||
            !isVehicleEntity(ent) ||
            resolveVehicleKey(ent) !== press.vehicleKey)
        ) {
          return;
        }
        observeTargetSafetyForActivePress();
      }) ?? null;
    const unsubscribeKinematics =
      telemetryStore.onKinematicsAccepted?.((kin) => {
        const currentVehicle = resolveLatestTargetVehicle();
        if (!currentVehicle) {
          if (activePress !== null && activePress.settled === "active") {
            cancelBoundPress(activePress);
          }
          return;
        }
        if (
          currentVehicle.domain !== "quadcopter" ||
          kin.sysid !== currentVehicle.sysid
        ) {
          return;
        }
        const currentKey = resolveVehicleKey(currentVehicle);
        if (isEndpointVehicleKey(currentKey)) {
          const kinKey =
            (typeof kin.vehicle_key === "string" && kin.vehicle_key.length > 0
              ? kin.vehicle_key
              : undefined) ??
            (typeof kin.endpoint === "string" && kin.endpoint.length > 0
              ? (formatVehicleKey(kin.endpoint, kin.sysid) ?? undefined)
              : undefined);
          if (kinKey !== undefined && kinKey !== currentKey) {
            return;
          }
        }
        const nextSafety = resolveLiveActuationSafety(
          currentVehicle,
          telemetryStore,
          skgStore,
          freshnessContext,
          now?.(),
        );
        if (
          activePress !== null &&
          activePress.settled === "active" &&
          activePress.entityId === currentVehicle.id &&
          activePress.vehicleKey === currentKey
        ) {
          observeTargetSafetyForActivePress(nextSafety);
        }
        if (nextSafety.disarmGuard.mode !== lastObservedDisarmMode) {
          lastObservedDisarmMode = nextSafety.disarmGuard.mode;
          ws1GuardFlipTick += 1;
        }
      }) ?? null;
    window.addEventListener("keydown", onWindowEscapeCapture, true);
    window.addEventListener("blur", onWindowBlur);
    window.addEventListener("keyup", onWindowKeyUp);
    window.addEventListener("pointermove", onWindowPointerMove);
    window.addEventListener("pointerup", onWindowPointerEnd);
    window.addEventListener("pointercancel", onWindowPointerEnd);
    document.addEventListener("visibilitychange", onVisibilityChange);
    return () => {
      clearPressDeadline(activePress);
      activePress = null;
      unsubscribeTransitions?.();
      unsubscribeSkgUpdates?.();
      unsubscribeKinematics?.();
      window.removeEventListener("keydown", onWindowEscapeCapture, true);
      window.removeEventListener("blur", onWindowBlur);
      window.removeEventListener("keyup", onWindowKeyUp);
      window.removeEventListener("pointermove", onWindowPointerMove);
      window.removeEventListener("pointerup", onWindowPointerEnd);
      window.removeEventListener("pointercancel", onWindowPointerEnd);
      document.removeEventListener("visibilitychange", onVisibilityChange);
      onControlStateChange?.(null);
      activePointerId = null;
      if (!externalController && ownedController) {
        ownedController.dispose();
        ownedController = null;
      }
    };
  });

  const panelSubmittingAction = $derived(
    typeof controller.getSubmittingAction === "function"
      ? controller.getSubmittingAction(vehicleKey)
      : controller.activeVehicleKey === null ||
          controller.activeVehicleKey === vehicleKey
        ? controller.submittingAction
        : null,
  );

  const panelHasSubmitting = $derived(
    typeof controller.hasSubmittingAction === "function"
      ? controller.hasSubmittingAction(vehicleKey)
      : panelSubmittingAction !== null,
  );

  const isCommandPending = $derived(
    panelHasSubmitting ||
      ((controller.activeVehicleKey === null ||
        controller.activeVehicleKey === vehicleKey) &&
        controller.latestCommand?.phase === "pending"),
  );

  const resolvedCollisionIndex = $derived(
    collisionIndex ??
      freshnessContext?.collisionIndex ??
      buildStoreVehicleCollisionIndex(skgStore, telemetryStore),
  );

  const targetTag = $derived(
    formatVehicleTargetTag(vehicle, resolvedCollisionIndex),
  );
  const vehicleEndpoint = $derived(resolveVehicleEndpoint(vehicle));

  const buttonStates = $derived(
    deriveControlButtonEnablement({
      linkTier: safety.linkTier,
      canIssueStandardCommand: safety.canIssueStandardCommand,
      canEmergencyDisarm: safety.canEmergencyDisarm,
      authorityPreempted: safety.isHardwarePreempted,
      armed: safety.armed,
      isCommandPending,
      submittingAction: panelSubmittingAction,
      signingMotionBlocked,
    }),
  );

  const requiresHardwareArmSwitch = $derived(safety.linkTier !== "sitl-local");

  const isHoldingArm = $derived(
    activePress !== null &&
      activePress.action === "arm" &&
      activePress.initialMode === "hold" &&
      activePress.settled === "active" &&
      !activePress.released,
  );

  const isHoldingDisarm = $derived(
    activePress !== null &&
      activePress.action === "disarm" &&
      activePress.initialMode === "hold" &&
      activePress.settled === "active" &&
      !activePress.released,
  );

  $effect(() => {
    void vehicleKey;
    void buttonStates;
    observeTargetSafetyForActivePress(safety);
  });

  const p2Readiness = $derived.by<P2ReadinessState>(() => {
    if (safety.authority !== "companion-teleop") {
      return { state: "unknown" };
    }
    if (controller.engaged && controller.engagedVehicleKey === vehicleKey) {
      return { state: "engaged" };
    }
    if (safety.isSupervisoryOnly) {
      return { state: "locked", reason: "supervisory link" };
    }
    if (controller.leaseRenewalPending) {
      return { state: "locked", reason: "awaiting lease renewal" };
    }
    if (safety.linkLost) {
      return { state: "locked", reason: "link lost" };
    }
    if (!safety.fresh) {
      return { state: "locked", reason: "vehicle data stale" };
    }
    if (!safety.armed) {
      return { state: "locked", reason: "disarmed" };
    }
    if (controller.signingMotionGateReason !== null) {
      switch (controller.signingMotionGateReason) {
        case "status_pending":
          return { state: "locked", reason: "checking signing" };
        case "warmup_holdoff":
          return { state: "locked", reason: "signing warmup" };
        case "clock_sync_unlocked":
          return { state: "locked", reason: "clock unlocked" };
      }
    }
    if (safety.canEngageTeleop) {
      return { state: "ready" };
    }
    return { state: "locked" };
  });

  const resolvedVideoLive = $derived(
    Boolean(videoLive || freshnessContext?.selectedVideoLive),
  );

  const padOverlayCopy = $derived.by(() => {
    if (controller.leaseRenewalPending) {
      return "Awaiting teleop lease renewal confirmation…";
    }
    if (!safety.fresh || safety.linkLost) {
      if (resolvedVideoLive) {
        return formatLiveVideoStaleCopy(
          safety.ageMs,
          buttonStates.enabledLabels,
        );
      }
      const compactAge = formatCompactObservationAge(safety.ageMs);
      if (buttonStates.enabledLabels.length === 0) {
        if (safety.linkLost && compactAge === null) {
          return "Vehicle link lost · controls locked";
        }
        return `Vehicle data ${compactAge ?? "age unknown"} old · controls locked`;
      }
      return `Vehicle data ${compactAge ?? "age unknown"} old · manual control locked (${buttonStates.enabledLabels.join(", ")} available)`;
    }
    if (safety.authority === "mcu-failsafe") {
      return "Vehicle failsafe active · manual control unavailable";
    }
    if (safety.authority === "direct-crsf-override") {
      return "RC pilot override · ground station locked";
    }
    if (!safety.armed) {
      return requiresHardwareArmSwitch
        ? "Vehicle disarmed · use RC hardware arm switch to enable velocity teleop"
        : "Arm vehicle to enable velocity teleop";
    }
    if (safety.authority === "companion-autonomous") {
      return "Autonomous mode active · switch to Teleop Mode to engage";
    }
    if (controller.signingMotionGateReason !== null) {
      switch (controller.signingMotionGateReason) {
        case "status_pending":
          return "Checking signed control warmup · manual control locked";
        case "warmup_holdoff":
          return "Signed post-connect warmup active · manual control locked";
        case "clock_sync_unlocked":
          return "Vehicle clock unlocked · manual control locked";
      }
    }
    if (safety.canEngageTeleop) {
      return "Click Engage Teleop to unlock velocity pad";
    }
    return "Manual control locked";
  });

  const commandTargetIdentity = $derived.by(() => {
    const cmd = controller.latestCommand;
    if (!cmd) {
      return {
        tag: targetTag,
        endpoint: vehicleEndpoint,
        tooltip:
          vehicleEndpoint && !targetTag.includes(vehicleEndpoint)
            ? `${targetTag} (${vehicleEndpoint})`
            : undefined,
      };
    }
    const resolved = resolveCommandRecordEndpoint(cmd);
    const sysidCollides = resolvedCollisionIndex.collidingSysIds.has(cmd.sysid);
    const matchedVehicle =
      resolved.vehicleKey !== null
        ? resolved.vehicleKey === vehicleKey
          ? vehicle
          : (skgStore.vehicles.find(
              (v) => resolveVehicleKey(v) === resolved.vehicleKey,
            ) ?? null)
        : !sysidCollides && cmd.sysid === vehicle.sysid
          ? vehicle
          : !sysidCollides
            ? (skgStore.vehicles.find((v) => v.sysid === cmd.sysid) ?? null)
            : null;
    const effectiveEndpoint =
      resolved.endpoint ??
      (!sysidCollides && matchedVehicle
        ? resolveVehicleEndpoint(matchedVehicle)
        : null);
    const tag = formatVehicleTargetTag(
      {
        id: resolved.targetEntityId ?? matchedVehicle?.id,
        sysid: cmd.sysid,
        vehicleKey:
          resolved.vehicleKey ??
          (!sysidCollides && matchedVehicle
            ? resolveVehicleKey(matchedVehicle)
            : undefined),
        endpoint: effectiveEndpoint ?? undefined,
        title: matchedVehicle?.title,
      },
      resolvedCollisionIndex,
    );
    const tooltip =
      effectiveEndpoint && !tag.includes(effectiveEndpoint)
        ? `${tag} (${effectiveEndpoint})`
        : undefined;
    return { tag, endpoint: effectiveEndpoint, tooltip };
  });

  const commandTargetTag = $derived(commandTargetIdentity.tag);

  const signingAvailabilityClause = $derived.by(() => {
    const labels = buttonStates.enabledLabels;
    if (labels.length === 0) {
      return "discrete commands locked";
    }
    if (labels.length === 1) {
      return `${labels[0]} remains available`;
    }
    if (labels.length === 2) {
      return `${labels[0]} and ${labels[1]} remain available`;
    }
    return `${labels.join(", ")} remain available`;
  });

  const preemptionBannerCopy = $derived.by(() => {
    const latch = controller.preemptionLatch;
    if (!latch) {
      if (safety.authority === "direct-crsf-override") {
        return "RC pilot override · ground station locked (P1 DirectCrsfOverride)";
      }
      return safety.canEmergencyDisarm
        ? "Vehicle failsafe active · manual control unavailable — emergency Disarm remains available (P4 McuFailsafe)"
        : "Vehicle failsafe active · manual control unavailable (P4 McuFailsafe)";
    }
    const canResumeNow = safety.canEngageTeleop && !signingMotionBlocked;
    if (latch.source === "direct-crsf-override") {
      if (safety.authority === "direct-crsf-override") {
        return latch.message;
      }
      return canResumeNow
        ? "Prior RC pilot override ended · manual control remained disengaged — click Engage Teleop to resume (P1 DirectCrsfOverride)"
        : "Prior RC pilot override ended · manual control was preempted (P1 DirectCrsfOverride)";
    }
    if (latch.source === "mcu-failsafe") {
      if (safety.authority === "mcu-failsafe") {
        return latch.message;
      }
      return canResumeNow
        ? "Prior vehicle failsafe cleared · manual control remained disengaged — click Engage Teleop to resume (P4 McuFailsafe)"
        : "Prior vehicle failsafe cleared · manual control was preempted (P4 McuFailsafe)";
    }
    if (safety.linkLost) {
      return latch.message;
    }
    return canResumeNow
      ? `Prior ${targetTag} link loss cleared · teleop remained disengaged — click Engage Teleop to resume`
      : `Prior ${targetTag} link loss cleared · teleop was disengaged`;
  });

  let lastReportedKey = "";
  $effect(() => {
    const nextState: ActiveVehicleControlPanelState = {
      vehicleKey,
      authority: safety.authority,
      p2Readiness,
      enabledActionLabels: buttonStates.enabledLabels,
    };
    const nextKey = `${nextState.vehicleKey}|${nextState.authority ?? ""}|${nextState.p2Readiness.state}:${nextState.p2Readiness.state === "locked" ? (nextState.p2Readiness.reason ?? "") : ""}|${nextState.enabledActionLabels.join(",")}`;
    if (nextKey !== lastReportedKey) {
      lastReportedKey = nextKey;
      onControlStateChange?.(nextState);
    }
  });

  function formatPhaseLabel(
    phase: DiscreteCommandPhase,
    ackResult: number,
  ): string {
    switch (phase) {
      case "pending":
        return "PENDING";
      case "confirmed":
        return ackResult === 0 ? "COMMAND ACCEPTED" : "CONFIRMED";
      case "rejected":
        return "REJECTED";
      case "commit_unknown":
        return `COMMIT UNKNOWN — ${COMMIT_UNKNOWN_BANNER_TEXT}`;
      case "preempted":
        return "PREEMPTED";
    }
  }

  function isEngageButtonKey(key: string): boolean {
    return key === " " || key === "Spacebar" || key === "Enter";
  }

  function isSameEngageButtonKey(a: string, b: string): boolean {
    if (a === b) {
      return true;
    }
    return (a === " " || a === "Spacebar") && (b === " " || b === "Spacebar");
  }

  function captureEngageToggleIntent(): void {
    const currentVehicle = resolveLatestTargetVehicle();
    if (controller.engaged || controller.leaseRenewalPending) {
      suppressPadBlur = true;
    }
    pendingToggleIntent = {
      kind: controller.engaged ? "disengage" : "engage",
      vehicleKey:
        controller.engagedVehicleKey ??
        (currentVehicle ? resolveVehicleKey(currentVehicle) : ""),
      sysid: controller.engagedSysId ?? currentVehicle?.sysid ?? 0,
      session: controller.engagedSession,
    };
  }

  function onEngageButtonKeyDown(ev: KeyboardEvent): void {
    if (!isEngageButtonKey(ev.key)) {
      return;
    }
    if (!ev.repeat && buttonKeyReleased) {
      activeButtonKey = null;
      buttonKeyConsumed = false;
      buttonKeyReleased = false;
      if (engagePointerId === null && !pointerIntentConsumed) {
        pendingToggleIntent = null;
      }
    }
    if (ev.repeat || activeButtonKey !== null) {
      ev.preventDefault();
      return;
    }
    activeButtonKey = ev.key;
    buttonKeyReleased = false;
    if (engagePointerId !== null && pointerIntentConsumed) {
      buttonKeyConsumed = true;
      return;
    }
    buttonKeyConsumed = false;
    if (engagePointerId === null || pendingToggleIntent === null) {
      pointerIntentConsumed = false;
      captureEngageToggleIntent();
    }
  }

  function onEngageButtonKeyUp(ev: KeyboardEvent): void {
    if (
      activeButtonKey === null ||
      !isSameEngageButtonKey(ev.key, activeButtonKey)
    ) {
      return;
    }
    if (buttonKeyConsumed || ev.key === "Enter") {
      if (buttonKeyConsumed && (ev.key === " " || ev.key === "Spacebar")) {
        ev.preventDefault();
      }
      activeButtonKey = null;
      buttonKeyConsumed = false;
      buttonKeyReleased = false;
      if (engagePointerId === null && !pointerIntentConsumed) {
        pendingToggleIntent = null;
      }
      if (engagePointerId === null) {
        suppressPadBlur = false;
      }
      return;
    }
    ev.preventDefault();
    void toggleTeleopEngagement();
    buttonKeyReleased = true;
    setTimeout(() => {
      if (buttonKeyReleased) {
        activeButtonKey = null;
        buttonKeyConsumed = false;
        buttonKeyReleased = false;
        if (engagePointerId === null && !pointerIntentConsumed) {
          pendingToggleIntent = null;
        }
        if (engagePointerId === null) {
          suppressPadBlur = false;
        }
      }
    }, 0);
  }

  function onEngageButtonBlur(): void {
    if (activeButtonKey !== null) {
      activeButtonKey = null;
      buttonKeyConsumed = false;
      buttonKeyReleased = false;
      if (engagePointerId === null && !pointerIntentConsumed) {
        pendingToggleIntent = null;
      }
      if (engagePointerId === null) {
        suppressPadBlur = false;
      }
    }
  }

  async function toggleTeleopEngagement(clickEv?: MouseEvent): Promise<void> {
    const isPresslessActivation =
      clickEv !== undefined &&
      clickEv.detail === 0 &&
      activeButtonKey === null &&
      engagePointerId === null;
    if (isPresslessActivation) {
      pointerIntentConsumed = false;
      pendingToggleIntent = null;
      suppressPadBlur = false;
    } else {
      if (clickEv !== undefined && clickEv.detail > 0) {
        engagePointerId = null;
      }
      const pointerBlocked = pointerIntentConsumed;
      if (engagePointerId !== null) {
        pointerIntentConsumed = true;
      } else {
        pointerIntentConsumed = false;
      }
      if (activeButtonKey !== null) {
        if (buttonKeyConsumed) {
          if (buttonKeyReleased) {
            activeButtonKey = null;
            buttonKeyConsumed = false;
            buttonKeyReleased = false;
          }
          if (activeButtonKey === null && engagePointerId === null) {
            pendingToggleIntent = null;
            suppressPadBlur = false;
          }
          return;
        }
        if (buttonKeyReleased) {
          activeButtonKey = null;
          buttonKeyConsumed = false;
          buttonKeyReleased = false;
        } else {
          buttonKeyConsumed = true;
        }
      }
      if (pointerBlocked) {
        if (activeButtonKey === null && engagePointerId === null) {
          pendingToggleIntent = null;
          suppressPadBlur = false;
        }
        return;
      }
    }
    if (engagePointerId === null) {
      suppressPadBlur = false;
    }
    const currentVehicle = resolveLatestTargetVehicle();
    const currentKey = currentVehicle
      ? resolveVehicleKey(currentVehicle)
      : null;
    const intent = pendingToggleIntent;
    if (
      intent?.kind !== "cancelled" ||
      (activeButtonKey === null && engagePointerId === null)
    ) {
      pendingToggleIntent = null;
    }
    if (
      intent?.kind === "cancelled" ||
      (intent?.kind === "engage" &&
        (currentKey === null || intent.vehicleKey !== currentKey))
    ) {
      return;
    }
    if (intent?.kind === "disengage") {
      if (intent.session !== null) {
        await controller.disengageTeleop({
          sendZero: true,
          vehicleKey: intent.vehicleKey,
          sysid: intent.sysid,
          session: intent.session,
        });
      }
      return;
    }
    if (intent?.kind === "engage") {
      if (controller.engaged) {
        await tick();
        if (controller.engaged) {
          padEl?.focus({ preventScroll: true });
        }
        return;
      }
      const ok = await controller.engageTeleop(
        currentVehicle,
        freshnessContext,
      );
      if (ok && controller.engaged) {
        await tick();
        if (controller.engaged) {
          padEl?.focus({ preventScroll: true });
        }
      }
      return;
    }
    if (controller.engaged) {
      await controller.disengageTeleop({ sendZero: true });
      return;
    }
    const ok = await controller.engageTeleop(currentVehicle, freshnessContext);
    if (ok && controller.engaged) {
      await tick();
      if (controller.engaged) {
        padEl?.focus({ preventScroll: true });
      }
    }
  }

  function sendAction(
    action: DiscreteCommandAction,
    params?: { param1?: number; param2?: number; param3?: number },
    targetOverride?: VehicleEntityState | null,
  ): void {
    void controller.sendDiscreteCommand(
      targetOverride ?? resolveLatestTargetVehicle(),
      action,
      params,
      freshnessContext,
    );
  }

  function updatePadFromPointer(ev: PointerEvent, dragging: boolean): void {
    if (!padEl || !controller.engaged) {
      return;
    }
    const rect = padEl.getBoundingClientRect();
    const halfW = Math.max(rect.width / 2, 1);
    const halfH = Math.max(rect.height / 2, 1);
    const centerX = rect.left + rect.width / 2;
    const centerY = rect.top + rect.height / 2;
    const normX = (ev.clientX - centerX) / halfW;
    const normY = -(ev.clientY - centerY) / halfH;
    controller.setPadVector(normX, normY, dragging);
  }

  function onPadPointerDown(ev: PointerEvent): void {
    if (!controller.engaged || ev.button !== 0) {
      return;
    }
    ev.preventDefault();
    activePointerId = ev.pointerId;
    padEl?.focus({ preventScroll: true });
    try {
      padEl?.setPointerCapture(ev.pointerId);
    } catch {
      // Synthetic pointer events in jsdom may not register active pointer IDs.
    }
    updatePadFromPointer(ev, true);
  }

  function onPadPointerMove(ev: PointerEvent): void {
    if (
      !controller.engaged ||
      !controller.pointerDragging ||
      activePointerId !== ev.pointerId
    ) {
      return;
    }
    ev.preventDefault();
    updatePadFromPointer(ev, true);
  }

  function finishPadPointer(ev: PointerEvent): void {
    if (activePointerId !== null && ev.pointerId !== activePointerId) {
      return;
    }
    if (activePointerId !== null) {
      try {
        padEl?.releasePointerCapture(activePointerId);
      } catch {
        // Ignore synthetic jsdom pointer release errors.
      }
    }
    activePointerId = null;
    controller.releasePadPointer();
  }

  function onPadKeyDown(ev: KeyboardEvent): void {
    const handled = controller.handlePadKeyDown(ev);
    if (handled && !controller.engaged) {
      cancelPendingToggleIntent();
    }
  }

  function onPadKeyUp(ev: KeyboardEvent): void {
    controller.handlePadKeyUp(ev);
  }

  function isRetainedEngagementFocusTarget(
    target: EventTarget | null,
  ): boolean {
    if (!(target instanceof Node)) {
      return false;
    }
    return Boolean(
      engageBtnEl?.contains(target) ||
      frameSelectEl?.contains(target) ||
      sitlToggleEl?.contains(target) ||
      sitlDrawerEl?.contains(target),
    );
  }

  function onPadBlur(ev: FocusEvent): void {
    activePointerId = null;
    if (suppressPadBlur || isRetainedEngagementFocusTarget(ev.relatedTarget)) {
      suppressPadBlur = false;
      controller.clearHeldMovement();
      return;
    }
    controller.handleFocusLoss();
  }

  function handleFrameChange(ev: Event): void {
    const val = (ev.currentTarget as HTMLSelectElement).value as TeleopFrame;
    controller.setFrame(val);
  }

  function toggleSitlLab(): void {
    sitlLabOpen = !sitlLabOpen;
  }

  function handleSitlDrawerKeydown(ev: KeyboardEvent): void {
    if (
      ev.key === "Escape" &&
      !ev.repeat &&
      !ev.ctrlKey &&
      !ev.metaKey &&
      !ev.altKey &&
      !ev.shiftKey &&
      sitlLabOpen
    ) {
      ev.preventDefault();
      ev.stopPropagation();
      sitlLabOpen = false;
      sitlToggleEl?.focus({ preventScroll: true });
    }
  }

  function applySitlCurrent(): void {
    const north = Number.parseFloat(currentNorthMps);
    const east = Number.parseFloat(currentEastMps);
    if (!Number.isFinite(north) || !Number.isFinite(east)) {
      return;
    }
    sendAction("sitl-cross-current", { param1: north, param2: east });
  }
</script>

<section
  bind:this={panelSectionEl}
  class="control-panel"
  class:compact-safety={compactSafetyOnly}
  data-testid="control-panel"
  data-compact-safety={compactSafetyOnly ? "true" : "false"}
  data-sysid={vehicle.sysid}
  data-vehicle-key={vehicleKey}
  data-link-tier={safety.linkTier}
  data-authority={safety.authority}
  data-engaged={controller.engaged ? "true" : "false"}
  tabindex="-1"
  aria-label="Vehicle commands panel"
>
  {#if !compactSafetyOnly}
    <header class="panel-header">
      <div class="header-title">
        <span class="eyebrow">Vehicle Commands</span>
        <strong
          class="target-id"
          title={vehicleEndpoint && !targetTag.includes(vehicleEndpoint)
            ? `${targetTag} · ${vehicle.domain} (${vehicleEndpoint})`
            : undefined}
        >
          {targetTag} · {vehicle.domain}
        </strong>
      </div>
      <span
        class="tier-pill"
        class:supervisory={safety.isSupervisoryOnly}
        class:sitl={safety.isSitlLocal}
        data-testid="control-link-tier"
      >
        {safety.linkTier}
      </span>
    </header>
  {/if}

  {#if controller.preemptionLatch || safety.isHardwarePreempted}
    {@const preemptSource =
      controller.preemptionLatch?.source ?? safety.authority}
    {@const preemptProtocolTitle =
      preemptSource === "direct-crsf-override"
        ? "P1 DirectCrsfOverride · direct-crsf-override"
        : preemptSource === "mcu-failsafe"
          ? "P4 McuFailsafe · mcu-failsafe"
          : "LINK LOST"}
    <div
      class="preemption-banner"
      data-testid="control-preemption-banner"
      title={preemptProtocolTitle}
      role="alert"
    >
      <div class="preempt-head">
        <strong>PREEMPTED</strong>
        {#if controller.lastPreemptLatencyMs !== null}
          <span class="latency-tag">
            release {controller.lastPreemptLatencyMs.toFixed(2)} ms
          </span>
        {/if}
      </div>
      <span>{preemptionBannerCopy}</span>
    </div>
  {/if}

  {#if controller.signingActive && controller.signingMotionGateReason !== null}
    <div
      class="signing-gate-banner"
      data-testid="control-signing-gate-banner"
      data-gate-reason={controller.signingMotionGateReason}
      role="status"
      aria-live="polite"
    >
      {#if controller.signingMotionGateReason === "status_pending"}
        <strong>SIGNED C2 · CHECKING WARMUP</strong>
        <span>
          Awaiting host signing warmup status — {signingAvailabilityClause}.
        </span>
      {:else if controller.signingMotionGateReason === "warmup_holdoff"}
        <strong>
          SIGNED C2 WARMUP · {(
            controller.signingHoldoffRemainingMs / 1000
          ).toFixed(1)}s
        </strong>
        <span>
          5-second post-connect holdoff active — {signingAvailabilityClause}.
        </span>
      {:else}
        <strong>SIGNED C2 · CLOCK UNLOCKED</strong>
        <span>
          Vehicle clock sync is unlocked — Arm, mode changes, and velocity
          commands are blocked; {signingAvailabilityClause}.
        </span>
      {/if}
    </div>
  {/if}

  {#if controller.lastError}
    <div class="error-banner" data-testid="control-error-banner" role="alert">
      <span>{controller.lastError}</span>
      <button
        type="button"
        class="dismiss-btn"
        onclick={() => controller.clearError()}
      >
        Dismiss
      </button>
    </div>
  {/if}

  <div
    class="discrete-strip"
    data-testid="control-discrete-strip"
    role="group"
    aria-label="Supervisory stop and arm commands"
  >
    <button
      type="button"
      class="cmd-btn hold-pos-btn"
      data-testid="cmd-hold-position"
      disabled={!buttonStates.holdPosition}
      onclick={() => sendAction("hold-position")}
    >
      Hold Position
    </button>
    {#if !safety.isHardwarePreempted}
      <button
        bind:this={armBtnEl}
        type="button"
        class="cmd-btn arm-hold-btn"
        class:holding={isHoldingArm}
        data-testid="cmd-arm"
        data-hold-mode="hold"
        data-holding={isHoldingArm ? "true" : "false"}
        disabled={!buttonStates.arm}
        title={requiresHardwareArmSwitch
          ? HARDWARE_ARM_SWITCH_REASON
          : undefined}
        aria-describedby={requiresHardwareArmSwitch
          ? "control-arm-switch-reason"
          : undefined}
        onpointerdown={(ev) => onActionPointerDown("arm", ev)}
        onpointerleave={(ev) => onActionPointerLeave("arm", ev)}
        onkeydown={(ev) => onActionKeyDown("arm", ev)}
        onkeyup={handleActionKeyUp}
        onblur={() => onActionBlur("arm")}
        onclick={(ev) => onActionClick("arm", ev)}
      >
        {#key isHoldingArm ? activePress?.id : 0}
          <span
            class="hold-progress-fill arm-fill"
            class:active={isHoldingArm}
            data-testid="cmd-arm-progress"
            data-active={isHoldingArm ? "true" : "false"}
            aria-hidden="true"
          ></span>
        {/key}
        <span class="hold-btn-label">Hold to Arm {targetTag}</span>
      </button>
    {/if}
  </div>

  {#if controller.latestCommand}
    <div
      class="command-status phase-{controller.latestCommand.phase}"
      data-testid="control-command-status"
      data-phase={controller.latestCommand.phase}
      data-command-id={controller.latestCommand.id}
      role="status"
      aria-live="polite"
    >
      <div class="cmd-status-head">
        <span class="cmd-action-group">
          <span
            class="cmd-target"
            data-testid="control-command-target"
            title={commandTargetIdentity.tooltip}
          >
            {commandTargetTag}
          </span>
          <span class="cmd-sep" aria-hidden="true">·</span>
          <span class="cmd-action">{controller.latestCommand.action}</span>
        </span>
        <strong>
          {formatPhaseLabel(
            controller.latestCommand.phase,
            controller.latestCommand.ackResult,
          )}
        </strong>
      </div>
      {#if controller.latestCommand.detail && controller.latestCommand.phase !== "commit_unknown"}
        <span class="cmd-detail">{controller.latestCommand.detail}</span>
      {/if}
    </div>
  {/if}

  {#if !compactSafetyOnly}
    <div
      class="mode-section"
      data-testid="control-mode-group"
      role="group"
      aria-label="Flight mode selection"
    >
      <span class="zone-eyebrow">Flight Mode</span>
      <div class="mode-buttons-row">
        <button
          type="button"
          class="cmd-btn mode-btn"
          class:mode-active={safety.companionMode === "teleop-velocity"}
          data-testid="cmd-mode-teleop"
          disabled={!buttonStates.teleopMode}
          onclick={() => sendAction("mode-teleop")}
        >
          Teleop Mode
        </button>
        <button
          type="button"
          class="cmd-btn mode-btn"
          class:mode-active={safety.companionMode === "autonomous-velocity"}
          data-testid="cmd-mode-autonomous"
          disabled={!buttonStates.autoMode}
          onclick={() => sendAction("mode-autonomous")}
        >
          Auto Mode
        </button>
      </div>
    </div>

    {#if safety.isSupervisoryOnly}
      <div
        class="supervisory-notice"
        data-testid="control-supervisory-only"
        role="status"
      >
        <strong>Supervisory Link (1 Hz)</strong>
        <span>
          Continuous velocity pad is unavailable on supervisory links; use Hold
          Position or Flight Mode commands (use RC hardware arm switch for
          arm/disarm).
        </span>
      </div>
    {:else}
      <div
        bind:this={teleopSectionEl}
        class="teleop-section"
        data-testid="control-teleop-section"
      >
        <span class="zone-eyebrow">
          Manual Velocity Control · Esc to Release
        </span>
        <div class="teleop-bar">
          <label class="frame-label">
            <span>Frame</span>
            <select
              bind:this={frameSelectEl}
              class="frame-select"
              data-testid="teleop-frame-select"
              data-has-attitude={canUseBodyNed ? "true" : "false"}
              value={controller.frame}
              onchange={handleFrameChange}
            >
              <option value="local-ned">Map (North-East)</option>
              <option value="body-ned" disabled={!canUseBodyNed}>
                {canUseBodyNed
                  ? "Vehicle-Relative (Body)"
                  : "Vehicle-Relative (requires attitude)"}
              </option>
            </select>
          </label>

          <button
            bind:this={engageBtnEl}
            type="button"
            class="engage-btn"
            class:active={controller.engaged}
            data-testid="teleop-engage-btn"
            aria-pressed={controller.engaged}
            disabled={!controller.engaged &&
              (!safety.canEngageTeleop || signingMotionBlocked)}
            onpointerdown={(ev) => {
              if (ev.button !== 0 || !ev.isPrimary) {
                return;
              }
              engagePointerId = ev.pointerId;
              if (activeButtonKey !== null && buttonKeyConsumed) {
                pointerIntentConsumed = true;
                return;
              }
              pointerIntentConsumed = false;
              if (activeButtonKey === null || pendingToggleIntent === null) {
                captureEngageToggleIntent();
              } else if (controller.engaged || controller.leaseRenewalPending) {
                suppressPadBlur = true;
              }
            }}
            onkeydown={onEngageButtonKeyDown}
            onkeyup={onEngageButtonKeyUp}
            onblur={onEngageButtonBlur}
            onclick={(ev) => void toggleTeleopEngagement(ev)}
          >
            {controller.engaged ? "Disengage Teleop" : "Engage Teleop"}
          </button>
        </div>

        {#if controller.engaged}
          <div
            class="engagement-banner"
            data-testid="control-engagement-banner"
            title="P2 CompanionTeleop · companion-teleop"
            role="status"
            aria-live="polite"
          >
            Manual control active · Esc to release
          </div>
        {/if}

        <!-- svelte-ignore a11y_no_noninteractive_tabindex, a11y_no_noninteractive_element_interactions -->
        <div
          bind:this={padEl}
          class="velocity-pad"
          class:engaged={controller.engaged}
          data-testid="teleop-velocity-pad"
          data-actuation-pad="true"
          tabindex={controller.engaged || controller.leaseRenewalPending
            ? 0
            : -1}
          role="application"
          aria-label="Spring-return 2D velocity teleop pad. Drag pointer or hold WASD/Arrows while engaged; Space or Escape disengages."
          onpointerdown={onPadPointerDown}
          onpointermove={onPadPointerMove}
          onpointerup={finishPadPointer}
          onpointercancel={finishPadPointer}
          onkeydown={onPadKeyDown}
          onkeyup={onPadKeyUp}
          onblur={onPadBlur}
        >
          <div class="pad-crosshair-h" aria-hidden="true"></div>
          <div class="pad-crosshair-v" aria-hidden="true"></div>
          <div
            class="pad-puck"
            style:transform="translate(calc(-50% + {controller.padNormX *
              42}px), calc(-50% + {-controller.padNormY * 42}px))"
            aria-hidden="true"
          ></div>
          {#if !controller.engaged}
            <span
              class="pad-overlay-hint"
              data-testid="teleop-pad-hint"
              title={formatAuthorityBadge(safety.authority).protocolLabel}
            >
              {padOverlayCopy}
            </span>
          {/if}
        </div>

        <div class="axes-readout" data-testid="teleop-axes-readout">
          <span>vx: <strong>{controller.axes.vx.toFixed(1)}</strong> m/s</span>
          <span>vy: <strong>{controller.axes.vy.toFixed(1)}</strong> m/s</span>
          <span>vz: <strong>{controller.axes.vz.toFixed(1)}</strong> m/s</span>
          <span
            >yaw: <strong>{controller.axes.yawRate.toFixed(2)}</strong> rad/s</span
          >
        </div>
      </div>
    {/if}
  {/if}

  <div
    class="hazard-slot"
    data-testid="control-hazard-slot"
    role="group"
    aria-label="Motor cutoff and disarm hazard control"
  >
    <button
      bind:this={disarmBtnEl}
      type="button"
      class="cmd-btn danger disarm-hazard-btn"
      class:holding={isHoldingDisarm}
      data-testid="cmd-disarm"
      data-hold-mode={safety.disarmGuard.mode}
      data-holding={isHoldingDisarm ? "true" : "false"}
      disabled={!buttonStates.disarm}
      title={requiresHardwareArmSwitch ? HARDWARE_ARM_SWITCH_REASON : undefined}
      aria-describedby={requiresHardwareArmSwitch
        ? "control-arm-switch-reason"
        : undefined}
      onpointerdown={(ev) => onActionPointerDown("disarm", ev)}
      onpointerleave={(ev) => onActionPointerLeave("disarm", ev)}
      onkeydown={(ev) => onActionKeyDown("disarm", ev)}
      onkeyup={handleActionKeyUp}
      onblur={() => onActionBlur("disarm")}
      onclick={(ev) => onActionClick("disarm", ev)}
    >
      {#key isHoldingDisarm ? activePress?.id : 0}
        <span
          class="hold-progress-fill danger-fill"
          class:active={isHoldingDisarm}
          data-testid="cmd-disarm-progress"
          data-active={isHoldingDisarm ? "true" : "false"}
          aria-hidden="true"
        ></span>
      {/key}
      <span class="hold-btn-label">{safety.disarmGuard.label}</span>
    </button>
    {#if requiresHardwareArmSwitch}
      <span
        id="control-arm-switch-reason"
        class="arm-switch-reason"
        data-testid="control-arm-switch-reason"
      >
        {HARDWARE_ARM_SWITCH_REASON}
      </span>
    {/if}
  </div>

  {#if safety.isSitlLocal && !compactSafetyOnly}
    <div
      bind:this={sitlSectionEl}
      class="sitl-section"
      data-testid="sitl-lab-section"
    >
      <button
        bind:this={sitlToggleEl}
        type="button"
        class="sitl-toggle-btn"
        data-testid="sitl-lab-toggle"
        aria-expanded={sitlLabOpen}
        aria-controls="sitl-lab-drawer"
        onclick={toggleSitlLab}
      >
        <span>SITL Fault &amp; Current Lab</span>
        <span>{sitlLabOpen ? "▾" : "▸"}</span>
      </button>

      {#if sitlLabOpen}
        <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
        <div
          bind:this={sitlDrawerEl}
          id="sitl-lab-drawer"
          class="sitl-drawer"
          data-testid="sitl-lab-drawer"
          role="region"
          aria-label="SITL Fault and Current Lab controls"
          onkeydown={handleSitlDrawerKeydown}
        >
          <div class="sitl-actions">
            <button
              type="button"
              class="cmd-btn warning"
              data-testid="sitl-blackout-btn"
              onclick={() =>
                sendAction("sitl-companion-blackout", { param1: 350 })}
            >
              350 ms Blackout
            </button>
            <button
              type="button"
              class="cmd-btn warning"
              data-testid="sitl-crsf-btn"
              onclick={() =>
                sendAction("sitl-crsf-override", {
                  param1: safety.authority === "direct-crsf-override" ? 0 : 1,
                })}
            >
              {safety.authority === "direct-crsf-override"
                ? "Restore P2 Teleop"
                : "Inject P1 CRSF Override"}
            </button>
          </div>

          <div class="sitl-current-row">
            <label>
              <span>Curr N (m/s)</span>
              <input
                type="number"
                step="0.1"
                data-testid="sitl-current-north"
                bind:value={currentNorthMps}
              />
            </label>
            <label>
              <span>Curr E (m/s)</span>
              <input
                type="number"
                step="0.1"
                data-testid="sitl-current-east"
                bind:value={currentEastMps}
              />
            </label>
            <button
              type="button"
              class="cmd-btn"
              data-testid="sitl-current-apply-btn"
              onclick={applySitlCurrent}
            >
              Apply Current
            </button>
          </div>
        </div>
      {/if}
    </div>
  {/if}
</section>

<style>
  .control-panel {
    display: flex;
    flex-direction: column;
    gap: 8px;
    color: var(--ui-text-primary, #f1f5f9);
    font-family: var(--ui-font-sans);
    font-size: var(--ui-type-meta, 12px);
  }

  .control-panel.compact-safety {
    gap: 6px;
  }

  .control-panel.compact-safety .hazard-slot {
    margin-top: 2px;
    padding-top: 6px;
  }

  .panel-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
  }

  .header-title {
    display: flex;
    flex-direction: column;
    gap: 1px;
  }

  .eyebrow {
    font-size: var(--ui-type-meta, 12px);
    font-weight: 700;
    color: var(--ui-text-secondary, #cbd5e1);
  }

  .target-id {
    font-family: var(--ui-font-mono);
    font-variant-numeric: tabular-nums;
  }

  .tier-pill {
    padding: 2px 7px;
    border-radius: 999px;
    border: 1px solid var(--status-info, #38bdf8);
    background: var(--status-info-bg, rgba(56, 189, 248, 0.16));
    color: var(--status-info-text, #7dd3fc);
    font-size: var(--ui-type-meta, 12px);
    font-weight: 700;
    font-family: var(--ui-font-mono);
  }

  .tier-pill.supervisory {
    border-color: var(--status-warning, #f59e0b);
    background: var(--status-warning-bg, rgba(245, 158, 11, 0.16));
    color: var(--status-warning-text, #fbbf24);
  }

  .tier-pill.sitl {
    border-color: var(--skg-node-generic, #c4b5fd);
    background: var(--ui-surface-inset, #0b111e);
    color: var(--skg-node-generic, #c4b5fd);
  }

  .preemption-banner {
    display: flex;
    flex-direction: column;
    gap: 3px;
    padding: 6px 8px;
    border-radius: 5px;
    border: 1px solid var(--status-error, #ef4444);
    background: var(--status-error-bg, rgba(239, 68, 68, 0.16));
    color: var(--status-error-text, #fca5a5);
    font-size: var(--ui-type-meta, 12px);
  }

  .preempt-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 6px;
  }

  .latency-tag {
    font-family: var(--ui-font-mono);
    font-variant-numeric: tabular-nums;
    font-size: var(--ui-type-meta, 12px);
    color: var(--status-error-text, #fca5a5);
  }

  .signing-gate-banner {
    display: flex;
    flex-direction: column;
    gap: 3px;
    padding: 6px 8px;
    border-radius: 5px;
    border: 1px solid var(--status-warning, #f59e0b);
    background: var(--status-warning-bg, rgba(245, 158, 11, 0.16));
    color: var(--status-warning-text, #fbbf24);
    font-size: var(--ui-type-meta, 12px);
  }

  .error-banner {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 5px 8px;
    border-radius: 5px;
    border: 1px solid var(--status-warning, #f59e0b);
    background: var(--status-warning-bg, rgba(245, 158, 11, 0.16));
    color: var(--status-warning-text, #fbbf24);
    font-size: var(--ui-type-meta, 12px);
  }

  .dismiss-btn {
    padding: 2px 7px;
    border-radius: 5px;
    border: 1px solid var(--status-warning, #f59e0b);
    background: var(--ui-surface-inset, #0b111e);
    color: var(--status-warning-text, #fbbf24);
    font-family: inherit;
    font-size: var(--ui-type-meta, 12px);
    font-weight: 600;
    cursor: pointer;
  }

  .discrete-strip {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
  }

  .zone-eyebrow {
    font-size: var(--ui-type-meta, 12px);
    font-weight: 700;
    color: var(--ui-text-secondary, #cbd5e1);
  }

  .mode-section {
    display: flex;
    flex-direction: column;
    gap: 5px;
    padding: 6px 8px;
    border-radius: 5px;
    border: 1px solid var(--ui-border-subtle, #243248);
    background: var(--ui-surface-inset, #0b111e);
  }

  .mode-buttons-row {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
  }

  .mode-btn {
    flex: 1 1 110px;
    min-height: 28px;
  }

  .mode-btn.mode-active {
    border-color: var(--ui-border-interactive, #3b82f6);
    background: var(--ui-interactive-bg, rgba(59, 130, 246, 0.22));
    color: var(--ui-text-primary, #f1f5f9);
  }

  .cmd-btn {
    padding: 4px 8px;
    border-radius: 5px;
    border: 1px solid var(--ui-border-strong, #475569);
    background: var(--ui-surface-elevated, #172033);
    color: var(--ui-text-primary, #f1f5f9);
    font-family: inherit;
    font-size: var(--ui-type-meta, 12px);
    font-weight: 700;
    cursor: pointer;
  }

  .hold-pos-btn {
    flex: 1 1 112px;
    min-height: 32px;
    border-color: var(--ui-border-interactive, #3b82f6);
    background: var(--ui-interactive-bg, rgba(59, 130, 246, 0.22));
    color: var(--ui-text-primary, #f1f5f9);
    font-weight: 800;
  }

  .arm-hold-btn {
    position: relative;
    overflow: hidden;
    flex: 1 1 136px;
    min-width: 0;
    min-height: 32px;
    padding-bottom: 8px;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    border-color: var(--status-warning, #f59e0b);
    background: var(--status-warning-bg, rgba(245, 158, 11, 0.16));
    color: var(--status-warning-text, #fbbf24);
    touch-action: none;
    user-select: none;
  }

  .arm-hold-btn.holding,
  .disarm-hazard-btn.holding {
    border-color: var(--status-warning, #f59e0b);
  }

  .hold-btn-label {
    position: relative;
    z-index: 1;
    min-width: 0;
    overflow-wrap: anywhere;
    text-align: center;
  }

  .hold-progress-fill {
    position: absolute;
    left: 0;
    right: 0;
    bottom: 0;
    top: auto;
    height: 4px;
    transform-origin: left center;
    transform: scaleX(0);
    pointer-events: none;
    z-index: 0;
  }

  .hold-progress-fill.arm-fill {
    background: var(--status-warning, #f59e0b);
  }

  .hold-progress-fill.danger-fill {
    background: var(--status-error, #ef4444);
  }

  .hold-progress-fill.active {
    animation: hold-confirm-fill 600ms linear forwards;
  }

  @media (prefers-reduced-motion: reduce) {
    .hold-progress-fill.active {
      animation: hold-confirm-fill 600ms linear forwards !important;
    }
  }

  @keyframes hold-confirm-fill {
    from {
      transform: scaleX(0);
    }
    to {
      transform: scaleX(1);
    }
  }

  .cmd-btn:hover:not(:disabled) {
    border-color: var(--ui-border-interactive, #3b82f6);
  }

  .cmd-btn:disabled {
    opacity: 0.45;
    cursor: not-allowed;
  }

  .cmd-btn.danger {
    border-color: var(--status-error, #ef4444);
    background: var(--status-error-bg, rgba(239, 68, 68, 0.16));
    color: var(--status-error-text, #fca5a5);
  }

  .cmd-btn.danger:hover:not(:disabled) {
    border-color: var(--status-error, #ef4444);
  }

  .hazard-slot {
    display: flex;
    flex-direction: column;
    margin-top: 6px;
    padding-top: 10px;
    border-top: 1px solid rgba(239, 68, 68, 0.35);
  }

  .disarm-hazard-btn {
    position: relative;
    overflow: hidden;
    width: 100%;
    min-height: 36px;
    padding: 6px 12px 9px;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    font-size: var(--ui-type-body, 13px);
    font-weight: 800;
    letter-spacing: 0.01em;
    touch-action: none;
    user-select: none;
  }

  .arm-switch-reason {
    margin-top: 4px;
    text-align: center;
    color: var(--ui-text-secondary, #cbd5e1);
    font-size: var(--ui-type-meta, 12px);
    line-height: 1.3;
  }

  @media (pointer: coarse), (max-width: 480px) {
    .disarm-hazard-btn {
      min-height: 44px;
      min-width: 44px;
    }

    .hold-pos-btn,
    .arm-hold-btn,
    .mode-btn,
    .engage-btn {
      min-height: 44px;
    }
  }

  .cmd-btn.warning {
    border-color: var(--status-warning, #f59e0b);
    background: var(--status-warning-bg, rgba(245, 158, 11, 0.16));
    color: var(--status-warning-text, #fbbf24);
  }

  .command-status {
    display: flex;
    flex-direction: column;
    gap: 2px;
    padding: 5px 8px;
    border-radius: 5px;
    border: 1px solid var(--ui-border-strong, #475569);
    background: var(--ui-surface-inset, #0b111e);
    color: var(--ui-text-primary, #f1f5f9);
    font-size: var(--ui-type-meta, 12px);
  }

  .command-status.phase-confirmed {
    border-color: var(--status-success, #22c55e);
    background: var(--status-success-bg, rgba(34, 197, 94, 0.16));
    color: var(--status-success-text, #4ade80);
  }

  .command-status.phase-commit_unknown {
    border-color: var(--status-warning, #f59e0b);
    background: var(--status-warning-bg, rgba(245, 158, 11, 0.16));
    color: var(--status-warning-text, #fbbf24);
  }

  .command-status.phase-rejected,
  .command-status.phase-preempted {
    border-color: var(--status-error, #ef4444);
    background: var(--status-error-bg, rgba(239, 68, 68, 0.16));
    color: var(--status-error-text, #fca5a5);
  }

  .cmd-status-head {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
  }

  .cmd-action-group {
    display: inline-flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 4px;
    min-width: 0;
  }

  .cmd-target {
    font-family: var(--ui-font-mono);
    font-weight: 700;
    color: var(--ui-text-primary, #f1f5f9);
  }

  .cmd-sep {
    color: var(--ui-text-muted, #94a3b8);
  }

  .cmd-action {
    font-family: var(--ui-font-mono);
    text-transform: uppercase;
    color: var(--ui-text-secondary, #cbd5e1);
  }

  .cmd-detail {
    color: var(--ui-text-secondary, #cbd5e1);
    font-size: var(--ui-type-meta, 12px);
  }

  .supervisory-notice {
    display: flex;
    flex-direction: column;
    gap: 3px;
    padding: 7px 9px;
    border-radius: 5px;
    border: 1px solid var(--status-warning, #f59e0b);
    background: var(--status-warning-bg, rgba(245, 158, 11, 0.16));
    color: var(--status-warning-text, #fbbf24);
    font-size: var(--ui-type-meta, 12px);
  }

  .teleop-section {
    display: flex;
    flex-direction: column;
    gap: 6px;
    padding: 7px 8px;
    border-radius: 5px;
    border: 1px solid var(--ui-border-subtle, #243248);
    background: var(--ui-surface-inset, #0b111e);
  }

  .teleop-bar {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
  }

  .frame-label {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    color: var(--ui-text-secondary, #cbd5e1);
    font-size: var(--ui-type-meta, 12px);
  }

  .frame-select {
    padding: 3px 6px;
    border-radius: 4px;
    border: 1px solid var(--ui-border-strong, #475569);
    background: var(--ui-surface-secondary, #101726);
    color: var(--ui-text-primary, #f1f5f9);
    font-family: inherit;
    font-size: var(--ui-type-meta, 12px);
  }

  .engage-btn {
    padding: 4px 10px;
    border-radius: 5px;
    border: 1px solid var(--ui-border-interactive, #3b82f6);
    background: var(--ui-interactive-bg, rgba(59, 130, 246, 0.22));
    color: var(--ui-text-primary, #f1f5f9);
    font-family: inherit;
    font-size: var(--ui-type-meta, 12px);
    font-weight: 800;
    cursor: pointer;
  }

  .engage-btn.active {
    border-color: var(--status-success, #22c55e);
    background: var(--status-success-bg, rgba(34, 197, 94, 0.16));
    color: var(--status-success-text, #4ade80);
  }

  .engage-btn:disabled {
    opacity: 0.45;
    cursor: not-allowed;
  }

  .engagement-banner {
    padding: 4px 8px;
    border-radius: 4px;
    border: 1px solid var(--status-success, #22c55e);
    background: var(--status-success-bg, rgba(34, 197, 94, 0.16));
    color: var(--status-success-text, #4ade80);
    font-size: var(--ui-type-meta, 12px);
    font-weight: 700;
    text-align: center;
  }

  .velocity-pad {
    position: relative;
    height: 104px;
    border-radius: 6px;
    border: 1px dashed var(--ui-border-strong, #475569);
    background: var(--ui-surface-secondary, #101726);
    touch-action: none;
    user-select: none;
    overflow: hidden;
  }

  .velocity-pad.engaged {
    border-style: solid;
    border-color: var(--status-success, #22c55e);
    cursor: crosshair;
  }

  .velocity-pad:focus-visible {
    outline: 2px solid var(--ui-focus-ring, #38bdf8);
    outline-offset: 2px;
  }

  .pad-crosshair-h {
    position: absolute;
    left: 0;
    right: 0;
    top: 50%;
    height: 1px;
    background: var(--ui-border-subtle, #243248);
  }

  .pad-crosshair-v {
    position: absolute;
    top: 0;
    bottom: 0;
    left: 50%;
    width: 1px;
    background: var(--ui-border-subtle, #243248);
  }

  .pad-puck {
    position: absolute;
    left: 50%;
    top: 50%;
    width: 16px;
    height: 16px;
    border-radius: 999px;
    border: 2px solid var(--ui-interactive-primary, #3b82f6);
    background: var(--ui-interactive-bg, rgba(59, 130, 246, 0.22));
    pointer-events: none;
  }

  .velocity-pad.engaged .pad-puck {
    border-color: var(--status-success, #22c55e);
    background: var(--status-success-bg, rgba(34, 197, 94, 0.16));
  }

  .pad-overlay-hint {
    position: absolute;
    inset: 0;
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 6px;
    text-align: center;
    color: var(--ui-text-secondary, #cbd5e1);
    background: var(--ui-surface-overlay, rgba(16, 23, 38, 0.9));
    font-size: var(--ui-type-meta, 12px);
    pointer-events: none;
  }

  .axes-readout {
    display: flex;
    flex-wrap: wrap;
    justify-content: space-between;
    gap: 6px;
    color: var(--ui-text-secondary, #cbd5e1);
    font-family: var(--ui-font-mono);
    font-variant-numeric: tabular-nums;
    font-size: var(--ui-type-meta, 12px);
  }

  .sitl-section {
    display: flex;
    flex-direction: column;
    gap: 6px;
    border-top: 1px solid var(--ui-border-subtle, #243248);
    padding-top: 6px;
  }

  .sitl-toggle-btn {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 4px 8px;
    border-radius: 5px;
    border: 1px solid var(--ui-border-strong, #475569);
    background: var(--ui-surface-elevated, #172033);
    color: var(--ui-text-primary, #f1f5f9);
    font-family: inherit;
    font-size: var(--ui-type-meta, 12px);
    font-weight: 700;
    cursor: pointer;
  }

  .sitl-drawer {
    display: flex;
    flex-direction: column;
    gap: 6px;
    padding: 6px;
    border-radius: 5px;
    border: 1px solid var(--ui-border-subtle, #243248);
    background: var(--ui-surface-inset, #0b111e);
  }

  .sitl-actions {
    display: flex;
    flex-wrap: wrap;
    gap: 5px;
  }

  .sitl-current-row {
    display: flex;
    flex-wrap: wrap;
    align-items: flex-end;
    gap: 6px;
  }

  .sitl-current-row label {
    display: flex;
    flex-direction: column;
    gap: 2px;
    color: var(--ui-text-secondary, #cbd5e1);
    font-size: var(--ui-type-meta, 12px);
  }

  .sitl-current-row input {
    width: 72px;
    padding: 3px 5px;
    border-radius: 4px;
    border: 1px solid var(--ui-border-strong, #475569);
    background: var(--ui-surface-secondary, #101726);
    color: var(--ui-text-primary, #f1f5f9);
    font-family: var(--ui-font-mono);
    font-variant-numeric: tabular-nums;
    font-size: var(--ui-type-meta, 12px);
  }
</style>
