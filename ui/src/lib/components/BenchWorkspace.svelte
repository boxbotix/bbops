<!--
  SPDX-License-Identifier: MIT
  Copyright (c) 2026 boxbotix
-->
<script lang="ts">
  import { onMount } from "svelte";
  import { SvelteMap } from "svelte/reactivity";
  import {
    type TelemetrySample,
    TelemetryTraceBook,
    computeStripchartWindow,
    lookupMeasuredSysStatus,
  } from "$lib/bench/ring-buffer";
  import {
    BENCH_TUNING_SPECS,
    type DiagnosticsDraftStore,
    type TuningParamSpec,
    computeDialProgress,
    createDiagnosticsDraftStore,
    describeTuningProvenance,
    describeWithheldTuningState,
    formatSignedTuningDelta,
    formatTuningBounds,
    formatTuningNumber,
    validateTuningNumericInput,
  } from "$lib/bench/tuning-rack";
  import {
    buildExternalContactSummary,
    buildHealthStrip,
    buildVehicleCollisionIndex,
    formatVehicleTargetTag,
    overlayLatestTelemetryTransition,
    resolveVehicleEndpoint,
  } from "$lib/hud/view-model";
  import { formatTransitionEvent } from "$lib/skg/graphology-adapter";
  import {
    type SkgStore,
    isExternalContactEntity,
    isVehicleEntity,
  } from "$lib/stores/skg.svelte";
  import type { TelemetryStore } from "$lib/stores/telemetry.svelte";
  import type { ViewportStore } from "$lib/stores/viewport.svelte";
  import { parseVehicleEntityId } from "$lib/uxs";
  import { resolveCanvasThemePalette } from "$lib/viewport/theme-palette";

  interface Props {
    telemetryStore: TelemetryStore;
    skgStore: SkgStore;
    viewportStore: ViewportStore;
    traceBook?: TelemetryTraceBook;
    draftStore?: DiagnosticsDraftStore;
    onSyncHash?: (hash: string) => void;
  }

  let {
    telemetryStore,
    skgStore,
    viewportStore,
    traceBook = new TelemetryTraceBook(),
    draftStore = createDiagnosticsDraftStore(),
    onSyncHash,
  }: Props = $props();

  let scopeCanvasEl: HTMLCanvasElement | undefined = $state();
  let tuningRackOpen = $state(false);

  interface NumericDraftEntry {
    readonly rawText: string;
    readonly errorMessage: string | null;
  }

  const numericDraftByKey = new SvelteMap<string, NumericDraftEntry>();
  let lastTransientKey = "";

  const selectedEntity = $derived(viewportStore.selectedEntity);
  const rawSelectedVehicle = $derived(
    isVehicleEntity(selectedEntity) ? selectedEntity : null,
  );
  const selectedContact = $derived(
    isExternalContactEntity(selectedEntity) ? selectedEntity : null,
  );
  const contactSummary = $derived(
    selectedContact ? buildExternalContactSummary(selectedContact) : null,
  );
  const poisonedOwnshipId = $derived(
    selectedEntity?.poisoned ? parseVehicleEntityId(selectedEntity.id) : null,
  );
  const commandableVehicle = $derived(viewportStore.selectedCommandableVehicle);
  const collisionIndex = $derived(
    buildVehicleCollisionIndex(skgStore.entities.values(), (sysid) =>
      telemetryStore.getVehicleKeysForSysId?.(sysid),
    ),
  );
  const selectedVehicle = $derived(
    rawSelectedVehicle
      ? overlayLatestTelemetryTransition(
          rawSelectedVehicle,
          telemetryStore.safetyEventsSnapshot?.() ?? telemetryStore.events,
          collisionIndex,
        )
      : null,
  );
  const selectedTargetTag = $derived(
    selectedVehicle
      ? formatVehicleTargetTag(selectedVehicle, collisionIndex)
      : null,
  );
  const selectedVehicleEndpoint = $derived(
    selectedVehicle ? resolveVehicleEndpoint(selectedVehicle) : null,
  );
  const poisonedEndpoint = $derived(poisonedOwnshipId?.endpoint ?? null);
  const commandableEndpoint = $derived(
    commandableVehicle ? resolveVehicleEndpoint(commandableVehicle) : null,
  );
  const poisonedTargetTag = $derived(
    poisonedOwnshipId
      ? formatVehicleTargetTag(
          {
            id: selectedEntity?.id,
            sysid: poisonedOwnshipId.sysid,
            vehicleKey: poisonedOwnshipId.vehicleKey,
            endpoint: poisonedOwnshipId.endpoint,
            title: selectedEntity?.title,
          },
          collisionIndex,
        )
      : null,
  );
  const commandableTargetTag = $derived(
    commandableVehicle
      ? formatVehicleTargetTag(commandableVehicle, collisionIndex)
      : null,
  );

  $effect(() => {
    for (const vehicle of skgStore.vehicles) {
      if (!vehicle.poisoned) {
        draftStore.reconcileVehicleDomain(vehicle.id, vehicle.domain);
      }
    }
  });

  $effect(() => {
    const nextTransientKey = commandableVehicle
      ? `${commandableVehicle.id}:${commandableVehicle.domain}`
      : "";
    if (nextTransientKey !== lastTransientKey) {
      lastTransientKey = nextTransientKey;
      numericDraftByKey.clear();
    }
  });

  const healthChips = $derived(
    selectedVehicle && !selectedVehicle.poisoned
      ? buildHealthStrip(selectedVehicle.healthFlags, selectedVehicle.sysStatus)
      : [],
  );

  const activeTuningView = $derived(draftStore.readVehicle(commandableVehicle));
  const baseline = $derived(activeTuningView?.baseline ?? null);
  const baselineSource = $derived(
    activeTuningView?.baselineSource ?? "domain-default",
  );
  const activeDraft = $derived(activeTuningView?.staged ?? null);
  const stagedDiffs = $derived(activeTuningView?.diffs ?? []);
  const provenanceCopy = $derived(
    activeTuningView
      ? describeTuningProvenance(
          activeTuningView.sysid,
          activeTuningView.domain,
          activeTuningView.baselineSource,
          commandableTargetTag ?? `UXS #${activeTuningView.sysid}`,
        )
      : null,
  );
  const dormantDraft = $derived(
    commandableVehicle === null
      ? draftStore.getDormantDraft(
          viewportStore.selectedEntityId,
          selectedVehicle?.domain ?? null,
        )
      : null,
  );
  const dormantTargetTag = $derived.by(() => {
    if (!dormantDraft) {
      return null;
    }
    const parsed = parseVehicleEntityId(dormantDraft.entityId);
    return formatVehicleTargetTag(
      {
        id: dormantDraft.entityId,
        sysid: dormantDraft.sysid,
        vehicleKey: parsed?.vehicleKey,
        endpoint: selectedVehicle?.endpoint ?? parsed?.endpoint,
        title: selectedEntity?.title,
      },
      collisionIndex,
    );
  });
  const dormantEndpoint = $derived.by(() => {
    if (!dormantDraft) {
      return null;
    }
    return (
      selectedVehicle?.endpoint ??
      parseVehicleEntityId(dormantDraft.entityId)?.endpoint ??
      null
    );
  });
  const withheldEndpoint = $derived.by(() => {
    if (selectedVehicleEndpoint) {
      return selectedVehicleEndpoint;
    }
    if (poisonedEndpoint) {
      return poisonedEndpoint;
    }
    if (viewportStore.selectedEntityId) {
      return (
        parseVehicleEntityId(viewportStore.selectedEntityId)?.endpoint ?? null
      );
    }
    return null;
  });

  function formatBenchEndpointTooltip(
    text: string | null | undefined,
    endpoint: string | null,
  ): string | undefined {
    if (!text) {
      return undefined;
    }
    if (endpoint && !text.includes(endpoint)) {
      return `${text} (${endpoint})`;
    }
    return text;
  }

  const withheldTargetTag = $derived.by(() => {
    if (selectedTargetTag) {
      return selectedTargetTag;
    }
    if (poisonedTargetTag) {
      return poisonedTargetTag;
    }
    if (viewportStore.selectedEntityId) {
      const parsed = parseVehicleEntityId(viewportStore.selectedEntityId);
      if (parsed) {
        return formatVehicleTargetTag(
          {
            id: viewportStore.selectedEntityId,
            sysid: parsed.sysid,
            vehicleKey: parsed.vehicleKey,
            endpoint: parsed.endpoint,
          },
          collisionIndex,
        );
      }
    }
    return null;
  });
  const withheldExplanation = $derived(
    describeWithheldTuningState({
      selectedEntityId: viewportStore.selectedEntityId,
      selectedEntityKind: selectedEntity?.kind ?? null,
      selectedEntityLabel: selectedEntity?.title ?? null,
      selectedEntityPoisoned: Boolean(selectedEntity?.poisoned),
      selectedVehicleSysId:
        selectedVehicle?.sysid ?? poisonedOwnshipId?.sysid ?? null,
      selectedVehicleTargetTag: withheldTargetTag,
      skgSynced: skgStore.synced,
      skgLastSyncedRevision: skgStore.lastSyncedRevision,
    }),
  );

  const dialSpecs = BENCH_TUNING_SPECS.filter((s) => s.widget === "dial");
  const sliderSpecs = BENCH_TUNING_SPECS.filter((s) => s.widget === "slider");

  const eventRows = $derived(
    [...telemetryStore.events].reverse().map(formatTransitionEvent),
  );

  function paramInputErrorId(key: string): string {
    return `tuning-error-${key.replace(/[^a-zA-Z0-9_-]/g, "-")}`;
  }

  function resolveNumericInputText(
    spec: TuningParamSpec,
    stagedVal: number,
  ): string {
    return (
      numericDraftByKey.get(spec.key)?.rawText ??
      formatTuningNumber(spec, stagedVal)
    );
  }

  function resolveNumericInputError(key: string): string | null {
    return numericDraftByKey.get(key)?.errorMessage ?? null;
  }

  function handleSliderInput(key: string, rawValue: number): void {
    if (!commandableVehicle) {
      return;
    }
    numericDraftByKey.delete(key);
    draftStore.stageParam(commandableVehicle, key, rawValue);
  }

  function handleNumericInput(spec: TuningParamSpec, rawText: string): void {
    if (!commandableVehicle) {
      return;
    }
    const validation = validateTuningNumericInput(spec, rawText);
    if (validation.ok) {
      numericDraftByKey.set(spec.key, {
        rawText,
        errorMessage: null,
      });
      draftStore.stageParam(commandableVehicle, spec.key, validation.value);
      return;
    }
    numericDraftByKey.set(spec.key, {
      rawText,
      errorMessage: validation.message,
    });
  }

  function handleNumericBlur(spec: TuningParamSpec): void {
    const entry = numericDraftByKey.get(spec.key);
    if (entry && entry.errorMessage === null) {
      numericDraftByKey.delete(spec.key);
    }
  }

  function handleNumericKeyDown(
    spec: TuningParamSpec,
    ev: KeyboardEvent,
  ): void {
    if (ev.key === "Escape" && numericDraftByKey.has(spec.key)) {
      ev.preventDefault();
      ev.stopPropagation();
      numericDraftByKey.delete(spec.key);
    }
  }

  function handleRevert(): void {
    if (!commandableVehicle) {
      return;
    }
    numericDraftByKey.clear();
    draftStore.revertVehicle(commandableVehicle.id);
  }

  function drawTraceBand(
    ctx: CanvasRenderingContext2D,
    x: number,
    y: number,
    width: number,
    height: number,
    title: string,
    samples: readonly TelemetrySample[],
    series: ReadonlyArray<{
      label: string;
      color: string;
      pick: (s: TelemetrySample) => number | null;
    }>,
    symmetricZero: boolean,
    unit: string,
  ): void {
    const palette = resolveCanvasThemePalette(viewportStore.uiTheme);
    ctx.fillStyle = palette.scopeBandBg;
    ctx.fillRect(x, y, width, height);
    ctx.strokeStyle = palette.scopeBandBorder;
    ctx.lineWidth = 1;
    ctx.strokeRect(x + 0.5, y + 0.5, width - 1, height - 1);

    const titleX = x + 8;
    const titleBaselineY = y + 15;
    ctx.fillStyle = palette.scopeTitleText;
    ctx.font = "600 12px ui-sans-serif, system-ui, -apple-system, sans-serif";
    const measuredTitleW = ctx.measureText?.(title)?.width ?? 0;
    const titleWidth = Math.max(measuredTitleW, Array.from(title).length * 6.4);
    const titleRight = titleX + titleWidth;
    ctx.fillText(title, titleX, titleBaselineY);

    const plan = computeStripchartWindow(
      samples,
      series.map((s) => s.pick),
      { symmetricZero, unit },
    );

    if (plan.state === "waiting") {
      ctx.fillStyle = palette.scopeWaitingText;
      ctx.font = "12px ui-sans-serif, system-ui, -apple-system, sans-serif";
      ctx.fillText(
        "Waiting for 20 Hz live telemetry…",
        x + 8,
        y + height * 0.55,
      );
      return;
    }

    ctx.font = "12px ui-monospace, SFMono-Regular, Menlo, monospace";
    const latestSample = samples[samples.length - 1]!;
    const legendGap = 10;
    const legendItems = series.map((line) => {
      const latest = line.pick(latestSample);
      const tag =
        latest !== null
          ? `${line.label}:${latest.toFixed(1)}`
          : `${line.label}:--`;
      const itemWidth = Math.max(
        ctx.measureText?.(tag)?.width ?? 0,
        Array.from(tag).length * 7.3,
      );
      return { tag, color: line.color, width: itemWidth };
    });
    const totalLegendWidth =
      legendItems.reduce((sum, item) => sum + item.width, 0) +
      Math.max(0, legendItems.length - 1) * legendGap;
    const inlineLegendLeft = x + width - 8 - totalLegendWidth;
    const stackLegendRow = inlineLegendLeft < titleRight + 8;
    const legendRowHeight = stackLegendRow ? 14 : 0;
    const legendBaselineY = stackLegendRow ? y + 29 : titleBaselineY;

    let legendX = x + width - 8;
    ctx.textAlign = "right";
    for (let idx = legendItems.length - 1; idx >= 0; idx -= 1) {
      const item = legendItems[idx];
      if (!item) continue;
      ctx.fillStyle = item.color;
      ctx.fillText(item.tag, legendX, legendBaselineY);
      legendX -= item.width + legendGap;
    }
    ctx.textAlign = "left";

    if (plan.state === "unmeasured") {
      ctx.fillStyle = palette.scopeWaitingText;
      ctx.font = "12px ui-sans-serif, system-ui, -apple-system, sans-serif";
      ctx.fillText(
        "No measured samples in last 15 s",
        x + 8,
        Math.max(y + 29 + legendRowHeight + 12, y + height * 0.55),
      );
      return;
    }

    ctx.font = "12px ui-monospace, SFMono-Regular, Menlo, monospace";
    const yLabelPadLeft = 6;
    const yLabelGapRight = 6;
    let maxYLabelWidth = 0;
    for (const yTick of plan.yTicks) {
      const measured = ctx.measureText?.(yTick.label)?.width ?? 0;
      const estimated = Array.from(yTick.label).length * 7.35;
      maxYLabelWidth = Math.max(maxYLabelWidth, measured, estimated);
    }
    const requiredGutterW = Math.ceil(
      maxYLabelWidth + yLabelPadLeft + yLabelGapRight,
    );
    const maxAllowedGutterW = Math.max(56, Math.floor(width * 0.45));
    const yGutterW = Math.min(maxAllowedGutterW, Math.max(56, requiredGutterW));
    const plotLeft = x + yGutterW;
    const plotRight = x + width - 10;
    const plotWidth = Math.max(24, plotRight - plotLeft);
    const plotTop = y + 23 + legendRowHeight;
    const plotHeight = Math.max(18, height - 41 - legendRowHeight);
    const plotBottom = plotTop + plotHeight;
    const span = plan.maxVal - plan.minVal;

    ctx.textAlign = "right";
    for (const yTick of plan.yTicks) {
      const ty = plotTop + (1 - yTick.norm) * plotHeight;
      ctx.fillStyle = palette.scopeGridHairline;
      ctx.fillRect(plotLeft, Math.round(ty), plotWidth, 1);
      ctx.fillStyle = palette.scopeAxisText;
      ctx.fillText(yTick.label, plotLeft - yLabelGapRight, ty + 4);
    }

    for (const xTick of plan.xTicks) {
      const tx = plotLeft + xTick.norm * plotWidth;
      ctx.fillStyle = palette.scopeGridHairline;
      ctx.fillRect(Math.round(tx), plotBottom, 1, 3);
      ctx.fillStyle = palette.scopeAxisText;
      ctx.textAlign =
        xTick.norm === 0 ? "left" : xTick.norm === 1 ? "right" : "center";
      ctx.fillText(xTick.label, tx, plotBottom + 13);
    }
    ctx.textAlign = "left";

    if (symmetricZero) {
      const zeroY = plotTop + plotHeight * 0.5;
      ctx.strokeStyle = palette.scopeGridHairline;
      ctx.beginPath();
      ctx.moveTo(plotLeft, zeroY);
      ctx.lineTo(plotRight, zeroY);
      ctx.stroke();
    }

    for (const line of series) {
      ctx.strokeStyle = line.color;
      ctx.fillStyle = line.color;
      ctx.lineWidth = 1.5;
      ctx.beginPath();
      let runLength = 0;
      let hasLineSegment = false;
      let lastPx = 0;
      let lastPy = 0;
      for (const entry of plan.visibleSamples) {
        const v = line.pick(entry.sample);
        if (v === null) {
          if (runLength === 1) {
            ctx.fillRect(lastPx - 1.5, lastPy - 1.5, 3, 3);
          }
          runLength = 0;
          continue;
        }
        const px = plotLeft + entry.xNorm * plotWidth;
        const norm = (v - plan.minVal) / span;
        const py = plotTop + (1 - norm) * plotHeight;
        if (runLength === 0) {
          ctx.moveTo(px, py);
          runLength = 1;
        } else {
          ctx.lineTo(px, py);
          runLength += 1;
          hasLineSegment = true;
        }
        lastPx = px;
        lastPy = py;
      }
      if (runLength === 1) {
        ctx.fillRect(lastPx - 1.5, lastPy - 1.5, 3, 3);
      }
      if (hasLineSegment) {
        ctx.stroke();
      }
    }
  }

  $effect(() => {
    return traceBook.attach(telemetryStore, (sysid, vkey) =>
      lookupMeasuredSysStatus(skgStore, vkey ?? sysid),
    );
  });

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

  onMount(() => {
    if (typeof requestAnimationFrame === "undefined") {
      return;
    }

    let rafId = 0;
    let disposed = false;

    const renderFrame = (): void => {
      if (disposed) {
        return;
      }

      if (scopeCanvasEl) {
        const ctx = get2dContext(scopeCanvasEl);
        if (ctx) {
          const dpr = Math.max(
            1,
            (typeof window !== "undefined" ? window.devicePixelRatio : 1) || 1,
          );
          const cssWidth = Math.max(280, scopeCanvasEl.clientWidth || 560);
          const cssHeight = Math.max(260, scopeCanvasEl.clientHeight || 330);
          const targetW = Math.round(cssWidth * dpr);
          const targetH = Math.round(cssHeight * dpr);
          if (
            scopeCanvasEl.width !== targetW ||
            scopeCanvasEl.height !== targetH
          ) {
            scopeCanvasEl.width = targetW;
            scopeCanvasEl.height = targetH;
          }

          ctx.save();
          ctx.scale(dpr, dpr);
          const palette = resolveCanvasThemePalette(viewportStore.uiTheme);
          ctx.fillStyle = palette.scopeOuterBg;
          ctx.fillRect(0, 0, cssWidth, cssHeight);

          const traceKey = selectedVehicle
            ? (selectedVehicle.vehicleKey ??
              parseVehicleEntityId(selectedVehicle.id)?.vehicleKey ??
              selectedVehicle.sysid)
            : (poisonedOwnshipId?.vehicleKey ?? null);
          const samples =
            traceKey !== null
              ? (traceBook.getBuffer(traceKey)?.toChronologicalSamples() ?? [])
              : [];

          const gap = 6;
          const bandHeight = Math.floor((cssHeight - gap * 2) / 3);

          drawTraceBand(
            ctx,
            0,
            0,
            cssWidth,
            bandHeight,
            "Roll, Pitch & Yaw Rate (deg/s)",
            samples,
            [
              {
                label: "p",
                color: palette.scopeSeries.sky,
                pick: (s) => s.rollRateDegS,
              },
              {
                label: "q",
                color: palette.scopeSeries.violet,
                pick: (s) => s.pitchRateDegS,
              },
              {
                label: "r",
                color: palette.scopeSeries.cyan,
                pick: (s) => s.yawRateDegS,
              },
            ],
            true,
            "deg/s",
          );

          drawTraceBand(
            ctx,
            0,
            bandHeight + gap,
            cssWidth,
            bandHeight,
            "Ground & Climb Speed (m/s)",
            samples,
            [
              {
                label: "GS",
                color: palette.scopeSeries.blue,
                pick: (s) => s.groundspeedMps,
              },
              {
                label: "VS",
                color: palette.scopeSeries.purple,
                pick: (s) => s.climbRateMps,
              },
            ],
            true,
            "m/s",
          );

          drawTraceBand(
            ctx,
            0,
            (bandHeight + gap) * 2,
            cssWidth,
            cssHeight - (bandHeight + gap) * 2,
            "Controller Loop & Link Latency (µs)",
            samples,
            [
              {
                label: "loop_dt",
                color: palette.scopeSeries.sky,
                pick: (s) => s.loopDtUs,
              },
              {
                label: "rtt",
                color: palette.scopeSeries.indigo,
                pick: (s) => s.rttUs,
              },
            ],
            false,
            "µs",
          );

          ctx.restore();
        }
      }

      rafId = requestAnimationFrame(renderFrame);
    };

    rafId = requestAnimationFrame(renderFrame);
    return () => {
      disposed = true;
      cancelAnimationFrame(rafId);
    };
  });
</script>

<div
  class="bench-stage"
  data-testid="bench-workspace"
  data-workspace-stage="bench"
  role="region"
  aria-label="Diagnostics workspace"
  tabindex="-1"
>
  <section
    class="bench-health-bar"
    data-testid="bench-health-strip"
    aria-label="Controller and link health diagnostics"
  >
    <span
      class="bar-title"
      title="0xB1 MCU &amp; companion trunk timing diagnostics"
    >
      Controller &amp; Link Health
    </span>
    {#if selectedVehicle && !selectedVehicle.poisoned}
      <div class="chip-row">
        {#each healthChips as chip (chip.key)}
          <span
            class="diag-chip severity-{chip.severity}"
            data-chip-key={chip.key}
          >
            <span class="chip-label">{chip.label}:</span>
            <strong>{chip.value}</strong>
          </span>
        {/each}
      </div>
    {:else if poisonedOwnshipId}
      <span
        class="bar-muted"
        data-testid="bench-poisoned-notice"
        title={formatBenchEndpointTooltip(
          `${poisonedTargetTag} is POISONED`,
          poisonedEndpoint,
        )}
      >
        {poisonedTargetTag} is POISONED — controller health telemetry failed to decode.
      </span>
    {:else if contactSummary}
      <span class="bar-muted" data-testid="bench-contact-notice">
        External contact selected ({contactSummary.title}) — source: {contactSummary.source}
        · observed: {contactSummary.observedAt} · received: {contactSummary.receivedAt}
        · expires: {contactSummary.expiresAt} · uncertainty: {contactSummary.uncertaintyLabel}
        — controller diagnostics apply only to fleet vehicles.
      </span>
    {:else if selectedEntity && selectedEntity.kind === "generic"}
      <span class="bar-muted" data-testid="bench-nonvehicle-notice">
        Selected entity ({selectedEntity.title ?? selectedEntity.id}) is not a
        fleet vehicle — controller diagnostics are unavailable.
      </span>
    {:else if viewportStore.selectedEntityId}
      <span class="bar-muted" data-testid="bench-unavailable-notice">
        Entity {viewportStore.selectedEntityId} is unavailable in live Fleet data
        — controller diagnostics are withheld.
      </span>
    {:else}
      <span class="bar-muted">
        Select a vehicle to inspect controller loop timing, link latency, and
        error counters.
      </span>
    {/if}
  </section>

  <section class="scope-panel" aria-label="Live 20 Hz telemetry charts">
    <div class="panel-head">
      <strong>Live Telemetry Charts (Last 15 s · 20 Hz)</strong>
      <span
        class="muted scope-target"
        data-testid="bench-scope-target"
        title={selectedVehicle && !selectedVehicle.poisoned
          ? formatBenchEndpointTooltip(
              `${selectedTargetTag} · ${selectedVehicle.domain}`,
              selectedVehicleEndpoint,
            )
          : poisonedOwnshipId
            ? formatBenchEndpointTooltip(
                `${poisonedTargetTag} · POISONED`,
                poisonedEndpoint,
              )
            : undefined}
      >
        {#if selectedVehicle && !selectedVehicle.poisoned}
          {selectedTargetTag} · {selectedVehicle.domain}
        {:else if poisonedOwnshipId}
          {poisonedTargetTag} · POISONED
        {:else}
          Standby
        {/if}
      </span>
    </div>
    <canvas
      bind:this={scopeCanvasEl}
      class="scope-canvas"
      data-testid="bench-oscilloscope"
      aria-label="20 Hz telemetry oscilloscope canvas"
      tabindex="-1"
      onpointerdown={() => scopeCanvasEl?.focus?.({ preventScroll: true })}
    ></canvas>
  </section>

  <section
    class="event-console"
    data-testid="bench-event-console"
    aria-label="Vehicle event and status log"
  >
    <div class="panel-head">
      <strong>Vehicle Event &amp; Status Log ({eventRows.length})</strong>
      {#if eventRows.length > 0}
        <button
          type="button"
          class="secondary-btn"
          onclick={() => telemetryStore.clearEvents()}
        >
          Clear Log
        </button>
      {/if}
    </div>
    {#if eventRows.length === 0}
      <p class="muted">No vehicle status or authority events recorded.</p>
    {:else}
      <ul class="console-list" data-testid="transition-event-timeline">
        {#each eventRows as row (row.key)}
          <li class="console-line">
            {#if row.entityId}
              <button
                type="button"
                class="event-btn"
                onclick={() => {
                  viewportStore.selectEntity(row.entityId);
                  onSyncHash?.(viewportStore.toUrlHash());
                }}
              >
                <span class="console-tag">{row.headline}</span>
                <span>{row.detail}</span>
              </button>
            {:else}
              <span class="console-tag">{row.headline}</span>
              <span>{row.detail}</span>
            {/if}
          </li>
        {/each}
      </ul>
    {/if}
  </section>

  <section
    class="tuning-panel"
    data-testid="bench-tuning-rack"
    aria-label="Parameter drafts local sample staging"
  >
    <div class="panel-head">
      <button
        type="button"
        class="tuning-disclosure-btn"
        data-testid="bench-tuning-toggle"
        aria-expanded={tuningRackOpen}
        aria-controls="bench-tuning-body"
        onclick={() => {
          tuningRackOpen = !tuningRackOpen;
        }}
      >
        <span class="disclosure-title">
          Parameter Drafts (Local Sample Only)
        </span>
        <span class="disclosure-state">
          {tuningRackOpen ? "Hide ▴" : "Show ▾"}
        </span>
      </button>
      {#if commandableVehicle}
        <div class="panel-head-pills">
          <span
            class="provenance-pill source-{baselineSource}"
            data-testid="bench-baseline-source-badge"
            data-baseline-source={baselineSource}
          >
            {provenanceCopy?.badge}
          </span>
          <span class="diff-pill" data-testid="bench-staged-count">
            {stagedDiffs.length} staged
          </span>
        </div>
      {/if}
    </div>

    <div
      id="bench-tuning-body"
      class="tuning-body"
      data-testid="bench-tuning-body"
      hidden={!tuningRackOpen}
    >
      {#if commandableVehicle && activeDraft && baseline && provenanceCopy}
        <div
          class="provenance-banner source-{baselineSource}"
          data-testid="bench-provenance-banner"
          data-baseline-source={baselineSource}
        >
          <p
            class="provenance-headline"
            data-testid="bench-provenance-headline"
            title={formatBenchEndpointTooltip(
              provenanceCopy.headline,
              commandableEndpoint,
            )}
          >
            {provenanceCopy.headline}
          </p>
          <p class="provenance-subline" data-testid="bench-local-draft-notice">
            {provenanceCopy.localStagingNotice}
          </p>
        </div>

        <div class="dial-row">
          {#each dialSpecs as spec (spec.key)}
            {@const val = activeDraft[spec.key] ?? spec.min}
            {@const baseVal = baseline[spec.key] ?? spec.min}
            {@const isModified = Math.abs(val - baseVal) > 1e-9}
            {@const progress = computeDialProgress(spec, val)}
            {@const inputError = resolveNumericInputError(spec.key)}
            {@const errorId = paramInputErrorId(spec.key)}
            <div class="dial-card" data-param-key={spec.key}>
              <svg viewBox="0 0 64 46" class="dial-svg" aria-hidden="true">
                <path
                  d="M 10 40 A 24 24 0 1 1 54 40"
                  fill="none"
                  stroke="var(--ui-border-subtle, #243248)"
                  stroke-width="6"
                  stroke-linecap="round"
                />
                <path
                  d="M 10 40 A 24 24 0 1 1 54 40"
                  fill="none"
                  stroke="var(--ui-interactive-primary, #3b82f6)"
                  stroke-width="6"
                  stroke-linecap="round"
                  pathLength="100"
                  stroke-dasharray="{Math.round(progress * 100)} 100"
                />
              </svg>
              <span class="param-label">{spec.label}</span>
              <strong class="param-readout">
                {`${formatTuningNumber(spec, val)} ${spec.unit}`}
                {#if isModified}
                  <em class="delta-tag">
                    {`(base ${formatTuningNumber(spec, baseVal)})`}
                  </em>
                {/if}
              </strong>
              <span class="param-meta" data-testid="bench-param-meta">
                {`Baseline ${formatTuningNumber(spec, baseVal)} ${spec.unit} · ${formatTuningBounds(spec)}`}
              </span>
              <div class="numeric-entry-row">
                <input
                  type="number"
                  class="numeric-input"
                  class:invalid={inputError !== null}
                  min={spec.min}
                  max={spec.max}
                  step={spec.step}
                  inputmode="decimal"
                  value={resolveNumericInputText(spec, val)}
                  aria-label="{spec.label} exact value ({spec.unit})"
                  aria-invalid={inputError !== null ? "true" : undefined}
                  aria-describedby={inputError !== null ? errorId : undefined}
                  oninput={(ev) =>
                    handleNumericInput(
                      spec,
                      (ev.currentTarget as HTMLInputElement).value,
                    )}
                  onblur={() => handleNumericBlur(spec)}
                  onkeydown={(ev) => handleNumericKeyDown(spec, ev)}
                />
                <span class="unit-suffix" aria-hidden="true">{spec.unit}</span>
              </div>
              <input
                type="range"
                min={spec.min}
                max={spec.max}
                step={spec.step}
                value={val}
                aria-label="{spec.label} slider"
                oninput={(ev) =>
                  handleSliderInput(
                    spec.key,
                    Number((ev.currentTarget as HTMLInputElement).value),
                  )}
              />
              {#if inputError}
                <p
                  id={errorId}
                  class="param-validation-error"
                  data-testid="bench-param-error"
                  role="alert"
                >
                  {inputError}
                </p>
              {/if}
            </div>
          {/each}
        </div>

        <div class="slider-list">
          {#each sliderSpecs as spec (spec.key)}
            {@const val = activeDraft[spec.key] ?? spec.min}
            {@const baseVal = baseline[spec.key] ?? spec.min}
            {@const isModified = Math.abs(val - baseVal) > 1e-9}
            {@const inputError = resolveNumericInputError(spec.key)}
            {@const errorId = paramInputErrorId(spec.key)}
            <div class="slider-row" data-param-key={spec.key}>
              <div class="slider-head">
                <span class="slider-title-group">
                  <span class="param-label">{spec.label}</span>
                  <span class="param-meta" data-testid="bench-param-meta">
                    {`Baseline ${formatTuningNumber(spec, baseVal)} ${spec.unit} · ${formatTuningBounds(spec)}`}
                  </span>
                </span>
                <div class="slider-value-controls">
                  <strong class="param-readout">
                    {`${formatTuningNumber(spec, val)} ${spec.unit}`}
                    {#if isModified}
                      <em class="delta-tag">
                        {`(base ${formatTuningNumber(spec, baseVal)})`}
                      </em>
                    {/if}
                  </strong>
                  <div class="numeric-entry-row">
                    <input
                      type="number"
                      class="numeric-input"
                      class:invalid={inputError !== null}
                      min={spec.min}
                      max={spec.max}
                      step={spec.step}
                      inputmode="decimal"
                      value={resolveNumericInputText(spec, val)}
                      aria-label="{spec.label} exact value ({spec.unit})"
                      aria-invalid={inputError !== null ? "true" : undefined}
                      aria-describedby={inputError !== null
                        ? errorId
                        : undefined}
                      oninput={(ev) =>
                        handleNumericInput(
                          spec,
                          (ev.currentTarget as HTMLInputElement).value,
                        )}
                      onblur={() => handleNumericBlur(spec)}
                      onkeydown={(ev) => handleNumericKeyDown(spec, ev)}
                    />
                    <span class="unit-suffix" aria-hidden="true"
                      >{spec.unit}</span
                    >
                  </div>
                </div>
              </div>
              <input
                type="range"
                min={spec.min}
                max={spec.max}
                step={spec.step}
                value={val}
                aria-label="{spec.label} slider"
                oninput={(ev) =>
                  handleSliderInput(
                    spec.key,
                    Number((ev.currentTarget as HTMLInputElement).value),
                  )}
              />
              {#if inputError}
                <p
                  id={errorId}
                  class="param-validation-error"
                  data-testid="bench-param-error"
                  role="alert"
                >
                  {inputError}
                </p>
              {/if}
            </div>
          {/each}
        </div>

        <div
          class="change-summary"
          data-testid="bench-change-summary"
          data-target-sysid={commandableVehicle.sysid}
        >
          <div class="summary-head">
            <strong
              title={formatBenchEndpointTooltip(
                `Local Draft Summary · Target ${commandableTargetTag} (${commandableVehicle.domain})`,
                commandableEndpoint,
              )}
            >
              Local Draft Summary · Target {commandableTargetTag} ({commandableVehicle.domain})
            </strong>
            <span class="muted">
              {baselineSource === "vehicle-reported"
                ? "vs. vehicle-reported baseline"
                : `vs. sample ${commandableVehicle.domain} defaults`}
            </span>
          </div>
          {#if stagedDiffs.length === 0}
            <p
              class="summary-empty"
              data-testid="bench-change-summary-empty"
              title={formatBenchEndpointTooltip(
                `No local parameter changes staged for ${commandableTargetTag}.`,
                commandableEndpoint,
              )}
            >
              No local parameter changes staged for {commandableTargetTag}.
            </p>
          {:else}
            <ul
              class="summary-diff-list"
              data-testid="bench-change-summary-list"
            >
              {#each stagedDiffs as diff (diff.key)}
                <li class="summary-diff-item" data-diff-key={diff.key}>
                  <span class="diff-item-label">{diff.label}</span>
                  <span class="diff-item-values">
                    {`${formatTuningNumber(diff, diff.baseline)} → `}<strong>
                      {formatTuningNumber(diff, diff.staged)}
                    </strong>{` ${diff.unit} `}<em class="delta-tag">
                      {`(${formatSignedTuningDelta(diff, diff.delta)} ${diff.unit})`}
                    </em>
                  </span>
                  <span class="diff-item-bounds">
                    {`[${formatTuningNumber(diff, diff.min)}–${formatTuningNumber(diff, diff.max)} ${diff.unit}, step ${formatTuningNumber(diff, diff.step)}]`}
                  </span>
                </li>
              {/each}
            </ul>
          {/if}
        </div>

        <div class="tuning-footer">
          <button
            type="button"
            class="secondary-btn"
            data-testid="bench-tuning-revert"
            disabled={stagedDiffs.length === 0 && numericDraftByKey.size === 0}
            onclick={handleRevert}
          >
            Revert Draft
          </button>
          <button
            type="button"
            class="primary-btn"
            data-testid="bench-tuning-apply"
            disabled
            aria-describedby="bench-apply-unavailable-note"
          >
            Apply to Vehicle (Unavailable)
          </button>
        </div>
        <p
          id="bench-apply-unavailable-note"
          class="seam-note"
          data-testid="bench-apply-unavailable-note"
        >
          {provenanceCopy.unavailableApplyNotice}
        </p>
      {:else}
        <p
          class="withheld-note"
          data-testid="bench-tuning-withheld"
          title={formatBenchEndpointTooltip(
            withheldExplanation,
            withheldEndpoint,
          )}
        >
          {withheldExplanation}
        </p>
        {#if dormantDraft}
          <div
            class="dormant-draft-box"
            data-testid="bench-dormant-draft"
            title={formatBenchEndpointTooltip(
              dormantTargetTag,
              dormantEndpoint,
            )}
          >
            <span>
              Dormant local draft retained for {dormantTargetTag} ({dormantDraft
                .diffs.length} staged vs. {dormantDraft.baselineSource ===
              "vehicle-reported"
                ? "vehicle-reported baseline"
                : `sample ${dormantDraft.domain} defaults`}) while entity is
              non-commandable.
            </span>
            <button
              type="button"
              class="secondary-btn"
              data-testid="bench-dormant-revert"
              onclick={() => draftStore.revertVehicle(dormantDraft.entityId)}
            >
              Revert Draft
            </button>
          </div>
        {/if}
      {/if}
    </div>
  </section>
</div>

<style>
  .bench-stage {
    flex: 1;
    display: flex;
    flex-direction: column;
    gap: 8px;
    min-height: 480px;
    font-family: var(--ui-font-sans);
    font-size: var(--ui-type-meta, 12px);
  }

  .bench-health-bar,
  .scope-panel,
  .tuning-panel,
  .event-console {
    padding: 10px;
    background: var(--ui-surface-secondary, #101726);
    border: 1px solid var(--ui-border-subtle, #243248);
    border-radius: 6px;
  }

  .bench-health-bar {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 10px;
  }

  .bar-title {
    font-size: var(--ui-type-body, 13px);
    font-weight: 700;
    color: var(--ui-text-primary, #f1f5f9);
  }

  .bar-muted,
  .muted {
    margin: 0;
    color: var(--ui-text-muted, #94a3b8);
  }

  .scope-target {
    font-family: var(--ui-font-mono);
    font-variant-numeric: tabular-nums;
  }

  .seam-note {
    margin: 0;
    color: var(--ui-text-secondary, #cbd5e1);
    line-height: 1.4;
  }

  .chip-row {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
  }

  .diag-chip {
    display: inline-flex;
    gap: 4px;
    padding: 2px 8px;
    border-radius: 999px;
    background: var(--ui-surface-inset, #0b111e);
    border: 1px solid var(--ui-border-subtle, #243248);
  }

  .diag-chip strong {
    font-family: var(--ui-font-mono);
    font-variant-numeric: tabular-nums;
  }

  .diag-chip.severity-error {
    color: var(--status-error-text, #fca5a5);
    background: var(--status-error-bg, rgba(239, 68, 68, 0.16));
    border-color: var(--status-error, #ef4444);
  }

  .diag-chip.severity-warning {
    color: var(--status-warning-text, #fbbf24);
    background: var(--status-warning-bg, rgba(245, 158, 11, 0.16));
    border-color: var(--status-warning, #f59e0b);
  }

  .diag-chip.severity-nominal {
    color: var(--ui-text-secondary, #cbd5e1);
  }

  .scope-panel,
  .tuning-panel {
    display: flex;
    flex-direction: column;
    gap: 8px;
    min-width: 0;
  }

  .tuning-body {
    display: flex;
    flex-direction: column;
    gap: 8px;
    min-width: 0;
  }

  .tuning-body[hidden] {
    display: none;
  }

  .tuning-disclosure-btn {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    padding: 4px 10px;
    border-radius: 5px;
    border: 1px solid var(--ui-border-strong, #475569);
    background: var(--ui-surface-elevated, #172033);
    color: var(--ui-text-primary, #f1f5f9);
    font: inherit;
    font-size: var(--ui-type-body, 13px);
    font-weight: 700;
    cursor: pointer;
  }

  .disclosure-state {
    font-size: var(--ui-type-meta, 12px);
    font-weight: 600;
    color: var(--ui-text-secondary, #cbd5e1);
  }

  .panel-head {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
  }

  .panel-head > strong {
    font-size: var(--ui-type-body, 13px);
    color: var(--ui-text-primary, #f1f5f9);
  }

  .panel-head-pills {
    display: inline-flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 6px;
  }

  .scope-canvas {
    flex: 1;
    width: 100%;
    min-height: 300px;
    border-radius: 4px;
    background: var(--ui-surface-inset, #0b111e);
  }

  .provenance-pill,
  .diff-pill {
    padding: 2px 8px;
    border-radius: 999px;
    font-size: var(--ui-type-meta, 12px);
  }

  .provenance-pill {
    border: 1px solid var(--status-info, #38bdf8);
    background: var(--status-info-bg, rgba(56, 189, 248, 0.16));
    color: var(--status-info-text, #7dd3fc);
    font-weight: 700;
  }

  .provenance-pill.source-vehicle-reported {
    border-color: var(--skg-node-generic, #c4b5fd);
    background: var(--ui-surface-inset, #0b111e);
    color: var(--skg-node-generic, #c4b5fd);
  }

  .diff-pill {
    border: 1px solid var(--ui-border-subtle, #243248);
    background: var(--ui-surface-inset, #0b111e);
    color: var(--ui-text-primary, #f1f5f9);
    font-family: var(--ui-font-mono);
    font-variant-numeric: tabular-nums;
  }

  .provenance-banner {
    display: flex;
    flex-direction: column;
    gap: 4px;
    padding: 8px 10px;
    border-radius: 5px;
    border: 1px solid var(--status-info, #38bdf8);
    background: var(--ui-surface-inset, #0b111e);
  }

  .provenance-banner.source-vehicle-reported {
    border-color: var(--skg-node-generic, #c4b5fd);
  }

  .provenance-headline {
    margin: 0;
    color: var(--ui-text-primary, #f1f5f9);
    font-weight: 700;
    line-height: 1.35;
  }

  .provenance-subline {
    margin: 0;
    color: var(--ui-text-secondary, #cbd5e1);
    line-height: 1.35;
  }

  .dial-row {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(170px, 1fr));
    gap: 8px;
  }

  .dial-card {
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 4px;
    padding: 8px 6px;
    border-radius: 5px;
    background: var(--ui-surface-elevated, #172033);
    text-align: center;
    min-width: 0;
  }

  .dial-svg {
    width: 52px;
    height: 36px;
  }

  .param-label {
    font-size: var(--ui-type-meta, 12px);
    font-weight: 600;
    color: var(--ui-text-secondary, #cbd5e1);
  }

  .param-readout {
    font-family: var(--ui-font-mono);
    font-size: var(--ui-type-meta, 12px);
    color: var(--ui-text-primary, #f1f5f9);
    font-variant-numeric: tabular-nums;
  }

  .param-meta {
    font-family: var(--ui-font-mono);
    font-size: var(--ui-type-meta, 12px);
    color: var(--ui-text-muted, #94a3b8);
    line-height: 1.3;
    font-variant-numeric: tabular-nums;
  }

  .numeric-entry-row {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    max-width: 100%;
  }

  .numeric-input {
    width: 78px;
    min-width: 0;
    padding: 3px 5px;
    border-radius: 4px;
    border: 1px solid var(--ui-border-strong, #475569);
    background: var(--ui-surface-inset, #0b111e);
    color: var(--ui-text-primary, #f1f5f9);
    font-family: var(--ui-font-mono);
    font-size: var(--ui-type-meta, 12px);
    font-variant-numeric: tabular-nums;
  }

  .numeric-input.invalid {
    border-color: var(--status-warning, #f59e0b);
    background: var(--status-warning-bg, rgba(245, 158, 11, 0.16));
  }

  .unit-suffix {
    font-family: var(--ui-font-mono);
    font-size: var(--ui-type-meta, 12px);
    color: var(--ui-text-secondary, #cbd5e1);
    white-space: nowrap;
  }

  .dial-card input[type="range"],
  .slider-row input[type="range"] {
    width: 100%;
    accent-color: var(--ui-interactive-primary, #3b82f6);
  }

  .slider-list {
    display: flex;
    flex-direction: column;
    gap: 8px;
  }

  .slider-row {
    display: flex;
    flex-direction: column;
    gap: 4px;
    padding: 6px 8px;
    border-radius: 5px;
    background: var(--ui-surface-elevated, #172033);
  }

  .slider-head {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 6px;
  }

  .slider-title-group {
    display: flex;
    flex-direction: column;
    gap: 2px;
    min-width: 0;
  }

  .slider-value-controls {
    display: inline-flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 8px;
  }

  .param-validation-error {
    margin: 2px 0 0;
    color: var(--status-warning-text, #fbbf24);
    font-size: var(--ui-type-meta, 12px);
    line-height: 1.3;
    text-align: left;
  }

  .delta-tag {
    font-style: normal;
    font-family: var(--ui-font-mono);
    color: var(--status-info-text, #7dd3fc);
    font-size: var(--ui-type-meta, 12px);
  }

  .change-summary {
    display: flex;
    flex-direction: column;
    gap: 6px;
    padding: 8px 10px;
    border-radius: 5px;
    border: 1px solid var(--ui-border-subtle, #243248);
    background: var(--ui-surface-inset, #0b111e);
  }

  .summary-head {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 6px;
    font-size: var(--ui-type-meta, 12px);
  }

  .summary-empty {
    margin: 0;
    color: var(--ui-text-muted, #94a3b8);
  }

  .summary-diff-list {
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-direction: column;
    gap: 4px;
  }

  .summary-diff-item {
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    justify-content: space-between;
    gap: 6px;
    padding: 4px 6px;
    border-radius: 4px;
    background: var(--ui-surface-elevated, #172033);
    font-variant-numeric: tabular-nums;
  }

  .diff-item-label {
    color: var(--ui-text-secondary, #cbd5e1);
    font-weight: 600;
  }

  .diff-item-values {
    font-family: var(--ui-font-mono);
    color: var(--ui-text-primary, #f1f5f9);
  }

  .diff-item-bounds {
    font-family: var(--ui-font-mono);
    font-size: var(--ui-type-meta, 12px);
    color: var(--ui-text-muted, #94a3b8);
  }

  .tuning-footer {
    display: flex;
    flex-wrap: wrap;
    justify-content: flex-end;
    gap: 8px;
  }

  .secondary-btn,
  .primary-btn {
    padding: 5px 10px;
    border-radius: 5px;
    font: inherit;
    font-size: var(--ui-type-meta, 12px);
    font-weight: 600;
    cursor: pointer;
  }

  .secondary-btn {
    border: 1px solid var(--ui-border-strong, #475569);
    background: var(--ui-surface-elevated, #172033);
    color: var(--ui-text-primary, #f1f5f9);
  }

  .primary-btn {
    border: 1px solid var(--ui-border-interactive, #3b82f6);
    background: var(--ui-interactive-bg, rgba(59, 130, 246, 0.22));
    color: var(--ui-text-primary, #f1f5f9);
    font-weight: 700;
  }

  .secondary-btn:disabled,
  .primary-btn:disabled {
    opacity: 0.45;
    cursor: not-allowed;
  }

  .withheld-note {
    margin: 0;
    padding: 10px;
    border-radius: 5px;
    background: var(--ui-surface-elevated, #172033);
    color: var(--ui-text-secondary, #cbd5e1);
  }

  .dormant-draft-box {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 8px 10px;
    border-radius: 5px;
    border: 1px solid var(--status-info, #38bdf8);
    background: var(--status-info-bg, rgba(56, 189, 248, 0.16));
    color: var(--ui-text-primary, #f1f5f9);
  }

  .console-list {
    list-style: none;
    margin: 8px 0 0;
    padding: 0;
    max-height: 160px;
    overflow-y: auto;
    display: flex;
    flex-direction: column;
    gap: 4px;
  }

  .console-line {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
    padding: 4px 6px;
    border-radius: 4px;
    background: var(--ui-surface-elevated, #172033);
  }

  .event-btn {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
    width: 100%;
    padding: 2px 0;
    border: none;
    background: transparent;
    color: inherit;
    font: inherit;
    text-align: left;
    cursor: pointer;
  }

  .console-tag {
    font-family: var(--ui-font-mono);
    color: var(--status-info-text, #7dd3fc);
    font-weight: 600;
  }
</style>
