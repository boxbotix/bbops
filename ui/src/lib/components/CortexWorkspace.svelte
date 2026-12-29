<!--
  SPDX-License-Identifier: MIT
  Copyright (c) 2026 Complete 360 Studio
  Copyright (c) 2026 boxbotix

  Provenance: Sigma.js v3 WebGL mount and non-WebGL fallback lifecycle adapted from
  C360Studio/semstreams-ui src/lib/components/runtime/SigmaCanvas.svelte
  @ 3814b3d59dab7136011429cad99a8148aeceb0cc (MIT), using bbops non-safety SKG tokens.
-->
<script lang="ts">
  import { MultiDirectedGraph } from "graphology";
  import { onMount } from "svelte";
  import {
    type GraphSearchClient,
    createGraphSearchClient,
  } from "$lib/cortex/search-client";
  import {
    type AnalysisSessionStore,
    createAnalysisSessionStore,
  } from "$lib/cortex/session.svelte";
  import {
    CORTEX_QUERY_TIERS,
    buildCausalSubgraphModel,
    buildGroundedTripleCitations,
    buildRankedCortexHits,
    formatAnalysisEntityRef,
    formatAnalysisEntityTooltip,
    resolveAnalysisEntityEndpoint,
    summarizeAnalysisProvenance,
  } from "$lib/cortex/view-model";
  import type { GraphQLClient } from "$lib/graphql";
  import { buildStoreVehicleCollisionIndex } from "$lib/hud/store-bindings";
  import {
    type VehicleCollisionIndex,
    stepTablistIndex,
  } from "$lib/hud/view-model";
  import {
    SKG_EDGE_PALETTE,
    type SigmaLabelSettingsLike,
    type SigmaNodeRenderDataLike,
    drawSkgNodeHover,
    drawSkgNodeLabel,
    syncTopologyToGraph,
  } from "$lib/skg/graphology-adapter";
  import {
    DEFAULT_FA2_AUTO_STOP_MS,
    LayoutController,
    type SigmaCameraLike,
    type SigmaCameraMotionController,
    installSigmaCameraMotionPolicy,
    isSigmaContainerMeasurable,
  } from "$lib/skg/sigma-layout";
  import type { SkgStore } from "$lib/stores/skg.svelte";
  import type { TelemetryStore } from "$lib/stores/telemetry.svelte";
  import type { ViewportStore } from "$lib/stores/viewport.svelte";
  import { resolveCanvasThemePalette } from "$lib/viewport/theme-palette";

  export interface CortexSigmaRenderer {
    refresh(): void;
    kill(): void;
    getCamera?(): SigmaCameraLike;
    setSetting?(key: string, value: unknown): void;
    on(
      event: "clickNode" | "enterNode" | "leaveNode",
      handler: (payload: { node: string }) => void,
    ): void;
  }

  export type CortexSigmaConstructor = new (
    graph: MultiDirectedGraph,
    container: HTMLElement,
    settings: Record<string, unknown>,
  ) => CortexSigmaRenderer;

  interface Props {
    skgStore: SkgStore;
    telemetryStore?: TelemetryStore;
    viewportStore: ViewportStore;
    collisionIndex?: VehicleCollisionIndex | null;
    graphqlClient: GraphQLClient;
    searchClient?: GraphSearchClient;
    analysisSession?: AnalysisSessionStore;
    viewportWidth?: number;
    probeWebGL?: () => boolean;
    loadSigma?: () => Promise<CortexSigmaConstructor>;
    onSyncHash?: (hash: string) => void;
  }

  function probeWebGLSupport(): boolean {
    if (
      typeof document === "undefined" ||
      typeof WebGLRenderingContext === "undefined" ||
      (typeof navigator !== "undefined" && /jsdom/i.test(navigator.userAgent))
    ) {
      return false;
    }
    try {
      const probe = document.createElement("canvas");
      const gl = probe.getContext("webgl2") ?? probe.getContext("webgl");
      return gl !== null;
    } catch {
      return false;
    }
  }

  const defaultLoadSigma = (): Promise<CortexSigmaConstructor> =>
    import("sigma").then(
      (mod) => mod.default as unknown as CortexSigmaConstructor,
    );

  let {
    skgStore,
    telemetryStore,
    viewportStore,
    collisionIndex: externalCollisionIndex = null,
    graphqlClient,
    searchClient = createGraphSearchClient(),
    analysisSession,
    viewportWidth,
    probeWebGL = probeWebGLSupport,
    loadSigma = defaultLoadSigma,
    onSyncHash,
  }: Props = $props();

  let localViewportWidth = $state(
    typeof window !== "undefined" ? window.innerWidth : 1440,
  );
  const resolvedWidth = $derived(viewportWidth ?? localViewportWidth);
  const isNarrowMobile = $derived(resolvedWidth <= 480);

  type CortexNarrowTask = "matches" | "graph" | "fields";
  const CORTEX_NARROW_TASKS: readonly CortexNarrowTask[] = [
    "matches",
    "graph",
    "fields",
  ];
  let narrowTask = $state<CortexNarrowTask>("matches");
  let narrowMatchesTabEl: HTMLButtonElement | undefined = $state();
  let narrowGraphTabEl: HTMLButtonElement | undefined = $state();
  let narrowFieldsTabEl: HTMLButtonElement | undefined = $state();

  function handleNarrowTaskKeydown(
    task: CortexNarrowTask,
    ev: KeyboardEvent,
  ): void {
    if (ev.altKey || ev.ctrlKey || ev.metaKey) {
      return;
    }
    const currentIdx = CORTEX_NARROW_TASKS.indexOf(task);
    const nextIdx = stepTablistIndex(
      currentIdx,
      ev.key,
      CORTEX_NARROW_TASKS.length,
    );
    if (nextIdx === null) {
      return;
    }
    ev.preventDefault();
    const nextTask = CORTEX_NARROW_TASKS[nextIdx] ?? "matches";
    narrowTask = nextTask;
    const el =
      nextTask === "matches"
        ? narrowMatchesTabEl
        : nextTask === "graph"
          ? narrowGraphTabEl
          : narrowFieldsTabEl;
    el?.focus({ preventScroll: true });
  }

  let ownedFallbackSession: AnalysisSessionStore | null = null;
  function getFallbackSession(): AnalysisSessionStore {
    if (!ownedFallbackSession) {
      ownedFallbackSession = createAnalysisSessionStore({
        skgStore,
        viewportStore,
        graphqlClient,
        searchClient,
      });
    }
    return ownedFallbackSession;
  }

  const session = $derived.by(() => analysisSession ?? getFallbackSession());

  let sigmaContainerEl: HTMLDivElement | undefined = $state();
  let mounted = $state(false);
  let webglAvailable = $state(false);
  let sigmaReady = $state(false);
  let hoveredNodeId = $state<string | null>(null);
  let layoutRunning = $state(false);

  const graph = new MultiDirectedGraph();
  const layoutController = new LayoutController((active) => {
    layoutRunning = active;
  });

  let sigmaInstance: CortexSigmaRenderer | null = null;
  let isUnmounted = false;

  const lookupEntity = (id: string) => skgStore.getEntity(id);
  const collisionIndex = $derived(
    externalCollisionIndex ??
      buildStoreVehicleCollisionIndex(skgStore, telemetryStore),
  );

  const rankedHits = $derived(
    buildRankedCortexHits(session.rawHits, lookupEntity, collisionIndex),
  );

  const causalSubgraph = $derived(
    buildCausalSubgraphModel(
      skgStore.entities.values(),
      rankedHits.map((h) => h.entityId),
      session.pathResults,
      session.inspectedEntityId,
      collisionIndex,
    ),
  );

  const inspectedEntity = $derived(
    session.inspectedEntityId
      ? skgStore.getEntity(session.inspectedEntityId)
      : null,
  );

  const selectedHitRevision = $derived.by(() => {
    const selId = session.inspectedEntityId;
    if (!selId) {
      return null;
    }
    const matchedHit = rankedHits.find((h) => h.entityId === selId);
    return matchedHit?.indexedRevision ?? null;
  });

  const citations = $derived(
    buildGroundedTripleCitations(inspectedEntity, selectedHitRevision),
  );

  const provenanceSummary = $derived(
    summarizeAnalysisProvenance(
      session.provenance,
      session.queryText,
      session.activeTier,
      viewportStore.selectedEntityId,
      lookupEntity,
      collisionIndex,
    ),
  );

  const inspectedEntityLabel = $derived(
    session.inspectedEntityId
      ? formatAnalysisEntityRef(
          session.inspectedEntityId,
          lookupEntity,
          collisionIndex,
        )
      : "none",
  );
  const inspectedEntityTooltip = $derived(
    session.inspectedEntityId
      ? formatAnalysisEntityTooltip(
          session.inspectedEntityId,
          lookupEntity,
          collisionIndex,
        )
      : undefined,
  );

  const currentSelectionLabel = $derived(
    viewportStore.selectedEntityId
      ? formatAnalysisEntityRef(
          viewportStore.selectedEntityId,
          lookupEntity,
          collisionIndex,
        )
      : "none",
  );
  const currentSelectionTooltip = $derived(
    viewportStore.selectedEntityId
      ? formatAnalysisEntityTooltip(
          viewportStore.selectedEntityId,
          lookupEntity,
          collisionIndex,
        )
      : undefined,
  );
  const activeContextEntityId = $derived(
    session.inspectedEntityId ?? viewportStore.selectedEntityId,
  );
  const activeContextEntityLabel = $derived(
    activeContextEntityId
      ? formatAnalysisEntityRef(
          activeContextEntityId,
          lookupEntity,
          collisionIndex,
        )
      : null,
  );
  const activeContextEntityTooltip = $derived(
    activeContextEntityId
      ? formatAnalysisEntityTooltip(
          activeContextEntityId,
          lookupEntity,
          collisionIndex,
        )
      : undefined,
  );

  function formatSubgraphNodeTooltip(
    nodeId: string,
    nodeLabel: string,
  ): string {
    const endpoint = resolveAnalysisEntityEndpoint(nodeId, lookupEntity);
    if (endpoint && !nodeLabel.includes(endpoint)) {
      return `${nodeLabel} (${endpoint})`;
    }
    return nodeLabel;
  }

  const inspectionDiverged = $derived(
    session.inspectedEntityId !== viewportStore.selectedEntityId &&
      (session.inspectedEntityId !== null ||
        viewportStore.selectedEntityId !== null),
  );

  $effect(() => {
    const activeSession = session;
    return activeSession.attachView((hash) => onSyncHash?.(hash));
  });

  $effect(() => {
    session.observeMountedSelection(viewportStore.selectedEntityId);
  });

  $effect(() => {
    const model = causalSubgraph;
    const { structureChanged } = syncTopologyToGraph(graph, model);
    if (sigmaInstance) {
      sigmaInstance.refresh();
      if (structureChanged && graph.order > 1 && graph.size > 0) {
        layoutController.start(graph, DEFAULT_FA2_AUTO_STOP_MS, {
          reducedMotion: viewportStore.prefersReducedMotion,
        });
      }
    }
  });

  $effect(() => {
    if (viewportStore.prefersReducedMotion && layoutRunning) {
      layoutController.stop();
    }
  });

  let containerSizeTick = $state(0);
  let cameraMotionPolicy: SigmaCameraMotionController | null = $state.raw(null);
  const isGraphPaneVisible = $derived(
    !isNarrowMobile || narrowTask === "graph",
  );
  const canRenderSigmaInContainer = $derived.by(() => {
    void containerSizeTick;
    return isGraphPaneVisible && isSigmaContainerMeasurable(sigmaContainerEl);
  });

  $effect(() => {
    const el = sigmaContainerEl;
    if (!el || typeof ResizeObserver === "undefined") {
      return;
    }
    const observer = new ResizeObserver(() => {
      containerSizeTick += 1;
    });
    observer.observe(el);
    return () => {
      observer.disconnect();
    };
  });

  $effect(() => {
    const reducedMotion = viewportStore.prefersReducedMotion;
    cameraMotionPolicy?.syncReducedMotion(reducedMotion);
  });

  $effect(() => {
    const palette = resolveCanvasThemePalette(viewportStore.uiTheme);
    if (!sigmaInstance || !canRenderSigmaInContainer) {
      return;
    }
    sigmaInstance.setSetting?.("labelColor", {
      color: palette.sigmaLabelText,
    });
    sigmaInstance.refresh();
  });

  $effect(() => {
    void session.inspectedEntityId;
    void hoveredNodeId;
    if (!sigmaInstance || !canRenderSigmaInContainer) {
      return;
    }
    sigmaInstance.refresh();
  });

  $effect(() => {
    if (
      !mounted ||
      !webglAvailable ||
      !sigmaContainerEl ||
      !canRenderSigmaInContainer
    ) {
      return;
    }
    const container = sigmaContainerEl;
    let cancelled = false;
    let createdRenderer: CortexSigmaRenderer | null = null;
    let createdCameraPolicy: SigmaCameraMotionController | null = null;

    void loadSigma()
      .then((Sigma) => {
        if (
          cancelled ||
          isUnmounted ||
          !webglAvailable ||
          !isSigmaContainerMeasurable(container)
        ) {
          return;
        }
        syncTopologyToGraph(graph, causalSubgraph);
        const initialPalette = resolveCanvasThemePalette(viewportStore.uiTheme);
        const renderer = new Sigma(graph, container, {
          renderEdgeLabels: false,
          stagePadding: 32,
          defaultNodeColor: "#60a5fa",
          defaultEdgeColor: SKG_EDGE_PALETTE.default,
          labelColor: { color: initialPalette.sigmaLabelText },
          labelSize: 12,
          defaultDrawNodeLabel: (
            context: CanvasRenderingContext2D,
            data: SigmaNodeRenderDataLike,
            settings: SigmaLabelSettingsLike,
          ) => drawSkgNodeLabel(context, data, settings, viewportStore.uiTheme),
          defaultDrawNodeHover: (
            context: CanvasRenderingContext2D,
            data: SigmaNodeRenderDataLike,
            settings: SigmaLabelSettingsLike,
          ) => drawSkgNodeHover(context, data, settings, viewportStore.uiTheme),
          nodeReducer: (node: string, data: Record<string, unknown>) => {
            const res = { ...data };
            const focusId = hoveredNodeId ?? session.inspectedEntityId;
            if (focusId) {
              if (node === focusId) {
                res.highlighted = true;
              } else if (
                graph.hasNode(focusId) &&
                graph.hasNode(node) &&
                !graph.areNeighbors(focusId, node) &&
                graph.size > 0
              ) {
                res.color = resolveCanvasThemePalette(
                  viewportStore.uiTheme,
                ).sigmaDimmedNode;
                res.label = "";
              }
            }
            return res;
          },
        });
        createdCameraPolicy = installSigmaCameraMotionPolicy(
          renderer.getCamera?.(),
          () => viewportStore.prefersReducedMotion,
        );
        createdCameraPolicy?.syncReducedMotion(
          viewportStore.prefersReducedMotion,
        );
        cameraMotionPolicy = createdCameraPolicy;
        renderer.on("clickNode", ({ node }) => {
          session.selectHit(node);
        });
        renderer.on("enterNode", ({ node }) => {
          hoveredNodeId = node;
          container.setAttribute("data-hovered-node", node);
        });
        renderer.on("leaveNode", () => {
          hoveredNodeId = null;
          container.setAttribute("data-hovered-node", "");
        });
        createdRenderer = renderer;
        sigmaInstance = renderer;
        sigmaReady = true;
        renderer.refresh();
        if (graph.order > 1 && graph.size > 0) {
          layoutController.start(graph, DEFAULT_FA2_AUTO_STOP_MS, {
            reducedMotion: viewportStore.prefersReducedMotion,
          });
        }
      })
      .catch(() => {
        if (
          !cancelled &&
          !isUnmounted &&
          isSigmaContainerMeasurable(container)
        ) {
          sigmaReady = false;
          webglAvailable = false;
        }
      });

    return () => {
      cancelled = true;
      sigmaReady = false;
      layoutController.stop();
      if (createdCameraPolicy) {
        createdCameraPolicy.dispose();
        if (cameraMotionPolicy === createdCameraPolicy) {
          cameraMotionPolicy = null;
        }
      }
      if (createdRenderer) {
        createdRenderer.kill();
        if (sigmaInstance === createdRenderer) {
          sigmaInstance = null;
        }
      }
    };
  });

  onMount(() => {
    isUnmounted = false;
    webglAvailable = probeWebGL();
    mounted = true;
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
      isUnmounted = true;
      mounted = false;
      sigmaReady = false;
      if (!analysisSession && ownedFallbackSession) {
        ownedFallbackSession.dispose();
        ownedFallbackSession = null;
      }
      layoutController.stop();
      sigmaInstance?.kill();
      sigmaInstance = null;
    };
  });
</script>

<div
  class="cortex-stage"
  data-testid="cortex-workspace"
  data-workspace-stage="cortex"
  role="region"
  aria-label="Analysis workspace"
  tabindex="-1"
>
  <form
    class="cortex-query-bar"
    data-testid="cortex-query-bar"
    onsubmit={(ev) => session.executeSearch(ev)}
  >
    <div class="tier-pills" role="group" aria-label="Analysis search tier">
      {#each CORTEX_QUERY_TIERS as tier (tier)}
        <button
          type="button"
          class="tier-btn"
          class:active={session.activeTier === tier}
          aria-pressed={session.activeTier === tier}
          data-testid="cortex-tier-{tier}"
          onclick={() => {
            session.setActiveTier(tier);
          }}
        >
          {tier.charAt(0).toUpperCase() + tier.slice(1)}
        </button>
      {/each}
    </div>

    <input
      type="search"
      class="query-input"
      data-testid="cortex-query-input"
      placeholder={session.activeTier === "semantic"
        ? "Field pattern (for example uxs.authority.state or cop.contact.source)…"
        : "Search vehicles, contacts, callsigns, or state fields…"}
      bind:value={session.queryText}
    />

    <button
      type="submit"
      class="run-btn"
      data-testid="cortex-query-submit"
      disabled={session.queryText.trim().length === 0}
    >
      {session.running ? "Searching…" : "Search"}
    </button>

    {#if session.running}
      <button
        type="button"
        class="cancel-btn"
        data-testid="cortex-query-cancel"
        onclick={() => session.cancelSearch()}
      >
        Cancel
      </button>
    {/if}

    <button
      type="button"
      class="similar-btn"
      data-testid="cortex-similar-btn"
      disabled={!viewportStore.selectedEntityId && !session.inspectedEntityId}
      onclick={() => session.runFindSimilar()}
    >
      Related Entities (2-Hop)
    </button>

    {#if session.status !== "idle"}
      <span
        class="status-pill"
        data-testid="cortex-session-status"
        data-status={session.status}
      >
        {session.status}
      </span>
    {/if}

    {#if session.indexedRevision !== null && session.indexedRevision > 0}
      <span class="rev-pill" data-testid="cortex-indexed-rev">
        idx rev #{session.indexedRevision}
        {#if session.damagedEntities > 0}
          · damaged:{session.damagedEntities}
        {/if}
      </span>
    {:else if session.damagedEntities > 0}
      <span class="rev-pill" data-testid="cortex-damaged-pill">
        damaged:{session.damagedEntities}
      </span>
    {/if}
  </form>

  {#if provenanceSummary}
    <div
      class="provenance-banner"
      class:diverged={provenanceSummary.earlierSelectionMismatch ||
        provenanceSummary.draftQueryDiverged}
      data-testid="cortex-result-provenance"
      data-earlier-selection={provenanceSummary.earlierSelectionMismatch
        ? "true"
        : "false"}
      title={provenanceSummary.tooltip}
      role="status"
    >
      <span>{provenanceSummary.headline}</span>
    </div>
  {/if}

  {#if inspectionDiverged}
    <div
      class="divergence-banner"
      data-testid="cortex-inspection-divergence"
      title={[inspectedEntityTooltip, currentSelectionTooltip]
        .filter(Boolean)
        .join(" · ") || undefined}
      role="status"
    >
      <span>
        Pinned inspection: {inspectedEntityLabel} · Current selection: {currentSelectionLabel}
      </span>
      <button
        type="button"
        class="sync-btn"
        data-testid="cortex-sync-selection-btn"
        title={currentSelectionTooltip}
        onclick={() => session.syncInspectionToSelection()}
      >
        {viewportStore.selectedEntityId
          ? `Inspect ${currentSelectionLabel}`
          : "Clear Pinned Inspection"}
      </button>
    </div>
  {/if}

  {#if session.status === "cancelled" && session.cancelledSummary}
    <div
      class="cancelled-banner"
      data-testid="cortex-cancelled-banner"
      role="status"
    >
      {session.cancelledSummary}
    </div>
  {/if}

  {#if session.neuralStatusBanner}
    <div class="neural-banner" data-testid="cortex-neural-status" role="status">
      {session.neuralStatusBanner}
    </div>
  {/if}

  {#if session.errorBanner}
    <div class="error-banner" data-testid="cortex-error-banner" role="alert">
      {session.errorBanner}
    </div>
  {/if}

  {#if isNarrowMobile}
    <div
      class="cortex-narrow-tabs"
      data-testid="cortex-narrow-task-tabs"
      role="tablist"
      aria-label="Analysis task pane"
    >
      <button
        bind:this={narrowMatchesTabEl}
        type="button"
        role="tab"
        class="narrow-tab"
        class:active={narrowTask === "matches"}
        aria-selected={narrowTask === "matches"}
        tabindex={narrowTask === "matches" ? 0 : -1}
        data-testid="cortex-narrow-tab-matches"
        onclick={() => {
          narrowTask = "matches";
        }}
        onkeydown={(ev) => handleNarrowTaskKeydown("matches", ev)}
      >
        Matches ({rankedHits.length})
      </button>
      <button
        bind:this={narrowGraphTabEl}
        type="button"
        role="tab"
        class="narrow-tab"
        class:active={narrowTask === "graph"}
        aria-selected={narrowTask === "graph"}
        tabindex={narrowTask === "graph" ? 0 : -1}
        data-testid="cortex-narrow-tab-graph"
        onclick={() => {
          narrowTask = "graph";
        }}
        onkeydown={(ev) => handleNarrowTaskKeydown("graph", ev)}
      >
        Graph ({causalSubgraph.nodes.length})
      </button>
      <button
        bind:this={narrowFieldsTabEl}
        type="button"
        role="tab"
        class="narrow-tab"
        class:active={narrowTask === "fields"}
        aria-selected={narrowTask === "fields"}
        tabindex={narrowTask === "fields" ? 0 : -1}
        data-testid="cortex-narrow-tab-fields"
        onclick={() => {
          narrowTask = "fields";
        }}
        onkeydown={(ev) => handleNarrowTaskKeydown("fields", ev)}
      >
        Fields ({citations.length})
      </button>
    </div>
  {/if}

  <div class="cortex-grid" class:narrow-single-task={isNarrowMobile}>
    <section
      class="cortex-col"
      hidden={isNarrowMobile && narrowTask !== "matches"}
      data-testid="cortex-hits-column"
      aria-label="Search matches"
    >
      <div class="col-head">
        <strong>Search Matches ({rankedHits.length})</strong>
      </div>
      {#if rankedHits.length === 0}
        <p class="muted">
          Run a Hybrid, Lexical, Semantic, or Neural search to list matching
          vehicles and contacts.
        </p>
      {:else}
        <ul class="hit-list">
          {#each rankedHits as hit (hit.entityId)}
            <li>
              <button
                type="button"
                class="hit-btn"
                class:selected={session.inspectedEntityId === hit.entityId}
                data-testid="cortex-hit-item"
                data-entity-id={hit.entityId}
                title={hit.tooltipLabel}
                onclick={() => session.selectHit(hit.entityId)}
              >
                <span class="hit-top">
                  <strong>{hit.displayLabel}</strong>
                  <span class="verb-badge">{hit.verbBadge}</span>
                </span>
                <span class="hit-sub">
                  score {hit.scoreLabel}
                  {#if hit.kvRevision !== null}
                    · kv rev #{hit.kvRevision}
                  {/if}
                </span>
              </button>
            </li>
          {/each}
        </ul>
      {/if}
    </section>

    <section
      class="cortex-col subgraph-col"
      hidden={isNarrowMobile && narrowTask !== "graph"}
      data-testid="cortex-causal-subgraph"
      aria-label="2-hop relationship graph"
    >
      <div class="col-head">
        <strong>
          Relationship Graph ({causalSubgraph.nodes.length} nodes ·
          {causalSubgraph.edges.length} links)
        </strong>
        {#if layoutRunning}
          <span class="muted">Updating layout…</span>
        {/if}
      </div>

      <div class="legend-row">
        <span class="legend-chip uxs">Fleet Vehicle</span>
        <span class="legend-chip contact">External Contact</span>
        <span class="legend-chip neighbor">Related Entity</span>
      </div>

      <div
        bind:this={sigmaContainerEl}
        class="sigma-host"
        class:hidden={!webglAvailable}
        data-testid="cortex-sigma-host"
        data-sigma-ready={sigmaReady ? "true" : "false"}
        data-highlighted-node={session.inspectedEntityId ?? ""}
        data-hovered-node={hoveredNodeId ?? ""}
        role="application"
        aria-label="Causal SKG interactive WebGL canvas"
        tabindex="-1"
        onpointerdown={() => {
          sigmaContainerEl?.focus?.({ preventScroll: true });
        }}
      ></div>

      {#if !webglAvailable}
        <div class="subgraph-fallback" data-testid="cortex-subgraph-fallback">
          {#if causalSubgraph.nodes.length === 0}
            <p class="muted">No entities in relationship graph.</p>
          {:else}
            <ul class="fallback-nodes">
              {#each causalSubgraph.nodes as node (node.id)}
                <li>
                  <button
                    type="button"
                    class="fallback-node-btn"
                    data-node-color={node.color}
                    title={formatSubgraphNodeTooltip(node.id, node.label)}
                    onclick={() => session.selectHit(node.id)}
                  >
                    <span class="node-swatch" style:background={node.color}
                    ></span>
                    <span>{node.label}</span>
                    <span class="muted">({node.nodeKind})</span>
                  </button>
                </li>
              {/each}
            </ul>
          {/if}
        </div>
      {/if}
    </section>

    <section
      class="cortex-col"
      hidden={isNarrowMobile && narrowTask !== "fields"}
      data-testid="cortex-provenance-column"
      aria-label="Recorded state fields"
    >
      <div class="col-head">
        <strong>Recorded State Fields ({citations.length})</strong>
        {#if activeContextEntityLabel}
          <span
            class="muted mono-id"
            data-testid="cortex-target-context"
            title={activeContextEntityTooltip}
          >
            {activeContextEntityLabel}
          </span>
        {/if}
      </div>

      {#if session.answerSummary}
        <div class="answer-box" data-testid="cortex-answer-summary">
          {session.answerSummary}
        </div>
      {/if}

      {#if session.inspectedEntityId !== null && inspectedEntity === null}
        <p
          class="unavailable-note"
          data-testid="cortex-entity-unavailable"
          title={inspectedEntityTooltip}
        >
          Entity {inspectedEntityLabel} ({session.inspectedEntityId}) is
          unavailable in live Fleet data — recorded state fields cannot be
          loaded.
        </p>
      {:else if citations.length === 0}
        <p class="muted">
          Select a match or graph node to inspect recorded state fields.
        </p>
      {:else}
        <ul class="citation-list" data-testid="cortex-citation-list">
          {#each citations as cite, idx (`${cite.predicate}:${idx}`)}
            <li class="citation-card">
              <div class="cite-head">
                <span class="cite-pred">{cite.predicate}</span>
                <span class="cite-rev">
                  kv#{cite.kvRevision}{cite.indexedRevision
                    ? ` · idx#${cite.indexedRevision}`
                    : ""}
                </span>
              </div>
              <strong class="cite-obj">{cite.objectText}</strong>
              <span class="cite-meta">
                {cite.source} · {cite.confidencePct}
              </span>
            </li>
          {/each}
        </ul>
      {/if}
    </section>
  </div>
</div>

<style>
  .cortex-stage {
    flex: 1;
    display: flex;
    flex-direction: column;
    gap: 8px;
    min-height: 360px;
    font-family: var(--ui-font-sans);
    font-size: var(--ui-type-meta, 12px);
  }

  .cortex-query-bar {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 8px;
    padding: 8px 10px;
    border-radius: 6px;
    background: var(--ui-surface-secondary, #101726);
    border: 1px solid var(--ui-border-subtle, #243248);
  }

  .tier-pills {
    display: inline-flex;
    flex-wrap: wrap;
    gap: 4px;
    padding: 3px;
    border-radius: 6px;
    background: var(--ui-surface-inset, #0b111e);
    border: 1px solid var(--ui-border-subtle, #243248);
  }

  .tier-btn {
    padding: 4px 8px;
    border-radius: 4px;
    font: inherit;
    font-size: var(--ui-type-meta, 12px);
    font-weight: 700;
    cursor: pointer;
  }

  .query-input {
    flex: 1;
    min-width: 180px;
    padding: 5px 9px;
    border-radius: 4px;
    border: 1px solid var(--ui-border-strong, #475569);
    background: var(--ui-surface-inset, #0b111e);
    color: var(--ui-text-primary, #f1f5f9);
    font: inherit;
    font-size: var(--ui-type-body, 13px);
  }

  .run-btn,
  .cancel-btn,
  .similar-btn,
  .sync-btn {
    padding: 5px 10px;
    border-radius: 5px;
    font: inherit;
    font-size: var(--ui-type-meta, 12px);
    font-weight: 600;
    cursor: pointer;
  }

  .run-btn {
    border: 1px solid var(--ui-border-interactive, #3b82f6);
    background: var(--ui-interactive-bg, rgba(59, 130, 246, 0.22));
    color: var(--ui-text-primary, #f1f5f9);
    font-weight: 700;
  }

  .cancel-btn,
  .sync-btn,
  .similar-btn {
    border: 1px solid var(--ui-border-strong, #475569);
    background: var(--ui-surface-elevated, #172033);
    color: var(--ui-text-primary, #f1f5f9);
  }

  .run-btn:disabled,
  .similar-btn:disabled {
    opacity: 0.45;
    cursor: not-allowed;
  }

  .status-pill,
  .rev-pill {
    padding: 2px 8px;
    border-radius: 999px;
    font-size: var(--ui-type-meta, 12px);
    cursor: default;
  }

  .status-pill {
    border: 1px solid var(--ui-border-subtle, #243248);
    background: var(--ui-surface-inset, #0b111e);
    color: var(--ui-text-secondary, #cbd5e1);
    text-transform: uppercase;
  }

  .rev-pill {
    border: 1px solid var(--ui-border-subtle, #243248);
    background: var(--ui-surface-inset, #0b111e);
    color: var(--skg-node-neighbor, #a5b4fc);
    font-family: var(--ui-font-mono);
    font-variant-numeric: tabular-nums;
  }

  .provenance-banner,
  .divergence-banner,
  .cancelled-banner {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 6px 10px;
    border-radius: 5px;
    border: 1px solid var(--ui-border-subtle, #243248);
    background: var(--ui-surface-secondary, #101726);
    color: var(--ui-text-secondary, #cbd5e1);
  }

  .provenance-banner.diverged,
  .divergence-banner {
    border-color: var(--status-info, #38bdf8);
    background: var(--status-info-bg, rgba(56, 189, 248, 0.16));
    color: var(--ui-text-primary, #f1f5f9);
  }

  .neural-banner {
    padding: 6px 10px;
    border-radius: 5px;
    border: 1px solid var(--skg-node-neighbor, #a5b4fc);
    background: var(--ui-surface-inset, #0b111e);
    color: var(--skg-node-neighbor, #a5b4fc);
  }

  .error-banner {
    padding: 6px 10px;
    border-radius: 5px;
    border: 1px solid var(--ui-border-strong, #475569);
    background: var(--ui-surface-elevated, #172033);
    color: var(--ui-text-primary, #f1f5f9);
  }

  .unavailable-note {
    margin: 0;
    padding: 8px;
    border-radius: 4px;
    border: 1px solid var(--ui-border-subtle, #243248);
    background: var(--ui-surface-elevated, #172033);
    color: var(--ui-text-secondary, #cbd5e1);
  }

  .cortex-narrow-tabs {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 3px;
    padding: 3px;
    border-radius: 6px;
    background: var(--ui-surface-inset, #0b111e);
    border: 1px solid var(--ui-border-subtle, #243248);
  }

  .narrow-tab {
    padding: 4px 6px;
    border-radius: 4px;
    border: 1px solid transparent;
    background: transparent;
    color: var(--ui-text-secondary, #cbd5e1);
    font: inherit;
    font-size: var(--ui-type-meta, 12px);
    font-weight: 700;
    cursor: pointer;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .narrow-tab.active {
    background: var(--ui-surface-elevated, #172033);
    color: var(--ui-text-primary, #f1f5f9);
    box-shadow: inset 0 -2px 0 var(--ui-interactive-primary, #3b82f6);
  }

  .cortex-grid {
    flex: 1;
    display: grid;
    grid-template-columns: 280px minmax(0, 1fr) 320px;
    gap: 8px;
    min-height: 300px;
  }

  .cortex-grid.narrow-single-task {
    grid-template-columns: minmax(0, 1fr);
  }

  .cortex-col[hidden] {
    display: none;
  }

  .cortex-col {
    display: flex;
    flex-direction: column;
    gap: 8px;
    padding: 10px;
    border-radius: 6px;
    background: var(--ui-surface-secondary, #101726);
    border: 1px solid var(--ui-border-subtle, #243248);
    min-width: 0;
  }

  .col-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 6px;
  }

  .col-head > strong {
    font-size: var(--ui-type-body, 13px);
    color: var(--ui-text-primary, #f1f5f9);
  }

  .mono-id {
    font-family: var(--ui-font-mono);
    font-variant-numeric: tabular-nums;
  }

  .muted {
    margin: 0;
    color: var(--ui-text-muted, #94a3b8);
  }

  .hit-list,
  .citation-list,
  .fallback-nodes {
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-direction: column;
    gap: 5px;
    overflow-y: auto;
  }

  .hit-btn,
  .fallback-node-btn {
    width: 100%;
    display: flex;
    flex-direction: column;
    gap: 3px;
    padding: 6px 8px;
    border-radius: 5px;
    border: 1px solid var(--ui-border-strong, #475569);
    background: var(--ui-surface-elevated, #172033);
    color: var(--ui-text-primary, #f1f5f9);
    font: inherit;
    text-align: left;
    cursor: pointer;
  }

  .fallback-node-btn {
    flex-direction: row;
    align-items: center;
    gap: 6px;
  }

  .hit-btn.selected {
    border-color: var(--ui-border-interactive, #3b82f6);
  }

  .hit-top {
    display: flex;
    justify-content: space-between;
    gap: 6px;
  }

  .verb-badge {
    font-family: var(--ui-font-mono);
    font-size: var(--ui-type-meta, 12px);
    color: var(--status-info-text, #7dd3fc);
  }

  .hit-sub {
    font-family: var(--ui-font-mono);
    font-variant-numeric: tabular-nums;
    font-size: var(--ui-type-meta, 12px);
    color: var(--ui-text-secondary, #cbd5e1);
  }

  .legend-row {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
    font-size: var(--ui-type-meta, 12px);
  }

  .legend-chip {
    padding: 2px 8px;
    border-radius: 999px;
    background: var(--ui-surface-inset, #0b111e);
    border: 1px solid var(--ui-border-subtle, #243248);
  }

  .legend-chip.uxs {
    color: var(--skg-node-vehicle, #60a5fa);
  }

  .legend-chip.contact {
    color: var(--skg-node-contact, #22d3ee);
  }

  .legend-chip.neighbor {
    color: var(--skg-node-neighbor, #a5b4fc);
  }

  .sigma-host,
  .subgraph-fallback {
    flex: 1;
    min-height: 240px;
    border-radius: 4px;
    background: var(--ui-surface-inset, #0b111e);
    border: 1px solid var(--ui-border-subtle, #243248);
    padding: 6px;
  }

  .sigma-host {
    position: relative;
    overflow: hidden;
    padding: 0;
  }

  .sigma-host.hidden {
    display: none;
  }

  .node-swatch {
    width: 8px;
    height: 8px;
    border-radius: 999px;
    flex-shrink: 0;
  }

  .answer-box {
    padding: 7px 8px;
    border-radius: 4px;
    background: var(--status-info-bg, rgba(56, 189, 248, 0.16));
    border: 1px solid var(--status-info, #38bdf8);
    color: var(--ui-text-primary, #f1f5f9);
  }

  .citation-card {
    display: flex;
    flex-direction: column;
    gap: 3px;
    padding: 6px 8px;
    border-radius: 4px;
    background: var(--ui-surface-elevated, #172033);
  }

  .cite-head {
    display: flex;
    justify-content: space-between;
    gap: 6px;
    font-size: var(--ui-type-meta, 12px);
  }

  .cite-pred {
    font-family: var(--ui-font-mono);
    color: var(--status-info-text, #7dd3fc);
  }

  .cite-rev,
  .cite-meta {
    font-family: var(--ui-font-mono);
    font-variant-numeric: tabular-nums;
    color: var(--ui-text-muted, #94a3b8);
    font-size: var(--ui-type-meta, 12px);
  }

  .cite-obj {
    font-family: var(--ui-font-mono);
    word-break: break-all;
  }

  @media (max-width: 1100px) {
    .cortex-grid {
      grid-template-columns: 1fr;
    }
  }
</style>
