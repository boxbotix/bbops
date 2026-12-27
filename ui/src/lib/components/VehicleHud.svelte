<!--
  SPDX-License-Identifier: MIT
  Copyright (c) 2026 boxbotix
-->
<script lang="ts">
  import { onMount } from "svelte";
  import {
    type ResolvedVehiclePose,
    type VehicleCollisionIndex,
    type VehicleHudReadoutView,
    formatHudVehicleLabel,
    formatLinkTierBadge,
    formatVehicleHudReadouts,
    overlayLatestTelemetryTransition,
    quaternionToEulerDeg,
    resolveLiveVehiclePose,
    resolveVehicleEndpoint,
    shouldRefreshHudReadout,
  } from "$lib/hud/view-model";
  import type { VehicleEntityState } from "$lib/stores/skg.svelte";
  import type { TelemetryStore } from "$lib/stores/telemetry.svelte";
  import { telemetryLookupKey } from "$lib/uxs";
  import {
    type UiTheme,
    resolveCanvasThemePalette,
  } from "$lib/viewport/theme-palette";
  import type { WsConnectionStatus } from "$lib/stores/ws-client";

  interface Props {
    telemetryStore: TelemetryStore;
    vehicle: VehicleEntityState | null;
    collisionIndex?: VehicleCollisionIndex | null;
    skgStatus?: WsConnectionStatus;
    theme?: UiTheme;
    now?: () => number;
  }

  let {
    telemetryStore,
    vehicle,
    collisionIndex = null,
    skgStatus,
    theme = "dark",
    now = () => Date.now(),
  }: Props = $props();

  let canvasEl: HTMLCanvasElement | undefined = $state();
  let poseSource = $state<"ws1" | "skg">("skg");
  let isStale = $state(false);
  let hasAttitude = $state(false);
  let hasHeading = $state(false);
  let hasLocalPos = $state(false);
  let readout = $state<VehicleHudReadoutView | null>(null);

  let lastReadoutEntityId: string | null = null;
  let lastReadoutDiscreteKey = "";
  let lastReadoutRefreshMs: number | null = null;

  const effectiveVehicle = $derived(
    vehicle
      ? overlayLatestTelemetryTransition(
          vehicle,
          telemetryStore.safetyEventsSnapshot?.() ?? telemetryStore.events,
          collisionIndex,
        )
      : null,
  );
  const linkBadge = $derived(
    effectiveVehicle ? formatLinkTierBadge(effectiveVehicle.linkTier) : null,
  );
  const hudTitle = $derived(
    effectiveVehicle
      ? formatHudVehicleLabel(effectiveVehicle, collisionIndex)
      : null,
  );
  const hudEndpoint = $derived(
    effectiveVehicle ? resolveVehicleEndpoint(effectiveVehicle) : null,
  );

  function isSameReadout(
    a: VehicleHudReadoutView | null,
    b: VehicleHudReadoutView,
  ): boolean {
    return (
      a !== null &&
      a.gsText === b.gsText &&
      a.vsText === b.vsText &&
      a.altText === b.altText &&
      a.attitudeLabel === b.attitudeLabel &&
      a.attitudeText === b.attitudeText &&
      a.crabText === b.crabText
    );
  }

  function syncHudState(
    currentVehicle: VehicleEntityState,
    pose: ResolvedVehiclePose,
    nowMs: number,
  ): void {
    if (poseSource !== pose.source) {
      poseSource = pose.source;
    }
    if (isStale !== pose.stale) {
      isStale = pose.stale;
    }
    if (hasAttitude !== pose.hasAttitude) {
      hasAttitude = pose.hasAttitude;
    }
    if (hasHeading !== pose.hasHeading) {
      hasHeading = pose.hasHeading;
    }
    if (hasLocalPos !== pose.hasLocalPos) {
      hasLocalPos = pose.hasLocalPos;
    }

    const discreteKey = `${currentVehicle.id}|${currentVehicle.domain}|${pose.source}|${pose.stale}|${pose.hasAttitude}|${pose.hasHeading}|${pose.hasLocalPos}`;
    const forceImmediate =
      readout === null ||
      lastReadoutEntityId !== currentVehicle.id ||
      lastReadoutDiscreteKey !== discreteKey;

    if (shouldRefreshHudReadout(lastReadoutRefreshMs, nowMs, forceImmediate)) {
      const nextReadout = formatVehicleHudReadouts(pose, currentVehicle.domain);
      if (!isSameReadout(readout, nextReadout)) {
        readout = nextReadout;
      }
      lastReadoutEntityId = currentVehicle.id;
      lastReadoutDiscreteKey = discreteKey;
      lastReadoutRefreshMs = nowMs;
    }
  }

  function resolveHudVehiclePose(
    currentVehicle: VehicleEntityState,
    nowMs: number,
  ): ResolvedVehiclePose {
    const lookupKey = telemetryLookupKey(currentVehicle);
    return resolveLiveVehiclePose(currentVehicle, {
      fast: telemetryStore.getKinematics(lookupKey),
      telemetryLink: telemetryStore.getLinkState(lookupKey),
      telemetryStatus: telemetryStore.status,
      telemetryLastDisconnectedAt: telemetryStore.lastDisconnectedAt,
      telemetryKinematicsSessionFresh:
        telemetryStore.hasCurrentSessionKinematics?.(lookupKey),
      skgStatus,
      nowMs,
    });
  }

  $effect(() => {
    if (!vehicle) {
      isStale = false;
      hasAttitude = false;
      hasHeading = false;
      hasLocalPos = false;
      poseSource = "skg";
      readout = null;
      lastReadoutEntityId = null;
      lastReadoutDiscreteKey = "";
      lastReadoutRefreshMs = null;
      return;
    }
    const nowMs = now();
    const pose = resolveHudVehiclePose(vehicle, nowMs);
    syncHudState(vehicle, pose, nowMs);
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

  function drawHorizonAndTape(
    ctx: CanvasRenderingContext2D,
    widthPx: number,
    heightPx: number,
    pose: ResolvedVehiclePose,
    activeTheme: UiTheme,
  ): void {
    const palette = resolveCanvasThemePalette(activeTheme);
    const euler = pose.hasAttitude ? quaternionToEulerDeg(pose.quat) : null;

    ctx.clearRect(0, 0, widthPx, heightPx);

    const tapeHeight = 28;
    const horizonTop = tapeHeight + 4;
    const horizonHeight = Math.max(40, heightPx - horizonTop - 8);
    const cx = widthPx * 0.5;
    const cy = horizonTop + horizonHeight * 0.5;
    const pxPerPitchDeg = 2.4;

    // 1. Clipped artificial pitch/roll horizon box (or neutral unavailable box pre-#31).
    ctx.save();
    ctx.beginPath();
    ctx.rect(8, horizonTop, widthPx - 16, horizonHeight);
    ctx.clip();

    if (euler !== null) {
      ctx.translate(cx, cy);
      ctx.rotate(-euler.rollRad);
      const pitchOffsetPx = euler.pitchDeg * pxPerPitchDeg;

      // Sky & earth halves.
      ctx.fillStyle = "#0f2744";
      ctx.fillRect(
        -widthPx,
        -heightPx * 2 + pitchOffsetPx,
        widthPx * 2,
        heightPx * 2,
      );
      ctx.fillStyle = "#2b1f16";
      ctx.fillRect(-widthPx, pitchOffsetPx, widthPx * 2, heightPx * 2);

      // Horizon line.
      ctx.strokeStyle = "#f1f5f9";
      ctx.lineWidth = 1.8;
      ctx.beginPath();
      ctx.moveTo(-widthPx, pitchOffsetPx);
      ctx.lineTo(widthPx, pitchOffsetPx);
      ctx.stroke();

      // Pitch ladder (+/-10, +/-20, +/-30 deg).
      ctx.strokeStyle = "rgba(241, 245, 249, 0.8)";
      ctx.fillStyle = "#f1f5f9";
      ctx.lineWidth = 1.2;
      ctx.font = "12px ui-monospace, SFMono-Regular, Menlo, monospace";
      for (const deg of [-30, -20, -10, 10, 20, 30]) {
        const y = pitchOffsetPx - deg * pxPerPitchDeg;
        const halfSpan = Math.abs(deg) === 10 ? 18 : 26;
        ctx.beginPath();
        ctx.moveTo(-halfSpan, y);
        ctx.lineTo(halfSpan, y);
        ctx.stroke();
        ctx.fillText(String(deg), halfSpan + 4, y + 3);
      }
    } else {
      ctx.fillStyle = palette.pfdUnavailableBg;
      ctx.fillRect(8, horizonTop, widthPx - 16, horizonHeight);
      ctx.strokeStyle = palette.borderStrong;
      ctx.lineWidth = 1;
      ctx.setLineDash([4, 4]);
      ctx.beginPath();
      ctx.moveTo(16, cy);
      ctx.lineTo(widthPx - 16, cy);
      ctx.stroke();
      ctx.setLineDash([]);
      ctx.fillStyle = palette.pfdUnavailableText;
      ctx.font = "bold 12px ui-sans-serif, system-ui, sans-serif";
      ctx.textAlign = "center";
      ctx.fillText("ATTITUDE UNAVAILABLE", cx, cy - 10);
    }
    ctx.restore();

    // Fixed reference wings at center of horizon box.
    ctx.save();
    ctx.strokeStyle = euler !== null ? "#38bdf8" : palette.borderStrong;
    ctx.lineWidth = 2.2;
    ctx.beginPath();
    ctx.moveTo(cx - 34, cy);
    ctx.lineTo(cx - 12, cy);
    ctx.lineTo(cx - 12, cy + 5);
    ctx.moveTo(cx + 34, cy);
    ctx.lineTo(cx + 12, cy);
    ctx.lineTo(cx + 12, cy + 5);
    ctx.stroke();
    if (pose.stale) {
      ctx.fillStyle = palette.pfdStalePillBg;
      ctx.fillRect(cx - 64, horizonTop + 3, 128, 16);
      ctx.fillStyle = palette.pfdStaleText;
      ctx.font = "bold 12px ui-sans-serif, system-ui, sans-serif";
      ctx.textAlign = "center";
      ctx.fillText("STALE TELEMETRY", cx, horizonTop + 15);
    }
    ctx.restore();

    // 2. Top scrolling heading tape (0..360 deg) when heading is measured; neutral unavailable banner otherwise.
    ctx.save();
    ctx.fillStyle = palette.pfdTapeBg;
    ctx.fillRect(8, 4, widthPx - 16, tapeHeight - 4);
    ctx.strokeStyle = palette.pfdTapeBorder;
    ctx.strokeRect(8, 4, widthPx - 16, tapeHeight - 4);

    ctx.beginPath();
    ctx.rect(8, 4, widthPx - 16, tapeHeight - 4);
    ctx.clip();

    const headingDeg = pose.headingDeg;
    if (pose.hasHeading) {
      const pxPerYawDeg = 2.2;
      const baseTick = Math.floor(headingDeg / 15) * 15;
      ctx.fillStyle = palette.pfdTapeText;
      ctx.strokeStyle = palette.pfdTapeTickStroke;
      ctx.font = "12px ui-monospace, SFMono-Regular, Menlo, monospace";
      ctx.textAlign = "center";

      for (let offset = -90; offset <= 90; offset += 15) {
        const rawDeg = baseTick + offset;
        const wrappedDeg = ((rawDeg % 360) + 360) % 360;
        let delta = rawDeg - headingDeg;
        if (delta > 180) delta -= 360;
        if (delta < -180) delta += 360;
        const tx = cx + delta * pxPerYawDeg;
        ctx.beginPath();
        ctx.moveTo(tx, 20);
        ctx.lineTo(tx, 26);
        ctx.stroke();

        const label =
          wrappedDeg === 0
            ? "N"
            : wrappedDeg === 90
              ? "E"
              : wrappedDeg === 180
                ? "S"
                : wrappedDeg === 270
                  ? "W"
                  : String(wrappedDeg).padStart(3, "0");
        ctx.fillText(label, tx, 16);
      }
      // Center lubber bug.
      ctx.strokeStyle = palette.pfdLubberStroke;
      ctx.beginPath();
      ctx.moveTo(cx, 4);
      ctx.lineTo(cx, 28);
      ctx.stroke();
    } else {
      ctx.fillStyle = palette.pfdUnavailableText;
      ctx.font = "bold 12px ui-sans-serif, system-ui, sans-serif";
      ctx.textAlign = "center";
      ctx.fillText("HDG UNAVAILABLE", cx, 19);
    }
    ctx.restore();
  }

  onMount(() => {
    let rafId = 0;
    const renderTick = (): void => {
      if (vehicle) {
        const nowMs = now();
        const pose = resolveHudVehiclePose(vehicle, nowMs);
        syncHudState(vehicle, pose, nowMs);
        if (canvasEl) {
          const widthPx = Math.max(220, canvasEl.clientWidth || 300);
          const heightPx = Math.max(120, canvasEl.clientHeight || 152);
          const dpr = Math.max(1, window.devicePixelRatio || 1);
          const targetW = Math.floor(widthPx * dpr);
          const targetH = Math.floor(heightPx * dpr);
          if (canvasEl.width !== targetW || canvasEl.height !== targetH) {
            canvasEl.width = targetW;
            canvasEl.height = targetH;
          }
          const ctx = get2dContext(canvasEl);
          if (ctx) {
            ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
            drawHorizonAndTape(ctx, widthPx, heightPx, pose, theme);
          }
        }
      }
      rafId = window.requestAnimationFrame(renderTick);
    };
    rafId = window.requestAnimationFrame(renderTick);
    return () => window.cancelAnimationFrame(rafId);
  });
</script>

<section
  class="hud-panel"
  data-testid="vehicle-hud"
  data-pose-source={vehicle ? poseSource : undefined}
  data-stale={vehicle ? (isStale ? "true" : "false") : undefined}
  data-attitude={vehicle
    ? hasAttitude
      ? "measured"
      : "unavailable"
    : undefined}
  data-heading={vehicle ? (hasHeading ? "measured" : "unavailable") : undefined}
  data-local-pos={vehicle
    ? hasLocalPos
      ? "measured"
      : "unavailable"
    : undefined}
>
  {#if vehicle && linkBadge}
    <header class="hud-header">
      <span
        class="hud-title"
        title={hudEndpoint && hudTitle && !hudTitle.includes(hudEndpoint)
          ? `${hudTitle} (${hudEndpoint})`
          : undefined}
      >
        {hudTitle}
      </span>
      <span class="hud-badges">
        {#if isStale}
          <span class="stale-badge" data-testid="hud-stale-badge">STALE</span>
        {/if}
        {#if !hasAttitude}
          <span class="no-att-badge" data-testid="hud-attitude-unavailable">
            NO ATT
          </span>
        {/if}
        {#if !hasHeading}
          <span class="no-att-badge" data-testid="hud-heading-unavailable">
            NO HDG
          </span>
        {/if}
        {#if !hasLocalPos}
          <span class="no-att-badge" data-testid="hud-local-pos-unavailable">
            NO POS
          </span>
        {/if}
        <span class="link-badge" data-testid="hud-link-tier">
          {linkBadge.label}
        </span>
      </span>
    </header>
    <canvas
      bind:this={canvasEl}
      class="hud-canvas"
      aria-label="Primary attitude horizon and heading tape"
    ></canvas>
    {#if readout}
      <dl class="hud-readout-strip" data-testid="hud-readout-strip">
        <div class="readout-cell" data-testid="hud-readout-gs">
          <dt>GS</dt>
          <dd>{readout.gsText}</dd>
        </div>
        <div class="readout-cell" data-testid="hud-readout-vs">
          <dt>VS</dt>
          <dd>{readout.vsText}</dd>
        </div>
        <div class="readout-cell" data-testid="hud-readout-alt">
          <dt>ALT</dt>
          <dd>{readout.altText}</dd>
        </div>
        <div
          class="readout-cell readout-cell-wide"
          data-testid="hud-readout-attitude"
        >
          <dt>{readout.attitudeLabel}</dt>
          <dd>{readout.attitudeText}</dd>
        </div>
        {#if readout.crabText !== null}
          <div
            class="readout-cell readout-cell-crab"
            data-testid="hud-readout-crab"
          >
            <dt>CRAB</dt>
            <dd>{readout.crabText}</dd>
          </div>
        {/if}
      </dl>
    {/if}
  {:else}
    <div class="hud-empty" data-testid="vehicle-hud-standby">
      Select a commandable vehicle to view live attitude horizon and link tier.
    </div>
  {/if}
</section>

<style>
  .hud-panel {
    display: flex;
    flex-direction: column;
    background: var(--ui-surface-secondary, #101726);
    border: 1px solid var(--ui-border-subtle, #243248);
    border-radius: 6px;
    padding: 8px;
    min-height: 244px;
    font-family: var(--ui-font-sans);
  }

  .hud-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 6px;
    margin-bottom: 6px;
    font-size: var(--ui-type-body, 13px);
  }

  .hud-title {
    font-family: var(--ui-font-mono);
    font-variant-numeric: tabular-nums;
    font-weight: 700;
    color: var(--ui-text-primary, #f1f5f9);
  }

  .hud-badges {
    display: inline-flex;
    align-items: center;
    gap: 4px;
  }

  .stale-badge {
    padding: 2px 6px;
    border-radius: 999px;
    background: var(--status-warning-bg, rgba(245, 158, 11, 0.16));
    color: var(--status-warning-text, #fbbf24);
    border: 1px solid var(--status-warning, #f59e0b);
    font-size: var(--ui-type-meta, 12px);
    font-weight: 700;
    cursor: default;
  }

  .no-att-badge {
    padding: 2px 6px;
    border-radius: 999px;
    background: var(--ui-surface-inset, #0b111e);
    color: var(--ui-text-secondary, #cbd5e1);
    border: 1px solid var(--ui-border-subtle, #243248);
    font-size: var(--ui-type-meta, 12px);
    cursor: default;
  }

  .link-badge {
    padding: 2px 8px;
    border-radius: 999px;
    background: var(--status-info-bg, rgba(56, 189, 248, 0.16));
    color: var(--status-info-text, #7dd3fc);
    border: 1px solid var(--ui-border-subtle, #243248);
    font-size: var(--ui-type-meta, 12px);
    cursor: default;
  }

  .hud-canvas {
    width: 100%;
    height: 152px;
    display: block;
    border-radius: 4px;
  }

  .hud-readout-strip {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 4px;
    margin: 6px 0 0;
    padding: 0;
  }

  .readout-cell {
    display: flex;
    flex-direction: column;
    gap: 1px;
    min-width: 0;
    padding: 3px 6px;
    border-radius: 4px;
    background: var(--ui-surface-inset, #0b111e);
    border: 1px solid var(--ui-border-subtle, #243248);
    overflow: hidden;
  }

  .readout-cell-wide {
    grid-column: 1 / -1;
  }

  .hud-readout-strip:has(.readout-cell-crab) .readout-cell-wide {
    grid-column: span 2;
  }

  .readout-cell-crab {
    grid-column: span 1;
    border-color: var(--status-info, #38bdf8);
  }

  .readout-cell dt {
    font-family: var(--ui-font-sans);
    font-size: var(--ui-type-meta, 12px);
    line-height: 1.1;
    color: var(--ui-text-muted, #94a3b8);
    white-space: nowrap;
  }

  .readout-cell dd {
    margin: 0;
    font-family: var(--ui-font-mono);
    font-variant-numeric: tabular-nums;
    font-size: var(--ui-type-meta, 12px);
    line-height: 1.25;
    font-weight: 600;
    color: var(--ui-text-primary, #f1f5f9);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  .readout-cell-crab dd {
    color: var(--status-info-text, #7dd3fc);
  }

  .hud-empty {
    flex: 1;
    display: flex;
    align-items: center;
    justify-content: center;
    text-align: center;
    color: var(--ui-text-muted, #94a3b8);
    font-size: var(--ui-type-body, 13px);
    padding: 16px;
  }
</style>
