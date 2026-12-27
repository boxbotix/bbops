<!--
  SPDX-License-Identifier: MIT
  Copyright (c) 2026 boxbotix
-->
<script lang="ts">
  import type { FilmstripItemView } from "$lib/hud/view-model";
  import type { ViewportStore } from "$lib/stores/viewport.svelte";

  interface Props {
    items: readonly FilmstripItemView[];
    viewportStore: ViewportStore;
    onSyncHash?: (hash: string) => void;
    onSelectEntity?: (entityId: string) => void;
  }

  let { items, viewportStore, onSyncHash, onSelectEntity }: Props = $props();

  function handleSelect(entityId: string): void {
    viewportStore.selectEntity(entityId);
    onSelectEntity?.(entityId);
    onSyncHash?.(viewportStore.toUrlHash());
  }
</script>

<footer
  class="fleet-filmstrip"
  data-testid="fleet-filmstrip"
  aria-label="Fleet and COP contact filmstrip"
>
  <span class="filmstrip-label">Fleet &amp; Contacts ({items.length})</span>

  {#if items.length === 0}
    <span class="filmstrip-empty" data-testid="filmstrip-empty">
      Waiting for vehicles or external contacts…
    </span>
  {:else}
    <div class="filmstrip-cards">
      {#each items as item (item.entityId)}
        {@const selected = viewportStore.selectedEntityId === item.entityId}
        <button
          type="button"
          class="filmstrip-card"
          class:selected
          class:stale={Boolean(item.stale)}
          data-testid="filmstrip-item"
          data-entity-id={item.entityId}
          data-entity-kind={item.kind}
          data-stale={item.stale ? "true" : "false"}
          aria-pressed={selected}
          aria-keyshortcuts={item.shortcutKey &&
          viewportStore.characterShortcutsEnabled
            ? item.shortcutKey
            : undefined}
          title={item.tooltipLabel ??
            `${item.primaryLabel} · ${item.secondaryLabel}`}
          onclick={() => handleSelect(item.entityId)}
        >
          {#if item.shortcutKey && viewportStore.characterShortcutsEnabled}
            <kbd class="shortcut-key">{item.shortcutKey}</kbd>
          {/if}

          {#if item.kind === "uxs-vehicle"}
            <span
              class="status-dot vehicle-dot severity-{item.safetySeverity ??
                'nominal'}"
              data-testid="filmstrip-vehicle-dot"
            ></span>
          {:else}
            <span
              class="status-dot contact-dot"
              data-testid="filmstrip-contact-dot"
            ></span>
          {/if}

          <span class="card-copy">
            <strong class="card-primary">{item.primaryLabel}</strong>
            <span class="card-secondary">{item.secondaryLabel}</span>
          </span>
        </button>
      {/each}
    </div>
  {/if}
</footer>

<style>
  .fleet-filmstrip {
    flex-shrink: 0;
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 6px 10px;
    max-width: 100%;
    background: var(--ui-surface-secondary, #101726);
    border: 1px solid var(--ui-border-subtle, #243248);
    border-radius: 6px;
    font-family: var(--ui-font-sans);
    font-size: var(--ui-type-body, 13px);
    overflow-x: auto;
  }

  .filmstrip-label {
    flex-shrink: 0;
    font-size: var(--ui-type-meta, 12px);
    font-weight: 700;
    color: var(--ui-text-muted, #94a3b8);
  }

  .filmstrip-empty {
    min-width: 0;
    font-size: var(--ui-type-meta, 12px);
    color: var(--ui-text-muted, #94a3b8);
  }

  .filmstrip-cards {
    display: flex;
    align-items: center;
    gap: 6px;
    min-width: 0;
  }

  .filmstrip-card {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 4px 8px;
    max-width: 260px;
    min-width: 0;
    border-radius: 5px;
    border: 1px solid var(--ui-border-strong, #475569);
    background: var(--ui-surface-elevated, #172033);
    color: var(--ui-text-primary, #f1f5f9);
    font: inherit;
    text-align: left;
    cursor: pointer;
    flex-shrink: 0;
  }

  .filmstrip-card.stale {
    border-style: dashed;
  }

  .filmstrip-card.selected {
    border-color: var(--ui-border-interactive, #3b82f6);
    background: var(--ui-interactive-bg, rgba(59, 130, 246, 0.22));
    box-shadow: 0 0 0 1px var(--ui-border-interactive, #3b82f6);
  }

  .shortcut-key {
    flex-shrink: 0;
    padding: 1px 4px;
    border-radius: 3px;
    border: 1px solid var(--ui-border-strong, #475569);
    background: var(--ui-surface-inset, #0b111e);
    color: var(--ui-text-secondary, #cbd5e1);
    font-family: var(--ui-font-mono);
    font-size: var(--ui-type-meta, 12px);
  }

  .status-dot {
    width: 8px;
    height: 8px;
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
    background: var(--ui-text-muted, #64748b);
  }

  .contact-dot {
    background: var(--skg-node-contact, #22d3ee);
  }

  .card-copy {
    display: flex;
    flex-direction: column;
    min-width: 0;
    overflow: hidden;
    line-height: 1.2;
  }

  .card-primary {
    font-family: var(--ui-font-mono);
    font-variant-numeric: tabular-nums;
    font-size: var(--ui-type-body, 13px);
    color: var(--ui-text-primary, #f1f5f9);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .card-secondary {
    font-size: var(--ui-type-meta, 12px);
    color: var(--ui-text-secondary, #cbd5e1);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
</style>
