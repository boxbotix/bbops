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
    createActuationController,
  } from "$lib/control/actuation.svelte";
  import {
    type ActiveVehicleControlPanelState,
    type FleetFreshnessContext,
    buildExternalContactSummary,
    buildHealthStrip,
    buildVehicleCollisionIndex,
    evaluatePoisonedVehicleFreshness,
    evaluateVehicleFreshness,
    extractAbnormalHealthChips,
    formatLiveVideoStaleCopy,
    overlayLatestTelemetryTransition,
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
    freshnessContext?: FleetFreshnessContext;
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
    freshnessContext,
    onActiveControlStateChange,
    now,
    onSyncHash,
    guardedActions,
  }: Props = $props();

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

  let localControlState = $state<ActiveVehicleControlPanelState | null>(null);
  function handlePanelControlStateChange(
    next: ActiveVehicleControlPanelState | null,
  ): void {
    localControlState = next;
    onActiveControlStateChange?.(next);
  }

  onMount(() => {
    return () => {
      onActiveControlStateChange?.(null);
      if (ownedController) {
        ownedController.dispose();
        ownedController = null;
      }
    };
  });

  $effect(() => {
    if (
      viewportStore.pilotLayout === "map" &&
      viewportStore.lightsOut &&
      actuationController.engaged
    ) {
      void actuationController.disengageTeleop({ sendZero: true });
    }
  });

  const selectedEntity = $derived(viewportStore.selectedEntity);
  const selectedVehicle = $derived(
    isVehicleEntity(selectedEntity) ? selectedEntity : null,
  );
  const selectedContact = $derived(
    isExternalContactEntity(selectedEntity) ? selectedEntity : null,
  );
  const commandableVehicle = $derived(viewportStore.selectedCommandableVehicle);
  const collisionIndex = $derived(
    freshnessContext?.collisionIndex ??
      buildVehicleCollisionIndex(skgStore.entities.values(), (sysid) =>
        telemetryStore.getVehicleKeysForSysId?.(sysid),
      ),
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
          VEHICLE WORKSPACE · EXTERNAL CONTACT READ-ONLY
        </span>
      </div>
    {:else}
      <div class="pilot-toolbar-left">
        <span class="pilot-mode-label" data-testid="pilot-mode-label">
          VEHICLE WORKSPACE ·
          {#if viewportStore.pilotLayout === "map"}
            {showPilotLiveVideoSurface
              ? "VIDEO-PRIMARY + ATTITUDE PIP"
              : "MAP-PRIMARY + ATTITUDE PIP"}
          {:else}
            {showPilotLiveVideoSurface
              ? "50/50 PFD + VIDEO SPLIT"
              : "50/50 PFD + MAP SPLIT"}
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
          {viewportStore.pilotLayout === "map" ? "50/50 Split" : "Map-Primary"}
        </button>
      </div>
    {/if}
  </div>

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
          External COP tracks carry no BoxBotix 0xB1 authority or actuation
          channel. Vehicle PFD and guarded command surfaces are withheld.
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
          {now}
          {onSyncHash}
        />
      </div>
    </div>
  {:else if viewportStore.pilotLayout === "map"}
    <div class="pilot-map-primary" data-testid="pilot-map-primary">
      <TacticalCanvas
        {telemetryStore}
        {skgStore}
        {viewportStore}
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
    min-height: 300px;
    min-width: 0;
    font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
  }

  .pilot-toolbar {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 6px 10px;
    background: var(--ui-surface-secondary, #101726);
    border: 1px solid var(--ui-border-subtle, #1e293b);
    border-radius: 6px;
    font-size: 11px;
  }

  .pilot-toolbar-left {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 10px;
  }

  .pilot-mode-label {
    font-size: 11px;
    font-weight: 700;
    color: var(--ui-text-secondary, #94a3b8);
  }

  .abnormal-strip {
    display: inline-flex;
    flex-wrap: wrap;
    gap: 6px;
  }

  .exception-chip {
    padding: 2px 7px;
    border-radius: 4px;
    font-size: 11px;
    border: 1px solid transparent;
  }

  .exception-chip.severity-error {
    color: var(--status-error, #ef4444);
    background: var(--status-error-bg, rgba(239, 68, 68, 0.16));
    border-color: var(--status-error, #ef4444);
  }

  .exception-chip.severity-warning {
    color: var(--status-warning, #f59e0b);
    background: var(--status-warning-bg, rgba(245, 158, 11, 0.16));
    border-color: var(--status-warning, #f59e0b);
  }

  @media (min-width: 900px) and (min-height: 540px) {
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
      white-space: nowrap;
    }
  }

  .swap-btn {
    padding: 4px 10px;
    border-radius: 4px;
    border: 1px solid var(--ui-border-interactive, #3b82f6);
    background: rgba(59, 130, 246, 0.16);
    color: var(--ui-text-primary, #e2e8f0);
    font: inherit;
    font-size: 11px;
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
    padding: 3px 8px;
    border-radius: 999px;
    background: var(--ui-surface-elevated, #172033);
    border: 1px solid var(--ui-border-strong, #334155);
    color: var(--ui-text-secondary, #94a3b8);
    font-size: 11px;
    white-space: nowrap;
  }

  .video-status-pill[data-video-status="live"] {
    border-color: var(--ui-border-interactive, #3b82f6);
    color: var(--ui-text-primary, #e2e8f0);
  }

  .video-ctrl-btn {
    padding: 4px 9px;
    border-radius: 4px;
    border: 1px solid var(--ui-border-strong, #334155);
    background: var(--ui-surface-elevated, #172033);
    color: var(--ui-text-primary, #e2e8f0);
    font: inherit;
    font-size: 11px;
    font-weight: 600;
    cursor: pointer;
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
    border: 1px solid var(--ui-border-strong, #334155);
    background: rgba(15, 23, 42, 0.95);
    font-size: 11px;
    color: var(--ui-text-primary, #e2e8f0);
    box-shadow: 0 10px 26px rgba(0, 0, 0, 0.55);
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
    background: rgba(239, 68, 68, 0.14);
    color: var(--status-error, #ef4444);
    font-size: 11px;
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
    border: 1px solid rgba(34, 211, 238, 0.35);
    font-size: 11px;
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
    border-radius: 4px;
    background: rgba(34, 211, 238, 0.14);
    color: var(--skg-node-contact, #22d3ee);
    border: 1px solid rgba(34, 211, 238, 0.4);
    font-size: 10px;
    font-weight: 700;
  }

  .isolation-copy {
    margin: 0;
    color: var(--ui-text-secondary, #94a3b8);
    line-height: 1.4;
  }

  .contact-facts {
    display: flex;
    flex-direction: column;
    gap: 5px;
    color: var(--ui-text-secondary, #94a3b8);
    overflow-wrap: anywhere;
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
