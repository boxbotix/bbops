// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { expect, test } from "./fixtures";

// spec: cop-ui / ControlPanel signed warmup countdown, clock-sync gating, and live signed browser E2E qualification
test("Signed MAVLink v2 qualification: verified telemetry, forged/replayed rejection, immediate Hold Position during warmup, clock-sync gate, and post-warmup signed actuation", async ({
  signingStack,
}) => {
  // Real 5-second post-restoration warmup + ~4-second link_lost staleness detection
  // + e2eharness boot + full signed actuation needs headroom beyond the 60s default
  // on loaded Linux SwiftShader CI runners (matching ui-optics.spec.ts).
  test.setTimeout(120_000);
  const { page, info, pageErrors, consoleErrors } = signingStack;
  let disengaging = false;
  let benignDisengage409Count = 0;
  const pendingResponseChecks: Promise<void>[] = [];
  page.on("response", (res) => {
    if (
      !disengaging ||
      res.status() !== 409 ||
      res.request().method() !== "POST"
    ) {
      return;
    }
    const pathname = new URL(res.url()).pathname;
    if (pathname !== "/control/teleop") {
      return;
    }
    pendingResponseChecks.push(
      res
        .json()
        .then((body: unknown) => {
          const code = (body as { error?: { code?: string } } | null)?.error
            ?.code;
          if (code === "teleop_session_stopped") {
            benignDisengage409Count += 1;
          }
        })
        .catch(() => undefined),
    );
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
    "P2 CompanionTeleop",
    { timeout: 10_000 },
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
  await expect(banner.getByTestId("authority-badge")).toHaveText(
    "P2 CompanionTeleop",
    { timeout: 10_000 },
  );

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
  await expect(modeTeleopBtn).toBeDisabled();
  await expect(engageBtn).toBeDisabled();
  await expect(holdBtn).toBeEnabled();
  await expect(disarmBtn).toBeEnabled();

  // Issue signed Hold Position immediately during warmup and verify signed ACK acceptance
  // WITHOUT incrementing the signed peer Disarm counter.
  const preHoldStats = await signingStack.getPeerStats(1);
  await holdBtn.click();
  const cmdStatus = controlPanel.getByTestId("control-command-status");
  await expect(cmdStatus).toHaveAttribute("data-phase", "confirmed", {
    timeout: 10_000,
  });
  await expect(cmdStatus).toContainText("COMMAND ACCEPTED");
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
  await disarmBtn.click();
  await expect(cmdStatus).toHaveAttribute("data-phase", "confirmed", {
    timeout: 10_000,
  });
  await expect(cmdStatus).toContainText("disarm");
  await expect(banner.getByTestId("armed-badge")).toHaveText("DISARMED", {
    timeout: 10_000,
  });
  const warmupDisarmStats = await signingStack.getPeerStats(1);
  expect(warmupDisarmStats.verified_disarm_count).toBe(
    postHoldStats.verified_disarm_count + 1,
  );

  // Wait for 5-second post-restoration warmup to clear so Arm and mode controls enable.
  await expect(gateBanner).toHaveCount(0, { timeout: 10_000 });
  await expect(armBtn).toBeEnabled({ timeout: 10_000 });
  await armBtn.click();
  await expect(cmdStatus).toHaveAttribute("data-phase", "confirmed", {
    timeout: 10_000,
  });
  await expect(cmdStatus).toContainText("arm", { timeout: 10_000 });
  await expect(banner.getByTestId("armed-badge")).toHaveText("ARMED", {
    timeout: 10_000,
  });
  await expect(modeTeleopBtn).toBeEnabled({ timeout: 10_000 });
  await expect(engageBtn).toBeEnabled({ timeout: 10_000 });

  // Unlock vehicle clock_sync_locked -> signed motion controls MUST gate while Hold Position & Disarm stay enabled.
  await signingStack.setClockSyncLocked(1, false);
  await expect(gateBanner).toBeVisible({ timeout: 10_000 });
  await expect(gateBanner).toHaveAttribute(
    "data-gate-reason",
    "clock_sync_unlocked",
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

  await modeTeleopBtn.click();
  await expect(cmdStatus).toHaveAttribute("data-phase", "confirmed", {
    timeout: 10_000,
  });
  await expect(cmdStatus).toContainText("mode-teleop", { timeout: 10_000 });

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

  // Disengage cleanly and confirm zero console/page errors.
  // An in-flight 20 Hz nudge can race with stop=true on disengage and return
  // 409 teleop_session_stopped; allow only that verified disengage 409 in consoleErrors.
  disengaging = true;
  await engageBtn.click();
  await expect(controlPanel).toHaveAttribute("data-engaged", "false", {
    timeout: 10_000,
  });
  await Promise.all(pendingResponseChecks);

  expect(pageErrors).toEqual([]);
  let allowed409Remaining = benignDisengage409Count;
  const unexpectedConsoleErrors = consoleErrors.filter((msg) => {
    if (
      allowed409Remaining > 0 &&
      msg ===
        "Failed to load resource: the server responded with a status of 409 (Conflict)"
    ) {
      allowed409Remaining -= 1;
      return false;
    }
    return true;
  });
  expect(unexpectedConsoleErrors).toEqual([]);
});
