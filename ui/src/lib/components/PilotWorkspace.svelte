<!--
  SPDX-License-Identifier: MIT
  Copyright (c) 2026 boxbotix
-->
<script lang="ts">
  import { onMount } from "svelte";
  import type { Snippet } from "svelte";
  import ControlPanel from "$lib/components/ControlPanel.svelte";
  import TacticalCanvas from "$lib/components/TacticalCanvas.svelte";
  import VehicleHud from "$lib/components/VehicleHud.svelte";
  import {
    type ActuationController,
    type ControlClient,
    type MissionPlanStore,
    createActuationController,
    createMissionPlanStore,
  } from "$lib/control/actuation.svelte";
  import { buildStoreVehicleCollisionIndex } from "$lib/hud/store-bindings";
  import {
    type ActiveVehicleControlPanelState,
    type FleetFreshnessContext,
    buildExternalContactSummary,
    buildHealthStrip,
    evaluatePoisonedVehicleFreshness,
    evaluateVehicleFreshness,
    extractAbnormalHealthChips,
    formatLiveVideoStaleCopy,
    overlayLatestTelemetryTransition,
    stepTablistIndex,
  } from "$lib/hud/view-model";
  import {
    type SkgStore,
    type VehicleEntityState,
    isExternalContactEntity,
    isVehicleEntity,
  } from "$lib/stores/skg.svelte";
  import type { TelemetryStore } from "$lib/stores/telemetry.svelte";
  import type { ViewportStore } from "$lib/stores/viewport.svelte";
  import {
    parseVehicleEntityId,
    resolveVehicleKey,
    telemetryLookupKeyFromParts,
  } from "$lib/uxs";
  import {
    type VideoStreamStatus,
    type VideoStreamStore,
    attachVideoStream,
  } from "$lib/video/whep.svelte";

  const VIDEO_STATUS_LABELS: Readonly<Record<VideoStreamStatus, string>> = {
    live: "Live",
    connecting: "Connecting",
    paused: "Paused",
    unavailable: "Unavailable",
  };

  interface Props {
    telemetryStore: TelemetryStore;
    skgStore: SkgStore;
    viewportStore: ViewportStore;
    videoStore?: VideoStreamStore;
    controlClient?: ControlClient;
    missionPlanStore?: MissionPlanStore;
    freshnessContext?: FleetFreshnessContext;
    viewportWidth?: number;
    onActiveControlStateChange?: (
      next: ActiveVehicleControlPanelState | null,
    ) => void;
    now?: () => number;
    onSyncHash?: (hash: string) => void;
    guardedActions?: Snippet<[VehicleEntityState]>;
  }

  let {
    telemetryStore,
    skgStore,
    viewportStore,
    videoStore,
    controlClient,
    missionPlanStore,
    freshnessContext,
    viewportWidth,
    onActiveControlStateChange,
    now,
    onSyncHash,
    guardedActions,
  }: Props = $props();

  let localViewportWidth = $state(
    typeof window !== "undefined" ? window.innerWidth : 1440,
  );
  const resolvedWidth = $derived(viewportWidth ?? localViewportWidth);
  const isNarrowMobile = $derived(resolvedWidth <= 480);

  type PilotNarrowTask = "surface" | "controls";
  const PILOT_NARROW_TASKS: readonly PilotNarrowTask[] = [
    "surface",
    "controls",
  ];
  let narrowTask = $state<PilotNarrowTask>("surface");
  let narrowSurfaceTabEl: HTMLButtonElement | undefined = $state();
  let narrowControlsTabEl: HTMLButtonElement | undefined = $state();

  function handleNarrowTaskKeydown(
    task: PilotNarrowTask,
    ev: KeyboardEvent,
  ): void {
    if (ev.altKey || ev.ctrlKey || ev.metaKey) {
      return;
    }
    const currentIdx = PILOT_NARROW_TASKS.indexOf(task);
    const nextIdx = stepTablistIndex(
      currentIdx,
      ev.key,
      PILOT_NARROW_TASKS.length,
    );
    if (nextIdx === null) {
      return;
    }
    ev.preventDefault();
    const nextTask = PILOT_NARROW_TASKS[nextIdx] ?? "surface";
    narrowTask = nextTask;
    (nextTask === "surface" ? narrowSurfaceTabEl : narrowControlsTabEl)?.focus({
      preventScroll: true,
    });
  }

  let pilotSurfaceMode = $state<"video" | "map">("video");
  let lastVideoEntityId: string | null = null;
  $effect(() => {
    const entityId = selectedVehicle?.id ?? null;
    const isLive = videoStore?.status === "live";
    if (entityId !== lastVideoEntityId) {
      lastVideoEntityId = entityId;
      pilotSurfaceMode = "video";
    } else if (!isLive && pilotSurfaceMode !== "video") {
      pilotSurfaceMode = "video";
    }
  });

  let ownedController: ActuationController | null = null;
  function getActuationController(): ActuationController {
    if (!ownedController) {
      ownedController = createActuationController({
        telemetryStore,
        skgStore,
        client: controlClient,
        now,
      });
    }
    return ownedController;
  }
  const actuationController = $derived(getActuationController());

  const localMissionPlanStore = createMissionPlanStore();
  const resolvedMissionPlanStore = $derived(
    missionPlanStore ?? localMissionPlanStore,
  );

  let localControlState = $state<ActiveVehicleControlPanelState | null>(null);
  function handlePanelControlStateChange(
    next: ActiveVehicleControlPanelState | null,
  ): void {
    localControlState = next;
    onActiveControlStateChange?.(next);
  }

  onMount(() => {
    const syncLocalWidth = (): void => {
      localViewportWidth = window.innerWidth;
    };
    if (viewportWidth === undefined && typeof window !== "undefined") {
      syncLocalWidth();
      window.addEventListener("resize", syncLocalWidth);
    }
    return () => {
      if (viewportWidth === undefined && typeof window !== "undefined") {
        window.removeEventListener("resize", syncLocalWidth);
      }
      onActiveControlStateChange?.(null);
      if (ownedController) {
        ownedController.dispose();
        ownedController = null;
      }
    };
  });

  const selectedEntity = $derived(viewportStore.selectedEntity);
  const selectedVehicle = $derived(
    isVehicleEntity(selectedEntity) ? selectedEntity : null,
  );
  const selectedContact = $derived(
    isExternalContactEntity(selectedEntity) ? selectedEntity : null,
  );
  const commandableVehicle = $derived(viewportStore.selectedCommandableVehicle);

  const teleopControlsVisible = $derived(
    commandableVehicle !== null &&
      !selectedContact &&
      (isNarrowMobile
        ? narrowTask === "controls"
        : !(viewportStore.pilotLayout === "map" && viewportStore.lightsOut)),
  );

  $effect.pre(() => {
    if (!teleopControlsVisible && actuationController.hasTeleopSession) {
      void actuationController.disengageTeleop({ sendZero: true });
    }
  });
  const collisionIndex = $derived(
    freshnessContext?.collisionIndex ??
      buildStoreVehicleCollisionIndex(skgStore, telemetryStore),
  );

  $effect(() => {
    actuationController.reconcileVehicle(commandableVehicle, freshnessContext);
    if (!commandableVehicle || Boolean(guardedActions)) {
      if (localControlState !== null) {
        handlePanelControlStateChange(null);
      }
    }
  });
  const poisonedOwnshipId = $derived(
    selectedEntity?.poisoned && !selectedVehicle
      ? parseVehicleEntityId(selectedEntity.id)
      : null,
  );
  const isPoisonedOwnshipSelected = $derived(
    Boolean(selectedVehicle?.poisoned || poisonedOwnshipId !== null),
  );

  const contactSummary = $derived(
    selectedContact ? buildExternalContactSummary(selectedContact) : null,
  );

  const effectiveSelectedVehicle = $derived(
    selectedVehicle
      ? overlayLatestTelemetryTransition(
          selectedVehicle,
          freshnessContext?.telemetryEvents ??
            telemetryStore.safetyEventsSnapshot?.() ??
            telemetryStore.events,
          collisionIndex,
        )
      : null,
  );

  const selectedFreshness = $derived.by(() => {
    if (!freshnessContext) {
      return null;
    }
    if (effectiveSelectedVehicle) {
      const vkey =
        effectiveSelectedVehicle.vehicleKey ??
        parseVehicleEntityId(effectiveSelectedVehicle.id)?.vehicleKey ??
        String(effectiveSelectedVehicle.sysid);
      return evaluateVehicleFreshness(effectiveSelectedVehicle, {
        telemetryLink:
          freshnessContext.telemetryLink ??
          (freshnessContext.getTelemetryLinkByKey
            ? freshnessContext.getTelemetryLinkByKey(
                vkey,
                effectiveSelectedVehicle.sysid,
              )
            : freshnessContext.getTelemetryLink?.(
                effectiveSelectedVehicle.sysid,
              )) ??
          telemetryStore.getLinkState(
            telemetryLookupKeyFromParts(vkey, effectiveSelectedVehicle.sysid),
          ),
        telemetryStatus:
          freshnessContext.telemetryStatus ?? telemetryStore.status,
        skgStatus: freshnessContext.skgStatus ?? skgStore.status,
        skgSynced: freshnessContext.skgSynced ?? skgStore.synced,
        nowMs: freshnessContext.nowMs,
      });
    }
    if (selectedEntity && poisonedOwnshipId !== null) {
      return evaluatePoisonedVehicleFreshness(selectedEntity, {
        telemetryLink:
          freshnessContext.telemetryLink ??
          (freshnessContext.getTelemetryLinkByKey
            ? freshnessContext.getTelemetryLinkByKey(
                poisonedOwnshipId.vehicleKey,
                poisonedOwnshipId.sysid,
              )
            : freshnessContext.getTelemetryLink?.(poisonedOwnshipId.sysid)) ??
          telemetryStore.getLinkState(
            telemetryLookupKeyFromParts(
              poisonedOwnshipId.vehicleKey,
              poisonedOwnshipId.sysid,
            ),
          ),
        telemetryStatus:
          freshnessContext.telemetryStatus ?? telemetryStore.status,
        skgStatus: freshnessContext.skgStatus ?? skgStore.status,
        skgSynced: freshnessContext.skgSynced ?? skgStore.synced,
        nowMs: freshnessContext.nowMs,
      });
    }
    return null;
  });

  const abnormalChips = $derived(
    effectiveSelectedVehicle
      ? extractAbnormalHealthChips(
          buildHealthStrip(
            effectiveSelectedVehicle.healthFlags,
            effectiveSelectedVehicle.sysStatus,
          ),
        )
      : [],
  );

  function toggleLayout(): void {
    viewportStore.togglePilotLayout();
    onSyncHash?.(viewportStore.toUrlHash());
  }

  const showOwnshipVideoControls = $derived(
    Boolean(videoStore && selectedVehicle && !isPoisonedOwnshipSelected),
  );
  const videoLiveForSelected = $derived(
    Boolean(showOwnshipVideoControls && videoStore?.status === "live"),
  );
  const showPilotLiveVideoSurface = $derived(
    Boolean(
      videoLiveForSelected &&
      videoStore?.mediaStream !== null &&
      pilotSurfaceMode === "video",
    ),
  );
  const pilotFreshnessLabel = $derived.by(() => {
    if (!selectedFreshness || selectedFreshness.fresh) {
      return null;
    }
    if (!videoLiveForSelected) {
      return selectedFreshness.statusLabel;
    }
    if (
      selectedVehicle &&
      localControlState?.vehicleKey === resolveVehicleKey(selectedVehicle)
    ) {
      return formatLiveVideoStaleCopy(
        selectedFreshness.ageMs,
        localControlState.enabledActionLabels,
      );
    }
    const guaranteedAllLocked =
      isPoisonedOwnshipSelected ||
      selectedFreshness.staleReason === "link_lost" ||
      selectedFreshness.staleReason === "fleet_disconnected" ||
      effectiveSelectedVehicle?.authority === "direct-crsf-override";
    if (guaranteedAllLocked) {
      return formatLiveVideoStaleCopy(selectedFreshness.ageMs, []);
    }
    return selectedFreshness.statusLabel;
  });
  function splitPilotFreshnessLabel(text: string): {
    readonly primary: string;
    readonly detail: string;
  } {
    const parenIdx = text.indexOf(" (");
    if (parenIdx <= 0) {
      return { primary: text, detail: "" };
    }
    return {
      primary: text.slice(0, parenIdx),
      detail: text.slice(parenIdx),
    };
  }
</script>

{#snippet pilotVideoSurfaceSlot()}
  {#if showPilotLiveVideoSurface && videoStore?.mediaStream}
    <div
      class="pilot-video-surface"
      data-testid="pilot-video-surface"
      aria-hidden="true"
    >
      <video
        class="pilot-video-el"
        data-testid="pilot-video-element"
        muted
        playsinline
        autoplay
        tabindex="-1"
        aria-hidden="true"
        use:attachVideoStream={videoStore.mediaStream}
      ></video>
    </div>
  {/if}
{/snippet}

<div
  class="pilot-stage"
  data-testid="pilot-workspace"
  data-workspace-stage="pilot"
  role="region"
  aria-label="Vehicle workspace"
  tabindex="-1"
>
  <div class="pilot-toolbar" data-testid="pilot-toolbar">
    {#if contactSummary}
      <div class="pilot-toolbar-left">
        <span class="pilot-mode-label" data-testid="pilot-mode-label">
          Vehicle · External Contact (Read-Only)
        </span>
      </div>
    {:else}
      <div class="pilot-toolbar-left">
        <span class="pilot-mode-label" data-testid="pilot-mode-label">
          {#if isNarrowMobile}
            {showPilotLiveVideoSurface
              ? "Vehicle · Live Video"
              : "Vehicle · Map"}
          {:else if viewportStore.pilotLayout === "map"}
            {showPilotLiveVideoSurface
              ? "Vehicle · Live Video + Horizon Inset"
              : "Vehicle · Map + Horizon Inset"}
          {:else}
            {showPilotLiveVideoSurface
              ? "Vehicle · Split Horizon + Live Video"
              : "Vehicle · Split Horizon + Map"}
          {/if}
        </span>

        {#if selectedFreshness && !selectedFreshness.fresh}
          {@const rawPilotFreshness =
            pilotFreshnessLabel ?? selectedFreshness.statusLabel}
          {@const pilotFreshnessParts =
            splitPilotFreshnessLabel(rawPilotFreshness)}
          <span
            class="exception-chip severity-warning pilot-freshness-chip"
            data-testid="pilot-freshness-chip"
            title={rawPilotFreshness}
          >
            <span class="pilot-freshness-primary"
              >{pilotFreshnessParts.primary}</span
            >{#if pilotFreshnessParts.detail}<span
                class="pilot-freshness-detail"
                >{pilotFreshnessParts.detail}</span
              >{/if}
          </span>
        {/if}

        {#if abnormalChips.length > 0}
          <div
            class="abnormal-strip"
            data-testid="pilot-abnormal-strip"
            aria-label="Active vehicle health exceptions"
          >
            {#each abnormalChips as chip (chip.key)}
              <span
                class="exception-chip severity-{chip.severity}"
                data-chip-key={chip.key}
                title={`${chip.label}: ${chip.value}`}
              >
                {chip.label}: <strong>{chip.value}</strong>
              </span>
            {/each}
          </div>
        {/if}
      </div>

      <div class="pilot-toolbar-right">
        {#if showOwnshipVideoControls && videoStore}
          <div
            class="pilot-video-controls"
            data-testid="pilot-video-controls"
            role="group"
            aria-label="Vehicle live video controls"
          >
            <span
              class="video-status-pill"
              data-testid="pilot-video-status"
              data-video-status={videoStore.status}
            >
              Video: <strong>{VIDEO_STATUS_LABELS[videoStore.status]}</strong>
            </span>
            {#if videoStore.hasConfiguredStream}
              {#if videoStore.status === "live" || videoStore.status === "connecting"}
                <button
                  type="button"
                  class="video-ctrl-btn"
                  data-testid="pilot-video-pause-btn"
                  onclick={() => videoStore.pause()}
                >
                  Pause Video
                </button>
              {:else}
                <button
                  type="button"
                  class="video-ctrl-btn"
                  data-testid="pilot-video-pause-btn"
                  onclick={() => videoStore.resume()}
                >
                  Resume Video
                </button>
              {/if}
            {/if}
            {#if videoStore.status === "live" && videoStore.mediaStream !== null}
              <button
                type="button"
                class="video-ctrl-btn"
                data-testid="pilot-surface-toggle"
                aria-pressed={pilotSurfaceMode === "map"}
                onclick={() => {
                  pilotSurfaceMode =
                    pilotSurfaceMode === "video" ? "map" : "video";
                }}
              >
                {pilotSurfaceMode === "video" ? "Show Map" : "Show Video"}
              </button>
            {/if}
          </div>
        {/if}

        {#if !isNarrowMobile}
          <button
            type="button"
            class="swap-btn"
            data-testid="pilot-layout-toggle"
            aria-keyshortcuts={viewportStore.characterShortcutsEnabled
              ? "M"
              : undefined}
            onclick={toggleLayout}
          >
            {viewportStore.characterShortcutsEnabled
              ? "Swap Layout [M] →"
              : "Swap Layout →"}
            {viewportStore.pilotLayout === "map"
              ? "Split Horizon"
              : "Map + Horizon"}
          </button>
        {/if}
      </div>
    {/if}
  </div>

  {#if !contactSummary && isNarrowMobile}
    <div
      class="pilot-narrow-tabs"
      data-testid="pilot-narrow-task-tabs"
      role="tablist"
      aria-label="Vehicle task pane"
    >
      <button
        bind:this={narrowSurfaceTabEl}
        type="button"
        role="tab"
        class="narrow-tab"
        class:active={narrowTask === "surface"}
        aria-selected={narrowTask === "surface"}
        tabindex={narrowTask === "surface" ? 0 : -1}
        data-testid="pilot-narrow-tab-surface"
        onclick={() => {
          narrowTask = "surface";
        }}
        onkeydown={(ev) => handleNarrowTaskKeydown("surface", ev)}
      >
        Map / Video
      </button>
      <button
        bind:this={narrowControlsTabEl}
        type="button"
        role="tab"
        class="narrow-tab"
        class:active={narrowTask === "controls"}
        aria-selected={narrowTask === "controls"}
        tabindex={narrowTask === "controls" ? 0 : -1}
        data-testid="pilot-narrow-tab-controls"
        onclick={() => {
          narrowTask = "controls";
        }}
        onkeydown={(ev) => handleNarrowTaskKeydown("controls", ev)}
      >
        Controls
      </button>
    </div>
  {/if}

  {#if contactSummary}
    <div
      class="pilot-contact-isolation"
      data-testid="pilot-contact-isolation"
      aria-label="External COP contact read-only view"
    >
      <div class="contact-card">
        <div class="contact-card-head">
          <span class="contact-badge">EXTERNAL CONTACT · READ-ONLY</span>
          <strong>{contactSummary.title}</strong>
        </div>
        <p class="isolation-copy">
          External contacts carry no BoxBotix vehicle authority or command
          channel. Attitude instruments and vehicle commands are withheld.
        </p>
        <div class="contact-facts">
          <span>type: <strong>{contactSummary.contactType}</strong></span>
          <span>source: <strong>{contactSummary.source}</strong></span>
          <span>feed: <strong>{contactSummary.feedStatus}</strong></span>
          <span>observed: <strong>{contactSummary.observedAt}</strong></span>
          <span>received: <strong>{contactSummary.receivedAt}</strong></span>
          <span>expires: <strong>{contactSummary.expiresAt}</strong></span>
          <span
            >uncertainty: <strong>{contactSummary.uncertaintyLabel}</strong
            ></span
          >
        </div>
      </div>

      <div class="pilot-canvas-fill">
        <TacticalCanvas
          {telemetryStore}
          {skgStore}
          {viewportStore}
          {actuationController}
          {controlClient}
          missionPlanStore={resolvedMissionPlanStore}
          {freshnessContext}
          {now}
          {onSyncHash}
        />
      </div>
    </div>
  {:else if isNarrowMobile}
    <div
      class="pilot-narrow-stage"
      data-testid="pilot-narrow-stage"
      data-narrow-task={narrowTask}
    >
      <div class="pilot-canvas-fill" hidden={narrowTask !== "surface"}>
        <TacticalCanvas
          {telemetryStore}
          {skgStore}
          {viewportStore}
          {actuationController}
          {controlClient}
          missionPlanStore={resolvedMissionPlanStore}
          {freshnessContext}
          videoPrimary={showPilotLiveVideoSurface}
          surfaceSlot={pilotVideoSurfaceSlot}
          {now}
          {onSyncHash}
        />
      </div>

      {#if narrowTask === "controls"}
        <VehicleHud
          {telemetryStore}
          vehicle={selectedVehicle}
          {collisionIndex}
          skgStatus={skgStore.status}
          theme={viewportStore.uiTheme}
          {now}
        />
      {/if}

      {#if commandableVehicle}
        <div
          class="pilot-action-seam"
          class:compact-safety-dock={narrowTask === "surface"}
          data-testid="pilot-guarded-actions"
        >
          {#if guardedActions}
            {@render guardedActions(commandableVehicle)}
          {:else}
            <ControlPanel
              vehicle={commandableVehicle}
              {telemetryStore}
              {skgStore}
              {freshnessContext}
              {collisionIndex}
              videoLive={videoLiveForSelected}
              compactSafetyOnly={narrowTask === "surface"}
              onControlStateChange={handlePanelControlStateChange}
              controller={actuationController}
              {now}
            />
          {/if}
        </div>
      {:else if isPoisonedOwnshipSelected}
        <div class="pilot-poisoned-guard" data-testid="pilot-poisoned-guard">
          POISONED ENTITY — commandable actuation slot withheld.
        </div>
      {/if}
    </div>
  {:else if viewportStore.pilotLayout === "map"}
    <div class="pilot-map-primary" data-testid="pilot-map-primary">
      <TacticalCanvas
        {telemetryStore}
        {skgStore}
        {viewportStore}
        {actuationController}
        {controlClient}
        missionPlanStore={resolvedMissionPlanStore}
        {freshnessContext}
        videoPrimary={showPilotLiveVideoSurface}
        floatingOverlayInsets={!viewportStore.lightsOut
          ? { leftPx: 334, rightPx: commandableVehicle ? 346 : 4 }
          : undefined}
        surfaceSlot={pilotVideoSurfaceSlot}
        {now}
        {onSyncHash}
      />

      {#if !viewportStore.lightsOut}
        <div class="pilot-pip-hud" data-testid="pilot-hud-pip">
          <VehicleHud
            {telemetryStore}
            vehicle={selectedVehicle}
            {collisionIndex}
            skgStatus={skgStore.status}
            theme={viewportStore.uiTheme}
            {now}
          />
        </div>

        {#if commandableVehicle}
          <div
            class="pilot-action-seam floating"
            data-testid="pilot-guarded-actions"
          >
            {#if guardedActions}
              {@render guardedActions(commandableVehicle)}
            {:else}
              <ControlPanel
                vehicle={commandableVehicle}
                {telemetryStore}
                {skgStore}
                {freshnessContext}
                {collisionIndex}
                videoLive={videoLiveForSelected}
                onControlStateChange={handlePanelControlStateChange}
                controller={actuationController}
                {now}
              />
            {/if}
          </div>
        {:else if isPoisonedOwnshipSelected}
          <div class="pilot-poisoned-guard" data-testid="pilot-poisoned-guard">
            POISONED ENTITY — commandable actuation slot withheld.
          </div>
        {/if}
      {/if}
    </div>
  {:else}
    <div class="pilot-split-view" data-testid="pilot-split-view">
      <div class="pilot-pfd-column">
        <VehicleHud
          {telemetryStore}
          vehicle={selectedVehicle}
          {collisionIndex}
          skgStatus={skgStore.status}
          theme={viewportStore.uiTheme}
          {now}
        />

        {#if commandableVehicle}
          <div class="pilot-action-seam" data-testid="pilot-guarded-actions">
            {#if guardedActions}
              {@render guardedActions(commandableVehicle)}
            {:else}
              <ControlPanel
                vehicle={commandableVehicle}
                {telemetryStore}
                {skgStore}
                {freshnessContext}
                {collisionIndex}
                videoLive={videoLiveForSelected}
                onControlStateChange={handlePanelControlStateChange}
                controller={actuationController}
                {now}
              />
            {/if}
          </div>
        {:else if isPoisonedOwnshipSelected}
          <div class="pilot-poisoned-guard" data-testid="pilot-poisoned-guard">
            POISONED ENTITY — commandable actuation slot withheld.
          </div>
        {/if}
      </div>

      <div class="pilot-canvas-fill">
        <TacticalCanvas
          {telemetryStore}
          {skgStore}
          {viewportStore}
          {actuationController}
          {controlClient}
          missionPlanStore={resolvedMissionPlanStore}
          {freshnessContext}
          videoPrimary={showPilotLiveVideoSurface}
          surfaceSlot={pilotVideoSurfaceSlot}
          {now}
          {onSyncHash}
        />
      </div>
    </div>
  {/if}
</div>

<style>
  .pilot-stage {
    flex: 1;
    display: flex;
    flex-direction: column;
    gap: 8px;
    min-height: 260px;
    min-width: 0;
    font-family: var(--ui-font-sans);
    font-size: var(--ui-type-meta, 12px);
  }

  .pilot-toolbar {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 6px 10px;
    background: var(--ui-surface-secondary, #101726);
    border: 1px solid var(--ui-border-subtle, #243248);
    border-radius: 6px;
    font-size: var(--ui-type-meta, 12px);
  }

  .pilot-toolbar-left {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 10px;
  }

  .pilot-mode-label {
    font-size: var(--ui-type-body, 13px);
    font-weight: 700;
    color: var(--ui-text-primary, #f1f5f9);
  }

  .abnormal-strip {
    display: inline-flex;
    flex-wrap: wrap;
    gap: 6px;
  }

  .exception-chip {
    padding: 2px 7px;
    border-radius: 999px;
    font-size: var(--ui-type-meta, 12px);
    border: 1px solid transparent;
  }

  .exception-chip strong {
    font-family: var(--ui-font-mono);
    font-variant-numeric: tabular-nums;
  }

  .exception-chip.severity-error {
    color: var(--status-error-text, #fca5a5);
    background: var(--status-error-bg, rgba(239, 68, 68, 0.16));
    border-color: var(--status-error, #ef4444);
  }

  .exception-chip.severity-warning {
    color: var(--status-warning-text, #fbbf24);
    background: var(--status-warning-bg, rgba(245, 158, 11, 0.16));
    border-color: var(--status-warning, #f59e0b);
  }

  @media (min-width: 900px) and (min-height: 540px) and (pointer: fine) {
    .pilot-toolbar {
      height: 38px;
      min-height: 38px;
      max-height: 38px;
      box-sizing: border-box;
      flex-wrap: nowrap;
      gap: 6px;
      padding: 4px 10px;
      overflow: hidden;
    }

    .pilot-toolbar-left {
      flex: 1 1 0;
      min-width: 0;
      flex-wrap: nowrap;
      gap: 6px;
      overflow: hidden;
    }

    .pilot-mode-label {
      flex: 0 5 auto;
      min-width: 0;
      overflow: hidden;
      text-overflow: ellipsis;
      white-space: nowrap;
    }

    .pilot-freshness-chip {
      position: relative;
      flex: 0 0 auto;
      max-width: 100%;
      overflow: hidden;
      text-overflow: ellipsis;
      white-space: nowrap;
    }

    .pilot-freshness-detail {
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

    .abnormal-strip {
      flex: 0 15 auto;
      min-width: 0;
      flex-wrap: nowrap;
      gap: 4px;
      overflow: hidden;
    }

    .abnormal-strip .exception-chip {
      flex: 0 1 auto;
      min-width: 0;
      overflow: hidden;
      text-overflow: ellipsis;
      white-space: nowrap;
    }

    .pilot-toolbar-right,
    .pilot-video-controls {
      flex: 0 0 auto;
      flex-wrap: nowrap;
      gap: 5px;
    }

    .swap-btn,
    .video-ctrl-btn {
      min-height: 26px;
      padding: 2px 8px;
      white-space: nowrap;
    }
  }

  .swap-btn {
    padding: 4px 10px;
    border-radius: 5px;
    border: 1px solid var(--ui-border-interactive, #3b82f6);
    background: var(--ui-interactive-bg, rgba(59, 130, 246, 0.22));
    color: var(--ui-text-primary, #f1f5f9);
    font: inherit;
    font-size: var(--ui-type-meta, 12px);
    font-weight: 600;
    cursor: pointer;
  }

  .pilot-toolbar-right,
  .pilot-video-controls {
    display: inline-flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 6px;
  }

  .video-status-pill {
    padding: 2px 8px;
    border-radius: 999px;
    background: var(--ui-surface-inset, #0b111e);
    border: 1px solid var(--ui-border-subtle, #243248);
    color: var(--ui-text-secondary, #cbd5e1);
    font-size: var(--ui-type-meta, 12px);
    white-space: nowrap;
    cursor: default;
  }

  .video-status-pill[data-video-status="live"] {
    border-color: var(--ui-border-strong, #475569);
    color: var(--ui-text-primary, #f1f5f9);
  }

  .video-ctrl-btn {
    padding: 4px 9px;
    border-radius: 5px;
    border: 1px solid var(--ui-border-strong, #475569);
    background: var(--ui-surface-elevated, #172033);
    color: var(--ui-text-primary, #f1f5f9);
    font: inherit;
    font-size: var(--ui-type-meta, 12px);
    font-weight: 600;
    cursor: pointer;
  }

  .pilot-narrow-tabs {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 3px;
    padding: 3px;
    border-radius: 6px;
    background: var(--ui-surface-inset, #0b111e);
    border: 1px solid var(--ui-border-subtle, #243248);
  }

  .narrow-tab {
    padding: 4px 8px;
    border-radius: 4px;
    border: 1px solid transparent;
    background: transparent;
    color: var(--ui-text-secondary, #cbd5e1);
    font: inherit;
    font-size: var(--ui-type-meta, 12px);
    font-weight: 700;
    cursor: pointer;
  }

  .narrow-tab.active {
    background: var(--ui-surface-elevated, #172033);
    color: var(--ui-text-primary, #f1f5f9);
    box-shadow: inset 0 -2px 0 var(--ui-interactive-primary, #3b82f6);
  }

  .pilot-narrow-stage {
    flex: 1 1 auto;
    display: flex;
    flex-direction: column;
    gap: 8px;
    min-height: 0;
    min-width: 0;
  }

  .pilot-canvas-fill[hidden] {
    display: none;
  }

  .pilot-narrow-stage .pilot-canvas-fill:not([hidden]) {
    flex: 1 1 auto;
    min-height: 200px;
  }

  .pilot-video-surface {
    position: absolute;
    inset: 0;
    z-index: 1;
    background: #05080f;
    pointer-events: none;
  }

  .pilot-video-el {
    width: 100%;
    height: 100%;
    display: block;
    object-fit: contain;
    pointer-events: none;
  }

  .pilot-map-primary {
    position: relative;
    flex: 1;
    display: flex;
    flex-direction: column;
    min-height: 280px;
    min-width: 0;
  }

  .pilot-pip-hud {
    position: absolute;
    left: 12px;
    bottom: 12px;
    width: min(320px, calc(100% - 24px));
    z-index: 4;
    box-shadow: 0 10px 26px rgba(0, 0, 0, 0.55);
  }

  .pilot-action-seam {
    padding: 8px 10px;
    border-radius: 6px;
    border: 1px solid var(--ui-border-strong, #475569);
    background: var(--ui-surface-overlay, rgba(16, 23, 38, 0.96));
    font-size: var(--ui-type-meta, 12px);
    color: var(--ui-text-primary, #f1f5f9);
    box-shadow: 0 10px 26px rgba(0, 0, 0, 0.35);
  }

  .pilot-action-seam.compact-safety-dock {
    padding: 6px 8px;
    box-shadow: none;
  }

  .pilot-action-seam.floating {
    position: absolute;
    right: 12px;
    bottom: 12px;
    width: min(332px, calc(100% - 24px));
    max-height: calc(100% - 52px);
    overflow-y: auto;
    z-index: 5;
  }

  .pilot-poisoned-guard {
    padding: 8px 10px;
    border-radius: 6px;
    border: 1px solid var(--status-error, #ef4444);
    background: var(--status-error-bg, rgba(239, 68, 68, 0.16));
    color: var(--status-error-text, #fca5a5);
    font-size: var(--ui-type-meta, 12px);
    font-weight: 700;
  }

  .pilot-split-view {
    flex: 1;
    display: grid;
    grid-template-columns: minmax(300px, 1fr) minmax(0, 1fr);
    gap: 8px;
    min-height: 280px;
    min-width: 0;
  }

  .pilot-pfd-column,
  .pilot-canvas-fill {
    display: flex;
    flex-direction: column;
    gap: 8px;
    min-width: 0;
    min-height: 260px;
  }

  .pilot-contact-isolation {
    flex: 1;
    display: grid;
    grid-template-columns: 300px minmax(0, 1fr);
    gap: 8px;
    min-height: 280px;
    min-width: 0;
  }

  .contact-card {
    display: flex;
    flex-direction: column;
    gap: 10px;
    padding: 12px;
    min-width: 0;
    overflow-wrap: anywhere;
    border-radius: 6px;
    background: var(--ui-surface-secondary, #101726);
    border: 1px solid var(--ui-border-subtle, #243248);
    font-size: var(--ui-type-meta, 12px);
  }

  .contact-card-head {
    display: flex;
    flex-direction: column;
    gap: 4px;
    min-width: 0;
  }

  .contact-badge {
    align-self: flex-start;
    padding: 2px 6px;
    border-radius: 999px;
    background: var(--ui-surface-inset, #0b111e);
    color: var(--skg-node-contact, #22d3ee);
    border: 1px solid var(--skg-node-contact, #22d3ee);
    font-size: var(--ui-type-meta, 12px);
    font-weight: 700;
  }

  .isolation-copy {
    margin: 0;
    color: var(--ui-text-secondary, #cbd5e1);
    line-height: 1.4;
  }

  .contact-facts {
    display: flex;
    flex-direction: column;
    gap: 5px;
    color: var(--ui-text-secondary, #cbd5e1);
    overflow-wrap: anywhere;
  }

  .contact-facts strong {
    font-family: var(--ui-font-mono);
    font-variant-numeric: tabular-nums;
  }

  @media (max-width: 960px), (max-height: 699px) {
    .pilot-split-view,
    .pilot-contact-isolation {
      grid-template-columns: 1fr;
    }

    .pilot-pip-hud,
    .pilot-action-seam.floating {
      position: static;
      width: 100%;
      max-width: none;
    }
  }
</style>
