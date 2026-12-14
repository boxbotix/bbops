// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { expect, test } from "./fixtures";

test.describe("M4.4 MCP & copilot COP director, SSE viewport verbs & tactical geo-whiteboard", () => {
  // spec: cop-director / Tactical geo-whiteboard annotation vocabulary, persistence, and deletion
  // spec: cop-director / Read-only MCP COP analyst and viewport director surface with hard actuation firewall
  // spec: cop-ui / Tactical geo-whiteboard overlays, SSE viewport director consumer, and compact Copilot drawer
  test("persists and deletes whiteboard annotations via ENTITY_STATES, applies SSE MCP viewport verbs, blocks actuation, and renders offline Copilot cleanly at 1024x768", async ({
    copStack,
  }) => {
    test.setTimeout(90_000);
    const { page, info } = copStack;
    const pageErrors: string[] = [];
    page.on("pageerror", (err) => pageErrors.push(err.message));

    await page.setViewportSize({ width: 1024, height: 768 });
    await page.goto(info.baseURL);
    await expect(page.getByTestId("stream-pill-fleet")).toContainText(
      "Fleet data: Live · synced",
      { timeout: 15_000 },
    );

    // 1. Open Draw drawer, place a Pin via canvas click, save to ENTITY_STATES, confirm persistence, and delete via operator button.
    const drawToggle = page.getByTestId("whiteboard-drawer-toggle");
    await drawToggle.click();
    await expect(page.getByTestId("whiteboard-drawer")).toBeVisible();
    await page.getByTestId("wb-mode-pin").click();

    const canvas = page.locator(".safety-hud-canvas");
    const box = await canvas.boundingBox();
    expect(box).not.toBeNull();
    await page.mouse.click(
      box!.x + box!.width * 0.82,
      box!.y + box!.height * 0.78,
    );
    await page.getByTestId("wb-title-input").fill("LZ Alpha");
    await page.getByTestId("wb-save-btn").click();

    const list = page.getByTestId("whiteboard-annotation-list");
    await expect(list).toContainText("LZ Alpha", { timeout: 10_000 });
    await expect(drawToggle).toContainText("Draw (1)");

    // Delete via operator button and verify removal propagates via ENTITY_STATES.
    await list.getByRole("button", { name: "Delete" }).click();
    await expect(page.getByTestId("whiteboard-drawer")).toContainText(
      "No persisted whiteboard annotations.",
      { timeout: 10_000 },
    );

    // Escape closes Draw drawer and returns focus to Draw toggle.
    await page.keyboard.press("Escape");
    await expect(page.getByTestId("whiteboard-drawer")).toBeHidden();
    await expect(drawToggle).toBeFocused();

    // 2. Drive live browser viewport via POST /cop/mcp -> GET /cop/director/events SSE.
    const mcpRes = await page.request.post(`${info.baseURL}/cop/mcp`, {
      data: {
        jsonrpc: "2.0",
        id: 1,
        method: "tools/call",
        params: {
          name: "set_optics_preset",
          arguments: { preset: "flir", flir_ramp: "ironbow" },
        },
      },
    });
    expect(mcpRes.ok()).toBe(true);
    await expect(page.getByTestId("optics-surface-canvas")).toHaveAttribute(
      "data-optics-preset",
      "flir",
      { timeout: 10_000 },
    );
    await expect(page.getByTestId("optics-surface-canvas")).toHaveAttribute(
      "data-optics-ramp",
      "ironbow",
    );

    // 3. Hard Actuation Firewall blocks MCP actuation attempts.
    const armRes = await page.request.post(`${info.baseURL}/cop/mcp`, {
      data: {
        jsonrpc: "2.0",
        id: 2,
        method: "tools/call",
        params: { name: "arm", arguments: { sysid: 1 } },
      },
    });
    const armJson = (await armRes.json()) as {
      error?: { code?: number; data?: { code?: string } };
    };
    expect(armJson.error?.code).toBe(-32001);
    expect(armJson.error?.data?.code).toBe("actuation_forbidden");

    // 4. Open Copilot drawer on default offline boot -> clean disabled notice, zero horizontal overflow.
    const copilotToggle = page.getByTestId("copilot-drawer-toggle");
    await copilotToggle.click();
    await expect(page.getByTestId("copilot-offline-notice")).toBeVisible({
      timeout: 5_000,
    });
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - window.innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(0);

    // 5. Verify 200% zoom equivalents (720x450 and 512x384 CSS px) maintain zero horizontal overflow with drawers open.
    for (const [zoomW, zoomH] of [
      [720, 450],
      [512, 384],
    ] as const) {
      await page.setViewportSize({ width: zoomW, height: zoomH });
      const zoomOverflow = await page.evaluate(
        () => document.documentElement.scrollWidth - window.innerWidth,
      );
      expect(zoomOverflow).toBeLessThanOrEqual(0);
    }

    expect(pageErrors).toEqual([]);
  });
});
