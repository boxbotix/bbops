// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { expect, test } from "./fixtures";

test.describe("Per-vehicle WHEP WebRTC live video, Pilot/COP video pane & aspect-preserving WebGL2 optics (M5 #123)", () => {
  // spec: host-runtime / Optional per-vehicle WHEP stream configuration, offline URL and origin validation, and same-origin metadata route
  // spec: cop-ui / Basemap and video-only WebGL2 sensor optics shaders and safety HUD color invariance
  // spec: cop-ui / Zero-dependency browser WHEP live video store, bandwidth-shedding pause control, and Pilot/COP workspace integration
  test("streams synthetic 16:9 WebRTC loopback video through /video/streams, Fleet Summary PiP, and Vehicle letterbox + map switch across Normal/NVG/FLIR/Noir while shedding sessions on Pause without disturbing C2", async ({
    whepVideoStack,
  }) => {
    test.setTimeout(120_000);
    const { page, info, pageErrors, consoleErrors, getWhepStats } =
      whepVideoStack;

    // 1. Verify read-only GET /video/streams discovery metadata served by live Go host.
    const streamsResp = await page.request.get(`${info.baseURL}/video/streams`);
    expect(streamsResp.status()).toBe(200);
    expect(streamsResp.headers()["cache-control"]).toBe("no-store");
    const streamsBody = (await streamsResp.json()) as {
      streams: Array<Record<string, unknown>>;
    };
    expect(streamsBody.streams).toEqual([
      {
        id: "whep-1",
        name: "Quad Front EO",
        vehicle_key: "1",
        sysid: 1,
        has_endpoint: false,
        protocol: "whep",
        media_type: "video",
        whep_url: getWhepStats().whepUrl,
        origin: new URL(getWhepStats().whepUrl).origin,
      },
    ]);

    await page.setViewportSize({ width: 1024, height: 768 });
    await page.goto(info.baseURL);
    await expect(page.getByTestId("stream-pill-telemetry")).toContainText(
      "Telemetry: Live (3)",
      { timeout: 15_000 },
    );
    await expect(page.getByTestId("stream-pill-fleet")).toContainText(
      "Fleet data: Live · synced",
      { timeout: 15_000 },
    );

    // 2. Select UXS #1 (Quadcopter) in Fleet (CopWorkspace): ONE control group in ownship Summary,
    // ZERO extra .viewport-toolbar video chips, and live 320x180 (16:9) inset PiP <video> inside .viewport-surface.
    await page.keyboard.press("1");
    await expect(page.getByTestId("vehicle-authority-banner")).toContainText(
      "UXS #1",
    );
    await expect(page.getByTestId("cop-video-controls")).toHaveCount(1);
    await expect(page.getByTestId("viewport-toolbar")).not.toContainText(
      "Pause Video",
    );
    await expect(page.getByTestId("cop-video-status")).toHaveText(
      "Video: Live",
      { timeout: 15_000 },
    );

    const copVideo = page.getByTestId("cop-video-element");
    await expect(copVideo).toBeVisible();
    await expect
      .poll(
        async () =>
          copVideo.evaluate((el) => {
            const v = el as HTMLVideoElement;
            const surface = document.querySelector(
              '[data-layer="viewport-surface"]',
            );
            return {
              insideSurface: Boolean(surface?.contains(v)),
              readyState: v.readyState,
              videoWidth: v.videoWidth,
              videoHeight: v.videoHeight,
              tabIndex: v.getAttribute("tabindex"),
            };
          }),
        { timeout: 10_000, intervals: [200, 400] },
      )
      .toEqual({
        insideSurface: true,
        readyState: expect.any(Number),
        videoWidth: 320,
        videoHeight: 180,
        tabIndex: "-1",
      });
    expect(getWhepStats().createdSessions).toHaveLength(1);
    expect(getWhepStats().deletedSessions).toHaveLength(0);

    // Activate NVG in Fleet: both uncovered map backdrop and inset PiP video filter through .optics-surface-canvas
    // while .safety-hud-canvas armed green (#22c55e) pixels remain invariant.
    const opticsCanvas = page.getByTestId("optics-surface-canvas");
    await page.keyboard.press("o");
    await expect(opticsCanvas).toHaveAttribute("data-optics-preset", "nvg");
    await expect(opticsCanvas).toHaveAttribute("data-optics-active", "true", {
      timeout: 10_000,
    });

    const countGreenSafetyHudPixels = async () =>
      page.evaluate(() => {
        const hud = document.querySelector(
          ".safety-hud-canvas",
        ) as HTMLCanvasElement | null;
        const ctx = hud?.getContext("2d");
        if (!hud || !ctx || hud.width === 0 || hud.height === 0) {
          return 0;
        }
        const data = ctx.getImageData(0, 0, hud.width, hud.height).data;
        let greenPx = 0;
        for (let i = 0; i < data.length; i += 8) {
          const r = data[i]!;
          const g = data[i + 1]!;
          const b = data[i + 2]!;
          const a = data[i + 3]!;
          if (a > 120 && g > 160 && g > r + 80 && g > b + 40) {
            greenPx += 1;
          }
        }
        return greenPx;
      });

    await expect
      .poll(() => countGreenSafetyHudPixels(), { timeout: 5_000 })
      .toBeGreaterThan(0);

    // 3. Switch to Vehicle (PilotWorkspace) via [D]: reuses the active WebRTC session (still 1 created, 0 deleted),
    // mounts full-surface 16:9 letterboxed <video> inside non-16:9 1024x768 viewport, and preserves Pilot map access.
    await page.keyboard.press("d");
    await expect(page.getByTestId("pilot-workspace")).toBeVisible();
    await expect(page.getByTestId("pilot-video-controls")).toHaveCount(1);
    await expect(page.getByTestId("pilot-video-status")).toHaveText(
      "Video: Live",
    );
    expect(getWhepStats().createdSessions).toHaveLength(1);
    expect(getWhepStats().deletedSessions).toHaveLength(0);

    const pilotVideo = page.getByTestId("pilot-video-element");
    await expect(pilotVideo).toBeVisible();
    await expect
      .poll(
        async () =>
          pilotVideo.evaluate((el) => {
            const v = el as HTMLVideoElement;
            return (
              v.readyState >= 2 && v.videoWidth === 320 && v.videoHeight === 180
            );
          }),
        { timeout: 10_000, intervals: [200, 400] },
      )
      .toBe(true);

    // Sample 64x64 grid of .optics-surface-canvas: outer edge columns (pillarbox in wide Map-Primary),
    // outer edge rows (letterbox in tall 50/50 Split), and center 16:9 video content band.
    const samplePilotOpticsBands = async () =>
      page.evaluate(() => {
        const optics = document.querySelector(
          '[data-testid="optics-surface-canvas"]',
        ) as HTMLCanvasElement | null;
        if (!optics || optics.width < 32 || optics.height < 32) {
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
        const img = pctx.getImageData(0, 0, 64, 64).data;
        const sampleRow = (row: number) => {
          let r = 0;
          let g = 0;
          let b = 0;
          let count = 0;
          for (let x = 16; x < 48; x += 1) {
            const idx = (row * 64 + x) * 4;
            r += img[idx]!;
            g += img[idx + 1]!;
            b += img[idx + 2]!;
            count += 1;
          }
          return { meanR: r / count, meanG: g / count, meanB: b / count };
        };
        const sampleCol = (col: number) => {
          let r = 0;
          let g = 0;
          let b = 0;
          let count = 0;
          for (let y = 16; y < 48; y += 1) {
            const idx = (y * 64 + col) * 4;
            r += img[idx]!;
            g += img[idx + 1]!;
            b += img[idx + 2]!;
            count += 1;
          }
          return { meanR: r / count, meanG: g / count, meanB: b / count };
        };
        return {
          topBar: sampleRow(1),
          bottomBar: sampleRow(62),
          leftBar: sampleCol(0),
          rightBar: sampleCol(63),
          centerVideo: sampleRow(32),
        };
      });

    const pollOpts = { timeout: 15_000, intervals: [250, 400, 500] };

    // Map-Primary (~1.93:1 wider than 16:9): NVG center video is bright phosphor green while left/right pillarbox bars stay dark (#05080f < 25).
    await expect
      .poll(async () => {
        const bands = await samplePilotOpticsBands();
        return (
          bands !== null &&
          bands.centerVideo.meanG > 110 &&
          bands.centerVideo.meanG > bands.centerVideo.meanR + 60 &&
          bands.centerVideo.meanG > bands.centerVideo.meanB + 40 &&
          bands.leftBar.meanG < 25 &&
          bands.rightBar.meanG < 25
        );
      }, pollOpts)
      .toBe(true);

    // Swap to 50/50 Split [M] (~0.96:1 taller than 16:9) -> switches from left/right pillarbox to top/bottom letterbox!
    await page.keyboard.press("m");
    await expect(page.getByTestId("pilot-split-view")).toBeVisible();

    // Switch to FLIR Black-Hot in 50/50 Split: center video is grayscale while scissored top/bottom letterbox bars
    // STILL stay dark (#05080f < 25) rather than inverting to white 255!
    const drawerToggle = page.getByTestId("optics-drawer-toggle");
    await drawerToggle.click();
    await page.getByTestId("optics-preset-flir").click();
    await page.getByTestId("flir-ramp-black-hot").click();
    await page.keyboard.press("Escape");
    await expect
      .poll(async () => {
        const bands = await samplePilotOpticsBands();
        return (
          bands !== null &&
          Math.abs(bands.centerVideo.meanR - bands.centerVideo.meanG) < 4 &&
          Math.abs(bands.centerVideo.meanG - bands.centerVideo.meanB) < 4 &&
          bands.centerVideo.meanR > 25 &&
          bands.topBar.meanR < 25 &&
          bands.bottomBar.meanR < 25
        );
      }, pollOpts)
      .toBe(true);

    // Switch to Noir (Shift+Digit4), then back to Normal (Shift+Digit1).
    await page.keyboard.press("Shift+Digit4");
    await expect(opticsCanvas).toHaveAttribute("data-optics-preset", "noir");
    await expect
      .poll(async () => {
        const bands = await samplePilotOpticsBands();
        return (
          bands !== null &&
          bands.centerVideo.meanB > 25 &&
          bands.centerVideo.meanR < 120 &&
          bands.topBar.meanB < 25
        );
      }, pollOpts)
      .toBe(true);
    await expect
      .poll(() => countGreenSafetyHudPixels(), { timeout: 5_000 })
      .toBeGreaterThan(0);

    await page.keyboard.press("Shift+Digit1");
    await expect(opticsCanvas).toHaveAttribute("data-optics-preset", "normal");
    await expect(opticsCanvas).toHaveAttribute("data-optics-active", "false", {
      timeout: 5_000,
    });

    // Show Map / Show Video preserves Pilot map access without closing or deleting the active WebRTC session.
    const surfaceToggle = page.getByTestId("pilot-surface-toggle");
    await expect(surfaceToggle).toHaveText("Show Map");
    await surfaceToggle.click();
    await expect(surfaceToggle).toHaveText("Show Video");
    await expect(pilotVideo).toHaveCount(0);
    expect(getWhepStats().deletedSessions).toHaveLength(0);
    await surfaceToggle.click();
    await expect(pilotVideo).toBeVisible();

    // 4. Pause Video immediately closes local WebRTC, sends HTTP DELETE for session s-1, and leaves 0xB1 C2 undisturbed.
    const pauseBtn = page.getByTestId("pilot-video-pause-btn");
    await expect(pauseBtn).toHaveText("Pause Video");
    await pauseBtn.click();
    await expect(page.getByTestId("pilot-video-status")).toHaveText(
      "Video: Paused",
    );
    await expect(pilotVideo).toHaveCount(0);
    await expect
      .poll(() => getWhepStats().deletedSessions.length, { timeout: 5_000 })
      .toBe(1);

    // Issue a real 0xB1 discrete C2 command (Hold Position) while video is paused -> COMMAND ACCEPTED.
    await page.getByRole("button", { name: "Hold Position" }).click();
    await expect(page.getByTestId("pilot-guarded-actions")).toContainText(
      "COMMAND ACCEPTED",
      { timeout: 10_000 },
    );

    // Resume Video negotiates session s-2 and returns to Video: Live.
    await expect(pauseBtn).toHaveText("Resume Video");
    await pauseBtn.click();
    await expect(page.getByTestId("pilot-video-status")).toHaveText(
      "Video: Live",
      { timeout: 15_000 },
    );
    expect(getWhepStats().createdSessions).toHaveLength(2);

    // 5. Unconfigured UXS #2 (Rover) tears down s-2 and displays Video: Unavailable; external contact withholds all video/authority UI.
    await page.keyboard.press("2");
    await expect(page.getByTestId("vehicle-authority-banner")).toContainText(
      "UXS #2",
    );
    await expect(page.getByTestId("pilot-video-status")).toHaveText(
      "Video: Unavailable",
    );
    await expect(page.getByTestId("pilot-video-pause-btn")).toHaveCount(0);
    await expect
      .poll(() => getWhepStats().deletedSessions.length, { timeout: 5_000 })
      .toBe(2);

    // Select external contact via Fleet roster -> zero video controls in Fleet or Vehicle.
    await page.keyboard.press("g");
    const rosterToggle = page.getByTestId("cop-roster-toggle");
    if ((await rosterToggle.getAttribute("aria-expanded")) === "false") {
      await rosterToggle.click();
    }
    await page.getByTestId("cop-roster-contact").first().click();
    await expect(page.getByTestId("cop-video-controls")).toHaveCount(0);
    await expect(page.locator("video")).toHaveCount(0);
    await page.keyboard.press("d");
    await expect(page.getByTestId("pilot-contact-isolation")).toBeVisible();
    await expect(page.getByTestId("pilot-video-controls")).toHaveCount(0);
    await expect(page.locator("video")).toHaveCount(0);

    // 6. Verify zero horizontal overflow at 1024x768 and 200% zoom (512x384), and zero console/pageerror faults.
    await page.keyboard.press("1");
    for (const vp of [
      { width: 1024, height: 768 },
      { width: 512, height: 384 },
    ]) {
      await page.setViewportSize(vp);
      await page.waitForTimeout(100);
      const overflow = await page.evaluate(
        () => document.documentElement.scrollWidth - window.innerWidth,
      );
      expect(overflow).toBeLessThanOrEqual(0);
    }

    expect(pageErrors).toEqual([]);
    expect(consoleErrors).toEqual([]);
  });
});
