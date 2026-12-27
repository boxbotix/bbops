<!--
  SPDX-License-Identifier: MIT
  Copyright (c) 2026 boxbotix
-->
<script lang="ts">
  import { onMount, tick } from "svelte";
  import TacticalCanvas from "$lib/components/TacticalCanvas.svelte";
  import {
    COP_SOLO_SECTIONS,
    type CopPanelName,
    type CopPanelOverrides,
    type CopSoloSection,
    type FleetFreshnessContext,
    INITIAL_COP_PANEL_OVERRIDES,
    type VehicleFreshnessView,
    buildExternalContactSummary,
    buildFaultedOwnshipEntries,
    buildVehicleBannerView,
    buildVehicleCollisionIndex,
    closeCopPanelOnEscape,
    computeFlightMetrics,
    doesVehicleCollide,
    evaluatePoisonedVehicleFreshness,
    evaluateVehicleFreshness,
    evaluateVehicleSafetySeverity,
    formatRosterVehicleBaseLabel,
    formatRosterVehicleLabel,
    overlayLatestTelemetryTransition,
    resolveCopPanelLayout,
    resolveLiveVehiclePose,
    resolveVehicleEndpoint,
    revealCopInspectorOnSelect,
    selectBannerPresentation,
    selectCopSoloSection,
    selectFilmstripItems,
    stepTablistIndex,
    summarizeFleetHealth,
    toggleCopPanel,
  } from "$lib/hud/view-model";
  import {
    formatEntityTriples,
    formatTransitionEvent,
  } from "$lib/skg/graphology-adapter";
  import {
    type CopEntityState,
    type SkgStore,
    type VehicleEntityState,
    isExternalContactEntity,
    isVehicleEntity,
  } from "$lib/stores/skg.svelte";
  import type { TelemetryStore } from "$lib/stores/telemetry.svelte";
  import {
    parseVehicleEntityId,
    resolveVehicleKey,
    telemetryLookupKey,
    telemetryLookupKeyFromParts,
  } from "$lib/uxs";
  import type {
    ViewportStore,
    WorkspaceMode,
  } from "$lib/stores/viewport.svelte";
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
    freshnessContext?: FleetFreshnessContext;
    now?: () => number;
    onSyncHash?: (hash: string) => void;
    viewportWidth?: number;
    viewportHeight?: number;
    panelOverrides?: CopPanelOverrides;
    onUpdatePanelOverrides?: (next: CopPanelOverrides) => void;
    soloSection?: CopSoloSection;
    onSelectSoloSection?: (next: CopSoloSection) => void;
  }

  let {
    telemetryStore,
    skgStore,
    viewportStore,
    videoStore,
    freshnessContext,
    now,
    onSyncHash,
    viewportWidth,
    viewportHeight,
    panelOverrides,
    onUpdatePanelOverrides,
    soloSection,
    onSelectSoloSection,
  }: Props = $props();

  let localViewportWidth = $state(
    typeof window !== "undefined" ? window.innerWidth : 1440,
  );
  let localViewportHeight = $state(
    typeof window !== "undefined" ? window.innerHeight : 900,
  );
  let localPanelOverrides = $state<CopPanelOverrides>(
    INITIAL_COP_PANEL_OVERRIDES,
  );
  let localSoloSection = $state<CopSoloSection>("summary");
  type CopNarrowTask = "map" | "inspector" | "roster";
  const COP_NARROW_TASKS: readonly CopNarrowTask[] = [
    "map",
    "inspector",
    "roster",
  ];
  let narrowTask = $state<CopNarrowTask>("map");

  const resolvedWidth = $derived(viewportWidth ?? localViewportWidth);
  const resolvedHeight = $derived(viewportHeight ?? localViewportHeight);
  const isNarrowMobile = $derived(
    resolvedWidth <= 480 && !viewportStore.lightsOut,
  );
  const resolvedOverrides = $derived(panelOverrides ?? localPanelOverrides);
  const activeSection = $derived(soloSection ?? localSoloSection);
  const panelLayout = $derived(
    resolveCopPanelLayout(resolvedWidth, resolvedHeight, resolvedOverrides),
  );
  const freshLoadCanvasFitDelta = $derived.by(() => {
    if (viewportStore.lightsOut || !panelLayout.boundedShell) {
      return { widthDeltaPx: 0, heightDeltaPx: 0 };
    }
    const defaultLayout = resolveCopPanelLayout(resolvedWidth, resolvedHeight);
    const rosterRailW = panelLayout.tier === "wide" ? 228 : 204;
    const inspectorRailW = panelLayout.tier === "wide" ? 318 : 304;
    const currentRailsW =
      (panelLayout.rosterOpen ? rosterRailW : 0) +
      (panelLayout.inspectorOpen ? inspectorRailW : 0);
    const defaultRailsW =
      (defaultLayout.rosterOpen ? rosterRailW : 0) +
      (defaultLayout.inspectorOpen ? inspectorRailW : 0);
    const widthDeltaPx = currentRailsW - defaultRailsW;
    // Opening Roster hides FleetFilmstrip (~66 px) and moves the collapsed Roster header (~44 px) out of row 1.
    const heightDeltaPx =
      panelLayout.rosterOpen && !defaultLayout.rosterOpen ? -114 : 0;
    return { widthDeltaPx, heightDeltaPx };
  });

  function formatRosterVehicleSubtitleParts(
    vehicle: VehicleEntityState,
    vFresh: VehicleFreshnessView | null,
    isStale: boolean,
  ): {
    readonly domainPrefix: string | null;
    readonly armLabel: string;
    readonly staleSuffix: string | null;
  } {
    const trimmedTitle = vehicle.title?.trim() ?? "";
    const hasDistinctTitle =
      trimmedTitle.length > 0 &&
      trimmedTitle.toLowerCase() !== vehicle.domain.toLowerCase();
    const armLabel = vehicle.armed ? "ARMED" : "DISARMED";
    const staleDetail =
      isStale && vFresh
        ? vFresh.decodeErrorAgeLabel
          ? `${vFresh.ageLabel} · decode error ${vFresh.decodeErrorAgeLabel}`
          : vFresh.ageLabel
        : null;
    return {
      domainPrefix: hasDistinctTitle ? vehicle.domain : null,
      armLabel,
      staleSuffix: staleDetail ? `LAST KNOWN (${staleDetail})` : null,
    };
  }

  let stageEl: HTMLDivElement | undefined = $state();
  let rosterToggleEl: HTMLButtonElement | undefined = $state();
  let rosterBodyEl: HTMLDivElement | undefined = $state();
  let inspectorToggleEl: HTMLButtonElement | undefined = $state();
  let inspectorBodyEl: HTMLDivElement | undefined = $state();
  let summaryTabEl: HTMLButtonElement | undefined = $state();
  let alertsTabEl: HTMLButtonElement | undefined = $state();
  let skgTabEl: HTMLButtonElement | undefined = $state();
  let narrowMapTabEl: HTMLButtonElement | undefined = $state();
  let narrowInspectorTabEl: HTMLButtonElement | undefined = $state();
  let narrowRosterTabEl: HTMLButtonElement | undefined = $state();
  let panelHostEl: HTMLDivElement | undefined = $state();
  let hadPanelFocusBeforeUpdate = false;
  let hadRosterBodyFocusBeforeUpdate = false;
  let hadInspectorBodyFocusBeforeUpdate = false;

  onMount(() => {
    if (viewportWidth !== undefined && viewportHeight !== undefined) {
      return;
    }
    const syncLocalViewport = (): void => {
      localViewportWidth = window.innerWidth;
      localViewportHeight = window.innerHeight;
    };
    syncLocalViewport();
    window.addEventListener("resize", syncLocalViewport);
    return () => {
      window.removeEventListener("resize", syncLocalViewport);
    };
  });

  function updatePanelOverrides(next: CopPanelOverrides): void {
    if (onUpdatePanelOverrides) {
      onUpdatePanelOverrides(next);
    } else {
      localPanelOverrides = next;
    }
  }

  let lastStandaloneSelectedId: string | null | undefined = undefined;
  $effect(() => {
    const selectedId = viewportStore.selectedEntityId;
    if (panelOverrides !== undefined) {
      lastStandaloneSelectedId = selectedId;
      return;
    }
    if (lastStandaloneSelectedId === undefined) {
      lastStandaloneSelectedId = selectedId;
      return;
    }
    if (selectedId !== lastStandaloneSelectedId) {
      lastStandaloneSelectedId = selectedId;
      if (selectedId) {
        localPanelOverrides = revealCopInspectorOnSelect(
          resolvedWidth,
          resolvedHeight,
          localPanelOverrides,
          selectedId,
        );
      }
    }
  });

  const collisionIndex = $derived(
    freshnessContext?.collisionIndex ??
      buildVehicleCollisionIndex(skgStore.entities.values(), (sysid) =>
        telemetryStore.getVehicleKeysForSysId?.(sysid),
      ),
  );

  const resolvedTelemetryEvents = $derived(
    freshnessContext?.telemetryEvents ??
      telemetryStore.safetyEventsSnapshot?.() ??
      telemetryStore.events,
  );

  const resolvedFreshnessContext = $derived<FleetFreshnessContext | undefined>(
    freshnessContext
      ? {
          telemetryStatus:
            freshnessContext.telemetryStatus ?? telemetryStore.status,
          telemetryLastDisconnectedAt:
            freshnessContext.telemetryLastDisconnectedAt ??
            telemetryStore.lastDisconnectedAt,
          telemetryEvents: resolvedTelemetryEvents,
          hasCurrentTelemetrySessionSample:
            freshnessContext.hasCurrentTelemetrySessionSample ??
            ((k) =>
              telemetryStore.hasCurrentSessionSample
                ? telemetryStore.hasCurrentSessionSample(k)
                : true),
          hasCurrentTelemetryKinematicsSample:
            freshnessContext.hasCurrentTelemetryKinematicsSample ??
            ((k) =>
              telemetryStore.hasCurrentSessionKinematics
                ? telemetryStore.hasCurrentSessionKinematics(k)
                : telemetryStore.hasCurrentSessionSample
                  ? telemetryStore.hasCurrentSessionSample(k)
                  : true),
          hasCurrentTelemetryLinkSample:
            freshnessContext.hasCurrentTelemetryLinkSample ??
            ((k) =>
              telemetryStore.hasCurrentSessionLinkReceipt
                ? telemetryStore.hasCurrentSessionLinkReceipt(k)
                : telemetryStore.hasCurrentSessionSample
                  ? telemetryStore.hasCurrentSessionSample(k)
                  : true),
          telemetryLink: freshnessContext.telemetryLink,
          getTelemetryLink: (sysid) =>
            freshnessContext.getTelemetryLink?.(sysid) ??
            telemetryStore.getLinkState(sysid),
          getTelemetryLinkByKey: (vkey, sysid) =>
            freshnessContext.getTelemetryLinkByKey
              ? freshnessContext.getTelemetryLinkByKey(vkey, sysid)
              : (freshnessContext.getTelemetryLink?.(sysid) ??
                telemetryStore.getLinkState(
                  telemetryLookupKeyFromParts(vkey, sysid),
                )),
          getTelemetryKeysForSysId:
            freshnessContext.getTelemetryKeysForSysId ??
            ((sysid) => telemetryStore.getVehicleKeysForSysId?.(sysid)),
          collisionIndex,
          selectedVideoLive:
            freshnessContext.selectedVideoLive ??
            Boolean(
              isVehicleEntity(viewportStore.selectedEntity) &&
              !viewportStore.selectedEntity.poisoned &&
              videoStore?.status === "live",
            ),
          activeControlState: freshnessContext.activeControlState,
          skgStatus: freshnessContext.skgStatus ?? skgStore.status,
          skgSynced: freshnessContext.skgSynced ?? skgStore.synced,
          skgLastSyncedRevision:
            freshnessContext.skgLastSyncedRevision !== undefined
              ? freshnessContext.skgLastSyncedRevision
              : skgStore.lastSyncedRevision,
          nowMs: freshnessContext.nowMs,
        }
      : undefined,
  );

  function getVehicleFreshness(
    vehicle: VehicleEntityState,
  ): VehicleFreshnessView | null {
    if (!resolvedFreshnessContext) {
      return null;
    }
    const vkey = resolveVehicleKey(vehicle);
    return evaluateVehicleFreshness(vehicle, {
      telemetryLink:
        resolvedFreshnessContext.telemetryLink ??
        (resolvedFreshnessContext.getTelemetryLinkByKey
          ? resolvedFreshnessContext.getTelemetryLinkByKey(vkey, vehicle.sysid)
          : resolvedFreshnessContext.getTelemetryLink?.(vehicle.sysid)),
      telemetryStatus: resolvedFreshnessContext.telemetryStatus,
      skgStatus: resolvedFreshnessContext.skgStatus,
      skgSynced: resolvedFreshnessContext.skgSynced,
      nowMs: resolvedFreshnessContext.nowMs,
    });
  }

  const selectedEntity = $derived(viewportStore.selectedEntity);
  const rawSelectedVehicle = $derived(
    isVehicleEntity(selectedEntity) ? selectedEntity : null,
  );
  const selectedVehicle = $derived(
    rawSelectedVehicle
      ? overlayLatestTelemetryTransition(
          rawSelectedVehicle,
          resolvedTelemetryEvents,
          collisionIndex,
        )
      : null,
  );
  const selectedContact = $derived(
    isExternalContactEntity(selectedEntity) ? selectedEntity : null,
  );
  const selectedFreshness = $derived(
    selectedVehicle ? getVehicleFreshness(selectedVehicle) : null,
  );

  const vehicleSummary = $derived(
    selectedVehicle
      ? buildVehicleBannerView(
          selectedVehicle,
          selectedFreshness,
          resolvedFreshnessContext ?? { collisionIndex },
        )
      : null,
  );
  const poisonedSummary = $derived.by(() => {
    if (selectedVehicle || selectedContact || !selectedEntity) {
      return null;
    }
    const banner = selectBannerPresentation(
      selectedEntity,
      resolvedFreshnessContext,
    );
    return banner?.kind === "poisoned-uxs-vehicle" ? banner : null;
  });
  const contactSummary = $derived(
    selectedContact ? buildExternalContactSummary(selectedContact) : null,
  );

  const livePose = $derived.by(() => {
    if (!selectedVehicle) {
      return null;
    }
    const lookupKey = telemetryLookupKey(selectedVehicle);
    const fast = telemetryStore.getKinematics(lookupKey);
    return resolveLiveVehiclePose(selectedVehicle, {
      fast,
      telemetryLink: telemetryStore.getLinkState(lookupKey),
      telemetryStatus: telemetryStore.status,
      telemetryLastDisconnectedAt: telemetryStore.lastDisconnectedAt,
      telemetryKinematicsSessionFresh:
        telemetryStore.hasCurrentSessionKinematics
          ? telemetryStore.hasCurrentSessionKinematics(lookupKey)
          : telemetryStore.hasCurrentSessionSample?.(lookupKey),
      skgStatus: skgStore.status,
      nowMs: freshnessContext?.nowMs,
    });
  });

  const liveMetrics = $derived(
    livePose && livePose.hasLocalPos
      ? computeFlightMetrics(livePose.ned, livePose.vel)
      : null,
  );

  const fallbackFreshnessContext = $derived<FleetFreshnessContext>({
    telemetryStatus: telemetryStore.status,
    telemetryLastDisconnectedAt: telemetryStore.lastDisconnectedAt,
    telemetryEvents: resolvedTelemetryEvents,
    hasCurrentTelemetrySessionSample: (k) =>
      telemetryStore.hasCurrentSessionSample
        ? telemetryStore.hasCurrentSessionSample(k)
        : true,
    hasCurrentTelemetryKinematicsSample: (k) =>
      telemetryStore.hasCurrentSessionKinematics
        ? telemetryStore.hasCurrentSessionKinematics(k)
        : telemetryStore.hasCurrentSessionSample
          ? telemetryStore.hasCurrentSessionSample(k)
          : true,
    hasCurrentTelemetryLinkSample: (k) =>
      telemetryStore.hasCurrentSessionLinkReceipt
        ? telemetryStore.hasCurrentSessionLinkReceipt(k)
        : telemetryStore.hasCurrentSessionSample
          ? telemetryStore.hasCurrentSessionSample(k)
          : true,
    getTelemetryLink: (sysid) => telemetryStore.getLinkState(sysid),
    getTelemetryLinkByKey: (vkey, sysid) =>
      telemetryStore.getLinkState(telemetryLookupKeyFromParts(vkey, sysid)),
    getTelemetryKeysForSysId: (sysid) =>
      telemetryStore.getVehicleKeysForSysId?.(sysid),
    collisionIndex,
    skgStatus: skgStore.status,
    skgSynced: skgStore.synced,
    skgLastSyncedRevision: skgStore.lastSyncedRevision,
  });

  const fleetHealth = $derived(
    summarizeFleetHealth(
      skgStore.entities.values(),
      resolvedFreshnessContext ?? fallbackFreshnessContext,
    ),
  );
  const faultedOwnshipEntries = $derived(
    buildFaultedOwnshipEntries(
      skgStore.entities.values(),
      resolvedFreshnessContext ?? fallbackFreshnessContext,
    ),
  );

  function getPoisonedVehicleFreshness(
    entity: Pick<CopEntityState, "observedAt" | "poisonedAtMs">,
    sysid: number,
    vehicleKey: string,
  ): VehicleFreshnessView | null {
    const ctx = resolvedFreshnessContext ?? fallbackFreshnessContext;
    const telemetryLink =
      ctx.telemetryLink ??
      (ctx.getTelemetryLinkByKey
        ? ctx.getTelemetryLinkByKey(vehicleKey, sysid)
        : ctx.getTelemetryLink?.(sysid));
    return evaluatePoisonedVehicleFreshness(entity, {
      telemetryLink,
      telemetryStatus: ctx.telemetryStatus,
      skgStatus: ctx.skgStatus,
      skgSynced: ctx.skgSynced,
      nowMs: ctx.nowMs,
    });
  }

  type CanonicalOwnshipRosterEntry =
    | {
        readonly kind: "decoded";
        readonly sysid: number;
        readonly id: string;
        readonly rawVehicle: VehicleEntityState;
      }
    | {
        readonly kind: "poisoned";
        readonly sysid: number;
        readonly id: string;
        readonly vehicleKey: string;
        readonly endpoint: string | null;
        readonly poisonedEntity: CopEntityState;
      };

  const ownshipRosterEntries = $derived.by(
    (): readonly CanonicalOwnshipRosterEntry[] => {
      // eslint-disable-next-line svelte/prefer-svelte-reactivity
      const byId = new Map<string, CanonicalOwnshipRosterEntry>();
      for (const v of skgStore.vehicles) {
        byId.set(v.id, {
          kind: "decoded",
          sysid: v.sysid,
          id: v.id,
          rawVehicle: v,
        });
      }
      for (const entity of skgStore.entities.values()) {
        if (entity.poisoned && !byId.has(entity.id)) {
          const parsed = parseVehicleEntityId(entity.id);
          if (parsed !== null) {
            byId.set(entity.id, {
              kind: "poisoned",
              sysid: parsed.sysid,
              id: entity.id,
              vehicleKey: parsed.vehicleKey,
              endpoint: parsed.endpoint ?? null,
              poisonedEntity: entity,
            });
          }
        }
      }
      return Array.from(byId.values()).sort(
        (a, b) => a.sysid - b.sysid || a.id.localeCompare(b.id),
      );
    },
  );

  const orderedRosterContacts = $derived(
    [...skgStore.externalContacts].sort((a, b) => a.id.localeCompare(b.id)),
  );

  const rosterShortcutByEntityId = $derived.by(() => {
    // eslint-disable-next-line svelte/prefer-svelte-reactivity
    const map = new Map<string, string>();
    for (const item of selectFilmstripItems(
      skgStore,
      resolvedFreshnessContext ?? fallbackFreshnessContext,
    )) {
      if (item.shortcutKey !== null) {
        map.set(item.entityId, item.shortcutKey);
      }
    }
    return map;
  });

  const recentEvents = $derived(
    [...telemetryStore.events]
      .reverse()
      .slice(0, 12)
      .map(formatTransitionEvent),
  );
  const tripleRows = $derived(formatEntityTriples(selectedEntity).slice(0, 16));
  const totalRosterCount = $derived(
    ownshipRosterEntries.length + orderedRosterContacts.length,
  );

  const summaryHasFocusableContent = $derived(
    Boolean((vehicleSummary && selectedVehicle) || contactSummary),
  );
  const alertsHasFocusableContent = $derived(faultedOwnshipEntries.length > 0);
  const skgHasFocusableContent = $derived(Boolean(selectedEntity));

  const panelFocusDeps = $derived(
    `${activeSection}|${selectedEntity?.id ?? ""}|${selectedEntity?.poisoned ? "1" : "0"}|${faultedOwnshipEntries.map((entry) => entry.id).join(",")}|${tripleRows.length}|${summaryHasFocusableContent ? "1" : "0"}|${alertsHasFocusableContent ? "1" : "0"}|${skgHasFocusableContent ? "1" : "0"}`,
  );

  function getSoloTabElement(
    section: CopSoloSection,
  ): HTMLButtonElement | undefined {
    if (section === "summary") return summaryTabEl;
    if (section === "alerts") return alertsTabEl;
    return skgTabEl;
  }

  function handleSelectEntity(entityId: string): void {
    viewportStore.selectEntity(entityId);
    updatePanelOverrides(
      revealCopInspectorOnSelect(
        resolvedWidth,
        resolvedHeight,
        resolvedOverrides,
        entityId,
      ),
    );
    onSyncHash?.(viewportStore.toUrlHash());
  }

  function handleCanvasPickEntity(entityId: string | null): void {
    if (!entityId) {
      return;
    }
    updatePanelOverrides(
      revealCopInspectorOnSelect(
        resolvedWidth,
        resolvedHeight,
        resolvedOverrides,
        entityId,
      ),
    );
  }

  function handleTogglePanel(panel: CopPanelName): void {
    updatePanelOverrides(
      toggleCopPanel(resolvedWidth, resolvedHeight, resolvedOverrides, panel),
    );
  }

  async function focusTacticalCanvas(): Promise<void> {
    if (isNarrowMobile && narrowTask !== "map") {
      narrowTask = "map";
      await tick();
    }
    const canvasEl = stageEl?.querySelector<HTMLElement>(".safety-hud-canvas");
    if (!canvasEl) {
      return;
    }
    canvasEl.scrollIntoView?.({ block: "nearest", inline: "nearest" });
    if (typeof window !== "undefined" && typeof document !== "undefined") {
      const topbarEl = document.querySelector<HTMLElement>(
        '[data-testid="invariant-safety-topbar"]',
      );
      const topbarSticky =
        topbarEl !== null &&
        window.getComputedStyle(topbarEl).position === "sticky";
      const clearanceTop = topbarSticky
        ? Math.max(0, topbarEl.getBoundingClientRect().bottom + 4)
        : 0;
      const rect = canvasEl.getBoundingClientRect();
      if (rect.top < clearanceTop && window.scrollY > 0) {
        window.scrollBy(0, rect.top - clearanceTop);
      } else if (rect.top >= window.innerHeight) {
        window.scrollBy(0, rect.bottom - window.innerHeight + 8);
      }
    }
    canvasEl.focus({ preventScroll: true });
  }

  function handlePanelEscape(panel: CopPanelName, ev: KeyboardEvent): void {
    if (
      ev.key !== "Escape" ||
      ev.defaultPrevented ||
      ev.repeat ||
      ev.ctrlKey ||
      ev.metaKey ||
      ev.altKey ||
      ev.shiftKey
    ) {
      return;
    }
    const targetNode = ev.target instanceof Node ? ev.target : null;
    const inBody =
      panel === "roster"
        ? Boolean(targetNode && rosterBodyEl?.contains(targetNode))
        : Boolean(targetNode && inspectorBodyEl?.contains(targetNode));
    const result = closeCopPanelOnEscape(
      resolvedWidth,
      resolvedHeight,
      resolvedOverrides,
      inBody ? panel : null,
    );
    if (result.closedPanel !== null) {
      ev.preventDefault();
      updatePanelOverrides(result.overrides);
      const toggleEl =
        result.closedPanel === "roster" ? rosterToggleEl : inspectorToggleEl;
      toggleEl?.focus({ preventScroll: true });
    }
  }

  function switchWorkspace(mode: WorkspaceMode): void {
    viewportStore.setWorkspace(mode);
    onSyncHash?.(viewportStore.toUrlHash());
  }

  function setSoloSection(section: CopSoloSection): void {
    const next = selectCopSoloSection(activeSection, section);
    if (onSelectSoloSection) {
      onSelectSoloSection(next);
    } else {
      localSoloSection = next;
    }
  }

  function getNarrowTabElement(
    task: CopNarrowTask,
  ): HTMLButtonElement | undefined {
    if (task === "map") return narrowMapTabEl;
    if (task === "inspector") return narrowInspectorTabEl;
    return narrowRosterTabEl;
  }

  function handleNarrowTaskKeydown(
    task: CopNarrowTask,
    ev: KeyboardEvent,
  ): void {
    if (ev.altKey || ev.ctrlKey || ev.metaKey) {
      return;
    }
    const currentIdx = COP_NARROW_TASKS.indexOf(task);
    const nextIdx = stepTablistIndex(
      currentIdx,
      ev.key,
      COP_NARROW_TASKS.length,
    );
    if (nextIdx === null) {
      return;
    }
    ev.preventDefault();
    const nextTask = COP_NARROW_TASKS[nextIdx] ?? "map";
    narrowTask = nextTask;
    getNarrowTabElement(nextTask)?.focus({ preventScroll: true });
  }

  function handleSoloTabKeydown(
    section: CopSoloSection,
    ev: KeyboardEvent,
  ): void {
    if (ev.altKey || ev.ctrlKey || ev.metaKey) {
      return;
    }
    if (ev.key === "Enter" || ev.key === " ") {
      ev.preventDefault();
      setSoloSection(section);
      return;
    }
    const currentIdx = COP_SOLO_SECTIONS.indexOf(section);
    const nextIdx = stepTablistIndex(
      currentIdx,
      ev.key,
      COP_SOLO_SECTIONS.length,
    );
    if (nextIdx === null) {
      return;
    }
    ev.preventDefault();
    const nextSection = COP_SOLO_SECTIONS[nextIdx] ?? "summary";
    setSoloSection(nextSection);
    getSoloTabElement(nextSection)?.focus({ preventScroll: true });
  }

  $effect.pre(() => {
    void panelLayout.rosterOpen;
    void panelLayout.inspectorOpen;
    const activeEl =
      typeof document !== "undefined" ? document.activeElement : null;
    hadRosterBodyFocusBeforeUpdate = Boolean(
      activeEl &&
      activeEl !== document.body &&
      activeEl !== document.documentElement &&
      rosterBodyEl?.contains(activeEl),
    );
    hadInspectorBodyFocusBeforeUpdate = Boolean(
      activeEl &&
      activeEl !== document.body &&
      activeEl !== document.documentElement &&
      inspectorBodyEl?.contains(activeEl),
    );
  });

  $effect(() => {
    const rosterOpen = panelLayout.rosterOpen;
    const inspectorOpen = panelLayout.inspectorOpen;
    const checkRoster = hadRosterBodyFocusBeforeUpdate;
    const checkInspector = hadInspectorBodyFocusBeforeUpdate;
    hadRosterBodyFocusBeforeUpdate = false;
    hadInspectorBodyFocusBeforeUpdate = false;
    if (viewportStore.workspace !== "cop" || viewportStore.lightsOut) {
      return;
    }
    if (checkRoster && !rosterOpen) {
      rosterToggleEl?.focus({ preventScroll: true });
      return;
    }
    if (checkInspector && !inspectorOpen) {
      inspectorToggleEl?.focus({ preventScroll: true });
    }
  });

  $effect.pre(() => {
    void panelFocusDeps;
    const activeEl =
      typeof document !== "undefined" ? document.activeElement : null;
    hadPanelFocusBeforeUpdate = Boolean(
      activeEl &&
      activeEl !== document.body &&
      activeEl !== document.documentElement &&
      panelHostEl?.contains(activeEl),
    );
  });

  $effect(() => {
    void panelFocusDeps;
    const shouldCheck = hadPanelFocusBeforeUpdate;
    hadPanelFocusBeforeUpdate = false;
    if (
      !shouldCheck ||
      !panelLayout.inspectorOpen ||
      viewportStore.workspace !== "cop" ||
      viewportStore.lightsOut
    ) {
      return;
    }
    const activeEl =
      typeof document !== "undefined" ? document.activeElement : null;
    if (
      !activeEl ||
      activeEl === document.body ||
      activeEl === document.documentElement ||
      !activeEl.isConnected ||
      activeEl.closest("[hidden]") !== null ||
      (activeEl.getAttribute("role") === "tabpanel" &&
        !activeEl.hasAttribute("tabindex"))
    ) {
      getSoloTabElement(activeSection)?.focus({ preventScroll: true });
    }
  });
</script>

<div
  bind:this={stageEl}
  class="cop-stage"
  class:lights-out={viewportStore.lightsOut}
  class:narrow-single-task={isNarrowMobile}
  data-testid="cop-workspace"
  data-workspace-stage="cop"
  data-layout-tier={panelLayout.tier}
  data-narrow-task={isNarrowMobile ? narrowTask : undefined}
  data-roster-open={panelLayout.rosterOpen ? "true" : "false"}
  data-inspector-open={panelLayout.inspectorOpen ? "true" : "false"}
  role="region"
  aria-label="Fleet workspace"
  tabindex="-1"
>
  {#if isNarrowMobile}
    <div
      class="cop-narrow-tabs"
      data-testid="cop-narrow-task-tabs"
      role="tablist"
      aria-label="Fleet task pane"
    >
      <button
        bind:this={narrowMapTabEl}
        type="button"
        role="tab"
        class="solo-tab"
        class:active={narrowTask === "map"}
        aria-selected={narrowTask === "map"}
        tabindex={narrowTask === "map" ? 0 : -1}
        data-testid="cop-narrow-tab-map"
        onclick={() => {
          narrowTask = "map";
        }}
        onkeydown={(ev) => handleNarrowTaskKeydown("map", ev)}
      >
        Map
      </button>
      <button
        bind:this={narrowInspectorTabEl}
        type="button"
        role="tab"
        class="solo-tab"
        class:active={narrowTask === "inspector"}
        aria-selected={narrowTask === "inspector"}
        tabindex={narrowTask === "inspector" ? 0 : -1}
        data-testid="cop-narrow-tab-inspector"
        onclick={() => {
          narrowTask = "inspector";
        }}
        onkeydown={(ev) => handleNarrowTaskKeydown("inspector", ev)}
      >
        Inspector
      </button>
      <button
        bind:this={narrowRosterTabEl}
        type="button"
        role="tab"
        class="solo-tab"
        class:active={narrowTask === "roster"}
        aria-selected={narrowTask === "roster"}
        tabindex={narrowTask === "roster" ? 0 : -1}
        data-testid="cop-narrow-tab-roster"
        onclick={() => {
          narrowTask = "roster";
        }}
        onkeydown={(ev) => handleNarrowTaskKeydown("roster", ev)}
      >
        Fleet ({totalRosterCount})
      </button>
    </div>
  {/if}

  {#if !viewportStore.lightsOut}
    <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
    <aside
      class="cop-roster"
      class:collapsed={!isNarrowMobile && !panelLayout.rosterOpen}
      hidden={isNarrowMobile && narrowTask !== "roster"}
      data-testid="cop-roster"
      aria-label="Fleet and external contact roster"
      onkeydown={(ev) => handlePanelEscape("roster", ev)}
    >
      {#if !isNarrowMobile}
        <div class="rail-toolbar">
          <button
            bind:this={rosterToggleEl}
            type="button"
            class="panel-toggle-btn"
            data-testid="cop-roster-toggle"
            aria-expanded={panelLayout.rosterOpen}
            aria-controls="cop-roster-body"
            onclick={() => handleTogglePanel("roster")}
          >
            <span class="panel-toggle-label">Roster ({totalRosterCount})</span>
            <span class="panel-toggle-state">
              {panelLayout.rosterOpen ? "Hide" : "Show"}
            </span>
          </button>
        </div>
      {/if}

      <div
        id="cop-roster-body"
        bind:this={rosterBodyEl}
        class="roster-body"
        hidden={!isNarrowMobile && !panelLayout.rosterOpen}
      >
        <div class="roster-group">
          <h2 class="rail-heading">
            Fleet Vehicles ({ownshipRosterEntries.length})
          </h2>
          {#if ownshipRosterEntries.length === 0}
            <p class="rail-empty">
              {#if fleetHealth.state === "connecting"}
                Waiting for Fleet data sync…
              {:else if fleetHealth.state === "unavailable"}
                Fleet data stream offline.
              {:else}
                Connected · waiting for vehicles.
              {/if}
            </p>
          {:else}
            <ul class="roster-list">
              {#each ownshipRosterEntries as entry (entry.id)}
                {#if entry.kind === "decoded"}
                  {@const vehicle = overlayLatestTelemetryTransition(
                    entry.rawVehicle,
                    resolvedTelemetryEvents,
                    collisionIndex,
                  )}
                  {@const vFresh = getVehicleFreshness(vehicle)}
                  {@const isStale = Boolean(vFresh && !vFresh.fresh)}
                  {@const sev = evaluateVehicleSafetySeverity(vehicle, {
                    isStale,
                  })}
                  {@const rosterLabel = formatRosterVehicleLabel(
                    vehicle,
                    collisionIndex,
                  )}
                  {@const rosterBaseLabel =
                    formatRosterVehicleBaseLabel(vehicle)}
                  {@const rosterEndpoint = resolveVehicleEndpoint(vehicle)}
                  {@const showRosterEndpointLine = Boolean(
                    rosterEndpoint &&
                    doesVehicleCollide(vehicle, collisionIndex),
                  )}
                  {@const rosterShortcut = rosterShortcutByEntityId.get(
                    vehicle.id,
                  )}
                  {@const subtitleParts = formatRosterVehicleSubtitleParts(
                    vehicle,
                    vFresh,
                    isStale,
                  )}
                  <li>
                    <button
                      type="button"
                      class="roster-btn"
                      class:colliding={showRosterEndpointLine}
                      class:selected={viewportStore.selectedEntityId ===
                        vehicle.id}
                      data-testid="cop-roster-vehicle"
                      data-entity-id={vehicle.id}
                      data-stale={isStale ? "true" : "false"}
                      aria-keyshortcuts={viewportStore.characterShortcutsEnabled &&
                      rosterShortcut
                        ? rosterShortcut
                        : undefined}
                      title={rosterEndpoint &&
                      !rosterLabel.includes(rosterEndpoint)
                        ? `${rosterLabel} · ${rosterEndpoint}`
                        : rosterLabel}
                      onclick={() => handleSelectEntity(vehicle.id)}
                    >
                      <span class="roster-primary-row">
                        <span class="dot vehicle-dot severity-{sev}"></span>
                        {#if viewportStore.characterShortcutsEnabled && rosterShortcut}
                          <kbd class="roster-kbd">{rosterShortcut}</kbd>
                        {/if}
                        <span class="roster-title">
                          {showRosterEndpointLine
                            ? rosterBaseLabel
                            : rosterLabel}
                        </span>
                      </span>
                      {#if showRosterEndpointLine}
                        <span
                          class="roster-endpoint"
                          data-testid="cop-roster-endpoint"
                        >
                          {rosterEndpoint}
                        </span>
                      {/if}
                      <span class="roster-sub">
                        {#if subtitleParts.domainPrefix}{`${subtitleParts.domainPrefix} · `}{/if}<span
                          class="roster-arming">{subtitleParts.armLabel}</span
                        >{#if subtitleParts.staleSuffix}{` · ${subtitleParts.staleSuffix}`}{/if}
                      </span>
                    </button>
                  </li>
                {:else}
                  {@const pIdentity = {
                    id: entry.id,
                    sysid: entry.sysid,
                    vehicleKey: entry.vehicleKey,
                    endpoint: entry.endpoint ?? undefined,
                    title: entry.poisonedEntity.title,
                  }}
                  {@const pFresh = getPoisonedVehicleFreshness(
                    entry.poisonedEntity,
                    entry.sysid,
                    entry.vehicleKey,
                  )}
                  {@const pStale = Boolean(pFresh && !pFresh.fresh)}
                  {@const pStaleDetail =
                    pStale && pFresh
                      ? pFresh.decodeErrorAgeLabel
                        ? `${pFresh.ageLabel} · decode error ${pFresh.decodeErrorAgeLabel}`
                        : pFresh.ageLabel
                      : null}
                  {@const pBaseLabel = entry.poisonedEntity.title
                    ? `#${entry.sysid} ${entry.poisonedEntity.title}`
                    : `#${entry.sysid} UXS #${entry.sysid}`}
                  {@const showPoisonedEndpointLine = Boolean(
                    entry.endpoint &&
                    doesVehicleCollide(pIdentity, collisionIndex),
                  )}
                  {@const rosterShortcut = rosterShortcutByEntityId.get(
                    entry.id,
                  )}
                  <li>
                    <button
                      type="button"
                      class="roster-btn poisoned-row"
                      class:colliding={showPoisonedEndpointLine}
                      class:selected={viewportStore.selectedEntityId ===
                        entry.id}
                      data-testid="cop-roster-vehicle"
                      data-entity-id={entry.id}
                      data-poisoned="true"
                      data-stale={pStale ? "true" : "false"}
                      aria-keyshortcuts={viewportStore.characterShortcutsEnabled &&
                      rosterShortcut
                        ? rosterShortcut
                        : undefined}
                      title={entry.endpoint
                        ? `${pBaseLabel} · POISONED (${entry.endpoint})`
                        : `${pBaseLabel} · POISONED`}
                      onclick={() => handleSelectEntity(entry.id)}
                    >
                      <span class="roster-primary-row">
                        <span class="dot vehicle-dot severity-error"></span>
                        {#if viewportStore.characterShortcutsEnabled && rosterShortcut}
                          <kbd class="roster-kbd">{rosterShortcut}</kbd>
                        {/if}
                        <span class="roster-title">
                          {pBaseLabel}
                        </span>
                      </span>
                      {#if showPoisonedEndpointLine && entry.endpoint}
                        <span
                          class="roster-endpoint"
                          data-testid="cop-roster-endpoint"
                        >
                          {entry.endpoint}
                        </span>
                      {/if}
                      <span class="roster-sub">
                        <span class="roster-arming">POISONED</span
                        >{#if pStaleDetail}{` · LAST KNOWN (${pStaleDetail})`}{/if}
                      </span>
                    </button>
                  </li>
                {/if}
              {/each}
            </ul>
          {/if}
        </div>

        <div class="roster-group">
          <h2 class="rail-heading">
            External Contacts ({orderedRosterContacts.length})
          </h2>
          {#if orderedRosterContacts.length === 0}
            <p class="rail-empty">No external contacts reported.</p>
          {:else}
            <ul class="roster-list">
              {#each orderedRosterContacts as contact (contact.id)}
                {@const contactShortcut = rosterShortcutByEntityId.get(
                  contact.id,
                )}
                <li>
                  <button
                    type="button"
                    class="roster-btn"
                    class:selected={viewportStore.selectedEntityId ===
                      contact.id}
                    data-testid="cop-roster-contact"
                    data-entity-id={contact.id}
                    aria-keyshortcuts={viewportStore.characterShortcutsEnabled &&
                    contactShortcut
                      ? contactShortcut
                      : undefined}
                    title={contact.title ?? contact.id}
                    onclick={() => handleSelectEntity(contact.id)}
                  >
                    <span class="roster-primary-row">
                      <span class="dot contact-dot"></span>
                      {#if viewportStore.characterShortcutsEnabled && contactShortcut}
                        <kbd class="roster-kbd">{contactShortcut}</kbd>
                      {/if}
                      <span class="roster-title"
                        >{contact.title ?? contact.id}</span
                      >
                    </span>
                    <span class="roster-sub">{contact.feedStatus}</span>
                  </button>
                </li>
              {/each}
            </ul>
          {/if}
        </div>
      </div>
    </aside>
  {/if}

  <div class="cop-canvas-wrap" hidden={isNarrowMobile && narrowTask !== "map"}>
    <TacticalCanvas
      {telemetryStore}
      {skgStore}
      {viewportStore}
      freshLoadWidthDeltaPx={freshLoadCanvasFitDelta.widthDeltaPx}
      freshLoadHeightDeltaPx={freshLoadCanvasFitDelta.heightDeltaPx}
      {now}
      {onSyncHash}
      onPickEntity={handleCanvasPickEntity}
    >
      {#snippet surfaceSlot()}
        {#if selectedVehicle && !selectedVehicle.poisoned && videoStore?.status === "live" && videoStore.mediaStream}
          <div
            class="cop-video-pip"
            data-testid="cop-video-surface"
            aria-hidden="true"
          >
            <video
              class="cop-video-el"
              data-testid="cop-video-element"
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
    </TacticalCanvas>
  </div>

  {#if !viewportStore.lightsOut}
    <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
    <aside
      class="cop-solo-rail"
      class:collapsed={!isNarrowMobile && !panelLayout.inspectorOpen}
      hidden={isNarrowMobile && narrowTask !== "inspector"}
      data-testid="cop-solo-rail"
      aria-label="Fleet Solo-Mode inspector"
      onkeydown={(ev) => handlePanelEscape("inspector", ev)}
    >
      <div class="rail-toolbar">
        {#if !isNarrowMobile}
          <button
            bind:this={inspectorToggleEl}
            type="button"
            class="panel-toggle-btn"
            data-testid="cop-inspector-toggle"
            aria-expanded={panelLayout.inspectorOpen}
            aria-controls="cop-inspector-body"
            onclick={() => handleTogglePanel("inspector")}
          >
            <span class="panel-toggle-label">Inspector</span>
            <span class="panel-toggle-state">
              {panelLayout.inspectorOpen ? "Hide" : "Show"}
            </span>
          </button>
        {/if}
        <button
          type="button"
          class="focus-map-btn"
          data-testid="cop-focus-map-btn"
          onclick={() => void focusTacticalCanvas()}
        >
          Focus Map
        </button>
      </div>

      <div
        id="cop-inspector-body"
        bind:this={inspectorBodyEl}
        class="inspector-body"
        hidden={!isNarrowMobile && !panelLayout.inspectorOpen}
      >
        <div
          class="solo-tabs"
          role="tablist"
          aria-label="Fleet inspector sections"
        >
          <button
            bind:this={summaryTabEl}
            id="cop-solo-tab-summary"
            type="button"
            role="tab"
            class="solo-tab"
            class:active={activeSection === "summary"}
            aria-selected={activeSection === "summary"}
            aria-controls="cop-solo-panel-summary"
            tabindex={activeSection === "summary" ? 0 : -1}
            data-testid="cop-solo-tab-summary"
            onclick={() => setSoloSection("summary")}
            onkeydown={(ev) => handleSoloTabKeydown("summary", ev)}
          >
            Summary
          </button>
          <button
            bind:this={alertsTabEl}
            id="cop-solo-tab-alerts"
            type="button"
            role="tab"
            class="solo-tab"
            class:active={activeSection === "alerts"}
            aria-selected={activeSection === "alerts"}
            aria-controls="cop-solo-panel-alerts"
            tabindex={activeSection === "alerts" ? 0 : -1}
            data-testid="cop-solo-tab-alerts"
            onclick={() => setSoloSection("alerts")}
            onkeydown={(ev) => handleSoloTabKeydown("alerts", ev)}
          >
            Exceptions ({fleetHealth.faultedCount})
          </button>
          <button
            bind:this={skgTabEl}
            id="cop-solo-tab-skg"
            type="button"
            role="tab"
            class="solo-tab"
            class:active={activeSection === "skg"}
            aria-selected={activeSection === "skg"}
            aria-controls="cop-solo-panel-skg"
            tabindex={activeSection === "skg" ? 0 : -1}
            data-testid="cop-solo-tab-skg"
            onclick={() => setSoloSection("skg")}
            onkeydown={(ev) => handleSoloTabKeydown("skg", ev)}
          >
            Details ({tripleRows.length})
          </button>
        </div>

        <div class="solo-panel-host" bind:this={panelHostEl}>
          <div
            id="cop-solo-panel-summary"
            role="tabpanel"
            aria-labelledby="cop-solo-tab-summary"
            class="solo-panel"
            hidden={activeSection !== "summary"}
            tabindex={activeSection === "summary" && !summaryHasFocusableContent
              ? 0
              : undefined}
            data-testid="cop-solo-panel-summary"
          >
            {#if activeSection === "summary"}
              {#if vehicleSummary && selectedVehicle}
                <div class="summary-header" data-testid="cop-summary-identity">
                  <strong
                    title={vehicleSummary.endpoint &&
                    !vehicleSummary.targetTag.includes(vehicleSummary.endpoint)
                      ? `${vehicleSummary.targetTag} (${vehicleSummary.endpoint})`
                      : vehicleSummary.targetTag}
                  >
                    {vehicleSummary.targetTag}
                  </strong>
                  <span class="muted">{vehicleSummary.domain}</span>
                </div>
                {#if selectedVehicle.title}
                  <p
                    class="summary-entity-title"
                    data-testid="cop-summary-title"
                    title={selectedVehicle.title}
                  >
                    {selectedVehicle.title}
                  </p>
                {/if}

                <dl class="kv-grid">
                  <div>
                    <dt>Authority</dt>
                    <dd
                      data-testid="cop-summary-authority"
                      title={vehicleSummary.authorityBadge.protocolLabel}
                    >
                      {vehicleSummary.authorityBadge.label}
                    </dd>
                  </div>
                  <div>
                    <dt>Link Tier</dt>
                    <dd>{vehicleSummary.linkBadge.label}</dd>
                  </div>
                  <div>
                    <dt>Freshness</dt>
                    <dd
                      data-testid="cop-summary-freshness"
                      title={selectedFreshness && !selectedFreshness.fresh
                        ? selectedFreshness.statusLabel
                        : undefined}
                    >
                      {selectedFreshness && !selectedFreshness.fresh
                        ? (vehicleSummary.freshnessDisplayLabel ??
                          selectedFreshness.statusLabel)
                        : "LIVE"}
                    </dd>
                  </div>
                  <div>
                    <dt>Kinematics</dt>
                    <dd>
                      {#if liveMetrics}
                        GS {liveMetrics.groundspeedMps.toFixed(1)} m/s · ALT {liveMetrics.altitudeRelM.toFixed(
                          1,
                        )} m
                      {:else}
                        NO POS
                      {/if}
                    </dd>
                  </div>
                </dl>

                {#if videoStore && !selectedVehicle.poisoned}
                  <div
                    class="cop-video-controls"
                    data-testid="cop-video-controls"
                    role="group"
                    aria-label="Vehicle live video controls"
                  >
                    <span
                      class="cop-video-status"
                      data-testid="cop-video-status"
                      data-video-status={videoStore.status}
                    >
                      Video:
                      <strong>{VIDEO_STATUS_LABELS[videoStore.status]}</strong>
                    </span>
                    {#if videoStore.hasConfiguredStream}
                      {#if videoStore.status === "live" || videoStore.status === "connecting"}
                        <button
                          type="button"
                          class="video-action-btn"
                          data-testid="cop-video-pause-btn"
                          onclick={() => videoStore.pause()}
                        >
                          Pause Video
                        </button>
                      {:else}
                        <button
                          type="button"
                          class="video-action-btn"
                          data-testid="cop-video-pause-btn"
                          onclick={() => videoStore.resume()}
                        >
                          Resume Video
                        </button>
                      {/if}
                    {/if}
                  </div>
                {/if}

                <div class="jump-actions">
                  <button
                    type="button"
                    class="jump-btn"
                    aria-keyshortcuts={viewportStore.characterShortcutsEnabled
                      ? "D"
                      : undefined}
                    onclick={() => switchWorkspace("pilot")}
                  >
                    {viewportStore.characterShortcutsEnabled
                      ? "Vehicle [D]"
                      : "Vehicle"}
                  </button>
                  <button
                    type="button"
                    class="jump-btn"
                    aria-keyshortcuts={viewportStore.characterShortcutsEnabled
                      ? "B"
                      : undefined}
                    onclick={() => switchWorkspace("bench")}
                  >
                    {viewportStore.characterShortcutsEnabled
                      ? "Diagnostics [B]"
                      : "Diagnostics"}
                  </button>
                  <button
                    type="button"
                    class="jump-btn"
                    aria-keyshortcuts={viewportStore.characterShortcutsEnabled
                      ? "K"
                      : undefined}
                    onclick={() => switchWorkspace("cortex")}
                  >
                    {viewportStore.characterShortcutsEnabled
                      ? "Analysis [K]"
                      : "Analysis"}
                  </button>
                </div>
              {:else if poisonedSummary}
                <div class="summary-header" data-testid="cop-summary-identity">
                  <strong
                    title={poisonedSummary.endpoint &&
                    !poisonedSummary.targetTag.includes(
                      poisonedSummary.endpoint,
                    )
                      ? `${poisonedSummary.targetTag} (${poisonedSummary.endpoint})`
                      : poisonedSummary.targetTag}
                  >
                    {poisonedSummary.targetTag}
                  </strong>
                  <span class="chip-error">POISONED</span>
                </div>
                <dl class="kv-grid">
                  <div>
                    <dt>Status</dt>
                    <dd>{poisonedSummary.poisonError ?? "decode-error"}</dd>
                  </div>
                  <div>
                    <dt>Freshness</dt>
                    <dd data-testid="cop-summary-freshness">
                      {poisonedSummary.freshness?.statusLabel ??
                        "LAST KNOWN · age unknown"}
                    </dd>
                  </div>
                </dl>
              {:else if contactSummary}
                <div
                  class="contact-summary-card"
                  data-testid="cop-contact-summary"
                >
                  <div class="summary-header">
                    <span class="contact-badge">EXTERNAL CONTACT</span>
                    <strong
                      class="summary-contact-title"
                      title={contactSummary.title}
                    >
                      {contactSummary.title}
                    </strong>
                  </div>
                  <dl class="kv-grid">
                    <div>
                      <dt>Type</dt>
                      <dd>{contactSummary.contactType}</dd>
                    </div>
                    <div>
                      <dt>Source</dt>
                      <dd>{contactSummary.source}</dd>
                    </div>
                    <div>
                      <dt>Feed</dt>
                      <dd>{contactSummary.feedStatus}</dd>
                    </div>
                    <div>
                      <dt>Uncertainty</dt>
                      <dd>{contactSummary.uncertaintyLabel}</dd>
                    </div>
                    <div>
                      <dt>Observed</dt>
                      <dd>{contactSummary.observedAt}</dd>
                    </div>
                    <div>
                      <dt>Received</dt>
                      <dd>{contactSummary.receivedAt}</dd>
                    </div>
                    <div>
                      <dt>Expires</dt>
                      <dd>{contactSummary.expiresAt}</dd>
                    </div>
                  </dl>
                  <div class="jump-actions">
                    <button
                      type="button"
                      class="jump-btn"
                      aria-keyshortcuts={viewportStore.characterShortcutsEnabled
                        ? "K"
                        : undefined}
                      onclick={() => switchWorkspace("cortex")}
                    >
                      {viewportStore.characterShortcutsEnabled
                        ? "Inspect Provenance in Analysis [K]"
                        : "Inspect Provenance in Analysis"}
                    </button>
                  </div>
                </div>
              {:else}
                <p class="rail-empty">
                  Select a vehicle or external contact on the map, roster, or
                  filmstrip.
                </p>
              {/if}
            {/if}
          </div>

          <div
            id="cop-solo-panel-alerts"
            role="tabpanel"
            aria-labelledby="cop-solo-tab-alerts"
            class="solo-panel"
            hidden={activeSection !== "alerts"}
            tabindex={activeSection === "alerts" && !alertsHasFocusableContent
              ? 0
              : undefined}
            data-testid="cop-solo-panel-alerts"
          >
            {#if activeSection === "alerts"}
              {#if faultedOwnshipEntries.length === 0}
                <p class="rail-empty" data-testid="cop-exceptions-empty">
                  {fleetHealth.exceptionsEmptyCopy}
                </p>
              {:else}
                <ul class="exception-list">
                  {#each faultedOwnshipEntries as entry (entry.id)}
                    <li class="exception-card">
                      <button
                        type="button"
                        class="exception-select"
                        title={entry.endpoint &&
                        !entry.targetTag.includes(entry.endpoint)
                          ? entry.protocolLabel
                            ? `${entry.targetTag} (${entry.endpoint}) · ${entry.protocolLabel}`
                            : `${entry.targetTag} (${entry.endpoint})`
                          : entry.protocolLabel
                            ? `${entry.targetTag} · ${entry.protocolLabel}`
                            : entry.targetTag}
                        onclick={() => handleSelectEntity(entry.id)}
                      >
                        <strong>{entry.targetTag}</strong>
                        <span>{entry.statusLabel}</span>
                      </button>
                      {#if entry.staleLabel}
                        <span
                          class="chip-warning"
                          data-testid="cop-exception-stale"
                        >
                          {entry.staleLabel}
                        </span>
                      {/if}
                      {#if entry.poisoned}
                        <span class="chip-error">POISONED</span>
                      {/if}
                      <div class="chip-wrap">
                        {#each entry.chips as chip (chip.key)}
                          <span class="chip-{chip.severity}">
                            {chip.label}: {chip.value}
                          </span>
                        {/each}
                      </div>
                    </li>
                  {/each}
                </ul>
              {/if}

              <h3 class="sub-heading">Recent Vehicle Events</h3>
              {#if recentEvents.length === 0}
                <p class="rail-empty">No vehicle events recorded.</p>
              {:else}
                <ul class="event-list">
                  {#each recentEvents as row (row.key)}
                    <li class="event-item">
                      <span>{row.headline}</span>
                      <span class="muted">{row.detail}</span>
                    </li>
                  {/each}
                </ul>
              {/if}
            {/if}
          </div>

          <div
            id="cop-solo-panel-skg"
            role="tabpanel"
            aria-labelledby="cop-solo-tab-skg"
            class="solo-panel"
            hidden={activeSection !== "skg"}
            tabindex={activeSection === "skg" && !skgHasFocusableContent
              ? 0
              : undefined}
            data-testid="cop-solo-panel-skg"
          >
            {#if activeSection === "skg"}
              {#if !selectedEntity}
                <p class="rail-empty">
                  Select a vehicle or contact to inspect recorded state fields.
                </p>
              {:else}
                <div class="skg-meta">
                  <span class="mono-id">rev #{selectedEntity.kvRevision}</span>
                  <button
                    type="button"
                    class="jump-btn"
                    aria-keyshortcuts={viewportStore.characterShortcutsEnabled
                      ? "K"
                      : undefined}
                    onclick={() => switchWorkspace("cortex")}
                  >
                    {viewportStore.characterShortcutsEnabled
                      ? "Open Analysis [K]"
                      : "Open Analysis"}
                  </button>
                </div>
                <ul class="triple-list">
                  {#each tripleRows as row, idx (`${row.predicate}:${idx}`)}
                    <li class="triple-row">
                      <span class="triple-pred">{row.predicate}</span>
                      <strong class="triple-obj">{row.objectText}</strong>
                    </li>
                  {/each}
                </ul>
              {/if}
            {/if}
          </div>
        </div>
      </div>
    </aside>
  {/if}
</div>

<style>
  .cop-stage {
    flex: 1 0 auto;
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: 8px;
    min-height: 0;
    min-width: 0;
    max-width: 100%;
  }

  .cop-stage.lights-out {
    grid-template-columns: minmax(0, 1fr);
  }

  .cop-video-pip {
    position: absolute;
    right: 10px;
    bottom: 36px;
    width: min(240px, 36%);
    aspect-ratio: 16 / 9;
    z-index: 1;
    background: #05080f;
    border: 1px solid var(--ui-border-strong, #334155);
    border-radius: 4px;
    overflow: hidden;
    pointer-events: none;
  }

  .cop-video-el {
    width: 100%;
    height: 100%;
    display: block;
    object-fit: contain;
    pointer-events: none;
  }

  .cop-video-controls {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 6px;
    padding: 5px 7px;
    border-radius: 4px;
    background: var(--ui-surface-elevated, #172033);
    border: 1px solid var(--ui-border-subtle, #1e293b);
  }

  .cop-video-status {
    color: var(--ui-text-secondary, #94a3b8);
    font-size: var(--ui-type-meta, 12px);
  }

  .cop-video-status[data-video-status="live"] {
    color: var(--ui-text-primary, #e2e8f0);
  }

  .video-action-btn {
    padding: 3px 8px;
    border-radius: 4px;
    border: 1px solid var(--ui-border-strong, #334155);
    background: rgba(59, 130, 246, 0.14);
    color: var(--ui-text-primary, #e2e8f0);
    font: inherit;
    font-size: var(--ui-type-meta, 12px);
    font-weight: 600;
    cursor: pointer;
  }

  .cop-stage.narrow-single-task {
    display: flex;
    flex-direction: column;
    flex: 1 1 auto;
  }

  .cop-narrow-tabs {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 3px;
    padding: 3px;
    border-radius: 6px;
    background: var(--ui-surface-inset, #0b111e);
    border: 1px solid var(--ui-border-subtle, #243248);
  }

  .cop-roster[hidden],
  .cop-solo-rail[hidden],
  .cop-canvas-wrap[hidden] {
    display: none;
  }

  .cop-stage.narrow-single-task .cop-canvas-wrap:not([hidden]) {
    flex: 1 1 auto;
    min-height: 220px;
  }

  .cop-roster,
  .cop-solo-rail {
    display: flex;
    flex-direction: column;
    gap: 8px;
    padding: 8px;
    background: var(--ui-surface-secondary, #101726);
    border: 1px solid var(--ui-border-subtle, #243248);
    border-radius: 6px;
    font-family: var(--ui-font-sans);
    font-size: var(--ui-type-meta, 12px);
    min-width: 0;
    max-width: 100%;
  }

  .cop-roster.collapsed,
  .cop-solo-rail.collapsed {
    gap: 0;
    padding: 6px 8px;
  }

  .rail-toolbar {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 6px;
    flex-shrink: 0;
    min-width: 0;
  }

  .panel-toggle-btn {
    flex: 1 1 auto;
    display: inline-flex;
    align-items: center;
    justify-content: space-between;
    gap: 6px;
    padding: 4px 8px;
    border-radius: 5px;
    border: 1px solid var(--ui-border-strong, #475569);
    background: var(--ui-surface-elevated, #172033);
    color: var(--ui-text-primary, #f1f5f9);
    font: inherit;
    font-size: var(--ui-type-meta, 12px);
    font-weight: 700;
    cursor: pointer;
    min-width: 0;
    max-width: 100%;
  }

  .panel-toggle-label {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .panel-toggle-state {
    padding: 1px 6px;
    border-radius: 999px;
    background: var(--ui-interactive-bg, rgba(59, 130, 246, 0.22));
    color: var(--ui-text-secondary, #cbd5e1);
    font-size: var(--ui-type-meta, 12px);
    flex-shrink: 0;
  }

  .focus-map-btn {
    padding: 4px 8px;
    border-radius: 5px;
    border: 1px solid var(--ui-border-interactive, #3b82f6);
    background: var(--ui-interactive-bg, rgba(59, 130, 246, 0.22));
    color: var(--ui-text-primary, #f1f5f9);
    font: inherit;
    font-size: var(--ui-type-meta, 12px);
    font-weight: 700;
    white-space: nowrap;
    cursor: pointer;
    flex-shrink: 0;
  }

  .roster-body,
  .inspector-body {
    display: flex;
    flex-direction: column;
    gap: 8px;
    min-width: 0;
  }

  .roster-body[hidden],
  .inspector-body[hidden] {
    display: none;
  }

  .cop-canvas-wrap {
    display: flex;
    flex-direction: column;
    min-height: 220px;
    min-width: 0;
    max-width: 100%;
  }

  .rail-heading,
  .sub-heading {
    margin: 0 0 6px;
    font-size: var(--ui-type-body, 13px);
    font-weight: 700;
    color: var(--ui-text-primary, #f1f5f9);
  }

  .rail-empty,
  .muted {
    margin: 0;
    color: var(--ui-text-muted, #94a3b8);
    overflow-wrap: anywhere;
  }

  .roster-list,
  .exception-list,
  .event-list,
  .triple-list {
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-direction: column;
    gap: 4px;
    min-width: 0;
  }

  .roster-btn {
    width: 100%;
    max-width: 100%;
    min-width: 0;
    display: flex;
    flex-direction: column;
    align-items: stretch;
    gap: 2px;
    padding: 5px 7px;
    border-radius: 5px;
    border: 1px solid var(--ui-border-subtle, #243248);
    background: var(--ui-surface-elevated, #172033);
    color: var(--ui-text-primary, #f1f5f9);
    font: inherit;
    cursor: pointer;
    text-align: left;
  }

  .roster-btn.selected {
    border-color: var(--ui-border-interactive, #3b82f6);
  }

  .roster-btn.poisoned-row {
    border-color: var(--status-error, #ef4444);
  }

  .roster-primary-row {
    display: flex;
    align-items: center;
    gap: 6px;
    min-width: 0;
    width: 100%;
  }

  .roster-endpoint {
    display: block;
    padding-left: 13px;
    font-family: var(--ui-font-mono);
    font-size: var(--ui-type-meta, 12px);
    line-height: 1.25;
    font-weight: 600;
    color: var(--skg-node-contact, #22d3ee);
    white-space: normal;
    overflow-wrap: anywhere;
    word-break: break-all;
    overflow: visible;
  }

  .roster-title {
    flex: 1 1 0;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    font-weight: 600;
  }

  .roster-kbd {
    padding: 0 4px;
    border-radius: 3px;
    border: 1px solid var(--ui-border-subtle, #243248);
    background: var(--ui-surface-inset, #0b111e);
    color: var(--ui-text-secondary, #cbd5e1);
    font-size: var(--ui-type-meta, 12px);
    font-family: var(--ui-font-mono);
    line-height: 1.4;
    flex-shrink: 0;
  }

  .roster-sub {
    display: block;
    padding-left: 13px;
    font-size: var(--ui-type-meta, 12px);
    line-height: 1.25;
    color: var(--ui-text-muted, #94a3b8);
    max-width: 100%;
    white-space: normal;
    overflow-wrap: break-word;
    overflow: visible;
  }

  .roster-arming {
    white-space: nowrap;
    font-weight: 600;
  }

  .dot {
    width: 7px;
    height: 7px;
    border-radius: 999px;
    flex-shrink: 0;
  }

  .vehicle-dot.severity-error {
    background: var(--status-error, #ef4444);
  }

  .vehicle-dot.severity-warning {
    background: var(--status-warning, #f59e0b);
  }

  .vehicle-dot.severity-success {
    background: var(--status-success, #22c55e);
  }

  .vehicle-dot.severity-nominal {
    background: var(--ui-text-muted, #94a3b8);
  }

  .contact-dot {
    background: var(--skg-node-contact, #22d3ee);
  }

  .solo-tabs {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 3px;
    padding: 3px;
    border-radius: 6px;
    background: var(--ui-surface-inset, #0b111e);
    border: 1px solid var(--ui-border-subtle, #243248);
    flex-shrink: 0;
    min-width: 0;
  }

  .solo-tab {
    padding: 4px 6px;
    border-radius: 4px;
    border: 1px solid transparent;
    background: transparent;
    color: var(--ui-text-secondary, #cbd5e1);
    font: inherit;
    font-size: var(--ui-type-meta, 12px);
    font-weight: 700;
    cursor: pointer;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .solo-tab.active {
    background: var(--ui-surface-elevated, #172033);
    color: var(--ui-text-primary, #f1f5f9);
    box-shadow: inset 0 -2px 0 var(--ui-interactive-primary, #3b82f6);
  }

  .solo-panel-host {
    display: flex;
    flex-direction: column;
    min-width: 0;
  }

  .solo-panel {
    display: flex;
    flex-direction: column;
    gap: 8px;
    min-width: 0;
  }

  .solo-panel[hidden] {
    display: none;
  }

  .solo-panel:focus-visible {
    border-radius: 4px;
  }

  .summary-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 6px;
    min-width: 0;
  }

  .summary-entity-title {
    margin: 0;
    font-size: var(--ui-type-meta, 12px);
    font-weight: 600;
    color: var(--ui-text-secondary, #94a3b8);
    max-width: 100%;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .summary-contact-title {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .contact-badge {
    padding: 2px 6px;
    border-radius: 4px;
    background: rgba(34, 211, 238, 0.14);
    color: var(--skg-node-contact, #22d3ee);
    border: 1px solid rgba(34, 211, 238, 0.4);
    font-size: var(--ui-type-meta, 12px);
    font-weight: 700;
    flex-shrink: 0;
    white-space: nowrap;
  }

  .contact-summary-card {
    display: flex;
    flex-direction: column;
    gap: 8px;
    min-width: 0;
  }

  .kv-grid {
    margin: 0;
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: 4px;
    min-width: 0;
  }

  .kv-grid div {
    display: flex;
    justify-content: space-between;
    gap: 8px;
    padding: 4px 6px;
    border-radius: 4px;
    background: var(--ui-surface-elevated, #172033);
    min-width: 0;
  }

  .kv-grid dt {
    color: var(--ui-text-muted, #64748b);
    flex-shrink: 0;
  }

  .kv-grid dd {
    margin: 0;
    font-family: var(--ui-font-mono);
    font-variant-numeric: tabular-nums;
    font-weight: 600;
    text-align: right;
    min-width: 0;
    overflow-wrap: anywhere;
  }

  .jump-actions {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
    min-width: 0;
  }

  .jump-btn {
    padding: 4px 8px;
    border-radius: 5px;
    border: 1px solid var(--ui-border-interactive, #3b82f6);
    background: var(--ui-interactive-bg, rgba(59, 130, 246, 0.22));
    color: var(--ui-text-primary, #f1f5f9);
    font: inherit;
    font-size: var(--ui-type-meta, 12px);
    font-weight: 600;
    cursor: pointer;
    max-width: 100%;
    white-space: nowrap;
  }

  .exception-card,
  .event-item,
  .triple-row {
    display: flex;
    flex-direction: column;
    gap: 4px;
    padding: 6px;
    border-radius: 4px;
    background: var(--ui-surface-elevated, #172033);
    min-width: 0;
  }

  .exception-select {
    display: flex;
    justify-content: space-between;
    gap: 6px;
    border: none;
    padding: 2px 0;
    background: transparent;
    color: var(--ui-text-primary, #f1f5f9);
    font: inherit;
    cursor: pointer;
    min-width: 0;
    text-align: left;
  }

  .exception-select span {
    min-width: 0;
    overflow-wrap: anywhere;
    text-align: right;
  }

  .chip-wrap {
    display: flex;
    flex-wrap: wrap;
    gap: 4px;
    min-width: 0;
  }

  .chip-error {
    padding: 1px 6px;
    border-radius: 999px;
    font-size: var(--ui-type-meta, 12px);
    color: var(--status-error-text, #fca5a5);
    background: var(--status-error-bg, rgba(239, 68, 68, 0.16));
    border: 1px solid var(--status-error, #ef4444);
    max-width: 100%;
    overflow-wrap: anywhere;
  }

  .chip-warning {
    padding: 1px 6px;
    border-radius: 999px;
    font-size: var(--ui-type-meta, 12px);
    color: var(--status-warning-text, #fbbf24);
    background: var(--status-warning-bg, rgba(245, 158, 11, 0.16));
    border: 1px solid var(--status-warning, #f59e0b);
    max-width: 100%;
    overflow-wrap: anywhere;
  }

  .event-item span {
    min-width: 0;
    overflow-wrap: anywhere;
  }

  .skg-meta {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 6px;
    min-width: 0;
  }

  .mono-id {
    font-family: var(--ui-font-mono);
    font-variant-numeric: tabular-nums;
  }

  .triple-pred {
    font-family: var(--ui-font-mono);
    color: var(--ui-text-muted, #94a3b8);
    font-size: var(--ui-type-meta, 12px);
    overflow-wrap: anywhere;
  }

  .triple-obj {
    font-family: var(--ui-font-mono);
    word-break: break-all;
  }

  @media (min-width: 900px) and (min-height: 700px) {
    .cop-stage {
      flex: 1 1 0;
      height: 100%;
      max-height: 100%;
      overflow: hidden;
    }

    .cop-stage.lights-out {
      grid-template-columns: minmax(0, 1fr);
      grid-template-rows: minmax(0, 1fr);
    }

    .cop-stage:not(
        .lights-out
      )[data-roster-open="true"][data-inspector-open="true"] {
      grid-template-columns: 196px minmax(0, 1fr) 288px;
      grid-template-rows: minmax(0, 1fr);
    }

    .cop-stage:not(
        .lights-out
      )[data-roster-open="true"][data-inspector-open="true"]
      .cop-roster {
      grid-column: 1;
      grid-row: 1;
      min-height: 0;
      overflow: hidden;
    }

    .cop-stage:not(
        .lights-out
      )[data-roster-open="true"][data-inspector-open="true"]
      .cop-canvas-wrap {
      grid-column: 2;
      grid-row: 1;
      min-height: 0;
    }

    .cop-stage:not(
        .lights-out
      )[data-roster-open="true"][data-inspector-open="true"]
      .cop-solo-rail {
      grid-column: 3;
      grid-row: 1;
      min-height: 0;
      overflow: hidden;
    }

    .cop-stage:not(
        .lights-out
      )[data-roster-open="false"][data-inspector-open="true"] {
      grid-template-columns: minmax(0, 1fr) 296px;
      grid-template-rows: auto minmax(0, 1fr);
    }

    .cop-stage:not(
        .lights-out
      )[data-roster-open="false"][data-inspector-open="true"]
      .cop-roster {
      grid-column: 1;
      grid-row: 1;
    }

    .cop-stage:not(
        .lights-out
      )[data-roster-open="false"][data-inspector-open="true"]
      .cop-canvas-wrap {
      grid-column: 1;
      grid-row: 2;
      min-height: 0;
    }

    .cop-stage:not(
        .lights-out
      )[data-roster-open="false"][data-inspector-open="true"]
      .cop-solo-rail {
      grid-column: 2;
      grid-row: 1 / 3;
      min-height: 0;
      overflow: hidden;
    }

    .cop-stage:not(
        .lights-out
      )[data-roster-open="true"][data-inspector-open="false"] {
      grid-template-columns: 196px minmax(0, 1fr);
      grid-template-rows: minmax(0, 1fr) auto;
    }

    .cop-stage:not(
        .lights-out
      )[data-roster-open="true"][data-inspector-open="false"]
      .cop-roster {
      grid-column: 1;
      grid-row: 1 / 3;
      min-height: 0;
      overflow: hidden;
    }

    .cop-stage:not(
        .lights-out
      )[data-roster-open="true"][data-inspector-open="false"]
      .cop-canvas-wrap {
      grid-column: 2;
      grid-row: 1;
      min-height: 0;
    }

    .cop-stage:not(
        .lights-out
      )[data-roster-open="true"][data-inspector-open="false"]
      .cop-solo-rail {
      grid-column: 2;
      grid-row: 2;
    }

    .cop-stage:not(
        .lights-out
      )[data-roster-open="false"][data-inspector-open="false"] {
      grid-template-columns: minmax(0, 1fr);
      grid-template-rows: auto minmax(0, 1fr) auto;
    }

    .cop-stage:not(
        .lights-out
      )[data-roster-open="false"][data-inspector-open="false"]
      .cop-roster {
      grid-column: 1;
      grid-row: 1;
    }

    .cop-stage:not(
        .lights-out
      )[data-roster-open="false"][data-inspector-open="false"]
      .cop-canvas-wrap {
      grid-column: 1;
      grid-row: 2;
      min-height: 0;
    }

    .cop-stage:not(
        .lights-out
      )[data-roster-open="false"][data-inspector-open="false"]
      .cop-solo-rail {
      grid-column: 1;
      grid-row: 3;
    }

    .roster-body:not([hidden]) {
      flex: 1 1 0;
      min-height: 0;
      overflow-y: auto;
      overflow-x: hidden;
      padding-right: 2px;
    }

    .inspector-body:not([hidden]) {
      flex: 1 1 0;
      min-height: 0;
      overflow: hidden;
    }

    .solo-panel-host {
      flex: 1 1 0;
      min-height: 0;
      overflow-y: auto;
      overflow-x: hidden;
      padding-right: 2px;
    }
  }

  @media (min-width: 1200px) and (min-height: 700px) {
    .cop-stage:not(
        .lights-out
      )[data-roster-open="true"][data-inspector-open="true"] {
      grid-template-columns: 220px minmax(0, 1fr) 310px;
    }

    .cop-stage:not(
        .lights-out
      )[data-roster-open="false"][data-inspector-open="true"] {
      grid-template-columns: minmax(0, 1fr) 310px;
    }

    .cop-stage:not(
        .lights-out
      )[data-roster-open="true"][data-inspector-open="false"] {
      grid-template-columns: 220px minmax(0, 1fr);
    }
  }
</style>
