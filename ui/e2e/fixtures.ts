// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import {
  type ChildProcessWithoutNullStreams,
  execFileSync,
  spawn,
} from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import type { AddressInfo } from "node:net";
import os from "node:os";
import path from "node:path";
import readline from "node:readline";
import {
  test as base,
  expect,
  type Page,
  type TestInfo,
} from "@playwright/test";
import { repoRoot, uiRoot } from "./paths";

export interface StackVehicles {
  readonly quadcopter: string;
  readonly rover: string;
  readonly surfaceBoat: string;
}

export interface StackInfo {
  readonly ready: boolean;
  readonly baseURL: string;
  readonly udpAddr: string;
  readonly org: string;
  readonly platform: string;
  readonly vehicles: StackVehicles;
  readonly externalContactId: string;
  readonly corridorEntityId: string;
}

export interface ExternalContactFixtureInput {
  readonly id: string;
  readonly title: string;
  readonly contact_type: string;
  readonly source?: string;
  readonly feed_status?: string;
  readonly latitude: number;
  readonly longitude: number;
  readonly altitude?: number;
  readonly observed_at?: string;
  readonly received_at?: string;
  readonly expires_at?: string;
  readonly uncertainty_meters?: number;
  readonly monitors_entity_id?: string;
  readonly corridor_entity_id?: string;
}

export interface PeerStatsFixture {
  readonly verified_disarm_count: number;
  readonly verified_nonzero_teleop_count: number;
  readonly last_verified_nonzero_vel: readonly [number, number, number];
}

export interface CopStackFixture {
  readonly page: Page;
  readonly info: StackInfo;
  readonly pageErrors: readonly string[];
  readonly consoleErrors: readonly string[];
  pulseCrsfOverride(sysid: number): Promise<void>;
  restoreCompanionTeleop(sysid: number): Promise<void>;
  setLinkTier(sysid: number, tier: string): Promise<void>;
  setDropCommandAck(sysid: number, count: number): Promise<void>;
  emitStatusText(sysid: number, severity: number, text: string): Promise<void>;
  triggerTrunkPull(sysid: number): Promise<void>;
  restoreTrunkHealth(sysid: number): Promise<void>;
  setPeriodicPaused(sysid: number, paused: boolean): Promise<void>;
  setLocalKinematics(
    sysid: number,
    ned: readonly [number, number, number],
    vel: readonly [number, number, number],
  ): Promise<void>;
  injectForgedAndReplay(sysid: number): Promise<void>;
  setClockSyncLocked(sysid: number, locked: boolean): Promise<void>;
  getPeerStats(sysid: number): Promise<PeerStatsFixture>;
  spawnCollidingPeer(sysid: number): Promise<string>;
  upsertExternalContact(contact: ExternalContactFixtureInput): Promise<void>;
}

export interface WhepLoopbackStats {
  readonly whepUrl: string;
  readonly createdSessions: readonly string[];
  readonly deletedSessions: readonly string[];
}

export interface WhepVideoStackFixture extends CopStackFixture {
  getWhepStats(): WhepLoopbackStats;
}

interface HarnessReply {
  id?: string;
  ok?: boolean;
  error?: string;
  ready?: boolean;
  entity_id?: string;
  peer_stats?: PeerStatsFixture;
}

function ensureCompiledUiBuild(): string {
  const configuredDir = process.env.BBOPS_E2E_UI_DIR?.trim();
  const targetDir = configuredDir || path.join(uiRoot, "build");
  const indexHtml = path.join(targetDir, "index.html");
  if (!fs.existsSync(indexHtml)) {
    execFileSync("npm", ["run", "build"], {
      cwd: uiRoot,
      stdio: "inherit",
    });
  }
  return targetDir;
}

class HarnessProcess {
  private readonly proc: ChildProcessWithoutNullStreams;
  private readonly pending = new Map<
    string,
    { resolve: (reply: HarnessReply) => void; reject: (err: Error) => void }
  >();
  private nextReqId = 0;
  private stderrBuf = "";

  private constructor(proc: ChildProcessWithoutNullStreams) {
    this.proc = proc;
    proc.stderr.setEncoding("utf8");
    proc.stderr.on("data", (chunk: string) => {
      this.stderrBuf += chunk;
    });
  }

  static async start(
    uiDir: string,
    extraFlags: readonly string[] = [],
  ): Promise<{
    harness: HarnessProcess;
    info: StackInfo;
  }> {
    const prebuiltBin = process.env.BBOPS_E2E_BIN?.trim();
    const cmd = prebuiltBin || "go";
    const args = prebuiltBin
      ? ["-ui-dir", uiDir, ...extraFlags]
      : [
          "run",
          "./internal/e2eharness/cmd/e2eharness",
          "-ui-dir",
          uiDir,
          ...extraFlags,
        ];

    const proc = spawn(cmd, args, {
      cwd: repoRoot,
      env: { ...process.env, GOTOOLCHAIN: "auto" },
      stdio: ["pipe", "pipe", "pipe"],
    });

    const harness = new HarnessProcess(proc);
    const rl = readline.createInterface({ input: proc.stdout });

    return await new Promise<{ harness: HarnessProcess; info: StackInfo }>(
      (resolve, reject) => {
        let initialized = false;
        const startupTimer = setTimeout(() => {
          if (!initialized) {
            proc.kill("SIGTERM");
            reject(
              new Error(`Timed out starting e2eharness:\n${harness.stderrBuf}`),
            );
          }
        }, 30_000);

        proc.once("exit", (code, sig) => {
          clearTimeout(startupTimer);
          const err = new Error(
            `e2eharness exited (code=${String(code)}, signal=${String(sig)}):\n${harness.stderrBuf}`,
          );
          if (!initialized) {
            reject(err);
            return;
          }
          for (const entry of harness.pending.values()) {
            entry.reject(err);
          }
          harness.pending.clear();
        });

        rl.on("line", (line) => {
          if (!line.trim()) {
            return;
          }
          let parsed: HarnessReply & Partial<StackInfo>;
          try {
            parsed = JSON.parse(line) as HarnessReply & Partial<StackInfo>;
          } catch {
            return;
          }
          if (
            !initialized &&
            parsed.ready &&
            parsed.baseURL &&
            parsed.vehicles
          ) {
            initialized = true;
            clearTimeout(startupTimer);
            resolve({ harness, info: parsed as StackInfo });
            return;
          }
          if (parsed.id) {
            const waiter = harness.pending.get(parsed.id);
            if (waiter) {
              harness.pending.delete(parsed.id);
              if (parsed.ok) {
                waiter.resolve(parsed);
              } else {
                waiter.reject(
                  new Error(parsed.error ?? "e2eharness action failed"),
                );
              }
            }
          }
        });
      },
    );
  }

  async sendCommand(payload: Record<string, unknown>): Promise<HarnessReply> {
    this.nextReqId += 1;
    const id = `req-${this.nextReqId}`;
    const line = `${JSON.stringify({ id, ...payload })}\n`;
    return await new Promise<HarnessReply>((resolve, reject) => {
      this.pending.set(id, { resolve, reject });
      this.proc.stdin.write(line, (err) => {
        if (err) {
          this.pending.delete(id);
          reject(err);
        }
      });
    });
  }

  async stop(): Promise<void> {
    if (this.proc.exitCode !== null || this.proc.killed) {
      return;
    }
    const exitPromise = new Promise<void>((resolve) => {
      this.proc.once("exit", () => resolve());
    });
    try {
      await Promise.race([
        this.sendCommand({ action: "shutdown" }),
        new Promise<void>((resolve) => setTimeout(resolve, 2_000)),
      ]);
    } catch {
      // Ignore shutdown write errors when child already began exiting.
    }
    this.proc.stdin.end();
    await Promise.race([
      exitPromise,
      new Promise<void>((resolve) => {
        setTimeout(() => {
          if (this.proc.exitCode === null) {
            this.proc.kill("SIGKILL");
          }
          resolve();
        }, 8_000);
      }),
    ]);
  }
}

async function runWithStackFixture(
  page: Page,
  testInfo: TestInfo,
  extraFlags: readonly string[],
  use: (fixture: CopStackFixture) => Promise<void>,
): Promise<void> {
  const uiDir = ensureCompiledUiBuild();
  const { harness, info } = await HarnessProcess.start(uiDir, extraFlags);
  const pageErrors: string[] = [];
  const consoleErrors: string[] = [];

  page.on("pageerror", (err) => {
    pageErrors.push(err.stack ?? err.message);
  });
  page.on("console", (msg) => {
    if (msg.type() === "error") {
      consoleErrors.push(msg.text());
    }
  });

  try {
    await use({
      page,
      info,
      pageErrors,
      consoleErrors,
      pulseCrsfOverride: async (sysid) => {
        await harness.sendCommand({ action: "pulseCrsfOverride", sysid });
      },
      restoreCompanionTeleop: async (sysid) => {
        await harness.sendCommand({ action: "restoreCompanionTeleop", sysid });
      },
      setLinkTier: async (sysid, tier) => {
        await harness.sendCommand({ action: "setLinkTier", sysid, tier });
      },
      setDropCommandAck: async (sysid, count) => {
        await harness.sendCommand({
          action: "setDropCommandAck",
          sysid,
          count,
        });
      },
      emitStatusText: async (sysid, severity, text) => {
        await harness.sendCommand({
          action: "emitStatusText",
          sysid,
          severity,
          text,
        });
      },
      triggerTrunkPull: async (sysid) => {
        await harness.sendCommand({ action: "triggerTrunkPull", sysid });
      },
      restoreTrunkHealth: async (sysid) => {
        await harness.sendCommand({ action: "restoreTrunkHealth", sysid });
      },
      setPeriodicPaused: async (sysid, paused) => {
        await harness.sendCommand({
          action: "setPeriodicPaused",
          sysid,
          paused,
        });
      },
      setLocalKinematics: async (sysid, ned, vel) => {
        await harness.sendCommand({
          action: "setLocalKinematics",
          sysid,
          ned,
          vel,
        });
      },
      injectForgedAndReplay: async (sysid) => {
        await harness.sendCommand({ action: "injectForgedAndReplay", sysid });
      },
      setClockSyncLocked: async (sysid, locked) => {
        await harness.sendCommand({
          action: "setClockSyncLocked",
          sysid,
          locked,
        });
      },
      getPeerStats: async (sysid) => {
        const reply = await harness.sendCommand({
          action: "getPeerStats",
          sysid,
        });
        if (!reply.peer_stats) {
          throw new Error("e2eharness getPeerStats returned no peer_stats");
        }
        return reply.peer_stats;
      },
      spawnCollidingPeer: async (sysid) => {
        const reply = await harness.sendCommand({
          action: "spawnCollidingPeer",
          sysid,
        });
        if (!reply.entity_id) {
          throw new Error(
            "e2eharness spawnCollidingPeer returned no entity_id",
          );
        }
        return reply.entity_id;
      },
      upsertExternalContact: async (contact) => {
        await harness.sendCommand({ action: "upsertExternalContact", contact });
      },
    });
  } finally {
    // On passing tests, unload the active MapLibre/WebGL2 page before stopping
    // the Go backend so WS1/WS2/SSE reconnect timers and SwiftShader canvases
    // tear down cleanly instead of spinning against a closed localhost server.
    // On failure, leave the page intact so Playwright captures screenshots,
    // error-context, and trace artifacts.
    if (testInfo.status === testInfo.expectedStatus) {
      await page
        .goto("about:blank", { timeout: 5_000, waitUntil: "commit" })
        .catch(() => undefined);
    }
    await harness.stop();
  }
}

export const test = base.extend<{
  copStack: CopStackFixture;
  copStackCustomTiles: CopStackFixture;
  benchGate4Stack: CopStackFixture;
  signingStack: CopStackFixture;
  whepVideoStack: WhepVideoStackFixture;
}>({
  copStack: async ({ page }, use, testInfo) => {
    await runWithStackFixture(page, testInfo, [], use);
  },
  copStackCustomTiles: async ({ page }, use, testInfo) => {
    await runWithStackFixture(page, testInfo, ["-seed-demo-tiles"], use);
  },
  benchGate4Stack: async ({ page }, use, testInfo) => {
    await runWithStackFixture(page, testInfo, ["-bench-gate4"], use);
  },
  signingStack: async ({ page }, use, testInfo) => {
    await runWithStackFixture(page, testInfo, ["-signing"], use);
  },
  whepVideoStack: async ({ page, browser }, use, testInfo) => {
    const senderContext = await browser.newContext();
    const senderPage = await senderContext.newPage();
    await senderPage.goto("about:blank");
    await senderPage.evaluate(() => {
      const canvas = document.createElement("canvas");
      canvas.width = 320;
      canvas.height = 180;
      document.body.appendChild(canvas);
      const ctx = canvas.getContext("2d")!;
      const stream = canvas.captureStream(30);
      const videoTrack = stream.getVideoTracks()[0] as
        (MediaStreamTrack & { requestFrame?: () => void }) | undefined;
      let tick = 0;
      const paint = () => {
        tick = (tick + 4) % 300;
        ctx.fillStyle = "rgb(235, 210, 175)";
        ctx.fillRect(0, 0, 160, 180);
        ctx.fillStyle = "rgb(90, 175, 245)";
        ctx.fillRect(160, 0, 160, 180);
        ctx.fillStyle = "rgb(255, 255, 255)";
        ctx.fillRect(tick, 76, 20, 28);
        videoTrack?.requestFrame?.();
      };
      paint();
      const timerId = window.setInterval(paint, 33);
      const peers = new Map<string, RTCPeerConnection>();

      const win = window as unknown as {
        __whepAnswer: (sessionId: string, offerSdp: string) => Promise<string>;
        __whepClose: (sessionId: string) => void;
        __whepDisposeAll: () => void;
      };

      win.__whepAnswer = async (
        sessionId: string,
        offerSdp: string,
      ): Promise<string> => {
        const pc = new RTCPeerConnection();
        peers.set(sessionId, pc);
        for (const track of stream.getVideoTracks()) {
          pc.addTrack(track, stream);
        }
        await pc.setRemoteDescription({ type: "offer", sdp: offerSdp });
        const answer = await pc.createAnswer();
        await pc.setLocalDescription(answer);
        if (pc.iceGatheringState !== "complete") {
          await new Promise<void>((resolve) => {
            const done = () => {
              window.clearTimeout(fallbackTimer);
              pc.removeEventListener("icegatheringstatechange", onState);
              resolve();
            };
            const onState = () => {
              if (pc.iceGatheringState === "complete") {
                done();
              }
            };
            const fallbackTimer = window.setTimeout(done, 400);
            pc.addEventListener("icegatheringstatechange", onState);
          });
        }
        return pc.localDescription?.sdp ?? answer.sdp ?? "";
      };

      win.__whepClose = (sessionId: string): void => {
        const pc = peers.get(sessionId);
        if (pc) {
          peers.delete(sessionId);
          try {
            pc.close();
          } catch {
            // Ignore close errors.
          }
        }
      };

      win.__whepDisposeAll = (): void => {
        window.clearInterval(timerId);
        for (const pc of peers.values()) {
          try {
            pc.close();
          } catch {
            // Ignore close errors.
          }
        }
        peers.clear();
        for (const track of stream.getTracks()) {
          track.stop();
        }
      };
    });

    const createdSessions: string[] = [];
    const deletedSessions: string[] = [];
    let nextSeq = 0;
    let whepOrigin = "";

    const setCorsHeaders = (res: http.ServerResponse): void => {
      res.setHeader("Access-Control-Allow-Origin", "*");
      res.setHeader("Access-Control-Allow-Methods", "POST, DELETE, OPTIONS");
      res.setHeader("Access-Control-Allow-Headers", "Content-Type, Accept");
      res.setHeader("Access-Control-Expose-Headers", "Location");
    };

    const whepServer = http.createServer((req, res) => {
      setCorsHeaders(res);
      if (req.method === "OPTIONS") {
        res.writeHead(204);
        res.end();
        return;
      }
      if (req.method === "POST" && req.url === "/quad/whep") {
        const chunks: Buffer[] = [];
        req.on("data", (chunk: Buffer) => chunks.push(chunk));
        req.on("end", () => {
          const offerSdp = Buffer.concat(chunks).toString("utf8");
          const sessionId = `s-${++nextSeq}`;
          createdSessions.push(sessionId);
          void senderPage
            .evaluate(
              ({ sid, sdp }) =>
                (
                  window as unknown as {
                    __whepAnswer: (
                      id: string,
                      offer: string,
                    ) => Promise<string>;
                  }
                ).__whepAnswer(sid, sdp),
              { sid: sessionId, sdp: offerSdp },
            )
            .then((answerSdp) => {
              res.setHeader("Content-Type", "application/sdp");
              res.setHeader(
                "Location",
                `${whepOrigin}/quad/whep/sessions/${sessionId}`,
              );
              res.writeHead(201);
              res.end(answerSdp);
            })
            .catch((err: unknown) => {
              res.writeHead(500);
              res.end(String(err));
            });
        });
        return;
      }
      if (
        req.method === "DELETE" &&
        req.url?.startsWith("/quad/whep/sessions/")
      ) {
        const sessionId = req.url.slice("/quad/whep/sessions/".length);
        deletedSessions.push(sessionId);
        void senderPage
          .evaluate(
            (sid) =>
              (
                window as unknown as { __whepClose: (id: string) => void }
              ).__whepClose(sid),
            sessionId,
          )
          .catch(() => undefined);
        res.writeHead(200);
        res.end();
        return;
      }
      res.writeHead(404);
      res.end("not found");
    });

    await new Promise<void>((resolve, reject) => {
      whepServer.once("error", reject);
      whepServer.listen(0, "127.0.0.1", () => resolve());
    });
    const boundPort = (whepServer.address() as AddressInfo).port;
    whepOrigin = `http://127.0.0.1:${boundPort}`;
    const whepUrl = `${whepOrigin}/quad/whep`;

    const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), "bbops-e2e-whep-"));
    const videoConfigPath = path.join(tmpDir, "video-config.json");
    fs.writeFileSync(
      videoConfigPath,
      JSON.stringify({
        streams: [
          {
            vehicle_id: "1",
            name: "Quad Front EO",
            whep_url: whepUrl,
          },
        ],
      }),
      { mode: 0o600 },
    );

    try {
      await runWithStackFixture(
        page,
        testInfo,
        ["-video-config", videoConfigPath],
        async (baseFixture) => {
          await use({
            ...baseFixture,
            getWhepStats: () => ({
              whepUrl,
              createdSessions: [...createdSessions],
              deletedSessions: [...deletedSessions],
            }),
          });
        },
      );
    } finally {
      await senderPage
        .evaluate(() =>
          (
            window as unknown as { __whepDisposeAll?: () => void }
          ).__whepDisposeAll?.(),
        )
        .catch(() => undefined);
      await senderPage.close().catch(() => undefined);
      await senderContext.close().catch(() => undefined);
      await new Promise<void>((resolve) => whepServer.close(() => resolve()));
      fs.rmSync(tmpDir, { recursive: true, force: true });
    }
  },
});

export { expect };
