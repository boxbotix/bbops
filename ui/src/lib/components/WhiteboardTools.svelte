<!--
  SPDX-License-Identifier: MIT
  Copyright (c) 2026 boxbotix
-->
<script lang="ts">
  import {
    ANNOTATION_KINDS,
    type AnnotationClient,
    type AnnotationKind,
    type GeoCoord,
    buildAnnotationGeoJSON,
    createAnnotationClient,
    formatBearingDeg,
    formatRangeMeters,
    haversineMeters,
    initialBearingDeg,
    polylineLengthMeters,
  } from "$lib/director/annotations";
  import type { AnnotationEntityState } from "$lib/stores/skg.svelte";

  export type DrawToolMode = "select" | AnnotationKind;

  interface Props {
    open: boolean;
    drawMode: DrawToolMode;
    draftPoints: readonly GeoCoord[];
    annotations: readonly AnnotationEntityState[];
    originAnchored: boolean;
    annotationClient?: AnnotationClient;
    drawerId: string;
    onSelectMode: (mode: DrawToolMode) => void;
    onClearDraft: () => void;
    onFocusAnnotation?: (ann: AnnotationEntityState) => void;
    onClose: () => void;
  }

  let {
    open,
    drawMode,
    draftPoints,
    annotations,
    originAnchored,
    annotationClient = createAnnotationClient(),
    drawerId,
    onSelectMode,
    onClearDraft,
    onFocusAnnotation,
    onClose,
  }: Props = $props();

  let title = $state("");
  let role = $state("");
  let notes = $state("");
  let saving = $state(false);
  let deletingId = $state<string | null>(null);
  let feedback = $state<string | null>(null);
  let errorText = $state<string | null>(null);
  let closeBtnEl: HTMLButtonElement | undefined = $state();

  const MODE_LABELS: Record<DrawToolMode, string> = {
    select: "Select",
    polygon: "Polygon",
    polyline: "Route",
    pin: "Pin",
    measure: "Measure",
  };

  const minPointsRequired = $derived.by(() => {
    if (drawMode === "pin") return 1;
    if (drawMode === "measure" || drawMode === "polyline") return 2;
    if (drawMode === "polygon") return 3;
    return 0;
  });

  const canSave = $derived(
    drawMode !== "select" &&
      draftPoints.length >= minPointsRequired &&
      title.trim().length > 0 &&
      !saving,
  );

  const draftSummary = $derived.by(() => {
    if (drawMode === "select") {
      return "Pick a tool, then click the map to place vertices.";
    }
    if (draftPoints.length === 0) {
      return `Click map to place ${MODE_LABELS[drawMode].toLowerCase()} vertices (${minPointsRequired}+ required).`;
    }
    if (drawMode === "measure" && draftPoints.length === 2) {
      const range = haversineMeters(draftPoints[0]!, draftPoints[1]!);
      const brg = initialBearingDeg(draftPoints[0]!, draftPoints[1]!);
      return `${formatRangeMeters(range)} · ${formatBearingDeg(brg)}`;
    }
    if (drawMode === "polyline" && draftPoints.length >= 2) {
      return `${draftPoints.length} pts · ${formatRangeMeters(polylineLengthMeters(draftPoints))}`;
    }
    return `${draftPoints.length} ${draftPoints.length === 1 ? "vertex" : "vertices"} staged`;
  });

  function handleKeydown(ev: KeyboardEvent): void {
    if (
      ev.key === "Escape" &&
      !ev.defaultPrevented &&
      !ev.repeat &&
      !ev.ctrlKey &&
      !ev.metaKey &&
      !ev.altKey &&
      !ev.shiftKey
    ) {
      ev.preventDefault();
      ev.stopPropagation();
      onClose();
    }
  }

  async function handleSave(): Promise<void> {
    if (drawMode === "select" || !canSave) {
      return;
    }
    const geometry = buildAnnotationGeoJSON(drawMode, draftPoints);
    if (!geometry) {
      errorText = "Geometry does not meet vertex bounds.";
      return;
    }
    saving = true;
    errorText = null;
    feedback = null;
    try {
      const saved = await annotationClient.save({
        kind: drawMode,
        title: title.trim(),
        role: role.trim() || undefined,
        notes: notes.trim() || undefined,
        geometry,
      });
      feedback = `Saved ${saved.title}`;
      title = "";
      role = "";
      notes = "";
      onClearDraft();
      onSelectMode("select");
    } catch (err) {
      errorText =
        err instanceof Error ? err.message : "Failed to save annotation";
    } finally {
      saving = false;
    }
  }

  async function handleDelete(entityId: string): Promise<void> {
    deletingId = entityId;
    errorText = null;
    feedback = null;
    try {
      await annotationClient.remove(entityId);
      feedback = "Annotation removed";
      closeBtnEl?.focus({ preventScroll: true });
    } catch (err) {
      errorText =
        err instanceof Error ? err.message : "Failed to delete annotation";
    } finally {
      deletingId = null;
    }
  }
</script>

{#if open}
  <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
  <div
    id={drawerId}
    class="whiteboard-drawer"
    data-testid="whiteboard-drawer"
    role="region"
    aria-label="Tactical geo-whiteboard tools"
    onkeydown={handleKeydown}
  >
    <div class="drawer-head">
      <span class="drawer-title">Map Annotations &amp; Measure</span>
      <button
        bind:this={closeBtnEl}
        type="button"
        class="wb-chip"
        data-testid="whiteboard-drawer-close"
        onclick={onClose}
      >
        Close
      </button>
    </div>

    <div class="wb-mode-row" role="group" aria-label="Drawing tool mode">
      {#each ["select", ...ANNOTATION_KINDS] as mode (mode)}
        <button
          type="button"
          class="wb-chip"
          data-testid={`wb-mode-${mode}`}
          aria-pressed={drawMode === mode}
          onclick={() => {
            errorText = null;
            onSelectMode(mode as DrawToolMode);
          }}
        >
          {MODE_LABELS[mode as DrawToolMode]}
        </button>
      {/each}
    </div>

    {#if !originAnchored && drawMode !== "select"}
      <p class="wb-note" role="status">
        Map geo-origin unanchored; coordinates default near (0, 0) until a
        vehicle fix anchors WGS-84.
      </p>
    {/if}

    <p class="wb-status" data-testid="whiteboard-draft-summary">
      {draftSummary}
    </p>

    {#if drawMode !== "select"}
      <div class="wb-form">
        <label class="wb-field">
          <span>Title</span>
          <input
            type="text"
            maxlength="160"
            placeholder="e.g. ROZ Alpha / LZ North"
            data-testid="wb-title-input"
            bind:value={title}
          />
        </label>
        <div class="wb-field-row">
          <label class="wb-field">
            <span>Role</span>
            <input
              type="text"
              maxlength="64"
              placeholder="geofence / roz / route"
              data-testid="wb-role-input"
              bind:value={role}
            />
          </label>
          <label class="wb-field">
            <span>Notes</span>
            <input
              type="text"
              maxlength="1024"
              placeholder="Optional note"
              data-testid="wb-notes-input"
              bind:value={notes}
            />
          </label>
        </div>
        <div class="wb-actions">
          <button
            type="button"
            class="wb-chip wb-primary"
            data-testid="wb-save-btn"
            disabled={!canSave}
            onclick={handleSave}
          >
            {saving ? "Saving…" : "Save Annotation"}
          </button>
          <button
            type="button"
            class="wb-chip"
            data-testid="wb-clear-btn"
            disabled={draftPoints.length === 0}
            onclick={onClearDraft}
          >
            Clear
          </button>
        </div>
      </div>
    {/if}

    {#if feedback}
      <p class="wb-feedback" role="status">{feedback}</p>
    {/if}
    {#if errorText}
      <p class="wb-error" role="alert">{errorText}</p>
    {/if}

    <div class="wb-list-section">
      <div class="wb-list-head">
        <span>Persisted annotations ({annotations.length})</span>
      </div>
      {#if annotations.length === 0}
        <p class="wb-empty">No persisted whiteboard annotations.</p>
      {:else}
        <ul class="wb-list" data-testid="whiteboard-annotation-list">
          {#each annotations as ann (ann.id)}
            <li class="wb-item">
              <div class="wb-item-meta">
                <span class="wb-item-title">{ann.title ?? ann.id}</span>
                <span class="wb-item-sub">
                  {ann.annotationKind}{ann.role
                    ? ` · ${ann.role}`
                    : ""}{ann.rangeMeters !== null
                    ? ` · ${formatRangeMeters(ann.rangeMeters)}`
                    : ""}{ann.bearingDeg !== null
                    ? ` · ${formatBearingDeg(ann.bearingDeg)}`
                    : ""}
                </span>
              </div>
              <div class="wb-item-btns">
                {#if onFocusAnnotation && ann.location}
                  <button
                    type="button"
                    class="wb-chip"
                    onclick={() => onFocusAnnotation(ann)}
                  >
                    Focus
                  </button>
                {/if}
                <button
                  type="button"
                  class="wb-chip"
                  data-testid={`wb-delete-${ann.id}`}
                  disabled={deletingId === ann.id}
                  onclick={() => handleDelete(ann.id)}
                >
                  {deletingId === ann.id ? "…" : "Delete"}
                </button>
              </div>
            </li>
          {/each}
        </ul>
      {/if}
    </div>
  </div>
{/if}

<style>
  .whiteboard-drawer {
    position: absolute;
    top: calc(100% + 6px);
    left: 0;
    z-index: 6;
    width: min(320px, calc(100% - 8px));
    max-height: min(22rem, 58vh);
    overflow-y: auto;
    pointer-events: auto;
    background: var(--ui-surface-overlay, rgba(16, 23, 38, 0.94));
    border: 1px solid var(--ui-border-strong, #475569);
    border-radius: 6px;
    padding: 10px 12px;
    color: var(--ui-text-primary, #f1f5f9);
    font-family: var(--ui-font-sans);
    font-size: var(--ui-type-body, 13px);
    box-shadow: 0 10px 28px rgba(2, 6, 23, 0.35);
  }

  .drawer-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    margin-bottom: 8px;
  }

  .drawer-title {
    font-size: var(--ui-type-body, 13px);
    font-weight: 700;
    color: var(--ui-text-primary, #f1f5f9);
  }

  .wb-mode-row {
    display: flex;
    flex-wrap: wrap;
    gap: 5px;
    margin-bottom: 8px;
  }

  .wb-chip {
    background: var(--ui-surface-elevated, #172033);
    color: var(--ui-text-primary, #f1f5f9);
    border: 1px solid var(--ui-border-strong, #475569);
    border-radius: 5px;
    padding: 3px 8px;
    font: inherit;
    font-size: var(--ui-type-meta, 12px);
    font-weight: 600;
    cursor: pointer;
  }

  .wb-primary {
    border-color: var(--ui-border-interactive, #3b82f6);
    background: var(--ui-interactive-bg, rgba(59, 130, 246, 0.22));
    color: var(--ui-text-primary, #f1f5f9);
  }

  .wb-chip:disabled {
    opacity: 0.45;
    cursor: not-allowed;
  }

  .wb-status,
  .wb-note,
  .wb-empty,
  .wb-feedback,
  .wb-error {
    margin: 5px 0;
    font-size: var(--ui-type-meta, 12px);
    line-height: 1.35;
  }

  .wb-status {
    font-variant-numeric: tabular-nums;
    color: var(--ui-text-secondary, #cbd5e1);
  }

  .wb-empty {
    color: var(--ui-text-muted, #94a3b8);
  }

  .wb-note {
    color: var(--status-info-text, #7dd3fc);
  }

  .wb-feedback {
    color: var(--status-info-text, #7dd3fc);
  }

  .wb-error {
    color: var(--status-error-text, #fca5a5);
  }

  .wb-form {
    display: flex;
    flex-direction: column;
    gap: 6px;
    margin: 6px 0;
  }

  .wb-field-row {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 6px;
  }

  .wb-field {
    display: flex;
    flex-direction: column;
    gap: 3px;
    font-size: var(--ui-type-meta, 12px);
    color: var(--ui-text-secondary, #cbd5e1);
  }

  .wb-field input {
    width: 100%;
    box-sizing: border-box;
    background: var(--ui-surface-inset, #0b111e);
    color: var(--ui-text-primary, #f1f5f9);
    border: 1px solid var(--ui-border-strong, #475569);
    border-radius: 5px;
    padding: 4px 7px;
    font: inherit;
    font-size: var(--ui-type-body, 13px);
  }

  .wb-actions {
    display: flex;
    gap: 6px;
  }

  .wb-list-section {
    border-top: 1px solid var(--ui-border-subtle, #243248);
    margin-top: 8px;
    padding-top: 7px;
  }

  .wb-list-head {
    font-size: var(--ui-type-meta, 12px);
    font-weight: 600;
    color: var(--ui-text-secondary, #cbd5e1);
    margin-bottom: 5px;
  }

  .wb-list {
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-direction: column;
    gap: 5px;
  }

  .wb-item {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 6px;
    padding: 5px 6px;
    border-radius: 5px;
    background: var(--ui-surface-elevated, #172033);
    border: 1px solid var(--ui-border-subtle, #243248);
  }

  .wb-item-meta {
    min-width: 0;
    display: flex;
    flex-direction: column;
  }

  .wb-item-title {
    font-weight: 600;
    color: var(--ui-text-primary, #f1f5f9);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .wb-item-sub {
    font-family: var(--ui-font-mono);
    font-variant-numeric: tabular-nums;
    font-size: var(--ui-type-meta, 12px);
    color: var(--ui-text-secondary, #cbd5e1);
  }

  .wb-item-btns {
    display: flex;
    gap: 4px;
    flex-shrink: 0;
  }
</style>
