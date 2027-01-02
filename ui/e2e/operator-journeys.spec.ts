// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import type { Locator, Page } from "@playwright/test";
import { expect, test } from "./fixtures";

interface HudCanvasFrame {
  readonly texts: ReadonlyArray<{
    readonly text: string;
    readonly x: number;
    readonly y: number;
  }>;
  readonly rects: ReadonlyArray<{
    readonly x: number;
    readonly y: number;
    readonly w: number;
    readonly h: number;
  }>;
}

async function installSafetyHudFrameSpy(
  page: Page,
): Promise<() => Promise<HudCanvasFrame>> {
  await page.addInitScript(() => {
    type MutableFrame = {
      texts: Array<{ text: string; x: number; y: number }>;
      rects: Array<{ x: number; y: number; w: number; h: number }>;
    };
    const win = window as unknown as { __safetyHudFrame?: MutableFrame };
    win.__safetyHudFrame = { texts: [], rects: [] };
    const origClear = CanvasRenderingContext2D.prototype.clearRect;
    const origFillText = CanvasRenderingContext2D.prototype.fillText;
    const origFillRect = CanvasRenderingContext2D.prototype.fillRect;
    CanvasRenderingContext2D.prototype.clearRect = function (x, y, w, h): void {
      if (
        this.canvas instanceof HTMLCanvasElement &&
        this.canvas.classList.contains("safety-hud-canvas") &&
        x === 0 &&
        y === 0
      ) {
        win.__safetyHudFrame = { texts: [], rects: [] };
      }
      origClear.call(this, x, y, w, h);
    };
    CanvasRenderingContext2D.prototype.fillText = function (
      text,
      x,
      y,
      maxWidth,
    ): void {
      if (
        this.canvas instanceof HTMLCanvasElement &&
        this.canvas.classList.contains("safety-hud-canvas")
      ) {
        win.__safetyHudFrame?.texts.push({ text: String(text), x, y });
      }
      if (maxWidth !== undefined) {
        origFillText.call(this, text, x, y, maxWidth);
      } else {
        origFillText.call(this, text, x, y);
      }
    };
    CanvasRenderingContext2D.prototype.fillRect = function (x, y, w, h): void {
      if (
        this.canvas instanceof HTMLCanvasElement &&
        this.canvas.classList.contains("safety-hud-canvas")
      ) {
        win.__safetyHudFrame?.rects.push({ x, y, w, h });
      }
      origFillRect.call(this, x, y, w, h);
    };
  });

  return async (): Promise<HudCanvasFrame> =>
    await page.evaluate(() => {
      const win = window as unknown as { __safetyHudFrame?: HudCanvasFrame };
      return win.__safetyHudFrame ?? { texts: [], rects: [] };
    });
}

async function queryVehicleGraphState(
  baseURL: string,
  entityId: string,
): Promise<{
  readonly ned: readonly [number, number, number];
  readonly vel: readonly [number, number, number];
  readonly mode: string;
  readonly authority: string;
  readonly armed: boolean;
} | null> {
  const resp = await fetch(`${baseURL}/graph-gateway/graphql`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      query:
        "query($id: String!) { entity(id: $id) { entity { triples { predicate object } } } }",
      variables: { id: entityId },
    }),
  });
  if (!resp.ok) {
    return null;
  }
  const payload = (await resp.json()) as {
    data?: {
      entity?: {
        entity?: {
          triples?: Array<{ predicate: string; object: unknown }>;
        };
      } | null;
    };
  };
  const triples = payload.data?.entity?.entity?.triples;
  if (!triples) {
    return null;
  }
  const byPred = new Map<string, unknown>();
  for (const tr of triples) {
    byPred.set(tr.predicate, tr.object);
  }
  const ned = byPred.get("uxs.kinematics.ned");
  const vx = byPred.get("uxs.kinematics.vx");
  const vy = byPred.get("uxs.kinematics.vy");
  const vz = byPred.get("uxs.kinematics.vz");
  const mode = byPred.get("uxs.mode.companion");
  const authority = byPred.get("uxs.authority.state");
  const armed = byPred.get("uxs.health.armed");
  if (
    !Array.isArray(ned) ||
    ned.length !== 3 ||
    typeof vx !== "number" ||
    typeof vy !== "number" ||
    typeof vz !== "number" ||
    typeof mode !== "string" ||
    typeof authority !== "string" ||
    typeof armed !== "boolean"
  ) {
    return null;
  }
  return {
    ned: [Number(ned[0]), Number(ned[1]), Number(ned[2])],
    vel: [vx, vy, vz],
    mode,
    authority,
    armed,
  };
}

async function readCurrentCommandId(
  cmdStatus: Locator,
): Promise<string | null> {
  return (await cmdStatus.count()) === 0
    ? null
    : await cmdStatus.getAttribute("data-command-id");
}

async function awaitSettledCommand(
  cmdStatus: Locator,
  priorCommandId: string | null,
  seenCommandIds: Set<string>,
  expectedPhase: string,
  timeout = 5_000,
): Promise<string> {
  let settledId: string | null = null;
  await expect
    .poll(
      async () => {
        if ((await cmdStatus.count()) === 0) {
          return null;
        }
        const id = await cmdStatus.getAttribute("data-command-id");
        const phase = await cmdStatus.getAttribute("data-phase");
        if (
          !id ||
          id === priorCommandId ||
          seenCommandIds.has(id) ||
          !phase ||
          phase === "pending"
        ) {
          return null;
        }
        settledId = id;
        return id;
      },
      { timeout },
    )
    .not.toBeNull();
  expect(settledId).not.toBeNull();
  expect(settledId).not.toBe(priorCommandId);
  expect(seenCommandIds.has(settledId!)).toBe(false);
  await expect(cmdStatus).toHaveAttribute("data-command-id", settledId!);
  await expect(cmdStatus).toHaveAttribute("data-phase", expectedPhase);
  seenCommandIds.add(settledId!);
  return settledId!;
}

interface VehicleCalloutCluster {
  readonly callsign: {
    readonly text: string;
    readonly x: number;
    readonly y: number;
  };
  readonly line2: string | null;
  readonly line3: string | null;
  readonly extraTextsAtX: readonly string[];
  readonly backingsCount: number;
}

function getCalloutClustersByCallsign(
  frame: HudCanvasFrame,
  callsignText: string,
): readonly VehicleCalloutCluster[] {
  return frame.texts
    .filter((t) => t.text === callsignText)
    .map((callsign) => {
      const atOffset = (dy: number): string | null =>
        frame.texts.find(
          (t) =>
            t !== callsign &&
            Math.abs(t.x - callsign.x) < 1.0 &&
            Math.abs(t.y - (callsign.y + dy)) < 1.5,
        )?.text ?? null;
      const line2 = atOffset(14);
      const line3 = atOffset(28);
      const extraTextsAtX = frame.texts
        .filter(
          (t) =>
            t !== callsign &&
            Math.abs(t.x - callsign.x) < 1.0 &&
            t.y >= callsign.y - 4 &&
            t.y <= callsign.y + 36,
        )
        .map((t) => t.text);
      const backingsCount = frame.rects.filter(
        (r) =>
          Math.abs(r.x - (callsign.x - 3)) < 1.5 &&
          r.y >= callsign.y - 16 &&
          r.y <= callsign.y + 32,
      ).length;
      return {
        callsign,
        line2,
        line3,
        extraTextsAtX,
        backingsCount,
      };
    });
}

function getUniqueVehicleCallout(
  frame: HudCanvasFrame,
  callsignText: string,
): VehicleCalloutCluster | null {
  const clusters = getCalloutClustersByCallsign(frame, callsignText);
  return clusters.length === 1 ? clusters[0]! : null;
}

function hasZeroSelfRangeOnCallout(cluster: VehicleCalloutCluster): boolean {
  return (
    cluster.line2 !== null &&
    cluster.line3 === null &&
    cluster.extraTextsAtX.length === 1 &&
    !cluster.extraTextsAtX.some(
      (text) => text.startsWith("from #") || /\b\d+m \d{3}°\b/.test(text),
    )
  );
}

async function settlePilotCanvasPaint(page: Page): Promise<void> {
  await page.evaluate(
    () =>
      new Promise<void>((resolve) =>
        requestAnimationFrame(() => requestAnimationFrame(() => resolve())),
      ),
  );
}

async function engageTeleopResilient(
  page: Page,
  panel: Locator,
  sysid: number,
  teleopPosts: ReadonlyArray<Record<string, unknown>>,
  activate: () => Promise<void>,
): Promise<void> {
  const countEngages = (): number =>
    teleopPosts.filter((p) => p.sysid === sysid && p.engage === true).length;
  const engagesBefore = countEngages();
  const expiredBanner = page
    .getByTestId("control-error-banner")
    .filter({ hasText: `UXS #${sysid} teleop lease expired` });
  const dismissExpired = async (): Promise<void> => {
    await expiredBanner.getByRole("button", { name: "Dismiss" }).click();
    await expect(expiredBanner).toHaveCount(0);
  };
  if (await expiredBanner.isVisible()) {
    await dismissExpired();
  }
  for (let attempt = 1; ; attempt += 1) {
    await activate();
    let outcome = "pending";
    await expect
      .poll(async () => {
        if (await expiredBanner.isVisible()) {
          outcome = "expired";
        } else if ((await panel.getAttribute("data-engaged")) === "true") {
          outcome = "engaged";
        } else {
          outcome = "pending";
        }
        return outcome;
      })
      .not.toBe("pending");
    expect(countEngages()).toBe(engagesBefore + attempt);
    if (outcome === "engaged") {
      return;
    }
    expect(
      attempt,
      "engage kept failing closed on late lease ACK",
    ).toBeLessThan(3);
    await dismissExpired();
  }
}

function assertZeroUnexpectedBrowserErrors(
  pageErrors: readonly string[],
  consoleErrors: readonly string[],
): void {
  expect(pageErrors).toEqual([]);
  const unexpected = consoleErrors.filter(
    (msg) =>
      !/^Failed to load resource: the server responded with a status of 40[39] \((Conflict|Forbidden)\)$/.test(
        msg,
      ),
  );
  expect(unexpected).toEqual([]);
}

test.describe("Human-operator multi-vehicle Playwright journeys (M5.2 #153)", () => {
  // spec: cop-ui / Full-stack headless browser COP end-to-end verification and visual legibility
  // spec: cop-ui / Screen-space contact reticle, range/bearing callouts, and scale-aware LOD/density declutter overlay
  // spec: uxs-control / Lease-bound at-most-once #84 velocity teleop with LinkTier and authority safety gates
  test("takes manual control of an orbiting vehicle, stops it in Hold Position, and switches to a second orbiting vehicle with from #<id> separation callouts", async ({
    copStack,
  }) => {
    const { page, info } = copStack;
    const readHudFrame = await installSafetyHudFrameSpy(page);
    const commandPosts: Array<Record<string, unknown>> = [];
    const teleopPosts: Array<Record<string, unknown>> = [];

    page.on("request", (req) => {
      if (req.method() !== "POST") {
        return;
      }
      const pathname = new URL(req.url()).pathname;
      const body = (req.postDataJSON() ?? {}) as Record<string, unknown>;
      if (pathname === "/control/command") {
        commandPosts.push(body);
      } else if (pathname === "/control/teleop") {
        teleopPosts.push(body);
      }
    });

    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(info.baseURL);
    await expect(page.getByTestId("fleet-nominal-badge")).toHaveText(
      "FLEET NOMINAL (3)",
      { timeout: 15_000 },
    );

    // Global #41 workspace hotkeys and #43 Diagnostics local parameter staging trigger zero /control/* calls.
    for (const key of [
      "1",
      "d",
      "b",
      "k",
      "g",
      "2",
      "1",
      "c",
      "h",
      "t",
      "Escape",
    ]) {
      await page.keyboard.press(key);
    }
    await page.getByTestId("workspace-tab-bench").click();
    await page.getByTestId("bench-tuning-toggle").click();
    await page
      .locator('[data-param-key="uxs.control.heading_kp"] input[type="number"]')
      .fill("3.4");
    await expect(page.getByTestId("bench-staged-count")).toHaveText("1 staged");
    expect(commandPosts).toHaveLength(0);
    expect(teleopPosts).toHaveLength(0);

    // Open Vehicle split view on orbiting Quadcopter #1; unengaged movement key emits zero teleop posts.
    await page.goto(`${info.baseURL}/#mode=pilot&pilot=split`);
    const panel = page.getByTestId("control-panel");
    const cmdStatus = page.getByTestId("control-command-status");
    const seenCommandIds = new Set<string>();
    await page
      .locator(
        `[data-testid="filmstrip-item"][data-entity-id="${info.vehicles.quadcopter}"]`,
      )
      .click();
    await expect(panel).toHaveAttribute("data-sysid", "1");
    await page.keyboard.press("w");
    expect(teleopPosts).toHaveLength(0);

    await page.getByTestId("show-fleet-btn").click();
    await expect
      .poll(async () => {
        const frame = await readHudFrame();
        const quad = getUniqueVehicleCallout(frame, "#1 quadcopter");
        const rover = getUniqueVehicleCallout(frame, "#2 rover");
        const boat = getUniqueVehicleCallout(frame, "#3 surface-boat");
        const hasSelfZero = frame.texts.some(
          (t) => t.text === "0m 000°" || t.text.startsWith("from #1 · 0m"),
        );
        return (
          !hasSelfZero &&
          quad !== null &&
          hasZeroSelfRangeOnCallout(quad) &&
          /^\d+\.\dm\/s · 30\.0m$/.test(quad.line2 ?? "") &&
          rover !== null &&
          /^from #1 · [1-9]\d*m \d{3}°$/.test(rover.line3 ?? "") &&
          boat !== null &&
          /^from #1 · [1-9]\d*m \d{3}°$/.test(boat.line3 ?? "")
        );
      })
      .toBe(true);

    // Prepare SurfaceBoat #3 in Teleop Mode (keeping Rover #2 orbiting untouched in Auto Mode) so both #1 and #3
    // have an enabled Engage Teleop button during the held-Space target-switch cancellation test.
    await page.keyboard.press("3");
    await expect(panel).toHaveAttribute("data-sysid", "3");
    await expect(page.getByTestId("cmd-mode-teleop")).toBeEnabled({
      timeout: 5_000,
    });
    const priorBoatTeleopCmdId = await readCurrentCommandId(cmdStatus);
    await page.getByTestId("cmd-mode-teleop").click();
    await awaitSettledCommand(
      cmdStatus,
      priorBoatTeleopCmdId,
      seenCommandIds,
      "confirmed",
    );
    await expect(panel).toHaveAttribute("data-authority", "companion-teleop");
    await expect(page.getByTestId("teleop-engage-btn")).toBeEnabled();

    await page.keyboard.press("1");
    await expect(panel).toHaveAttribute("data-sysid", "1");
    await expect(page.getByTestId("cmd-mode-teleop")).toBeEnabled({
      timeout: 5_000,
    });
    const priorQuadTeleopCmdId = await readCurrentCommandId(cmdStatus);
    await page.getByTestId("cmd-mode-teleop").click();
    await awaitSettledCommand(
      cmdStatus,
      priorQuadTeleopCmdId,
      seenCommandIds,
      "confirmed",
    );
    await expect(panel).toHaveAttribute("data-authority", "companion-teleop");
    await expect(page.getByTestId("teleop-engage-btn")).toBeEnabled();
    expect(teleopPosts).toHaveLength(0);

    await page.waitForTimeout(250);
    await settlePilotCanvasPaint(page);

    // Held Space on #1 cancelled when switching to eligible #3 (Engage enabled): release emits 0 Engage requests,
    // and a subsequent fresh Space press on #3 engages #3 cleanly (+1 per activation).
    await page.getByTestId("teleop-engage-btn").focus();
    await page.keyboard.down(" ");
    await page.keyboard.press("3");
    await expect(panel).toHaveAttribute("data-sysid", "3");
    await expect(page.getByTestId("teleop-engage-btn")).toBeEnabled();
    await page.keyboard.up(" ");
    await page.waitForTimeout(80);
    await settlePilotCanvasPaint(page);
    await expect(panel).toHaveAttribute("data-engaged", "false");
    expect(teleopPosts.filter((p) => p.engage === true)).toHaveLength(0);

    await engageTeleopResilient(page, panel, 3, teleopPosts, async () => {
      await page.getByTestId("teleop-engage-btn").focus();
      await page.keyboard.press(" ");
    });
    expect(
      teleopPosts.filter((p) => p.sysid === 1 && p.engage === true),
    ).toHaveLength(0);
    await page.getByTestId("teleop-engage-btn").click();
    await expect(panel).toHaveAttribute("data-engaged", "false");

    await page.keyboard.press("1");
    await expect(panel).toHaveAttribute("data-sysid", "1");
    await settlePilotCanvasPaint(page);

    // Engage manual control on #1, drive forward at 4.0 m/s, verify key release slows #1 to 0.0 m/s BEFORE clicking Hold Position, then command Hold Position.
    await engageTeleopResilient(page, panel, 1, teleopPosts, () =>
      page.getByTestId("teleop-engage-btn").click(),
    );
    await expect(page.getByTestId("teleop-velocity-pad")).toBeFocused();
    await page.keyboard.down("w");
    await expect(page.getByTestId("teleop-axes-readout")).toContainText(
      "vx: 4.0 m/s",
    );
    await expect
      .poll(
        () =>
          teleopPosts.filter(
            (p) => p.sysid === 1 && p.vx === 4 && p.stop !== true,
          ).length,
      )
      .toBeGreaterThanOrEqual(4);
    await expect(page.getByTestId("hud-readout-gs").locator("dd")).toHaveText(
      "4.0 m/s",
      { timeout: 5_000 },
    );

    await page.keyboard.up("w");
    await expect(page.getByTestId("teleop-axes-readout")).toContainText(
      "vx: 0.0 m/s",
    );
    await expect(page.getByTestId("hud-readout-gs").locator("dd")).toHaveText(
      "0.0 m/s",
      { timeout: 5_000 },
    );

    const priorQuadHoldCmdId = await readCurrentCommandId(cmdStatus);
    await page.getByTestId("cmd-hold-position").click();
    await awaitSettledCommand(
      cmdStatus,
      priorQuadHoldCmdId,
      seenCommandIds,
      "confirmed",
    );
    await expect(page.getByTestId("hud-readout-gs").locator("dd")).toHaveText(
      "0.0 m/s",
      { timeout: 5_000 },
    );

    let stoppedQuadNed: readonly [number, number, number] = [0, 0, -30];
    await expect
      .poll(async () => {
        const st = await queryVehicleGraphState(
          info.baseURL,
          info.vehicles.quadcopter,
        );
        if (
          !st ||
          st.mode !== "hold-position" ||
          Math.hypot(st.vel[0], st.vel[1], st.vel[2]) >= 1e-4
        ) {
          return false;
        }
        stoppedQuadNed = st.ned;
        return true;
      })
      .toBe(true);

    // Select still-orbiting Rover #2: coordinate-associate stopped #1's "0.0m/s · 30.0m" and "from #2 · ..." lines, and exclude any self-range on #2.
    await page.getByTestId("show-fleet-btn").click();
    await page
      .locator(
        `[data-testid="filmstrip-item"][data-entity-id="${info.vehicles.rover}"]`,
      )
      .click();
    await expect(panel).toHaveAttribute("data-sysid", "2");
    await expect(page.getByTestId("cmd-mode-autonomous")).toHaveClass(
      /\bmode-active\b/,
    );
    await expect
      .poll(async () => {
        const frame = await readHudFrame();
        const quad = getUniqueVehicleCallout(frame, "#1 quadcopter");
        const rover = getUniqueVehicleCallout(frame, "#2 rover");
        const boat = getUniqueVehicleCallout(frame, "#3 surface-boat");
        const hasSelfZero = frame.texts.some(
          (t) => t.text === "0m 000°" || t.text.startsWith("from #2 · 0m"),
        );
        return (
          !hasSelfZero &&
          quad !== null &&
          quad.line2 === "0.0m/s · 30.0m" &&
          /^from #2 · [1-9]\d*m \d{3}°$/.test(quad.line3 ?? "") &&
          rover !== null &&
          hasZeroSelfRangeOnCallout(rover) &&
          /^\d+\.\dm\/s · 0\.0m$/.test(rover.line2 ?? "") &&
          boat !== null &&
          /^from #2 · [1-9]\d*m \d{3}°$/.test(boat.line3 ?? "")
        );
      })
      .toBe(true);

    const laterQuad = await queryVehicleGraphState(
      info.baseURL,
      info.vehicles.quadcopter,
    );
    expect(laterQuad).not.toBeNull();
    expect(
      Math.hypot(
        laterQuad!.ned[0] - stoppedQuadNed[0],
        laterQuad!.ned[1] - stoppedQuadNed[1],
      ),
    ).toBeLessThan(0.05);

    // Tether stopped #1 while #2 stays selected at Minimal labels (100% tactical declutter): #1 keeps 2-backing 0.0m/s callout with zero self-range, and #2's callout draws "from #1 · ...".
    await page
      .locator(
        `[data-testid="filmstrip-item"][data-entity-id="${info.vehicles.quadcopter}"]`,
      )
      .click();
    const tetherBtn = page.getByRole("button", { name: /^Tether/ });
    await tetherBtn.click();
    await expect(tetherBtn).toHaveAttribute("aria-pressed", "true");
    await page
      .locator(
        `[data-testid="filmstrip-item"][data-entity-id="${info.vehicles.rover}"]`,
      )
      .click();
    await page.getByTestId("layers-view-toggle").click();
    await page.locator('[data-declutter-level="tactical"]').click();
    await expect
      .poll(async () => {
        const frame = await readHudFrame();
        const quad = getUniqueVehicleCallout(frame, "#1 quadcopter");
        const rover = getUniqueVehicleCallout(frame, "#2 rover");
        const hasSelfZero = frame.texts.some(
          (t) => t.text === "0m 000°" || t.text.startsWith("from #1 · 0m"),
        );
        return (
          !hasSelfZero &&
          quad !== null &&
          quad.backingsCount === 2 &&
          quad.line2 === "0.0m/s · 30.0m" &&
          hasZeroSelfRangeOnCallout(quad) &&
          rover !== null &&
          /^\d+\.\dm\/s · 0\.0m$/.test(rover.line2 ?? "") &&
          /^from #1 · [1-9]\d*m \d{3}°$/.test(rover.line3 ?? "")
        );
      })
      .toBe(true);

    await page.locator('[data-declutter-level="none"]').click();
    await page.getByTestId("layers-view-close").click();
    await tetherBtn.click();

    // Colliding sysid=1 peer disambiguates separation prefix as "from #1 (127.0.0.1:<port>) · ..." on non-selected vehicles while selected #1 omits self-range.
    await copStack.spawnCollidingPeer(1);
    await expect(page.getByTestId("filmstrip-item")).toHaveCount(5, {
      timeout: 10_000,
    });
    await page
      .locator(
        `[data-testid="filmstrip-item"][data-entity-id="${info.vehicles.quadcopter}"]`,
      )
      .click();
    await page.getByTestId("show-fleet-btn").click();
    await expect
      .poll(async () => {
        const frame = await readHudFrame();
        const quadClusters = getCalloutClustersByCallsign(
          frame,
          "#1 quadcopter",
        );
        const rover = getUniqueVehicleCallout(frame, "#2 rover");
        if (quadClusters.length !== 2 || !rover) {
          return false;
        }
        const disambiguatedRe =
          /^from #1 \(127\.0\.0\.1:\d+\) · [1-9]\d*m \d{3}°$/;
        const selfQuads = quadClusters.filter((c) =>
          hasZeroSelfRangeOnCallout(c),
        );
        const peerQuads = quadClusters.filter((c) =>
          disambiguatedRe.test(c.line3 ?? ""),
        );
        return (
          selfQuads.length === 1 &&
          peerQuads.length === 1 &&
          disambiguatedRe.test(rover.line3 ?? "")
        );
      })
      .toBe(true);

    assertZeroUnexpectedBrowserErrors(
      copStack.pageErrors,
      copStack.consoleErrors,
    );
  });

  // spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
  // spec: cop-ui / Full-stack headless browser COP end-to-end verification and visual legibility
  // spec: uxs-control / ADR-111 non-retrying #76 COMMAND_LONG execution, #77 COMMAND_ACK correlation, and preemption
  test("verifies Auto Mode boot across all cruising vehicles, transitions Auto <-> Hold <-> Teleop, and resumes autonomous orbit smoothly without teleporting", async ({
    copStack,
  }) => {
    const { page, info } = copStack;
    const teleopPosts: Array<Record<string, unknown>> = [];
    const ws1QuadSamples: Array<{
      readonly ned: readonly [number, number, number];
      readonly vel: readonly [number, number, number];
    }> = [];
    let captureWs1Quad = false;

    page.on("request", (req) => {
      if (
        req.method() === "POST" &&
        new URL(req.url()).pathname === "/control/teleop"
      ) {
        teleopPosts.push((req.postDataJSON() ?? {}) as Record<string, unknown>);
      }
    });

    page.on("websocket", (ws) => {
      if (!new URL(ws.url()).pathname.endsWith("/ws/telemetry")) {
        return;
      }
      ws.on("framereceived", (frame) => {
        if (!captureWs1Quad) {
          return;
        }
        const raw =
          typeof frame.payload === "string"
            ? frame.payload
            : frame.payload.toString("utf8");
        if (!raw.includes('"msg_id":32')) {
          return;
        }
        try {
          const env = JSON.parse(raw) as {
            payload?: {
              sysid?: unknown;
              msg_id?: unknown;
              ned_xyz?: unknown;
              ned_vel?: unknown;
            };
          };
          const p = env.payload;
          if (
            p?.sysid === 1 &&
            p.msg_id === 32 &&
            Array.isArray(p.ned_xyz) &&
            p.ned_xyz.length === 3 &&
            Array.isArray(p.ned_vel) &&
            p.ned_vel.length === 3
          ) {
            ws1QuadSamples.push({
              ned: [
                Number(p.ned_xyz[0]),
                Number(p.ned_xyz[1]),
                Number(p.ned_xyz[2]),
              ],
              vel: [
                Number(p.ned_vel[0]),
                Number(p.ned_vel[1]),
                Number(p.ned_vel[2]),
              ],
            });
          }
        } catch {
          // Ignore non-JSON frames.
        }
      });
    });

    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(`${info.baseURL}/#mode=pilot&pilot=split`);
    await expect(page.getByTestId("fleet-nominal-badge")).toHaveText(
      "FLEET NOMINAL (3)",
      { timeout: 15_000 },
    );

    const panel = page.getByTestId("control-panel");
    const cmdStatus = page.getByTestId("control-command-status");
    const engageBtn = page.getByTestId("teleop-engage-btn");
    const seenCommandIds = new Set<string>();

    // 1. All 3 cruising vehicles boot armed in Auto Mode (never Teleop Mode).
    for (const [sysid, entityId] of [
      ["1", info.vehicles.quadcopter],
      ["2", info.vehicles.rover],
      ["3", info.vehicles.surfaceBoat],
    ] as const) {
      await page
        .locator(`[data-testid="filmstrip-item"][data-entity-id="${entityId}"]`)
        .click();
      await expect(panel).toHaveAttribute("data-sysid", sysid);
      await expect(panel).toHaveAttribute(
        "data-authority",
        "companion-autonomous",
      );
      await expect(page.getByTestId("authority-badge")).toHaveText(
        "Autonomous mode active",
      );
      await expect(page.getByTestId("cmd-mode-autonomous")).toHaveClass(
        /\bmode-active\b/,
      );
      await expect(page.getByTestId("cmd-mode-teleop")).not.toHaveClass(
        /\bmode-active\b/,
      );
      await expect(engageBtn).toBeDisabled();
      await expect(page.getByTestId("teleop-pad-hint")).toHaveText(
        "Autonomous mode active · switch to Teleop Mode to engage",
      );
    }

    // 2. Transition SurfaceBoat #3 (with cross-current) and Quadcopter #1 to Hold Position -> stationary 0.0 m/s.
    const priorBoatHoldId = await readCurrentCommandId(cmdStatus);
    await page.getByTestId("cmd-hold-position").click();
    await awaitSettledCommand(
      cmdStatus,
      priorBoatHoldId,
      seenCommandIds,
      "confirmed",
    );
    await expect
      .poll(async () => {
        const st = await queryVehicleGraphState(
          info.baseURL,
          info.vehicles.surfaceBoat,
        );
        return (
          st !== null &&
          st.mode === "hold-position" &&
          Math.hypot(st.vel[0], st.vel[1], st.vel[2]) < 1e-4
        );
      })
      .toBe(true);

    await page
      .locator(
        `[data-testid="filmstrip-item"][data-entity-id="${info.vehicles.quadcopter}"]`,
      )
      .click();
    await expect(panel).toHaveAttribute("data-sysid", "1");
    const priorQuadHold1Id = await readCurrentCommandId(cmdStatus);
    await page.getByTestId("cmd-hold-position").click();
    await awaitSettledCommand(
      cmdStatus,
      priorQuadHold1Id,
      seenCommandIds,
      "confirmed",
    );
    await expect(panel).toHaveAttribute("data-authority", "companion-teleop");
    await expect(page.getByTestId("cmd-mode-autonomous")).not.toHaveClass(
      /\bmode-active\b/,
    );
    await expect(page.getByTestId("cmd-mode-teleop")).not.toHaveClass(
      /\bmode-active\b/,
    );

    let initialHoldNed: readonly [number, number, number] = [0, 0, -30];
    await expect
      .poll(async () => {
        const st = await queryVehicleGraphState(
          info.baseURL,
          info.vehicles.quadcopter,
        );
        if (
          !st ||
          st.mode !== "hold-position" ||
          Math.hypot(st.vel[0], st.vel[1], st.vel[2]) >= 1e-4
        ) {
          return false;
        }
        initialHoldNed = st.ned;
        return true;
      })
      .toBe(true);

    // 3. Switch Quadcopter #1 to Teleop Mode + Engage Teleop; verify Enter auto-repeat and stalled-renewal Space safety.
    const priorQuadTeleopId = await readCurrentCommandId(cmdStatus);
    await page.getByTestId("cmd-mode-teleop").click();
    await awaitSettledCommand(
      cmdStatus,
      priorQuadTeleopId,
      seenCommandIds,
      "confirmed",
    );
    await expect(page.getByTestId("cmd-mode-teleop")).toHaveClass(
      /\bmode-active\b/,
    );
    await expect(page.getByTestId("authority-badge")).toHaveText(
      "Manual control ready",
    );

    await settlePilotCanvasPaint(page);
    await engageTeleopResilient(page, panel, 1, teleopPosts, () =>
      engageBtn.click(),
    );
    await engageBtn.focus();
    const engagesBeforeEnter = teleopPosts.filter(
      (p) => p.sysid === 1 && p.engage === true,
    ).length;
    const stopsBeforeEnter = teleopPosts.filter(
      (p) => p.sysid === 1 && p.stop === true,
    ).length;
    await page.keyboard.down("Enter");
    await expect(panel).toHaveAttribute("data-engaged", "false");
    await page.keyboard.down("Enter");
    await page.keyboard.up("Enter");
    await settlePilotCanvasPaint(page);
    expect(
      teleopPosts.filter((p) => p.sysid === 1 && p.stop === true && p.vx === 0)
        .length,
    ).toBe(stopsBeforeEnter + 1);
    expect(
      teleopPosts.filter((p) => p.sysid === 1 && p.engage === true).length,
    ).toBe(engagesBeforeEnter);

    await engageTeleopResilient(page, panel, 1, teleopPosts, () =>
      engageBtn.click(),
    );
    const spaceSession = teleopPosts
      .filter((p) => p.sysid === 1 && p.engage === true)
      .at(-1)?.session;
    expect(typeof spaceSession).toBe("string");
    let failRenewals = true;
    const stalledRenewals: Array<() => void> = [];
    const activeStalls: Promise<void>[] = [];
    const stallRoute = async (
      route: Parameters<Parameters<typeof page.route>[1]>[0],
    ): Promise<void> => {
      const parsed = route.request().postData()
        ? (JSON.parse(route.request().postData()!) as {
            engage?: boolean;
            stop?: boolean;
          })
        : {};
      if (failRenewals && !parsed.engage && !parsed.stop) {
        const done = (async () => {
          await new Promise<void>((resolve) => {
            stalledRenewals.push(resolve);
          });
          await route.fulfill({
            status: 409,
            contentType: "application/json",
            body: JSON.stringify({
              code: "lease_expired",
              message: "simulated renewal stall",
            }),
          });
        })();
        activeStalls.push(done);
        await done;
        return;
      }
      await route.continue();
    };
    await page.route("**/control/teleop", stallRoute);
    try {
      await engageBtn.focus();
      const engagesBeforeSpace = teleopPosts.filter(
        (p) => p.sysid === 1 && p.engage === true,
      ).length;
      const stopsBeforeSpace = teleopPosts.filter(
        (p) => p.sysid === 1 && p.stop === true,
      ).length;
      await page.keyboard.down(" ");
      await expect(panel).toHaveAttribute("data-engaged", "false", {
        timeout: 2_000,
      });
      await page.keyboard.up(" ");
      await settlePilotCanvasPaint(page);
      expect(
        teleopPosts.filter((p) => p.sysid === 1 && p.engage === true).length,
      ).toBe(engagesBeforeSpace);
      const stops = teleopPosts.filter((p) => p.sysid === 1 && p.stop === true);
      expect(stops.length).toBe(stopsBeforeSpace + 1);
      expect(stops.at(-1)?.session).toBe(spaceSession);
    } finally {
      failRenewals = false;
      while (stalledRenewals.length > 0) {
        stalledRenewals.shift()?.();
      }
      await Promise.allSettled(activeStalls);
      await page.unroute("**/control/teleop", stallRoute);
    }

    // 4. Displace Quadcopter #1 > 8 m in Teleop Mode, hold stationary, then switch back to Auto Mode and verify teleport-free orbit resumption.
    await engageTeleopResilient(page, panel, 1, teleopPosts, () =>
      engageBtn.click(),
    );
    await page.keyboard.down("w");
    await expect
      .poll(
        async () => {
          const st = await queryVehicleGraphState(
            info.baseURL,
            info.vehicles.quadcopter,
          );
          return st
            ? Math.hypot(
                st.ned[0] - initialHoldNed[0],
                st.ned[1] - initialHoldNed[1],
              )
            : 0;
        },
        { timeout: 10_000 },
      )
      .toBeGreaterThan(8.0);
    await page.keyboard.up("w");
    await page.keyboard.press("Escape");
    await expect(panel).toHaveAttribute("data-engaged", "false");

    const priorDisplacedHoldId = await readCurrentCommandId(cmdStatus);
    await page.getByTestId("cmd-hold-position").click();
    await awaitSettledCommand(
      cmdStatus,
      priorDisplacedHoldId,
      seenCommandIds,
      "confirmed",
    );
    let displacedHoldNed: readonly [number, number, number] = [0, 0, -30];
    await expect
      .poll(async () => {
        const st = await queryVehicleGraphState(
          info.baseURL,
          info.vehicles.quadcopter,
        );
        if (
          !st ||
          st.mode !== "hold-position" ||
          Math.hypot(st.vel[0], st.vel[1], st.vel[2]) >= 1e-4
        ) {
          return false;
        }
        displacedHoldNed = st.ned;
        return true;
      })
      .toBe(true);
    expect(
      Math.hypot(
        displacedHoldNed[0] - initialHoldNed[0],
        displacedHoldNed[1] - initialHoldNed[1],
      ),
    ).toBeGreaterThan(8.0);

    ws1QuadSamples.length = 0;
    captureWs1Quad = true;
    const priorAutoResumeId = await readCurrentCommandId(cmdStatus);
    await page.getByTestId("cmd-mode-autonomous").click();
    await awaitSettledCommand(
      cmdStatus,
      priorAutoResumeId,
      seenCommandIds,
      "confirmed",
    );
    await expect(panel).toHaveAttribute(
      "data-authority",
      "companion-autonomous",
    );
    await expect(page.getByTestId("cmd-mode-autonomous")).toHaveClass(
      /\bmode-active\b/,
    );

    let firstMovingSample: {
      readonly ned: readonly [number, number, number];
      readonly vel: readonly [number, number, number];
    } | null = null;
    await expect
      .poll(() => {
        firstMovingSample =
          ws1QuadSamples.find((s) => Math.hypot(s.vel[0], s.vel[1]) > 3.0) ??
          null;
        return firstMovingSample !== null;
      })
      .toBe(true);
    captureWs1Quad = false;
    expect(
      Math.hypot(
        firstMovingSample!.ned[0] - displacedHoldNed[0],
        firstMovingSample!.ned[1] - displacedHoldNed[1],
      ),
    ).toBeLessThan(1.5);

    let firstResumedNed: readonly [number, number, number] | null = null;
    await expect
      .poll(async () => {
        const st = await queryVehicleGraphState(
          info.baseURL,
          info.vehicles.quadcopter,
        );
        if (
          !st ||
          st.mode !== "autonomous-velocity" ||
          st.authority !== "companion-autonomous" ||
          Math.hypot(st.vel[0], st.vel[1]) < 3.0
        ) {
          return false;
        }
        firstResumedNed = st.ned;
        return true;
      })
      .toBe(true);

    await expect
      .poll(
        async () => {
          const st = await queryVehicleGraphState(
            info.baseURL,
            info.vehicles.quadcopter,
          );
          if (
            !st ||
            st.mode !== "autonomous-velocity" ||
            st.authority !== "companion-autonomous" ||
            Math.hypot(st.vel[0], st.vel[1]) < 3.0
          ) {
            return 0;
          }
          return Math.hypot(
            st.ned[0] - firstResumedNed![0],
            st.ned[1] - firstResumedNed![1],
          );
        },
        { timeout: 6_000 },
      )
      .toBeGreaterThan(1.5);

    assertZeroUnexpectedBrowserErrors(
      copStack.pageErrors,
      copStack.consoleErrors,
    );
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  // spec: cop-ui / Full-stack headless browser COP end-to-end verification and visual legibility
  // spec: uxs-control / ADR-111 non-retrying #76 COMMAND_LONG execution, #77 COMMAND_ACK correlation, and preemption
  test("exercises Option-B 600 ms Hold to Arm and state-aware Disarm on sitl-local while disabling Arm/Disarm with hardware-switch copy on non-SITL links", async ({
    copStack,
  }) => {
    const { page, info } = copStack;
    const commandPosts: Array<Record<string, unknown>> = [];
    const seenCommandIds = new Set<string>();

    page.on("request", (req) => {
      if (
        req.method() === "POST" &&
        new URL(req.url()).pathname === "/control/command"
      ) {
        commandPosts.push(
          (req.postDataJSON() ?? {}) as Record<string, unknown>,
        );
      }
    });

    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(`${info.baseURL}/#mode=pilot&pilot=split`);
    await expect(page.getByTestId("fleet-nominal-badge")).toHaveText(
      "FLEET NOMINAL (3)",
      { timeout: 15_000 },
    );

    const panel = page.getByTestId("control-panel");
    const cmdStatus = page.getByTestId("control-command-status");
    const quadVehicleKey = info.vehicles.quadcopter.split(".").at(-1)!;

    // 1. Non-SITL Rover #2 (mesh-high-rate) and SurfaceBoat #3 (direct-bench) disable Disarm with "Use RC hardware arm switch" and omit SITL Lab.
    for (const [sysid, tier, entityId] of [
      ["2", "mesh-high-rate", info.vehicles.rover],
      ["3", "direct-bench", info.vehicles.surfaceBoat],
    ] as const) {
      await page
        .locator(`[data-testid="filmstrip-item"][data-entity-id="${entityId}"]`)
        .click();
      await expect(panel).toHaveAttribute("data-sysid", sysid);
      await expect(panel).toHaveAttribute("data-link-tier", tier);
      await expect(page.getByTestId("sitl-lab-toggle")).toHaveCount(0);
      await expect(page.getByTestId("cmd-disarm")).toBeDisabled();
      await expect(page.getByTestId("control-arm-switch-reason")).toHaveText(
        "Use RC hardware arm switch",
      );
    }

    // 2. Airborne Quadcopter #1 on sitl-local: isolated hazard slot, guarded 600 ms Hold to Disarm, 0-request cancellation guards, and 600 ms Hold to Arm.
    await page
      .locator(
        `[data-testid="filmstrip-item"][data-entity-id="${info.vehicles.quadcopter}"]`,
      )
      .click();
    await expect(panel).toHaveAttribute("data-sysid", "1");
    await expect(panel).toHaveAttribute("data-link-tier", "sitl-local");
    await expect(page.getByTestId("control-arm-switch-reason")).toHaveCount(0);

    const disarmBtn = page.getByTestId("cmd-disarm");
    await expect(disarmBtn).toHaveAttribute("data-hold-mode", "hold");
    await expect(disarmBtn).toContainText("Hold to Disarm (Cuts Motors)");

    const hazardSeparation = await page.evaluate(() => {
      const disarmRect = document
        .querySelector('[data-testid="cmd-disarm"]')!
        .getBoundingClientRect();
      const autoRect = document
        .querySelector('[data-testid="cmd-mode-autonomous"]')!
        .getBoundingClientRect();
      const engageRect = document
        .querySelector('[data-testid="teleop-engage-btn"]')!
        .getBoundingClientRect();
      const gap = (a: DOMRect, b: DOMRect) =>
        Math.max(
          0,
          a.top - b.bottom,
          b.top - a.bottom,
          a.left - b.right,
          b.left - a.right,
        );
      return {
        height: disarmRect.height,
        gapFromAuto: gap(disarmRect, autoRect),
        gapFromEngage: gap(disarmRect, engageRect),
      };
    });
    expect(hazardSeparation.height).toBeGreaterThanOrEqual(36);
    expect(hazardSeparation.gapFromAuto).toBeGreaterThanOrEqual(12);
    expect(hazardSeparation.gapFromEngage).toBeGreaterThanOrEqual(12);

    // Single click and <600 ms hold->instant / instant->hold transitions emit 0 commands.
    await disarmBtn.click();
    expect(commandPosts).toHaveLength(0);
    await expect(page.getByTestId("armed-badge")).toHaveText("ARMED");

    await disarmBtn.hover();
    await page.mouse.down();
    await expect(disarmBtn).toHaveAttribute("data-holding", "true");
    await copStack.setLocalKinematics(1, [24, -14, -0.1], [0, 0, 0]);
    await expect(disarmBtn).toHaveAttribute("data-hold-mode", "instant", {
      timeout: 3_000,
    });
    await page.mouse.up();
    await page.waitForTimeout(620);
    expect(commandPosts).toHaveLength(0);

    await disarmBtn.hover();
    await page.mouse.down();
    await copStack.setLocalKinematics(1, [24, -14, -30], [2, 0, 0]);
    await expect(disarmBtn).toHaveAttribute("data-hold-mode", "hold", {
      timeout: 3_000,
    });
    await page.waitForTimeout(650);
    await page.mouse.up();
    expect(commandPosts).toHaveLength(0);
    await expect(page.getByTestId("armed-badge")).toHaveText("ARMED");

    // Full >=600 ms Hold to Disarm while airborne dispatches strictly 1 disarm to Quadcopter #1.
    const priorAirborneDisarmId = await readCurrentCommandId(cmdStatus);
    await disarmBtn.hover();
    await page.mouse.down();
    await expect(disarmBtn).toHaveAttribute("data-holding", "true");
    await page.waitForTimeout(650);
    await page.mouse.up();
    await expect(page.getByTestId("armed-badge")).toHaveText("DISARMED", {
      timeout: 5_000,
    });
    await awaitSettledCommand(
      cmdStatus,
      priorAirborneDisarmId,
      seenCommandIds,
      "confirmed",
    );
    expect(commandPosts).toHaveLength(1);
    expect(commandPosts[0]).toMatchObject({
      sysid: 1,
      vehicle_id: quadVehicleKey,
      action: "disarm",
    });

    // Early <600 ms release on Hold to Arm UXS #1 emits 0 requests through its full 600 ms deadline;
    // >=600 ms Space hold under prefers-reduced-motion keeps progress fill active and arms #1.
    const armBtn = page.getByTestId("cmd-arm");
    await expect(armBtn).toContainText("Hold to Arm UXS #1");
    await expect(armBtn).toBeEnabled();
    await armBtn.hover();
    await page.mouse.down();
    await expect(armBtn).toHaveAttribute("data-holding", "true");
    await page.waitForTimeout(60);
    await page.mouse.up();
    await expect(armBtn).toHaveAttribute("data-holding", "false");
    await page.waitForTimeout(620);
    expect(commandPosts).toHaveLength(1);
    await expect(page.getByTestId("armed-badge")).toHaveText("DISARMED");

    const priorArmId = await readCurrentCommandId(cmdStatus);
    await page.emulateMedia({ reducedMotion: "reduce" });
    await armBtn.focus();
    await page.keyboard.down(" ");
    await expect(armBtn).toHaveAttribute("data-holding", "true");
    const animName = await page
      .getByTestId("cmd-arm-progress")
      .evaluate((el) => window.getComputedStyle(el).animationName);
    expect(animName).not.toBe("none");
    await page.waitForTimeout(650);
    await page.keyboard.up(" ");
    await page.emulateMedia({ reducedMotion: "no-preference" });
    await expect(page.getByTestId("armed-badge")).toHaveText("ARMED", {
      timeout: 5_000,
    });
    await awaitSettledCommand(
      cmdStatus,
      priorArmId,
      seenCommandIds,
      "confirmed",
    );
    expect(commandPosts).toHaveLength(2);
    expect(commandPosts[1]).toMatchObject({
      sysid: 1,
      vehicle_id: quadVehicleKey,
      action: "arm",
    });

    // Grounded Quadcopter #1 switches to state-aware instant Disarm, then direct-bench disables Arm cleanly with 0 overflow across desktop and 200% zoom.
    await copStack.setLocalKinematics(1, [24, -14, -0.1], [0, 0, 0]);
    await expect(disarmBtn).toHaveAttribute("data-hold-mode", "instant", {
      timeout: 3_000,
    });
    const priorGroundedDisarmId = await readCurrentCommandId(cmdStatus);
    await disarmBtn.click();
    await expect(page.getByTestId("armed-badge")).toHaveText("DISARMED", {
      timeout: 5_000,
    });
    await awaitSettledCommand(
      cmdStatus,
      priorGroundedDisarmId,
      seenCommandIds,
      "confirmed",
    );
    expect(commandPosts).toHaveLength(3);
    expect(commandPosts[2]).toMatchObject({
      sysid: 1,
      vehicle_id: quadVehicleKey,
      action: "disarm",
    });

    await copStack.setLinkTier(1, "direct-bench");
    await expect(panel).toHaveAttribute("data-link-tier", "direct-bench", {
      timeout: 5_000,
    });
    await expect(armBtn).toBeDisabled();
    await expect(disarmBtn).toBeDisabled();
    await expect(page.getByTestId("control-arm-switch-reason")).toHaveText(
      "Use RC hardware arm switch",
    );

    for (const vp of [
      { width: 1024, height: 768 },
      { width: 1440, height: 900 },
      { width: 720, height: 450 },
      { width: 512, height: 384 },
    ]) {
      await page.setViewportSize(vp);
      await expect
        .poll(() =>
          page.evaluate(
            () => document.documentElement.scrollWidth - window.innerWidth,
          ),
        )
        .toBeLessThanOrEqual(0);
    }

    // Restore sitl-local on disarmed #1 and unload primary page before opening coarse-pointer touch context.
    await copStack.setLinkTier(1, "sitl-local");
    await expect(panel).toHaveAttribute("data-link-tier", "sitl-local", {
      timeout: 5_000,
    });
    await page.goto("about:blank");

    const coarseCtx = await page
      .context()
      .browser()!
      .newContext({
        hasTouch: true,
        isMobile: true,
        viewport: { width: 1024, height: 768 },
      });
    try {
      const coarsePage = await coarseCtx.newPage();
      const coarseCommands: Array<Record<string, unknown>> = [];
      coarsePage.on("request", (req) => {
        if (
          req.method() === "POST" &&
          new URL(req.url()).pathname === "/control/command"
        ) {
          coarseCommands.push(
            (req.postDataJSON() ?? {}) as Record<string, unknown>,
          );
        }
      });
      await coarsePage.goto(`${info.baseURL}/#mode=pilot&pilot=split`);
      await expect(coarsePage.getByTestId("stream-pill-fleet")).toContainText(
        "synced",
        { timeout: 15_000 },
      );
      await coarsePage
        .locator(
          `[data-testid="filmstrip-item"][data-entity-id="${info.vehicles.quadcopter}"]`,
        )
        .tap();
      await expect(coarsePage.getByTestId("control-panel")).toHaveAttribute(
        "data-sysid",
        "1",
      );
      const coarseArmBtn = coarsePage.getByTestId("cmd-arm");
      await expect(coarseArmBtn).toBeEnabled({ timeout: 5_000 });
      const coarseMetrics = await coarsePage.evaluate(() => {
        const disarmRect = document
          .querySelector('[data-testid="cmd-disarm"]')!
          .getBoundingClientRect();
        const autoRect = document
          .querySelector('[data-testid="cmd-mode-autonomous"]')!
          .getBoundingClientRect();
        const gap = (a: DOMRect, b: DOMRect) =>
          Math.max(
            0,
            a.top - b.bottom,
            b.top - a.bottom,
            a.left - b.right,
            b.left - a.right,
          );
        return {
          matchesCoarse: window.matchMedia("(pointer: coarse)").matches,
          width: disarmRect.width,
          height: disarmRect.height,
          gapFromAuto: gap(disarmRect, autoRect),
        };
      });
      expect(coarseMetrics.matchesCoarse).toBe(true);
      expect(coarseMetrics.width).toBeGreaterThanOrEqual(44);
      expect(coarseMetrics.height).toBeGreaterThanOrEqual(44);
      expect(coarseMetrics.gapFromAuto).toBeGreaterThanOrEqual(12);

      await coarsePage.evaluate(() => {
        const btn = document.querySelector(
          '[data-testid="cmd-arm"]',
        ) as HTMLButtonElement;
        const rect = btn.getBoundingClientRect();
        btn.dispatchEvent(
          new PointerEvent("pointerdown", {
            button: 0,
            isPrimary: true,
            pointerId: 77,
            pointerType: "touch",
            clientX: rect.left + rect.width / 2,
            clientY: rect.top + rect.height / 2,
            bubbles: true,
          }),
        );
      });
      await expect(coarseArmBtn).toHaveAttribute("data-holding", "true");

      await coarsePage.evaluate(() => {
        const btn = document.querySelector(
          '[data-testid="cmd-arm"]',
        ) as HTMLButtonElement;
        const rect = btn.getBoundingClientRect();
        window.dispatchEvent(
          new PointerEvent("pointermove", {
            isPrimary: true,
            pointerId: 77,
            pointerType: "touch",
            clientX: rect.right + 18,
            clientY: rect.top + rect.height / 2,
            bubbles: true,
          }),
        );
      });
      await expect(coarseArmBtn).toHaveAttribute("data-holding", "false");

      await coarsePage.waitForTimeout(640);
      await coarsePage.evaluate(() => {
        const btn = document.querySelector(
          '[data-testid="cmd-arm"]',
        ) as HTMLButtonElement;
        const rect = btn.getBoundingClientRect();
        window.dispatchEvent(
          new PointerEvent("pointerup", {
            button: 0,
            isPrimary: true,
            pointerId: 77,
            pointerType: "touch",
            clientX: rect.right + 18,
            clientY: rect.top + rect.height / 2,
            bubbles: true,
          }),
        );
      });
      expect(coarseCommands).toHaveLength(0);
      await expect(coarsePage.getByTestId("armed-badge")).toHaveText(
        "DISARMED",
      );
    } finally {
      await coarseCtx.close();
    }

    assertZeroUnexpectedBrowserErrors(
      copStack.pageErrors,
      copStack.consoleErrors,
    );
  });

  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  // spec: cop-ui / Full-stack headless browser COP end-to-end verification and visual legibility
  // spec: uxs-control / ADR-111 non-retrying #76 COMMAND_LONG execution, #77 COMMAND_ACK correlation, and preemption
  test("drives SITL Fault & Current Lab blackout, CRSF override 1/0, and cross-current from ControlPanel UI controls without unintended disarm or active-drift loss", async ({
    copStack,
  }) => {
    const { page, info } = copStack;
    const commandPosts: Array<Record<string, unknown>> = [];
    const teleopPosts: Array<Record<string, unknown>> = [];
    interface TelemetryEdge {
      readonly sysid: number;
      readonly kind: string;
      readonly armed: boolean;
      readonly authority: string;
      readonly prev_authority?: string;
      readonly companion_mode?: string;
      readonly companion_trunk_healthy?: boolean;
    }
    const telemetryEdges: TelemetryEdge[] = [];
    const seenCommandIds = new Set<string>();

    page.on("request", (req) => {
      if (req.method() !== "POST") {
        return;
      }
      const pathname = new URL(req.url()).pathname;
      const body = (req.postDataJSON() ?? {}) as Record<string, unknown>;
      if (pathname === "/control/command") {
        commandPosts.push(body);
      } else if (pathname === "/control/teleop") {
        teleopPosts.push(body);
      }
    });

    page.on("websocket", (ws) => {
      if (!new URL(ws.url()).pathname.endsWith("/ws/telemetry")) {
        return;
      }
      ws.on("framereceived", (frame) => {
        const raw =
          typeof frame.payload === "string"
            ? frame.payload
            : frame.payload.toString("utf8");
        if (!raw.includes('"bbops.telemetry.events.')) {
          return;
        }
        try {
          const env = JSON.parse(raw) as {
            type?: unknown;
            subject?: unknown;
            payload?: {
              sysid?: unknown;
              kind?: unknown;
              armed?: unknown;
              authority?: unknown;
              prev_authority?: unknown;
              companion_mode?: unknown;
              flags?: { companion_trunk_healthy?: unknown };
            };
          };
          if (
            env.type === "data" &&
            typeof env.subject === "string" &&
            env.subject.startsWith("bbops.telemetry.events.") &&
            env.payload &&
            typeof env.payload.sysid === "number" &&
            typeof env.payload.kind === "string" &&
            typeof env.payload.armed === "boolean" &&
            typeof env.payload.authority === "string"
          ) {
            telemetryEdges.push({
              sysid: env.payload.sysid,
              kind: env.payload.kind,
              armed: env.payload.armed,
              authority: env.payload.authority,
              ...(typeof env.payload.prev_authority === "string"
                ? { prev_authority: env.payload.prev_authority }
                : {}),
              ...(typeof env.payload.companion_mode === "string"
                ? { companion_mode: env.payload.companion_mode }
                : {}),
              ...(typeof env.payload.flags?.companion_trunk_healthy ===
              "boolean"
                ? {
                    companion_trunk_healthy:
                      env.payload.flags.companion_trunk_healthy,
                  }
                : {}),
            });
          }
        } catch {
          // Ignore non-JSON frames.
        }
      });
    });

    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(`${info.baseURL}/#mode=pilot&pilot=split`);
    await expect(page.getByTestId("fleet-nominal-badge")).toHaveText(
      "FLEET NOMINAL (3)",
      { timeout: 15_000 },
    );

    const panel = page.getByTestId("control-panel");
    const cmdStatus = page.getByTestId("control-command-status");
    const armedBadge = page.getByTestId("armed-badge");
    const gsReadout = page.getByTestId("hud-readout-gs").locator("dd");
    const preemptBanner = page.getByTestId("control-preemption-banner");

    await page
      .locator(
        `[data-testid="filmstrip-item"][data-entity-id="${info.vehicles.quadcopter}"]`,
      )
      .click();
    await expect(panel).toHaveAttribute("data-sysid", "1");
    await expect(panel).toHaveAttribute("data-link-tier", "sitl-local");
    await expect(armedBadge).toHaveText("ARMED");

    // 1. Enter Teleop Mode with neutral sticks (0.0 m/s), open SITL Fault & Current Lab, and apply [1.8, -2.4] once -> 3.0 m/s.
    const priorInitialTeleopId = await readCurrentCommandId(cmdStatus);
    await page.getByTestId("cmd-mode-teleop").click();
    await awaitSettledCommand(
      cmdStatus,
      priorInitialTeleopId,
      seenCommandIds,
      "confirmed",
    );
    await expect(gsReadout).toHaveText("0.0 m/s", { timeout: 5_000 });

    await page.getByTestId("sitl-lab-toggle").click();
    await expect(page.getByTestId("sitl-lab-drawer")).toBeVisible();
    await page.getByTestId("sitl-current-north").fill("1.8");
    await page.getByTestId("sitl-current-east").fill("-2.4");
    const priorCurrentApplyId = await readCurrentCommandId(cmdStatus);
    await page.getByTestId("sitl-current-apply-btn").click();
    await awaitSettledCommand(
      cmdStatus,
      priorCurrentApplyId,
      seenCommandIds,
      "confirmed",
    );
    expect(commandPosts).toHaveLength(2);
    expect(commandPosts[1]).toMatchObject({
      sysid: 1,
      action: "sitl-cross-current",
      param1: 1.8,
      param2: -2.4,
    });
    await expect(gsReadout).toHaveText("3.0 m/s", { timeout: 5_000 });
    await expect(armedBadge).toHaveText("ARMED");
    await expect
      .poll(async () => {
        const st = await queryVehicleGraphState(
          info.baseURL,
          info.vehicles.quadcopter,
        );
        return (
          st !== null &&
          st.armed &&
          st.mode === "teleop-velocity" &&
          st.authority === "companion-teleop" &&
          Math.abs(Math.hypot(st.vel[0], st.vel[1]) - 3.0) < 0.05
        );
      })
      .toBe(true);

    // 2. Trigger 350 ms Companion Blackout via UI drawer: check command status, ordered P4 -> P2 armed edges, latched preemption, ARMED intact, and stationary Hold (0.0 m/s).
    const edgesBeforeBlackout = telemetryEdges.length;
    const priorBlackoutId = await readCurrentCommandId(cmdStatus);
    await page.getByTestId("sitl-blackout-btn").click();
    await awaitSettledCommand(
      cmdStatus,
      priorBlackoutId,
      seenCommandIds,
      "confirmed",
      10_000,
    );
    await expect
      .poll(
        () => {
          const slice = telemetryEdges
            .slice(edgesBeforeBlackout)
            .filter((ev) => ev.sysid === 1 && ev.kind === "heartbeat_edge");
          if (slice.some((ev) => !ev.armed)) {
            return "unexpected-disarm";
          }
          const p4Idx = slice.findIndex(
            (ev) =>
              ev.armed &&
              ev.authority === "mcu-failsafe" &&
              ev.companion_mode === "hold-position" &&
              ev.companion_trunk_healthy === false,
          );
          if (p4Idx < 0) {
            return "awaiting-p4";
          }
          const p2Recovered = slice
            .slice(p4Idx + 1)
            .some(
              (ev) =>
                ev.armed &&
                ev.authority === "companion-teleop" &&
                ev.prev_authority === "mcu-failsafe" &&
                ev.companion_mode === "hold-position" &&
                ev.companion_trunk_healthy === true,
            );
          return p2Recovered ? "recovered" : "awaiting-p2";
        },
        { timeout: 10_000 },
      )
      .toBe("recovered");
    expect(commandPosts).toHaveLength(3);
    expect(commandPosts[2]).toMatchObject({
      sysid: 1,
      action: "sitl-companion-blackout",
      param1: 350,
    });
    await expect(panel).toHaveAttribute("data-authority", "companion-teleop", {
      timeout: 5_000,
    });
    await expect(preemptBanner).toBeVisible();
    await expect(preemptBanner).toHaveAttribute(
      "title",
      "P4 McuFailsafe · mcu-failsafe",
    );
    await expect(armedBadge).toHaveText("ARMED");
    await expect(gsReadout).toHaveText("0.0 m/s", { timeout: 5_000 });
    await expect
      .poll(async () => {
        const st = await queryVehicleGraphState(
          info.baseURL,
          info.vehicles.quadcopter,
        );
        return (
          st !== null &&
          st.armed &&
          st.authority === "companion-teleop" &&
          st.mode === "hold-position" &&
          Math.hypot(st.vel[0], st.vel[1], st.vel[2]) < 1e-4
        );
      })
      .toBe(true);

    // Explicitly select Teleop Mode -> 3.0 m/s drift returns without reapplying current!
    const priorPostBlackoutTeleopId = await readCurrentCommandId(cmdStatus);
    await page.getByTestId("cmd-mode-teleop").click();
    await awaitSettledCommand(
      cmdStatus,
      priorPostBlackoutTeleopId,
      seenCommandIds,
      "confirmed",
    );
    expect(commandPosts).toHaveLength(4);
    await expect(gsReadout).toHaveText("3.0 m/s", { timeout: 5_000 });
    await expect(armedBadge).toHaveText("ARMED");

    // 3. Engage teleop, inject P1 CRSF Override via drawer (param1: 1) -> settled Hold mode at 0.0 m/s + disengaged;
    //    restore P2 via drawer (param1: 0) -> settled Teleop mode at 3.0 m/s with neutral sticks, zero auto-re-engagement/renewed posts, and 0.0 m/s after [0, 0].
    await settlePilotCanvasPaint(page);
    await engageTeleopResilient(page, panel, 1, teleopPosts, () =>
      page.getByTestId("teleop-engage-btn").click(),
    );
    await expect(panel).toHaveAttribute("data-engaged", "true");

    const crsfBtn = page.getByTestId("sitl-crsf-btn");
    await expect(crsfBtn).toContainText("Inject P1 CRSF Override");
    const edgesBeforeCrsfInject = telemetryEdges.length;
    const priorCrsfInjectId = await readCurrentCommandId(cmdStatus);
    await crsfBtn.click();
    await awaitSettledCommand(
      cmdStatus,
      priorCrsfInjectId,
      seenCommandIds,
      "confirmed",
    );
    await expect(panel).toHaveAttribute(
      "data-authority",
      "direct-crsf-override",
      { timeout: 5_000 },
    );
    await expect(panel).toHaveAttribute("data-engaged", "false");
    await expect(preemptBanner).toBeVisible();
    await expect(preemptBanner).toContainText("PREEMPTED");
    await expect(armedBadge).toHaveText("ARMED");
    await expect(gsReadout).toHaveText("0.0 m/s", { timeout: 5_000 });
    await expect
      .poll(async () => {
        const st = await queryVehicleGraphState(
          info.baseURL,
          info.vehicles.quadcopter,
        );
        return (
          st !== null &&
          st.armed &&
          st.authority === "direct-crsf-override" &&
          st.mode === "hold-position" &&
          Math.hypot(st.vel[0], st.vel[1], st.vel[2]) < 1e-4
        );
      })
      .toBe(true);
    expect(
      telemetryEdges
        .slice(edgesBeforeCrsfInject)
        .some(
          (ev) =>
            ev.sysid === 1 &&
            ev.kind === "heartbeat_edge" &&
            ev.armed &&
            ev.authority === "direct-crsf-override" &&
            ev.companion_mode === "hold-position",
        ),
    ).toBe(true);
    expect(commandPosts).toHaveLength(5);
    expect(commandPosts[4]).toMatchObject({
      sysid: 1,
      action: "sitl-crsf-override",
      param1: 1,
    });

    await expect(crsfBtn).toContainText("Restore P2 Teleop");
    const teleopPostsBeforeRestore = teleopPosts.length;
    const edgesBeforeCrsfRestore = telemetryEdges.length;
    const priorCrsfRestoreId = await readCurrentCommandId(cmdStatus);
    await crsfBtn.click();
    await awaitSettledCommand(
      cmdStatus,
      priorCrsfRestoreId,
      seenCommandIds,
      "confirmed",
    );
    await expect(panel).toHaveAttribute("data-authority", "companion-teleop", {
      timeout: 5_000,
    });
    await expect(panel).toHaveAttribute("data-engaged", "false");
    await expect(preemptBanner).toBeVisible();
    await expect(armedBadge).toHaveText("ARMED");
    await expect(gsReadout).toHaveText("3.0 m/s", { timeout: 5_000 });
    await expect
      .poll(async () => {
        const st = await queryVehicleGraphState(
          info.baseURL,
          info.vehicles.quadcopter,
        );
        return (
          st !== null &&
          st.armed &&
          st.authority === "companion-teleop" &&
          st.mode === "teleop-velocity" &&
          Math.abs(Math.hypot(st.vel[0], st.vel[1]) - 3.0) < 0.05
        );
      })
      .toBe(true);
    expect(
      telemetryEdges
        .slice(edgesBeforeCrsfRestore)
        .some(
          (ev) =>
            ev.sysid === 1 &&
            ev.kind === "heartbeat_edge" &&
            ev.armed &&
            ev.authority === "companion-teleop" &&
            ev.prev_authority === "direct-crsf-override" &&
            ev.companion_mode === "teleop-velocity",
        ),
    ).toBe(true);
    expect(commandPosts).toHaveLength(6);
    expect(commandPosts[5]).toMatchObject({
      sysid: 1,
      action: "sitl-crsf-override",
      param1: 0,
    });
    await page.waitForTimeout(250);
    expect(teleopPosts.length).toBe(teleopPostsBeforeRestore);

    await page.getByTestId("sitl-current-north").fill("0");
    await page.getByTestId("sitl-current-east").fill("0");
    const priorCurrentZeroId = await readCurrentCommandId(cmdStatus);
    await page.getByTestId("sitl-current-apply-btn").click();
    await awaitSettledCommand(
      cmdStatus,
      priorCurrentZeroId,
      seenCommandIds,
      "confirmed",
    );
    expect(commandPosts).toHaveLength(7);
    expect(commandPosts[6]).toMatchObject({
      sysid: 1,
      action: "sitl-cross-current",
      param1: 0,
      param2: 0,
    });
    await expect(gsReadout).toHaveText("0.0 m/s", { timeout: 5_000 });
    await expect(armedBadge).toHaveText("ARMED");

    const sys1HeartbeatEdges = telemetryEdges.filter(
      (ev) => ev.sysid === 1 && ev.kind === "heartbeat_edge",
    );
    expect(sys1HeartbeatEdges.length).toBeGreaterThanOrEqual(4);
    expect(sys1HeartbeatEdges.every((ev) => ev.armed)).toBe(true);

    assertZeroUnexpectedBrowserErrors(
      copStack.pageErrors,
      copStack.consoleErrors,
    );
  });

  // spec: uxs-control / Pin-on-admission MAVLink v2 UDP command egress and 1 Hz GCS liveness
  // spec: uxs-control / ADR-111 non-retrying #76 COMMAND_LONG execution, #77 COMMAND_ACK correlation, and preemption
  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  test("reconciles dropped-ACK commit_unknown without retries, collapses mesh-supervisory teleop pad while keeping 1 Hz Hold operational, and cancels mid-hold Arm/Disarm on P4 trunk pull", async ({
    copStack,
  }) => {
    const { page, info } = copStack;
    const commandPosts: Array<Record<string, unknown>> = [];
    const teleopPosts: Array<Record<string, unknown>> = [];

    page.on("request", (req) => {
      if (req.method() !== "POST") {
        return;
      }
      const pathname = new URL(req.url()).pathname;
      const body = (req.postDataJSON() ?? {}) as Record<string, unknown>;
      if (pathname === "/control/command") {
        commandPosts.push(body);
      } else if (pathname === "/control/teleop") {
        teleopPosts.push(body);
      }
    });

    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(`${info.baseURL}/#mode=pilot&pilot=split`);
    await expect(page.getByTestId("fleet-nominal-badge")).toHaveText(
      "FLEET NOMINAL (3)",
      { timeout: 15_000 },
    );

    const panel = page.getByTestId("control-panel");
    const cmdStatus = page.getByTestId("control-command-status");
    const seenCommandIds = new Set<string>();
    const quadVehicleKey = info.vehicles.quadcopter.split(".").at(-1)!;
    const roverVehicleKey = info.vehicles.rover.split(".").at(-1)!;

    // 1. Dropped #77 COMMAND_ACK transitions pending -> commit_unknown with zero retries across post-timeout #0 HEARTBEATs,
    //    and a subsequent acknowledged command renders COMMAND ACCEPTED with a distinct data-command-id.
    await page
      .locator(
        `[data-testid="filmstrip-item"][data-entity-id="${info.vehicles.quadcopter}"]`,
      )
      .click();
    await copStack.setDropCommandAck(1, 1);
    const priorDroppedHoldId = await readCurrentCommandId(cmdStatus);
    await page.getByTestId("cmd-hold-position").click();
    const droppedHoldId = await awaitSettledCommand(
      cmdStatus,
      priorDroppedHoldId,
      seenCommandIds,
      "commit_unknown",
    );
    await expect(cmdStatus).toContainText(
      "Command acceptance unknown. Vehicle state is shown separately.",
    );
    expect(commandPosts).toHaveLength(1);

    await page.waitForTimeout(1_800);
    await expect(cmdStatus).toHaveAttribute("data-command-id", droppedHoldId);
    await expect(cmdStatus).toHaveAttribute("data-phase", "commit_unknown");
    expect(commandPosts).toHaveLength(1);

    await page.getByTestId("cmd-mode-teleop").click();
    await awaitSettledCommand(
      cmdStatus,
      droppedHoldId,
      seenCommandIds,
      "confirmed",
    );
    await expect(cmdStatus).toContainText("COMMAND ACCEPTED");
    expect(commandPosts).toHaveLength(2);

    // 2. Hardware P4 trunk pull mid-hold on airborne Quadcopter #1 cancels active Hold to Disarm (0 requests) while keeping fresh emergency P4 Disarm working,
    //    and cancels an active Enter hold on disarmed Hold to Arm with focus recovery to control-panel.
    const disarmBtn = page.getByTestId("cmd-disarm");
    await expect(disarmBtn).toHaveAttribute("data-hold-mode", "hold");
    await disarmBtn.hover();
    await page.mouse.down();
    await expect(disarmBtn).toHaveAttribute("data-holding", "true");
    await copStack.triggerTrunkPull(1);
    await expect(disarmBtn).toHaveAttribute("data-holding", "false", {
      timeout: 3_000,
    });
    await expect(disarmBtn).toBeEnabled();
    await page.waitForTimeout(650);
    await page.mouse.up();
    expect(commandPosts).toHaveLength(2);
    await expect(page.getByTestId("armed-badge")).toHaveText("ARMED");

    const priorP4DisarmId = await readCurrentCommandId(cmdStatus);
    await page.evaluate((priorId) => {
      const w = window as unknown as {
        __p4DisarmPhases?: string[];
        __p4DisarmObs?: MutationObserver;
      };
      w.__p4DisarmPhases = [];
      const record = (): void => {
        const el = document.querySelector(
          '[data-testid="control-command-status"]',
        );
        if (!el) {
          return;
        }
        const id = el.getAttribute("data-command-id");
        const phase = el.getAttribute("data-phase");
        if (id && id !== priorId && phase) {
          w.__p4DisarmPhases!.push(phase);
        }
      };
      record();
      const obs = new MutationObserver(record);
      obs.observe(document.body, {
        subtree: true,
        childList: true,
        attributes: true,
        attributeFilter: ["data-command-id", "data-phase"],
      });
      w.__p4DisarmObs = obs;
    }, priorP4DisarmId);
    await disarmBtn.hover();
    await page.mouse.down();
    await expect(disarmBtn).toHaveAttribute("data-holding", "true");
    await page.waitForTimeout(650);
    await page.mouse.up();
    await expect(page.getByTestId("armed-badge")).toHaveText("DISARMED", {
      timeout: 5_000,
    });
    await awaitSettledCommand(
      cmdStatus,
      priorP4DisarmId,
      seenCommandIds,
      "confirmed",
    );
    const observedP4DisarmPhases = await page.evaluate(() => {
      const w = window as unknown as {
        __p4DisarmPhases?: string[];
        __p4DisarmObs?: MutationObserver;
      };
      w.__p4DisarmObs?.disconnect();
      return w.__p4DisarmPhases ?? [];
    });
    expect(observedP4DisarmPhases).not.toContain("preempted");
    expect(commandPosts).toHaveLength(3);
    expect(commandPosts[2]).toMatchObject({
      sysid: 1,
      vehicle_id: quadVehicleKey,
      action: "disarm",
    });

    await copStack.restoreTrunkHealth(1);
    const armBtn = page.getByTestId("cmd-arm");
    await expect(armBtn).toBeVisible({ timeout: 5_000 });
    await expect(armBtn).toBeEnabled();
    await armBtn.focus();
    await page.keyboard.down("Enter");
    await expect(armBtn).toHaveAttribute("data-holding", "true");
    await copStack.triggerTrunkPull(1);
    await expect(page.getByTestId("cmd-arm")).toHaveCount(0);
    await expect(panel).toBeFocused();
    await page.keyboard.down("Enter");
    await page.waitForTimeout(650);
    await page.keyboard.up("Enter");
    expect(commandPosts).toHaveLength(3);
    await copStack.restoreTrunkHealth(1);

    // 3. MeshSupervisory LinkTier collapses active velocity pad, disables Disarm with hardware-switch copy, and keeps discrete 1 Hz Hold Position operational.
    await page
      .locator(
        `[data-testid="filmstrip-item"][data-entity-id="${info.vehicles.rover}"]`,
      )
      .click();
    await expect(panel).toHaveAttribute("data-sysid", "2");
    const priorRoverTeleopId = await readCurrentCommandId(cmdStatus);
    await page.getByTestId("cmd-mode-teleop").click();
    await awaitSettledCommand(
      cmdStatus,
      priorRoverTeleopId,
      seenCommandIds,
      "confirmed",
    );
    await expect(panel).toHaveAttribute("data-authority", "companion-teleop", {
      timeout: 5_000,
    });
    await settlePilotCanvasPaint(page);
    await engageTeleopResilient(page, panel, 2, teleopPosts, () =>
      page.getByTestId("teleop-engage-btn").click(),
    );

    await copStack.setLinkTier(2, "mesh-supervisory");
    await expect(panel).toHaveAttribute("data-link-tier", "mesh-supervisory", {
      timeout: 5_000,
    });
    await expect(panel).toHaveAttribute("data-engaged", "false");
    await expect(page.getByTestId("teleop-velocity-pad")).toHaveCount(0);
    const roverDisarmBtn = page.getByTestId("cmd-disarm");
    await expect(roverDisarmBtn).toHaveAttribute("data-hold-mode", "instant");
    await expect(roverDisarmBtn).toBeDisabled();
    await expect(page.getByTestId("control-supervisory-only")).toContainText(
      "Supervisory Link (1 Hz)",
    );
    await expect(page.getByTestId("control-supervisory-only")).toContainText(
      "use RC hardware arm switch",
    );
    await expect(page.getByTestId("control-arm-switch-reason")).toHaveText(
      "Use RC hardware arm switch",
    );

    const supSeparation = await page.evaluate(() => {
      const disarmRect = document
        .querySelector('[data-testid="cmd-disarm"]')!
        .getBoundingClientRect();
      const autoRect = document
        .querySelector('[data-testid="cmd-mode-autonomous"]')!
        .getBoundingClientRect();
      const gap = (a: DOMRect, b: DOMRect) =>
        Math.max(
          0,
          a.top - b.bottom,
          b.top - a.bottom,
          a.left - b.right,
          b.left - a.right,
        );
      return {
        height: disarmRect.height,
        gapFromAuto: gap(disarmRect, autoRect),
      };
    });
    expect(supSeparation.height).toBeGreaterThanOrEqual(36);
    expect(supSeparation.gapFromAuto).toBeGreaterThanOrEqual(12);

    const cmdsBeforeSupHold = commandPosts.length;
    const priorSupHoldId = await readCurrentCommandId(cmdStatus);
    await page.getByTestId("cmd-hold-position").click();
    await awaitSettledCommand(
      cmdStatus,
      priorSupHoldId,
      seenCommandIds,
      "confirmed",
      10_000,
    );
    expect(commandPosts).toHaveLength(cmdsBeforeSupHold + 1);
    expect(commandPosts.at(-1)).toMatchObject({
      sysid: 2,
      vehicle_id: roverVehicleKey,
      action: "hold-position",
    });

    for (const vp of [
      { width: 1024, height: 768 },
      { width: 720, height: 450 },
      { width: 512, height: 384 },
    ]) {
      await page.setViewportSize(vp);
      await expect
        .poll(() =>
          page.evaluate(
            () => document.documentElement.scrollWidth - window.innerWidth,
          ),
        )
        .toBeLessThanOrEqual(0);
    }

    assertZeroUnexpectedBrowserErrors(
      copStack.pageErrors,
      copStack.consoleErrors,
    );
  });

  // spec: cop-ui / Full-stack headless browser COP end-to-end verification and visual legibility
  // spec: cop-ui / Convex boustrophedon survey generation, 2D SITL mission planning drawer, and live progress overlay
  test("executes 2D convex lawnmower survey mission journey across Quadcopter/tier denials, Rover/SurfaceBoat SITL eligibility, area drawing, upload, #42/#46 progress, mid-run reload route restoration, active-clear denial, pause, resume, completion, and clear", async ({
    copStack,
  }) => {
    test.setTimeout(120_000);
    const { page, info } = copStack;

    let missionDownloadRequests = 0;
    page.on("request", (req) => {
      try {
        if (
          req.method() === "POST" &&
          new URL(req.url()).pathname === "/control/mission/download"
        ) {
          missionDownloadRequests += 1;
        }
      } catch {
        // Ignore non-URL request events.
      }
    });

    const countReachedRoutePixels = async (): Promise<number> =>
      page.evaluate(() => {
        const hud =
          document.querySelector<HTMLCanvasElement>(".safety-hud-canvas");
        const ctx = hud?.getContext("2d");
        if (!hud || !ctx || hud.width === 0 || hud.height === 0) {
          return 0;
        }
        const { data } = ctx.getImageData(0, 0, hud.width, hud.height);
        let hits = 0;
        for (let i = 0; i + 3 < data.length; i += 4) {
          const r = data[i] ?? 0;
          const g = data[i + 1] ?? 0;
          const b = data[i + 2] ?? 0;
          const a = data[i + 3] ?? 0;
          if (
            a >= 160 &&
            Math.abs(r - 129) <= 12 &&
            Math.abs(g - 140) <= 12 &&
            Math.abs(b - 248) <= 12
          ) {
            hits += 1;
          }
        }
        return hits;
      });

    // Independent WGS-84 + half-plane convex-polygon containment oracle (zero survey.ts / ned-grid.ts imports).
    const HARNESS_ORIGIN_LAT_DEG = 37.7749;
    const HARNESS_ORIGIN_LON_DEG = -122.4194;
    const HARNESS_ORIGIN_ALT_M = 10.0;
    const CAMERA_PX_PER_M = 4.0;
    const DEG_TO_RAD = Math.PI / 180;
    const WGS84_A_M = 6_378_137.0;
    const WGS84_F = 1.0 / 298.257223563;
    const WGS84_E2 = WGS84_F * (2.0 - WGS84_F);
    // Allows sub-pixel/Web-Mercator click projection (~0.08 m) and degE7 rounding (~0.015 m).
    const ROUNDING_ALLOWANCE_M = 0.25;

    interface PlanarPoint {
      readonly northM: number;
      readonly eastM: number;
    }

    interface CapturedUploadItem {
      readonly seq: number;
      readonly frame: string;
      readonly lat_e7: number;
      readonly lon_e7: number;
      readonly alt_m: number;
      readonly accept_radius_m: number;
      readonly yaw_deg: number | null;
    }

    interface CapturedUploadPayload {
      readonly sysid: number;
      readonly vehicle_id?: string;
      readonly items: readonly CapturedUploadItem[];
    }

    function degE7ToPlanarMeters(latE7: number, lonE7: number): PlanarPoint {
      const lat0Rad = HARNESS_ORIGIN_LAT_DEG * DEG_TO_RAD;
      const sinLat = Math.sin(lat0Rad);
      const denom = Math.sqrt(1.0 - WGS84_E2 * sinLat * sinLat);
      const primeVerticalM = WGS84_A_M / denom;
      const meridionalM =
        (WGS84_A_M * (1.0 - WGS84_E2)) / (denom * denom * denom);
      const dLatRad = (latE7 * 1e-7 - HARNESS_ORIGIN_LAT_DEG) * DEG_TO_RAD;
      const dLonRad = (lonE7 * 1e-7 - HARNESS_ORIGIN_LON_DEG) * DEG_TO_RAD;
      return {
        northM: dLatRad * (meridionalM + HARNESS_ORIGIN_ALT_M),
        eastM:
          dLonRad * (primeVerticalM + HARNESS_ORIGIN_ALT_M) * Math.cos(lat0Rad),
      };
    }

    function orientPolygonCCW(
      corners: readonly PlanarPoint[],
    ): readonly PlanarPoint[] {
      let twiceSignedArea = 0;
      for (let i = 0; i < corners.length; i += 1) {
        const a = corners[i]!;
        const b = corners[(i + 1) % corners.length]!;
        twiceSignedArea += a.eastM * b.northM - b.eastM * a.northM;
      }
      expect(Math.abs(twiceSignedArea)).toBeGreaterThan(1.0);
      return twiceSignedArea > 0 ? corners : [...corners].reverse();
    }

    function assertSubmittedWaypointsInsideClickedPolygon(
      payload: CapturedUploadPayload,
      expectedSysid: number,
      expectedCount: number,
      clickOffsetsPx: readonly (readonly [number, number])[],
    ): void {
      expect(payload.sysid).toBe(expectedSysid);
      expect(payload.items).toHaveLength(expectedCount);

      // Derive polygon corners directly from #ned=0,0,4,0 screen offsets (dx right => +East, dy down => -North).
      const polyCCW = orientPolygonCCW(
        clickOffsetsPx.map(([dxPx, dyPx]) => ({
          northM: -dyPx / CAMERA_PX_PER_M,
          eastM: dxPx / CAMERA_PX_PER_M,
        })),
      );

      payload.items.forEach((item, idx) => {
        expect(item.seq).toBe(idx);
        expect(item.frame).toBe("global-relative-alt-int");
        expect(Number.isInteger(item.lat_e7)).toBe(true);
        expect(Number.isInteger(item.lon_e7)).toBe(true);

        const pt = degE7ToPlanarMeters(item.lat_e7, item.lon_e7);
        for (let e = 0; e < polyCCW.length; e += 1) {
          const vA = polyCCW[e]!;
          const vB = polyCCW[(e + 1) % polyCCW.length]!;
          const edgeEast = vB.eastM - vA.eastM;
          const edgeNorth = vB.northM - vA.northM;
          const edgeLen = Math.hypot(edgeEast, edgeNorth);
          expect(edgeLen).toBeGreaterThan(0);
          // Right-handed (x = east, y = north) signed distance inside CCW half-plane.
          const signedInwardM =
            (edgeEast * (pt.northM - vA.northM) -
              edgeNorth * (pt.eastM - vA.eastM)) /
            edgeLen;
          expect(
            signedInwardM,
            `sysid=${expectedSysid} wp[${idx}]=(${pt.northM.toFixed(2)}N, ${pt.eastM.toFixed(2)}E) outside edge ${e} (${vA.northM.toFixed(1)}N,${vA.eastM.toFixed(1)}E)->(${vB.northM.toFixed(1)}N,${vB.eastM.toFixed(1)}E)`,
          ).toBeGreaterThanOrEqual(-ROUNDING_ALLOWANCE_M);
        }
      });
    }

    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(`${info.baseURL}/#mode=pilot&pilot=split&ned=0,0,4,0`);
    await expect(page.getByTestId("fleet-nominal-badge")).toHaveText(
      "FLEET NOMINAL (3)",
      { timeout: 15_000 },
    );
    await expect(page.getByTestId("tactical-viewport")).toHaveAttribute(
      "data-origin-anchored",
      "true",
      { timeout: 10_000 },
    );

    const panel = page.getByTestId("control-panel");

    // 1. Quadcopter #1 (sitl-local): open Mission drawer and verify explicit 2D-SITL domain denial.
    await page
      .locator(
        `[data-testid="filmstrip-item"][data-entity-id="${info.vehicles.quadcopter}"]`,
      )
      .click();
    await expect(panel).toHaveAttribute("data-sysid", "1");
    await page.getByTestId("mission-drawer-toggle").click();
    await expect(page.getByTestId("mission-drawer")).toBeVisible();
    await expect(
      page.getByTestId("mission-domain-denial-reason"),
    ).toContainText("Quadcopter");
    await expect(page.getByTestId("mission-draw-area-btn")).toBeDisabled();
    await expect(page.getByTestId("mission-read-btn")).toBeDisabled();

    // 2. Rover #2 (default mesh-high-rate): verify explicit sitl-local tier denial.
    await page
      .locator(
        `[data-testid="filmstrip-item"][data-entity-id="${info.vehicles.rover}"]`,
      )
      .click();
    await expect(panel).toHaveAttribute("data-sysid", "2");
    await expect(page.getByTestId("mission-tier-denial-reason")).toContainText(
      "sitl-local",
    );
    await expect(page.getByTestId("mission-draw-area-btn")).toBeDisabled();

    // 3. Switch both SurfaceBoat #3 and Rover #2 to sitl-local and verify both enable 2D mission planning.
    await copStack.setLinkTier(3, "sitl-local");
    await copStack.setLinkTier(2, "sitl-local");

    await page
      .locator(
        `[data-testid="filmstrip-item"][data-entity-id="${info.vehicles.surfaceBoat}"]`,
      )
      .click();
    await expect(panel).toHaveAttribute("data-sysid", "3");
    await expect(panel).toHaveAttribute("data-link-tier", "sitl-local", {
      timeout: 5_000,
    });
    await expect(page.getByTestId("mission-domain-denial-reason")).toHaveCount(
      0,
    );
    await expect(page.getByTestId("mission-tier-denial-reason")).toHaveCount(0);
    await expect(page.getByTestId("mission-draw-area-btn")).toBeEnabled();

    // 4. Select sitl-local Rover #2, place near [2, 31, 0] NED, draw a 10m x 10m convex square on TacticalCanvas,
    //    generate a 90-deg sweep at 7 m spacing (exact 4 waypoints across 2 tracks), capture POST /control/mission/upload
    //    and verify polygon containment, start, observe #42/#46 SKG progress + active-clear denial, pause, resume,
    //    run to Complete (WP 4 at 0.0 m/s), and clear.
    await page
      .locator(
        `[data-testid="filmstrip-item"][data-entity-id="${info.vehicles.rover}"]`,
      )
      .click();
    await expect(panel).toHaveAttribute("data-sysid", "2");
    await expect(panel).toHaveAttribute("data-link-tier", "sitl-local", {
      timeout: 5_000,
    });

    await page.getByTestId("cmd-hold-position").click();
    await copStack.setLocalKinematics(2, [2, 31, 0], [0, 0, 0]);
    await expect(page.getByTestId("hud-readout-gs")).toContainText("0.0 m/s", {
      timeout: 5_000,
    });

    await page.getByTestId("mission-draw-area-btn").click();
    await expect(page.getByTestId("mission-draw-area-btn")).toHaveAttribute(
      "aria-pressed",
      "true",
    );

    const hudCanvas = page.locator(".safety-hud-canvas");
    const canvasBox = await hudCanvas.boundingBox();
    expect(canvasBox).not.toBeNull();
    const cx = canvasBox!.width * 0.5;
    const cy = canvasBox!.height * 0.5;

    // 10 m x 10 m square in right map area (East in [32, 42] m, North in [-7, +3] m; well clear of 340px drawer).
    const roverOffsetsPx = [
      [128, -12],
      [168, -12],
      [168, 28],
      [128, 28],
    ] as const;
    for (const [dx, dy] of roverOffsetsPx) {
      await hudCanvas.click({ position: { x: cx + dx, y: cy + dy } });
    }
    await expect(page.getByTestId("mission-draft-summary")).toContainText(
      "4 corners placed",
    );

    await page.getByTestId("mission-spacing-input").fill("7");
    await page.getByTestId("mission-heading-input").fill("90");
    await page.getByTestId("mission-generate-btn").click();
    await expect(page.getByTestId("mission-draft-summary")).toHaveText(
      "4 waypoints staged (2 tracks · 7m @ 90°)",
    );

    const roverUploadReqPromise = page.waitForRequest(
      (req) =>
        req.method() === "POST" &&
        new URL(req.url()).pathname === "/control/mission/upload",
    );
    await page.getByTestId("mission-upload-btn").click();
    const roverUploadReq = await roverUploadReqPromise;
    const roverUploadPayload =
      roverUploadReq.postDataJSON() as CapturedUploadPayload;
    assertSubmittedWaypointsInsideClickedPolygon(
      roverUploadPayload,
      2,
      4,
      roverOffsetsPx,
    );
    await expect(page.getByTestId("mission-transfer-status")).toHaveText(
      "Uploaded 4 waypoints (read-back confirmed)",
      { timeout: 10_000 },
    );
    await expect(page.getByTestId("mission-state-label")).toHaveText("Ready", {
      timeout: 10_000,
    });

    await page.getByTestId("mission-start-btn").click();
    await expect(page.getByTestId("mission-state-label")).toHaveText("Active", {
      timeout: 10_000,
    });
    await expect(page.getByTestId("mission-reached-progress")).not.toHaveText(
      "None",
      { timeout: 12_000 },
    );
    expect(missionDownloadRequests).toBe(0);

    // Switch selection to Quadcopter #1 (retaining #ned=0,0,4,0 for subsequent 4 px/m polygon containment check),
    // reload mid-run so all in-memory UI route state is lost, confirm zero startup download fan-out while Rover #2
    // is unselected, then re-select Rover #2 and verify single-shot route restoration + live #42/#46 continuity.
    await page
      .locator(
        `[data-testid="filmstrip-item"][data-entity-id="${info.vehicles.quadcopter}"]`,
      )
      .click();
    await expect(panel).toHaveAttribute("data-sysid", "1");
    await page.evaluate(() => {
      const h = window.location.hash;
      if (!h.includes("ned=")) {
        window.history.replaceState(null, "", `${h}&ned=0,0,4,0`);
      }
    });

    await page.reload();
    await expect(page.getByTestId("fleet-nominal-badge")).toHaveText(
      "FLEET NOMINAL (3)",
      { timeout: 15_000 },
    );
    await expect(page.getByTestId("tactical-viewport")).toHaveAttribute(
      "data-origin-anchored",
      "true",
      { timeout: 10_000 },
    );
    await expect(panel).toHaveAttribute("data-sysid", "1");
    expect(missionDownloadRequests).toBe(0);
    expect(await countReachedRoutePixels()).toBe(0);

    await page
      .locator(
        `[data-testid="filmstrip-item"][data-entity-id="${info.vehicles.rover}"]`,
      )
      .click();
    await expect(panel).toHaveAttribute("data-sysid", "2");
    await page.getByTestId("mission-drawer-toggle").click();
    await expect(page.getByTestId("mission-drawer")).toBeVisible();
    await expect(page.getByTestId("mission-transfer-status")).toHaveText(
      "Restored 4 waypoints from vehicle (read-back confirmed)",
      { timeout: 10_000 },
    );
    await expect(page.getByTestId("mission-state-label")).toHaveText("Active");
    await expect(page.getByTestId("mission-reached-progress")).not.toHaveText(
      "None",
    );
    await expect
      .poll(countReachedRoutePixels, { timeout: 5_000 })
      .toBeGreaterThan(0);
    expect(missionDownloadRequests).toBe(1);

    // Attempting Clear Plan while Active exercises wire 409 MAV_MISSION_DENIED and surfaces plain-English pause-first guidance with raw wire code in title.
    await page.getByTestId("mission-clear-btn").click();
    await expect(page.getByTestId("mission-error-banner")).toHaveText(
      "Vehicle denied the plan clear. A running mission must be paused first. Once Vehicle State is no longer Active, try the clear again.",
      { timeout: 5_000 },
    );
    await expect(page.getByTestId("mission-error-banner")).toHaveAttribute(
      "title",
      /MAV_MISSION_DENIED/,
    );

    // Pause stops Rover #2 at 0.0 m/s and transitions SKG state to Paused, presenting Resume as primary and Restart mission… closed in a separate row.
    await page.getByTestId("mission-pause-btn").click();
    await expect(page.getByTestId("mission-state-label")).toHaveText("Paused", {
      timeout: 10_000,
    });
    await expect(page.getByTestId("hud-readout-gs")).toContainText("0.0 m/s", {
      timeout: 5_000,
    });
    await expect(page.getByTestId("mission-resume-btn")).toBeEnabled();
    await expect(
      page.getByTestId("mission-restart-disclosure"),
    ).not.toHaveAttribute("open", "");

    // Resume returns Rover #2 to Active motion and runs all 4 waypoints to Complete (0.0 m/s Hold).
    await page.getByTestId("mission-resume-btn").click();
    await expect(page.getByTestId("mission-state-label")).toHaveText("Active", {
      timeout: 10_000,
    });
    await expect(page.getByTestId("mission-state-label")).toHaveText(
      "Complete",
      { timeout: 25_000 },
    );
    await expect(page.getByTestId("mission-reached-progress")).toHaveText(
      "WP 4",
    );
    await expect(page.getByTestId("hud-readout-gs")).toContainText("0.0 m/s", {
      timeout: 5_000,
    });

    // Clear Plan after completion resets Rover #2 mission store to No Plan.
    await page.getByTestId("mission-clear-btn").click();
    await expect(page.getByTestId("mission-state-label")).toHaveText(
      "No Plan",
      { timeout: 10_000 },
    );
    await expect(page.getByTestId("mission-reached-progress")).toHaveText(
      "None",
    );
    await expect.poll(countReachedRoutePixels, { timeout: 5_000 }).toBe(0);
    expect(missionDownloadRequests).toBe(1);

    // 5. Select default-current sitl-local SurfaceBoat #3 ([0.5, 0.0] m/s northward current, zero override),
    //    place near [-1, 29, 0] NED, draw an oblique 10m x 10m rotated convex quadrilateral (all 4 edges non-axis-aligned),
    //    generate a 53-deg sweep at 7 m spacing (exact 4 waypoints across 2 tracks), verify submitted waypoints against
    //    the oblique polygon via half-plane containment, and fly all 4 waypoints to Complete.
    await page
      .locator(
        `[data-testid="filmstrip-item"][data-entity-id="${info.vehicles.surfaceBoat}"]`,
      )
      .click();
    await expect(panel).toHaveAttribute("data-sysid", "3");
    await expect(panel).toHaveAttribute("data-link-tier", "sitl-local", {
      timeout: 5_000,
    });

    await page.getByTestId("cmd-hold-position").click();
    await copStack.setLocalKinematics(3, [-1, 29, 0], [0, 0, 0]);
    await expect(page.getByTestId("hud-readout-gs")).toContainText("0.0 m/s", {
      timeout: 5_000,
    });

    await page.getByTestId("mission-draw-area-btn").click();
    await expect(page.getByTestId("mission-draw-area-btn")).toHaveAttribute(
      "aria-pressed",
      "true",
    );

    // Oblique 3-4-5 rotated 10 m x 10 m convex quadrilateral:
    // V0=(-1.0N, 30.0E), V1=(+5.0N, 38.0E), V2=(-3.0N, 44.0E), V3=(-9.0N, 36.0E).
    const boatOffsetsPx = [
      [120, 4],
      [152, -20],
      [176, 12],
      [144, 36],
    ] as const;
    for (const [dx, dy] of boatOffsetsPx) {
      await hudCanvas.click({ position: { x: cx + dx, y: cy + dy } });
    }
    await expect(page.getByTestId("mission-draft-summary")).toContainText(
      "4 corners placed",
    );

    await page.getByTestId("mission-spacing-input").fill("7");
    await page.getByTestId("mission-heading-input").fill("53");
    await page.getByTestId("mission-generate-btn").click();
    await expect(page.getByTestId("mission-draft-summary")).toHaveText(
      "4 waypoints staged (2 tracks · 7m @ 53°)",
    );

    const boatUploadReqPromise = page.waitForRequest(
      (req) =>
        req.method() === "POST" &&
        new URL(req.url()).pathname === "/control/mission/upload",
    );
    await page.getByTestId("mission-upload-btn").click();
    const boatUploadReq = await boatUploadReqPromise;
    const boatUploadPayload =
      boatUploadReq.postDataJSON() as CapturedUploadPayload;
    assertSubmittedWaypointsInsideClickedPolygon(
      boatUploadPayload,
      3,
      4,
      boatOffsetsPx,
    );
    await expect(page.getByTestId("mission-transfer-status")).toHaveText(
      "Uploaded 4 waypoints (read-back confirmed)",
      { timeout: 10_000 },
    );
    await expect(page.getByTestId("mission-state-label")).toHaveText("Ready", {
      timeout: 10_000,
    });

    await page.getByTestId("mission-start-btn").click();
    await expect(page.getByTestId("mission-state-label")).toHaveText("Active", {
      timeout: 10_000,
    });
    await expect(page.getByTestId("mission-state-label")).toHaveText(
      "Complete",
      { timeout: 35_000 },
    );
    await expect(page.getByTestId("mission-reached-progress")).toHaveText(
      "WP 4",
    );
    await expect(page.getByTestId("hud-readout-gs")).toContainText("0.0 m/s", {
      timeout: 5_000,
    });

    expect(missionDownloadRequests).toBe(1);

    assertZeroUnexpectedBrowserErrors(
      copStack.pageErrors,
      copStack.consoleErrors,
    );
  });
});
