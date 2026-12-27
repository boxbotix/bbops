<!--
  SPDX-License-Identifier: MIT
  Copyright (c) 2026 boxbotix
-->
<script lang="ts">
  import { onMount, untrack } from "svelte";
  import {
    TelemetryTraceBook,
    lookupMeasuredSysStatus,
  } from "$lib/bench/ring-buffer";
  import {
    type DiagnosticsDraftStore,
    createDiagnosticsDraftStore,
  } from "$lib/bench/tuning-rack";
  import { formatShellBanner } from "$lib/bootstrap";
  import AuthorityBanner from "$lib/components/AuthorityBanner.svelte";
  import BenchWorkspace from "$lib/components/BenchWorkspace.svelte";
  import CopWorkspace from "$lib/components/CopWorkspace.svelte";
  import CortexWorkspace from "$lib/components/CortexWorkspace.svelte";
  import FleetFilmstrip from "$lib/components/FleetFilmstrip.svelte";
  import PilotWorkspace from "$lib/components/PilotWorkspace.svelte";
  import type { ControlClient } from "$lib/control/actuation.svelte";
  import {
    type GraphSearchClient,
    createGraphSearchClient,
  } from "$lib/cortex/search-client";
  import {
    type AnalysisSessionStore,
    createAnalysisSessionStore,
  } from "$lib/cortex/session.svelte";
  import { type GraphQLClient, createGraphQLClient } from "$lib/graphql";
  import {
    type ActiveVehicleControlPanelState,
    type CopPanelOverrides,
    type CopSoloSection,
    type DistinctTelemetryFreshnessCounts,
    EMPTY_VEHICLE_COLLISION_INDEX,
    FLEET_FRESHNESS_TICK_MS,
    type FilmstripItemView,
    type FleetFreshnessContext,
    INITIAL_COP_PANEL_OVERRIDES,
    type VehicleCollisionIndex,
    buildVehicleCollisionIndex,
    measureDistinctTelemetryFreshness,
    resolveCopPanelLayout,
    revealCopInspectorOnSelect,
    selectFilmstripItems,
    summarizeFleetHealth,
    summarizeStreamReadiness,
    vehicleCollisionIndexSignature,
  } from "$lib/hud/view-model";
  import { isVehicleEntity, type SkgStore } from "$lib/stores/skg.svelte";
  import type { TelemetryStore } from "$lib/stores/telemetry.svelte";
  import { telemetryLookupKeyFromParts } from "$lib/uxs";
  import type {
    ViewportStore,
    WorkspaceMode,
  } from "$lib/stores/viewport.svelte";
  import {
    type VideoStreamStore,
    createVideoStreamStore,
  } from "$lib/video/whep.svelte";
  import { isEditableHotkeyTarget } from "$lib/viewport/hotkeys";

  interface Props {
    telemetryStore: TelemetryStore;
    skgStore: SkgStore;
    viewportStore: ViewportStore;
    videoStore?: VideoStreamStore;
    controlClient?: ControlClient;
    graphqlClient?: GraphQLClient;
    searchClient?: GraphSearchClient;
    traceBook?: TelemetryTraceBook;
    diagnosticsDraftStore?: DiagnosticsDraftStore;
    analysisSession?: AnalysisSessionStore;
    filmstripItems?: readonly FilmstripItemView[];
    now?: () => number;
    onSyncHash?: (hash: string) => void;
  }

  let {
    telemetryStore,
    skgStore,
    viewportStore,
    videoStore,
    controlClient,
    graphqlClient = createGraphQLClient(),
    searchClient = createGraphSearchClient(),
    traceBook = new TelemetryTraceBook(),
    diagnosticsDraftStore = createDiagnosticsDraftStore(),
    analysisSession,
    filmstripItems,
    now = () => Date.now(),
    onSyncHash,
  }: Props = $props();

  let ownedAnalysisSession: AnalysisSessionStore | null = null;
  function getShellAnalysisSession(): AnalysisSessionStore {
    if (!ownedAnalysisSession) {
      ownedAnalysisSession = createAnalysisSessionStore({
        skgStore,
        viewportStore,
        graphqlClient,
        searchClient,
      });
    }
    return ownedAnalysisSession;
  }

  const resolvedAnalysisSession = $derived.by(
    () => analysisSession ?? getShellAnalysisSession(),
  );

  let ownedVideoStore: VideoStreamStore | null = null;
  function getShellVideoStore(): VideoStreamStore {
    if (!ownedVideoStore) {
      ownedVideoStore = createVideoStreamStore();
    }
    return ownedVideoStore;
  }

  const resolvedVideoStore = $derived.by(
    () => videoStore ?? getShellVideoStore(),
  );

  let freshnessTick = $state(0);
  const clockNowMs = $derived.by(() => {
    void freshnessTick;
    return now();
  });

  let viewportWidth = $state(
    typeof window !== "undefined" ? window.innerWidth : 1440,
  );
  let viewportHeight = $state(
    typeof window !== "undefined" ? window.innerHeight : 900,
  );
  let copPanelOverrides = $state<CopPanelOverrides>(
    INITIAL_COP_PANEL_OVERRIDES,
  );
  let copSoloSection = $state<CopSoloSection>("summary");
  let unstickCompactTopbar = $state(false);

  let shellEl: HTMLElement | undefined = $state();
  let topbarEl: HTMLElement | undefined = $state();
  let stageHostEl: HTMLDivElement | undefined = $state();
  let lightsOutBtnEl: HTMLButtonElement | undefined = $state();

  function syncTopbarOffset(): void {
    if (typeof window !== "undefined") {
      viewportWidth = window.innerWidth;
      viewportHeight = window.innerHeight;
    }
    if (!topbarEl) {
      return;
    }
    const rect = topbarEl.getBoundingClientRect();
    const measuredH = rect.height || topbarEl.offsetHeight || 56;
    const shouldUnstick =
      viewportHeight > 0 &&
      (viewportHeight < 420 || measuredH > viewportHeight * 0.45);
    unstickCompactTopbar = shouldUnstick;
    const offsetPx = shouldUnstick
      ? 16
      : Math.max(56, Math.ceil(measuredH) + 12);
    const cssVal = `${offsetPx}px`;
    shellEl?.style.setProperty("--shell-topbar-offset", cssVal);
    if (typeof document !== "undefined") {
      document.documentElement.style.setProperty(
        "--shell-topbar-offset",
        cssVal,
      );
    }
  }

  onMount(() => {
    syncTopbarOffset();
    const handleResize = (): void => {
      syncTopbarOffset();
    };
    const handleDigitReveal = (ev: KeyboardEvent): void => {
      if (
        ev.defaultPrevented ||
        ev.repeat ||
        ev.ctrlKey ||
        ev.metaKey ||
        ev.altKey ||
        ev.shiftKey ||
        !viewportStore.characterShortcutsEnabled ||
        !/^[1-9]$/.test(ev.key) ||
        isEditableHotkeyTarget(ev.target as HTMLElement | null)
      ) {
        return;
      }
      const item = resolvedFilmstripItems[Number(ev.key) - 1];
      if (item) {
        revealInspectorForEntity(item.entityId);
      }
    };
    window.addEventListener("resize", handleResize);
    window.addEventListener("keydown", handleDigitReveal);
    const topbarObserver =
      typeof ResizeObserver !== "undefined" && topbarEl
        ? new ResizeObserver(() => syncTopbarOffset())
        : null;
    if (topbarObserver && topbarEl) {
      topbarObserver.observe(topbarEl);
    }

    const intervalId = setInterval(() => {
      freshnessTick += 1;
    }, FLEET_FRESHNESS_TICK_MS);
    return () => {
      window.removeEventListener("resize", handleResize);
      window.removeEventListener("keydown", handleDigitReveal);
      topbarObserver?.disconnect();
      if (typeof document !== "undefined") {
        document.documentElement.style.removeProperty("--shell-topbar-offset");
      }
      clearInterval(intervalId);
      if (!analysisSession && ownedAnalysisSession) {
        ownedAnalysisSession.dispose();
        ownedAnalysisSession = null;
      }
      if (!videoStore && ownedVideoStore) {
        ownedVideoStore.dispose();
        ownedVideoStore = null;
      }
    };
  });

  function collectFallbackTelemetryKeysForSysId(
    store: TelemetryStore,
    sysid: number,
  ): ReadonlySet<string> {
    // eslint-disable-next-line svelte/prefer-svelte-reactivity
    const keys = new Set<string>();
    for (const [k, snap] of store.kinematicsByKeyEntries?.() ?? []) {
      if (snap.sysid === sysid) {
        keys.add(k);
      }
    }
    return keys;
  }

  $effect(() => {
    const activeStage =
      viewportStore.workspace === "cop" || viewportStore.workspace === "pilot";
    const selected = viewportStore.selectedEntity;
    const vehicles = skgStore.vehicles;
    const telemetryKeysForSelectedSysId =
      isVehicleEntity(selected) && !selected.poisoned
        ? (telemetryStore.getVehicleKeysForSysId?.(selected.sysid) ??
          collectFallbackTelemetryKeysForSysId(telemetryStore, selected.sysid))
        : undefined;
    untrack(() => {
      resolvedVideoStore.setSurfaceActive(activeStage);
      resolvedVideoStore.reconcileSelection(
        selected,
        vehicles,
        telemetryKeysForSelectedSysId,
      );
    });
  });

  $effect(() => {
    for (const vehicle of skgStore.vehicles) {
      if (!vehicle.poisoned) {
        diagnosticsDraftStore.reconcileVehicleDomain(
          vehicle.id,
          vehicle.domain,
        );
      }
    }
  });

  let lastSelectedIdForPanels: string | null | undefined = undefined;
  $effect(() => {
    const selectedId = viewportStore.selectedEntityId;
    if (lastSelectedIdForPanels === undefined) {
      lastSelectedIdForPanels = selectedId;
      return;
    }
    if (selectedId !== lastSelectedIdForPanels) {
      lastSelectedIdForPanels = selectedId;
      if (selectedId) {
        copPanelOverrides = revealCopInspectorOnSelect(
          viewportWidth,
          viewportHeight,
          copPanelOverrides,
          selectedId,
        );
      }
    }
  });

  function revealInspectorForEntity(entityId: string): void {
    copPanelOverrides = revealCopInspectorOnSelect(
      viewportWidth,
      viewportHeight,
      copPanelOverrides,
      entityId,
    );
  }

  const banner = $derived(formatShellBanner("v0.1.0-dev"));
  const copPanelLayout = $derived(
    resolveCopPanelLayout(viewportWidth, viewportHeight, copPanelOverrides),
  );
  let activeControlState = $state<ActiveVehicleControlPanelState | null>(null);
  const getTelemetryKeysForSysId = (sysid: number): ReadonlySet<string> =>
    telemetryStore.getVehicleKeysForSysId?.(sysid) ??
    collectFallbackTelemetryKeysForSysId(telemetryStore, sysid);
  let cachedCollisionSig = "";
  let cachedCollisionIndex: VehicleCollisionIndex =
    EMPTY_VEHICLE_COLLISION_INDEX;
  const collisionIndex = $derived.by<VehicleCollisionIndex>(() => {
    const next = buildVehicleCollisionIndex(
      skgStore.entities.values(),
      getTelemetryKeysForSysId,
    );
    const sig = vehicleCollisionIndexSignature(next);
    if (sig === cachedCollisionSig) {
      return cachedCollisionIndex;
    }
    cachedCollisionSig = sig;
    cachedCollisionIndex = next;
    return next;
  });
  const selectedVideoLive = $derived(
    Boolean(
      isVehicleEntity(viewportStore.selectedEntity) &&
      !viewportStore.selectedEntity.poisoned &&
      resolvedVideoStore.status === "live",
    ),
  );
  const freshnessContext = $derived<FleetFreshnessContext>({
    telemetryStatus: telemetryStore.status,
    telemetryLastDisconnectedAt: telemetryStore.lastDisconnectedAt,
    telemetryEvents:
      telemetryStore.safetyEventsSnapshot?.() ?? telemetryStore.events,
    hasCurrentTelemetrySessionSample: (keyOrSysId) =>
      telemetryStore.hasCurrentSessionSample
        ? telemetryStore.hasCurrentSessionSample(keyOrSysId)
        : true,
    hasCurrentTelemetryKinematicsSample: (keyOrSysId) =>
      telemetryStore.hasCurrentSessionKinematics
        ? telemetryStore.hasCurrentSessionKinematics(keyOrSysId)
        : telemetryStore.hasCurrentSessionSample
          ? telemetryStore.hasCurrentSessionSample(keyOrSysId)
          : true,
    hasCurrentTelemetryLinkSample: (keyOrSysId) =>
      telemetryStore.hasCurrentSessionLinkReceipt
        ? telemetryStore.hasCurrentSessionLinkReceipt(keyOrSysId)
        : telemetryStore.hasCurrentSessionSample
          ? telemetryStore.hasCurrentSessionSample(keyOrSysId)
          : true,
    getTelemetryLink: (sysid) => telemetryStore.getLinkState(sysid),
    getTelemetryLinkByKey: (vkey, sysid) =>
      telemetryStore.getLinkState(telemetryLookupKeyFromParts(vkey, sysid)),
    getTelemetryKeysForSysId,
    collisionIndex,
    skgStatus: skgStore.status,
    skgSynced: skgStore.synced,
    skgLastSyncedRevision: skgStore.lastSyncedRevision,
    nowMs: clockNowMs,
  });
  const bannerFreshnessContext = $derived<FleetFreshnessContext>({
    ...freshnessContext,
    selectedVideoLive,
    activeControlState,
  });
  let cachedFreshnessCounts: DistinctTelemetryFreshnessCounts = {
    freshTelemetryVehicleCount: 0,
    knownVehicleCount: 0,
    oldestStaleAgeLabel: null,
  };
  const telemetryFreshnessCounts =
    $derived.by<DistinctTelemetryFreshnessCounts>(() => {
      const next = measureDistinctTelemetryFreshness(
        skgStore.entities.values(),
        telemetryStore,
        freshnessContext,
      );
      if (
        next.freshTelemetryVehicleCount ===
          cachedFreshnessCounts.freshTelemetryVehicleCount &&
        next.knownVehicleCount === cachedFreshnessCounts.knownVehicleCount &&
        next.oldestStaleAgeLabel === cachedFreshnessCounts.oldestStaleAgeLabel
      ) {
        return cachedFreshnessCounts;
      }
      cachedFreshnessCounts = next;
      return next;
    });
  const streamPills = $derived(
    summarizeStreamReadiness({
      telemetryStatus: telemetryStore.status,
      freshTelemetryVehicleCount:
        telemetryFreshnessCounts.freshTelemetryVehicleCount,
      knownVehicleCount: telemetryFreshnessCounts.knownVehicleCount,
      oldestStaleAgeLabel: telemetryFreshnessCounts.oldestStaleAgeLabel,
      skgStatus: skgStore.status,
      skgSynced: skgStore.synced,
      skgLastSyncedRevision: skgStore.lastSyncedRevision,
      skgEntityCount: skgStore.entities.size,
    }),
  );
  const fleetHealth = $derived(
    summarizeFleetHealth(skgStore.entities.values(), freshnessContext),
  );
  const resolvedFilmstripItems = $derived(
    filmstripItems ?? selectFilmstripItems(skgStore, freshnessContext),
  );

  $effect(() => {
    return traceBook.attach(telemetryStore, (sysid, vkey) =>
      lookupMeasuredSysStatus(skgStore, vkey ?? sysid),
    );
  });

  let lastWorkspace: WorkspaceMode | null = null;
  let lastLightsOut: boolean | null = null;
  let directNavSelection = false;
  let hadShellFocusBeforeUpdate = false;

  const WORKSPACE_TABS: ReadonlyArray<{
    mode: WorkspaceMode;
    label: string;
    keycap: string;
  }> = [
    { mode: "cop", label: "Fleet", keycap: "G" },
    { mode: "pilot", label: "Vehicle", keycap: "D" },
    { mode: "bench", label: "Diagnostics", keycap: "B" },
    { mode: "cortex", label: "Analysis", keycap: "K" },
  ];

  function selectWorkspace(mode: WorkspaceMode): void {
    if (mode !== viewportStore.workspace) {
      directNavSelection = true;
    }
    viewportStore.setWorkspace(mode);
    onSyncHash?.(viewportStore.toUrlHash());
  }

  function toggleLightsOut(): void {
    viewportStore.setLightsOut(!viewportStore.lightsOut);
    onSyncHash?.(viewportStore.toUrlHash());
  }

  function toggleCharacterShortcuts(): void {
    viewportStore.setCharacterShortcutsEnabled(
      !viewportStore.characterShortcutsEnabled,
    );
  }

  function toggleUiTheme(): void {
    viewportStore.toggleUiTheme();
  }

  $effect(() => {
    const activeTheme = viewportStore.uiTheme;
    if (typeof document !== "undefined") {
      document.documentElement.dataset.theme = activeTheme;
    }
  });

  onMount(() => {
    if (
      typeof window === "undefined" ||
      typeof window.matchMedia !== "function"
    ) {
      return;
    }
    const contrastMq = window.matchMedia("(prefers-contrast: more)");
    const motionMq = window.matchMedia("(prefers-reduced-motion: reduce)");
    viewportStore.setSystemPrefersHighContrast(contrastMq.matches);
    viewportStore.setPrefersReducedMotion(motionMq.matches);
    const onContrastChange = (ev: MediaQueryListEvent): void => {
      viewportStore.setSystemPrefersHighContrast(ev.matches);
    };
    const onMotionChange = (ev: MediaQueryListEvent): void => {
      viewportStore.setPrefersReducedMotion(ev.matches);
    };
    contrastMq.addEventListener?.("change", onContrastChange);
    motionMq.addEventListener?.("change", onMotionChange);
    return () => {
      contrastMq.removeEventListener?.("change", onContrastChange);
      motionMq.removeEventListener?.("change", onMotionChange);
    };
  });

  $effect.pre(() => {
    void viewportStore.workspace;
    void viewportStore.lightsOut;
    const activeEl =
      typeof document !== "undefined" ? document.activeElement : null;
    hadShellFocusBeforeUpdate = Boolean(
      activeEl &&
      activeEl !== document.body &&
      activeEl !== document.documentElement &&
      shellEl?.contains(activeEl),
    );
  });

  $effect(() => {
    const currentWorkspace = viewportStore.workspace;
    const currentLightsOut = viewportStore.lightsOut;
    if (lastWorkspace === null || lastLightsOut === null) {
      lastWorkspace = currentWorkspace;
      lastLightsOut = currentLightsOut;
      return;
    }

    const workspaceChanged = currentWorkspace !== lastWorkspace;
    const lightsOutChanged = currentLightsOut !== lastLightsOut;
    lastWorkspace = currentWorkspace;
    lastLightsOut = currentLightsOut;

    if (workspaceChanged) {
      const preserveNavButton = directNavSelection;
      directNavSelection = false;
      if (!preserveNavButton) {
        const stageEl = stageHostEl?.querySelector<HTMLElement>(
          "[data-workspace-stage]",
        );
        stageEl?.focus({ preventScroll: true });
        return;
      }
    }

    if (lightsOutChanged && hadShellFocusBeforeUpdate) {
      const activeEl =
        typeof document !== "undefined" ? document.activeElement : null;
      if (
        !activeEl ||
        activeEl === document.body ||
        activeEl === document.documentElement ||
        !activeEl.isConnected
      ) {
        lightsOutBtnEl?.focus({ preventScroll: true });
      }
    }
  });

  function jumpToFirstFault(): void {
    if (!fleetHealth.firstFaultEntityId) {
      return;
    }
    viewportStore.selectEntity(fleetHealth.firstFaultEntityId);
    revealInspectorForEntity(fleetHealth.firstFaultEntityId);
    onSyncHash?.(viewportStore.toUrlHash());
  }
</script>

<main
  bind:this={shellEl}
  class="workspace-shell"
  data-testid="workspace-shell"
  data-workspace={viewportStore.workspace}
  data-theme={viewportStore.uiTheme}
>
  <header
    bind:this={topbarEl}
    class="invariant-topbar"
    class:unstick={unstickCompactTopbar}
    data-testid="invariant-safety-topbar"
    aria-label="Invariant safety and workspace header"
  >
    <div class="topbar-brand-cluster">
      <div class="topbar-brand-head">
        <h1
          class="workspace-title"
          data-testid="workspace-title"
          title={banner}
        >
          bbops
        </h1>

        {#if fleetHealth.state === "fault"}
          <button
            type="button"
            class="fleet-fault-btn {fleetHealth.errorCount > 0
              ? 'severity-error'
              : 'severity-warning'}"
            data-testid="fleet-fault-badge"
            data-fleet-state="fault"
            data-stale-fault={fleetHealth.hasStaleFaultContext
              ? "true"
              : "false"}
            title={fleetHealth.badgeLabel}
            onclick={jumpToFirstFault}
          >
            {fleetHealth.badgeLabel}
          </button>
        {:else if fleetHealth.state === "nominal"}
          <span
            class="fleet-nominal-pill"
            data-testid="fleet-nominal-badge"
            data-fleet-state="nominal"
            title={fleetHealth.badgeLabel}
          >
            {fleetHealth.badgeLabel}
          </span>
        {:else}
          <span
            class="fleet-status-pill state-{fleetHealth.state}"
            data-testid="fleet-health-badge"
            data-fleet-state={fleetHealth.state}
            title={fleetHealth.badgeLabel}
          >
            {fleetHealth.badgeLabel}
          </span>
        {/if}
      </div>

      <div class="stream-pills" aria-label="Stream connection status">
        <span
          class="stream-pill"
          data-testid="stream-pill-telemetry"
          data-stream="ws1"
          data-status={streamPills.telemetry.status}
          data-tone={streamPills.telemetry.tone}
          title={`${streamPills.telemetry.label}: ${streamPills.telemetry.stateLabel} · ${streamPills.telemetry.detailLabel}`}
        >
          {streamPills.telemetry.label}:
          <strong>{streamPills.telemetry.stateLabel}</strong>
        </span>
        <span
          class="stream-pill"
          data-testid="stream-pill-fleet"
          data-stream="ws2"
          data-status={streamPills.fleetData.status}
          data-tone={streamPills.fleetData.tone}
          title={`${streamPills.fleetData.label}: ${streamPills.fleetData.stateLabel} · ${streamPills.fleetData.detailLabel}`}
        >
          {streamPills.fleetData.label}:
          <strong>{streamPills.fleetData.stateLabel}</strong>
        </span>
      </div>
    </div>

    <div class="topbar-authority-slot">
      <AuthorityBanner
        entity={viewportStore.selectedEntity}
        freshnessContext={bannerFreshnessContext}
        compact={true}
      />
    </div>

    <nav class="workspace-switcher" aria-label="Task workspaces">
      <div class="workspace-tabs-track">
        {#each WORKSPACE_TABS as tab (tab.mode)}
          {@const active = viewportStore.workspace === tab.mode}
          <button
            type="button"
            class="mode-btn"
            class:active
            data-testid="workspace-tab-{tab.mode}"
            aria-current={active ? "page" : undefined}
            aria-keyshortcuts={viewportStore.characterShortcutsEnabled
              ? tab.keycap
              : undefined}
            onclick={() => selectWorkspace(tab.mode)}
          >
            <span>{tab.label}</span>
            {#if viewportStore.characterShortcutsEnabled}
              <kbd>{tab.keycap}</kbd>
            {/if}
          </button>
        {/each}
      </div>

      <div class="workspace-chrome-row">
        <button
          type="button"
          class="chrome-btn"
          class:active={viewportStore.uiTheme === "daylight"}
          data-testid="theme-toggle"
          aria-pressed={viewportStore.uiTheme === "daylight"}
          title={viewportStore.uiTheme === "daylight"
            ? "Daylight high-contrast theme active (click for Dark theme)"
            : "Switch to outdoor Daylight high-contrast theme"}
          onclick={toggleUiTheme}
        >
          <span>Daylight</span>
        </button>

        <button
          bind:this={lightsOutBtnEl}
          type="button"
          class="chrome-btn"
          class:active={viewportStore.lightsOut}
          data-testid="lights-out-toggle"
          aria-pressed={viewportStore.lightsOut}
          aria-keyshortcuts={viewportStore.characterShortcutsEnabled
            ? "L"
            : undefined}
          title={viewportStore.characterShortcutsEnabled
            ? "Toggle Lights-Out display mode (L)"
            : "Toggle Lights-Out display mode"}
          onclick={toggleLightsOut}
        >
          <span>Lights-Out</span>
          {#if viewportStore.characterShortcutsEnabled}
            <kbd>L</kbd>
          {/if}
        </button>

        <button
          type="button"
          class="chrome-btn"
          class:active={viewportStore.characterShortcutsEnabled}
          data-testid="character-shortcuts-toggle"
          aria-pressed={viewportStore.characterShortcutsEnabled}
          title={viewportStore.characterShortcutsEnabled
            ? "Single-character keyboard shortcuts active (click to disable)"
            : "Single-character keyboard shortcuts disabled (Escape camera untether stays active)"}
          onclick={toggleCharacterShortcuts}
        >
          <span>
            {viewportStore.characterShortcutsEnabled
              ? "Shortcuts: On"
              : "Shortcuts: Off"}
          </span>
        </button>
      </div>
    </nav>
  </header>

  <div class="workspace-stage-host" bind:this={stageHostEl}>
    {#if viewportStore.workspace === "cop"}
      <CopWorkspace
        {telemetryStore}
        {skgStore}
        {viewportStore}
        videoStore={resolvedVideoStore}
        {freshnessContext}
        {now}
        {onSyncHash}
        {viewportWidth}
        {viewportHeight}
        panelOverrides={copPanelOverrides}
        onUpdatePanelOverrides={(next) => {
          copPanelOverrides = next;
        }}
        soloSection={copSoloSection}
        onSelectSoloSection={(next) => {
          copSoloSection = next;
        }}
      />
    {:else if viewportStore.workspace === "pilot"}
      <PilotWorkspace
        {telemetryStore}
        {skgStore}
        {viewportStore}
        videoStore={resolvedVideoStore}
        {controlClient}
        {freshnessContext}
        {viewportWidth}
        onActiveControlStateChange={(next) => {
          activeControlState = next;
        }}
        {now}
        {onSyncHash}
      />
    {:else if viewportStore.workspace === "bench"}
      <BenchWorkspace
        {telemetryStore}
        {skgStore}
        {viewportStore}
        {traceBook}
        draftStore={diagnosticsDraftStore}
        {onSyncHash}
      />
    {:else}
      <CortexWorkspace
        {skgStore}
        {viewportStore}
        {collisionIndex}
        {graphqlClient}
        {searchClient}
        analysisSession={resolvedAnalysisSession}
        {viewportWidth}
        {onSyncHash}
      />
    {/if}
  </div>

  {#if !viewportStore.lightsOut && !(viewportStore.workspace === "cop" && (copPanelLayout.rosterOpen || viewportWidth <= 480))}
    <FleetFilmstrip
      items={resolvedFilmstripItems}
      {viewportStore}
      {onSyncHash}
      onSelectEntity={revealInspectorForEntity}
    />
  {/if}
</main>

<style>
  .workspace-shell {
    display: flex;
    flex-direction: column;
    gap: 6px;
    padding: 8px;
    width: 100%;
    max-width: 100%;
    min-height: 100vh;
    min-height: 100dvh;
    overflow-x: clip;
    background: var(--ui-surface-primary, #090d16);
    color: var(--ui-text-primary, #e2e8f0);
  }

  .invariant-topbar {
    position: sticky;
    top: 0;
    z-index: 20;
    flex-shrink: 0;
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 6px;
    padding: 5px 8px;
    max-width: 100%;
    background: var(--ui-surface-secondary, #101726);
    border: 1px solid var(--ui-border-subtle, #1e293b);
    border-radius: 6px;
    box-shadow: 0 4px 12px rgba(2, 6, 23, 0.45);
  }

  .invariant-topbar.unstick {
    position: static;
    box-shadow: none;
  }

  @media (max-height: 419px) {
    .invariant-topbar {
      position: static;
      box-shadow: none;
    }
  }

  .topbar-brand-cluster {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 6px;
    min-width: 0;
    max-width: 100%;
  }

  .topbar-brand-head {
    display: inline-flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 6px;
    min-width: 0;
    max-width: 100%;
  }

  .workspace-title {
    margin: 0;
    font-size: var(--ui-type-lead, 15px);
    font-weight: 700;
    font-family: var(--ui-font-sans);
    max-width: 100%;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .stream-pills {
    display: inline-flex;
    flex-wrap: wrap;
    gap: 6px;
    min-width: 0;
    max-width: 100%;
    font-family: var(--ui-font-sans);
    font-size: var(--ui-type-meta, 12px);
  }

  .stream-pill,
  .fleet-nominal-pill,
  .fleet-status-pill {
    position: relative;
    padding: 2px 8px;
    border-radius: 999px;
    max-width: 100%;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    background: var(--ui-surface-inset, #0b111e);
    border: 1px solid var(--ui-border-subtle, #243248);
    color: var(--ui-text-secondary, #cbd5e1);
    font-family: var(--ui-font-sans);
    font-size: var(--ui-type-meta, 12px);
    cursor: default;
  }

  .stream-pill strong,
  .fleet-nominal-pill,
  .fleet-status-pill {
    font-variant-numeric: tabular-nums;
  }

  .stream-pill[data-tone="connected"] {
    border-color: var(--ui-border-strong, #475569);
    color: var(--ui-text-primary, #f1f5f9);
  }

  .stream-pill[data-tone="degraded"] {
    border-color: var(--status-warning, #f59e0b);
    color: var(--status-warning-text, #fbbf24);
  }

  .fleet-nominal-pill {
    border-color: var(--status-success, #22c55e);
    background: var(--status-success-bg, rgba(34, 197, 94, 0.16));
    color: var(--status-success-text, #4ade80);
    font-weight: 600;
  }

  .fleet-status-pill.state-stale,
  .fleet-status-pill.state-unavailable {
    color: var(--status-warning-text, #fbbf24);
    background: var(--status-warning-bg, rgba(245, 158, 11, 0.16));
    border-color: var(--status-warning, #f59e0b);
    font-weight: 600;
  }

  .fleet-fault-btn {
    padding: 3px 9px;
    border-radius: 5px;
    max-width: 100%;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    font-family: var(--ui-font-sans);
    font-size: var(--ui-type-meta, 12px);
    font-weight: 700;
    cursor: pointer;
  }

  .fleet-fault-btn.severity-error {
    color: var(--status-error-text, #fca5a5);
    background: var(--status-error-bg, rgba(239, 68, 68, 0.16));
    border: 1px solid var(--status-error, #ef4444);
  }

  .fleet-fault-btn.severity-warning {
    color: var(--status-warning-text, #fbbf24);
    background: var(--status-warning-bg, rgba(245, 158, 11, 0.16));
    border: 1px solid var(--status-warning, #f59e0b);
  }

  .topbar-authority-slot {
    flex: 1 1 min(520px, 100%);
    display: flex;
    justify-content: center;
    min-width: 0;
    max-width: 100%;
    overflow: hidden;
  }

  .workspace-switcher {
    display: inline-flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 4px;
    min-width: 0;
    max-width: 100%;
    font-family: var(--ui-font-sans);
    font-size: var(--ui-type-body, 13px);
  }

  .workspace-chrome-row {
    display: inline-flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 4px;
    min-width: 0;
    max-width: 100%;
  }

  .workspace-tabs-track {
    display: inline-flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 2px;
    padding: 2px;
    border-radius: 6px;
    background: var(--ui-surface-inset, #0b111e);
    border: 1px solid var(--ui-border-subtle, #243248);
    max-width: 100%;
  }

  .mode-btn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 4px;
    padding: 3px 8px;
    border-radius: 4px;
    max-width: 100%;
    white-space: nowrap;
    border: 1px solid transparent;
    background: transparent;
    color: var(--ui-text-secondary, #cbd5e1);
    font: inherit;
    font-weight: 600;
    cursor: pointer;
  }

  .mode-btn.active {
    background: var(--ui-surface-elevated, #172033);
    color: var(--ui-text-primary, #f1f5f9);
    box-shadow: inset 0 -2px 0 var(--ui-interactive-primary, #3b82f6);
  }

  .chrome-btn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 5px;
    padding: 3px 8px;
    border-radius: 5px;
    max-width: 100%;
    white-space: nowrap;
    font: inherit;
    font-weight: 600;
    cursor: pointer;
  }

  @media (min-width: 900px) and (min-height: 540px) and (pointer: fine) {
    .invariant-topbar {
      height: 60px;
      min-height: 60px;
      max-height: 60px;
      box-sizing: border-box;
      flex-wrap: nowrap;
      justify-content: flex-start;
      gap: 5px;
      padding: 1px 6px;
      overflow: hidden;
    }

    .topbar-brand-cluster {
      flex: 0 1 auto;
      display: flex;
      flex-direction: column;
      flex-wrap: nowrap;
      align-items: flex-start;
      justify-content: center;
      gap: 1px;
      max-width: 390px;
      max-height: 56px;
      overflow: hidden;
    }

    .topbar-brand-head {
      display: flex;
      flex-wrap: nowrap;
      align-items: center;
      gap: 5px;
      min-width: 0;
      max-width: 100%;
    }

    .workspace-title {
      flex-shrink: 0;
      font-size: var(--ui-type-body, 13px);
      line-height: 1.1;
    }

    .fleet-nominal-pill,
    .fleet-status-pill {
      flex: 0 1 auto;
      min-width: 0;
      max-width: 265px;
      padding: 0 6px;
      font-size: var(--ui-type-meta, 12px);
      line-height: 1.1;
    }

    .fleet-fault-btn {
      flex: 0 1 auto;
      min-width: 24px;
      min-height: 24px;
      height: 24px;
      max-width: 265px;
      padding: 0 6px;
      font-size: var(--ui-type-meta, 12px);
      line-height: 1.05;
    }

    .stream-pills {
      display: flex;
      flex-wrap: wrap;
      align-items: center;
      min-width: 0;
      max-width: 100%;
      gap: 1px 3px;
      overflow: hidden;
    }

    .stream-pill {
      flex: 0 1 auto;
      min-width: 0;
      padding: 0 5px;
      font-size: var(--ui-type-meta, 12px);
      line-height: 1.05;
    }

    .topbar-authority-slot {
      flex: 1 1 0;
      min-width: 0;
    }

    .workspace-switcher {
      flex: 0 0 auto;
      display: flex;
      flex-direction: column;
      flex-wrap: nowrap;
      align-items: flex-end;
      justify-content: center;
      gap: 2px;
      max-height: 56px;
      overflow: hidden;
      font-size: var(--ui-type-meta, 12px);
    }

    .workspace-tabs-track {
      padding: 0;
      gap: 2px;
      flex-wrap: nowrap;
      border: none;
      background: transparent;
    }

    .workspace-chrome-row {
      display: inline-flex;
      flex-wrap: nowrap;
      align-items: center;
      justify-content: flex-end;
      gap: 3px;
    }

    .mode-btn,
    .chrome-btn {
      min-height: 24px;
      height: 24px;
      padding: 0 5px;
      gap: 3px;
      line-height: 1.05;
    }

    .mode-btn {
      border: 1px solid var(--ui-border-subtle, #243248);
      background: var(--ui-surface-inset, #0b111e);
    }

    .mode-btn.active {
      background: var(--ui-surface-elevated, #172033);
      border-color: var(--ui-border-interactive, #3b82f6);
    }

    .chrome-btn::before {
      width: 5px;
      height: 5px;
    }
  }

  .mode-btn kbd,
  .chrome-btn kbd {
    padding: 0 4px;
    border-radius: 3px;
    background: var(--ui-surface-inset, #0b111e);
    border: 1px solid var(--ui-border-subtle, #243248);
    font-family: var(--ui-font-mono);
    font-size: var(--ui-type-meta, 12px);
    color: var(--ui-text-muted, #94a3b8);
  }

  .workspace-stage-host {
    flex: 1 0 auto;
    display: flex;
    flex-direction: column;
    min-height: 0;
    min-width: 0;
    max-width: 100%;
  }

  @media (min-width: 900px) and (min-height: 700px) {
    .workspace-shell {
      gap: 8px;
      padding: 10px;
      height: 100vh;
      height: 100dvh;
      max-height: 100dvh;
      overflow-y: hidden;
    }

    .invariant-topbar {
      position: relative;
      top: auto;
      gap: 6px;
      padding: 1px 10px;
      box-shadow: none;
    }

    .topbar-brand-cluster {
      gap: 1px;
    }

    .workspace-stage-host {
      flex: 1 1 0;
      overflow-y: auto;
      overflow-x: hidden;
    }
  }

  @media (min-width: 900px) and (max-width: 1199px) and (min-height: 540px) and (pointer: fine) {
    .workspace-shell {
      padding: 4px;
    }

    .invariant-topbar {
      gap: 3px;
      padding: 1px 4px;
    }

    .topbar-brand-cluster {
      max-width: 335px;
      gap: 1px;
    }

    .topbar-brand-head {
      gap: 4px;
    }

    .workspace-title {
      font-size: var(--ui-type-meta, 12px);
      line-height: 1;
    }

    .stream-pills {
      flex-direction: column;
      flex-wrap: nowrap;
      align-items: flex-start;
      gap: 1px;
    }

    .stream-pill {
      padding: 0 4px;
      font-size: var(--ui-type-meta, 12px);
      line-height: 1;
      letter-spacing: -0.02em;
    }

    .fleet-nominal-pill,
    .fleet-status-pill,
    .fleet-fault-btn {
      max-width: 175px;
      padding: 0 4px;
      font-size: var(--ui-type-meta, 12px);
      line-height: 1;
      letter-spacing: -0.015em;
    }

    .workspace-switcher {
      gap: 2px;
      font-size: var(--ui-type-meta, 12px);
      letter-spacing: -0.025em;
    }

    .workspace-chrome-row {
      gap: 2px;
    }

    .mode-btn,
    .chrome-btn {
      min-height: 24px;
      height: 24px;
      padding: 0 3px;
      gap: 2px;
      line-height: 1;
    }

    .mode-btn kbd,
    .chrome-btn kbd {
      padding: 0 1px;
      font-size: var(--ui-type-meta, 12px);
      line-height: 1;
    }
  }

  @media (min-width: 1200px) and (max-width: 1399px) and (min-height: 540px) and (pointer: fine) {
    .workspace-switcher {
      gap: 2px;
      font-size: var(--ui-type-meta, 12px);
      letter-spacing: -0.01em;
    }

    .mode-btn,
    .chrome-btn {
      min-height: 24px;
      height: 24px;
      padding: 0 4px;
      line-height: 1.05;
    }

    .mode-btn kbd,
    .chrome-btn kbd {
      line-height: 1;
    }
  }
</style>
