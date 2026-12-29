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

    const hasGreenSafetyHudPixel = async () =>
      page.evaluate(() => {
        const hud = document.querySelector(
          ".safety-hud-canvas",
        ) as HTMLCanvasElement | null;
        const ctx = hud?.getContext("2d");
        if (!hud || !ctx || hud.width === 0 || hud.height === 0) {
          return false;
        }
        const data = ctx.getImageData(0, 0, hud.width, hud.height).data;
        for (let i = 0; i < data.length; i += 4) {
          const r = data[i]!;
          const g = data[i + 1]!;
          const b = data[i + 2]!;
          const a = data[i + 3]!;
          if (a > 120 && g > 160 && g > r + 80 && g > b + 40) {
            return true;
          }
        }
        return false;
      });

    await expect
      .poll(() => hasGreenSafetyHudPixel(), { timeout: 10_000 })
      .toBe(true);

    // 3. Switch to Vehicle (PilotWorkspace) via [D]: reuses the active WebRTC session (still 1 created, 0 deleted),
    // mounts full-surface 16:9 letterboxed <video> inside non-16:9 1024x768 viewport, clears 2D map canvases,
    // suppresses map drag & map-only controls while keeping WebGL2 Optics active, and updates heading to VIDEO-PRIMARY.
    await page.keyboard.press("d");
    await expect(page.getByTestId("pilot-workspace")).toBeVisible();
    await expect(page.getByTestId("pilot-video-controls")).toHaveCount(1);
    await expect(page.getByTestId("pilot-video-status")).toHaveText(
      "Video: Live",
    );
    await expect(page.getByTestId("pilot-mode-label")).toContainText(
      "Vehicle · Live Video + Horizon Inset",
    );
    await expect(page.getByTestId("layers-view-toggle")).toHaveCount(0);
    await expect(page.getByTestId("show-fleet-btn")).toHaveCount(0);
    await expect(page.getByTestId("optics-drawer-toggle")).toBeVisible();
    expect(getWhepStats().createdSessions).toHaveLength(1);
    expect(getWhepStats().deletedSessions).toHaveLength(0);

    const hasAnyMapCanvasPixel = async () =>
      page.evaluate(() => {
        for (const sel of [".safety-hud-canvas", ".surface-grid-canvas"]) {
          const c = document.querySelector(sel) as HTMLCanvasElement | null;
          const ctx = c?.getContext("2d");
          if (!c || !ctx || c.width === 0 || c.height === 0) continue;
          const data = ctx.getImageData(0, 0, c.width, c.height).data;
          for (let i = 0; i < data.length; i += 4) {
            if (data[i + 3]! > 0) return true;
          }
        }
        return false;
      });
    await expect
      .poll(() => hasAnyMapCanvasPixel(), { timeout: 10_000 })
      .toBe(false);

    // Pointer drag across full-surface video is ignored (zero cam=/ned= pan mutation).
    const videoBox = await page
      .getByTestId("pilot-video-element")
      .boundingBox();
    expect(videoBox).not.toBeNull();
    await page.mouse.move(
      videoBox!.x + videoBox!.width * 0.4,
      videoBox!.y + videoBox!.height * 0.4,
    );
    await page.mouse.down();
    await page.mouse.move(
      videoBox!.x + videoBox!.width * 0.65,
      videoBox!.y + videoBox!.height * 0.6,
      { steps: 4 },
    );
    await page.mouse.up();
    expect(new URL(page.url()).hash).not.toContain("cam=");
    expect(new URL(page.url()).hash).not.toContain("ned=");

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

    // Wide Video-Primary (1280x720 -> ~2.3:1 wider than 16:9): NVG center video is bright phosphor green while left/right pillarbox bars stay dark (#05080f < 25).
    await page.setViewportSize({ width: 1280, height: 720 });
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
    await page.setViewportSize({ width: 1024, height: 768 });

    // Swap to 50/50 Split [M] (~0.96:1 taller than 16:9) -> switches from left/right pillarbox to top/bottom letterbox and VIDEO SPLIT heading!
    await page.keyboard.press("m");
    await expect(page.getByTestId("pilot-split-view")).toBeVisible();
    await expect(page.getByTestId("pilot-mode-label")).toContainText(
      "Vehicle · Split Horizon + Live Video",
    );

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
    expect(await hasGreenSafetyHudPixel()).toBe(false);

    await page.keyboard.press("Shift+Digit1");
    await expect(opticsCanvas).toHaveAttribute("data-optics-preset", "normal");
    await expect(opticsCanvas).toHaveAttribute("data-optics-active", "false", {
      timeout: 5_000,
    });

    // Show Map restores 2D map markers (#22c55e), map controls, and MAP SPLIT heading without closing or deleting the WebRTC session;
    // returning to Show Video recovers unmounted map-toolbar focus to optics-drawer-toggle and clears map canvases again.
    const surfaceToggle = page.getByTestId("pilot-surface-toggle");
    await expect(surfaceToggle).toHaveText("Show Map");
    await surfaceToggle.click();
    await expect(surfaceToggle).toHaveText("Show Video");
    await expect(pilotVideo).toHaveCount(0);
    await expect(page.getByTestId("pilot-mode-label")).toContainText(
      "Vehicle · Split Horizon + Map",
    );
    await expect
      .poll(() => hasGreenSafetyHudPixel(), { timeout: 10_000 })
      .toBe(true);
    expect(getWhepStats().deletedSessions).toHaveLength(0);

    // Stage a Pin + Title "Alpha" in Draw, toggle Layers & View, and round-trip Show Video -> Show Map:
    // both staged geometry and form fields MUST persist without silent reset!
    await page.getByTestId("whiteboard-drawer-toggle").click();
    await page.getByTestId("wb-mode-pin").click();
    const mapSplitBox = (await page
      .locator(".safety-hud-canvas")
      .boundingBox())!;
    await page.mouse.click(
      mapSplitBox.x + mapSplitBox.width * 0.5,
      mapSplitBox.y + mapSplitBox.height * 0.78,
    );
    await expect(page.getByTestId("whiteboard-draft-summary")).toContainText(
      "1 vertex staged",
    );
    await page.getByTestId("wb-title-input").fill("Alpha");

    await page.getByTestId("layers-view-toggle").click();
    await expect(page.getByTestId("whiteboard-drawer")).toHaveCount(0);
    await page
      .getByRole("group", { name: "Tactical layers" })
      .getByRole("button", { name: "Trails" })
      .click();
    await page
      .getByRole("group", { name: "Tactical layers" })
      .getByRole("button", { name: "Trails" })
      .click();
    await page.getByTestId("whiteboard-drawer-toggle").click();
    await expect(page.getByTestId("whiteboard-draft-summary")).toContainText(
      "1 vertex staged",
    );
    await expect(page.getByTestId("wb-title-input")).toHaveValue("Alpha");

    await page.getByTestId("layers-view-toggle").click();
    await page.getByTestId("oblique-pitch-btn").focus();
    await surfaceToggle.evaluate((el) => (el as HTMLButtonElement).click());
    await expect(surfaceToggle).toHaveText("Show Map");
    await expect(pilotVideo).toBeVisible();
    await expect(page.getByTestId("layers-view-drawer")).toHaveCount(0);
    await expect(page.getByTestId("whiteboard-drawer")).toHaveCount(0);
    await expect(page.getByTestId("optics-drawer-toggle")).toBeFocused();
    await expect
      .poll(() => hasAnyMapCanvasPixel(), { timeout: 10_000 })
      .toBe(false);

    // Return to Show Map -> reopen Draw -> confirm staged vertex and "Alpha" title survived video transition, then Clear explicitly and return to Show Video.
    await surfaceToggle.click();
    await page.getByTestId("whiteboard-drawer-toggle").click();
    await expect(page.getByTestId("whiteboard-draft-summary")).toContainText(
      "1 vertex staged",
    );
    await expect(page.getByTestId("wb-title-input")).toHaveValue("Alpha");
    await page.getByTestId("wb-clear-btn").click();
    await expect(page.getByTestId("whiteboard-draft-summary")).toContainText(
      "Click map to place pin vertices",
    );
    await page.keyboard.press("Escape");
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

    // 6. Verify narrow 390x844 Vehicle · Live Video <-> Vehicle · Map heading + wide restoration, and zero horizontal overflow across 1024x768, 512x384, and 390x844.
    await page.keyboard.press("1");
    await expect(page.getByTestId("pilot-video-status")).toHaveText(
      "Video: Live",
      { timeout: 15_000 },
    );
    await page.setViewportSize({ width: 390, height: 844 });
    await expect(page.getByTestId("pilot-mode-label")).toHaveText(
      "Vehicle · Live Video",
    );
    await expect(page.getByTestId("vehicle-hud")).toHaveCount(0);
    await page.getByTestId("pilot-surface-toggle").click();
    await expect(page.getByTestId("pilot-mode-label")).toHaveText(
      "Vehicle · Map",
    );
    await page.getByTestId("pilot-surface-toggle").click();
    await expect(page.getByTestId("pilot-mode-label")).toHaveText(
      "Vehicle · Live Video",
    );

    for (const vp of [
      { width: 390, height: 844 },
      { width: 1024, height: 768 },
      { width: 512, height: 384 },
    ]) {
      await page.setViewportSize(vp);
      await expect
        .poll(
          () =>
            page.evaluate(
              () => document.documentElement.scrollWidth - window.innerWidth,
            ),
          { timeout: 5_000 },
        )
        .toBeLessThanOrEqual(0);
    }
    await page.setViewportSize({ width: 1024, height: 768 });
    await expect(page.getByTestId("pilot-mode-label")).toContainText(
      "Vehicle · Split Horizon + Live Video",
    );

    expect(pageErrors).toEqual([]);
    expect(consoleErrors).toEqual([]);
  });

  // spec: cop-ui / Full-stack headless browser COP end-to-end verification and visual legibility
  // spec: cop-ui / Gapless ENTITY_STATES SKG store, external contact separation, and GraphQL client
  // spec: cop-ui / Primary attitude HUD, 4-state ControlAuthority banner, and external contact UI isolation
  // spec: cop-ui / Fleet health readiness, per-vehicle observation freshness, and last-known fault retention
  // spec: cop-ui / Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
  test("verifies active teleop Escape release inside SITL drawer, fresh P4 keeping Telemetry Live, live-video stale lock copy, and colliding <host:port> target disambiguation across Roster, headers, ControlPanel, and confirmations (#137)", async ({
    whepVideoStack,
  }) => {
    test.setTimeout(120_000);
    const {
      page,
      info,
      pageErrors,
      consoleErrors,
      triggerTrunkPull,
      restoreTrunkHealth,
      setPeriodicPaused,
      spawnCollidingPeer,
      getWhepStats,
    } = whepVideoStack;

    const teleopPosts: Array<{
      sysid?: number;
      engage?: boolean;
      stop?: boolean;
    }> = [];
    page.on("request", (req) => {
      if (
        req.method() === "POST" &&
        new URL(req.url()).pathname === "/control/teleop"
      ) {
        try {
          const parsed = JSON.parse(req.postData() ?? "{}") as {
            sysid?: number;
            engage?: boolean;
            stop?: boolean;
          };
          teleopPosts.push(parsed);
        } catch {
          // Ignore malformed payloads.
        }
      }
    });

    await page.setViewportSize({ width: 1024, height: 768 });
    await page.goto(
      `${info.baseURL}/#mode=pilot&sel=${encodeURIComponent(info.vehicles.quadcopter)}`,
    );
    await expect(page.getByTestId("stream-pill-telemetry")).toContainText(
      "Telemetry: Live (3)",
      { timeout: 15_000 },
    );
    await expect(page.getByTestId("pilot-video-status")).toHaveText(
      "Video: Live",
      { timeout: 15_000 },
    );

    const banner = page.getByTestId("vehicle-authority-banner").first();
    const controlPanel = page.getByTestId("control-panel");
    const engageBtn = controlPanel.getByTestId("teleop-engage-btn");
    await expect(banner.getByTestId("authority-badge")).toHaveText(
      "Autonomous mode active",
    );
    await controlPanel.getByTestId("cmd-mode-teleop").click();
    await expect(
      controlPanel.getByTestId("control-command-status"),
    ).toHaveAttribute("data-phase", "confirmed", { timeout: 10_000 });
    await expect(engageBtn).toBeEnabled({ timeout: 10_000 });
    await expect(banner.getByTestId("authority-badge")).toHaveText(
      "Manual control ready",
    );

    // Pause software WebRTC video during the 240ms-lease teleop Escape check so 30fps SwiftShader VP8
    // encode/decode does not starve renewal timers, then resume live video for the stale-telemetry check.
    const videoPauseBtn = page.getByTestId("pilot-video-pause-btn");
    await videoPauseBtn.click();
    await expect(page.getByTestId("pilot-video-status")).toHaveText(
      "Video: Paused",
    );

    // 1. Open SITL drawer, engage teleop -> "Manual control active · Esc to release", focus inside drawer,
    //    and press unmodified Escape: releases teleop ONCE, closes drawer, and returns focus to sitl-lab-toggle.
    const sitlToggle = controlPanel.getByTestId("sitl-lab-toggle");
    await sitlToggle.click();
    const sitlDrawer = controlPanel.getByTestId("sitl-lab-drawer");
    await expect(sitlDrawer).toBeVisible();
    const sitlBlackoutBtn = sitlDrawer.getByTestId("sitl-blackout-btn");

    // Let SwiftShader complete initial MapLibre/HUD canvas paint/GC before starting the 240ms teleop lease.
    await page.waitForTimeout(250);
    await page.evaluate(
      () =>
        new Promise<void>((resolve) =>
          requestAnimationFrame(() => requestAnimationFrame(() => resolve())),
        ),
    );
    for (let attempt = 1; attempt <= 3; attempt += 1) {
      const expiredBanner = page.getByTestId("control-error-banner");
      if (await expiredBanner.isVisible()) {
        await expiredBanner.getByRole("button", { name: "Dismiss" }).click();
      }
      await engageBtn.click();
      try {
        await expect(controlPanel).toHaveAttribute("data-engaged", "true", {
          timeout: 2_000,
        });
        break;
      } catch (err) {
        if (attempt === 3) {
          throw err;
        }
      }
    }
    await expect(banner.getByTestId("authority-badge")).toHaveText(
      "Manual control active · Esc to release",
    );
    await expect(
      controlPanel.getByTestId("control-engagement-banner"),
    ).toContainText("Manual control active · Esc to release");

    await sitlBlackoutBtn.focus();
    await expect(controlPanel).toHaveAttribute("data-engaged", "true");

    const stopsBeforeEsc = teleopPosts.filter((p) => p.stop === true).length;
    await page.keyboard.press("Escape");
    await expect(controlPanel).toHaveAttribute("data-engaged", "false", {
      timeout: 3_000,
    });
    await expect(sitlDrawer).toHaveCount(0);
    await expect(sitlToggle).toBeFocused();
    await expect(banner.getByTestId("authority-badge")).toHaveText(
      "Manual control ready",
    );
    await expect
      .poll(() => teleopPosts.filter((p) => p.stop === true).length, {
        timeout: 3_000,
      })
      .toBe(stopsBeforeEsc + 1);

    // Resume live WHEP video before testing fresh P4 burst and live-video telemetry aging.
    await videoPauseBtn.click();
    await expect(page.getByTestId("pilot-video-status")).toHaveText(
      "Video: Live",
      { timeout: 15_000 },
    );

    // 2. Fresh P4 trunk-pull burst keeps Telemetry: Live (3) while surfacing plain-English P4 (zero P0),
    //    and unique-peer <host:port> tooltips remain available across Filmstrip, Exceptions, Diagnostics, and Analysis!
    const extractEndpointFromEntityId = (entityId: string): string => {
      const m = /\.v4-127-0-0-1-p(\d+)-s1$/.exec(entityId);
      if (!m) {
        throw new Error(`unexpected colliding entityId ${entityId}`);
      }
      return `127.0.0.1:${m[1]}`;
    };
    const peer1Endpoint = extractEndpointFromEntityId(info.vehicles.quadcopter);

    await triggerTrunkPull(1);
    await expect(banner.getByTestId("authority-badge")).toHaveText(
      "Vehicle failsafe active · manual control unavailable",
      { timeout: 5_000 },
    );
    await expect(banner.getByTestId("authority-badge")).toHaveAttribute(
      "title",
      "P4 McuFailsafe · mcu-failsafe",
    );
    await expect(page.getByTestId("stream-pill-telemetry")).toContainText(
      "Telemetry: Live (3)",
    );
    await expect(page.locator("body")).not.toContainText("P0 MCU FAILSAFE");

    const uniquePeer1Card = page.locator(
      `[data-testid="filmstrip-item"][data-entity-id="${info.vehicles.quadcopter}"]`,
    );
    await expect(uniquePeer1Card).toHaveAttribute(
      "title",
      new RegExp(
        `\\(${peer1Endpoint.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}\\)$`,
      ),
    );

    // Check unique-peer endpoint tooltips on Fleet Exceptions, Diagnostics, and Analysis before returning to Vehicle workspace.
    await page.getByTestId("workspace-tab-cop").click();
    await page.getByTestId("cop-solo-tab-alerts").click();
    await expect(page.locator(".exception-select").first()).toHaveAttribute(
      "title",
      `UXS #1 (${peer1Endpoint}) · P4 McuFailsafe · mcu-failsafe`,
    );
    await page.getByTestId("workspace-tab-bench").click();
    await expect(page.getByTestId("bench-scope-target")).toHaveAttribute(
      "title",
      `UXS #1 · quadcopter (${peer1Endpoint})`,
    );
    await page.getByTestId("workspace-tab-cortex").click();
    await expect(page.getByTestId("cortex-target-context")).toHaveAttribute(
      "title",
      new RegExp(
        `\\(${peer1Endpoint.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}\\)$`,
      ),
    );
    await page.getByTestId("workspace-tab-pilot").click();
    await expect(page.getByTestId("pilot-video-status")).toHaveText(
      "Video: Live",
      { timeout: 15_000 },
    );

    // 3. Pause UXS #1 telemetry while WHEP video remains Live -> Telemetry degrades to Partial (2/3 live),
    //    retains last-known P4 fault, and once link_lost locks all buttons shows "Video live · vehicle data <N>s old · controls locked".
    await setPeriodicPaused(1, true);
    await expect(page.getByTestId("pilot-video-status")).toHaveText(
      "Video: Live",
    );
    await expect(page.getByTestId("stream-pill-telemetry")).toContainText(
      "Telemetry: Partial (2/3 live)",
      { timeout: 12_000 },
    );
    await expect(banner.getByTestId("vehicle-freshness-badge")).toHaveText(
      /^Video live · vehicle data \d+s old · controls locked$/,
      { timeout: 12_000 },
    );
    await expect(page.getByTestId("pilot-freshness-chip")).toHaveText(
      /^Video live · vehicle data \d+s old · controls locked$/,
    );
    await expect(controlPanel.getByTestId("teleop-pad-hint")).toHaveText(
      /^Video live · vehicle data \d+s old · controls locked$/,
    );
    await expect(banner.getByTestId("authority-badge")).toHaveText(
      "Vehicle failsafe active · manual control unavailable",
    );

    // Restore UXS #1 telemetry and trunk health.
    await setPeriodicPaused(1, false);
    await restoreTrunkHealth(1);
    await expect(page.getByTestId("stream-pill-telemetry")).toContainText(
      "Telemetry: Live (3)",
      { timeout: 10_000 },
    );

    // 4. Spawn colliding sysid=1 peer on a second loopback UDP port and verify <host:port> across
    //    FleetFilmstrip, Fleet Roster, AuthorityBanner, VehicleHud, ControlPanel, and #76 -> #77 COMMAND ACCEPTED.
    const peer2EntityId = await spawnCollidingPeer(1);
    const peer2Endpoint = extractEndpointFromEntityId(peer2EntityId);
    expect(peer1Endpoint).not.toBe(peer2Endpoint);

    await expect(page.getByTestId("stream-pill-telemetry")).toContainText(
      "Telemetry: Live (4)",
      { timeout: 10_000 },
    );
    const peer1Card = page.locator(
      `[data-testid="filmstrip-item"][data-entity-id="${info.vehicles.quadcopter}"]`,
    );
    const peer2Card = page.locator(
      `[data-testid="filmstrip-item"][data-entity-id="${peer2EntityId}"]`,
    );
    await expect(peer1Card).toContainText(`#1 · ${peer1Endpoint}`);
    await expect(peer2Card).toContainText(`#1 · ${peer2Endpoint}`);

    // Select colliding peer 2 (disarmed Bench P2) in Vehicle workspace and issue Hold Position -> COMMAND ACCEPTED naming peer2Endpoint!
    await peer2Card.click();
    await expect(banner).toContainText(
      `UXS #1 · ${peer2Endpoint} · quadcopter`,
    );
    await expect(banner.getByTestId("authority-badge")).toHaveText(
      "Manual mode selected · disarmed",
    );
    await expect(page.getByTestId("vehicle-hud")).toContainText(
      `SYS#1 · ${peer2Endpoint} · quadcopter`,
    );
    await expect(controlPanel).toContainText(
      `UXS #1 · ${peer2Endpoint} · quadcopter`,
    );
    await expect(controlPanel.getByTestId("cmd-arm")).toContainText(
      `Hold to Arm UXS #1 · ${peer2Endpoint}`,
    );
    await expect(controlPanel.getByTestId("cmd-arm")).toBeDisabled();
    await expect(controlPanel.getByTestId("cmd-disarm")).toHaveAttribute(
      "data-hold-mode",
      "instant",
    );
    await expect(controlPanel.getByTestId("cmd-disarm")).toBeDisabled();
    await expect(
      controlPanel.getByTestId("control-arm-switch-reason"),
    ).toHaveText("Use RC hardware arm switch");

    await controlPanel.getByTestId("cmd-hold-position").click();
    const cmdStatus = controlPanel.getByTestId("control-command-status");
    await expect(cmdStatus).toHaveAttribute("data-phase", "confirmed", {
      timeout: 10_000,
    });
    await expect(cmdStatus).toContainText("COMMAND ACCEPTED");
    await expect(controlPanel.getByTestId("control-command-target")).toHaveText(
      `UXS #1 · ${peer2Endpoint}`,
    );

    // Switch to Fleet workspace and verify Roster + Summary disambiguate <host:port> without clipping the endpoint element
    // across 1024x768 (196px rail, both panels open), 1440x900 (220px rail, both panels open), and 200% zoom (720x450, 512x384),
    // including 160-character vehicle names and full IPv6 [2001:db8:85a3:0:0:8a2e:370:7334]:14563 endpoints!
    await page.getByTestId("workspace-tab-cop").click();
    await page.getByTestId("cop-solo-tab-summary").click();
    const rosterToggle = page.getByTestId("cop-roster-toggle");
    const inspectorToggle = page.getByTestId("cop-inspector-toggle");
    if ((await rosterToggle.getAttribute("aria-expanded")) === "false") {
      await rosterToggle.click();
    }
    if ((await inspectorToggle.getAttribute("aria-expanded")) === "false") {
      await inspectorToggle.click();
    }
    const rosterPanel = page.getByTestId("cop-roster");
    await expect(rosterPanel).toContainText(peer1Endpoint);
    await expect(rosterPanel).toContainText(peer2Endpoint);
    await expect(page.getByTestId("cop-summary-identity")).toContainText(
      `UXS #1 · ${peer2Endpoint}`,
    );

    const assertRosterEndpointsUnclipped = async (
      expectedEndpoints: readonly string[],
    ) => {
      await expect
        .poll(
          async () => {
            const metrics = await page.evaluate(() => {
              const els = Array.from(
                document.querySelectorAll<HTMLElement>(
                  '[data-testid="cop-roster-endpoint"]',
                ),
              );
              return els.map((el) => {
                const btn = el.closest("button");
                const elRect = el.getBoundingClientRect();
                const btnRect = btn?.getBoundingClientRect() ?? elRect;
                const style = window.getComputedStyle(el);
                return {
                  text: el.textContent?.trim() ?? "",
                  clientWidth: el.clientWidth,
                  scrollWidth: el.scrollWidth,
                  clientHeight: el.clientHeight,
                  scrollHeight: el.scrollHeight,
                  withinButtonHoriz:
                    elRect.left >= btnRect.left - 1 &&
                    elRect.right <= btnRect.right + 1,
                  textOverflow: style.textOverflow,
                };
              });
            });
            const texts = metrics.map((m) => m.text);
            if (!expectedEndpoints.every((ep) => texts.includes(ep))) {
              return {
                ok: false,
                reason: `missing endpoints in ${texts.join(",")}`,
              };
            }
            for (const m of metrics) {
              if (
                m.clientWidth <= 40 ||
                m.clientHeight <= 10 ||
                m.scrollWidth > m.clientWidth + 1 ||
                m.scrollHeight > m.clientHeight + 1 ||
                !m.withinButtonHoriz ||
                m.textOverflow === "ellipsis"
              ) {
                return { ok: false, reason: JSON.stringify(m) };
              }
            }
            return { ok: true };
          },
          { timeout: 5_000 },
        )
        .toEqual({ ok: true });
    };

    for (const vp of [
      { width: 1024, height: 768 },
      { width: 1440, height: 900 },
      { width: 720, height: 450 },
      { width: 512, height: 384 },
    ]) {
      await page.setViewportSize(vp);
      if ((await rosterToggle.getAttribute("aria-expanded")) === "false") {
        await rosterToggle.click();
      }
      if ((await inspectorToggle.getAttribute("aria-expanded")) === "false") {
        await inspectorToggle.click();
      }
      await assertRosterEndpointsUnclipped([peer1Endpoint, peer2Endpoint]);
      await expect
        .poll(
          () =>
            page.evaluate(
              () => document.documentElement.scrollWidth - window.innerWidth,
            ),
          { timeout: 5_000 },
        )
        .toBeLessThanOrEqual(0);
    }

    // Inject a 160-character callsign + full IPv6 colliding sysid=1 peer over /ws/graph and verify zero endpoint clipping across all 4 viewports!
    const ipv6Endpoint = "[2001:db8:85a3::8a2e:370:7334]:14563";
    const ipv6EntityId = `${info.org}.${info.platform}.robotics.uxs.vehicle.v6-20010db885a3000000008a2e03707334-p14563-s1`;
    const longName160 = "CALLSIGN-LONG-MARITIME-PATROL-"
      .repeat(6)
      .slice(0, 160);
    let activeGraphRoute: {
      send(data: string): void;
      close(options?: { code?: number; reason?: string }): void;
    } | null = null;
    let holdQuadGraphUpdates = false;
    let blockGraphReconnect = false;
    let suppressAllServerGraphFrames = false;
    let lastQuadPutJson: string | null = null;
    await page.routeWebSocket("**/ws/graph", (ws) => {
      if (blockGraphReconnect) {
        ws.close({ code: 1006, reason: "simulated ws2 drop" });
        return;
      }
      const server = ws.connectToServer();
      activeGraphRoute = ws;
      ws.onMessage((msg) => {
        if (typeof msg === "string") {
          server.send(msg);
        }
      });
      server.onMessage((msg) => {
        if (typeof msg === "string") {
          if (suppressAllServerGraphFrames) {
            return;
          }
          if (
            msg.includes('"type":"put"') &&
            msg.includes(`"key":"${info.vehicles.quadcopter}"`)
          ) {
            lastQuadPutJson = msg;
            if (holdQuadGraphUpdates) {
              return;
            }
          }
          ws.send(msg);
        }
      });
    });
    await page.setViewportSize({ width: 1024, height: 768 });
    await page.reload();
    await expect
      .poll(() => activeGraphRoute !== null, { timeout: 10_000 })
      .toBe(true);
    await expect(page.getByTestId("stream-pill-fleet")).toContainText(
      "Live · synced",
      { timeout: 10_000 },
    );

    const nowIso = new Date().toISOString();
    const mkTriple = (subject: string, predicate: string, object: unknown) => ({
      subject,
      predicate,
      object,
      source: "e2e",
      timestamp: nowIso,
      confidence: 1,
    });
    activeGraphRoute!.send(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: ipv6EntityId,
        revision: 99_999,
        payload: {
          id: ipv6EntityId,
          updated_at: nowIso,
          triples: [
            mkTriple(ipv6EntityId, "dc.terms.title", longName160),
            mkTriple(ipv6EntityId, "uxs.domain.kind", "quadcopter"),
            mkTriple(ipv6EntityId, "uxs.authority.state", "companion-teleop"),
            mkTriple(ipv6EntityId, "uxs.mode.companion", "teleop-velocity"),
            mkTriple(ipv6EntityId, "uxs.link.tier", "mesh-high-rate"),
            mkTriple(ipv6EntityId, "uxs.health.armed", true),
            mkTriple(ipv6EntityId, "uxs.health.flags", {
              clock_sync_locked: true,
              teleop_deadman_clamped: false,
              crsf_link_healthy: true,
              companion_trunk_healthy: true,
            }),
            mkTriple(ipv6EntityId, "uxs.health.failsafes", 0),
            mkTriple(ipv6EntityId, "uxs.health.crcerrors", 0),
            mkTriple(ipv6EntityId, "uxs.health.loopdtus", 1000),
            mkTriple(ipv6EntityId, "uxs.health.maxloopdtus", 1200),
            mkTriple(ipv6EntityId, "uxs.health.rttus", 650),
            mkTriple(ipv6EntityId, "uxs.attitude.quaternion", [1, 0, 0, 0]),
            mkTriple(ipv6EntityId, "uxs.attitude.rates", [0.01, -0.02, 0.03]),
            mkTriple(ipv6EntityId, "uxs.kinematics.ned", [12, -8, -18]),
            mkTriple(ipv6EntityId, "uxs.kinematics.vx", 1.5),
            mkTriple(ipv6EntityId, "uxs.kinematics.vy", -0.4),
            mkTriple(ipv6EntityId, "uxs.kinematics.vz", 0.0),
            mkTriple(ipv6EntityId, "uxs.kinematics.headingdeg", 90),
            mkTriple(ipv6EntityId, "geo.location.latitude", 30.2672),
            mkTriple(ipv6EntityId, "geo.location.longitude", -97.7431),
            mkTriple(ipv6EntityId, "geo.location.altitude", 150),
            mkTriple(ipv6EntityId, "entity.indexing.profile", "signal"),
            mkTriple(ipv6EntityId, "uxs.observation.timestamp", nowIso),
          ],
        },
      }),
    );

    await page.getByTestId("workspace-tab-cop").click();
    await expect(rosterToggle).toContainText("Roster (", { timeout: 5_000 });
    await expect(
      page.locator(
        `[data-testid="cop-roster-vehicle"][data-entity-id="${ipv6EntityId}"]`,
      ),
    ).toHaveCount(1, { timeout: 5_000 });
    for (const vp of [
      { width: 1024, height: 768 },
      { width: 1440, height: 900 },
      { width: 720, height: 450 },
      { width: 512, height: 384 },
    ]) {
      await page.setViewportSize(vp);
      if ((await rosterToggle.getAttribute("aria-expanded")) === "false") {
        await rosterToggle.click();
      }
      if ((await inspectorToggle.getAttribute("aria-expanded")) === "false") {
        await inspectorToggle.click();
      }
      await assertRosterEndpointsUnclipped([
        peer1Endpoint,
        peer2Endpoint,
        ipv6Endpoint,
      ]);
      await expect
        .poll(
          () =>
            page.evaluate(
              () => document.documentElement.scrollWidth - window.innerWidth,
            ),
          { timeout: 5_000 },
        )
        .toBeLessThanOrEqual(0);
    }

    // Verify topbar text widths + ancestor non-clipping, Roster poisoned-first + named/stale rows, and Vehicle canvas y stability
    // across 1024x768, 1280x720, and 1440x900 with Shortcuts: On, active faults, stale data, colliding peers, and external contacts!
    const stalePastIso = new Date(Date.now() - 35_000).toISOString();
    const mkStaleTriple = (
      subject: string,
      predicate: string,
      object: unknown,
    ) => ({
      ...mkTriple(subject, predicate, object),
      timestamp: stalePastIso,
    });
    const staleCollideEndpoint = "127.0.0.1:14564";
    const staleCollideId = `${info.org}.${info.platform}.robotics.uxs.vehicle.v4-127-0-0-1-p14564-s1`;
    const poisonedRosterId = `${info.org}.${info.platform}.robotics.uxs.vehicle.5`;
    const staleContactId = `${info.org}.${info.platform}.tak.cop.vessel.stale-harbor`;
    activeGraphRoute!.send(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: staleCollideId,
        revision: 100_001,
        payload: {
          id: staleCollideId,
          updated_at: stalePastIso,
          triples: [
            mkStaleTriple(staleCollideId, "dc.terms.title", "Harbor Boat"),
            mkStaleTriple(staleCollideId, "cop.feed.status", "stale"),
            mkStaleTriple(staleCollideId, "uxs.domain.kind", "surface-boat"),
            mkStaleTriple(
              staleCollideId,
              "uxs.authority.state",
              "mcu-failsafe",
            ),
            mkStaleTriple(
              staleCollideId,
              "uxs.mode.companion",
              "teleop-velocity",
            ),
            mkStaleTriple(staleCollideId, "uxs.link.tier", "mesh-supervisory"),
            mkStaleTriple(staleCollideId, "uxs.health.armed", false),
            mkStaleTriple(staleCollideId, "uxs.health.flags", {
              clock_sync_locked: false,
              teleop_deadman_clamped: true,
              crsf_link_healthy: false,
              companion_trunk_healthy: false,
            }),
            mkStaleTriple(staleCollideId, "uxs.health.failsafes", 3),
            mkStaleTriple(staleCollideId, "uxs.health.crcerrors", 2),
            mkStaleTriple(staleCollideId, "uxs.health.loopdtus", 1100),
            mkStaleTriple(staleCollideId, "uxs.health.maxloopdtus", 1500),
            mkStaleTriple(staleCollideId, "uxs.health.rttus", 900),
            mkStaleTriple(
              staleCollideId,
              "uxs.attitude.quaternion",
              [1, 0, 0, 0],
            ),
            mkStaleTriple(staleCollideId, "uxs.attitude.rates", [0.01, 0, 0]),
            mkStaleTriple(staleCollideId, "uxs.kinematics.ned", [8, -6, 0]),
            mkStaleTriple(staleCollideId, "uxs.kinematics.vx", 0),
            mkStaleTriple(staleCollideId, "uxs.kinematics.vy", 0),
            mkStaleTriple(staleCollideId, "uxs.kinematics.vz", 0),
            mkStaleTriple(staleCollideId, "uxs.kinematics.headingdeg", 45),
            mkStaleTriple(staleCollideId, "geo.location.latitude", 37.7751),
            mkStaleTriple(staleCollideId, "geo.location.longitude", -122.4191),
            mkStaleTriple(staleCollideId, "geo.location.altitude", 0),
            mkStaleTriple(staleCollideId, "entity.indexing.profile", "signal"),
          ],
        },
      }),
    );
    activeGraphRoute!.send(
      JSON.stringify({
        type: "poisoned",
        bucket: "ENTITY_STATES",
        key: poisonedRosterId,
        revision: 100_002,
        error: "corrupt telemetry assertion",
      }),
    );
    activeGraphRoute!.send(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: staleContactId,
        revision: 100_003,
        payload: {
          id: staleContactId,
          updated_at: stalePastIso,
          triples: [
            mkTriple(staleContactId, "dc.terms.title", "AIS Tanker Delta"),
            mkTriple(staleContactId, "cop.contact.type", "cargo-vessel"),
            mkTriple(staleContactId, "cop.contact.source", "ais-relay"),
            mkTriple(staleContactId, "cop.contact.feed_status", "stale"),
            mkTriple(staleContactId, "geo.location.latitude", 37.776),
            mkTriple(staleContactId, "geo.location.longitude", -122.421),
          ],
        },
      }),
    );

    const assertUnclippedInAncestors = async (selector: string) => {
      await expect
        .poll(
          async () =>
            await page.evaluate((sel) => {
              const el = document.querySelector<HTMLElement>(sel);
              if (!el) return { ok: false, reason: `missing ${sel}` };
              const rect = el.getBoundingClientRect();
              if (rect.width <= 0 || rect.height <= 0) {
                return { ok: false, reason: `zero rect ${sel}` };
              }
              if (el.scrollWidth > el.clientWidth + 1) {
                return {
                  ok: false,
                  reason: `text clipped ${sel}: scrollW=${el.scrollWidth} > clientW=${el.clientWidth} (${el.textContent})`,
                };
              }
              let cur = el.parentElement;
              while (cur && cur !== document.body) {
                const st = window.getComputedStyle(cur);
                if (st.overflowX === "hidden" || st.overflow === "hidden") {
                  const cr = cur.getBoundingClientRect();
                  if (rect.left < cr.left - 1 || rect.right > cr.right + 1) {
                    return {
                      ok: false,
                      reason: `ancestor X-clipped ${sel} inside ${cur.className}: [${rect.left}, ${rect.right}] vs [${cr.left}, ${cr.right}]`,
                    };
                  }
                }
                if (st.overflowY === "hidden" || st.overflow === "hidden") {
                  const cr = cur.getBoundingClientRect();
                  if (rect.top < cr.top - 1 || rect.bottom > cr.bottom + 1) {
                    return {
                      ok: false,
                      reason: `ancestor Y-clipped ${sel} inside ${cur.className}: [${rect.top}, ${rect.bottom}] vs [${cr.top}, ${cr.bottom}]`,
                    };
                  }
                }
                cur = cur.parentElement;
              }
              return { ok: true, text: el.textContent?.trim() ?? "" };
            }, selector),
          { timeout: 5_000 },
        )
        .toEqual({ ok: true, text: expect.any(String) });
    };

    // Check Roster poisoned-first row + named/stale SurfaceBoat row at 1024x768 with Shortcuts: On and Off.
    await page.setViewportSize({ width: 1024, height: 768 });
    await page.getByTestId("workspace-tab-cop").click();
    if ((await rosterToggle.getAttribute("aria-expanded")) === "false") {
      await rosterToggle.click();
    }
    await expect(
      page.locator(
        `[data-testid="cop-roster-vehicle"][data-entity-id="${staleCollideId}"]`,
      ),
    ).toBeVisible();
    await expect(
      page.locator(
        `[data-testid="cop-roster-vehicle"][data-entity-id="${poisonedRosterId}"][data-poisoned="true"]`,
      ),
    ).toBeVisible();
    for (const toggleShortcuts of [false, true]) {
      if (toggleShortcuts) {
        await page.getByTestId("character-shortcuts-toggle").click();
      }
      const rosterRowMetrics = await page.evaluate(
        ({ boatId, poisonId }) => {
          const checkRow = (id: string) => {
            const btn = document.querySelector<HTMLElement>(
              `[data-testid="cop-roster-vehicle"][data-entity-id="${id}"]`,
            );
            if (!btn) return null;
            const title = btn.querySelector<HTMLElement>(".roster-title")!;
            const sub = btn.querySelector<HTMLElement>(".roster-sub")!;
            const arm = btn.querySelector<HTMLElement>(".roster-arming")!;
            return {
              titleOk: title.scrollWidth <= title.clientWidth + 1,
              subOk: sub.scrollWidth <= sub.clientWidth + 1,
              armOk: arm.scrollWidth <= arm.clientWidth + 1,
              subText: sub.textContent?.trim() ?? "",
            };
          };
          return {
            boat: checkRow(boatId),
            poison: checkRow(poisonId),
          };
        },
        { boatId: staleCollideId, poisonId: poisonedRosterId },
      );
      expect(rosterRowMetrics.boat?.titleOk).toBe(true);
      expect(rosterRowMetrics.boat?.subOk).toBe(true);
      expect(rosterRowMetrics.boat?.armOk).toBe(true);
      expect(rosterRowMetrics.boat?.subText).toContain(
        "surface-boat · DISARMED",
      );
      expect(rosterRowMetrics.poison?.titleOk).toBe(true);
      expect(rosterRowMetrics.poison?.subOk).toBe(true);
      expect(rosterRowMetrics.poison?.armOk).toBe(true);
      expect(rosterRowMetrics.poison?.subText).toContain("POISONED");
      if (toggleShortcuts) {
        await page.getByTestId("character-shortcuts-toggle").click();
      }
    }

    // Check topbar safety legibility + Vehicle workspace 0 px topbar & canvas y shift across 1024x768, 1280x720, and 1440x900 in both map and split layouts!
    await page.getByTestId("workspace-tab-pilot").click();
    for (const vp of [
      { width: 1024, height: 768 },
      { width: 1280, height: 720 },
      { width: 1440, height: 900 },
    ] as const) {
      await page.setViewportSize(vp);
      for (const pilotLayout of ["map", "split"] as const) {
        await page.evaluate((ly) => {
          window.location.hash =
            ly === "split" ? "#mode=pilot&pilot=split" : "#mode=pilot";
        }, pilotLayout);
        await expect(
          page.getByTestId("authority-banner-standby"),
        ).toBeVisible();
        const standbyTb = (await page
          .getByTestId("invariant-safety-topbar")
          .boundingBox())!;
        const standbyCv = (await page
          .getByTestId("tactical-viewport")
          .boundingBox())!;

        for (const selId of [
          info.vehicles.rover,
          staleCollideId,
          poisonedRosterId,
          staleContactId,
        ]) {
          await page.evaluate(
            ({ ly, id }) => {
              const p = new URLSearchParams();
              p.set("mode", "pilot");
              if (ly === "split") p.set("pilot", "split");
              p.set("sel", id);
              window.location.hash = `#${p.toString()}`;
            },
            { ly: pilotLayout, id: selId },
          );
          if (selId === staleCollideId) {
            await expect(page.getByTestId("banner-target-id")).toContainText(
              staleCollideEndpoint,
            );
            await assertUnclippedInAncestors(
              '[data-testid="stream-pill-telemetry"]',
            );
            await assertUnclippedInAncestors(
              '[data-testid="stream-pill-fleet"]',
            );
            await assertUnclippedInAncestors(
              '[data-testid="workspace-tab-cop"]',
            );
            await assertUnclippedInAncestors(
              '[data-testid="character-shortcuts-toggle"]',
            );
            await assertUnclippedInAncestors(
              '[data-testid="banner-target-id"]',
            );
            await assertUnclippedInAncestors('[data-testid="authority-badge"]');
            await assertUnclippedInAncestors('[data-testid="armed-badge"]');
            await assertUnclippedInAncestors(
              '[data-testid="vehicle-freshness-badge"]',
            );
            await assertUnclippedInAncestors(
              '[data-testid="pilot-freshness-chip"]',
            );
            const hasTooltips = await page.evaluate(() =>
              [
                '[data-testid="stream-pill-telemetry"]',
                '[data-testid="stream-pill-fleet"]',
                '[data-testid="fleet-fault-badge"]',
                '[data-testid="banner-link-tier"]',
              ].every((s) =>
                Boolean(
                  document.querySelector(s)?.getAttribute("title")?.length,
                ),
              ),
            );
            expect(hasTooltips).toBe(true);
          } else if (selId === poisonedRosterId) {
            await expect(page.getByTestId("poisoned-badge")).toBeVisible();
            await assertUnclippedInAncestors(
              '[data-testid="banner-target-id"]',
            );
            await assertUnclippedInAncestors('[data-testid="poisoned-badge"]');
          } else if (selId === staleContactId) {
            await expect(
              page.getByTestId("external-contact-banner"),
            ).toBeVisible();
            await assertUnclippedInAncestors(".contact-banner .contact-title");
            await assertUnclippedInAncestors(
              '[data-testid="contact-stale-badge"]',
            );
          }
          const curTb = (await page
            .getByTestId("invariant-safety-topbar")
            .boundingBox())!;
          const curCv = (await page
            .getByTestId("tactical-viewport")
            .boundingBox())!;
          expect(curTb.height).toBe(standbyTb.height);
          expect(curCv.y).toBe(standbyCv.y);
        }
      }
    }

    // Retained-poison sequence: send a poisoned frame TO the previously decoded stale colliding P4 SurfaceBoat (staleCollideId)
    // so skgStore retains decoded endpoint + domain + DISARMED + 52-char P4 authority + LAST KNOWN (with decode age) + POISONED simultaneously!
    activeGraphRoute!.send(
      JSON.stringify({
        type: "poisoned",
        bucket: "ENTITY_STATES",
        key: staleCollideId,
        revision: 100_004,
        error: "corrupt telemetry assertion",
      }),
    );
    for (const vp of [
      { width: 1024, height: 768 },
      { width: 1280, height: 720 },
      { width: 1440, height: 900 },
    ] as const) {
      await page.setViewportSize(vp);
      await page.evaluate((id) => {
        window.location.hash = `#mode=pilot&sel=${encodeURIComponent(id)}`;
      }, staleCollideId);
      await expect(page.getByTestId("poisoned-badge")).toBeVisible();
      await expect(page.getByTestId("poisoned-badge")).toHaveAttribute(
        "title",
        "POISONED: corrupt telemetry assertion",
      );
      await expect(page.getByTestId("vehicle-freshness-badge")).toHaveAttribute(
        "title",
        /decode error/,
      );
      for (const sel of [
        '[data-testid="stream-pill-telemetry"]',
        '[data-testid="stream-pill-fleet"]',
        '[data-testid="banner-target-id"]',
        '[data-testid="armed-badge"]',
        '[data-testid="poisoned-badge"]',
        '[data-testid="authority-badge"]',
        '[data-testid="vehicle-freshness-badge"]',
      ]) {
        await assertUnclippedInAncestors(sel);
      }
    }

    // 6-second live-video partial-lock sequence at 1024x768, 1280x720, and 1440x900:
    // endpoint-qualified WHEP stream on armed P2 ownship + stale SKG feed (WS1 link alive -> 4 buttons enabled)
    // keeps primary lock status ("Video live · vehicle data ... · manual control locked") unclipped in both topbar and Pilot toolbar while exposing full action list in title and teleop-pad-hint!
    await page.route("**/video/streams", async (route) => {
      const whepUrl = getWhepStats().whepUrl;
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify({
          streams: [
            {
              id: "quad-eo",
              name: "Quad Front EO",
              vehicle_key: info.vehicles.quadcopter.split(".").at(-1)!,
              sysid: 1,
              has_endpoint: true,
              protocol: "whep",
              media_type: "video",
              whep_url: whepUrl,
              origin: new URL(whepUrl).origin,
            },
          ],
        }),
      });
    });
    activeGraphRoute = null;
    await page.setViewportSize({ width: 1024, height: 768 });
    await page.goto(
      `${info.baseURL}/#mode=pilot&sel=${encodeURIComponent(info.vehicles.quadcopter)}`,
    );
    await page.reload();
    await expect
      .poll(() => activeGraphRoute !== null && lastQuadPutJson !== null, {
        timeout: 10_000,
      })
      .toBe(true);
    await expect(page.getByTestId("pilot-video-status")).toHaveText(
      "Video: Live",
      { timeout: 15_000 },
    );
    holdQuadGraphUpdates = true;
    const sixSecAgoIso = new Date(Date.now() - 6_000).toISOString();
    const realQuadFrame = JSON.parse(lastQuadPutJson!) as {
      type: string;
      bucket: string;
      key: string;
      revision: number;
      payload: {
        id: string;
        updated_at: string;
        triples: Array<{
          subject: string;
          predicate: string;
          object: unknown;
          source: string;
          timestamp: string;
          confidence: number;
        }>;
      };
    };
    realQuadFrame.revision += 100_000;
    realQuadFrame.payload.updated_at = sixSecAgoIso;
    realQuadFrame.payload.triples = realQuadFrame.payload.triples.map((tr) => ({
      ...tr,
      timestamp: sixSecAgoIso,
      object:
        tr.predicate === "uxs.observation.timestamp" ? sixSecAgoIso : tr.object,
    }));
    activeGraphRoute!.send(JSON.stringify(realQuadFrame));
    await expect(page.getByTestId("teleop-pad-hint")).toContainText(
      "manual control locked (",
      { timeout: 10_000 },
    );
    await expect(page.getByTestId("vehicle-freshness-badge")).toHaveAttribute(
      "title",
      /manual control locked \(.+available\)/,
    );
    await expect(page.getByTestId("pilot-freshness-chip")).toHaveAttribute(
      "title",
      /manual control locked \(.+available\)/,
    );
    for (const vp of [
      { width: 1024, height: 768 },
      { width: 1280, height: 720 },
      { width: 1440, height: 900 },
    ] as const) {
      await page.setViewportSize(vp);
      for (const sel of [
        '[data-testid="stream-pill-telemetry"]',
        '[data-testid="stream-pill-fleet"]',
        '[data-testid="banner-target-id"]',
        '[data-testid="armed-badge"]',
        '[data-testid="authority-badge"]',
        '[data-testid="vehicle-freshness-badge"]',
        '[data-testid="pilot-freshness-chip"]',
      ]) {
        await assertUnclippedInAncestors(sel);
      }
    }

    // Stream-pill wrapping & whole-label ancestor-clipping matrix across 1024x768, 1280x720, and 1440x900:
    // tests telemetry all-stale (longer age + multi-digit 0/12 live), partial (5/12 live), and reconnecting
    // paired against fleet data synced (multi-digit 15), reconnecting (last known), and offline (last known + bare offline)!
    let blockTelemetryReconnect = false;
    let suppressTelemetryFrames = true;
    suppressAllServerGraphFrames = true;
    let activeTelemetryRoute: {
      send(data: string): void;
      close(options?: { code?: number; reason?: string }): void;
    } | null = null;
    await page.routeWebSocket("**/ws/telemetry", (ws) => {
      if (blockTelemetryReconnect) {
        ws.close({ code: 1006, reason: "simulated ws1 drop" });
        return;
      }
      const server = ws.connectToServer();
      activeTelemetryRoute = ws;
      ws.onMessage((msg) => {
        if (typeof msg === "string") {
          server.send(msg);
        }
      });
      server.onMessage((msg) => {
        if (typeof msg === "string" && !suppressTelemetryFrames) {
          ws.send(msg);
        }
      });
    });

    activeGraphRoute = null;
    await page.setViewportSize({ width: 1024, height: 768 });
    await page.reload();
    await expect
      .poll(() => activeTelemetryRoute !== null && activeGraphRoute !== null, {
        timeout: 10_000,
      })
      .toBe(true);

    const sendFreshWs1Kinematics = (count: number) => {
      const tsMs = Date.now();
      for (let i = 1; i <= count; i += 1) {
        const vkey = `v4-127-0-0-1-p${16000 + i}-s${i}`;
        activeTelemetryRoute!.send(
          JSON.stringify({
            type: "data",
            subject: `bbops.telemetry.${vkey}`,
            timestamp: tsMs,
            payload: {
              sysid: i,
              vehicle_key: vkey,
              endpoint: `127.0.0.1:${16000 + i}`,
              domain: "quadcopter",
              seq: 1,
              msg_id: 31,
              quat_wxyz: [1, 0, 0, 0],
              body_rates: [0, 0, 0],
              ned_xyz: [0, 0, -10],
              ned_vel: [0, 0, 0],
              lat_lon_alt: [37.7749, -122.4194, 25],
              has_global_pos: true,
              hdg_deg: 0,
              timestamp: tsMs,
            },
          }),
        );
      }
    };

    const sendMatrixFleetSnapshot = (freshCount: number) => {
      const longStaleIso = new Date(
        Date.now() - (12 * 60_000 + 34_000),
      ).toISOString();
      const liveNowIso = new Date().toISOString();
      for (let i = freshCount + 1; i <= 12; i += 1) {
        const vid = `${info.org}.${info.platform}.robotics.uxs.vehicle.v4-127-0-0-1-p${16000 + i}-s${i}`;
        const baseFrame = JSON.parse(lastQuadPutJson!) as {
          type: string;
          bucket: string;
          key: string;
          revision: number;
          payload: {
            id: string;
            updated_at: string;
            triples: Array<{
              subject: string;
              predicate: string;
              object: unknown;
              source: string;
              timestamp: string;
              confidence: number;
            }>;
          };
        };
        baseFrame.key = vid;
        baseFrame.revision = 210_000 + freshCount * 100 + i;
        baseFrame.payload.id = vid;
        baseFrame.payload.updated_at = longStaleIso;
        baseFrame.payload.triples = baseFrame.payload.triples.map((tr) => ({
          ...tr,
          subject: vid,
          timestamp: longStaleIso,
          object:
            tr.predicate === "uxs.observation.timestamp"
              ? longStaleIso
              : tr.object,
        }));
        activeGraphRoute!.send(JSON.stringify(baseFrame));
      }
      for (let c = 1; c <= 3; c += 1) {
        const cid = `${info.org}.${info.platform}.tak.cop.vessel.matrix-${c}`;
        activeGraphRoute!.send(
          JSON.stringify({
            type: "put",
            bucket: "ENTITY_STATES",
            key: cid,
            revision: 220_000 + c,
            payload: {
              id: cid,
              updated_at: liveNowIso,
              triples: [
                mkTriple(cid, "dc.terms.title", `Matrix Contact ${c}`),
                mkTriple(cid, "cop.contact.type", "vessel"),
                mkTriple(cid, "cop.contact.source", "ais"),
                mkTriple(cid, "cop.contact.feed_status", "live"),
                mkTriple(cid, "geo.location.latitude", 37.775 + c * 0.001),
                mkTriple(cid, "geo.location.longitude", -122.42),
              ],
            },
          }),
        );
      }
      activeGraphRoute!.send(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 230_000 + freshCount,
        }),
      );
      for (let i = 1; i <= freshCount; i += 1) {
        const vid = `${info.org}.${info.platform}.robotics.uxs.vehicle.v4-127-0-0-1-p${16000 + i}-s${i}`;
        const baseFrame = JSON.parse(lastQuadPutJson!) as {
          type: string;
          bucket: string;
          key: string;
          revision: number;
          payload: {
            id: string;
            updated_at: string;
            triples: Array<{
              subject: string;
              predicate: string;
              object: unknown;
              source: string;
              timestamp: string;
              confidence: number;
            }>;
          };
        };
        baseFrame.key = vid;
        baseFrame.revision = 240_000 + freshCount * 100 + i;
        baseFrame.payload.id = vid;
        baseFrame.payload.updated_at = liveNowIso;
        baseFrame.payload.triples = baseFrame.payload.triples.map((tr) => ({
          ...tr,
          subject: vid,
          timestamp: liveNowIso,
          object:
            tr.predicate === "uxs.observation.timestamp"
              ? liveNowIso
              : tr.object,
        }));
        activeGraphRoute!.send(JSON.stringify(baseFrame));
      }
      if (freshCount > 0) {
        sendFreshWs1Kinematics(freshCount);
      }
    };

    const assertStreamPillsAcrossDesktopWidths = async (
      expectedTelSub: string | RegExp,
      expectedFleetSub: string | RegExp,
    ) => {
      await expect(page.getByTestId("stream-pill-telemetry")).toContainText(
        expectedTelSub,
        { timeout: 10_000 },
      );
      await expect(page.getByTestId("stream-pill-fleet")).toContainText(
        expectedFleetSub,
        { timeout: 10_000 },
      );
      for (const vp of [
        { width: 1024, height: 768 },
        { width: 1280, height: 720 },
        { width: 1440, height: 900 },
      ] as const) {
        await page.setViewportSize(vp);
        const tb = (await page
          .getByTestId("invariant-safety-topbar")
          .boundingBox())!;
        expect(tb.height).toBe(60);
        await assertUnclippedInAncestors(
          '[data-testid="stream-pill-telemetry"]',
        );
        await assertUnclippedInAncestors('[data-testid="stream-pill-fleet"]');
      }
    };

    const assertOfflineVariantsAcrossDesktopWidths = async () => {
      for (const offlineState of ["Offline · last known", "Offline"] as const) {
        await page.evaluate((lbl) => {
          const pill = document.querySelector<HTMLElement>(
            '[data-testid="stream-pill-fleet"]',
          )!;
          pill.setAttribute("data-status", "disconnected");
          pill.setAttribute("data-tone", "offline");
          const strong = pill.querySelector("strong")!;
          strong.textContent = lbl;
        }, offlineState);
        for (const vp of [
          { width: 1024, height: 768 },
          { width: 1280, height: 720 },
          { width: 1440, height: 900 },
        ] as const) {
          await page.setViewportSize(vp);
          const tb = (await page
            .getByTestId("invariant-safety-topbar")
            .boundingBox())!;
          expect(tb.height).toBe(60);
          await assertUnclippedInAncestors(
            '[data-testid="stream-pill-telemetry"]',
          );
          await assertUnclippedInAncestors('[data-testid="stream-pill-fleet"]');
        }
      }
    };

    // 1. Telemetry all-stale ("Vehicle data 12m 34s old (0/12 live)") x Fleet data synced (15), reconnecting, offline.
    sendMatrixFleetSnapshot(0);
    await assertStreamPillsAcrossDesktopWidths(
      /Vehicle data 12m \d+s old \(0\/12 live\)/,
      "Live · synced (15)",
    );
    blockGraphReconnect = true;
    activeGraphRoute!.close({ code: 1006, reason: "drop ws2" });
    await assertStreamPillsAcrossDesktopWidths(
      /Vehicle data 12m \d+s old \(0\/12 live\)/,
      "Reconnecting · last known",
    );
    await assertOfflineVariantsAcrossDesktopWidths();

    // 2. Partial telemetry (5/12 live) x Fleet data synced (15), reconnecting, offline.
    blockGraphReconnect = false;
    activeTelemetryRoute = null;
    activeGraphRoute = null;
    await page.reload();
    await expect
      .poll(() => activeTelemetryRoute !== null && activeGraphRoute !== null, {
        timeout: 10_000,
      })
      .toBe(true);
    sendMatrixFleetSnapshot(5);
    await assertStreamPillsAcrossDesktopWidths(
      "Partial (5/12 live)",
      "Live · synced (15)",
    );
    sendFreshWs1Kinematics(5);
    blockGraphReconnect = true;
    activeGraphRoute!.close({ code: 1006, reason: "drop ws2" });
    await assertStreamPillsAcrossDesktopWidths(
      "Partial (5/12 live)",
      "Reconnecting · last known",
    );
    sendFreshWs1Kinematics(5);
    await assertOfflineVariantsAcrossDesktopWidths();

    // 3. Telemetry Reconnecting… x Fleet data synced (15), reconnecting, offline.
    blockGraphReconnect = false;
    activeTelemetryRoute = null;
    activeGraphRoute = null;
    await page.reload();
    await expect
      .poll(() => activeTelemetryRoute !== null && activeGraphRoute !== null, {
        timeout: 10_000,
      })
      .toBe(true);
    sendMatrixFleetSnapshot(0);
    blockTelemetryReconnect = true;
    activeTelemetryRoute!.close({ code: 1006, reason: "drop ws1" });
    await assertStreamPillsAcrossDesktopWidths(
      "Reconnecting…",
      "Live · synced (15)",
    );
    blockGraphReconnect = true;
    activeGraphRoute!.close({ code: 1006, reason: "drop ws2" });
    await assertStreamPillsAcrossDesktopWidths(
      "Reconnecting…",
      "Reconnecting · last known",
    );
    await assertOfflineVariantsAcrossDesktopWidths();

    expect(pageErrors).toEqual([]);
    expect(consoleErrors).toEqual([]);
  });
});
