// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { expect, test } from "./fixtures";

test.describe("WebGL2 basemap optics shaders, safety HUD invariance, and screen-space reticle/LOD declutter (M4.3)", () => {
  // spec: cop-ui / Basemap and video-only WebGL2 sensor optics shaders and safety HUD color invariance
  // spec: cop-ui / Screen-space contact reticle, range/bearing callouts, and scale-aware LOD/density declutter overlay
  test("filters only .viewport-surface across Normal/NVG/FLIR/Noir with live WebGL2 shaders while preserving .safety-hud-canvas hues, 1-9 FleetFilmstrip, compact layout, and #... hash sync", async ({
    copStack,
  }) => {
    test.setTimeout(120_000);
    const { page, info } = copStack;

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

    const opticsCanvas = page.getByTestId("optics-surface-canvas");
    const mapHost = page.getByTestId("maplibre-surface-host");
    await expect(mapHost).toHaveAttribute("data-webgl-active", "true", {
      timeout: 15_000,
    });
    await expect(opticsCanvas).toHaveAttribute("data-optics-preset", "normal");
    await expect(opticsCanvas).toHaveAttribute("data-optics-active", "false");
    await expect(opticsCanvas).toHaveAttribute("data-optics-status", "idle");

    // 1. Verify optics canvas sits strictly inside .viewport-surface beneath .safety-hud-canvas.
    const layering = await page.evaluate(() => {
      const surface = document.querySelector(
        '[data-layer="viewport-surface"]',
      ) as HTMLElement | null;
      const optics = document.querySelector(
        '[data-testid="optics-surface-canvas"]',
      ) as HTMLCanvasElement | null;
      const hud = document.querySelector(
        ".safety-hud-canvas",
      ) as HTMLCanvasElement | null;
      if (!surface || !optics || !hud) {
        return null;
      }
      return {
        opticsInsideSurface: surface.contains(optics),
        hudInsideSurface: surface.contains(hud),
        surfaceZ: Number.parseInt(
          window.getComputedStyle(surface).zIndex || "0",
          10,
        ),
        hudZ: Number.parseInt(window.getComputedStyle(hud).zIndex || "0", 10),
      };
    });
    expect(layering).not.toBeNull();
    expect(layering!.opticsInsideSurface).toBe(true);
    expect(layering!.hudInsideSurface).toBe(false);
    expect(layering!.hudZ).toBeGreaterThan(layering!.surfaceZ);

    // 2. Unmodified 1-3 MUST keep selecting FleetFilmstrip vehicles without changing optics preset.
    await page.keyboard.press("1");
    await expect(page.getByTestId("vehicle-authority-banner")).toContainText(
      "UXS #1",
    );
    await expect(opticsCanvas).toHaveAttribute("data-optics-preset", "normal");

    await page.keyboard.press("2");
    await expect(page.getByTestId("vehicle-authority-banner")).toContainText(
      "UXS #2",
    );
    await expect(opticsCanvas).toHaveAttribute("data-optics-preset", "normal");

    // Lightweight 64x64 probe of .optics-surface-canvas (16 KB readback) for polling
    // without starving headless SwiftShader rAF on low-vCPU CI runners.
    const sampleOpticsSurface = async () =>
      page.evaluate(() => {
        const optics = document.querySelector(
          '[data-testid="optics-surface-canvas"]',
        ) as HTMLCanvasElement | null;
        if (!optics || optics.width === 0 || optics.height === 0) {
          return null;
        }
        const probe = document.createElement("canvas");
        probe.width = 64;
        probe.height = 64;
        const pctx = probe.getContext("2d");
        if (!pctx) {
          return null;
        }
        pctx.drawImage(optics, 0, 0, 64, 64);
        const optData = pctx.getImageData(0, 0, 64, 64).data;
        let sumR = 0;
        let sumG = 0;
        let sumB = 0;
        const pxCount = 64 * 64;
        for (let i = 0; i < optData.length; i += 4) {
          sumR += optData[i]!;
          sumG += optData[i + 1]!;
          sumB += optData[i + 2]!;
        }
        return {
          meanR: sumR / pxCount,
          meanG: sumG / pxCount,
          meanB: sumB / pxCount,
        };
      });

    // Separate one-shot HUD safety-green pixel count (never run inside high-frequency polls).
    const countGreenSafetyHudPixels = async () =>
      page.evaluate(() => {
        const hud = document.querySelector(
          ".safety-hud-canvas",
        ) as HTMLCanvasElement | null;
        if (!hud || hud.width === 0 || hud.height === 0) {
          return 0;
        }
        const hudCtx = hud.getContext("2d");
        if (!hudCtx) {
          return 0;
        }
        const hudData = hudCtx.getImageData(0, 0, hud.width, hud.height).data;
        const dpr = hud.width / Math.max(1, hud.clientWidth);
        const byteStride = dpr >= 2 ? 8 : 4;
        let greenSafetyPixels = 0;
        // Stride by 1 pixel (4 bytes) at 1x DPR and 2 pixels (8 bytes) at >=2x DPR so thin strokes are never skipped.
        for (let i = 0; i < hudData.length; i += byteStride) {
          const r = hudData[i]!;
          const g = hudData[i + 1]!;
          const b = hudData[i + 2]!;
          const a = hudData[i + 3]!;
          // #22c55e = (34, 197, 94) on armed healthy vehicles.
          if (a > 120 && g > 160 && g > r + 80 && g > b + 40) {
            greenSafetyPixels += 1;
          }
        }
        return greenSafetyPixels;
      });

    const pollOpts = { intervals: [250, 400, 500], timeout: 20_000 };

    // 3. Press O to activate NVG -> WebGL2 shader compiles and renders green-dominant phosphor pixels.
    await page.keyboard.press("o");
    await expect(opticsCanvas).toHaveAttribute("data-optics-preset", "nvg");
    await expect(opticsCanvas).toHaveAttribute("data-optics-active", "true", {
      timeout: 10_000,
    });
    await expect(opticsCanvas).toHaveAttribute("data-optics-status", "active");
    await expect
      .poll(async () => {
        const s = await sampleOpticsSurface();
        return s !== null && s.meanG > s.meanR && s.meanG > s.meanB;
      }, pollOpts)
      .toBe(true);
    const hudPollOpts = { timeout: 10_000, intervals: [250, 500] };
    await expect
      .poll(() => countGreenSafetyHudPixels(), hudPollOpts)
      .toBeGreaterThan(0);

    // 4. Open compact Optics drawer, switch to FLIR white-hot vs black-hot, ironbow, and adjust declutter slider to 75%.
    const drawerToggle = page.getByTestId("optics-drawer-toggle");
    await drawerToggle.click();
    const drawer = page.getByTestId("optics-drawer");
    await expect(drawer).toBeVisible();

    await page.getByTestId("optics-preset-flir").click();
    await expect(opticsCanvas).toHaveAttribute("data-optics-preset", "flir");
    let flirWhiteHot: Awaited<ReturnType<typeof sampleOpticsSurface>> = null;
    await expect
      .poll(async () => {
        const s = await sampleOpticsSurface();
        if (
          s !== null &&
          s.meanR > 0 &&
          Math.abs(s.meanR - s.meanG) < 3 &&
          Math.abs(s.meanG - s.meanB) < 3
        ) {
          flirWhiteHot = s;
          return true;
        }
        return false;
      }, pollOpts)
      .toBe(true);
    expect(flirWhiteHot).not.toBeNull();

    await page.getByTestId("flir-ramp-black-hot").click();
    await expect(opticsCanvas).toHaveAttribute("data-optics-ramp", "black-hot");
    // On dark tactical basemaps, black-hot inversion raises mean pixel luminance dramatically above white-hot
    // while safety HUD armed green pixels remain strictly present and un-filtered.
    await expect
      .poll(async () => {
        const s = await sampleOpticsSurface();
        return s !== null && s.meanR > flirWhiteHot!.meanR + 80;
      }, pollOpts)
      .toBe(true);
    await expect
      .poll(() => countGreenSafetyHudPixels(), hudPollOpts)
      .toBeGreaterThan(0);

    await page.getByTestId("flir-ramp-ironbow").click();
    await expect(opticsCanvas).toHaveAttribute("data-optics-ramp", "ironbow");

    // Set 0-100% declutter density slider to 75% and verify URL hash + Escape focus return.
    const densitySlider = page.getByTestId("declutter-density-slider");
    await densitySlider.fill("75");
    await expect(page).toHaveURL(/declutter=75/);
    await expect(page).toHaveURL(/optics=flir/);
    await expect(page).toHaveURL(/ramp=ironbow/);

    await densitySlider.focus();
    await page.keyboard.press("Escape");
    await expect(drawer).toBeHidden();
    await expect(drawerToggle).toBeFocused();

    // 5. H advances from intermediate 75% -> 100% (tactical) -> 0% (none).
    await page.keyboard.press("h");
    await expect(page).toHaveURL(/declutter=tactical/);
    await page.keyboard.press("h");
    await expect(page).not.toHaveURL(/declutter=/);

    // 6. Shift+Digit4 jumps directly to High-Contrast Noir, then reload preserves optics state from #... hash.
    await page.keyboard.press("Shift+Digit4");
    await expect(opticsCanvas).toHaveAttribute("data-optics-preset", "noir");
    await expect(page).toHaveURL(/optics=noir/);
    await expect
      .poll(async () => {
        const s = await sampleOpticsSurface();
        return s !== null && s.meanR > 0 && s.meanR < 110;
      }, pollOpts)
      .toBe(true);
    await expect
      .poll(() => countGreenSafetyHudPixels(), hudPollOpts)
      .toBeGreaterThan(0);

    const shareUrl = page.url();
    await page.reload();
    await expect(page).toHaveURL(shareUrl);
    await expect(opticsCanvas).toHaveAttribute("data-optics-preset", "noir", {
      timeout: 15_000,
    });
    await expect(opticsCanvas).toHaveAttribute("data-optics-active", "true", {
      timeout: 15_000,
    });

    // Shift+Digit1 returns cleanly to Normal Optical and idles the optics canvas once 500ms fade settles.
    await page.keyboard.press("Shift+Digit1");
    await expect(opticsCanvas).toHaveAttribute("data-optics-preset", "normal");
    await expect(opticsCanvas).toHaveAttribute("data-optics-active", "false", {
      timeout: 5_000,
    });

    // 7. Compact desktop 1024x768 layout has zero horizontal overflow with Optics chip mounted.
    await page.setViewportSize({ width: 1024, height: 768 });
    await page.waitForTimeout(150);
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - window.innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(0);
  });

  // spec: cop-ui / Basemap and video-only WebGL2 sensor optics shaders and safety HUD color invariance
  test("keeps enabled MapLibre grid composited above active WebGL2 optics and preserves tether on Escape from the open Optics toggle", async ({
    copStack,
  }) => {
    test.setTimeout(120_000);
    const { page, info } = copStack;

    await page.goto(info.baseURL);
    await expect(page.getByTestId("stream-pill-telemetry")).toContainText(
      "Telemetry: Live (3)",
      { timeout: 15_000 },
    );
    await expect(page.getByTestId("stream-pill-fleet")).toContainText(
      "Fleet data: Live · synced",
      { timeout: 15_000 },
    );
    await expect(page.getByTestId("maplibre-surface-host")).toHaveAttribute(
      "data-webgl-active",
      "true",
      { timeout: 15_000 },
    );

    const gridCanvas = page.getByTestId("surface-grid-canvas");
    const opticsCanvas = page.getByTestId("optics-surface-canvas");
    await expect(gridCanvas).toHaveAttribute("data-grid-layer", "above-optics");

    // Verify z-index layering inside .viewport-surface and strict isolation beneath .safety-hud-canvas.
    const layering = await page.evaluate(() => {
      const surface = document.querySelector(
        '[data-layer="viewport-surface"]',
      ) as HTMLElement | null;
      const optics = document.querySelector(
        '[data-testid="optics-surface-canvas"]',
      ) as HTMLCanvasElement | null;
      const grid = document.querySelector(
        '[data-testid="surface-grid-canvas"]',
      ) as HTMLCanvasElement | null;
      const hud = document.querySelector(
        ".safety-hud-canvas",
      ) as HTMLCanvasElement | null;
      if (!surface || !optics || !grid || !hud) {
        return null;
      }
      return {
        gridInsideSurface: surface.contains(grid),
        hudInsideSurface: surface.contains(hud),
        surfaceZ: Number.parseInt(
          window.getComputedStyle(surface).zIndex || "0",
          10,
        ),
        opticsZ: Number.parseInt(
          window.getComputedStyle(optics).zIndex || "0",
          10,
        ),
        gridZ: Number.parseInt(window.getComputedStyle(grid).zIndex || "0", 10),
        hudZ: Number.parseInt(window.getComputedStyle(hud).zIndex || "0", 10),
      };
    });
    expect(layering).not.toBeNull();
    expect(layering!.gridInsideSurface).toBe(true);
    expect(layering!.hudInsideSurface).toBe(false);
    expect(layering!.gridZ).toBeGreaterThan(layering!.opticsZ);
    expect(layering!.hudZ).toBeGreaterThan(layering!.surfaceZ);

    const waitTwoFrames = async () =>
      page.evaluate(
        () =>
          new Promise<void>((resolve) =>
            requestAnimationFrame(() => requestAnimationFrame(() => resolve())),
          ),
      );

    // Sample the actual browser-composited screenshot around the North "N" marker (#60a5fa).
    const countDisplayedNorthGridPixels = async (): Promise<number> => {
      await waitTwoFrames();
      const clip = await page.evaluate(() => {
        const viewport = document.querySelector(
          '[data-testid="tactical-viewport"]',
        ) as HTMLElement | null;
        const toolbar = document.querySelector(
          '[data-testid="viewport-toolbar"]',
        ) as HTMLElement | null;
        if (!viewport) {
          return null;
        }
        const vRect = viewport.getBoundingClientRect();
        const toolbarBottom =
          toolbar && toolbar.offsetHeight > 0
            ? toolbar.offsetTop + toolbar.offsetHeight
            : 46;
        const cx = vRect.width * 0.5;
        const cy = vRect.height * 0.5;
        const axisLen = Math.min(vRect.width, vRect.height) * 0.46;
        const ny = Math.max(toolbarBottom + 14, cy - (axisLen - 10));
        return {
          x: Math.max(0, Math.floor(vRect.left + cx - 32)),
          y: Math.max(0, Math.floor(vRect.top + ny - 16)),
          width: 64,
          height: 36,
        };
      });
      if (!clip) {
        return 0;
      }
      const pngBytes = await page.screenshot({ clip });
      const dataUrl = `data:image/png;base64,${pngBytes.toString("base64")}`;
      return page.evaluate(
        (src) =>
          new Promise<number>((resolve) => {
            const img = new Image();
            img.onload = () => {
              const canvas = document.createElement("canvas");
              canvas.width = img.width;
              canvas.height = img.height;
              const ctx = canvas.getContext("2d");
              if (!ctx) {
                resolve(0);
                return;
              }
              ctx.drawImage(img, 0, 0);
              const px = ctx.getImageData(0, 0, img.width, img.height).data;
              let blueMarkerPixels = 0;
              for (let i = 0; i < px.length; i += 4) {
                const r = px[i]!;
                const g = px[i + 1]!;
                const b = px[i + 2]!;
                // #60a5fa = (96, 165, 250) on the North marker "N".
                if (b > 175 && b > r + 60 && b > g + 30) {
                  blueMarkerPixels += 1;
                }
              }
              resolve(blueMarkerPixels);
            };
            img.onerror = () => resolve(0);
            img.src = src;
          }),
        dataUrl,
      );
    };

    const layersViewToggle = page.getByTestId("layers-view-toggle");
    const layersViewClose = page.getByTestId("layers-view-close");
    await layersViewToggle.click();
    const gridToggleBtn = page
      .getByRole("group", { name: "Tactical layers" })
      .getByRole("button", {
        name: "Grid",
        exact: true,
      });
    const gridPollOpts = { intervals: [300, 500], timeout: 20_000 };

    // 1. Normal mode + MapLibre: Grid ON renders #60a5fa North marker in composited output; OFF clears it.
    await expect(gridToggleBtn).toHaveAttribute("aria-pressed", "true");
    await layersViewClose.click();
    await expect
      .poll(async () => countDisplayedNorthGridPixels(), gridPollOpts)
      .toBeGreaterThan(0);
    await layersViewToggle.click();
    await gridToggleBtn.click();
    await expect(gridToggleBtn).toHaveAttribute("aria-pressed", "false");
    await layersViewClose.click();
    await expect
      .poll(async () => countDisplayedNorthGridPixels(), gridPollOpts)
      .toBe(0);
    await layersViewToggle.click();
    await gridToggleBtn.click();
    await expect(gridToggleBtn).toHaveAttribute("aria-pressed", "true");
    await layersViewClose.click();

    // 2. Active Noir WebGL2 optics + MapLibre: enabled Grid stays visible above .optics-surface-canvas
    // and disappears when toggled off.
    await page.keyboard.press("Shift+Digit4");
    await expect(opticsCanvas).toHaveAttribute("data-optics-preset", "noir");
    await expect(opticsCanvas).toHaveAttribute("data-optics-active", "true", {
      timeout: 10_000,
    });
    await expect(gridCanvas).toHaveAttribute("data-grid-layer", "above-optics");
    await expect
      .poll(async () => countDisplayedNorthGridPixels(), gridPollOpts)
      .toBeGreaterThan(0);
    await layersViewToggle.click();
    await gridToggleBtn.click();
    await expect(gridToggleBtn).toHaveAttribute("aria-pressed", "false");
    await layersViewClose.click();
    await expect
      .poll(async () => countDisplayedNorthGridPixels(), gridPollOpts)
      .toBe(0);
    await layersViewToggle.click();
    await gridToggleBtn.click();
    await expect(gridToggleBtn).toHaveAttribute("aria-pressed", "true");
    await layersViewClose.click();

    // 3. Escape on the open Optics toggle button closes the drawer without untethering;
    // pressing Escape again once closed untethers normally.
    await page.keyboard.press("1");
    const tetherBtn = page.getByRole("button", { name: /^Tether/ });
    await tetherBtn.click();
    await expect(tetherBtn).toHaveAttribute("aria-pressed", "true");
    const drawerToggle = page.getByTestId("optics-drawer-toggle");
    const drawer = page.getByTestId("optics-drawer");
    await drawerToggle.click();
    await expect(drawer).toBeVisible();
    await expect(drawerToggle).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(drawer).toBeHidden();
    await expect(tetherBtn).toHaveAttribute("aria-pressed", "true");
    await page.keyboard.press("Escape");
    await expect(tetherBtn).toHaveAttribute("aria-pressed", "false");
  });
});
