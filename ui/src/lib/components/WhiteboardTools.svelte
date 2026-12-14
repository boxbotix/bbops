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
      feedback = `Saved ${saved.title} to ENTITY_STATES`;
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
      <span class="drawer-title">TACTICAL GEO-WHITEBOARD</span>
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
            {saving ? "Saving…" : "Save to SKG"}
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
    background: rgba(15, 23, 42, 0.94);
    border: 1px solid rgba(129, 140, 248, 0.45);
    border-radius: 0.5rem;
    padding: 0.65rem 0.75rem;
    color: #e2e8f0;
    font-size: 0.78rem;
    box-shadow: 0 10px 28px rgba(2, 6, 23, 0.55);
  }

  .drawer-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    margin-bottom: 0.5rem;
  }

  .drawer-title {
    font-size: 0.7rem;
    font-weight: 700;
    letter-spacing: 0.08em;
    color: #c7d2fe;
  }

  .wb-mode-row {
    display: flex;
    flex-wrap: wrap;
    gap: 0.3rem;
    margin-bottom: 0.45rem;
  }

  .wb-chip {
    background: rgba(30, 41, 59, 0.9);
    color: #e2e8f0;
    border: 1px solid rgba(148, 163, 184, 0.35);
    border-radius: 0.35rem;
    padding: 0.22rem 0.5rem;
    font-size: 0.72rem;
    cursor: pointer;
  }

  .wb-chip[aria-pressed="true"],
  .wb-primary {
    border-color: #818cf8;
    background: rgba(99, 102, 241, 0.28);
    color: #eef2ff;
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
    margin: 0.3rem 0;
    font-size: 0.73rem;
    line-height: 1.35;
  }

  .wb-note {
    color: #bae6fd;
  }

  .wb-feedback {
    color: #c7d2fe;
  }

  .wb-error {
    color: #fda4af;
  }

  .wb-form {
    display: flex;
    flex-direction: column;
    gap: 0.4rem;
    margin: 0.4rem 0;
  }

  .wb-field-row {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 0.4rem;
  }

  .wb-field {
    display: flex;
    flex-direction: column;
    gap: 0.15rem;
    font-size: 0.7rem;
    color: #cbd5e1;
  }

  .wb-field input {
    width: 100%;
    box-sizing: border-box;
    background: rgba(15, 23, 42, 0.9);
    color: #f8fafc;
    border: 1px solid rgba(148, 163, 184, 0.4);
    border-radius: 0.3rem;
    padding: 0.28rem 0.45rem;
    font-size: 0.75rem;
  }

  .wb-actions {
    display: flex;
    gap: 0.4rem;
  }

  .wb-list-section {
    border-top: 1px solid rgba(148, 163, 184, 0.22);
    margin-top: 0.5rem;
    padding-top: 0.45rem;
  }

  .wb-list-head {
    font-size: 0.7rem;
    font-weight: 600;
    color: #94a3b8;
    margin-bottom: 0.35rem;
  }

  .wb-list {
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-direction: column;
    gap: 0.35rem;
  }

  .wb-item {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.4rem;
    padding: 0.3rem 0.4rem;
    border-radius: 0.35rem;
    background: rgba(30, 41, 59, 0.6);
  }

  .wb-item-meta {
    min-width: 0;
    display: flex;
    flex-direction: column;
  }

  .wb-item-title {
    font-weight: 600;
    color: #f1f5f9;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .wb-item-sub {
    font-size: 0.68rem;
    color: #94a3b8;
  }

  .wb-item-btns {
    display: flex;
    gap: 0.25rem;
    flex-shrink: 0;
  }
</style>
