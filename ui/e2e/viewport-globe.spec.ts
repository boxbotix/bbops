// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { expect, test } from "./fixtures";

function isLoopbackOrInlineUrl(rawUrl: string): boolean {
  if (
    rawUrl.startsWith("data:") ||
    rawUrl.startsWith("blob:") ||
    rawUrl === "about:blank"
  ) {
    return true;
  }
  const parsed = new URL(rawUrl);
  return parsed.hostname === "127.0.0.1" || parsed.hostname === "localhost";
}

test.describe("Offline MapLibre + PMTiles ViewportAdapter, camera choreography, and URL share handoff (M4.1)", () => {
  // spec: cop-ui / MapLibre GL and PMTiles ViewportAdapter, OGC edge source builders, and zero-WebGL fallback
  // spec: cop-ui / Terrain-clamped geodesy, chase and cockpit camera choreography, and shareable URL view-state handoff
  // spec: host-runtime / Offline PMTiles HTTP Range serving, bundled coastline fallback, and host-allowlisted OGC edge routes
  test("cold-starts zero-internet PMTiles globe beneath safety HUD, exercises Cockpit/Chase/35°/North-Up, round-trips shared #... URL on reload, and degrades cleanly without WebGL2", async ({
    copStack,
    browser,
  }) => {
    const { page, info } = copStack;
    const outboundNonLoopbackUrls: string[] = [];

    page.on("request", (req) => {
      const url = req.url();
      if (!isLoopbackOrInlineUrl(url)) {
        outboundNonLoopbackUrls.push(url);
      }
    });

    // 1. Verify /tiles/manifest.json, HTTP 206 Partial Content PMTiles byte-range serving, and 404 non-SPA fallback.
    const manifestResp = await page.request.get(
      `${info.baseURL}/tiles/manifest.json`,
    );
    expect(manifestResp.status()).toBe(200);
    const manifest = (await manifestResp.json()) as {
      pmtiles: Array<{
        id: string;
        url: string;
        kind: string;
        bundled: boolean;
        size_bytes: number;
      }>;
      ogc_sources: unknown[];
    };
    const coastlineEntry = manifest.pmtiles.find((p) => p.id === "coastline");
    expect(coastlineEntry).toBeDefined();
    expect(coastlineEntry!.bundled).toBe(true);
    expect(coastlineEntry!.url).toBe("/tiles/coastline.pmtiles");
    expect(coastlineEntry!.size_bytes).toBeGreaterThan(127);
    expect(coastlineEntry!.size_bytes).toBeLessThan(2 * 1024 * 1024);

    const rangeResp = await page.request.get(
      `${info.baseURL}/tiles/coastline.pmtiles`,
      {
        headers: { Range: "bytes=0-126" },
      },
    );
    expect(rangeResp.status()).toBe(206);
    expect(rangeResp.headers()["accept-ranges"]).toBe("bytes");
    expect(rangeResp.headers()["content-range"]).toMatch(/^bytes 0-126\/\d+$/);
    const headerBytes = await rangeResp.body();
    expect(headerBytes.length).toBe(127);
    expect(headerBytes.subarray(0, 7).toString("ascii")).toBe("PMTiles");
    expect(headerBytes[7]).toBe(3);

    const missingTileResp = await page.request.get(
      `${info.baseURL}/tiles/missing-archive.pmtiles`,
    );
    expect(missingTileResp.status()).toBe(404);
    expect(missingTileResp.headers()["content-type"] ?? "").not.toContain(
      "text/html",
    );

    // 2. Cold-boot COP workspace and verify WebGL2 MapLibre surface sits strictly inside .viewport-surface below .safety-hud-canvas.
    await page.goto(info.baseURL);
    await expect(page.getByTestId("stream-pill-telemetry")).toContainText(
      "Telemetry: Live (3)",
      { timeout: 15_000 },
    );
    await expect(page.getByTestId("stream-pill-fleet")).toContainText(
      "Fleet data: Live · synced",
      { timeout: 15_000 },
    );
    await expect(page.getByTestId("fleet-nominal-badge")).toHaveText(
      "FLEET NOMINAL (3)",
      { timeout: 15_000 },
    );

    const mapHost = page.getByTestId("maplibre-surface-host");
    await expect(mapHost).toHaveAttribute("data-webgl-active", "true", {
      timeout: 15_000,
    });
    await expect(mapHost.locator("canvas.maplibregl-canvas")).toHaveCount(1);

    const layering = await page.evaluate(() => {
      const surface = document.querySelector(
        '[data-layer="viewport-surface"]',
      ) as HTMLElement | null;
      const host = document.querySelector(
        '[data-testid="maplibre-surface-host"]',
      ) as HTMLElement | null;
      const hud = document.querySelector(
        ".safety-hud-canvas",
      ) as HTMLElement | null;
      const mapCanvas = host?.querySelector(
        "canvas.maplibregl-canvas",
      ) as HTMLCanvasElement | null;
      if (!surface || !host || !hud || !mapCanvas) {
        return null;
      }
      const surfaceZ = Number.parseInt(
        window.getComputedStyle(surface).zIndex || "0",
        10,
      );
      const hudZ = Number.parseInt(
        window.getComputedStyle(hud).zIndex || "0",
        10,
      );
      return {
        hostInsideSurface: surface.contains(host),
        hudInsideSurface: surface.contains(hud),
        surfaceZ,
        hudZ,
        mapCanvasW: mapCanvas.width,
        mapCanvasH: mapCanvas.height,
      };
    });
    expect(layering).not.toBeNull();
    expect(layering!.hostInsideSurface).toBe(true);
    expect(layering!.hudInsideSurface).toBe(false);
    expect(layering!.hudZ).toBeGreaterThan(layering!.surfaceZ);
    expect(layering!.mapCanvasW).toBeGreaterThan(200);
    expect(layering!.mapCanvasH).toBeGreaterThan(200);

    // 3. Select Quadcopter #1: verify non-fabricated relative/AGL N/A clearance (no DEM bundled) and exercise Cockpit / Chase / Escape / 35° / North-Up.
    await page
      .locator(
        `[data-testid="filmstrip-item"][data-entity-id="${info.vehicles.quadcopter}"]`,
      )
      .click();
    await expect(page.getByTestId("vehicle-authority-banner")).toContainText(
      "UXS #1 · quadcopter",
    );

    const clearancePill = page.getByTestId("terrain-clearance-pill");
    await expect(clearancePill).toHaveAttribute(
      "data-clearance-kind",
      "relative-only",
    );
    await expect(clearancePill).toContainText("AGL N/A");

    const cockpitBtn = page.getByTestId("cockpit-lock-btn");
    const chaseBtn = page
      .getByTestId("viewport-toolbar")
      .getByRole("button", { name: /^Chase\b/ });
    const obliqueBtn = page.getByTestId("oblique-pitch-btn");
    const northUpBtn = page.getByTestId("north-up-btn");

    await cockpitBtn.click();
    await expect(cockpitBtn).toHaveAttribute("aria-pressed", "true");
    await expect
      .poll(() => new URL(page.url()).hash)
      .toContain(`tether=${info.vehicles.quadcopter}`);
    await expect.poll(() => new URL(page.url()).hash).toContain("cockpit=1");

    // Chase lock mutually excludes Cockpit lock.
    await chaseBtn.click();
    await expect(chaseBtn).toHaveAttribute("aria-pressed", "true");
    await expect(cockpitBtn).toHaveAttribute("aria-pressed", "false");
    await expect.poll(() => new URL(page.url()).hash).toContain("chase=1");
    expect(new URL(page.url()).hash).not.toContain("cockpit=1");

    // Re-engage Cockpit lock, then verify Escape clears tether and Cockpit lock cleanly.
    await cockpitBtn.click();
    await expect(cockpitBtn).toHaveAttribute("aria-pressed", "true");
    await page.keyboard.press("Escape");
    await expect(cockpitBtn).toHaveAttribute("aria-pressed", "false");
    await expect(chaseBtn).toHaveAttribute("aria-pressed", "false");
    expect(new URL(page.url()).hash).not.toContain("tether=");
    expect(new URL(page.url()).hash).not.toContain("cockpit=1");

    // Engage 35° Oblique tilt, toggle trails layer off, and wheel-zoom to trigger settle-synced camera pose in URL hash.
    await obliqueBtn.click();
    await expect(obliqueBtn).toHaveAttribute("aria-pressed", "true");
    await expect.poll(() => new URL(page.url()).hash).toContain("pitch=35");

    const trailsChip = page
      .getByTestId("viewport-toolbar")
      .getByRole("button", { name: /^trails$/i });
    await trailsChip.click();
    await expect(trailsChip).toHaveAttribute("aria-pressed", "false");

    const hudBox = await page.locator(".safety-hud-canvas").boundingBox();
    expect(hudBox).not.toBeNull();
    await page.mouse.move(
      hudBox!.x + hudBox!.width * 0.5,
      hudBox!.y + hudBox!.height * 0.5,
    );
    await page.mouse.wheel(0, -140);

    await expect
      .poll(() => new URL(page.url()).hash, { timeout: 5_000 })
      .toContain("cam=");

    const sharedUrl = page.url();
    const sharedHash = new URL(sharedUrl).hash;
    expect(sharedHash).toContain(`sel=${info.vehicles.quadcopter}`);
    expect(sharedHash).toContain("pitch=35");
    expect(sharedHash).toContain("cam=");
    expect(sharedHash).toContain("layers=");

    // 4. Cold-open the shared #... URL in a fresh navigation and confirm camera, pitch, selection, and layers round-trip losslessly.
    await page.goto("about:blank");
    await page.goto(sharedUrl);
    await expect(page.getByTestId("fleet-nominal-badge")).toHaveText(
      "FLEET NOMINAL (3)",
      { timeout: 15_000 },
    );
    await expect(page.getByTestId("vehicle-authority-banner")).toContainText(
      "UXS #1 · quadcopter",
    );
    await expect(obliqueBtn).toHaveAttribute("aria-pressed", "true");
    await expect(trailsChip).toHaveAttribute("aria-pressed", "false");
    expect(new URL(page.url()).hash).toBe(sharedHash);

    // North-Up resets oblique tilt and bearing to 0°.
    await northUpBtn.click();
    await expect(obliqueBtn).toHaveAttribute("aria-pressed", "false");
    expect(new URL(page.url()).hash).not.toContain("pitch=35");

    expect(outboundNonLoopbackUrls).toEqual([]);
    expect(copStack.pageErrors).toEqual([]);
    expect(copStack.consoleErrors).toEqual([]);

    // 5. Verify WebGL2-unavailable browser context falls back cleanly to NedGridAdapter with zero runtime faults.
    const fallbackContext = await browser.newContext();
    const fallbackPage = await fallbackContext.newPage();
    const fallbackPageErrors: string[] = [];
    const fallbackConsoleErrors: string[] = [];
    fallbackPage.on("pageerror", (err) => {
      fallbackPageErrors.push(err.stack ?? err.message);
    });
    fallbackPage.on("console", (msg) => {
      if (msg.type() === "error") {
        fallbackConsoleErrors.push(msg.text());
      }
    });
    fallbackPage.on("request", (req) => {
      const url = req.url();
      if (!isLoopbackOrInlineUrl(url)) {
        outboundNonLoopbackUrls.push(url);
      }
    });
    await fallbackPage.addInitScript(() => {
      const origGetContext = HTMLCanvasElement.prototype.getContext;
      // @ts-expect-error intentional WebGL outage simulation
      HTMLCanvasElement.prototype.getContext = function (
        contextId: string,
        options?: unknown,
      ) {
        if (
          contextId === "webgl2" ||
          contextId === "webgl" ||
          contextId === "experimental-webgl"
        ) {
          return null;
        }
        return origGetContext.call(this, contextId as "2d", options as never);
      };
    });

    try {
      await fallbackPage.goto(info.baseURL);
      await expect(fallbackPage.getByTestId("fleet-nominal-badge")).toHaveText(
        "FLEET NOMINAL (3)",
        { timeout: 15_000 },
      );
      await expect(
        fallbackPage.getByTestId("maplibre-surface-host"),
      ).toHaveAttribute("data-webgl-active", "false");
      expect(outboundNonLoopbackUrls).toEqual([]);
      expect(fallbackPageErrors).toEqual([]);
      expect(fallbackConsoleErrors).toEqual([]);
    } finally {
      await fallbackContext.close();
    }
  });
});
