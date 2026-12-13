// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { isFiniteNumber } from "../../uxs";

export const OPTICS_PRESETS = ["normal", "nvg", "flir", "noir"] as const;
export type OpticsPreset = (typeof OPTICS_PRESETS)[number];

export const FLIR_RAMPS = ["white-hot", "black-hot", "ironbow"] as const;
export type FlirRamp = (typeof FLIR_RAMPS)[number];

export const OPTICS_CONTRAST_MIN = 0.5;
export const OPTICS_CONTRAST_MAX = 2.0;
export const OPTICS_CONTRAST_DEFAULT = 1.0;

export const OPTICS_GAIN_MIN = 0.5;
export const OPTICS_GAIN_MAX = 2.0;
export const OPTICS_GAIN_DEFAULT = 1.0;

export const OPTICS_CROSSFADE_DURATION_MS = 500;

export const OPTICS_PRESET_INDEX: Readonly<Record<OpticsPreset, number>> = {
  normal: 0,
  nvg: 1,
  flir: 2,
  noir: 3,
};

export const FLIR_RAMP_INDEX: Readonly<Record<FlirRamp, number>> = {
  "white-hot": 0,
  "black-hot": 1,
  ironbow: 2,
};

export const OPTICS_PRESET_LABELS: Readonly<Record<OpticsPreset, string>> = {
  normal: "Normal",
  nvg: "NVG",
  flir: "FLIR",
  noir: "Noir",
};

export const FLIR_RAMP_LABELS: Readonly<Record<FlirRamp, string>> = {
  "white-hot": "White-Hot",
  "black-hot": "Black-Hot",
  ironbow: "Ironbow",
};

export function isOpticsPreset(value: unknown): value is OpticsPreset {
  return (
    typeof value === "string" &&
    (OPTICS_PRESETS as readonly string[]).includes(value)
  );
}

export function isFlirRamp(value: unknown): value is FlirRamp {
  return (
    typeof value === "string" &&
    (FLIR_RAMPS as readonly string[]).includes(value)
  );
}

export function nextOpticsPreset(current: OpticsPreset): OpticsPreset {
  const idx = OPTICS_PRESETS.indexOf(current);
  if (idx < 0) {
    return "normal";
  }
  return OPTICS_PRESETS[(idx + 1) % OPTICS_PRESETS.length] ?? "normal";
}

function roundTwoDecimals(value: number): number {
  const rounded = Math.round(value * 100) / 100;
  return Object.is(rounded, -0) ? 0 : rounded;
}

export function clampOpticsContrast(value: number): number {
  if (!isFiniteNumber(value)) {
    return OPTICS_CONTRAST_DEFAULT;
  }
  return roundTwoDecimals(
    Math.max(OPTICS_CONTRAST_MIN, Math.min(OPTICS_CONTRAST_MAX, value)),
  );
}

export function clampOpticsGain(value: number): number {
  if (!isFiniteNumber(value)) {
    return OPTICS_GAIN_DEFAULT;
  }
  return roundTwoDecimals(
    Math.max(OPTICS_GAIN_MIN, Math.min(OPTICS_GAIN_MAX, value)),
  );
}

/**
 * Clean-room GLSL ES 3.00 fullscreen triangle vertex shader (standard NDC
 * clip-space coverage with Y-inverted UV for HTMLCanvasElement/HTMLVideoElement).
 */
export const OPTICS_VERTEX_SHADER_ES300 = `#version 300 es
precision highp float;

out vec2 v_uv;

void main() {
  float x = (gl_VertexID == 1) ? 3.0 : -1.0;
  float y = (gl_VertexID == 2) ? 3.0 : -1.0;
  gl_Position = vec4(x, y, 0.0, 1.0);
  vec2 rawUv = vec2((x + 1.0) * 0.5, (y + 1.0) * 0.5);
  v_uv = vec2(rawUv.x, 1.0 - rawUv.y);
}
`;

/**
 * Clean-room GLSL ES 3.00 fragment shader implementing first-principles optical
 * passes strictly for .viewport-surface basemap and optional <video> textures:
 * - Preset 0: Normal Optical (identity passthrough)
 * - Preset 1: NVG (monochrome green phosphor + subtle gain/grain + mild vignette)
 * - Preset 2: FLIR / Thermal (ITU-R BT.601 luminance 0.299R + 0.587G + 0.114B
 *   remapped to white-hot, black-hot, or 5-stop ironbow thermal ramp)
 * - Preset 3: High-Contrast Noir (decluttered dark monochrome basemap so upper
 *   .safety-hud-canvas red/amber/green alerts pop immediately)
 */
export const OPTICS_FRAGMENT_SHADER_ES300 = `#version 300 es
precision highp float;

in vec2 v_uv;
out vec4 outColor;

uniform sampler2D u_source;
uniform int u_fromPreset;
uniform int u_toPreset;
uniform int u_fromRamp;
uniform int u_toRamp;
uniform float u_intensity;
uniform float u_contrast;
uniform float u_gain;
uniform float u_timeSec;

float bt601Luma(vec3 rgb) {
  return dot(rgb, vec3(0.299, 0.587, 0.114));
}

vec3 applyContrastGain(vec3 rgb, float contrast, float gain) {
  return clamp(((rgb - 0.5) * contrast + 0.5) * gain, 0.0, 1.0);
}

vec3 evalIronbow(float luma) {
  float t = clamp(luma, 0.0, 1.0);
  vec3 c0 = vec3(0.039, 0.016, 0.149);
  vec3 c1 = vec3(0.357, 0.071, 0.431);
  vec3 c2 = vec3(0.780, 0.243, 0.157);
  vec3 c3 = vec3(0.965, 0.714, 0.118);
  vec3 c4 = vec3(1.000, 0.984, 0.910);
  if (t < 0.25) {
    return mix(c0, c1, t / 0.25);
  }
  if (t < 0.50) {
    return mix(c1, c2, (t - 0.25) / 0.25);
  }
  if (t < 0.78) {
    return mix(c2, c3, (t - 0.50) / 0.28);
  }
  return mix(c3, c4, (t - 0.78) / 0.22);
}

float nvgGrain(vec2 uv, float timeSec) {
  vec2 cell = floor(uv * 512.0);
  float seed = dot(cell + fract(timeSec) * 17.0, vec2(12.9898, 78.233));
  return (fract(sin(seed) * 43758.5453) - 0.5) * 0.045;
}

vec3 evalPreset(vec3 srcRgb, vec2 uv, int preset, int ramp) {
  if (preset == 0) {
    return srcRgb;
  }
  vec3 adj = applyContrastGain(srcRgb, u_contrast, u_gain);
  float luma = clamp(bt601Luma(adj), 0.0, 1.0);
  if (preset == 1) {
    vec2 centered = uv - 0.5;
    float vignette = clamp(1.0 - 0.28 * dot(centered, centered), 0.72, 1.0);
    float boosted = clamp(luma * 1.15 + nvgGrain(uv, u_timeSec), 0.0, 1.0);
    return clamp(vec3(0.10, 0.96, 0.22) * boosted * vignette, 0.0, 1.0);
  }
  if (preset == 2) {
    if (ramp == 1) {
      return vec3(1.0 - luma);
    }
    if (ramp == 2) {
      return evalIronbow(luma);
    }
    return vec3(luma);
  }
  // Preset 3: High-Contrast Noir (decluttered dark cool-slate monochrome).
  float curved = smoothstep(0.08, 0.92, luma);
  return clamp(vec3(0.90, 0.94, 1.00) * (0.03 + 0.35 * curved), 0.0, 1.0);
}

void main() {
  vec4 src = texture(u_source, v_uv);
  vec3 fromCol = evalPreset(src.rgb, v_uv, u_fromPreset, u_fromRamp);
  vec3 toCol = evalPreset(src.rgb, v_uv, u_toPreset, u_toRamp);
  float mixT = clamp(u_intensity, 0.0, 1.0);
  outColor = vec4(mix(fromCol, toCol, mixT), src.a);
}
`;

export type RgbTuple = readonly [number, number, number];

function clamp01(value: number): number {
  if (!isFiniteNumber(value)) {
    return 0;
  }
  return Math.max(0, Math.min(1, value));
}

function mixScalar(a: number, b: number, t: number): number {
  return a + (b - a) * t;
}

function mixRgb(a: RgbTuple, b: RgbTuple, t: number): [number, number, number] {
  return [
    mixScalar(a[0], b[0], t),
    mixScalar(a[1], b[1], t),
    mixScalar(a[2], b[2], t),
  ];
}

function smoothstep01(edge0: number, edge1: number, x: number): number {
  const t = clamp01((x - edge0) / (edge1 - edge0));
  return t * t * (3 - 2 * t);
}

/**
 * ITU-R BT.601 perceptual luminance: 0.299R + 0.587G + 0.114B.
 */
export function computeBt601Luminance(rgb: RgbTuple): number {
  return clamp01(
    0.299 * clamp01(rgb[0]) + 0.587 * clamp01(rgb[1]) + 0.114 * clamp01(rgb[2]),
  );
}

const IRONBOW_STOPS: readonly { readonly t: number; readonly rgb: RgbTuple }[] =
  [
    { t: 0.0, rgb: [0.039, 0.016, 0.149] },
    { t: 0.25, rgb: [0.357, 0.071, 0.431] },
    { t: 0.5, rgb: [0.78, 0.243, 0.157] },
    { t: 0.78, rgb: [0.965, 0.714, 0.118] },
    { t: 1.0, rgb: [1.0, 0.984, 0.91] },
  ];

export function evaluateFlirRampRgb(
  luma: number,
  ramp: FlirRamp,
): [number, number, number] {
  const t = clamp01(luma);
  if (ramp === "white-hot") {
    return [t, t, t];
  }
  if (ramp === "black-hot") {
    const inv = 1 - t;
    return [inv, inv, inv];
  }
  for (let i = 0; i < IRONBOW_STOPS.length - 1; i += 1) {
    const lo = IRONBOW_STOPS[i]!;
    const hi = IRONBOW_STOPS[i + 1]!;
    if (t <= hi.t || i === IRONBOW_STOPS.length - 2) {
      const localT = clamp01((t - lo.t) / (hi.t - lo.t));
      return mixRgb(lo.rgb, hi.rgb, localT);
    }
  }
  return [1.0, 0.984, 0.91];
}

export interface OpticsPixelEvalOptions {
  readonly preset: OpticsPreset;
  readonly flirRamp?: FlirRamp;
  readonly contrast?: number;
  readonly gain?: number;
  readonly uv?: readonly [number, number];
}

/**
 * Deterministic CPU reference of the GLSL ES 3.00 optics transfer function
 * (excluding time-varying NVG grain) for unit verification and palette checks.
 */
export function evaluateOpticsPixelRgb(
  srcRgb: RgbTuple,
  options: OpticsPixelEvalOptions,
): [number, number, number] {
  const safeSrc: RgbTuple = [
    clamp01(srcRgb[0]),
    clamp01(srcRgb[1]),
    clamp01(srcRgb[2]),
  ];
  if (options.preset === "normal") {
    return [safeSrc[0], safeSrc[1], safeSrc[2]];
  }
  const contrast = clampOpticsContrast(
    options.contrast ?? OPTICS_CONTRAST_DEFAULT,
  );
  const gain = clampOpticsGain(options.gain ?? OPTICS_GAIN_DEFAULT);
  const adj: RgbTuple = [
    clamp01(((safeSrc[0] - 0.5) * contrast + 0.5) * gain),
    clamp01(((safeSrc[1] - 0.5) * contrast + 0.5) * gain),
    clamp01(((safeSrc[2] - 0.5) * contrast + 0.5) * gain),
  ];
  const luma = computeBt601Luminance(adj);

  if (options.preset === "nvg") {
    const u = options.uv?.[0] ?? 0.5;
    const v = options.uv?.[1] ?? 0.5;
    const dx = u - 0.5;
    const dy = v - 0.5;
    const vignette = Math.max(
      0.72,
      Math.min(1.0, 1.0 - 0.28 * (dx * dx + dy * dy)),
    );
    const boosted = clamp01(luma * 1.15);
    return [
      clamp01(0.1 * boosted * vignette),
      clamp01(0.96 * boosted * vignette),
      clamp01(0.22 * boosted * vignette),
    ];
  }
  if (options.preset === "flir") {
    return evaluateFlirRampRgb(luma, options.flirRamp ?? "white-hot");
  }
  // High-Contrast Noir
  const curved = smoothstep01(0.08, 0.92, luma);
  const scale = 0.03 + 0.35 * curved;
  return [clamp01(0.9 * scale), clamp01(0.94 * scale), clamp01(1.0 * scale)];
}
