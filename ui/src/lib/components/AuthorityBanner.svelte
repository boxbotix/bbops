<!--
  SPDX-License-Identifier: MIT
  Copyright (c) 2026 boxbotix
-->
<script lang="ts">
  import {
    type FleetFreshnessContext,
    selectBannerPresentation,
  } from "$lib/hud/view-model";
  import type { CopEntityState } from "$lib/stores/skg.svelte";

  interface Props {
    entity: CopEntityState | null;
    freshnessContext?: FleetFreshnessContext;
    compact?: boolean;
  }

  let { entity, freshnessContext, compact = false }: Props = $props();

  const presentation = $derived(
    selectBannerPresentation(entity, freshnessContext),
  );
</script>

{#if presentation?.kind === "uxs-vehicle"}
  <section
    class="banner vehicle-banner"
    class:compact
    data-testid="vehicle-authority-banner"
    data-stale={presentation.freshness && !presentation.freshness.fresh
      ? "true"
      : "false"}
    aria-label="UXS vehicle authority and safety health"
  >
    <div class="banner-primary">
      <span
        class="entity-tag"
        title={presentation.endpoint
          ? `${presentation.targetTag} · ${presentation.domain} (${presentation.endpoint})`
          : `${presentation.targetTag} · ${presentation.domain}`}
      >
        {presentation.targetTag} · {presentation.domain}
      </span>

      <span
        class="safety-badge severity-{presentation.authorityBadge.severity}"
        data-testid="authority-badge"
        data-authority={presentation.authorityBadge.authority}
        data-authority-code={presentation.authorityBadge.code}
        title={presentation.authorityBadge.protocolLabel}
      >
        {presentation.authorityBadge.label}
      </span>

      <span
        class="safety-badge severity-{presentation.armedBadge.severity}"
        data-testid="armed-badge"
      >
        {presentation.armedBadge.label}
      </span>

      <span class="link-pill" data-testid="banner-link-tier">
        {presentation.linkBadge.label}
      </span>

      {#if presentation.freshness && !presentation.freshness.fresh}
        <span
          class="safety-badge severity-warning"
          data-testid="vehicle-freshness-badge"
          data-stale-reason={presentation.freshness.staleReason}
          title={presentation.freshness.lastObservedAt
            ? `${presentation.freshness.statusLabel} · Last observed ${presentation.freshness.lastObservedAt}`
            : presentation.freshness.statusLabel}
        >
          {presentation.freshnessDisplayLabel ??
            presentation.freshness.statusLabel}
        </span>
      {/if}

      {#if presentation.poisoned}
        <span class="safety-badge severity-error" data-testid="poisoned-badge">
          POISONED{presentation.poisonError
            ? `: ${presentation.poisonError}`
            : ""}
        </span>
      {/if}
    </div>

    {#if !compact}
      <div class="health-strip" data-testid="vehicle-health-strip">
        {#each presentation.healthStrip as chip (chip.key)}
          <span
            class="health-chip severity-{chip.severity}"
            data-chip-key={chip.key}
          >
            <span class="chip-label">{chip.label}:</span>
            <strong>{chip.value}</strong>
          </span>
        {/each}
      </div>
    {/if}
  </section>
{:else if presentation?.kind === "poisoned-uxs-vehicle"}
  <section
    class="banner vehicle-banner"
    class:compact
    data-testid="vehicle-authority-banner"
    data-stale={presentation.freshness && !presentation.freshness.fresh
      ? "true"
      : "false"}
    aria-label="Poisoned UXS vehicle warning"
  >
    <div class="banner-primary">
      <span
        class="entity-tag"
        title={presentation.endpoint
          ? `${presentation.targetTag} (${presentation.endpoint})`
          : presentation.targetTag}
      >
        {presentation.targetTag}
      </span>
      <span class="safety-badge severity-error" data-testid="poisoned-badge">
        POISONED{presentation.poisonError
          ? `: ${presentation.poisonError}`
          : ""}
      </span>
      {#if presentation.freshness && !presentation.freshness.fresh}
        <span
          class="safety-badge severity-warning"
          data-testid="vehicle-freshness-badge"
          data-stale-reason={presentation.freshness.staleReason}
          title={presentation.freshness.statusLabel}
        >
          {presentation.freshnessDisplayLabel ??
            presentation.freshness.statusLabel}
        </span>
      {/if}
    </div>
  </section>
{:else if presentation?.kind === "external-contact"}
  <section
    class="banner contact-banner"
    class:compact
    data-testid="external-contact-banner"
    data-contact-stale={presentation.stale ? "true" : "false"}
    aria-label="External COP contact provenance"
  >
    <div class="banner-primary">
      <span class="contact-tag">EXTERNAL CONTACT</span>
      <strong class="contact-title" title={presentation.title}
        >{presentation.title}</strong
      >
      <span class="contact-pill" title={`type: ${presentation.contactType}`}
        >type: {presentation.contactType}</span
      >
      <span class="contact-pill">feed: {presentation.feedStatus}</span>
      {#if presentation.stale}
        <span
          class="contact-pill contact-stale-pill"
          data-testid="contact-stale-badge">STALE</span
        >
      {/if}
      {#if compact}
        <span class="contact-pill" title={`source: ${presentation.source}`}
          >source: {presentation.source}</span
        >
        <span class="contact-pill">observed: {presentation.observedAt}</span>
        {#if presentation.resultTime}
          <span class="contact-pill">result: {presentation.resultTime}</span>
        {/if}
        <span class="contact-pill">received: {presentation.receivedAt}</span>
        <span class="contact-pill">expires: {presentation.expiresAt}</span>
        <span class="contact-pill"
          >uncertainty: {presentation.uncertaintyLabel}</span
        >
      {/if}
    </div>

    {#if !compact}
      <div class="contact-meta">
        <span>source: <strong>{presentation.source}</strong></span>
        <span>observed: <strong>{presentation.observedAt}</strong></span>
        {#if presentation.resultTime}
          <span>result: <strong>{presentation.resultTime}</strong></span>
        {/if}
        <span>received: <strong>{presentation.receivedAt}</strong></span>
        <span>expires: <strong>{presentation.expiresAt}</strong></span>
        {#if presentation.ttlSec !== undefined}
          <span>ttl: <strong>{presentation.ttlSec}s</strong></span>
        {/if}
        <span
          >uncertainty: <strong>{presentation.uncertaintyLabel}</strong></span
        >
      </div>
    {/if}
  </section>
{:else}
  <section
    class="banner standby-banner"
    class:compact
    data-testid="authority-banner-standby"
    aria-label="Entity status banner"
  >
    <span>No UXS vehicle or external COP contact selected.</span>
  </section>
{/if}

<style>
  .banner {
    display: flex;
    flex-direction: column;
    gap: 6px;
    padding: 8px 12px;
    min-width: 0;
    max-width: 100%;
    background: var(--ui-surface-secondary, #101726);
    border: 1px solid var(--ui-border-subtle, #1e293b);
    border-radius: 6px;
    font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
    font-size: 12px;
  }

  .banner.compact {
    padding: 4px 10px;
    background: var(--ui-surface-elevated, #172033);
  }

  @media (min-width: 900px) and (min-height: 540px) {
    .banner.compact {
      height: 30px;
      min-height: 30px;
      max-height: 30px;
      box-sizing: border-box;
      justify-content: center;
      overflow: hidden;
      padding: 2px 8px;
    }

    .banner.compact .banner-primary {
      flex-wrap: nowrap;
      overflow: hidden;
      gap: 5px;
    }

    .standby-banner.compact span {
      overflow: hidden;
      text-overflow: ellipsis;
      white-space: nowrap;
    }

    .banner.compact .entity-tag,
    .banner.compact .safety-badge,
    .banner.compact .contact-title,
    .banner.compact .contact-pill {
      flex: 0 1 auto;
      min-width: 36px;
    }

    .vehicle-banner.compact [data-testid="armed-badge"],
    .vehicle-banner.compact [data-testid="banner-link-tier"],
    .contact-banner.compact .contact-tag,
    .contact-banner.compact [data-testid="contact-stale-badge"] {
      flex-shrink: 0;
    }
  }

  .banner-primary,
  .health-strip,
  .contact-meta {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 6px;
    min-width: 0;
    max-width: 100%;
  }

  .entity-tag {
    font-weight: 700;
    color: var(--ui-text-primary, #e2e8f0);
    max-width: 100%;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .safety-badge {
    padding: 2px 8px;
    border-radius: 4px;
    font-weight: 700;
    border: 1px solid var(--ui-border-strong, #334155);
    max-width: 100%;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .severity-error {
    color: var(--status-error, #ef4444);
    background: var(--status-error-bg, rgba(239, 68, 68, 0.16));
    border-color: var(--status-error, #ef4444);
  }

  .severity-warning {
    color: var(--status-warning, #f59e0b);
    background: var(--status-warning-bg, rgba(245, 158, 11, 0.16));
    border-color: var(--status-warning, #f59e0b);
  }

  .severity-success {
    color: var(--status-success, #22c55e);
    background: var(--status-success-bg, rgba(34, 197, 94, 0.16));
    border-color: var(--status-success, #22c55e);
  }

  .severity-nominal {
    color: var(--ui-text-secondary, #94a3b8);
    background: rgba(51, 65, 85, 0.25);
    border-color: var(--ui-border-strong, #334155);
  }

  .link-pill,
  .contact-pill {
    padding: 2px 8px;
    border-radius: 999px;
    color: var(--skg-node-contact, #22d3ee);
    border: 1px solid rgba(34, 211, 238, 0.35);
    font-size: 11px;
    max-width: min(260px, 100%);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .contact-stale-pill {
    color: var(--ui-text-secondary, #94a3b8);
    border: 1px dashed rgba(148, 163, 184, 0.55);
    background: rgba(51, 65, 85, 0.3);
    font-weight: 700;
  }

  .health-chip {
    display: inline-flex;
    gap: 4px;
    padding: 1px 6px;
    border-radius: 4px;
    font-size: 11px;
    border: 1px solid transparent;
  }

  .chip-label {
    opacity: 0.8;
  }

  .contact-tag {
    flex-shrink: 0;
    padding: 2px 7px;
    border-radius: 4px;
    background: rgba(34, 211, 238, 0.14);
    color: var(--skg-node-contact, #22d3ee);
    border: 1px solid rgba(34, 211, 238, 0.4);
    font-weight: 700;
  }

  .contact-title {
    color: var(--ui-text-primary, #e2e8f0);
    max-width: min(260px, 100%);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .contact-meta {
    color: var(--ui-text-secondary, #94a3b8);
    font-size: 11px;
    overflow-wrap: anywhere;
  }

  .standby-banner {
    color: var(--ui-text-muted, #64748b);
  }
</style>
