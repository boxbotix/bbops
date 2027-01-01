// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import type { Locator } from "@playwright/test";
import { expect, test } from "./fixtures";

async function readCurrentCommandId(
  cmdStatus: Locator,
): Promise<string | null> {
  if ((await cmdStatus.count()) === 0) {
    return null;
  }
  return await cmdStatus.getAttribute("data-command-id");
}

async function awaitConfirmedCommand(
  cmdStatus: Locator,
  priorCommandId: string | null,
  seenCommandIds: Set<string>,
  expectedAction: string,
  timeout = 10_000,
): Promise<string> {
  const escapedAction = expectedAction.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const actionScopedStatus = cmdStatus.filter({
    has: cmdStatus.page().locator(".cmd-action", {
      hasText: new RegExp(`^\\s*${escapedAction}\\s*$`),
    }),
  });
  let settledId: string | null = null;
  await expect
    .poll(
      async () => {
        if ((await actionScopedStatus.count()) === 0) {
          return "missing";
        }
        const id = await actionScopedStatus.getAttribute("data-command-id");
        if (!id || id === priorCommandId || seenCommandIds.has(id)) {
          return "waiting-new-id";
        }
        const phase = await actionScopedStatus.getAttribute("data-phase");
        if (!phase || phase === "pending") {
          return "pending";
        }
        settledId = id;
        return phase;
      },
      { timeout },
    )
    .toBe("confirmed");
  if (settledId === null) {
    throw new Error("settled command id missing after poll");
  }
  await expect(actionScopedStatus).toContainText("COMMAND ACCEPTED");
  seenCommandIds.add(settledId);
  return settledId;
}

// File-scoped timeout covers both Before Hooks (context + e2eharness -signing boot)
// and the real 5-second post-restoration warmup + ~4-second link_lost staleness
// detection + signed actuation journey on loaded Linux SwiftShader CI runners.
test.describe.configure({ timeout: 120_000 });

// spec: cop-ui / ControlPanel signed warmup countdown, clock-sync gating, and live signed browser E2E qualification
test("Signed MAVLink v2 qualification: verified telemetry, forged/replayed rejection, immediate Hold Position during warmup, clock-sync gate, and post-warmup signed actuation", async ({
  signingStack,
}) => {
  const { page, info, pageErrors, consoleErrors } = signingStack;
  const inFlightTeleopRequests = new Set<unknown>();
  const isTeleopPost = (req: { method(): string; url(): string }): boolean => {
    if (req.method() !== "POST") {
      return false;
    }
    try {
      return new URL(req.url()).pathname === "/control/teleop";
    } catch {
      return false;
    }
  };
  page.on("request", (req) => {
    if (isTeleopPost(req)) {
      inFlightTeleopRequests.add(req);
    }
  });
  page.on("requestfinished", (req) => {
    inFlightTeleopRequests.delete(req);
  });
  page.on("requestfailed", (req) => {
    inFlightTeleopRequests.delete(req);
  });

  await page.goto(info.baseURL, { waitUntil: "domcontentloaded" });

  await expect(page.getByTestId("stream-pill-telemetry")).toHaveAttribute(
    "data-status",
    "connected",
    { timeout: 15_000 },
  );
  await expect(page.getByTestId("stream-pill-fleet")).toContainText("Live", {
    timeout: 15_000,
  });

  // Select signed direct-bench Rover UXS #1 and open Vehicle workspace immediately during 5-second warmup.
  const uxs1Card = page.getByTestId("filmstrip-item").first();
  await expect(uxs1Card).toBeVisible({ timeout: 10_000 });
  await uxs1Card.click();

  const banner = page.getByTestId("vehicle-authority-banner").first();
  await expect(banner.getByTestId("authority-badge")).toHaveText(
    "Manual mode selected",
    { timeout: 10_000 },
  );
  await expect(banner.getByTestId("authority-badge")).toHaveAttribute(
    "data-authority",
    "companion-teleop",
  );
  await expect(banner.getByTestId("armed-badge")).toHaveText("ARMED", {
    timeout: 10_000,
  });

  await page.getByTestId("workspace-tab-pilot").click();
  const controlPanel = page.getByTestId("control-panel");
  await expect(controlPanel).toBeVisible({ timeout: 10_000 });

  // Inject wrong-key P1 override and replayed P4 failsafe frames: neither may mutate live vehicle authority!
  await signingStack.injectForgedAndReplay(1);
  await page.waitForTimeout(300);
  await expect(banner.getByTestId("authority-badge")).toHaveAttribute(
    "data-authority",
    "companion-teleop",
    { timeout: 10_000 },
  );

  // 1. On initial signed direct-bench boot, Arm and Disarm MUST be disabled with "Use RC hardware arm switch"
  //    and direct non-SITL POST /control/command arm/disarm MUST return 403 sitl_only_action with 0 peer disarms.
  await expect(controlPanel.getByTestId("control-link-tier")).toHaveText(
    "direct-bench",
  );
  await expect(controlPanel.getByTestId("cmd-arm")).toBeDisabled();
  await expect(controlPanel.getByTestId("cmd-disarm")).toBeDisabled();
  await expect(
    controlPanel.getByTestId("control-arm-switch-reason"),
  ).toHaveText("Use RC hardware arm switch");
  const benchBaselineStats = await signingStack.getPeerStats(1);
  for (const sitlOnlyAction of ["arm", "disarm"] as const) {
    const resp = await page.request.post(`${info.baseURL}/control/command`, {
      headers: { Origin: info.baseURL },
      data: { sysid: 1, action: sitlOnlyAction },
    });
    expect(resp.status()).toBe(403);
    const body = (await resp.json()) as {
      ok: boolean;
      error?: { code?: string; message?: string };
    };
    expect(body.ok).toBe(false);
    expect(body.error?.code).toBe("sitl_only_action");
    expect(body.error?.message).toContain("Use RC hardware arm switch");
  }
  const afterBenchRefusalStats = await signingStack.getPeerStats(1);
  expect(afterBenchRefusalStats.verified_disarm_count).toBe(
    benchBaselineStats.verified_disarm_count,
  );

  // 2. Switch signed Rover #1 to sitl-local so Option-B positional MAV_CMD_USER_1 Disarm (immediate during warmup)
  //    and 600 ms Hold to Arm (gated until warmup + clock lock clear) are qualified end-to-end over signed C2.
  await signingStack.setLinkTier(1, "sitl-local");
  await expect(controlPanel.getByTestId("control-link-tier")).toHaveText(
    "sitl-local",
    { timeout: 10_000 },
  );
  await expect(
    controlPanel.getByTestId("control-arm-switch-reason"),
  ).toHaveCount(0);

  // Trigger a live link_lost -> link_restored cycle while ControlPanel is mounted so the
  // 5-second post-restoration warmup is observed deterministically without browser-boot timing races.
  await signingStack.setPeriodicPaused(1, true);
  await expect(banner).toHaveAttribute("data-stale", "true", {
    timeout: 10_000,
  });
  await signingStack.setPeriodicPaused(1, false);
  await expect(banner).toHaveAttribute("data-stale", "false", {
    timeout: 10_000,
  });

  // During 5-second post-restoration warmup: warmup banner MUST be visible and start/mode/engage disabled,
  // while Hold Position and Disarm MUST be immediately enabled.
  const gateBanner = controlPanel.getByTestId("control-signing-gate-banner");
  const armBtn = controlPanel.getByTestId("cmd-arm");
  const holdBtn = controlPanel.getByTestId("cmd-hold-position");
  const disarmBtn = controlPanel.getByTestId("cmd-disarm");
  const modeTeleopBtn = controlPanel.getByTestId("cmd-mode-teleop");
  const engageBtn = controlPanel.getByTestId("teleop-engage-btn");
  const velocityPad = controlPanel.getByTestId("teleop-velocity-pad");
  await expect(gateBanner).toBeVisible({ timeout: 5_000 });
  await expect(gateBanner).toHaveAttribute(
    "data-gate-reason",
    "warmup_holdoff",
  );
  await expect(banner.getByTestId("authority-badge")).toHaveText(
    "Manual mode selected · signing warmup",
  );
  await expect(modeTeleopBtn).toBeDisabled();
  await expect(engageBtn).toBeDisabled();
  await expect(holdBtn).toBeEnabled();
  await expect(disarmBtn).toBeEnabled();

  // Issue signed Hold Position immediately during warmup and verify signed ACK acceptance
  // WITHOUT incrementing the signed peer Disarm counter.
  const cmdStatus = controlPanel.getByTestId("control-command-status");
  const seenCommandIds = new Set<string>();
  const preHoldStats = await signingStack.getPeerStats(1);
  const priorHoldId = await readCurrentCommandId(cmdStatus);
  await holdBtn.click();
  await awaitConfirmedCommand(
    cmdStatus,
    priorHoldId,
    seenCommandIds,
    "hold-position",
  );
  const postHoldStats = await signingStack.getPeerStats(1);
  expect(postHoldStats.verified_disarm_count).toBe(
    preHoldStats.verified_disarm_count,
  );

  // Issue signed Disarm WHILE STILL IN THE FRESH WARMUP WINDOW and verify signed peer ACK,
  // DISARMED transition, and an exact +1 increment from the pre-Disarm baseline!
  await expect(gateBanner).toBeVisible();
  await expect(gateBanner).toHaveAttribute(
    "data-gate-reason",
    "warmup_holdoff",
  );
  await expect(disarmBtn).toHaveAttribute("data-hold-mode", "instant");
  const priorDisarmId = await readCurrentCommandId(cmdStatus);
  await disarmBtn.click();
  await awaitConfirmedCommand(
    cmdStatus,
    priorDisarmId,
    seenCommandIds,
    "disarm",
  );
  await expect(banner.getByTestId("armed-badge")).toHaveText("DISARMED", {
    timeout: 10_000,
  });
  const warmupDisarmStats = await signingStack.getPeerStats(1);
  expect(warmupDisarmStats.verified_disarm_count).toBe(
    postHoldStats.verified_disarm_count + 1,
  );

  // Wait for 5-second post-restoration warmup to clear so Arm (600 ms hold) and mode controls enable.
  await expect(gateBanner).toHaveCount(0, { timeout: 10_000 });
  await expect(armBtn).toBeEnabled({ timeout: 10_000 });
  await expect(armBtn).toContainText("Hold to Arm UXS #1");
  // Single click on Hold to Arm MUST NOT fire an arm command.
  await armBtn.click();
  await expect(banner.getByTestId("armed-badge")).toHaveText("DISARMED");
  // Continuous 600 ms pointer hold dispatches signed Arm once (2nd MAV_CMD_USER_1 on sysid 1 >256 frames after Disarm).
  const priorArmId = await readCurrentCommandId(cmdStatus);
  await armBtn.hover();
  await page.mouse.down();
  await expect(armBtn).toHaveAttribute("data-holding", "true");
  await page.waitForTimeout(680);
  await page.mouse.up();
  await awaitConfirmedCommand(cmdStatus, priorArmId, seenCommandIds, "arm");
  await expect(banner.getByTestId("armed-badge")).toHaveText("ARMED", {
    timeout: 10_000,
  });
  await expect(modeTeleopBtn).toBeEnabled({ timeout: 10_000 });
  await expect(engageBtn).toBeEnabled({ timeout: 10_000 });
  await expect(banner.getByTestId("authority-badge")).toHaveText(
    "Manual control ready",
  );

  // Unlock vehicle clock_sync_locked -> signed motion controls MUST gate while Hold Position & Disarm stay enabled.
  await signingStack.setClockSyncLocked(1, false);
  await expect(gateBanner).toBeVisible({ timeout: 10_000 });
  await expect(gateBanner).toHaveAttribute(
    "data-gate-reason",
    "clock_sync_unlocked",
  );
  await expect(banner.getByTestId("authority-badge")).toHaveText(
    "Manual mode selected · clock unlocked",
  );
  await expect(modeTeleopBtn).toBeDisabled();
  await expect(engageBtn).toBeDisabled();
  await expect(holdBtn).toBeEnabled();
  await expect(disarmBtn).toBeEnabled();

  // Restore clock_sync_locked -> motion controls re-enable cleanly; verify signed Teleop Mode,
  // Engage Teleop, and actual nonzero browser velocity input verified at the signed fixture peer.
  await signingStack.setClockSyncLocked(1, true);
  await expect(gateBanner).toHaveCount(0, { timeout: 10_000 });
  await expect(modeTeleopBtn).toBeEnabled({ timeout: 10_000 });
  await expect(engageBtn).toBeEnabled({ timeout: 10_000 });

  const priorModeId = await readCurrentCommandId(cmdStatus);
  await modeTeleopBtn.click();
  await awaitConfirmedCommand(
    cmdStatus,
    priorModeId,
    seenCommandIds,
    "mode-teleop",
  );

  await engageBtn.click();
  await expect(controlPanel).toHaveAttribute("data-engaged", "true", {
    timeout: 10_000,
  });

  // Focus the velocity pad and hold forward velocity ('w') so the browser transmits nonzero signed #84 frames.
  await velocityPad.focus();
  await page.keyboard.down("w");
  await expect
    .poll(
      async () => {
        const stats = await signingStack.getPeerStats(1);
        return stats.verified_nonzero_teleop_count;
      },
      { timeout: 10_000, intervals: [100, 150, 200] },
    )
    .toBeGreaterThanOrEqual(1);
  await page.keyboard.up("w");

  // Disengage cleanly, wait for the stop=true HTTP 200 response plus any in-flight
  // /control/teleop requests and browser diagnostic events to settle, and confirm
  // unfiltered zero console/page errors.
  const stopResponsePromise = page.waitForResponse(
    (res) => {
      if (!isTeleopPost(res.request())) {
        return false;
      }
      const raw = res.request().postData();
      if (!raw) {
        return false;
      }
      try {
        return (JSON.parse(raw) as { stop?: boolean }).stop === true;
      } catch {
        return false;
      }
    },
    { timeout: 10_000 },
  );
  await engageBtn.click();
  await expect(controlPanel).toHaveAttribute("data-engaged", "false", {
    timeout: 10_000,
  });
  const stopResponse = await stopResponsePromise;
  expect(stopResponse.status()).toBe(200);
  await expect
    .poll(() => inFlightTeleopRequests.size, { timeout: 5_000 })
    .toBe(0);
  await page.evaluate(
    () => new Promise<void>((resolve) => setTimeout(resolve, 0)),
  );

  expect(pageErrors).toEqual([]);
  expect(consoleErrors).toEqual([]);
});
