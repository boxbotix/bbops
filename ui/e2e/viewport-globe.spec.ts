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
    const layersToggle = page.getByTestId("layers-view-toggle");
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

    // Engage 35° Tilt and toggle Trails layer off inside non-modal Layers & View, then wheel-zoom to trigger settle-synced camera pose in URL hash.
    await layersToggle.click();
    await expect(layersToggle).toHaveAttribute("aria-expanded", "true");
    await obliqueBtn.click();
    await expect(obliqueBtn).toHaveAttribute("aria-pressed", "true");
    await expect.poll(() => new URL(page.url()).hash).toContain("pitch=35");

    const trailsChip = page
      .getByRole("group", { name: "Tactical layers" })
      .getByRole("button", { name: /^Trails$/i });
    await trailsChip.click();
    await expect(trailsChip).toHaveAttribute("aria-pressed", "false");
    await page.keyboard.press("Escape");
    await expect(layersToggle).toHaveAttribute("aria-expanded", "false");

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
    await layersToggle.click();
    await expect(obliqueBtn).toHaveAttribute("aria-pressed", "true");
    await expect(trailsChip).toHaveAttribute("aria-pressed", "false");
    expect(new URL(page.url()).hash).toBe(sharedHash);

    // North-Up resets oblique tilt and bearing to 0°.
    await northUpBtn.click();
    await expect(obliqueBtn).toHaveAttribute("aria-pressed", "false");
    expect(new URL(page.url()).hash).not.toContain("pitch=35");
    await page.getByTestId("layers-view-close").click();
    await expect(layersToggle).toHaveAttribute("aria-expanded", "false");

    // 5. Verify single-row .viewport-toolbar-row + bounded scrolling Layers & View WITH basemap layers (map-layers-group)
    // across 1024x768 Fleet, 1024x768 Vehicle 50/50 Split, and 512x384 200% zoom: actual button y equality, Tab visibility, and pointer hit test on 35° Tilt!
    for (const cfg of [
      { w: 1024, h: 768, hash: "", ws: "cop" },
      {
        w: 1024,
        h: 768,
        hash: `#mode=pilot&pilot=split&sel=${encodeURIComponent(info.vehicles.quadcopter)}`,
        ws: "pilot",
      },
      { w: 512, h: 384, hash: "", ws: "cop" },
    ] as const) {
      await page.setViewportSize({ width: cfg.w, height: cfg.h });
      await page.evaluate((h) => {
        window.location.hash = h;
      }, cfg.hash);
      await expect(page.getByTestId("workspace-shell")).toHaveAttribute(
        "data-workspace",
        cfg.ws,
      );
      await expect(page.getByTestId("maplibre-surface-host")).toHaveAttribute(
        "data-webgl-active",
        "true",
        { timeout: 15_000 },
      );
      const rowAligned = await page.evaluate(() => {
        const btns = Array.from(
          document.querySelectorAll<HTMLButtonElement>(
            ".viewport-toolbar-row .chip-group > button.chip",
          ),
        );
        const ys = btns.map((b) => b.getBoundingClientRect().top);
        return ys.length >= 8 && Math.max(...ys) - Math.min(...ys) <= 1.5;
      });
      expect(rowAligned).toBe(true);

      await layersToggle.scrollIntoViewIfNeeded();
      await layersToggle.click();
      await expect(page.getByTestId("layers-view-drawer")).toBeVisible();
      for (let step = 0; step < 30; step += 1) {
        if (await obliqueBtn.evaluate((el) => document.activeElement === el)) {
          break;
        }
        await page.keyboard.press("Tab");
      }
      await expect(obliqueBtn).toBeFocused();
      const boundsOk = await page.evaluate(() => {
        const vp = document.querySelector<HTMLElement>(
          '[data-testid="tactical-viewport"]',
        )!;
        const dr = document.querySelector<HTMLElement>(
          '[data-testid="layers-view-drawer"]',
        )!;
        const tilt = document.querySelector<HTMLElement>(
          '[data-testid="oblique-pitch-btn"]',
        )!;
        const vpR = vp.getBoundingClientRect();
        const drR = dr.getBoundingClientRect();
        const tiltR = tilt.getBoundingClientRect();
        return {
          drawerBounded: drR.top >= vpR.top - 1 && drR.bottom <= vpR.bottom + 1,
          tiltVisible:
            tiltR.top >= drR.top - 1 && tiltR.bottom <= drR.bottom + 1,
        };
      });
      expect(boundsOk).toEqual({ drawerBounded: true, tiltVisible: true });
      await obliqueBtn.click();
      await expect(obliqueBtn).toHaveAttribute("aria-pressed", "true");
      await obliqueBtn.click();
      await expect(obliqueBtn).toHaveAttribute("aria-pressed", "false");
      await page.keyboard.press("Escape");
      await expect(layersToggle).toHaveAttribute("aria-expanded", "false");
    }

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

  // spec: cop-ui / MapLibre GL and PMTiles ViewportAdapter, OGC edge source builders, and zero-WebGL fallback
  // spec: cop-ui / Terrain-clamped geodesy, chase and cockpit camera choreography, and shareable URL view-state handoff
  // spec: host-runtime / Offline PMTiles HTTP Range serving, bundled coastline fallback, and host-allowlisted OGC edge routes
  test("loads custom Terrarium DEM AGL and non-coastline vector_layers in Chromium, preserves tethered wheel-zoom across reload, and honors hash changes during delayed manifest loading", async ({
    copStackCustomTiles,
  }) => {
    const { page, info } = copStackCustomTiles;

    const manifestResp = await page.request.get(
      `${info.baseURL}/tiles/manifest.json`,
    );
    expect(manifestResp.status()).toBe(200);
    const manifest = (await manifestResp.json()) as {
      pmtiles: Array<{
        id: string;
        url: string;
        kind: string;
        vector_layers?: string[];
      }>;
    };
    const surveyEntry = manifest.pmtiles.find((p) => p.id === "northsurvey");
    expect(surveyEntry).toBeDefined();
    expect(surveyEntry!.url).toBe("/tiles/_NorthSurvey.pmtiles");
    expect(surveyEntry!.vector_layers).toEqual(["roads"]);
    const demEntry = manifest.pmtiles.find((p) => p.id === "local-dem");
    expect(demEntry).toBeDefined();
    expect(demEntry!.kind).toBe("raster-dem");

    // 1. Live Terrarium DEM loads over pmtiles:// and produces verified dem-agl clearance (138.5 m MSL - 18.5 m DEM = 120.0 m AGL).
    await page.goto(info.baseURL);
    await expect(page.getByTestId("fleet-nominal-badge")).toHaveText(
      "FLEET NOMINAL (3)",
      { timeout: 15_000 },
    );
    const mapHost = page.getByTestId("maplibre-surface-host");
    await expect(mapHost).toHaveAttribute("data-webgl-active", "true", {
      timeout: 15_000,
    });
    await expect(mapHost).toHaveAttribute("data-geo-visible", "true", {
      timeout: 15_000,
    });

    await page
      .locator(
        `[data-testid="filmstrip-item"][data-entity-id="${info.vehicles.quadcopter}"]`,
      )
      .click();
    const clearancePill = page.getByTestId("terrain-clearance-pill");
    await expect(clearancePill).toHaveAttribute(
      "data-clearance-kind",
      "dem-agl",
      { timeout: 15_000 },
    );
    await expect(clearancePill).toHaveText(/AGL 120\.\dm/);

    // Toggling local-dem off inside Layers & View immediately invalidates DEM clearance back to relative-only (AGL N/A).
    const layersViewToggle = page.getByTestId("layers-view-toggle");
    await layersViewToggle.click();
    const layersGroup = page.getByTestId("map-layers-group");
    const demChip = layersGroup.getByRole("button", { name: /^local-dem$/i });
    const surveyChip = layersGroup.getByRole("button", {
      name: /^northsurvey$/i,
    });
    const coastlineChip = layersGroup.getByRole("button", {
      name: /^coastline$/i,
    });

    await demChip.click();
    await expect(demChip).toHaveAttribute("aria-pressed", "false");
    await expect(clearancePill).toHaveAttribute(
      "data-clearance-kind",
      "relative-only",
    );
    await expect(clearancePill).toContainText("AGL N/A");

    // 2. Verify custom _NorthSurvey.pmtiles ("roads" vector_layers) actually paints blue (#3b82f6) road pixels on the WebGL2 globe.
    await coastlineChip.click();
    await expect(coastlineChip).toHaveAttribute("aria-pressed", "false");
    // Hide 2D HUD overlays temporarily so screenshot samples purely the MapLibre surface, then close Layers & View so the popover never covers the center sample band.
    for (const copLayer of [
      "Vehicles",
      "Contacts",
      "Trails",
      "Grid",
      "Alerts",
    ]) {
      await page
        .getByRole("group", { name: "Tactical layers" })
        .getByRole("button", { name: new RegExp(`^${copLayer}$`, "i") })
        .click();
    }
    await page.keyboard.press("Escape");
    await expect(layersViewToggle).toHaveAttribute("aria-expanded", "false");

    const countBlueRoadPixels = async (): Promise<number> => {
      const pngBuf = await page.getByTestId("tactical-viewport").screenshot();
      const b64 = pngBuf.toString("base64");
      return await page.evaluate(async (rawB64) => {
        const res = await fetch(`data:image/png;base64,${rawB64}`);
        const bmp = await createImageBitmap(await res.blob());
        const c = document.createElement("canvas");
        c.width = bmp.width;
        c.height = bmp.height;
        const ctx = c.getContext("2d")!;
        ctx.drawImage(bmp, 0, 0);
        // Sample center 50% band below toolbar so toolbar chips are excluded.
        const x0 = Math.floor(bmp.width * 0.25);
        const x1 = Math.floor(bmp.width * 0.75);
        const y0 = Math.floor(bmp.height * 0.25);
        const y1 = Math.floor(bmp.height * 0.75);
        const img = ctx.getImageData(x0, y0, x1 - x0, y1 - y0).data;
        let blueCount = 0;
        for (let i = 0; i < img.length; i += 4) {
          const r = img[i]!;
          const g = img[i + 1]!;
          const b = img[i + 2]!;
          // #3b82f6 (59, 130, 246) blended at 0.72 opacity over #090d16 (9, 13, 22) -> ~(45, 97, 183)
          if (b >= 110 && g >= 60 && b > r + 45) {
            blueCount += 1;
          }
        }
        return blueCount;
      }, b64);
    };

    await expect
      .poll(countBlueRoadPixels, { timeout: 10_000 })
      .toBeGreaterThan(30);

    await layersViewToggle.click();
    await surveyChip.click();
    await expect(surveyChip).toHaveAttribute("aria-pressed", "false");
    await page.keyboard.press("Escape");
    await expect.poll(countBlueRoadPixels, { timeout: 10_000 }).toBe(0);

    // Re-enable grid + coastline for tethered wheel-zoom scale check.
    await layersViewToggle.click();
    await page
      .getByRole("group", { name: "Tactical layers" })
      .getByRole("button", { name: /^Grid$/i })
      .click();
    await coastlineChip.click();
    await page.keyboard.press("Escape");

    // 3. Wheel-zoom WHILE tethered in Cockpit lock, reload the shared link, and verify displayed scale persists.
    const cockpitBtn = page.getByTestId("cockpit-lock-btn");
    await cockpitBtn.click();
    await expect(cockpitBtn).toHaveAttribute("aria-pressed", "true");

    const hudBox = await page.locator(".safety-hud-canvas").boundingBox();
    expect(hudBox).not.toBeNull();
    await page.mouse.move(
      hudBox!.x + hudBox!.width * 0.5,
      hudBox!.y + hudBox!.height * 0.5,
    );
    // Four zoom-in wheel ticks while tethered (4 * 1.15^4 = 6.996025 px/m -> ring step shifts from 20m to 10m).
    for (let i = 0; i < 4; i += 1) {
      await page.mouse.wheel(0, -120);
    }
    await expect
      .poll(() => new URL(page.url()).hash, { timeout: 5_000 })
      .toContain("ned=0%2C0%2C6.996025%2C0");

    const tetheredShareUrl = page.url();
    expect(tetheredShareUrl).toContain("cockpit=1");
    expect(tetheredShareUrl).toContain(`tether=${info.vehicles.quadcopter}`);

    await page.goto("about:blank");
    await page.goto(tetheredShareUrl);
    await expect(page.getByTestId("fleet-nominal-badge")).toHaveText(
      "FLEET NOMINAL (3)",
      { timeout: 15_000 },
    );
    await expect(cockpitBtn).toHaveAttribute("aria-pressed", "true");
    expect(new URL(page.url()).hash).toContain("ned=0%2C0%2C6.996025%2C0");

    // Prove the restored adapter scale (6.996 px/m, ringStepM = 10m -> first ring at ~70 CSS px,
    // NOT default 4 px/m where ringStepM = 20m -> first ring at 80 CSS px) both on the rendered
    // .surface-grid-canvas and by applying one settled wheel tick (6.996 * 1.15 = 8.045 px/m).
    await expect
      .poll(
        async () =>
          await page.evaluate(() => {
            const c = document.querySelector(
              ".surface-grid-canvas",
            ) as HTMLCanvasElement | null;
            if (!c || c.width === 0 || c.height === 0) {
              return { hit70: false, hit80: true };
            }
            const ctx = c.getContext("2d");
            if (!ctx) {
              return { hit70: false, hit80: true };
            }
            const dpr = c.width / Math.max(1, c.clientWidth);
            const cx = c.width * 0.5;
            const cy = Math.round(c.height * 0.5);
            // Sample diagonally at 45° so cardinal North/East crosshairs cannot cause false positives.
            const cos45 = Math.SQRT1_2;
            const hasStrokeNearRadius = (radiusCssPx: number): boolean => {
              for (let dr = -1.5; dr <= 1.5; dr += 0.5) {
                const rDev = (radiusCssPx + dr) * dpr;
                const px = Math.round(cx + rDev * cos45);
                const py = Math.round(cy + rDev * cos45);
                const alpha = ctx.getImageData(px, py, 1, 1).data[3] ?? 0;
                if (alpha > 0) {
                  return true;
                }
              }
              return false;
            };
            return {
              hit70: hasStrokeNearRadius(69.96),
              hit80: hasStrokeNearRadius(80),
            };
          }),
        { timeout: 5_000 },
      )
      .toEqual({ hit70: true, hit80: false });

    const reloadedHudBox = await page
      .locator(".safety-hud-canvas")
      .boundingBox();
    expect(reloadedHudBox).not.toBeNull();
    await page.mouse.move(
      reloadedHudBox!.x + reloadedHudBox!.width * 0.5,
      reloadedHudBox!.y + reloadedHudBox!.height * 0.5,
    );
    await page.mouse.wheel(0, -120);
    await expect
      .poll(() => new URL(page.url()).hash, { timeout: 5_000 })
      .toContain("ned=0%2C0%2C8.045429%2C0");

    // 4. Hash change during delayed /tiles/manifest.json loading applies the updated layer selection when manifest arrives.
    let releaseDelayedManifest: (() => void) | null = null;
    let markManifestContinued: (() => void) | null = null;
    const manifestContinued = new Promise<void>((resolve) => {
      markManifestContinued = resolve;
    });
    const manifestIntercepted = new Promise<void>((resolve) => {
      void page.route(
        "**/tiles/manifest.json",
        async (route) => {
          resolve();
          await new Promise<void>((r) => {
            releaseDelayedManifest = r;
          });
          await route.continue();
          markManifestContinued?.();
        },
        { times: 1 },
      );
    });

    await page.goto("about:blank");
    const gotoPromise = page.goto(
      `${info.baseURL}/#sel=${info.vehicles.quadcopter}&maplayers=coastline,local-dem,northsurvey`,
    );
    await manifestIntercepted;
    await gotoPromise;

    // Mutate hash while manifest.json is still in flight!
    await page.evaluate((quadId) => {
      window.location.hash = `#sel=${quadId}&maplayers=coastline`;
      window.dispatchEvent(new HashChangeEvent("hashchange"));
      window.dispatchEvent(new PopStateEvent("popstate"));
    }, info.vehicles.quadcopter);

    releaseDelayedManifest!();
    await manifestContinued;

    await layersViewToggle.click();
    await expect(coastlineChip).toHaveAttribute("aria-pressed", "true", {
      timeout: 10_000,
    });
    await expect(demChip).toHaveAttribute("aria-pressed", "false");
    await expect(surveyChip).toHaveAttribute("aria-pressed", "false");
    await expect(clearancePill).toHaveAttribute(
      "data-clearance-kind",
      "relative-only",
    );
    await page.keyboard.press("Escape");
    await expect(layersViewToggle).toHaveAttribute("aria-expanded", "false");

    // Verify single-row .viewport-toolbar-row + bounded scrolling Layers & View WITH basemap layers (map-layers-group)
    // across 1024x768 Fleet, 1024x768 Vehicle 50/50 Split, and 512x384 200% zoom!
    const customObliqueBtn = page.getByTestId("oblique-pitch-btn");
    for (const cfg of [
      { w: 1024, h: 768, hash: "", ws: "cop" },
      {
        w: 1024,
        h: 768,
        hash: `#mode=pilot&pilot=split&sel=${encodeURIComponent(info.vehicles.quadcopter)}`,
        ws: "pilot",
      },
      { w: 512, h: 384, hash: "", ws: "cop" },
    ] as const) {
      await page.setViewportSize({ width: cfg.w, height: cfg.h });
      await page.evaluate((h) => {
        window.location.hash = h;
      }, cfg.hash);
      await expect(page.getByTestId("workspace-shell")).toHaveAttribute(
        "data-workspace",
        cfg.ws,
      );
      await expect(page.getByTestId("maplibre-surface-host")).toHaveAttribute(
        "data-webgl-active",
        "true",
        { timeout: 15_000 },
      );
      const rowAligned = await page.evaluate(() => {
        const btns = Array.from(
          document.querySelectorAll<HTMLButtonElement>(
            ".viewport-toolbar-row .chip-group > button.chip",
          ),
        );
        const ys = btns.map((b) => b.getBoundingClientRect().top);
        return ys.length >= 8 && Math.max(...ys) - Math.min(...ys) <= 1.5;
      });
      expect(rowAligned).toBe(true);

      await layersViewToggle.scrollIntoViewIfNeeded();
      await layersViewToggle.click();
      await expect(page.getByTestId("map-layers-group")).toBeVisible({
        timeout: 10_000,
      });
      for (let step = 0; step < 32; step += 1) {
        if (
          await customObliqueBtn.evaluate((el) => document.activeElement === el)
        ) {
          break;
        }
        await page.keyboard.press("Tab");
      }
      await expect(customObliqueBtn).toBeFocused();
      const boundsOk = await page.evaluate(() => {
        const vp = document.querySelector<HTMLElement>(
          '[data-testid="tactical-viewport"]',
        )!;
        const dr = document.querySelector<HTMLElement>(
          '[data-testid="layers-view-drawer"]',
        )!;
        const tilt = document.querySelector<HTMLElement>(
          '[data-testid="oblique-pitch-btn"]',
        )!;
        const vpR = vp.getBoundingClientRect();
        const drR = dr.getBoundingClientRect();
        const tiltR = tilt.getBoundingClientRect();
        return {
          drawerBounded: drR.top >= vpR.top - 1 && drR.bottom <= vpR.bottom + 1,
          tiltVisible:
            tiltR.top >= drR.top - 1 && tiltR.bottom <= drR.bottom + 1,
        };
      });
      expect(boundsOk).toEqual({ drawerBounded: true, tiltVisible: true });
      await customObliqueBtn.click();
      await expect(customObliqueBtn).toHaveAttribute("aria-pressed", "true");
      await customObliqueBtn.click();
      await expect(customObliqueBtn).toHaveAttribute("aria-pressed", "false");
      await page.keyboard.press("Escape");
      await expect(layersViewToggle).toHaveAttribute("aria-expanded", "false");
    }

    // Verify Vehicle Map-Primary at 1024x768 and 1280x720 with BOTH left VehicleHud (pilot-hud-pip) AND right ControlPanel (pilot-guarded-actions)
    // mounted + basemap layers active: open Layers & View, Optics, Draw, and Copilot drawers stay completely clear of both floating panels
    // and pass Tab focus + elementFromPoint + real pointer hits through their bottom controls!
    for (const vp of [
      { width: 1024, height: 768 },
      { width: 1280, height: 720 },
    ] as const) {
      await page.setViewportSize(vp);
      await page.evaluate((id) => {
        window.location.hash = `#mode=pilot&sel=${encodeURIComponent(id)}`;
      }, info.vehicles.quadcopter);
      await expect(page.getByTestId("pilot-map-primary")).toBeVisible();
      await expect(page.getByTestId("pilot-hud-pip")).toBeVisible();
      await expect(page.getByTestId("pilot-guarded-actions")).toBeVisible();
      await expect(page.getByTestId("maplibre-surface-host")).toHaveAttribute(
        "data-webgl-active",
        "true",
        { timeout: 15_000 },
      );

      const assertDrawerClearAndHit = async (
        drawerTestId: string,
        bottomTargetTestId: string,
      ) => {
        const targetLoc = page.getByTestId(bottomTargetTestId);
        for (let step = 0; step < 34; step += 1) {
          if (await targetLoc.evaluate((el) => document.activeElement === el)) {
            break;
          }
          await page.keyboard.press("Tab");
        }
        await expect(targetLoc).toBeFocused();
        const check = await page.evaluate(
          ({ dId, tId }) => {
            const vpEl = document.querySelector<HTMLElement>(
              '[data-testid="tactical-viewport"]',
            )!;
            const hudEl = document.querySelector<HTMLElement>(
              '[data-testid="pilot-hud-pip"]',
            )!;
            const actEl = document.querySelector<HTMLElement>(
              '[data-testid="pilot-guarded-actions"]',
            )!;
            const drEl = document.querySelector<HTMLElement>(
              `[data-testid="${dId}"]`,
            )!;
            const tgtEl = document.querySelector<HTMLElement>(
              `[data-testid="${tId}"]`,
            )!;
            const vpR = vpEl.getBoundingClientRect();
            const hudR = hudEl.getBoundingClientRect();
            const actR = actEl.getBoundingClientRect();
            const drR = drEl.getBoundingClientRect();
            const tgtR = tgtEl.getBoundingClientRect();
            const overlaps = (a: DOMRect, b: DOMRect) =>
              a.left < b.right - 1 &&
              a.right > b.left + 1 &&
              a.top < b.bottom - 1 &&
              a.bottom > b.top + 1;
            const hit = document.elementFromPoint(
              tgtR.left + tgtR.width * 0.5,
              tgtR.top + tgtR.height * 0.5,
            );
            return {
              drawerBounded:
                drR.top >= vpR.top - 1 && drR.bottom <= vpR.bottom + 1,
              clearOfHud: !overlaps(drR, hudR),
              clearOfActions: !overlaps(drR, actR),
              targetInDrawer:
                tgtR.top >= drR.top - 1 && tgtR.bottom <= drR.bottom + 1,
              unobstructedHit: Boolean(
                hit && (hit === tgtEl || tgtEl.contains(hit)),
              ),
            };
          },
          { dId: drawerTestId, tId: bottomTargetTestId },
        );
        expect(check).toEqual({
          drawerBounded: true,
          clearOfHud: true,
          clearOfActions: true,
          targetInDrawer: true,
          unobstructedHit: true,
        });
      };

      // 1) Layers & View (with basemap layers active -> 5 sections -> 35° Tilt at bottom)
      await layersViewToggle.click();
      await expect(page.getByTestId("map-layers-group")).toBeVisible();
      await assertDrawerClearAndHit("layers-view-drawer", "oblique-pitch-btn");
      await customObliqueBtn.click();
      await expect(customObliqueBtn).toHaveAttribute("aria-pressed", "true");
      await customObliqueBtn.click();
      await expect(customObliqueBtn).toHaveAttribute("aria-pressed", "false");
      await page.keyboard.press("Escape");

      // 2) Optics drawer (bottom control: declutter-density-slider + real pointer click)
      await page.getByTestId("optics-drawer-toggle").click();
      await assertDrawerClearAndHit(
        "optics-drawer",
        "declutter-density-slider",
      );
      await page.getByTestId("declutter-density-slider").click();
      await page.getByTestId("optics-preset-nvg").click();
      await page.getByTestId("optics-preset-normal").click();
      await page.keyboard.press("Escape");

      // 3) Draw / WhiteboardTools drawer (stage 1 Pin vertex so wb-clear-btn enables at bottom, Tab + real pointer click)
      await page.getByTestId("whiteboard-drawer-toggle").click();
      await page.getByTestId("wb-mode-pin").click();
      const mapBox = (await page.locator(".safety-hud-canvas").boundingBox())!;
      await page.mouse.click(
        mapBox.x + mapBox.width * 0.5,
        mapBox.y + mapBox.height * 0.88,
      );
      await expect(page.getByTestId("whiteboard-draft-summary")).toContainText(
        "1 vertex staged",
      );
      await page.getByTestId("whiteboard-drawer-toggle").focus();
      await assertDrawerClearAndHit("whiteboard-drawer", "wb-clear-btn");
      await page.getByTestId("wb-clear-btn").click();
      await expect(page.getByTestId("whiteboard-draft-summary")).toContainText(
        "Click map to place pin vertices",
      );
      await page.getByTestId("wb-mode-select").click();
      await page.keyboard.press("Escape");

      // 4) Copilot drawer
      await page.getByTestId("copilot-drawer-toggle").click();
      await assertDrawerClearAndHit("copilot-drawer", "copilot-drawer-close");
      await page.getByTestId("copilot-drawer-close").click();
      await expect(page.getByTestId("copilot-drawer")).toHaveCount(0);
    }

    expect(copStackCustomTiles.pageErrors).toEqual([]);
    expect(copStackCustomTiles.consoleErrors).toEqual([]);
  });
});
