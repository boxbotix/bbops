// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { isFiniteNumber } from "../../uxs";
import {
  type FlirRamp,
  OPTICS_CROSSFADE_DURATION_MS,
  type OpticsPreset,
} from "./shaders";

export interface OpticsCrossfadeFrame {
  /** True while transitioning or settled on any non-normal optics preset. */
  readonly active: boolean;
  /** True while the 500 ms intensity cross-fade is still in progress. */
  readonly transitioning: boolean;
  readonly fromPreset: OpticsPreset;
  readonly fromRamp: FlirRamp;
  readonly toPreset: OpticsPreset;
  readonly toRamp: FlirRamp;
  /** Smoothstepped cross-fade mix factor in [0, 1]. */
  readonly intensity: number;
  /** Underlying linear transition progress in [0, 1]. */
  readonly linearProgress: number;
}

export interface OpticsCrossfadeMachineOptions {
  readonly initialPreset?: OpticsPreset;
  readonly initialRamp?: FlirRamp;
  readonly durationMs?: number;
}

export interface OpticsCrossfadeStepOptions {
  readonly reducedMotion?: boolean;
}

function smoothstep01(t: number): number {
  const c = Math.max(0, Math.min(1, t));
  return c * c * (3 - 2 * c);
}

function sameOpticsMode(
  presetA: OpticsPreset,
  rampA: FlirRamp,
  presetB: OpticsPreset,
  rampB: FlirRamp,
): boolean {
  if (presetA !== presetB) {
    return false;
  }
  if (presetA === "flir") {
    return rampA === rampB;
  }
  return true;
}

/**
 * Deterministic 500 ms intensity cross-fade state machine driven by monotonic
 * requestAnimationFrame timestamps. Reverses cleanly on mid-fade retargeting
 * back to the prior mode and sets `active: false` once settled on `normal` so
 * idle optics-canvas WebGL2 blits stop completely.
 */
export class OpticsCrossfadeMachine {
  private readonly durationMs: number;
  private fromPreset: OpticsPreset;
  private fromRamp: FlirRamp;
  private toPreset: OpticsPreset;
  private toRamp: FlirRamp;
  private startMs: number;
  private startProgress: number;
  private settled: boolean;

  constructor(options: OpticsCrossfadeMachineOptions = {}) {
    this.durationMs =
      isFiniteNumber(options.durationMs) && options.durationMs > 0
        ? options.durationMs
        : OPTICS_CROSSFADE_DURATION_MS;
    const initPreset = options.initialPreset ?? "normal";
    const initRamp = options.initialRamp ?? "white-hot";
    this.fromPreset = initPreset;
    this.fromRamp = initRamp;
    this.toPreset = initPreset;
    this.toRamp = initRamp;
    this.startMs = 0;
    this.startProgress = 1;
    this.settled = true;
  }

  private computeLinearProgress(nowMs: number): number {
    if (this.settled) {
      return 1;
    }
    const elapsed = Math.max(0, nowMs - this.startMs);
    return Math.min(1, this.startProgress + elapsed / this.durationMs);
  }

  setTarget(
    preset: OpticsPreset,
    ramp: FlirRamp,
    nowMs: number,
    options?: OpticsCrossfadeStepOptions,
  ): void {
    const safeNow = isFiniteNumber(nowMs) ? nowMs : this.startMs;
    if (options?.reducedMotion) {
      this.fromPreset = preset;
      this.fromRamp = ramp;
      this.toPreset = preset;
      this.toRamp = ramp;
      this.startMs = safeNow;
      this.startProgress = 1;
      this.settled = true;
      return;
    }
    if (sameOpticsMode(this.toPreset, this.toRamp, preset, ramp)) {
      return;
    }

    const currentProgress = this.computeLinearProgress(safeNow);
    if (currentProgress >= 1) {
      this.fromPreset = this.toPreset;
      this.fromRamp = this.toRamp;
      this.toPreset = preset;
      this.toRamp = ramp;
      this.startMs = safeNow;
      this.startProgress = 0;
      this.settled = false;
      return;
    }

    if (sameOpticsMode(this.fromPreset, this.fromRamp, preset, ramp)) {
      // Mid-fade return to prior preset: reverse from remaining progress without jumping.
      const prevToPreset = this.toPreset;
      const prevToRamp = this.toRamp;
      this.fromPreset = prevToPreset;
      this.fromRamp = prevToRamp;
      this.toPreset = preset;
      this.toRamp = ramp;
      this.startMs = safeNow;
      this.startProgress = Math.max(0, Math.min(1, 1 - currentProgress));
      this.settled = this.startProgress >= 1;
      return;
    }

    // Mid-fade jump to a third mode: anchor `from` at the closer mode and fade cleanly.
    if (currentProgress >= 0.5) {
      this.fromPreset = this.toPreset;
      this.fromRamp = this.toRamp;
    }
    this.toPreset = preset;
    this.toRamp = ramp;
    this.startMs = safeNow;
    this.startProgress = 0;
    this.settled = false;
  }

  step(
    nowMs: number,
    options?: OpticsCrossfadeStepOptions,
  ): OpticsCrossfadeFrame {
    const safeNow = isFiniteNumber(nowMs) ? nowMs : this.startMs;
    if (options?.reducedMotion) {
      this.settled = true;
      this.fromPreset = this.toPreset;
      this.fromRamp = this.toRamp;
      this.startProgress = 1;
      return {
        active: this.toPreset !== "normal",
        transitioning: false,
        fromPreset: this.toPreset,
        fromRamp: this.toRamp,
        toPreset: this.toPreset,
        toRamp: this.toRamp,
        intensity: 1,
        linearProgress: 1,
      };
    }
    const linearProgress = this.computeLinearProgress(safeNow);
    if (linearProgress >= 1 && !this.settled) {
      this.settled = true;
      this.fromPreset = this.toPreset;
      this.fromRamp = this.toRamp;
      this.startProgress = 1;
    }

    const transitioning = !this.settled;
    const intensity = transitioning ? smoothstep01(linearProgress) : 1;
    const active = transitioning || this.toPreset !== "normal";

    return {
      active,
      transitioning,
      fromPreset: this.fromPreset,
      fromRamp: this.fromRamp,
      toPreset: this.toPreset,
      toRamp: this.toRamp,
      intensity,
      linearProgress,
    };
  }
}
