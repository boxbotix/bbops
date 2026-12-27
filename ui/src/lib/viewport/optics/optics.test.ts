// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { describe, expect, it, vi } from "vitest";
import { createSeededRng } from "../../stores/test-helpers";
import { OpticsCrossfadeMachine } from "./crossfade";
import {
  OpticsSurfaceRenderer,
  computeVideoOpticsLayout,
  type OpticsSourceElement,
} from "./renderer";
import {
  FLIR_RAMPS,
  FLIR_RAMP_INDEX,
  OPTICS_CONTRAST_DEFAULT,
  OPTICS_CONTRAST_MAX,
  OPTICS_CONTRAST_MIN,
  OPTICS_CROSSFADE_DURATION_MS,
  OPTICS_FRAGMENT_SHADER_ES300,
  OPTICS_GAIN_DEFAULT,
  OPTICS_GAIN_MAX,
  OPTICS_GAIN_MIN,
  OPTICS_PRESETS,
  OPTICS_PRESET_INDEX,
  OPTICS_VERTEX_SHADER_ES300,
  clampOpticsContrast,
  clampOpticsGain,
  computeBt601Luminance,
  evaluateFlirRampRgb,
  evaluateOpticsPixelRgb,
  nextOpticsPreset,
  type FlirRamp,
  type OpticsPreset,
} from "./shaders";

function createFakeWebGL2(options?: {
  throwOnTexImage2D?: Error;
  throwOnVideoOnly?: boolean;
  failCompile?: boolean;
}) {
  const uniforms = new Map<string, number>();
  const uniformLocations = new Map<object, string>();
  const loseContext = vi.fn();
  const deleteTexture = vi.fn();
  const deleteVertexArray = vi.fn();
  const deleteProgram = vi.fn();
  const deleteShader = vi.fn();
  const drawArrays = vi.fn();
  const viewport = vi.fn();
  const scissor = vi.fn();
  const clearColor = vi.fn();
  const clear = vi.fn();
  const enable = vi.fn();
  const disable = vi.fn();
  const texImage2D = vi.fn(
    (
      _target: number,
      _level: number,
      _internalFormat: number,
      _format: number,
      _type: number,
      src?: OpticsSourceElement,
    ) => {
      if (options?.throwOnTexImage2D) {
        if (!options.throwOnVideoOnly || (src && "videoWidth" in src)) {
          throw options.throwOnTexImage2D;
        }
      }
    },
  );

  const gl = {
    VERTEX_SHADER: 0x8b31,
    FRAGMENT_SHADER: 0x8b30,
    COMPILE_STATUS: 0x8b81,
    LINK_STATUS: 0x8b82,
    TEXTURE_2D: 0x0de1,
    TEXTURE0: 0x84c0,
    TEXTURE_WRAP_S: 0x2802,
    TEXTURE_WRAP_T: 0x2803,
    TEXTURE_MIN_FILTER: 0x2801,
    TEXTURE_MAG_FILTER: 0x2800,
    CLAMP_TO_EDGE: 0x812f,
    LINEAR: 0x2601,
    RGBA: 0x1908,
    UNSIGNED_BYTE: 0x1401,
    TRIANGLES: 0x0004,
    SCISSOR_TEST: 0x0c11,
    COLOR_BUFFER_BIT: 0x4000,
    createShader: vi.fn((type: number) => ({ kind: "shader", type })),
    shaderSource: vi.fn(),
    compileShader: vi.fn(),
    getShaderParameter: vi.fn(() => !options?.failCompile),
    deleteShader,
    createProgram: vi.fn(() => ({ kind: "program" })),
    attachShader: vi.fn(),
    linkProgram: vi.fn(),
    getProgramParameter: vi.fn(() => true),
    deleteProgram,
    createTexture: vi.fn(() => ({ kind: "texture" })),
    deleteTexture,
    createVertexArray: vi.fn(() => ({ kind: "vao" })),
    deleteVertexArray,
    bindTexture: vi.fn(),
    texParameteri: vi.fn(),
    activeTexture: vi.fn(),
    texImage2D,
    viewport,
    scissor,
    clearColor,
    clear,
    enable,
    disable,
    useProgram: vi.fn(),
    bindVertexArray: vi.fn(),
    getUniformLocation: vi.fn((_prog: unknown, name: string) => {
      const loc = { name };
      uniformLocations.set(loc, name);
      return loc;
    }),
    uniform1i: vi.fn((loc: object | null, value: number) => {
      const name = loc ? uniformLocations.get(loc) : undefined;
      if (name) uniforms.set(name, value);
    }),
    uniform1f: vi.fn((loc: object | null, value: number) => {
      const name = loc ? uniformLocations.get(loc) : undefined;
      if (name) uniforms.set(name, value);
    }),
    drawArrays,
    getExtension: vi.fn((ext: string) =>
      ext === "WEBGL_lose_context" ? { loseContext } : null,
    ),
  };

  return {
    gl: gl as unknown as WebGL2RenderingContext,
    uniforms,
    loseContext,
    deleteTexture,
    deleteVertexArray,
    deleteProgram,
    deleteShader,
    drawArrays,
    texImage2D,
    viewport,
    scissor,
    clearColor,
    clear,
    enable,
    disable,
  };
}

describe("viewport/optics — GLSL ES 3.00 shaders, cross-fade state machine, and lazy WebGL2 renderer", () => {
  // spec: cop-ui / Basemap and video-only WebGL2 sensor optics shaders and safety HUD color invariance
  it("computes BT.601 luminance ramps, clamps contrast/gain bounds, and preserves Normal identity", () => {
    // Hand-derived ITU-R BT.601 luminance oracle: 0.299R + 0.587G + 0.114B.
    expect(computeBt601Luminance([1, 0, 0])).toBeCloseTo(0.299, 6);
    expect(computeBt601Luminance([0, 1, 0])).toBeCloseTo(0.587, 6);
    expect(computeBt601Luminance([0, 0, 1])).toBeCloseTo(0.114, 6);
    expect(computeBt601Luminance([0.5, 0.5, 0.5])).toBeCloseTo(0.5, 6);

    // FLIR white-hot vs black-hot inverse & ironbow thermal progression.
    expect(evaluateFlirRampRgb(0.25, "white-hot")).toEqual([0.25, 0.25, 0.25]);
    expect(evaluateFlirRampRgb(0.25, "black-hot")).toEqual([0.75, 0.75, 0.75]);
    const coldIronbow = evaluateFlirRampRgb(0, "ironbow");
    const midIronbow = evaluateFlirRampRgb(0.5, "ironbow");
    const hotIronbow = evaluateFlirRampRgb(1, "ironbow");
    expect(coldIronbow).toEqual([0.039, 0.016, 0.149]);
    expect(midIronbow[0]).toBeCloseTo(0.78, 6);
    expect(midIronbow[1]).toBeCloseTo(0.243, 6);
    expect(midIronbow[2]).toBeCloseTo(0.157, 6);
    expect(hotIronbow).toEqual([1.0, 0.984, 0.91]);
    // Ironbow perceptual luminance strictly increases from cold to hot.
    expect(computeBt601Luminance(coldIronbow)).toBeLessThan(
      computeBt601Luminance(midIronbow),
    );
    expect(computeBt601Luminance(midIronbow)).toBeLessThan(
      computeBt601Luminance(hotIronbow),
    );

    // Normal Optical is strict identity; NVG is green-dominant; Noir keeps basemap dark so safety hues pop.
    expect(
      evaluateOpticsPixelRgb([0.8, 0.3, 0.2], { preset: "normal" }),
    ).toEqual([0.8, 0.3, 0.2]);
    const nvgPixel = evaluateOpticsPixelRgb([0.5, 0.5, 0.5], {
      preset: "nvg",
      uv: [0.5, 0.5],
    });
    expect(nvgPixel[1]).toBeGreaterThan(nvgPixel[0] * 5);
    expect(nvgPixel[1]).toBeGreaterThan(nvgPixel[2] * 3);

    const noirBright = evaluateOpticsPixelRgb([1, 1, 1], { preset: "noir" });
    expect(noirBright[0]).toBeLessThanOrEqual(0.4);
    expect(noirBright[1]).toBeLessThanOrEqual(0.4);
    expect(noirBright[2]).toBeLessThanOrEqual(0.4);

    // Contrast & gain bounds + non-finite sanitization.
    expect(clampOpticsContrast(0.1)).toBe(OPTICS_CONTRAST_MIN);
    expect(clampOpticsContrast(9.9)).toBe(OPTICS_CONTRAST_MAX);
    expect(clampOpticsContrast(Number.NaN)).toBe(OPTICS_CONTRAST_DEFAULT);
    expect(clampOpticsGain(-2)).toBe(OPTICS_GAIN_MIN);
    expect(clampOpticsGain(4)).toBe(OPTICS_GAIN_MAX);
    expect(clampOpticsGain(Number.POSITIVE_INFINITY)).toBe(OPTICS_GAIN_DEFAULT);

    // Preset cycle wraps deterministically.
    expect(nextOpticsPreset("normal")).toBe("nvg");
    expect(nextOpticsPreset("nvg")).toBe("flir");
    expect(nextOpticsPreset("flir")).toBe("noir");
    expect(nextOpticsPreset("noir")).toBe("normal");

    // GLSL ES 3.00 sources declare required uniforms and BT.601 weights.
    expect(OPTICS_VERTEX_SHADER_ES300).toContain("#version 300 es");
    expect(OPTICS_FRAGMENT_SHADER_ES300).toContain("0.299, 0.587, 0.114");
    expect(OPTICS_FRAGMENT_SHADER_ES300).toContain("uniform float u_intensity");
    expect(OPTICS_FRAGMENT_SHADER_ES300).toContain("uniform float u_contrast");
    expect(OPTICS_FRAGMENT_SHADER_ES300).toContain("uniform float u_gain");
  });

  // spec: cop-ui / Basemap and video-only WebGL2 sensor optics shaders and safety HUD color invariance
  it("advances OpticsCrossfadeMachine monotonically over 500ms, reverses smoothly on mid-fade return, and idles at settled normal", () => {
    const machine = new OpticsCrossfadeMachine();

    // Settled normal is inactive (stops idle optics-canvas blits).
    const idle = machine.step(1000);
    expect(idle.active).toBe(false);
    expect(idle.transitioning).toBe(false);
    expect(idle.toPreset).toBe("normal");
    expect(idle.intensity).toBe(1);

    // Trigger Normal -> NVG at t=1000ms.
    machine.setTarget("nvg", "white-hot", 1000);
    const f0 = machine.step(1000);
    const f125 = machine.step(1125);
    const f250 = machine.step(1250);
    const f500 = machine.step(1500);

    expect(f0.active).toBe(true);
    expect(f0.transitioning).toBe(true);
    expect(f0.fromPreset).toBe("normal");
    expect(f0.toPreset).toBe("nvg");
    expect(f0.intensity).toBe(0);

    // Smoothstep at 0.25 = 0.25^2 * (3 - 0.5) = 0.15625; at 0.5 = 0.5.
    expect(f125.intensity).toBeCloseTo(0.15625, 6);
    expect(f250.intensity).toBeCloseTo(0.5, 6);
    expect(f500.active).toBe(true);
    expect(f500.transitioning).toBe(false);
    expect(f500.intensity).toBe(1);

    // Transition NVG -> Normal, then reverse back to NVG halfway (t=2250ms, progress=0.5).
    machine.setTarget("normal", "white-hot", 2000);
    const midReturn = machine.step(2250);
    expect(midReturn.active).toBe(true);
    expect(midReturn.fromPreset).toBe("nvg");
    expect(midReturn.toPreset).toBe("normal");
    expect(midReturn.intensity).toBeCloseTo(0.5, 6);

    // Reversing back to NVG starts at progress = 1 - 0.5 = 0.5 (zero discontinuity) and finishes at t=2500ms.
    machine.setTarget("nvg", "white-hot", 2250);
    const revStart = machine.step(2250);
    expect(revStart.fromPreset).toBe("normal");
    expect(revStart.toPreset).toBe("nvg");
    expect(revStart.intensity).toBeCloseTo(0.5, 6);
    const revDone = machine.step(2500);
    expect(revDone.transitioning).toBe(false);
    expect(revDone.intensity).toBe(1);

    // Complete fade back to normal -> inactive once settled.
    machine.setTarget("normal", "white-hot", 3000);
    expect(machine.step(3499).active).toBe(true);
    const settledNormal = machine.step(3500);
    expect(settledNormal.active).toBe(false);
    expect(settledNormal.transitioning).toBe(false);
    expect(settledNormal.toPreset).toBe("normal");

    // Asymmetric mid-fade reversal at p=0.2 (1 - p = 0.8 != p):
    // Normal -> NVG at t=4000ms, step to t=4100ms (p=0.2, smoothstep(0.2)=0.104 -> NVG weight 0.104, Normal weight 0.896).
    machine.setTarget("nvg", "white-hot", 4000);
    const beforeAsym = machine.step(4100);
    expect(beforeAsym.fromPreset).toBe("normal");
    expect(beforeAsym.toPreset).toBe("nvg");
    expect(beforeAsym.linearProgress).toBeCloseTo(0.2, 6);
    expect(beforeAsym.intensity).toBeCloseTo(0.104, 6);

    // Reverse back to Normal at t=4100ms: progress jumps to 1 - 0.2 = 0.8, smoothstep(0.8) = 0.896,
    // so NVG weight (1 - 0.896 = 0.104) and Normal weight (0.896) stay strictly continuous, settling at t=4200ms.
    machine.setTarget("normal", "white-hot", 4100);
    const afterAsym = machine.step(4100);
    expect(afterAsym.fromPreset).toBe("nvg");
    expect(afterAsym.toPreset).toBe("normal");
    expect(afterAsym.linearProgress).toBeCloseTo(0.8, 6);
    expect(afterAsym.intensity).toBeCloseTo(0.896, 6);
    expect(1 - afterAsym.intensity).toBeCloseTo(beforeAsym.intensity, 6);
    expect(machine.step(4199).active).toBe(true);
    const asymDone = machine.step(4200);
    expect(asymDone.transitioning).toBe(false);
    expect(asymDone.intensity).toBe(1);
    expect(asymDone.active).toBe(false);
    expect(asymDone.toPreset).toBe("normal");

    // Asymmetric FLIR ramp reversal at p=0.2 (white-hot -> ironbow -> white-hot).
    machine.setTarget("flir", "white-hot", 5000);
    expect(machine.step(5500).transitioning).toBe(false);
    machine.setTarget("flir", "ironbow", 6000);
    const flirBefore = machine.step(6100);
    expect(flirBefore.intensity).toBeCloseTo(0.104, 6);
    machine.setTarget("flir", "white-hot", 6100);
    const flirAfter = machine.step(6100);
    expect(flirAfter.fromRamp).toBe("ironbow");
    expect(flirAfter.toRamp).toBe("white-hot");
    expect(flirAfter.intensity).toBeCloseTo(0.896, 6);
    expect(1 - flirAfter.intensity).toBeCloseTo(flirBefore.intensity, 6);
    expect(machine.step(6200).transitioning).toBe(false);
  });

  // spec: cop-ui / Basemap and video-only WebGL2 sensor optics shaders and safety HUD color invariance
  it("satisfies generated cross-fade transition histories and blended-weight continuity across setTarget branches", () => {
    const rng = createSeededRng(0x18c0ffee);
    const machine = new OpticsCrossfadeMachine({
      durationMs: OPTICS_CROSSFADE_DURATION_MS,
    });

    let nowMs = 0;
    let sawReversal = false;
    let sawAsymmetricReversal = false;
    let sawSettledTransition = false;
    let sawNoopTarget = false;
    let sawThirdModeJump = false;
    let sawIdleNormal = false;
    let sawFlirRampChange = false;
    let prevTarget: { preset: OpticsPreset; ramp: FlirRamp } = {
      preset: "normal",
      ramp: "white-hot",
    };

    for (let stepIdx = 0; stepIdx < 240; stepIdx += 1) {
      const dt = rng() < 0.7 ? Math.floor(rng() * 180) + 1 : 550;
      nowMs += dt;
      const before = machine.step(nowMs);

      let transitionKind: "none" | "noop" | "settled" | "reversal" | "third" =
        "none";
      if (rng() < 0.65) {
        const nextPreset =
          OPTICS_PRESETS[Math.floor(rng() * OPTICS_PRESETS.length)]!;
        const nextRamp = FLIR_RAMPS[Math.floor(rng() * FLIR_RAMPS.length)]!;
        const sameAsCurrentTo =
          nextPreset === before.toPreset &&
          (nextPreset !== "flir" || nextRamp === before.toRamp);

        if (sameAsCurrentTo) {
          transitionKind = "noop";
          sawNoopTarget = true;
        } else if (!before.transitioning) {
          transitionKind = "settled";
          sawSettledTransition = true;
        } else if (
          nextPreset === before.fromPreset &&
          (nextPreset !== "flir" || nextRamp === before.fromRamp)
        ) {
          transitionKind = "reversal";
          sawReversal = true;
          if (Math.abs(before.linearProgress - 0.5) > 0.05) {
            sawAsymmetricReversal = true;
          }
        } else {
          transitionKind = "third";
          sawThirdModeJump = true;
        }
        if (
          prevTarget.preset === "flir" &&
          nextPreset === "flir" &&
          prevTarget.ramp !== nextRamp
        ) {
          sawFlirRampChange = true;
        }
        machine.setTarget(nextPreset, nextRamp, nowMs);
        prevTarget = { preset: nextPreset, ramp: nextRamp };
      }

      const after = machine.step(nowMs);
      expect(after.intensity).toBeGreaterThanOrEqual(0);
      expect(after.intensity).toBeLessThanOrEqual(1);
      expect(after.linearProgress).toBeGreaterThanOrEqual(0);
      expect(after.linearProgress).toBeLessThanOrEqual(1);
      expect(after.toPreset).toBe(prevTarget.preset);
      if (after.toPreset === "flir") {
        expect(after.toRamp).toBe(prevTarget.ramp);
      }

      // Verify exact continuity / anchor invariants for every setTarget branch.
      if (transitionKind === "noop") {
        expect(after).toEqual(before);
      } else if (transitionKind === "settled") {
        expect(after.fromPreset).toBe(before.toPreset);
        expect(after.intensity).toBe(0);
      } else if (transitionKind === "reversal") {
        expect(after.fromPreset).toBe(before.toPreset);
        expect(after.toPreset).toBe(before.fromPreset);
        expect(after.linearProgress).toBeCloseTo(1 - before.linearProgress, 10);
        // Blended weight of each mode is invariant across mid-fade return-to-prior.
        expect(1 - after.intensity).toBeCloseTo(before.intensity, 10);
        expect(after.intensity).toBeCloseTo(1 - before.intensity, 10);
      } else if (transitionKind === "third") {
        expect(after.intensity).toBe(0);
        const expectedAnchor =
          before.linearProgress >= 0.5 ? before.toPreset : before.fromPreset;
        expect(after.fromPreset).toBe(expectedAnchor);
      }

      // Check monotonicity across a few sub-steps without always forcing full settle.
      let lastIntensity = after.intensity;
      const subSteps = rng() < 0.35 ? [60, 200, 300] : [20, 40];
      for (const delta of subSteps) {
        nowMs += delta;
        const sample = machine.step(nowMs);
        expect(sample.intensity).toBeGreaterThanOrEqual(lastIntensity - 1e-12);
        lastIntensity = sample.intensity;
        if (!sample.transitioning && sample.toPreset === "normal") {
          expect(sample.active).toBe(false);
          sawIdleNormal = true;
        } else {
          expect(sample.active).toBe(true);
        }
      }
    }

    // Prove boundary reach across all setTarget branches in generated histories.
    expect(sawReversal).toBe(true);
    expect(sawAsymmetricReversal).toBe(true);
    expect(sawSettledTransition).toBe(true);
    expect(sawNoopTarget).toBe(true);
    expect(sawThirdModeJump).toBe(true);
    expect(sawIdleNormal).toBe(true);
    expect(sawFlirRampChange).toBe(true);
  });

  // spec: cop-ui / Basemap and video-only WebGL2 sensor optics shaders and safety HUD color invariance
  it("lazily allocates WebGL2 only when active, uploads uniforms for canvas/video sources, degrades on SecurityError or absent WebGL2, and disposes cleanly", () => {
    const outputCanvas = document.createElement("canvas");
    outputCanvas.width = 640;
    outputCanvas.height = 480;

    const sourceCanvas = document.createElement("canvas");
    sourceCanvas.width = 640;
    sourceCanvas.height = 480;

    const fake = createFakeWebGL2();
    const createContext = vi.fn(() => fake.gl);
    const renderer = new OpticsSurfaceRenderer(outputCanvas, { createContext });
    const machine = new OpticsCrossfadeMachine();

    // Idle normal allocates ZERO WebGL2 contexts.
    expect(
      renderer.render({
        source: sourceCanvas,
        frame: machine.step(100),
        contrast: 1.0,
        gain: 1.0,
        timeSec: 0.1,
      }),
    ).toBe(false);
    expect(createContext).not.toHaveBeenCalled();
    expect(renderer.hasAllocatedContext()).toBe(false);
    expect(renderer.getStatus()).toBe("idle");

    // Activating FLIR Ironbow allocates lazily and binds exact shader uniforms.
    machine.setTarget("flir", "ironbow", 200);
    const rendered = renderer.render({
      source: sourceCanvas,
      frame: machine.step(700),
      contrast: 1.45,
      gain: 1.2,
      timeSec: 0.7,
    });
    expect(rendered).toBe(true);
    expect(createContext).toHaveBeenCalledTimes(1);
    expect(renderer.getStatus()).toBe("active");
    expect(fake.drawArrays).toHaveBeenCalledTimes(1);
    expect(fake.uniforms.get("u_toPreset")).toBe(OPTICS_PRESET_INDEX.flir);
    expect(fake.uniforms.get("u_toRamp")).toBe(FLIR_RAMP_INDEX.ironbow);
    expect(fake.uniforms.get("u_intensity")).toBe(1);
    expect(fake.uniforms.get("u_contrast")).toBe(1.45);
    expect(fake.uniforms.get("u_gain")).toBe(1.2);

    // Optional <video> element in surfaceSlot renders when readyState >= 2.
    const readyVideo = {
      readyState: 2,
      videoWidth: 1280,
      videoHeight: 720,
    } as unknown as HTMLVideoElement;
    expect(
      renderer.render({
        source: readyVideo,
        frame: machine.step(800),
        contrast: 1.0,
        gain: 1.0,
        timeSec: 0.8,
      }),
    ).toBe(true);
    expect(fake.texImage2D).toHaveBeenLastCalledWith(
      fake.gl.TEXTURE_2D,
      0,
      fake.gl.RGBA,
      fake.gl.RGBA,
      fake.gl.UNSIGNED_BYTE,
      readyVideo,
    );

    // Dispose releases every GL resource and calls WEBGL_lose_context.
    renderer.dispose();
    expect(renderer.getStatus()).toBe("disposed");
    expect(fake.deleteTexture).toHaveBeenCalledTimes(1);
    expect(fake.deleteVertexArray).toHaveBeenCalledTimes(1);
    expect(fake.deleteProgram).toHaveBeenCalledTimes(1);
    expect(fake.deleteShader).toHaveBeenCalledTimes(2);
    expect(fake.loseContext).toHaveBeenCalledTimes(1);

    // Cross-origin tainted <video> throws SecurityError -> degrades cleanly without throwing.
    const taintedFake = createFakeWebGL2({
      throwOnTexImage2D: new DOMException("Tainted canvas", "SecurityError"),
    });
    const taintedRenderer = new OpticsSurfaceRenderer(outputCanvas, {
      createContext: () => taintedFake.gl,
    });
    expect(
      taintedRenderer.render({
        source: readyVideo,
        frame: machine.step(900),
        contrast: 1.0,
        gain: 1.0,
        timeSec: 0.9,
      }),
    ).toBe(false);
    expect(taintedRenderer.getStatus()).toBe("tainted-source");
    taintedRenderer.dispose();

    // Missing WebGL2 degrades gracefully without throwing.
    const noGlRenderer = new OpticsSurfaceRenderer(outputCanvas, {
      createContext: () => null,
    });
    expect(
      noGlRenderer.render({
        source: sourceCanvas,
        frame: machine.step(900),
        contrast: 1.0,
        gain: 1.0,
        timeSec: 0.9,
      }),
    ).toBe(false);
    expect(noGlRenderer.getStatus()).toBe("webgl2-unavailable");
    noGlRenderer.dispose();
  });

  // spec: cop-ui / Basemap and video-only WebGL2 sensor optics shaders and safety HUD color invariance
  it("preserves full-surface and non-full-bleed surfaceSlot <video> bounding boxes and native aspect ratios with retained inset backdrop optics and playable SecurityError scissor fallback", () => {
    // 1. Hand-derived full-surface letterbox (16:9 1280x720 inside 4:3 640x480 @ DPR 1 -> 640x360 @ y=60).
    const fullLetterbox = computeVideoOpticsLayout({
      canvasWidth: 640,
      canvasHeight: 480,
      surfaceCssWidth: 640,
      surfaceCssHeight: 480,
      videoCssLeft: 0,
      videoCssTop: 0,
      videoCssWidth: 640,
      videoCssHeight: 480,
      videoIntrinsicWidth: 1280,
      videoIntrinsicHeight: 720,
    });
    expect(fullLetterbox).toEqual({
      outerGlRect: { x: 0, y: 0, width: 640, height: 480 },
      contentGlRect: { x: 0, y: 60, width: 640, height: 360 },
      coversFullSurface: true,
    });

    // 2. Hand-derived full-surface pillarbox (1:1 480x480 inside 4:3 640x480 @ DPR 1 -> 480x480 @ x=80).
    const fullPillarbox = computeVideoOpticsLayout({
      canvasWidth: 640,
      canvasHeight: 480,
      surfaceCssWidth: 640,
      surfaceCssHeight: 480,
      videoCssLeft: 0,
      videoCssTop: 0,
      videoCssWidth: 640,
      videoCssHeight: 480,
      videoIntrinsicWidth: 480,
      videoIntrinsicHeight: 480,
    });
    expect(fullPillarbox).toEqual({
      outerGlRect: { x: 0, y: 0, width: 640, height: 480 },
      contentGlRect: { x: 80, y: 0, width: 480, height: 480 },
      coversFullSurface: true,
    });

    // 3. Hand-derived non-full-bleed inset PiP (240x180 box at left=384, top=276 inside 640x480 surface @ DPR 2 = 1280x960 canvas, 16:9 320x180 video):
    // outerGlRect: x=768, w=480, topPx=552..912 -> glY = 960 - 912 = 48, h = 360.
    // content: 240x135 centered vertically in 240x180 (top=298.5 -> topPx=597, botPx=867 -> glY = 960 - 867 = 93, h = 270).
    const insetLayout = computeVideoOpticsLayout({
      canvasWidth: 1280,
      canvasHeight: 960,
      surfaceCssWidth: 640,
      surfaceCssHeight: 480,
      videoCssLeft: 384,
      videoCssTop: 276,
      videoCssWidth: 240,
      videoCssHeight: 180,
      videoIntrinsicWidth: 320,
      videoIntrinsicHeight: 180,
    });
    expect(insetLayout).toEqual({
      outerGlRect: { x: 768, y: 48, width: 480, height: 360 },
      contentGlRect: { x: 768, y: 93, width: 480, height: 270 },
      coversFullSurface: false,
    });

    // 4. Two-pass inset backdrop + scissored letterbox <video> render.
    const outputCanvas = document.createElement("canvas");
    outputCanvas.width = 1280;
    outputCanvas.height = 960;
    const backdropCanvas = document.createElement("canvas");
    backdropCanvas.width = 1280;
    backdropCanvas.height = 960;
    const insetVideo = {
      readyState: 3,
      videoWidth: 320,
      videoHeight: 180,
    } as unknown as HTMLVideoElement;
    const videoBox = {
      surfaceWidth: 640,
      surfaceHeight: 480,
      videoLeft: 384,
      videoTop: 276,
      videoWidth: 240,
      videoHeight: 180,
    };

    const fake = createFakeWebGL2();
    const renderer = new OpticsSurfaceRenderer(outputCanvas, {
      createContext: () => fake.gl,
    });
    const machine = new OpticsCrossfadeMachine({ initialPreset: "nvg" });

    expect(
      renderer.render({
        source: insetVideo,
        backdropSource: backdropCanvas,
        videoBox,
        frame: machine.step(100),
        contrast: 1,
        gain: 1,
        timeSec: 0.1,
      }),
    ).toBe(true);
    expect(renderer.getStatus()).toBe("active");
    // Pass 1 blits full backdrop (0, 0, 1280, 960), Pass 2 scissors outer box and blits aspect-fitted content rect (768, 93, 480, 270).
    expect(fake.drawArrays).toHaveBeenCalledTimes(2);
    expect(fake.viewport).toHaveBeenNthCalledWith(1, 0, 0, 1280, 960);
    expect(fake.scissor).toHaveBeenNthCalledWith(1, 768, 48, 480, 360);
    expect(fake.scissor).toHaveBeenNthCalledWith(2, 768, 93, 480, 270);
    expect(fake.viewport).toHaveBeenNthCalledWith(2, 768, 93, 480, 270);
    renderer.dispose();

    // 5. Playable-media SecurityError on inset <video> keeps backdrop filtered and scissor-clears the video box transparent (0, 0, 0, 0).
    const taintedVideoFake = createFakeWebGL2({
      throwOnTexImage2D: new DOMException("Tainted video", "SecurityError"),
      throwOnVideoOnly: true,
    });
    const taintedInsetRenderer = new OpticsSurfaceRenderer(outputCanvas, {
      createContext: () => taintedVideoFake.gl,
    });
    expect(
      taintedInsetRenderer.render({
        source: insetVideo,
        backdropSource: backdropCanvas,
        videoBox,
        frame: machine.step(200),
        contrast: 1,
        gain: 1,
        timeSec: 0.2,
      }),
    ).toBe(true);
    expect(taintedInsetRenderer.getStatus()).toBe("tainted-source");
    expect(taintedVideoFake.drawArrays).toHaveBeenCalledTimes(1);
    expect(taintedVideoFake.scissor).toHaveBeenLastCalledWith(
      768,
      48,
      480,
      360,
    );
    expect(taintedVideoFake.clearColor).toHaveBeenLastCalledWith(0, 0, 0, 0);
    taintedInsetRenderer.dispose();
  });

  // spec: cop-ui / Basemap and video-only WebGL2 sensor optics shaders and safety HUD color invariance
  // spec: cop-ui / Three-step sans/mono typography, control-role grammar, WCAG 2.2 AA Dark and Daylight themes, target sizing, and single-task narrow layout
  it("settles OpticsCrossfadeMachine directly on target on the first reduced-motion frame (including same-timestamp step and inactive settled normal) while keeping 500ms normal-motion smoothstep", () => {
    const machine = new OpticsCrossfadeMachine();

    // 1. Reduced-motion setTarget settles immediately at intensity=1 with zero 500ms ramp, even on a same-timestamp step.
    machine.setTarget("nvg", "white-hot", 1000, { reducedMotion: true });
    const snapNvg = machine.step(1000);
    expect(snapNvg).toEqual({
      active: true,
      transitioning: false,
      fromPreset: "nvg",
      toPreset: "nvg",
      fromRamp: "white-hot",
      toRamp: "white-hot",
      linearProgress: 1,
      intensity: 1,
    });

    // 2. Start a normal-motion 500ms ramp toward FLIR ironbow, verify mid-ramp smoothstep, then toggle reducedMotion mid-fade on the SAME timestamp -> settles immediately!
    machine.setTarget("flir", "ironbow", 2000, { reducedMotion: false });
    const midNormal = machine.step(2125, { reducedMotion: false });
    expect(midNormal.transitioning).toBe(true);
    expect(midNormal.intensity).toBeCloseTo(0.15625, 6);

    const sameTimestampReduced = machine.step(2125, { reducedMotion: true });
    expect(sameTimestampReduced).toEqual({
      active: true,
      transitioning: false,
      fromPreset: "flir",
      toPreset: "flir",
      fromRamp: "ironbow",
      toRamp: "ironbow",
      linearProgress: 1,
      intensity: 1,
    });

    // 3. Returning to Normal under reducedMotion settles on the first frame with active === false (zero idle blits).
    machine.setTarget("normal", "ironbow", 3000);
    const settledNormal = machine.step(3000, { reducedMotion: true });
    expect(settledNormal).toEqual({
      active: false,
      transitioning: false,
      fromPreset: "normal",
      toPreset: "normal",
      fromRamp: "ironbow",
      toRamp: "ironbow",
      linearProgress: 1,
      intensity: 1,
    });
  });
});
