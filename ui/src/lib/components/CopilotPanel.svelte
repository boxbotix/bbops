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
      <span class="drawer-title">COP DIRECTOR COPILOT (READ-ONLY)</span>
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
          placeholder="Ask SKG analyst or move view…"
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
    background: rgba(15, 23, 42, 0.94);
    border: 1px solid rgba(56, 189, 248, 0.45);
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
    margin-bottom: 0.35rem;
  }

  .drawer-title {
    font-size: 0.68rem;
    font-weight: 700;
    letter-spacing: 0.08em;
    color: #bae6fd;
  }

  .cp-firewall-note {
    margin: 0 0 0.45rem;
    font-size: 0.7rem;
    color: #94a3b8;
  }

  .cp-offline {
    padding: 0.5rem;
    border-radius: 0.35rem;
    background: rgba(30, 41, 59, 0.75);
    border: 1px solid rgba(148, 163, 184, 0.3);
  }

  .cp-offline p {
    margin: 0.25rem 0 0;
    color: #cbd5e1;
    font-size: 0.72rem;
  }

  .cp-meta {
    display: flex;
    justify-content: space-between;
    font-size: 0.69rem;
    color: #94a3b8;
    margin-bottom: 0.4rem;
  }

  .cp-form {
    display: flex;
    flex-direction: column;
    gap: 0.35rem;
  }

  .cp-form input {
    width: 100%;
    box-sizing: border-box;
    background: rgba(15, 23, 42, 0.9);
    color: #f8fafc;
    border: 1px solid rgba(148, 163, 184, 0.4);
    border-radius: 0.3rem;
    padding: 0.32rem 0.45rem;
    font-size: 0.76rem;
  }

  .cp-btns {
    display: flex;
    gap: 0.35rem;
  }

  .cp-chip {
    background: rgba(30, 41, 59, 0.9);
    color: #e2e8f0;
    border: 1px solid rgba(148, 163, 184, 0.35);
    border-radius: 0.35rem;
    padding: 0.22rem 0.55rem;
    font-size: 0.72rem;
    cursor: pointer;
  }

  .cp-primary {
    border-color: #38bdf8;
    background: rgba(14, 165, 233, 0.25);
    color: #e0f2fe;
  }

  .cp-chip:disabled {
    opacity: 0.45;
    cursor: not-allowed;
  }

  .cp-error {
    color: #fda4af;
    font-size: 0.72rem;
    margin: 0.35rem 0 0;
  }

  .cp-history {
    display: flex;
    flex-direction: column;
    gap: 0.45rem;
    margin-top: 0.55rem;
    border-top: 1px solid rgba(148, 163, 184, 0.22);
    padding-top: 0.45rem;
  }

  .cp-turn {
    background: rgba(30, 41, 59, 0.55);
    border-radius: 0.35rem;
    padding: 0.4rem;
  }

  .cp-turn-q {
    font-weight: 600;
    color: #bae6fd;
    font-size: 0.72rem;
  }

  .cp-turn-a {
    margin: 0.2rem 0 0.3rem;
    font-size: 0.74rem;
    color: #f1f5f9;
  }

  .cp-tags,
  .cp-feeds {
    display: flex;
    flex-wrap: wrap;
    gap: 0.25rem;
    margin-top: 0.2rem;
  }

  .cp-tag,
  .cp-feed-pill {
    font-size: 0.66rem;
    padding: 0.1rem 0.35rem;
    border-radius: 0.25rem;
    background: rgba(51, 65, 85, 0.85);
    color: #cbd5e1;
  }

  .cp-blocked {
    margin-top: 0.25rem;
    font-size: 0.7rem;
    color: #fda4af;
  }
</style>
