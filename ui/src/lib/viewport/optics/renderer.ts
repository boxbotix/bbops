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

function isSourceReady(source: OpticsSourceElement | null): boolean {
  if (!source) {
    return false;
  }
  if ("videoWidth" in source) {
    return (
      source.readyState >= 2 && source.videoWidth > 0 && source.videoHeight > 0
    );
  }
  return source.width > 0 && source.height > 0;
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
 * Allocates zero WebGL2 resources while idle in `normal` mode, catches tainted
 * cross-origin `<video>` SecurityError faults cleanly, degrades safely when
 * WebGL2 is unavailable, and releases all GL resources on dispose().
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
    if (!isSourceReady(params.source)) {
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
    if (!gl || !program || !texture || !vao || !uniforms || !params.source) {
      return false;
    }

    const width = Math.max(1, this.canvas.width);
    const height = Math.max(1, this.canvas.height);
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
        params.source,
      );
    } catch {
      // Cross-origin tainted <video>/<canvas> throws SecurityError: degrade cleanly.
      gl.bindTexture(gl.TEXTURE_2D, null);
      this.status = "tainted-source";
      return false;
    }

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

    gl.drawArrays(gl.TRIANGLES, 0, 3);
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
