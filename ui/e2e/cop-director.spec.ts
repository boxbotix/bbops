// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { expect, test } from "./fixtures";

test.describe("M4.4 MCP & copilot COP director, SSE viewport verbs & tactical geo-whiteboard", () => {
  // spec: cop-director / Tactical geo-whiteboard annotation vocabulary, persistence, and deletion
  // spec: cop-director / Read-only MCP COP analyst and viewport director surface with hard actuation firewall
  // spec: cop-ui / Tactical geo-whiteboard overlays, SSE viewport director consumer, and compact Copilot drawer
  // spec: cop-ui / Deterministic COP viewport controller verbs and URL hash serialization
  test("persists and deletes whiteboard annotations via ENTITY_STATES, applies SSE MCP viewport verbs, blocks actuation, and renders offline Copilot cleanly at 1024x768", async ({
    copStack,
  }) => {
    test.setTimeout(90_000);
    const { page, info } = copStack;
    const pageErrors: string[] = [];
    page.on("pageerror", (err) => pageErrors.push(err.message));

    const PIN_NORM_X = 0.82;
    const PIN_NORM_Y = 0.78;
    const sampleSafetyHudPixels = async () =>
      page.evaluate(
        ({ normX, normY }) => {
          const hud = document.querySelector(
            ".safety-hud-canvas",
          ) as HTMLCanvasElement | null;
          const ctx = hud?.getContext("2d");
          if (
            !hud ||
            !ctx ||
            hud.width === 0 ||
            hud.height === 0 ||
            hud.clientWidth === 0 ||
            hud.clientHeight === 0
          ) {
            return { ownshipGreenPixels: 0, pinRoiPixels: 0 };
          }
          const { data } = ctx.getImageData(0, 0, hud.width, hud.height);
          let ownshipGreenPixels = 0;
          for (let i = 0; i < data.length; i += 4) {
            const a = data[i + 3]!;
            if (a === 0) {
              continue;
            }
            const r = data[i]!;
            const g = data[i + 1]!;
            const b = data[i + 2]!;
            if (g >= 170 && g - r >= 110 && g - b >= 70) {
              ownshipGreenPixels += 1;
            }
          }
          const scaleX = hud.width / hud.clientWidth;
          const scaleY = hud.height / hud.clientHeight;
          const cx = normX * hud.clientWidth;
          const cy = normY * hud.clientHeight;
          const minX = Math.max(0, Math.floor((cx - 18) * scaleX));
          const maxX = Math.min(hud.width - 1, Math.ceil((cx + 56) * scaleX));
          const minY = Math.max(0, Math.floor((cy - 22) * scaleY));
          const maxY = Math.min(hud.height - 1, Math.ceil((cy + 18) * scaleY));
          let pinRoiPixels = 0;
          for (let y = minY; y <= maxY; y += 1) {
            for (let x = minX; x <= maxX; x += 1) {
              const idx = (y * hud.width + x) * 4;
              if (data[idx + 3]! >= 40) {
                pinRoiPixels += 1;
              }
            }
          }
          return { ownshipGreenPixels, pinRoiPixels };
        },
        { normX: PIN_NORM_X, normY: PIN_NORM_Y },
      );

    await page.setViewportSize({ width: 1024, height: 768 });
    await page.goto(info.baseURL);
    await expect(page.getByTestId("stream-pill-fleet")).toContainText(
      "Fleet data: Live · synced",
      { timeout: 15_000 },
    );
    await expect
      .poll(async () => (await sampleSafetyHudPixels()).ownshipGreenPixels, {
        timeout: 10_000,
      })
      .toBeGreaterThan(0);
    expect((await sampleSafetyHudPixels()).pinRoiPixels).toBe(0);

    // 1. Open Draw drawer, place an in-view Pin, save to ENTITY_STATES, confirm persistence and painted pin, exercise pre-M4.4 #layers= opt-in via Layers & View, and delete via operator button.
    const drawToggle = page.getByTestId("whiteboard-drawer-toggle");
    await drawToggle.click();
    await expect(page.getByTestId("whiteboard-drawer")).toBeVisible();
    await page.getByTestId("wb-mode-pin").click();

    const canvas = page.locator(".safety-hud-canvas");
    const box = await canvas.boundingBox();
    expect(box).not.toBeNull();
    await page.mouse.click(
      box!.x + box!.width * PIN_NORM_X,
      box!.y + box!.height * PIN_NORM_Y,
    );
    await page.getByTestId("wb-title-input").fill("LZ Alpha");
    await page.getByTestId("wb-save-btn").click();

    const list = page.getByTestId("whiteboard-annotation-list");
    await expect(list).toContainText("LZ Alpha", { timeout: 10_000 });
    await expect(drawToggle).toContainText("Draw (1)");
    await expect
      .poll(async () => (await sampleSafetyHudPixels()).pinRoiPixels, {
        timeout: 10_000,
      })
      .toBeGreaterThan(0);

    // Load pre-M4.4 five-layer legacy URL omitting `annotations` in a fresh document: navigation returns an HTTP document response, URL stays unchanged on mount, Draw (1) reconnects from ENTITY_STATES, Annotations is unpressed in Layers & View, and the in-view pin is absent after HUD paint.
    await page.goto("about:blank");
    const legacyFiveLayerHash = "#layers=vehicles,contacts,trails,grid,alerts";
    const legacyDocRes = await page.goto(
      `${info.baseURL}/${legacyFiveLayerHash}`,
    );
    expect(legacyDocRes).not.toBeNull();
    expect(legacyDocRes!.ok()).toBe(true);
    await expect(page.getByTestId("stream-pill-fleet")).toContainText(
      "Fleet data: Live · synced",
      { timeout: 15_000 },
    );
    await expect(drawToggle).toContainText("Draw (1)", { timeout: 10_000 });
    await expect
      .poll(async () => (await sampleSafetyHudPixels()).ownshipGreenPixels, {
        timeout: 10_000,
      })
      .toBeGreaterThan(0);
    await page.evaluate(
      () =>
        new Promise<void>((resolve) =>
          requestAnimationFrame(() => requestAnimationFrame(() => resolve())),
        ),
    );
    expect(new URL(page.url()).hash).toBe(legacyFiveLayerHash);

    const layersViewToggle = page.getByTestId("layers-view-toggle");
    await layersViewToggle.click();
    const annotationsBtn = page
      .getByTestId("layers-view-drawer")
      .locator('[data-layer-id="annotations"]');
    await expect(annotationsBtn).toHaveAttribute("aria-pressed", "false");
    expect((await sampleSafetyHudPixels()).pinRoiPixels).toBe(0);

    // Enable Annotations in Layers & View without moving the camera: pressed state flips true, the pin renders at this exact ROI, and the 5-layer URL collapses to empty hash.
    await annotationsBtn.click();
    await expect(annotationsBtn).toHaveAttribute("aria-pressed", "true");
    await expect
      .poll(async () => (await sampleSafetyHudPixels()).pinRoiPixels, {
        timeout: 10_000,
      })
      .toBeGreaterThan(0);
    expect(new URL(page.url()).hash).toBe("");

    await page.keyboard.press("Escape");
    await expect(layersViewToggle).toHaveAttribute("aria-expanded", "false");
    await drawToggle.click();
    await expect(list).toContainText("LZ Alpha");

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
