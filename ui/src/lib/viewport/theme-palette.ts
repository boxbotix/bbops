// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

export const UI_THEMES = ["dark", "daylight"] as const;
export type UiTheme = (typeof UI_THEMES)[number];

export function isUiTheme(value: unknown): value is UiTheme {
  return (
    typeof value === "string" &&
    (UI_THEMES as readonly string[]).includes(value)
  );
}

export interface CanvasThemePalette {
  readonly theme: UiTheme;
  readonly surfacePrimary: string;
  readonly surfaceSecondary: string;
  readonly surfaceElevated: string;
  readonly surfaceInset: string;
  readonly borderSubtle: string;
  readonly borderStrong: string;
  readonly textPrimary: string;
  readonly textSecondary: string;
  readonly textMuted: string;
  readonly statusErrorStroke: "#ef4444";
  readonly statusWarningStroke: "#f59e0b";
  readonly statusSuccessStroke: "#22c55e";
  readonly statusErrorText: string;
  readonly statusWarningText: string;
  readonly statusSuccessText: string;
  readonly statusInfoText: string;
  readonly gridSurfaceFill: string;
  readonly gridRingStroke: string;
  readonly gridAxisStroke: string;
  readonly gridRangeLabelText: string;
  readonly gridRangeLabelBg: string;
  readonly gridNorthText: string;
  readonly hudCalloutBg: string;
  readonly hudCalloutPrimaryText: string;
  readonly hudCalloutSecondaryText: string;
  readonly hudReticleSelectedStroke: string;
  readonly hudTetherStroke: string;
  readonly hudStaleRingStroke: string;
  readonly missionDraftStroke: string;
  readonly missionDraftFill: string;
  readonly missionCandidateStroke: string;
  readonly missionCommittedRemainingStroke: string;
  readonly missionCommittedReachedStroke: string;
  readonly missionCommittedActiveRingStroke: string;
  readonly pfdUnavailableBg: string;
  readonly pfdUnavailableText: string;
  readonly pfdTapeBg: string;
  readonly pfdTapeBorder: string;
  readonly pfdTapeTickStroke: string;
  readonly pfdTapeText: string;
  readonly pfdLubberStroke: string;
  readonly pfdStalePillBg: string;
  readonly pfdStaleText: string;
  readonly scopeOuterBg: string;
  readonly scopeBandBg: string;
  readonly scopeBandBorder: string;
  readonly scopeTitleText: string;
  readonly scopeWaitingText: string;
  readonly scopeAxisText: string;
  readonly scopeGridHairline: string;
  readonly scopeSeries: {
    readonly sky: string;
    readonly violet: string;
    readonly cyan: string;
    readonly blue: string;
    readonly purple: string;
    readonly indigo: string;
  };
  readonly sigmaStageBg: string;
  readonly sigmaLabelText: string;
  readonly sigmaHoverPillFill: string;
  readonly sigmaHoverText: string;
  readonly sigmaDimmedNode: string;
  readonly sigmaDimmedEdge: string;
}

const DARK_CANVAS_PALETTE: CanvasThemePalette = {
  theme: "dark",
  surfacePrimary: "#090d16",
  surfaceSecondary: "#101726",
  surfaceElevated: "#172033",
  surfaceInset: "#0b111e",
  borderSubtle: "#243248",
  borderStrong: "#475569",
  textPrimary: "#f1f5f9",
  textSecondary: "#cbd5e1",
  textMuted: "#94a3b8",
  statusErrorStroke: "#ef4444",
  statusWarningStroke: "#f59e0b",
  statusSuccessStroke: "#22c55e",
  statusErrorText: "#fca5a5",
  statusWarningText: "#fbbf24",
  statusSuccessText: "#4ade80",
  statusInfoText: "#7dd3fc",
  gridSurfaceFill: "#090d16",
  gridRingStroke: "rgba(51, 65, 85, 0.45)",
  gridAxisStroke: "rgba(96, 165, 250, 0.28)",
  gridRangeLabelText: "#94a3b8",
  gridRangeLabelBg: "#090d16",
  gridNorthText: "#60a5fa",
  hudCalloutBg: "#090d16",
  hudCalloutPrimaryText: "#f1f5f9",
  hudCalloutSecondaryText: "#cbd5e1",
  hudReticleSelectedStroke: "#f8fafc",
  hudTetherStroke: "#38bdf8",
  hudStaleRingStroke: "#94a3b8",
  missionDraftStroke: "#818cf8",
  missionDraftFill: "rgba(129, 140, 248, 0.14)",
  missionCandidateStroke: "#a78bfa",
  missionCommittedRemainingStroke: "#38bdf8",
  missionCommittedReachedStroke: "#818cf8",
  missionCommittedActiveRingStroke: "#a78bfa",
  pfdUnavailableBg: "#131c2e",
  pfdUnavailableText: "#cbd5e1",
  pfdTapeBg: "#101726",
  pfdTapeBorder: "#243248",
  pfdTapeTickStroke: "#94a3b8",
  pfdTapeText: "#f1f5f9",
  pfdLubberStroke: "#38bdf8",
  pfdStalePillBg: "#101726",
  pfdStaleText: "#fbbf24",
  scopeOuterBg: "#090d16",
  scopeBandBg: "#0b111e",
  scopeBandBorder: "#243248",
  scopeTitleText: "#cbd5e1",
  scopeWaitingText: "#94a3b8",
  scopeAxisText: "#94a3b8",
  scopeGridHairline: "rgba(148, 163, 184, 0.22)",
  scopeSeries: {
    sky: "#38bdf8",
    violet: "#c4b5fd",
    cyan: "#22d3ee",
    blue: "#60a5fa",
    purple: "#d8b4fe",
    indigo: "#a5b4fc",
  },
  sigmaStageBg: "#090d16",
  sigmaLabelText: "#f1f5f9",
  sigmaHoverPillFill: "#0f172a",
  sigmaHoverText: "#f8fafc",
  sigmaDimmedNode: "#334155",
  sigmaDimmedEdge: "#1e293b",
};

const DAYLIGHT_CANVAS_PALETTE: CanvasThemePalette = {
  theme: "daylight",
  surfacePrimary: "#f1f5f9",
  surfaceSecondary: "#ffffff",
  surfaceElevated: "#e8eef5",
  surfaceInset: "#f8fafc",
  borderSubtle: "#94a3b8",
  borderStrong: "#334155",
  textPrimary: "#0f172a",
  textSecondary: "#1e293b",
  textMuted: "#475569",
  statusErrorStroke: "#ef4444",
  statusWarningStroke: "#f59e0b",
  statusSuccessStroke: "#22c55e",
  statusErrorText: "#991b1b",
  statusWarningText: "#92400e",
  statusSuccessText: "#166534",
  statusInfoText: "#075985",
  gridSurfaceFill: "#f1f5f9",
  gridRingStroke: "rgba(71, 85, 105, 0.36)",
  gridAxisStroke: "rgba(29, 78, 216, 0.34)",
  gridRangeLabelText: "#334155",
  gridRangeLabelBg: "#f1f5f9",
  gridNorthText: "#1d4ed8",
  hudCalloutBg: "#ffffff",
  hudCalloutPrimaryText: "#0f172a",
  hudCalloutSecondaryText: "#334155",
  hudReticleSelectedStroke: "#0f172a",
  hudTetherStroke: "#1d4ed8",
  hudStaleRingStroke: "#475569",
  missionDraftStroke: "#4338ca",
  missionDraftFill: "rgba(67, 56, 202, 0.12)",
  missionCandidateStroke: "#6d28d9",
  missionCommittedRemainingStroke: "#0369a1",
  missionCommittedReachedStroke: "#4338ca",
  missionCommittedActiveRingStroke: "#6d28d9",
  pfdUnavailableBg: "#e8eef5",
  pfdUnavailableText: "#1e293b",
  pfdTapeBg: "#ffffff",
  pfdTapeBorder: "#94a3b8",
  pfdTapeTickStroke: "#475569",
  pfdTapeText: "#0f172a",
  pfdLubberStroke: "#1d4ed8",
  pfdStalePillBg: "#ffffff",
  pfdStaleText: "#92400e",
  scopeOuterBg: "#e8eef5",
  scopeBandBg: "#ffffff",
  scopeBandBorder: "#94a3b8",
  scopeTitleText: "#0f172a",
  scopeWaitingText: "#475569",
  scopeAxisText: "#334155",
  scopeGridHairline: "rgba(71, 85, 105, 0.24)",
  scopeSeries: {
    sky: "#0369a1",
    violet: "#6d28d9",
    cyan: "#0e7490",
    blue: "#1d4ed8",
    purple: "#7e22ce",
    indigo: "#4338ca",
  },
  sigmaStageBg: "#f8fafc",
  sigmaLabelText: "#0f172a",
  sigmaHoverPillFill: "#eef2f6",
  sigmaHoverText: "#0f172a",
  sigmaDimmedNode: "#cbd5e1",
  sigmaDimmedEdge: "#cbd5e1",
};

export function resolveCanvasThemePalette(
  theme: UiTheme = "dark",
): CanvasThemePalette {
  return theme === "daylight" ? DAYLIGHT_CANVAS_PALETTE : DARK_CANVAS_PALETTE;
}

function parseHexToRgb(hex: string): readonly [number, number, number] | null {
  const trimmed = hex.trim().replace(/^#/, "");
  if (!/^[0-9a-fA-F]{6}$/.test(trimmed)) {
    return null;
  }
  const n = Number.parseInt(trimmed, 16);
  return [(n >> 16) & 255, (n >> 8) & 255, n & 255];
}

function channelLinearLuminance(c8: number): number {
  const s = Math.max(0, Math.min(255, c8)) / 255;
  return s <= 0.04045 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4);
}

export function computeRelativeLuminanceRgb(
  rgb: readonly [number, number, number],
): number {
  return (
    0.2126 * channelLinearLuminance(rgb[0]) +
    0.7152 * channelLinearLuminance(rgb[1]) +
    0.0722 * channelLinearLuminance(rgb[2])
  );
}

export function computeWcagContrastRatio(
  foregroundHex: string,
  backgroundHex: string,
): number {
  const fg = parseHexToRgb(foregroundHex);
  const bg = parseHexToRgb(backgroundHex);
  if (!fg || !bg) {
    return 0;
  }
  const l1 = computeRelativeLuminanceRgb(fg);
  const l2 = computeRelativeLuminanceRgb(bg);
  return (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
}
