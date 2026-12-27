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

  function splitFreshnessLabel(text: string): {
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
        data-testid="banner-target-id"
        title={presentation.endpoint
          ? `${presentation.targetTag} · ${presentation.domain} (${presentation.endpoint})`
          : `${presentation.targetTag} · ${presentation.domain}`}
      >
        {presentation.targetTag}
      </span><span
        class="entity-domain"
        title={presentation.endpoint
          ? `${presentation.targetTag} · ${presentation.domain} (${presentation.endpoint})`
          : `${presentation.targetTag} · ${presentation.domain}`}
        >{` · ${presentation.domain}`}</span
      >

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
        title={presentation.armedBadge.label}
      >
        {presentation.armedBadge.label}
      </span>

      <span
        class="link-pill"
        data-testid="banner-link-tier"
        title={`Link tier: ${presentation.linkBadge.label}`}
      >
        {presentation.linkBadge.label}
      </span>

      {#if presentation.freshness && !presentation.freshness.fresh}
        {@const rawFreshnessText =
          presentation.freshnessDisplayLabel ??
          presentation.freshness.statusLabel}
        {@const freshnessParts = splitFreshnessLabel(rawFreshnessText)}
        <span
          class="safety-badge severity-warning"
          data-testid="vehicle-freshness-badge"
          data-stale-reason={presentation.freshness.staleReason}
          title={presentation.freshness.lastObservedAt
            ? `${rawFreshnessText} · Last observed ${presentation.freshness.lastObservedAt}`
            : rawFreshnessText}
        >
          <span class="badge-primary">{freshnessParts.primary}</span
          >{#if freshnessParts.detail}<span
              class={compact ? "sr-only" : "badge-detail"}
              >{freshnessParts.detail}</span
            >{/if}
        </span>
      {/if}

      {#if presentation.poisoned}
        <span
          class="safety-badge severity-error"
          data-testid="poisoned-badge"
          title={presentation.poisonError
            ? `POISONED: ${presentation.poisonError}`
            : "POISONED"}
        >
          <span class="badge-primary">POISONED</span
          >{#if presentation.poisonError}<span
              class={compact ? "sr-only" : "badge-detail"}
              >{`: ${presentation.poisonError}`}</span
            >{/if}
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
        data-testid="banner-target-id"
        title={presentation.endpoint
          ? `${presentation.targetTag} (${presentation.endpoint})`
          : presentation.targetTag}
      >
        {presentation.targetTag}
      </span>
      <span
        class="safety-badge severity-error"
        data-testid="poisoned-badge"
        title={presentation.poisonError
          ? `POISONED: ${presentation.poisonError}`
          : "POISONED"}
      >
        <span class="badge-primary">POISONED</span
        >{#if presentation.poisonError}<span
            class={compact ? "sr-only" : "badge-detail"}
            >{`: ${presentation.poisonError}`}</span
          >{/if}
      </span>
      {#if presentation.freshness && !presentation.freshness.fresh}
        {@const rawFreshnessText =
          presentation.freshnessDisplayLabel ??
          presentation.freshness.statusLabel}
        {@const freshnessParts = splitFreshnessLabel(rawFreshnessText)}
        <span
          class="safety-badge severity-warning"
          data-testid="vehicle-freshness-badge"
          data-stale-reason={presentation.freshness.staleReason}
          title={rawFreshnessText}
        >
          <span class="badge-primary">{freshnessParts.primary}</span
          >{#if freshnessParts.detail}<span
              class={compact ? "sr-only" : "badge-detail"}
              >{freshnessParts.detail}</span
            >{/if}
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
      <span class="contact-tag" title="EXTERNAL CONTACT">EXTERNAL CONTACT</span>
      <strong class="contact-title" title={presentation.title}
        >{presentation.title}</strong
      >
      <span
        class="contact-pill contact-feed-pill"
        title={`feed: ${presentation.feedStatus}`}
        >feed: {presentation.feedStatus}</span
      >
      {#if presentation.stale}
        <span
          class="contact-pill contact-stale-pill"
          data-testid="contact-stale-badge"
          title="STALE">STALE</span
        >
      {/if}
      <span
        class="contact-pill contact-secondary-pill"
        title={`type: ${presentation.contactType}`}
        >type: {presentation.contactType}</span
      >
      {#if compact}
        <span
          class="contact-pill contact-secondary-pill"
          title={`source: ${presentation.source}`}
          >source: {presentation.source}</span
        >
        <span
          class="contact-pill contact-secondary-pill"
          title={`observed: ${presentation.observedAt}`}
          >observed: {presentation.observedAt}</span
        >
        {#if presentation.resultTime}
          <span
            class="contact-pill contact-secondary-pill"
            title={`result: ${presentation.resultTime}`}
            >result: {presentation.resultTime}</span
          >
        {/if}
        <span
          class="contact-pill contact-secondary-pill"
          title={`received: ${presentation.receivedAt}`}
          >received: {presentation.receivedAt}</span
        >
        <span
          class="contact-pill contact-secondary-pill"
          title={`expires: ${presentation.expiresAt}`}
          >expires: {presentation.expiresAt}</span
        >
        <span
          class="contact-pill contact-secondary-pill"
          title={`uncertainty: ${presentation.uncertaintyLabel}`}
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
    <span>No vehicle or contact selected.</span>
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
    border: 1px solid var(--ui-border-subtle, #243248);
    border-radius: 6px;
    font-family: var(--ui-font-sans);
    font-size: var(--ui-type-body, 13px);
  }

  .banner.compact {
    padding: 4px 10px;
    background: var(--ui-surface-elevated, #172033);
  }

  @media (min-width: 900px) and (min-height: 540px) and (pointer: fine) {
    .banner.compact {
      height: 56px;
      min-height: 56px;
      max-height: 56px;
      width: auto;
      max-width: 100%;
      box-sizing: border-box;
      justify-content: center;
      overflow: hidden;
      padding: 1px 5px;
      font-size: var(--ui-type-meta, 12px);
      line-height: 1.05;
    }

    .banner.compact .banner-primary {
      flex-wrap: wrap;
      align-content: flex-start;
      max-height: 52px;
      overflow: hidden;
      row-gap: 1px;
      column-gap: 4px;
    }

    .standby-banner.compact span {
      overflow: hidden;
      text-overflow: ellipsis;
      white-space: nowrap;
    }

    .banner.compact .entity-tag {
      order: -4;
      flex: 0 0 auto;
      max-width: 100%;
    }

    .banner.compact .entity-domain {
      order: -3;
      flex: 0 10 auto;
      min-width: 0;
    }

    .vehicle-banner.compact [data-testid="armed-badge"] {
      order: -2;
      flex: 0 0 auto;
      padding: 0 5px;
    }

    .vehicle-banner.compact [data-testid="poisoned-badge"] {
      order: -1;
      flex: 0 0 auto;
      padding: 0 5px;
    }

    .vehicle-banner.compact [data-testid="vehicle-freshness-badge"] {
      order: 0;
      flex: 0 1 auto;
      min-width: 0;
      max-width: 100%;
      padding: 0 5px;
    }

    .vehicle-banner.compact [data-testid="authority-badge"] {
      order: 1;
      flex: 0 1 auto;
      min-width: 0;
      max-width: 100%;
      padding: 0 5px;
    }

    .vehicle-banner.compact [data-testid="banner-link-tier"] {
      order: 10;
      flex: 0 20 auto;
      min-width: 0;
      max-width: 100%;
      padding: 0 5px;
      font-size: var(--ui-type-meta, 12px);
    }

    .contact-banner.compact .contact-tag,
    .contact-banner.compact .contact-feed-pill,
    .contact-banner.compact [data-testid="contact-stale-badge"] {
      flex: 0 0 auto;
      padding: 0 5px;
      font-size: var(--ui-type-meta, 12px);
    }

    .contact-banner.compact .contact-title {
      flex: 0 1 auto;
      min-width: 0;
      max-width: 100%;
    }

    .contact-banner.compact .contact-secondary-pill {
      order: 10;
      flex: 0 20 auto;
      min-width: 0;
      padding: 0 5px;
      font-size: var(--ui-type-meta, 12px);
    }
  }

  @media (min-width: 900px) and (max-width: 1199px) and (min-height: 540px) and (pointer: fine) {
    .banner.compact {
      padding: 1px 3px;
      font-size: var(--ui-type-meta, 12px);
      line-height: 1;
      letter-spacing: -0.025em;
    }

    .banner.compact .banner-primary {
      row-gap: 1px;
      column-gap: 3px;
    }

    .banner.compact .entity-domain {
      max-width: 56px;
    }

    .vehicle-banner.compact [data-testid="authority-badge"],
    .vehicle-banner.compact [data-testid="armed-badge"],
    .vehicle-banner.compact [data-testid="vehicle-freshness-badge"],
    .vehicle-banner.compact [data-testid="poisoned-badge"] {
      padding: 0 3px;
      font-weight: 600;
    }

    .vehicle-banner.compact [data-testid="banner-link-tier"],
    .contact-banner.compact .contact-tag,
    .contact-banner.compact .contact-feed-pill,
    .contact-banner.compact [data-testid="contact-stale-badge"] {
      padding: 0 3px;
      font-size: var(--ui-type-meta, 12px);
    }
  }

  .sr-only {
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
    font-family: var(--ui-font-mono);
    font-variant-numeric: tabular-nums;
    font-weight: 700;
    color: var(--ui-text-primary, #f1f5f9);
    max-width: 100%;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .entity-domain {
    font-weight: 700;
    color: var(--ui-text-primary, #f1f5f9);
    white-space: pre;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  .safety-badge {
    position: relative;
    padding: 2px 8px;
    border-radius: 999px;
    font-weight: 700;
    border: 1px solid var(--ui-border-subtle, #243248);
    max-width: 100%;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    cursor: default;
  }

  .severity-error {
    color: var(--status-error-text, #fca5a5);
    background: var(--status-error-bg, rgba(239, 68, 68, 0.16));
    border-color: var(--status-error, #ef4444);
  }

  .severity-warning {
    color: var(--status-warning-text, #fbbf24);
    background: var(--status-warning-bg, rgba(245, 158, 11, 0.16));
    border-color: var(--status-warning, #f59e0b);
  }

  .severity-success {
    color: var(--status-success-text, #4ade80);
    background: var(--status-success-bg, rgba(34, 197, 94, 0.16));
    border-color: var(--status-success, #22c55e);
  }

  .severity-nominal {
    color: var(--ui-text-secondary, #cbd5e1);
    background: var(--ui-surface-inset, #0b111e);
    border-color: var(--ui-border-subtle, #243248);
  }

  .link-pill,
  .contact-pill {
    padding: 2px 8px;
    border-radius: 999px;
    color: var(--skg-node-contact, #22d3ee);
    background: var(--ui-surface-inset, #0b111e);
    border: 1px solid var(--ui-border-subtle, #243248);
    font-size: var(--ui-type-meta, 12px);
    max-width: min(260px, 100%);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    cursor: default;
  }

  .contact-stale-pill {
    color: var(--ui-text-secondary, #cbd5e1);
    border: 1px dashed var(--ui-border-strong, #475569);
    background: var(--ui-surface-inset, #0b111e);
    font-weight: 700;
  }

  .health-chip {
    display: inline-flex;
    gap: 4px;
    padding: 1px 6px;
    border-radius: 999px;
    font-size: var(--ui-type-meta, 12px);
    border: 1px solid transparent;
    cursor: default;
  }

  .health-chip strong {
    font-family: var(--ui-font-mono);
    font-variant-numeric: tabular-nums;
  }

  .chip-label {
    color: inherit;
  }

  .contact-tag {
    flex-shrink: 0;
    padding: 2px 8px;
    border-radius: 999px;
    background: var(--ui-surface-inset, #0b111e);
    color: var(--skg-node-contact, #22d3ee);
    border: 1px solid var(--ui-border-subtle, #243248);
    font-weight: 700;
  }

  .contact-title {
    color: var(--ui-text-primary, #f1f5f9);
    max-width: min(260px, 100%);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .contact-meta {
    color: var(--ui-text-secondary, #cbd5e1);
    font-size: var(--ui-type-meta, 12px);
    overflow-wrap: anywhere;
  }

  .standby-banner {
    color: var(--ui-text-muted, #94a3b8);
  }
</style>
