// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import {
  type CopEntityState,
  type VehicleEntityState,
  isVehicleEntity,
} from "$lib/stores/skg.svelte";
import {
  isRecord,
  isValidVehicleSysId,
  parseVehicleKey,
  resolveVehicleKey,
} from "$lib/uxs";

export const DEFAULT_VIDEO_STREAMS_URL = "/video/streams";
export const WHEP_ICE_GATHER_SETTLE_MS = 250;
export const WHEP_NEGOTIATION_TIMEOUT_MS = 10_000;

export const VIDEO_STREAM_STATUSES = [
  "live",
  "connecting",
  "paused",
  "unavailable",
] as const;
export type VideoStreamStatus = (typeof VIDEO_STREAM_STATUSES)[number];

export function attachVideoStream(
  node: HTMLVideoElement,
  stream: MediaStream | null,
): { update(next: MediaStream | null): void; destroy(): void } {
  function apply(target: MediaStream | null): void {
    node.muted = true;
    node.playsInline = true;
    if (node.srcObject !== target) {
      node.srcObject = target;
    }
    if (target !== null && typeof node.play === "function") {
      const isUnmockedJsdom =
        typeof navigator !== "undefined" &&
        /jsdom/i.test(navigator.userAgent) &&
        !("mock" in node.play);
      if (!isUnmockedJsdom) {
        try {
          void node.play()?.catch(() => undefined);
        } catch {
          // Ignore synchronous autoplay rejections.
        }
      }
    }
  }
  apply(stream);
  return {
    update(next: MediaStream | null): void {
      apply(next);
    },
    destroy(): void {
      if (node.srcObject !== null) {
        node.srcObject = null;
      }
    },
  };
}

export interface VideoStreamDescriptor {
  readonly id: string;
  readonly name?: string;
  readonly vehicle_key: string;
  readonly sysid: number;
  readonly has_endpoint: boolean;
  readonly protocol: "whep";
  readonly media_type: "video";
  readonly whep_url: string;
  readonly origin: string;
}

export interface VideoStreamStoreOptions {
  readonly streamsUrl?: string;
}

export interface VideoStreamStore {
  readonly status: VideoStreamStatus;
  readonly mediaStream: MediaStream | null;
  readonly hasConfiguredStream: boolean;
  pause(): void;
  resume(): void;
  setSurfaceActive(active: boolean): void;
  reconcileSelection(
    selectedEntity: CopEntityState | null,
    vehicles: readonly VehicleEntityState[],
    extraDistinctKeysForSysId?:
      ReadonlySet<string> | ((sysid: number) => ReadonlySet<string>),
  ): void;
  dispose(): void;
}

function hasPrintableAsciiNoWhitespace(raw: string): boolean {
  if (raw.length === 0) {
    return false;
  }
  for (let i = 0; i < raw.length; i += 1) {
    const code = raw.charCodeAt(i);
    if (code <= 0x20 || code >= 0x7f) {
      return false;
    }
  }
  return true;
}

function parseValidatedEndpointUrl(
  rawUrl: unknown,
  rawOrigin: unknown,
): { whepUrl: string; origin: string } | null {
  if (
    typeof rawUrl !== "string" ||
    typeof rawOrigin !== "string" ||
    !hasPrintableAsciiNoWhitespace(rawUrl) ||
    !hasPrintableAsciiNoWhitespace(rawOrigin) ||
    rawUrl.includes("@") ||
    rawUrl.includes("?") ||
    rawUrl.includes("#") ||
    rawUrl.includes("\\")
  ) {
    return null;
  }
  try {
    const parsed = new URL(rawUrl);
    if (
      (parsed.protocol !== "http:" && parsed.protocol !== "https:") ||
      parsed.username !== "" ||
      parsed.password !== "" ||
      parsed.search !== "" ||
      parsed.hash !== "" ||
      parsed.origin !== rawOrigin
    ) {
      return null;
    }
    return { whepUrl: parsed.toString(), origin: parsed.origin };
  } catch {
    return null;
  }
}

export function parseVideoStreamDescriptor(
  raw: unknown,
): VideoStreamDescriptor | null {
  if (!isRecord(raw)) {
    return null;
  }
  if (raw.protocol !== "whep" || raw.media_type !== "video") {
    return null;
  }
  if (
    typeof raw.id !== "string" ||
    raw.id.length === 0 ||
    typeof raw.vehicle_key !== "string" ||
    typeof raw.has_endpoint !== "boolean" ||
    !isValidVehicleSysId(raw.sysid)
  ) {
    return null;
  }
  const parsedKey = parseVehicleKey(raw.vehicle_key);
  if (
    !parsedKey ||
    parsedKey.sysid !== raw.sysid ||
    parsedKey.hasEndpoint !== raw.has_endpoint
  ) {
    return null;
  }
  const endpoint = parseValidatedEndpointUrl(raw.whep_url, raw.origin);
  if (!endpoint) {
    return null;
  }
  const name =
    typeof raw.name === "string" && raw.name.trim().length > 0
      ? raw.name.trim()
      : undefined;
  return {
    id: raw.id,
    ...(name !== undefined ? { name } : {}),
    vehicle_key: parsedKey.vehicleKey,
    sysid: parsedKey.sysid,
    has_endpoint: parsedKey.hasEndpoint,
    protocol: "whep",
    media_type: "video",
    whep_url: endpoint.whepUrl,
    origin: endpoint.origin,
  };
}

/**
 * Validates a WHEP `201`/`200` `Location` header against the configured WHEP
 * endpoint URL before accepting the remote SDP answer.
 * Requires a readable, credential-free HTTP(S) URL whose resolved origin
 * matches `expectedOrigin` exactly.
 */
export function validateWhepSessionLocation(
  rawLocation: string | null | undefined,
  whepUrl: string,
  expectedOrigin: string,
): string | null {
  if (typeof rawLocation !== "string") {
    return null;
  }
  const trimmed = rawLocation.trim();
  if (
    !hasPrintableAsciiNoWhitespace(trimmed) ||
    trimmed.includes("\\") ||
    trimmed.includes("@")
  ) {
    return null;
  }
  try {
    // eslint-disable-next-line svelte/prefer-svelte-reactivity
    const resolved = new URL(trimmed, whepUrl);
    if (
      (resolved.protocol !== "http:" && resolved.protocol !== "https:") ||
      resolved.username !== "" ||
      resolved.password !== "" ||
      resolved.origin !== expectedOrigin
    ) {
      return null;
    }
    return resolved.toString();
  } catch {
    return null;
  }
}

function sendBestEffortSessionDelete(sessionUrl: string): void {
  if (typeof globalThis.fetch !== "function") {
    return;
  }
  void globalThis
    .fetch(sessionUrl, {
      method: "DELETE",
      redirect: "error",
    })
    .catch(() => undefined);
}

function safeClosePeerConnection(
  pc: RTCPeerConnection | null,
  track: MediaStreamTrack | null,
): void {
  if (track) {
    track.onended = null;
    try {
      track.stop?.();
    } catch {
      // Ignore track teardown errors on already-stopped tracks.
    }
  }
  if (!pc) {
    return;
  }
  pc.ontrack = null;
  pc.onconnectionstatechange = null;
  pc.oniceconnectionstatechange = null;
  pc.onicegatheringstatechange = null;
  try {
    for (const receiver of pc.getReceivers?.() ?? []) {
      try {
        receiver.track?.stop?.();
      } catch {
        // Ignore receiver track stop failures.
      }
    }
  } catch {
    // Ignore getReceivers failures on closed test doubles.
  }
  try {
    pc.close();
  } catch {
    // Ignore double-close errors.
  }
}

function waitForIceGatheringSettle(
  pc: RTCPeerConnection,
  signal: AbortSignal,
): Promise<void> {
  if (signal.aborted || pc.iceGatheringState === "complete") {
    return Promise.resolve();
  }
  return new Promise<void>((resolve) => {
    let settled = false;
    const finish = (): void => {
      if (settled) {
        return;
      }
      settled = true;
      clearTimeout(timer);
      signal.removeEventListener("abort", finish);
      if (pc.onicegatheringstatechange === onGatherState) {
        pc.onicegatheringstatechange = null;
      }
      resolve();
    };
    const onGatherState = (): void => {
      if (pc.iceGatheringState === "complete") {
        finish();
      }
    };
    const timer = setTimeout(finish, WHEP_ICE_GATHER_SETTLE_MS);
    signal.addEventListener("abort", finish, { once: true });
    pc.onicegatheringstatechange = onGatherState;
  });
}

function isPeerConnected(pc: RTCPeerConnection): boolean {
  return (
    pc.connectionState === "connected" ||
    pc.iceConnectionState === "connected" ||
    pc.iceConnectionState === "completed"
  );
}

function isPeerFailedOrClosed(pc: RTCPeerConnection): boolean {
  return (
    pc.connectionState === "failed" ||
    pc.connectionState === "closed" ||
    pc.iceConnectionState === "failed" ||
    pc.iceConnectionState === "disconnected" ||
    pc.iceConnectionState === "closed"
  );
}

export function createVideoStreamStore(
  options: VideoStreamStoreOptions = {},
): VideoStreamStore {
  const streamsUrl = options.streamsUrl ?? DEFAULT_VIDEO_STREAMS_URL;

  let status = $state<VideoStreamStatus>("unavailable");
  let mediaStream = $state.raw<MediaStream | null>(null);
  let hasConfiguredStream = $state(false);

  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const endpointStreamsByKey = new Map<string, VideoStreamDescriptor>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const bareStreamsBySysId = new Map<number, VideoStreamDescriptor>();

  let streamsLoaded = false;
  let streamsLoading = false;
  let streamsLoadAbort: AbortController | null = null;

  let disposed = false;
  let surfaceActive = false;
  let operatorPaused = false;

  let currentEntity: CopEntityState | null = null;
  let currentVehicles: readonly VehicleEntityState[] = [];
  let currentExtraKeysForSysId:
    ReadonlySet<string> | ((sysid: number) => ReadonlySet<string>) | undefined;

  let resolvedTarget: VideoStreamDescriptor | null = null;
  let activeTargetKey: string | null = null;
  let failedTargetKey: string | null = null;
  let sessionGen = 0;
  let activePc: RTCPeerConnection | null = null;
  let activeTrack: MediaStreamTrack | null = null;
  let activeAbort: AbortController | null = null;
  let activeSessionUrl: string | null = null;
  let activeTimeout: ReturnType<typeof setTimeout> | null = null;

  function resolveDescriptorForSelection(): VideoStreamDescriptor | null {
    if (
      !streamsLoaded ||
      !isVehicleEntity(currentEntity) ||
      currentEntity.poisoned
    ) {
      return null;
    }
    const vkey = resolveVehicleKey(currentEntity);
    const exact = endpointStreamsByKey.get(vkey);
    if (exact) {
      return exact;
    }
    const bare = bareStreamsBySysId.get(currentEntity.sysid);
    if (!bare) {
      return null;
    }
    // #114 ambiguity guard: bare-<sysid> stream bindings apply strictly when at most
    // one vehicle key is known for that sysid across SKG and telemetry stores.
    // eslint-disable-next-line svelte/prefer-svelte-reactivity
    const knownKeys = new Set<string>();
    for (const v of currentVehicles) {
      if (v.sysid === currentEntity.sysid) {
        knownKeys.add(resolveVehicleKey(v));
      }
    }
    const extra =
      typeof currentExtraKeysForSysId === "function"
        ? currentExtraKeysForSysId(currentEntity.sysid)
        : currentExtraKeysForSysId;
    if (extra) {
      for (const k of extra) {
        knownKeys.add(k);
      }
    }
    if (knownKeys.size > 1) {
      return null;
    }
    return bare;
  }

  function closeActiveTransport(): void {
    sessionGen += 1;
    if (activeTimeout !== null) {
      clearTimeout(activeTimeout);
      activeTimeout = null;
    }
    if (activeAbort !== null) {
      activeAbort.abort();
      activeAbort = null;
    }
    const pcToClose = activePc;
    const trackToClose = activeTrack;
    const sessionToDelete = activeSessionUrl;
    activePc = null;
    activeTrack = null;
    activeSessionUrl = null;
    activeTargetKey = null;
    mediaStream = null;
    safeClosePeerConnection(pcToClose, trackToClose);
    if (sessionToDelete !== null) {
      sendBestEffortSessionDelete(sessionToDelete);
    }
  }

  function startWhepSession(
    target: VideoStreamDescriptor,
    targetKey: string,
  ): void {
    if (
      typeof globalThis.RTCPeerConnection !== "function" ||
      typeof globalThis.fetch !== "function"
    ) {
      closeActiveTransport();
      failedTargetKey = targetKey;
      status = "unavailable";
      return;
    }

    closeActiveTransport();
    const gen = sessionGen;
    activeTargetKey = targetKey;
    failedTargetKey = null;
    status = "connecting";

    let pc: RTCPeerConnection;
    try {
      pc = new globalThis.RTCPeerConnection();
      pc.addTransceiver("video", { direction: "recvonly" });
    } catch {
      activeTargetKey = null;
      failedTargetKey = targetKey;
      status = "unavailable";
      return;
    }

    const abortCtrl = new AbortController();
    activePc = pc;
    activeAbort = abortCtrl;

    let answerAccepted = false;
    let candidateTrack: MediaStreamTrack | null = null;
    let candidateStream: MediaStream | null = null;

    const failThisSession = (): void => {
      if (gen !== sessionGen || disposed) {
        return;
      }
      closeActiveTransport();
      failedTargetKey = targetKey;
      status = "unavailable";
    };

    const maybePromoteToLive = (): void => {
      if (
        gen !== sessionGen ||
        disposed ||
        !answerAccepted ||
        candidateTrack === null ||
        candidateTrack.readyState === "ended" ||
        candidateStream === null ||
        !isPeerConnected(pc)
      ) {
        return;
      }
      if (activeTimeout !== null) {
        clearTimeout(activeTimeout);
        activeTimeout = null;
      }
      mediaStream = candidateStream;
      status = "live";
    };

    activeTimeout = setTimeout(() => {
      failThisSession();
    }, WHEP_NEGOTIATION_TIMEOUT_MS);

    pc.ontrack = (ev: RTCTrackEvent) => {
      if (gen !== sessionGen || disposed) {
        try {
          ev.track?.stop?.();
        } catch {
          // Ignore stale track stop failure.
        }
        return;
      }
      if (ev.track.kind && ev.track.kind !== "video") {
        return;
      }
      candidateTrack = ev.track;
      activeTrack = ev.track;
      const firstStream = ev.streams?.[0] ?? null;
      if (firstStream) {
        candidateStream = firstStream;
      } else if (typeof globalThis.MediaStream === "function") {
        candidateStream = new globalThis.MediaStream([ev.track]);
      } else {
        candidateStream = { id: "whep-synthetic" } as unknown as MediaStream;
      }
      ev.track.onended = () => {
        failThisSession();
      };
      maybePromoteToLive();
    };

    const onPeerStateChange = (): void => {
      if (gen !== sessionGen || disposed) {
        return;
      }
      if (isPeerFailedOrClosed(pc)) {
        failThisSession();
        return;
      }
      maybePromoteToLive();
    };
    pc.onconnectionstatechange = onPeerStateChange;
    pc.oniceconnectionstatechange = onPeerStateChange;

    void (async () => {
      try {
        const offer = await pc.createOffer();
        if (gen !== sessionGen || disposed) {
          safeClosePeerConnection(pc, candidateTrack);
          return;
        }
        await pc.setLocalDescription(offer);
        if (gen !== sessionGen || disposed) {
          safeClosePeerConnection(pc, candidateTrack);
          return;
        }
        await waitForIceGatheringSettle(pc, abortCtrl.signal);
        if (gen !== sessionGen || disposed) {
          safeClosePeerConnection(pc, candidateTrack);
          return;
        }

        const offerSdp = pc.localDescription?.sdp ?? offer.sdp ?? "";
        if (offerSdp.trim().length === 0) {
          failThisSession();
          return;
        }

        const resp = await globalThis.fetch(target.whep_url, {
          method: "POST",
          headers: {
            "Content-Type": "application/sdp",
            Accept: "application/sdp",
          },
          body: offerSdp,
          redirect: "error",
          signal: abortCtrl.signal,
        });

        const noRedirect = !resp.redirected && resp.type !== "opaqueredirect";
        const validatedLocation =
          noRedirect && resp.ok
            ? validateWhepSessionLocation(
                resp.headers.get("Location"),
                target.whep_url,
                target.origin,
              )
            : null;

        if (gen !== sessionGen || disposed) {
          safeClosePeerConnection(pc, candidateTrack);
          if (validatedLocation !== null) {
            sendBestEffortSessionDelete(validatedLocation);
          }
          return;
        }

        if (!noRedirect || !resp.ok || validatedLocation === null) {
          failThisSession();
          return;
        }

        activeSessionUrl = validatedLocation;

        const answerSdp = await resp.text();
        if (gen !== sessionGen || disposed) {
          safeClosePeerConnection(pc, candidateTrack);
          return;
        }
        if (answerSdp.trim().length === 0 || !answerSdp.includes("v=0")) {
          failThisSession();
          return;
        }

        await pc.setRemoteDescription({
          type: "answer",
          sdp: answerSdp,
        });
        if (gen !== sessionGen || disposed) {
          safeClosePeerConnection(pc, candidateTrack);
          return;
        }

        answerAccepted = true;
        maybePromoteToLive();
      } catch {
        if (gen === sessionGen && !disposed) {
          failThisSession();
        } else {
          safeClosePeerConnection(pc, candidateTrack);
        }
      }
    })();
  }

  function syncSessionState(): void {
    if (disposed) {
      return;
    }
    const nextTarget = resolveDescriptorForSelection();
    const nextTargetKey =
      nextTarget !== null && currentEntity !== null
        ? `${currentEntity.id}\0${nextTarget.id}`
        : null;
    resolvedTarget = nextTarget;
    hasConfiguredStream = nextTarget !== null;

    if (nextTarget === null || nextTargetKey === null) {
      failedTargetKey = null;
      closeActiveTransport();
      status = "unavailable";
      return;
    }

    if (failedTargetKey !== null && failedTargetKey !== nextTargetKey) {
      failedTargetKey = null;
    }

    if (operatorPaused) {
      failedTargetKey = null;
      closeActiveTransport();
      status = "paused";
      return;
    }

    if (!surfaceActive) {
      failedTargetKey = null;
      closeActiveTransport();
      status = "paused";
      return;
    }

    if (failedTargetKey === nextTargetKey) {
      status = "unavailable";
      return;
    }

    if (activeTargetKey === nextTargetKey) {
      return;
    }

    startWhepSession(nextTarget, nextTargetKey);
  }

  async function loadStreams(): Promise<void> {
    if (
      disposed ||
      streamsLoaded ||
      streamsLoading ||
      typeof globalThis.fetch !== "function"
    ) {
      return;
    }
    streamsLoading = true;
    const ctrl = new AbortController();
    streamsLoadAbort = ctrl;
    try {
      const resp = await globalThis.fetch(streamsUrl, {
        method: "GET",
        headers: { Accept: "application/json" },
        redirect: "error",
        signal: ctrl.signal,
      });
      if (disposed) {
        return;
      }
      if (!resp.ok || resp.redirected || resp.type === "opaqueredirect") {
        return;
      }
      const body = (await resp.json()) as unknown;
      if (disposed || !isRecord(body) || !Array.isArray(body.streams)) {
        return;
      }
      endpointStreamsByKey.clear();
      bareStreamsBySysId.clear();
      for (const item of body.streams) {
        const parsed = parseVideoStreamDescriptor(item);
        if (!parsed) {
          continue;
        }
        if (parsed.has_endpoint) {
          endpointStreamsByKey.set(parsed.vehicle_key, parsed);
        } else {
          bareStreamsBySysId.set(parsed.sysid, parsed);
        }
      }
      streamsLoaded = true;
      syncSessionState();
    } catch {
      // Offline / unconfigured test environments keep status="unavailable" cleanly.
    } finally {
      if (streamsLoadAbort === ctrl) {
        streamsLoadAbort = null;
      }
      streamsLoading = false;
    }
  }

  void loadStreams();

  return {
    get status() {
      return status;
    },
    get mediaStream() {
      return mediaStream;
    },
    get hasConfiguredStream() {
      return hasConfiguredStream;
    },
    pause(): void {
      if (disposed) {
        return;
      }
      operatorPaused = true;
      failedTargetKey = null;
      closeActiveTransport();
      status = resolvedTarget !== null ? "paused" : "unavailable";
    },
    resume(): void {
      if (disposed) {
        return;
      }
      operatorPaused = false;
      failedTargetKey = null;
      if (!streamsLoaded && !streamsLoading) {
        void loadStreams();
      }
      syncSessionState();
    },
    setSurfaceActive(active: boolean): void {
      if (disposed || surfaceActive === active) {
        return;
      }
      surfaceActive = active;
      failedTargetKey = null;
      if (active && !streamsLoaded && !streamsLoading) {
        void loadStreams();
      }
      syncSessionState();
    },
    reconcileSelection(
      selectedEntity: CopEntityState | null,
      vehicles: readonly VehicleEntityState[],
      extraDistinctKeysForSysId?:
        ReadonlySet<string> | ((sysid: number) => ReadonlySet<string>),
    ): void {
      if (disposed) {
        return;
      }
      currentEntity = selectedEntity;
      currentVehicles = vehicles;
      currentExtraKeysForSysId = extraDistinctKeysForSysId;
      syncSessionState();
    },
    dispose(): void {
      if (disposed) {
        return;
      }
      disposed = true;
      failedTargetKey = null;
      streamsLoadAbort?.abort();
      streamsLoadAbort = null;
      closeActiveTransport();
      status = "unavailable";
    },
  };
}
