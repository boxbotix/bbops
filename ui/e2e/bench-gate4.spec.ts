// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { expect, test } from "./fixtures";

// spec: cop-ui / Attitude-gated ControlPanel frame selection, single host+browser Bench Gate 4 qualification, and operator runbook
test("Bench Gate 4 pre-EKF direct-bench qualification: pose-less health, instant RC-override and trunk-pull bursts, disabled Body NED, and wire MAV_RESULT_DENIED", async ({
  benchGate4Stack,
}) => {
  const { page, info, pageErrors, consoleErrors } = benchGate4Stack;
  const controlPosts: Array<{
    readonly pathname: string;
    readonly body: Record<string, unknown>;
  }> = [];
  page.on("request", (req) => {
    if (req.method() !== "POST") {
      return;
    }
    const pathname = new URL(req.url()).pathname;
    if (pathname.startsWith("/control/")) {
      controlPosts.push({
        pathname,
        body: (req.postDataJSON() ?? {}) as Record<string, unknown>,
      });
    }
  });

  await page.goto(info.baseURL, { waitUntil: "domcontentloaded" });

  // Wait for dual WebSocket convergence and initial pose-less direct-bench vehicle appearance.
  await expect(page.getByTestId("stream-pill-telemetry")).toHaveAttribute(
    "data-status",
    "connected",
    { timeout: 15_000 },
  );
  await expect(page.getByTestId("stream-pill-fleet")).toHaveAttribute(
    "data-status",
    "connected",
    { timeout: 15_000 },
  );
  await expect(page.getByTestId("stream-pill-fleet")).toContainText("Live", {
    timeout: 15_000,
  });

  // Select UXS-1 from the Fleet Filmstrip.
  const uxs1Card = page.getByTestId("filmstrip-item").first();
  await expect(uxs1Card).toBeVisible({ timeout: 10_000 });
  await uxs1Card.click();

  // Verify topbar AuthorityBanner renders Bench link tier, domain, P2 authority, DISARMED, and live freshness.
  const banner = page.getByTestId("vehicle-authority-banner").first();
  await expect(banner).toBeVisible({ timeout: 10_000 });
  await expect(banner).toContainText("UXS #1");
  await expect(banner).toContainText("quadcopter");
  await expect(banner.getByTestId("banner-link-tier")).toHaveText("Bench");
  await expect(banner.getByTestId("authority-badge")).toHaveText(
    "Manual mode selected · disarmed",
  );
  await expect(banner.getByTestId("authority-badge")).toHaveAttribute(
    "title",
    "P2 CompanionTeleop · companion-teleop",
  );
  await expect(banner.getByTestId("armed-badge")).toHaveText("DISARMED");
  await expect(banner).toHaveAttribute("data-stale", "false");
  await expect(banner.getByTestId("vehicle-freshness-badge")).toHaveCount(0);

  // Verify clock-sync and trunk health flags in Diagnostics workspace.
  await page.getByTestId("workspace-tab-bench").click();
  const benchWorkspace = page.getByTestId("bench-workspace");
  await expect(benchWorkspace).toBeVisible({ timeout: 5_000 });
  await expect(
    benchWorkspace.locator('[data-chip-key="clock_sync_locked"]'),
  ).toContainText("LOCKED");
  await expect(
    benchWorkspace.locator('[data-chip-key="companion_trunk_healthy"]'),
  ).toContainText("OK");

  // Switch to Vehicle workspace and confirm pose-less vehicle stays live across >3.5s without #31/#32/#33.
  await page.getByTestId("workspace-tab-pilot").click();
  await page.waitForTimeout(3_600);
  await expect(banner).toHaveAttribute("data-stale", "false");
  await expect(banner.getByTestId("vehicle-freshness-badge")).toHaveCount(0);

  // Confirm ControlPanel defaults to Local NED and disables Body NED while attitude is unmeasured.
  const controlPanel = page.getByTestId("control-panel");
  await expect(controlPanel).toBeVisible();
  await expect(controlPanel.getByTestId("control-link-tier")).toHaveText(
    "direct-bench",
  );
  await expect(controlPanel.getByTestId("sitl-lab-section")).toHaveCount(0);
  await expect(controlPanel.getByTestId("cmd-arm")).toContainText(
    "Hold to Arm UXS #1",
  );
  await expect(controlPanel.getByTestId("cmd-arm")).toBeDisabled();
  await expect(controlPanel.getByTestId("cmd-arm")).toHaveAttribute(
    "aria-describedby",
    "control-arm-switch-reason",
  );
  await expect(controlPanel.getByTestId("cmd-disarm")).toHaveAttribute(
    "data-hold-mode",
    "instant",
  );
  await expect(controlPanel.getByTestId("cmd-disarm")).toBeDisabled();
  await expect(controlPanel.getByTestId("cmd-disarm")).toHaveAttribute(
    "aria-describedby",
    "control-arm-switch-reason",
  );
  await expect(
    controlPanel.getByTestId("control-arm-switch-reason"),
  ).toHaveText("Use RC hardware arm switch");

  // Direct non-SITL POST /control/command arm and disarm requests MUST fail closed with 403 sitl_only_action before UDP transmit.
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

  const frameSelect = controlPanel.getByTestId("teleop-frame-select");
  await expect(frameSelect).toHaveValue("local-ned");
  await expect(frameSelect).toHaveAttribute("data-has-attitude", "false");
  await expect(frameSelect.locator('option[value="body-ned"]')).toBeDisabled();

  // Gate periodic 1 Hz #0 / 2 Hz #1 emissions during transition assertions so any dropped
  // immediate burst fails deterministically instead of being masked by a periodic heartbeat.
  await benchGate4Stack.setPeriodicPaused(1, true);

  // Trigger instant RC-override transition burst and verify P1 authority surfaces immediately in plain English.
  await benchGate4Stack.pulseCrsfOverride(1);
  await expect(banner.getByTestId("authority-badge")).toHaveText(
    "RC pilot override · ground station locked",
    { timeout: 2_000 },
  );
  await expect(banner.getByTestId("authority-badge")).toHaveAttribute(
    "title",
    "P1 DirectCrsfOverride · direct-crsf-override",
  );
  await expect(
    controlPanel.getByTestId("control-preemption-banner"),
  ).toBeVisible();
  await expect(controlPanel.getByTestId("cmd-arm")).toHaveCount(0);
  await expect(controlPanel.getByTestId("cmd-hold-position")).toBeDisabled();

  await benchGate4Stack.restoreCompanionTeleop(1);
  await expect(banner.getByTestId("authority-badge")).toHaveText(
    "Manual mode selected · disarmed",
    { timeout: 2_000 },
  );
  await expect(controlPanel.getByTestId("cmd-arm")).toBeVisible();
  await expect(controlPanel.getByTestId("cmd-arm")).toBeDisabled();
  expect(controlPosts).toHaveLength(0);

  // Trigger instant CM5-to-MCU trunk-pull transition burst and verify Trunk: FAULT + P4 McuFailsafe,
  // cmd-arm unmounting during P4, disarmed Hold Position remaining enabled, and Telemetry staying Live.
  await benchGate4Stack.triggerTrunkPull(1);
  await expect(banner.getByTestId("authority-badge")).toHaveText(
    "Vehicle failsafe active · manual control unavailable",
    { timeout: 2_000 },
  );
  await expect(controlPanel.getByTestId("cmd-arm")).toHaveCount(0);
  await expect(controlPanel.getByTestId("cmd-disarm")).toBeDisabled();
  await expect(controlPanel.getByTestId("cmd-hold-position")).toBeEnabled();
  expect(controlPosts).toHaveLength(0);
  await expect(banner.getByTestId("authority-badge")).toHaveAttribute(
    "title",
    "P4 McuFailsafe · mcu-failsafe",
  );
  await expect(page.getByTestId("stream-pill-telemetry")).toContainText("Live");
  await expect(
    page
      .getByTestId("pilot-abnormal-strip")
      .locator('[data-chip-key="companion_trunk_healthy"]'),
  ).toContainText("FAULT", { timeout: 2_000 });

  await benchGate4Stack.restoreTrunkHealth(1);
  await expect(banner.getByTestId("authority-badge")).toHaveText(
    "Manual mode selected · disarmed",
    { timeout: 2_000 },
  );
  await expect(
    page.locator(
      '[data-testid="pilot-abnormal-strip"] [data-chip-key="companion_trunk_healthy"]',
    ),
  ).toHaveCount(0, { timeout: 2_000 });

  // Resume normal 1 Hz #0 / 2 Hz #1 Bench Gate 4 periodic cadence.
  await benchGate4Stack.setPeriodicPaused(1, false);

  // Emit a discrete STATUSTEXT and confirm transition events in Diagnostics + SKG triples in Analysis.
  await benchGate4Stack.emitStatusText(1, 6, "gate4 unsigned cmd check");
  await page.getByTestId("workspace-tab-bench").click();
  const timeline = page.getByTestId("transition-event-timeline");
  await expect(timeline).toContainText("gate4 unsigned cmd check", {
    timeout: 5_000,
  });
  await page.getByTestId("workspace-tab-cortex").click();
  const provenance = page.getByRole("region", {
    name: "Recorded state fields",
  });
  await expect(provenance).toContainText("uxs.mode.companion");
  await expect(provenance).toContainText("disarmed");
  await expect(provenance).toContainText("uxs.link.tier");
  await expect(provenance).toContainText("direct-bench");

  // Return to Vehicle workspace, issue an unsigned discrete #76 command (Hold Position),
  // and verify wire #77 COMMAND_ACK (MAV_RESULT_DENIED) displays REJECTED without mutating UI vehicle state.
  await page.getByTestId("workspace-tab-pilot").click();
  const holdBtn = controlPanel.getByTestId("cmd-hold-position");
  await expect(holdBtn).toBeEnabled({ timeout: 5_000 });
  expect(controlPosts).toHaveLength(0);
  await holdBtn.click();
  expect(controlPosts).toHaveLength(1);
  expect(controlPosts[0]).toMatchObject({
    pathname: "/control/command",
    body: { sysid: 1, action: "hold-position" },
  });

  const cmdStatus = controlPanel.getByTestId("control-command-status");
  await expect(cmdStatus).toBeVisible({ timeout: 5_000 });
  await expect(cmdStatus).toHaveAttribute("data-phase", "rejected", {
    timeout: 10_000,
  });
  await expect(cmdStatus).toContainText("REJECTED");
  await expect(cmdStatus).toContainText("Denied by vehicle");

  // Confirm UI vehicle state and SKG companion mode remain unmutated after wire DENIED.
  await expect(banner.getByTestId("authority-badge")).toHaveText(
    "Manual mode selected · disarmed",
  );
  await expect(banner.getByTestId("armed-badge")).toHaveText("DISARMED");
  await expect(banner.getByTestId("banner-link-tier")).toHaveText("Bench");
  await expect(frameSelect).toHaveValue("local-ned");
  await expect(frameSelect.locator('option[value="body-ned"]')).toBeDisabled();

  await page.getByTestId("workspace-tab-cortex").click();
  await expect(provenance).toContainText("uxs.mode.companion");
  await expect(provenance).toContainText("disarmed");
  await expect(provenance).toContainText("uxs.link.tier");
  await expect(provenance).toContainText("direct-bench");
  await expect(provenance).toContainText("uxs.authority.state");
  await expect(provenance).toContainText("companion-teleop");

  expect(pageErrors).toEqual([]);
  expect(consoleErrors).toEqual([]);
});
