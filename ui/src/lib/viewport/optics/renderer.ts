// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import type { OpticsCrossfadeFrame } from "./crossfade";
import {
  FLIR_RAMP_INDEX,
  OPTICS_FRAGMENT_SHADER_ES300,
  OPTICS_PRESET_INDEX,
  OPTICS_VERTEX_SHADER_ES300,
  clampOpticsContrast,
  clampOpticsGain,
} from "./shaders";

export type OpticsRendererStatus =
  | "idle"
  | "active"
  | "webgl2-unavailable"
  | "shader-error"
  | "tainted-source"
  | "disposed";

export type OpticsSourceElement = HTMLCanvasElement | HTMLVideoElement;

export interface OpticsPixelRect {
  readonly x: number;
  readonly y: number;
  readonly width: number;
  readonly height: number;
}

export interface OpticsCssBox {
  readonly surfaceWidth: number;
  readonly surfaceHeight: number;
  readonly videoLeft: number;
  readonly videoTop: number;
  readonly videoWidth: number;
  readonly videoHeight: number;
}

export interface VideoOpticsLayoutInput {
  readonly canvasWidth: number;
  readonly canvasHeight: number;
  readonly surfaceCssWidth: number;
  readonly surfaceCssHeight: number;
  readonly videoCssLeft: number;
  readonly videoCssTop: number;
  readonly videoCssWidth: number;
  readonly videoCssHeight: number;
  readonly videoIntrinsicWidth: number;
  readonly videoIntrinsicHeight: number;
}

export interface VideoOpticsLayoutResult {
  readonly outerGlRect: OpticsPixelRect;
  readonly contentGlRect: OpticsPixelRect;
  readonly coversFullSurface: boolean;
}

export interface OpticsUniformLocations {
  readonly source: WebGLUniformLocation | null;
  readonly fromPreset: WebGLUniformLocation | null;
  readonly toPreset: WebGLUniformLocation | null;
  readonly fromRamp: WebGLUniformLocation | null;
  readonly toRamp: WebGLUniformLocation | null;
  readonly intensity: WebGLUniformLocation | null;
  readonly contrast: WebGLUniformLocation | null;
  readonly gain: WebGLUniformLocation | null;
  readonly timeSec: WebGLUniformLocation | null;
}

export interface OpticsRenderParams {
  readonly source: OpticsSourceElement | null;
  readonly backdropSource?: HTMLCanvasElement | null;
  readonly videoBox?: OpticsCssBox | null;
  readonly frame: OpticsCrossfadeFrame;
  readonly contrast: number;
  readonly gain: number;
  readonly timeSec: number;
}

export interface OpticsSurfaceRendererOptions {
  readonly createContext?: (
    canvas: HTMLCanvasElement,
  ) => WebGL2RenderingContext | null;
}

const GL_SCISSOR_TEST_CONST = 0x0c11;
const GL_COLOR_BUFFER_BIT_CONST = 0x00004000;

function isVideoElement(
  source: OpticsSourceElement | null | undefined,
): source is HTMLVideoElement {
  return Boolean(source && "videoWidth" in source);
}

function isSourceReady(
  source: OpticsSourceElement | null | undefined,
): source is OpticsSourceElement {
  if (!source) {
    return false;
  }
  if (isVideoElement(source)) {
    return (
      source.readyState >= 2 && source.videoWidth > 0 && source.videoHeight > 0
    );
  }
  return source.width > 0 && source.height > 0;
}

function toBottomLeftGlRect(
  cssLeft: number,
  cssTop: number,
  cssWidth: number,
  cssHeight: number,
  scaleX: number,
  scaleY: number,
  canvasW: number,
  canvasH: number,
): OpticsPixelRect {
  const x0 = Math.max(0, Math.min(canvasW, Math.round(cssLeft * scaleX)));
  const x1 = Math.max(
    x0,
    Math.min(canvasW, Math.round((cssLeft + cssWidth) * scaleX)),
  );
  const topPx = Math.max(0, Math.min(canvasH, Math.round(cssTop * scaleY)));
  const botPx = Math.max(
    topPx,
    Math.min(canvasH, Math.round((cssTop + cssHeight) * scaleY)),
  );
  return {
    x: x0,
    y: canvasH - botPx,
    width: x1 - x0,
    height: botPx - topPx,
  };
}

/**
 * Computes WebGL bottom-left outer scissor and aspect-ratio-fitted (`object-fit: contain`)
 * content viewport rectangles in device pixels for a `<video>` mounted inside `.viewport-surface`.
 */
export function computeVideoOpticsLayout(
  input: VideoOpticsLayoutInput,
): VideoOpticsLayoutResult {
  const cw = Math.max(1, Math.round(input.canvasWidth));
  const ch = Math.max(1, Math.round(input.canvasHeight));
  const sw = input.surfaceCssWidth > 0 ? input.surfaceCssWidth : cw;
  const sh = input.surfaceCssHeight > 0 ? input.surfaceCssHeight : ch;
  const scaleX = cw / sw;
  const scaleY = ch / sh;

  const hasExplicitBox = input.videoCssWidth > 0 && input.videoCssHeight > 0;
  const rawLeft = hasExplicitBox ? input.videoCssLeft : 0;
  const rawTop = hasExplicitBox ? input.videoCssTop : 0;
  const rawRight = hasExplicitBox
    ? input.videoCssLeft + input.videoCssWidth
    : sw;
  const rawBottom = hasExplicitBox
    ? input.videoCssTop + input.videoCssHeight
    : sh;

  const clampedLeft = Math.max(0, Math.min(sw, rawLeft));
  const clampedRight = Math.max(clampedLeft, Math.min(sw, rawRight));
  const clampedTop = Math.max(0, Math.min(sh, rawTop));
  const clampedBottom = Math.max(clampedTop, Math.min(sh, rawBottom));
  const boxW = clampedRight - clampedLeft;
  const boxH = clampedBottom - clampedTop;

  const vw = Math.max(1, input.videoIntrinsicWidth);
  const vh = Math.max(1, input.videoIntrinsicHeight);
  const fitScale = boxW > 0 && boxH > 0 ? Math.min(boxW / vw, boxH / vh) : 0;
  const contentW = vw * fitScale;
  const contentH = vh * fitScale;
  const contentLeft = clampedLeft + (boxW - contentW) * 0.5;
  const contentTop = clampedTop + (boxH - contentH) * 0.5;

  const outerGlRect = toBottomLeftGlRect(
    clampedLeft,
    clampedTop,
    boxW,
    boxH,
    scaleX,
    scaleY,
    cw,
    ch,
  );
  const contentGlRect = toBottomLeftGlRect(
    contentLeft,
    contentTop,
    contentW,
    contentH,
    scaleX,
    scaleY,
    cw,
    ch,
  );
  const coversFullSurface =
    outerGlRect.x <= 1 &&
    outerGlRect.y <= 1 &&
    outerGlRect.width >= cw - 2 &&
    outerGlRect.height >= ch - 2;

  return {
    outerGlRect,
    contentGlRect,
    coversFullSurface,
  };
}

function defaultCreateWebGL2Context(
  canvas: HTMLCanvasElement,
): WebGL2RenderingContext | null {
  if (typeof navigator !== "undefined" && /jsdom/i.test(navigator.userAgent)) {
    return null;
  }
  try {
    return canvas.getContext("webgl2", {
      alpha: true,
      antialias: false,
      depth: false,
      stencil: false,
      preserveDrawingBuffer: true,
    });
  } catch {
    return null;
  }
}

/**
 * Lazy standalone WebGL2 post-process blit renderer mounted strictly inside
 * `.viewport-surface` beneath `.safety-hud-canvas`.
 * Allocates zero WebGL2 resources while idle in `normal` mode, preserves `<video>`
 * CSS layout boxes and native `videoWidth / videoHeight` aspect-ratio letterboxing
 * (retaining an inset backdrop pass for uncovered map pixels), falls back to
 * unfiltered playable video when `texImage2D` throws `SecurityError`, degrades
 * safely when WebGL2 is unavailable, and releases all GL resources on dispose().
 */
export class OpticsSurfaceRenderer {
  private readonly canvas: HTMLCanvasElement;
  private readonly createContext: (
    canvas: HTMLCanvasElement,
  ) => WebGL2RenderingContext | null;

  private gl: WebGL2RenderingContext | null = null;
  private program: WebGLProgram | null = null;
  private vertexShader: WebGLShader | null = null;
  private fragmentShader: WebGLShader | null = null;
  private texture: WebGLTexture | null = null;
  private vao: WebGLVertexArrayObject | null = null;
  private uniforms: OpticsUniformLocations | null = null;
  private initAttempted = false;
  private status: OpticsRendererStatus = "idle";

  constructor(
    canvas: HTMLCanvasElement,
    options: OpticsSurfaceRendererOptions = {},
  ) {
    this.canvas = canvas;
    this.createContext = options.createContext ?? defaultCreateWebGL2Context;
  }

  getStatus(): OpticsRendererStatus {
    return this.status;
  }

  hasAllocatedContext(): boolean {
    return this.gl !== null;
  }

  private ensureInitialized(): boolean {
    if (this.status === "disposed") {
      return false;
    }
    if (this.gl !== null && this.program !== null && this.texture !== null) {
      return true;
    }
    if (this.initAttempted) {
      return false;
    }
    this.initAttempted = true;

    const gl = this.createContext(this.canvas);
    if (!gl) {
      this.status = "webgl2-unavailable";
      return false;
    }

    const vs = this.compileShader(
      gl,
      gl.VERTEX_SHADER,
      OPTICS_VERTEX_SHADER_ES300,
    );
    const fs = this.compileShader(
      gl,
      gl.FRAGMENT_SHADER,
      OPTICS_FRAGMENT_SHADER_ES300,
    );
    if (!vs || !fs) {
      if (vs) gl.deleteShader(vs);
      if (fs) gl.deleteShader(fs);
      this.status = "shader-error";
      return false;
    }

    const program = gl.createProgram();
    if (!program) {
      gl.deleteShader(vs);
      gl.deleteShader(fs);
      this.status = "shader-error";
      return false;
    }
    gl.attachShader(program, vs);
    gl.attachShader(program, fs);
    gl.linkProgram(program);
    if (!gl.getProgramParameter(program, gl.LINK_STATUS)) {
      gl.deleteProgram(program);
      gl.deleteShader(vs);
      gl.deleteShader(fs);
      this.status = "shader-error";
      return false;
    }

    const texture = gl.createTexture();
    const vao = gl.createVertexArray();
    if (!texture || !vao) {
      if (texture) gl.deleteTexture(texture);
      if (vao) gl.deleteVertexArray(vao);
      gl.deleteProgram(program);
      gl.deleteShader(vs);
      gl.deleteShader(fs);
      this.status = "shader-error";
      return false;
    }

    gl.bindTexture(gl.TEXTURE_2D, texture);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_S, gl.CLAMP_TO_EDGE);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_T, gl.CLAMP_TO_EDGE);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, gl.LINEAR);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MAG_FILTER, gl.LINEAR);
    gl.bindTexture(gl.TEXTURE_2D, null);

    this.gl = gl;
    this.vertexShader = vs;
    this.fragmentShader = fs;
    this.program = program;
    this.texture = texture;
    this.vao = vao;
    this.uniforms = {
      source: gl.getUniformLocation(program, "u_source"),
      fromPreset: gl.getUniformLocation(program, "u_fromPreset"),
      toPreset: gl.getUniformLocation(program, "u_toPreset"),
      fromRamp: gl.getUniformLocation(program, "u_fromRamp"),
      toRamp: gl.getUniformLocation(program, "u_toRamp"),
      intensity: gl.getUniformLocation(program, "u_intensity"),
      contrast: gl.getUniformLocation(program, "u_contrast"),
      gain: gl.getUniformLocation(program, "u_gain"),
      timeSec: gl.getUniformLocation(program, "u_timeSec"),
    };
    return true;
  }

  private compileShader(
    gl: WebGL2RenderingContext,
    type: number,
    source: string,
  ): WebGLShader | null {
    const shader = gl.createShader(type);
    if (!shader) {
      return null;
    }
    gl.shaderSource(shader, source);
    gl.compileShader(shader);
    if (!gl.getShaderParameter(shader, gl.COMPILE_STATUS)) {
      gl.deleteShader(shader);
      return null;
    }
    return shader;
  }

  private bindUniforms(
    gl: WebGL2RenderingContext,
    program: WebGLProgram,
    vao: WebGLVertexArrayObject,
    uniforms: OpticsUniformLocations,
    params: OpticsRenderParams,
  ): void {
    gl.useProgram(program);
    gl.bindVertexArray(vao);
    gl.uniform1i(uniforms.source, 0);
    gl.uniform1i(
      uniforms.fromPreset,
      OPTICS_PRESET_INDEX[params.frame.fromPreset],
    );
    gl.uniform1i(uniforms.toPreset, OPTICS_PRESET_INDEX[params.frame.toPreset]);
    gl.uniform1i(uniforms.fromRamp, FLIR_RAMP_INDEX[params.frame.fromRamp]);
    gl.uniform1i(uniforms.toRamp, FLIR_RAMP_INDEX[params.frame.toRamp]);
    gl.uniform1f(uniforms.intensity, params.frame.intensity);
    gl.uniform1f(uniforms.contrast, clampOpticsContrast(params.contrast));
    gl.uniform1f(uniforms.gain, clampOpticsGain(params.gain));
    gl.uniform1f(uniforms.timeSec, params.timeSec);
  }

  render(params: OpticsRenderParams): boolean {
    if (this.status === "disposed") {
      return false;
    }
    if (!params.frame.active) {
      if (this.status === "active" || this.status === "tainted-source") {
        this.status = "idle";
      }
      return false;
    }
    const primaryReady = isSourceReady(params.source);
    const backdropReady = isSourceReady(params.backdropSource ?? null);
    if (!primaryReady && !backdropReady) {
      return false;
    }
    if (!this.ensureInitialized()) {
      return false;
    }
    const gl = this.gl;
    const program = this.program;
    const texture = this.texture;
    const vao = this.vao;
    const uniforms = this.uniforms;
    if (!gl || !program || !texture || !vao || !uniforms) {
      return false;
    }

    const width = Math.max(1, this.canvas.width);
    const height = Math.max(1, this.canvas.height);
    const scissorCap = gl.SCISSOR_TEST ?? GL_SCISSOR_TEST_CONST;
    const colorBit = gl.COLOR_BUFFER_BIT ?? GL_COLOR_BUFFER_BIT_CONST;

    // Canvas-only path (MapLibre or NedGrid surface without playable <video>).
    if (!primaryReady || !isVideoElement(params.source)) {
      const canvasSource = primaryReady
        ? params.source
        : params.backdropSource!;
      gl.disable?.(scissorCap);
      gl.viewport(0, 0, width, height);
      gl.activeTexture(gl.TEXTURE0);
      gl.bindTexture(gl.TEXTURE_2D, texture);
      try {
        gl.texImage2D(
          gl.TEXTURE_2D,
          0,
          gl.RGBA,
          gl.RGBA,
          gl.UNSIGNED_BYTE,
          canvasSource,
        );
      } catch {
        gl.bindTexture(gl.TEXTURE_2D, null);
        this.status = "tainted-source";
        return false;
      }
      this.bindUniforms(gl, program, vao, uniforms, params);
      gl.drawArrays(gl.TRIANGLES, 0, 3);
      gl.bindVertexArray(null);
      gl.bindTexture(gl.TEXTURE_2D, null);
      this.status = "active";
      return true;
    }

    // Playable <video> path: compute CSS outer box + intrinsic aspect-ratio content box.
    const videoEl = params.source;
    const layout = computeVideoOpticsLayout({
      canvasWidth: width,
      canvasHeight: height,
      surfaceCssWidth: params.videoBox?.surfaceWidth ?? width,
      surfaceCssHeight: params.videoBox?.surfaceHeight ?? height,
      videoCssLeft: params.videoBox?.videoLeft ?? 0,
      videoCssTop: params.videoBox?.videoTop ?? 0,
      videoCssWidth: params.videoBox?.videoWidth ?? 0,
      videoCssHeight: params.videoBox?.videoHeight ?? 0,
      videoIntrinsicWidth: videoEl.videoWidth,
      videoIntrinsicHeight: videoEl.videoHeight,
    });

    this.bindUniforms(gl, program, vao, uniforms, params);
    gl.activeTexture(gl.TEXTURE0);
    gl.bindTexture(gl.TEXTURE_2D, texture);

    // Pass 1: Retain inset backdrop pass when <video> does not cover the full surface.
    let renderedBackdrop = false;
    gl.disable?.(scissorCap);
    if (!layout.coversFullSurface && backdropReady && params.backdropSource) {
      gl.viewport(0, 0, width, height);
      try {
        gl.texImage2D(
          gl.TEXTURE_2D,
          0,
          gl.RGBA,
          gl.RGBA,
          gl.UNSIGNED_BYTE,
          params.backdropSource,
        );
        gl.drawArrays(gl.TRIANGLES, 0, 3);
        renderedBackdrop = true;
      } catch {
        gl.clearColor?.(0, 0, 0, 0);
        gl.clear?.(colorBit);
      }
    } else if (!layout.coversFullSurface) {
      gl.clearColor?.(0, 0, 0, 0);
      gl.clear?.(colorBit);
    }

    const outer = layout.outerGlRect;
    const content = layout.contentGlRect;
    if (outer.width <= 0 || outer.height <= 0) {
      gl.bindVertexArray(null);
      gl.bindTexture(gl.TEXTURE_2D, null);
      this.status = renderedBackdrop ? "active" : "idle";
      return renderedBackdrop;
    }

    // Pass 2: Scissor the <video> outer box to opaque letterbox matte (#05080f)
    // and blit the optics-filtered <video> into its exact aspect-ratio content viewport.
    try {
      gl.texImage2D(
        gl.TEXTURE_2D,
        0,
        gl.RGBA,
        gl.RGBA,
        gl.UNSIGNED_BYTE,
        videoEl,
      );
    } catch {
      // Playable media texture-upload failure (SecurityError): fall back to unfiltered video.
      if (renderedBackdrop) {
        gl.enable?.(scissorCap);
        gl.scissor?.(outer.x, outer.y, outer.width, outer.height);
        gl.clearColor?.(0, 0, 0, 0);
        gl.clear?.(colorBit);
        gl.disable?.(scissorCap);
      } else {
        gl.disable?.(scissorCap);
        gl.clearColor?.(0, 0, 0, 0);
        gl.clear?.(colorBit);
      }
      gl.bindVertexArray(null);
      gl.bindTexture(gl.TEXTURE_2D, null);
      this.status = "tainted-source";
      return renderedBackdrop;
    }

    gl.enable?.(scissorCap);
    gl.scissor?.(outer.x, outer.y, outer.width, outer.height);
    gl.clearColor?.(0.02, 0.031, 0.059, 1);
    gl.clear?.(colorBit);

    if (content.width > 0 && content.height > 0) {
      gl.scissor?.(content.x, content.y, content.width, content.height);
      gl.viewport(content.x, content.y, content.width, content.height);
      gl.drawArrays(gl.TRIANGLES, 0, 3);
    }
    gl.disable?.(scissorCap);
    gl.bindVertexArray(null);
    gl.bindTexture(gl.TEXTURE_2D, null);

    this.status = "active";
    return true;
  }

  dispose(): void {
    if (this.status === "disposed") {
      return;
    }
    const gl = this.gl;
    if (gl) {
      try {
        if (this.texture) gl.deleteTexture(this.texture);
        if (this.vao) gl.deleteVertexArray(this.vao);
        if (this.program) gl.deleteProgram(this.program);
        if (this.vertexShader) gl.deleteShader(this.vertexShader);
        if (this.fragmentShader) gl.deleteShader(this.fragmentShader);
        gl.getExtension?.("WEBGL_lose_context")?.loseContext();
      } catch {
        // Ignore teardown errors on already-lost WebGL contexts.
      }
    }
    this.gl = null;
    this.program = null;
    this.vertexShader = null;
    this.fragmentShader = null;
    this.texture = null;
    this.vao = null;
    this.uniforms = null;
    this.status = "disposed";
  }
}
