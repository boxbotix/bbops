// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

export interface CopilotStatusResponse {
  readonly enabled: boolean;
  readonly mode: string;
  readonly model?: string;
  readonly reason?: string;
  readonly session_ttl_sec?: number;
}

export interface CopilotSessionInfo {
  readonly token: string;
  readonly expires_at: string;
  readonly session_ttl_sec: number;
  readonly mode: string;
  readonly model: string;
}

export interface CopilotFeedStatus {
  readonly id: string;
  readonly type: string;
  readonly provider?: string;
  readonly status: string;
  readonly last_poll_at?: string;
  readonly last_error?: string;
  readonly contact_count: number;
}

export interface CopilotActionItem {
  readonly tool: string;
  readonly status: string;
  readonly error?: string;
}

export interface CopilotTurnResult {
  readonly reply: string;
  readonly actions: readonly CopilotActionItem[];
  readonly blocked_actions: readonly CopilotActionItem[];
  readonly attribution: {
    readonly queried_at: string;
    readonly damaged_entities: number;
    readonly truncated: boolean;
    readonly feeds: readonly CopilotFeedStatus[];
  };
}

export interface CopilotClient {
  getStatus(): Promise<CopilotStatusResponse>;
  createSession(): Promise<CopilotSessionInfo>;
  sendTurn(token: string, prompt: string): Promise<CopilotTurnResult>;
}

export class CopilotAuthError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "CopilotAuthError";
  }
}

export function isSpeechRecognitionSupported(): boolean {
  if (typeof window === "undefined") {
    return false;
  }
  const win = window as unknown as Record<string, unknown>;
  return (
    typeof win.SpeechRecognition === "function" ||
    typeof win.webkitSpeechRecognition === "function"
  );
}

export function createCopilotClient(
  fetchImpl: typeof fetch = (input, init) => globalThis.fetch(input, init),
): CopilotClient {
  return {
    async getStatus() {
      const resp = await fetchImpl("/cop/copilot/status", {
        method: "GET",
        headers: { Accept: "application/json" },
      });
      if (!resp.ok) {
        return {
          enabled: false,
          mode: "disabled",
          reason: `offline (HTTP ${resp.status})`,
        };
      }
      const data = (await resp
        .json()
        .catch(() => null)) as CopilotStatusResponse | null;
      if (!data || typeof data.enabled !== "boolean") {
        return {
          enabled: false,
          mode: "disabled",
          reason: "offline / unconfigured",
        };
      }
      return data;
    },

    async createSession() {
      const resp = await fetchImpl("/cop/copilot/session", {
        method: "POST",
        headers: { Accept: "application/json" },
      });
      const body = (await resp.json().catch(() => null)) as {
        ok?: boolean;
        session?: CopilotSessionInfo;
        error?: { message?: string };
      } | null;
      if (!resp.ok || !body?.ok || !body.session) {
        throw new Error(
          body?.error?.message ??
            `Copilot session unavailable (HTTP ${resp.status})`,
        );
      }
      return body.session;
    },

    async sendTurn(token, prompt) {
      const resp = await fetchImpl("/cop/copilot/turn", {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          Accept: "application/json",
          Authorization: `Bearer ${token}`,
        },
        body: JSON.stringify({ prompt }),
      });
      const body = (await resp.json().catch(() => null)) as {
        ok?: boolean;
        reply?: string;
        actions?: CopilotActionItem[];
        blocked_actions?: CopilotActionItem[];
        attribution?: CopilotTurnResult["attribution"];
        error?: { code?: string; message?: string };
      } | null;
      if (resp.status === 401) {
        throw new CopilotAuthError(
          body?.error?.message ?? "Copilot session expired",
        );
      }
      if (!resp.ok || !body?.ok) {
        throw new Error(
          body?.error?.message ?? `Copilot turn failed (HTTP ${resp.status})`,
        );
      }
      return {
        reply: body.reply ?? "",
        actions: body.actions ?? [],
        blocked_actions: body.blocked_actions ?? [],
        attribution: body.attribution ?? {
          queried_at: new Date().toISOString(),
          damaged_entities: 0,
          truncated: false,
          feeds: [],
        },
      };
    },
  };
}
