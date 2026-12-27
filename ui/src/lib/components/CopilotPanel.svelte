<!--
  SPDX-License-Identifier: MIT
  Copyright (c) 2026 boxbotix
-->
<script lang="ts">
  import {
    CopilotAuthError,
    type CopilotClient,
    type CopilotStatusResponse,
    type CopilotTurnResult,
    createCopilotClient,
    isSpeechRecognitionSupported,
  } from "$lib/director/copilot-client";

  interface Props {
    open: boolean;
    drawerId: string;
    copilotClient?: CopilotClient;
    onClose: () => void;
  }

  let {
    open,
    drawerId,
    copilotClient = createCopilotClient(),
    onClose,
  }: Props = $props();

  let status = $state<CopilotStatusResponse | null>(null);
  let loadingStatus = $state(false);
  let sessionToken = $state<string | null>(null);
  let promptText = $state("");
  let submitting = $state(false);
  let listening = $state(false);
  let errorText = $state<string | null>(null);
  let history = $state<
    Array<{
      readonly id: number;
      readonly prompt: string;
      readonly result: CopilotTurnResult;
    }>
  >([]);
  let turnSeq = 0;

  const speechAvailable = $derived(isSpeechRecognitionSupported());

  $effect(() => {
    if (!open || status !== null || loadingStatus) {
      return;
    }
    loadingStatus = true;
    void copilotClient
      .getStatus()
      .then((res) => {
        status = res;
      })
      .catch(() => {
        status = {
          enabled: false,
          mode: "disabled",
          reason: "offline / unconfigured",
        };
      })
      .finally(() => {
        loadingStatus = false;
      });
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

  async function ensureSession(): Promise<string> {
    if (sessionToken) {
      return sessionToken;
    }
    const sess = await copilotClient.createSession();
    sessionToken = sess.token;
    return sess.token;
  }

  async function handleSubmit(): Promise<void> {
    const text = promptText.trim();
    if (!text || !status?.enabled || submitting) {
      return;
    }
    submitting = true;
    errorText = null;
    try {
      let token = await ensureSession();
      let result: CopilotTurnResult;
      try {
        result = await copilotClient.sendTurn(token, text);
      } catch (err) {
        if (err instanceof CopilotAuthError) {
          sessionToken = null;
          token = await ensureSession();
          result = await copilotClient.sendTurn(token, text);
        } else {
          throw err;
        }
      }
      turnSeq += 1;
      history = [...history.slice(-7), { id: turnSeq, prompt: text, result }];
      promptText = "";
    } catch (err) {
      errorText = err instanceof Error ? err.message : "Copilot request failed";
    } finally {
      submitting = false;
    }
  }

  function startPushToTalk(): void {
    if (!speechAvailable || !status?.enabled || listening) {
      return;
    }
    const win = window as unknown as {
      SpeechRecognition?: new () => {
        lang: string;
        interimResults: boolean;
        maxAlternatives: number;
        onresult:
          | ((ev: {
              results: ArrayLike<ArrayLike<{ transcript: string }>>;
            }) => void)
          | null;
        onerror: (() => void) | null;
        onend: (() => void) | null;
        start(): void;
      };
      webkitSpeechRecognition?: new () => {
        lang: string;
        interimResults: boolean;
        maxAlternatives: number;
        onresult:
          | ((ev: {
              results: ArrayLike<ArrayLike<{ transcript: string }>>;
            }) => void)
          | null;
        onerror: (() => void) | null;
        onend: (() => void) | null;
        start(): void;
      };
    };
    const Ctor = win.SpeechRecognition ?? win.webkitSpeechRecognition;
    if (!Ctor) {
      return;
    }
    try {
      const recog = new Ctor();
      recog.lang = "en-US";
      recog.interimResults = false;
      recog.maxAlternatives = 1;
      listening = true;
      recog.onresult = (ev) => {
        const transcript = ev.results?.[0]?.[0]?.transcript?.trim() ?? "";
        if (transcript) {
          promptText = transcript;
        }
      };
      recog.onerror = () => {
        listening = false;
      };
      recog.onend = () => {
        listening = false;
      };
      recog.start();
    } catch {
      listening = false;
    }
  }
</script>

{#if open}
  <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
  <div
    id={drawerId}
    class="copilot-drawer"
    data-testid="copilot-drawer"
    role="region"
    aria-label="COP director copilot"
    onkeydown={handleKeydown}
  >
    <div class="drawer-head">
      <span class="drawer-title">Map Assistant (Read-Only)</span>
      <button
        type="button"
        class="cp-chip"
        data-testid="copilot-drawer-close"
        onclick={onClose}
      >
        Close
      </button>
    </div>

    <p class="cp-firewall-note">
      Read-only analyst &amp; viewport control. Vehicle actuation is
      hard-blocked.
    </p>

    {#if loadingStatus}
      <p class="cp-status" role="status">Checking host copilot status…</p>
    {:else if !status?.enabled}
      <div
        class="cp-offline"
        data-testid="copilot-offline-notice"
        role="status"
      >
        <strong>Copilot offline / unconfigured</strong>
        <p>
          {status?.reason ?? "Start bbops with -copilot-config to enable."}
        </p>
      </div>
    {:else}
      <div class="cp-meta" data-testid="copilot-online-badge">
        <span>Model: {status.model ?? "configured"}</span>
        <span>Session TTL: {status.session_ttl_sec ?? 300}s</span>
      </div>

      <form
        class="cp-form"
        onsubmit={(ev) => {
          ev.preventDefault();
          void handleSubmit();
        }}
      >
        <input
          type="text"
          maxlength="2048"
          placeholder="Ask about vehicles, contacts, or move map view…"
          data-testid="copilot-prompt-input"
          bind:value={promptText}
          disabled={submitting}
        />
        <div class="cp-btns">
          <button
            type="submit"
            class="cp-chip cp-primary"
            data-testid="copilot-send-btn"
            disabled={submitting || promptText.trim().length === 0}
          >
            {submitting ? "Running…" : "Send"}
          </button>
          {#if speechAvailable}
            <button
              type="button"
              class="cp-chip"
              data-testid="copilot-ptt-btn"
              aria-pressed={listening}
              disabled={submitting}
              onclick={startPushToTalk}
            >
              {listening ? "Listening…" : "Push-to-Talk"}
            </button>
          {/if}
        </div>
      </form>

      {#if errorText}
        <p class="cp-error" role="alert">{errorText}</p>
      {/if}

      {#if history.length > 0}
        <div class="cp-history" data-testid="copilot-history">
          {#each history as turn (turn.id)}
            <article class="cp-turn">
              <div class="cp-turn-q">&gt; {turn.prompt}</div>
              <p class="cp-turn-a">{turn.result.reply}</p>
              {#if turn.result.actions.length > 0}
                <div class="cp-tags">
                  {#each turn.result.actions as act, idx (`${turn.id}-a-${idx}`)}
                    <span class="cp-tag">{act.tool}: {act.status}</span>
                  {/each}
                </div>
              {/if}
              {#if turn.result.blocked_actions.length > 0}
                <div class="cp-blocked" role="status">
                  {#each turn.result.blocked_actions as blk, idx (`${turn.id}-b-${idx}`)}
                    <span>Blocked ({blk.tool}): {blk.error}</span>
                  {/each}
                </div>
              {/if}
              {#if turn.result.attribution.feeds.length > 0}
                <div class="cp-feeds" data-testid="copilot-feed-attribution">
                  {#each turn.result.attribution.feeds as f (f.id)}
                    <span class="cp-feed-pill">{f.id}: {f.status}</span>
                  {/each}
                </div>
              {/if}
            </article>
          {/each}
        </div>
      {/if}
    {/if}
  </div>
{/if}

<style>
  .copilot-drawer {
    position: absolute;
    top: calc(100% + 6px);
    right: 0;
    z-index: 6;
    width: min(330px, calc(100% - 8px));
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
    margin-bottom: 6px;
  }

  .drawer-title {
    font-size: var(--ui-type-body, 13px);
    font-weight: 700;
    color: var(--ui-text-primary, #f1f5f9);
  }

  .cp-firewall-note,
  .cp-status {
    margin: 0 0 8px;
    font-size: var(--ui-type-meta, 12px);
    color: var(--ui-text-secondary, #cbd5e1);
  }

  .cp-offline {
    padding: 8px;
    border-radius: 5px;
    background: var(--ui-surface-elevated, #172033);
    border: 1px solid var(--ui-border-subtle, #243248);
  }

  .cp-offline p {
    margin: 4px 0 0;
    color: var(--ui-text-secondary, #cbd5e1);
    font-size: var(--ui-type-meta, 12px);
  }

  .cp-meta {
    display: flex;
    justify-content: space-between;
    font-size: var(--ui-type-meta, 12px);
    color: var(--ui-text-muted, #94a3b8);
    margin-bottom: 6px;
  }

  .cp-form {
    display: flex;
    flex-direction: column;
    gap: 6px;
  }

  .cp-form input {
    width: 100%;
    box-sizing: border-box;
    background: var(--ui-surface-inset, #0b111e);
    color: var(--ui-text-primary, #f1f5f9);
    border: 1px solid var(--ui-border-strong, #475569);
    border-radius: 5px;
    padding: 5px 8px;
    font: inherit;
    font-size: var(--ui-type-body, 13px);
  }

  .cp-btns {
    display: flex;
    gap: 6px;
  }

  .cp-chip {
    background: var(--ui-surface-elevated, #172033);
    color: var(--ui-text-primary, #f1f5f9);
    border: 1px solid var(--ui-border-strong, #475569);
    border-radius: 5px;
    padding: 4px 9px;
    font: inherit;
    font-size: var(--ui-type-meta, 12px);
    font-weight: 600;
    cursor: pointer;
  }

  .cp-primary {
    border-color: var(--ui-border-interactive, #3b82f6);
    background: var(--ui-interactive-bg, rgba(59, 130, 246, 0.22));
    color: var(--ui-text-primary, #f1f5f9);
  }

  .cp-chip:disabled {
    opacity: 0.45;
    cursor: not-allowed;
  }

  .cp-error {
    color: var(--status-error-text, #fca5a5);
    font-size: var(--ui-type-meta, 12px);
    margin: 6px 0 0;
  }

  .cp-history {
    display: flex;
    flex-direction: column;
    gap: 7px;
    margin-top: 8px;
    border-top: 1px solid var(--ui-border-subtle, #243248);
    padding-top: 7px;
  }

  .cp-turn {
    background: var(--ui-surface-elevated, #172033);
    border: 1px solid var(--ui-border-subtle, #243248);
    border-radius: 5px;
    padding: 6px 8px;
  }

  .cp-turn-q {
    font-weight: 600;
    color: var(--status-info-text, #7dd3fc);
    font-size: var(--ui-type-meta, 12px);
  }

  .cp-turn-a {
    margin: 4px 0 5px;
    font-size: var(--ui-type-body, 13px);
    color: var(--ui-text-primary, #f1f5f9);
  }

  .cp-tags,
  .cp-feeds {
    display: flex;
    flex-wrap: wrap;
    gap: 4px;
    margin-top: 4px;
  }

  .cp-tag,
  .cp-feed-pill {
    font-family: var(--ui-font-mono);
    font-size: var(--ui-type-meta, 12px);
    padding: 2px 6px;
    border-radius: 999px;
    background: var(--ui-surface-inset, #0b111e);
    border: 1px solid var(--ui-border-subtle, #243248);
    color: var(--ui-text-secondary, #cbd5e1);
  }

  .cp-blocked {
    margin-top: 4px;
    font-size: var(--ui-type-meta, 12px);
    color: var(--status-error-text, #fca5a5);
  }
</style>
