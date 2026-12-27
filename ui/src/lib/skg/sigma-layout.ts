// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Complete 360 Studio
// Copyright (c) 2026 boxbotix
//
// Provenance: Adapted from ForceAtlas2 Web Worker lifecycle controller in
// C360Studio/semstreams-ui src/lib/utils/sigma-layout.ts
// @ 3814b3d59dab7136011429cad99a8148aeceb0cc (MIT).

import type { MultiDirectedGraph } from "graphology";
import forceAtlas2 from "graphology-layout-forceatlas2";
import FA2Layout from "graphology-layout-forceatlas2/worker";

export const DEFAULT_FA2_AUTO_STOP_MS = 3_000;
export const DEFAULT_SIGMA_ZOOM_FACTOR = 1.5;

export interface LayoutStartOptions {
  readonly reducedMotion?: boolean;
}

export interface SigmaCameraStateLike {
  readonly x: number;
  readonly y: number;
  readonly angle: number;
  readonly ratio: number;
}

export interface SigmaCameraAnimateOptionsLike {
  readonly duration?: number;
  readonly easing?: string | ((t: number) => number);
}

export interface SigmaCameraLike {
  enabledRotation?: boolean;
  getState(): SigmaCameraStateLike;
  getBoundedRatio(ratio: number): number;
  validateState?(
    state: Partial<SigmaCameraStateLike>,
  ): Partial<SigmaCameraStateLike>;
  setState(state: Partial<SigmaCameraStateLike>): unknown;
  isAnimated?(): boolean;
  animate(
    state: Partial<SigmaCameraStateLike>,
    opts?: SigmaCameraAnimateOptionsLike,
    callback?: () => void,
  ): Promise<void> | void;
  animatedZoom?(
    factorOrOptions?:
      number | (SigmaCameraAnimateOptionsLike & { factor?: number }),
  ): Promise<void>;
  animatedUnzoom?(
    factorOrOptions?:
      number | (SigmaCameraAnimateOptionsLike & { factor?: number }),
  ): Promise<void>;
  animatedReset?(options?: SigmaCameraAnimateOptionsLike): Promise<void>;
}

export interface SigmaCameraMotionController {
  syncReducedMotion(reduced: boolean): void;
  dispose(): void;
}

function isJsdomEnvironment(): boolean {
  return typeof navigator !== "undefined" && /jsdom/i.test(navigator.userAgent);
}

export function isSigmaContainerMeasurable(
  container: HTMLElement | null | undefined,
): boolean {
  if (!container) {
    return false;
  }
  if (container.closest("[hidden]") !== null) {
    return false;
  }
  if (isJsdomEnvironment()) {
    return true;
  }
  const rect = container.getBoundingClientRect?.();
  const width = container.clientWidth || rect?.width || 0;
  const height = container.clientHeight || rect?.height || 0;
  return width > 0 && height > 0;
}

function sanitizeDirectCameraTarget(
  camera: SigmaCameraLike,
  rawState: Partial<SigmaCameraStateLike>,
): Partial<SigmaCameraStateLike> {
  const validated =
    typeof camera.validateState === "function"
      ? camera.validateState(rawState)
      : rawState;
  const next: {
    x?: number;
    y?: number;
    ratio?: number;
    angle?: number;
  } = {};
  if (typeof validated.x === "number" && Number.isFinite(validated.x)) {
    next.x = validated.x;
  }
  if (typeof validated.y === "number" && Number.isFinite(validated.y)) {
    next.y = validated.y;
  }
  if (typeof validated.ratio === "number" && Number.isFinite(validated.ratio)) {
    next.ratio = camera.getBoundedRatio(validated.ratio);
  }
  if (
    camera.enabledRotation !== false &&
    typeof validated.angle === "number" &&
    Number.isFinite(validated.angle)
  ) {
    next.angle = validated.angle;
  }
  return next;
}

function cancelInFlightSigmaCameraAnimation(camera: SigmaCameraLike): void {
  const internal = camera as unknown as {
    nextFrame?: number | null;
    animationCallback?: (() => void) | undefined;
  };
  if (internal.nextFrame !== null && internal.nextFrame !== undefined) {
    if (typeof cancelAnimationFrame === "function") {
      cancelAnimationFrame(internal.nextFrame);
    }
    internal.nextFrame = null;
  }
  if (typeof internal.animationCallback === "function") {
    const cb = internal.animationCallback;
    internal.animationCallback = undefined;
    cb();
  }
}

export function installSigmaCameraMotionPolicy(
  camera: SigmaCameraLike | null | undefined,
  getReducedMotion: () => boolean,
): SigmaCameraMotionController | null {
  if (!camera || typeof camera.animate !== "function") {
    return null;
  }
  const originalAnimate = camera.animate.bind(camera);
  let pendingTarget: Partial<SigmaCameraStateLike> | null = null;

  const snapDirectly = (
    target: Partial<SigmaCameraStateLike>,
    callback?: () => void,
  ): Promise<void> | void => {
    pendingTarget = null;
    cancelInFlightSigmaCameraAnimation(camera);
    const clean = sanitizeDirectCameraTarget(camera, target);
    camera.setState(clean);
    if (typeof callback === "function") {
      callback();
      return;
    }
    return Promise.resolve();
  };

  camera.animate = (
    state: Partial<SigmaCameraStateLike>,
    opts?: SigmaCameraAnimateOptionsLike,
    callback?: () => void,
  ): Promise<void> | void => {
    const duration = opts?.duration;
    if (
      getReducedMotion() ||
      (typeof duration === "number" &&
        (!Number.isFinite(duration) || duration <= 0))
    ) {
      return snapDirectly(state, callback);
    }
    pendingTarget = state;
    if (typeof callback === "function") {
      return originalAnimate(state, opts, () => {
        if (pendingTarget === state) {
          pendingTarget = null;
        }
        callback();
      });
    }
    return Promise.resolve(originalAnimate(state, opts)).finally(() => {
      if (pendingTarget === state) {
        pendingTarget = null;
      }
    });
  };

  return {
    syncReducedMotion(reduced: boolean): void {
      if (!reduced) {
        return;
      }
      if (pendingTarget !== null || camera.isAnimated?.()) {
        const target = pendingTarget ?? camera.getState();
        pendingTarget = null;
        cancelInFlightSigmaCameraAnimation(camera);
        camera.setState(sanitizeDirectCameraTarget(camera, target));
      }
    },
    dispose(): void {
      pendingTarget = null;
      cancelInFlightSigmaCameraAnimation(camera);
      camera.animate = originalAnimate;
    },
  };
}

export function zoomInSigmaCamera(
  camera: SigmaCameraLike | null | undefined,
  reducedMotion: boolean,
  durationMs = 150,
  factor = DEFAULT_SIGMA_ZOOM_FACTOR,
): void {
  if (!camera) {
    return;
  }
  const nextRatio = camera.getBoundedRatio(camera.getState().ratio / factor);
  if (reducedMotion || durationMs <= 0) {
    cancelInFlightSigmaCameraAnimation(camera);
    camera.setState({ ratio: nextRatio });
    return;
  }
  if (typeof camera.animatedZoom === "function") {
    void camera.animatedZoom({ factor, duration: durationMs });
    return;
  }
  void camera.animate({ ratio: nextRatio }, { duration: durationMs });
}

export function zoomOutSigmaCamera(
  camera: SigmaCameraLike | null | undefined,
  reducedMotion: boolean,
  durationMs = 150,
  factor = DEFAULT_SIGMA_ZOOM_FACTOR,
): void {
  if (!camera) {
    return;
  }
  const nextRatio = camera.getBoundedRatio(camera.getState().ratio * factor);
  if (reducedMotion || durationMs <= 0) {
    cancelInFlightSigmaCameraAnimation(camera);
    camera.setState({ ratio: nextRatio });
    return;
  }
  if (typeof camera.animatedUnzoom === "function") {
    void camera.animatedUnzoom({ factor, duration: durationMs });
    return;
  }
  void camera.animate({ ratio: nextRatio }, { duration: durationMs });
}

export function resetSigmaCamera(
  camera: SigmaCameraLike | null | undefined,
  reducedMotion: boolean,
  durationMs = 180,
): void {
  if (!camera) {
    return;
  }
  const resetState: Partial<SigmaCameraStateLike> = {
    x: 0.5,
    y: 0.5,
    ratio: 1,
    ...(camera.enabledRotation !== false ? { angle: 0 } : {}),
  };
  if (reducedMotion || durationMs <= 0) {
    cancelInFlightSigmaCameraAnimation(camera);
    camera.setState(sanitizeDirectCameraTarget(camera, resetState));
    return;
  }
  if (typeof camera.animatedReset === "function") {
    void camera.animatedReset({ duration: durationMs });
    return;
  }
  void camera.animate(resetState, { duration: durationMs });
}

export class LayoutController {
  private supervisor: FA2Layout | null = null;
  private autoStopTimer: ReturnType<typeof setTimeout> | null = null;
  private readonly onRunningChange?: (running: boolean) => void;

  constructor(onRunningChange?: (running: boolean) => void) {
    this.onRunningChange = onRunningChange;
  }

  start(
    graph: MultiDirectedGraph,
    durationMs = DEFAULT_FA2_AUTO_STOP_MS,
    options?: LayoutStartOptions,
  ): boolean {
    this.stop();
    if (options?.reducedMotion) {
      return false;
    }
    if (graph.order < 2 || graph.size === 0) {
      return false;
    }
    if (typeof Worker === "undefined") {
      return false;
    }
    try {
      const inferred = forceAtlas2.inferSettings(graph);
      this.supervisor = new FA2Layout(graph, {
        settings: {
          ...inferred,
          gravity: inferred.gravity ?? 1,
          slowDown: 4,
        },
      });
      this.supervisor.start();
      this.onRunningChange?.(true);
      this.autoStopTimer = setTimeout(() => {
        this.stop();
      }, durationMs);
      return true;
    } catch {
      this.stop();
      return false;
    }
  }

  stop(): void {
    if (this.autoStopTimer !== null) {
      clearTimeout(this.autoStopTimer);
      this.autoStopTimer = null;
    }
    if (this.supervisor) {
      try {
        this.supervisor.stop();
        this.supervisor.kill();
      } catch {
        // Ignore worker teardown errors during unmount/headless execution.
      }
      this.supervisor = null;
      this.onRunningChange?.(false);
    }
  }
}
