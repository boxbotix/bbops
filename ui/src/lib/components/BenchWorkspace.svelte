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
  ): void {
    ctx.fillStyle = "#0b111e";
    ctx.fillRect(x, y, width, height);
    ctx.strokeStyle = "#1e293b";
    ctx.lineWidth = 1;
    ctx.strokeRect(x + 0.5, y + 0.5, width - 1, height - 1);

    ctx.fillStyle = "#94a3b8";
    ctx.font = "10px ui-monospace, SFMono-Regular, Menlo, monospace";
    ctx.fillText(title, x + 8, y + 14);

    if (samples.length === 0) {
      ctx.fillStyle = "#64748b";
      ctx.fillText(
        "Awaiting 20 Hz WS #1 telemetry samples…",
        x + 8,
        y + height * 0.55,
      );
      return;
    }

    let legendX = x + width - 8;
    ctx.textAlign = "right";
    for (let idx = series.length - 1; idx >= 0; idx -= 1) {
      const line = series[idx];
      if (!line) continue;
      const latest = line.pick(samples[samples.length - 1]!);
      const tag =
        latest !== null
          ? `${line.label}:${latest.toFixed(1)}`
          : `${line.label}:--`;
      ctx.fillStyle = line.color;
      ctx.fillText(tag, legendX, y + 14);
      legendX -= ctx.measureText(tag).width + 10;
    }
    ctx.textAlign = "left";

    let measuredCount = 0;
    let minVal = symmetricZero ? -1 : 0;
    let maxVal = 1;
    for (const sample of samples) {
      for (const line of series) {
        const v = line.pick(sample);
        if (v === null) continue;
        if (measuredCount === 0 && !symmetricZero) {
          minVal = v;
          maxVal = v;
        } else {
          if (v < minVal) minVal = v;
          if (v > maxVal) maxVal = v;
        }
        measuredCount += 1;
      }
    }

    if (measuredCount === 0) {
      ctx.fillStyle = "#64748b";
      ctx.fillText("No measured samples in window", x + 8, y + height * 0.55);
      return;
    }

    if (symmetricZero) {
      const bound = Math.max(Math.abs(minVal), Math.abs(maxVal), 1);
      minVal = -bound;
      maxVal = bound;
    } else {
      minVal = Math.min(0, minVal);
      if (maxVal - minVal < 1e-3) {
        maxVal = minVal + 1;
      }
    }

    const plotTop = y + 22;
    const plotHeight = Math.max(16, height - 30);
    const span = maxVal - minVal;

    if (symmetricZero) {
      const zeroY = plotTop + plotHeight * 0.5;
      ctx.strokeStyle = "rgba(148, 163, 184, 0.2)";
      ctx.beginPath();
      ctx.moveTo(x + 4, zeroY);
      ctx.lineTo(x + width - 4, zeroY);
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
      for (let i = 0; i < samples.length; i += 1) {
        const sample = samples[i]!;
        const v = line.pick(sample);
        if (v === null) {
          if (runLength === 1) {
            ctx.fillRect(lastPx - 1.5, lastPy - 1.5, 3, 3);
          }
          runLength = 0;
          continue;
        }
        const px =
          samples.length === 1
            ? x + width * 0.5
            : x + 6 + (i / (samples.length - 1)) * (width - 12);
        const norm = (v - minVal) / span;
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
          ctx.fillStyle = "#090d16";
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
            "CH1 · BODY ANGULAR RATES (deg/s)",
            samples,
            [
              { label: "p", color: "#38bdf8", pick: (s) => s.rollRateDegS },
              { label: "q", color: "#a78bfa", pick: (s) => s.pitchRateDegS },
              { label: "r", color: "#22d3ee", pick: (s) => s.yawRateDegS },
            ],
            true,
          );

          drawTraceBand(
            ctx,
            0,
            bandHeight + gap,
            cssWidth,
            bandHeight,
            "CH2 · GROUNDSPEED & CLIMB (m/s)",
            samples,
            [
              { label: "GS", color: "#60a5fa", pick: (s) => s.groundspeedMps },
              { label: "VS", color: "#c084fc", pick: (s) => s.climbRateMps },
            ],
            true,
          );

          drawTraceBand(
            ctx,
            0,
            (bandHeight + gap) * 2,
            cssWidth,
            cssHeight - (bandHeight + gap) * 2,
            "CH3 · 0xB1 MCU LOOP & TRUNK RTT (us)",
            samples,
            [
              { label: "loop_dt", color: "#38bdf8", pick: (s) => s.loopDtUs },
              { label: "rtt", color: "#818cf8", pick: (s) => s.rttUs },
            ],
            false,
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
    aria-label="0xB1 MCU and companion trunk timing diagnostics"
  >
    <span class="bar-title">0xB1 MCU &amp; TRUNK DIAGNOSTICS</span>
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
        {poisonedTargetTag} is POISONED — 0xB1 MCU diagnostics failed to decode.
      </span>
    {:else if contactSummary}
      <span class="bar-muted" data-testid="bench-contact-notice">
        External COP contact selected ({contactSummary.title}) — source: {contactSummary.source}
        · observed: {contactSummary.observedAt} · received: {contactSummary.receivedAt}
        · expires: {contactSummary.expiresAt} · uncertainty: {contactSummary.uncertaintyLabel}
        — 0xB1 MCU diagnostics apply only to ownship UXS vehicles.
      </span>
    {:else if selectedEntity && selectedEntity.kind === "generic"}
      <span class="bar-muted" data-testid="bench-nonvehicle-notice">
        Selected entity ({selectedEntity.title ?? selectedEntity.id}) is not an
        ownship UXS vehicle — 0xB1 MCU diagnostics are unavailable.
      </span>
    {:else if viewportStore.selectedEntityId}
      <span class="bar-muted" data-testid="bench-unavailable-notice">
        Entity {viewportStore.selectedEntityId} is unavailable in live Fleet data
        — 0xB1 MCU diagnostics are withheld.
      </span>
    {:else}
      <span class="bar-muted">
        Select an ownship UXS vehicle to inspect 0xB1 MCU loop timing and trunk
        CRC counters.
      </span>
    {/if}
  </section>

  <div class="bench-main-grid">
    <section
      class="scope-panel"
      aria-label="20 Hz telemetry stripchart oscilloscope"
    >
      <div class="panel-head">
        <strong>20 HZ TELEMETRY OSCILLOSCOPE (15 S RING · 300 SAMPLES)</strong>
        <span
          class="muted"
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
            STANDBY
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
      class="tuning-panel"
      data-testid="bench-tuning-rack"
      aria-label="Offline parameter staging rack"
    >
      <div class="panel-head">
        <strong>LOCAL PARAMETER STAGING</strong>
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
                  stroke="#1e293b"
                  stroke-width="6"
                  stroke-linecap="round"
                />
                <path
                  d="M 10 40 A 24 24 0 1 1 54 40"
                  fill="none"
                  stroke="#38bdf8"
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
                `LOCAL DRAFT SUMMARY · TARGET ${commandableTargetTag} (${commandableVehicle.domain})`,
                commandableEndpoint,
              )}
            >
              LOCAL DRAFT SUMMARY · TARGET {commandableTargetTag} ({commandableVehicle.domain})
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
    </section>
  </div>

  <section
    class="event-console"
    data-testid="bench-event-console"
    aria-label="Lane 3 transition and STATUSTEXT console"
  >
    <div class="panel-head">
      <strong
        >LANE 3 TRANSITION &amp; STATUSTEXT CONSOLE ({eventRows.length})</strong
      >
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
      <p class="muted">No Lane 3 transition or STATUSTEXT frames received.</p>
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
</div>

<style>
  .bench-stage {
    flex: 1;
    display: flex;
    flex-direction: column;
    gap: 8px;
    min-height: 480px;
    font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
    font-size: 11px;
  }

  .bench-health-bar,
  .scope-panel,
  .tuning-panel,
  .event-console {
    padding: 10px;
    background: var(--ui-surface-secondary, #101726);
    border: 1px solid var(--ui-border-subtle, #1e293b);
    border-radius: 6px;
  }

  .bench-health-bar {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 10px;
  }

  .bar-title {
    font-size: 10px;
    font-weight: 700;
    letter-spacing: 0.05em;
    color: var(--ui-text-secondary, #94a3b8);
  }

  .bar-muted,
  .muted {
    margin: 0;
    color: var(--ui-text-muted, #64748b);
  }

  .seam-note {
    margin: 0;
    color: var(--ui-text-secondary, #94a3b8);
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
    padding: 2px 7px;
    border-radius: 4px;
    border: 1px solid var(--ui-border-strong, #334155);
  }

  .diag-chip.severity-error {
    color: var(--status-error, #ef4444);
    background: var(--status-error-bg, rgba(239, 68, 68, 0.16));
    border-color: var(--status-error, #ef4444);
  }

  .diag-chip.severity-warning {
    color: var(--status-warning, #f59e0b);
    background: var(--status-warning-bg, rgba(245, 158, 11, 0.16));
    border-color: var(--status-warning, #f59e0b);
  }

  .diag-chip.severity-nominal {
    color: var(--ui-text-secondary, #94a3b8);
  }

  .bench-main-grid {
    flex: 1;
    display: grid;
    grid-template-columns: minmax(0, 1.35fr) minmax(340px, 1fr);
    gap: 8px;
    min-height: 340px;
  }

  .scope-panel,
  .tuning-panel {
    display: flex;
    flex-direction: column;
    gap: 8px;
    min-width: 0;
  }

  .panel-head {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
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
    background: #090d16;
  }

  .provenance-pill,
  .diff-pill {
    padding: 2px 7px;
    border-radius: 999px;
    font-size: 10px;
  }

  .provenance-pill {
    border: 1px solid rgba(56, 189, 248, 0.45);
    background: rgba(56, 189, 248, 0.12);
    color: #e0f2fe;
    font-weight: 700;
  }

  .provenance-pill.source-vehicle-reported {
    border-color: rgba(167, 139, 250, 0.5);
    background: rgba(167, 139, 250, 0.14);
    color: #ede9fe;
  }

  .diff-pill {
    border: 1px solid var(--ui-border-interactive, #3b82f6);
    color: var(--ui-text-primary, #e2e8f0);
  }

  .provenance-banner {
    display: flex;
    flex-direction: column;
    gap: 4px;
    padding: 8px 10px;
    border-radius: 5px;
    border: 1px solid rgba(56, 189, 248, 0.35);
    background: rgba(15, 23, 42, 0.85);
  }

  .provenance-banner.source-vehicle-reported {
    border-color: rgba(167, 139, 250, 0.4);
  }

  .provenance-headline {
    margin: 0;
    color: var(--ui-text-primary, #e2e8f0);
    font-weight: 700;
    line-height: 1.35;
  }

  .provenance-subline {
    margin: 0;
    color: var(--ui-text-secondary, #94a3b8);
    line-height: 1.35;
  }

  .dial-row {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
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
    font-size: 10px;
    font-weight: 600;
    color: var(--ui-text-secondary, #94a3b8);
  }

  .param-readout {
    font-size: 11px;
    color: var(--ui-text-primary, #e2e8f0);
    font-variant-numeric: tabular-nums;
  }

  .param-meta {
    font-size: 9.5px;
    color: var(--ui-text-muted, #64748b);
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
    width: 72px;
    min-width: 0;
    padding: 3px 5px;
    border-radius: 4px;
    border: 1px solid var(--ui-border-strong, #334155);
    background: #0b111e;
    color: var(--ui-text-primary, #e2e8f0);
    font: inherit;
    font-size: 10.5px;
    font-variant-numeric: tabular-nums;
  }

  .numeric-input.invalid {
    border-color: var(--status-warning, #f59e0b);
    background: rgba(245, 158, 11, 0.1);
  }

  .unit-suffix {
    font-size: 10px;
    color: var(--ui-text-secondary, #94a3b8);
    white-space: nowrap;
  }

  .dial-card input[type="range"],
  .slider-row input[type="range"] {
    width: 100%;
    accent-color: #38bdf8;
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
    color: var(--status-warning, #fbbf24);
    font-size: 10px;
    line-height: 1.3;
    text-align: left;
  }

  .delta-tag {
    font-style: normal;
    color: #38bdf8;
    font-size: 10px;
  }

  .change-summary {
    display: flex;
    flex-direction: column;
    gap: 6px;
    padding: 8px 10px;
    border-radius: 5px;
    border: 1px solid var(--ui-border-subtle, #1e293b);
    background: #0b111e;
  }

  .summary-head {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 6px;
    font-size: 10px;
  }

  .summary-empty {
    margin: 0;
    color: var(--ui-text-muted, #64748b);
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
    color: var(--ui-text-secondary, #94a3b8);
    font-weight: 600;
  }

  .diff-item-values {
    color: var(--ui-text-primary, #e2e8f0);
  }

  .diff-item-bounds {
    font-size: 9.5px;
    color: var(--ui-text-muted, #64748b);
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
    border-radius: 4px;
    font: inherit;
    font-size: 11px;
    cursor: pointer;
  }

  .secondary-btn {
    border: 1px solid var(--ui-border-strong, #334155);
    background: var(--ui-surface-elevated, #172033);
    color: var(--ui-text-secondary, #94a3b8);
  }

  .primary-btn {
    border: 1px solid var(--ui-border-interactive, #3b82f6);
    background: rgba(59, 130, 246, 0.2);
    color: var(--ui-text-primary, #e2e8f0);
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
    color: var(--ui-text-secondary, #94a3b8);
  }

  .dormant-draft-box {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 8px 10px;
    border-radius: 5px;
    border: 1px solid rgba(56, 189, 248, 0.35);
    background: rgba(56, 189, 248, 0.08);
    color: var(--ui-text-primary, #e2e8f0);
  }

  .console-list {
    list-style: none;
    margin: 8px 0 0;
    padding: 0;
    max-height: 140px;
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
    padding: 0;
    border: none;
    background: transparent;
    color: inherit;
    font: inherit;
    text-align: left;
    cursor: pointer;
  }

  .console-tag {
    color: #38bdf8;
    font-weight: 600;
  }

  @media (max-width: 980px) {
    .bench-main-grid {
      grid-template-columns: 1fr;
    }
  }
</style>
