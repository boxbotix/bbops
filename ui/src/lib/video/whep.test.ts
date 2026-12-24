// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { flushSync } from "svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { createReactiveProbe } from "$lib/stores/rune-probe.svelte";
import { createSkgStore } from "$lib/stores/skg.svelte";
import {
  MockWebSocket,
  buildVehicleStoredPayload,
} from "$lib/stores/test-helpers";
import {
  WHEP_NEGOTIATION_TIMEOUT_MS,
  createVideoStreamStore,
  validateWhepSessionLocation,
} from "./whep.svelte";

interface FakeTrack {
  kind: string;
  readyState: "live" | "ended";
  stopped: boolean;
  onended: (() => void) | null;
  stop: () => void;
}

class FakeMediaStream {
  readonly id: string;
  readonly tracks: FakeTrack[];
  constructor(tracks: FakeTrack[] = []) {
    this.id = `fake-stream-${Math.random().toString(36).slice(2, 8)}`;
    this.tracks = [...tracks];
  }
  getTracks(): FakeTrack[] {
    return this.tracks;
  }
  getVideoTracks(): FakeTrack[] {
    return this.tracks.filter((t) => t.kind === "video");
  }
}

class FakeRTCPeerConnection {
  static instances: FakeRTCPeerConnection[] = [];

  connectionState: RTCPeerConnectionState = "new";
  iceConnectionState: RTCIceConnectionState = "new";
  iceGatheringState: RTCIceGatheringState = "complete";
  localDescription: RTCSessionDescriptionInit | null = null;
  remoteDescription: RTCSessionDescriptionInit | null = null;
  transceivers: Array<{ kind: string; init?: RTCRtpTransceiverInit }> = [];
  closed = false;

  ontrack: ((ev: RTCTrackEvent) => void) | null = null;
  onconnectionstatechange: (() => void) | null = null;
  oniceconnectionstatechange: (() => void) | null = null;
  onicegatheringstatechange: (() => void) | null = null;

  private readonly receiverTracks: FakeTrack[] = [];

  constructor() {
    FakeRTCPeerConnection.instances.push(this);
  }

  addTransceiver(
    kind: string,
    init?: RTCRtpTransceiverInit,
  ): RTCRtpTransceiver {
    this.transceivers.push({ kind, init });
    return {} as RTCRtpTransceiver;
  }

  async createOffer(): Promise<RTCSessionDescriptionInit> {
    return {
      type: "offer",
      sdp: "v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=-\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\na=recvonly\r\n",
    };
  }

  async setLocalDescription(desc: RTCSessionDescriptionInit): Promise<void> {
    this.localDescription = desc;
  }

  async setRemoteDescription(desc: RTCSessionDescriptionInit): Promise<void> {
    this.remoteDescription = desc;
  }

  getReceivers(): RTCRtpReceiver[] {
    return this.receiverTracks.map(
      (track) => ({ track }) as unknown as RTCRtpReceiver,
    );
  }

  close(): void {
    this.closed = true;
    this.connectionState = "closed";
  }

  emitRemoteVideoTrack(): { track: FakeTrack; stream: FakeMediaStream } {
    const track: FakeTrack = {
      kind: "video",
      readyState: "live",
      stopped: false,
      onended: null,
      stop() {
        this.stopped = true;
        this.readyState = "ended";
      },
    };
    this.receiverTracks.push(track);
    const stream = new FakeMediaStream([track]);
    this.ontrack?.({
      track: track as unknown as MediaStreamTrack,
      streams: [stream as unknown as MediaStream],
    } as unknown as RTCTrackEvent);
    return { track, stream };
  }

  setConnected(): void {
    this.connectionState = "connected";
    this.iceConnectionState = "connected";
    this.onconnectionstatechange?.();
  }

  setFailed(): void {
    this.connectionState = "failed";
    this.iceConnectionState = "failed";
    this.onconnectionstatechange?.();
  }
}

function seedSkgEntities() {
  let ws: MockWebSocket | null = null;
  const skg = createSkgStore({
    createSocket: (url) => {
      ws = new MockWebSocket(url);
      return ws;
    },
  });
  skg.connect();
  ws!.serverOpen();

  const quadA = {
    ...buildVehicleStoredPayload(1, { "uxs.domain.kind": "quadcopter" }),
    id: "boxbotix.bbops.robotics.uxs.vehicle.v4-127-0-0-1-p14561-s1",
  };
  const quadDuplicateSys1 = {
    ...buildVehicleStoredPayload(1, { "uxs.domain.kind": "quadcopter" }),
    id: "boxbotix.bbops.robotics.uxs.vehicle.v4-127-0-0-1-p14562-s1",
  };
  const rover2 = {
    ...buildVehicleStoredPayload(2, { "uxs.domain.kind": "rover" }),
    id: "boxbotix.bbops.robotics.uxs.vehicle.v4-127-0-0-1-p14563-s2",
  };
  const unconfiguredBoat3 = {
    ...buildVehicleStoredPayload(3, { "uxs.domain.kind": "surface-boat" }),
    id: "boxbotix.bbops.robotics.uxs.vehicle.v4-127-0-0-1-p14564-s3",
  };

  for (const [idx, payload] of [
    quadA,
    quadDuplicateSys1,
    rover2,
    unconfiguredBoat3,
  ].entries()) {
    ws!.serverMessage(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: payload.id,
        revision: idx + 1,
        payload,
      }),
    );
  }
  ws!.serverMessage(
    JSON.stringify({
      type: "put",
      bucket: "ENTITY_STATES",
      key: "boxbotix.bbops.situational.cop.contact.ais-1",
      revision: 5,
      payload: {
        id: "boxbotix.bbops.situational.cop.contact.ais-1",
        triples: [
          {
            subject: "boxbotix.bbops.situational.cop.contact.ais-1",
            predicate: "dc.terms.title",
            object: "Patrol Vessel",
            source: "ais",
            timestamp: "2026-12-24T12:00:00Z",
            confidence: 1,
          },
          {
            subject: "boxbotix.bbops.situational.cop.contact.ais-1",
            predicate: "cop.contact.type",
            object: "maritime-ais",
            source: "ais",
            timestamp: "2026-12-24T12:00:00Z",
            confidence: 1,
          },
        ],
      },
    }),
  );
  ws!.serverMessage(
    JSON.stringify({
      type: "poisoned",
      bucket: "ENTITY_STATES",
      key: "boxbotix.bbops.robotics.uxs.vehicle.v4-127-0-0-1-p14569-s9",
      revision: 6,
      error: "corrupt payload",
    }),
  );
  ws!.serverMessage(
    JSON.stringify({
      type: "synced",
      bucket: "ENTITY_STATES",
      revision: 6,
    }),
  );

  return {
    skg,
    ws: ws!,
    quadAId: quadA.id,
    quadDupId: quadDuplicateSys1.id,
    rover2Id: rover2.id,
    boat3Id: unconfiguredBoat3.id,
    contactId: "boxbotix.bbops.situational.cop.contact.ais-1",
    poisonedId: "boxbotix.bbops.robotics.uxs.vehicle.v4-127-0-0-1-p14569-s9",
  };
}

async function flushMicrotasks(ticks = 20): Promise<void> {
  for (let i = 0; i < ticks; i += 1) {
    await Promise.resolve();
  }
}

afterEach(() => {
  FakeRTCPeerConnection.instances = [];
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("Zero-dependency WHEP live video store (M5 #123)", () => {
  // spec: cop-ui / Zero-dependency browser WHEP live video store, bandwidth-shedding pause control, and Pilot/COP workspace integration
  it("rejects POST and DELETE redirects and requires a readable credential-free same-origin Location before accepting SDP answers", async () => {
    vi.useFakeTimers();
    vi.stubGlobal("RTCPeerConnection", FakeRTCPeerConnection);
    vi.stubGlobal("MediaStream", FakeMediaStream);

    // Direct unit checks on Location validation: missing, hidden (null), foreign-origin, credentialed, and non-HTTP(S) fail closed.
    expect(
      validateWhepSessionLocation(
        null,
        "http://10.42.0.11:8889/quad/whep",
        "http://10.42.0.11:8889",
      ),
    ).toBeNull();
    expect(
      validateWhepSessionLocation(
        "",
        "http://10.42.0.11:8889/quad/whep",
        "http://10.42.0.11:8889",
      ),
    ).toBeNull();
    expect(
      validateWhepSessionLocation(
        "http://evil.example:8889/quad/whep/s1",
        "http://10.42.0.11:8889/quad/whep",
        "http://10.42.0.11:8889",
      ),
    ).toBeNull();
    expect(
      validateWhepSessionLocation(
        "http://10.42.0.11:9999/quad/whep/s1",
        "http://10.42.0.11:8889/quad/whep",
        "http://10.42.0.11:8889",
      ),
    ).toBeNull();
    expect(
      validateWhepSessionLocation(
        "http://op:secret@10.42.0.11:8889/quad/whep/s1",
        "http://10.42.0.11:8889/quad/whep",
        "http://10.42.0.11:8889",
      ),
    ).toBeNull();
    expect(
      validateWhepSessionLocation(
        "ws://10.42.0.11:8889/quad/whep/s1",
        "http://10.42.0.11:8889/quad/whep",
        "http://10.42.0.11:8889",
      ),
    ).toBeNull();
    expect(
      validateWhepSessionLocation(
        "/quad/whep/sessions/abc",
        "http://10.42.0.11:8889/quad/whep",
        "http://10.42.0.11:8889",
      ),
    ).toBe("http://10.42.0.11:8889/quad/whep/sessions/abc");

    const { skg, quadAId, quadDupId, rover2Id, boat3Id } = seedSkgEntities();

    const answerSdp =
      "v=0\r\no=- 2 2 IN IP4 127.0.0.1\r\ns=-\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\na=sendonly\r\n";
    let nextPostCase:
      | "redirected"
      | "missing-location"
      | "hidden-location"
      | "foreign-location"
      | "credential-location"
      | "valid" = "redirected";
    const calls: Array<{ url: string; init?: RequestInit }> = [];

    const fetchMock = vi.fn(
      async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        calls.push({ url, init });
        if (url === "/video/streams") {
          return new Response(
            JSON.stringify({
              streams: [
                // Exact <vkey> stream for quadA (sysid=1 on p14561)
                {
                  id: "whep-v4-127-0-0-1-p14561-s1",
                  name: "Quad A EO",
                  vehicle_key: "v4-127-0-0-1-p14561-s1",
                  sysid: 1,
                  has_endpoint: true,
                  protocol: "whep",
                  media_type: "video",
                  whep_url: "http://127.0.0.1:8889/quad-a/whep",
                  origin: "http://127.0.0.1:8889",
                },
                // Bare sysid=1 stream (must refuse quadDupId because 2 vehicles share sysid=1!)
                {
                  id: "whep-1",
                  vehicle_key: "1",
                  sysid: 1,
                  has_endpoint: false,
                  protocol: "whep",
                  media_type: "video",
                  whep_url: "http://127.0.0.1:8889/ambig-1/whep",
                  origin: "http://127.0.0.1:8889",
                },
                // Unambiguous bare sysid=2 stream (only rover2 has sysid=2)
                {
                  id: "whep-2",
                  vehicle_key: "2",
                  sysid: 2,
                  has_endpoint: false,
                  protocol: "whep",
                  media_type: "video",
                  whep_url: "http://127.0.0.1:8889/rover-2/whep",
                  origin: "http://127.0.0.1:8889",
                },
              ],
            }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          );
        }

        if (init?.method === "POST") {
          expect(init.redirect).toBe("error");
          if (nextPostCase === "redirected") {
            const resp = new Response(answerSdp, {
              status: 201,
              headers: {
                "Content-Type": "application/sdp",
                Location: "/quad-a/whep/s-redir",
              },
            });
            Object.defineProperty(resp, "redirected", { value: true });
            return resp;
          }
          if (nextPostCase === "missing-location") {
            return new Response(answerSdp, {
              status: 201,
              headers: { "Content-Type": "application/sdp" },
            });
          }
          if (nextPostCase === "hidden-location") {
            // Simulates cross-origin CORS response lacking Access-Control-Expose-Headers: Location.
            const resp = new Response(answerSdp, {
              status: 201,
              headers: { "Content-Type": "application/sdp" },
            });
            vi.spyOn(resp.headers, "get").mockImplementation((headerName) =>
              headerName.toLowerCase() === "location"
                ? null
                : "application/sdp",
            );
            return resp;
          }
          if (nextPostCase === "foreign-location") {
            return new Response(answerSdp, {
              status: 201,
              headers: {
                "Content-Type": "application/sdp",
                Location: "http://127.0.0.1:8080/cop/annotations/ hijack",
              },
            });
          }
          if (nextPostCase === "credential-location") {
            return new Response(answerSdp, {
              status: 201,
              headers: {
                "Content-Type": "application/sdp",
                Location: "http://user:pw@127.0.0.1:8889/quad-a/whep/s1",
              },
            });
          }
          return new Response(answerSdp, {
            status: 201,
            headers: {
              "Content-Type": "application/sdp",
              Location: "/quad-a/whep/sessions/live-1",
            },
          });
        }

        if (init?.method === "DELETE") {
          expect(init.redirect).toBe("error");
          // Simulate a redirected DELETE rejection (fetch with redirect: "error" rejects on 3xx)
          return Promise.reject(new TypeError("redirect mode is error"));
        }
        throw new Error(`unexpected fetch ${url}`);
      },
    );
    vi.stubGlobal("fetch", fetchMock);

    const store = createVideoStreamStore();
    await flushMicrotasks();
    store.setSurfaceActive(true);

    // 1. Ambiguous bare-<sysid> refusal: quadDupId has sysid=1 (shared by 2 vehicles) and no exact <vkey> match -> unavailable, 0 POSTs.
    store.reconcileSelection(skg.getEntity(quadDupId), skg.vehicles);
    await flushMicrotasks();
    expect(store.hasConfiguredStream).toBe(false);
    expect(store.status).toBe("unavailable");
    expect(calls.filter((c) => c.init?.method === "POST")).toHaveLength(0);

    // Unconfigured boat3 -> unavailable, 0 POSTs.
    store.reconcileSelection(skg.getEntity(boat3Id), skg.vehicles);
    await flushMicrotasks();
    expect(store.hasConfiguredStream).toBe(false);
    expect(store.status).toBe("unavailable");

    // 2. Reject redirected POST, missing Location, CORS-hidden Location, foreign Location, and credentialed Location BEFORE setRemoteDescription.
    for (const badCase of [
      "redirected",
      "missing-location",
      "hidden-location",
      "foreign-location",
      "credential-location",
    ] as const) {
      nextPostCase = badCase;
      store.reconcileSelection(null, skg.vehicles);
      store.reconcileSelection(skg.getEntity(quadAId), skg.vehicles);
      await flushMicrotasks();

      const latestPc =
        FakeRTCPeerConnection.instances[
          FakeRTCPeerConnection.instances.length - 1
        ]!;
      expect(latestPc.remoteDescription, `case=${badCase}`).toBeNull();
      expect(latestPc.closed, `case=${badCase}`).toBe(true);
      expect(store.status, `case=${badCase}`).toBe("unavailable");
      expect(store.mediaStream, `case=${badCase}`).toBeNull();
    }
    expect(calls.filter((c) => c.init?.method === "DELETE")).toHaveLength(0);

    // 3. Valid same-origin Location -> accepts answer, promotes connecting -> live when track + connected arrive,
    // reuses MediaStream across Fleet <-> Vehicle (surfaceActive stays true), suspends on Diagnostics/Analysis (surfaceActive=false)
    // with redirect:"error" DELETE (gracefully absorbing redirected DELETE rejection), and timeout fails closed.
    nextPostCase = "valid";
    store.resume();
    expect(store.status).toBe("connecting");
    await flushMicrotasks();

    const livePc =
      FakeRTCPeerConnection.instances[
        FakeRTCPeerConnection.instances.length - 1
      ]!;
    expect(livePc.transceivers).toEqual([
      { kind: "video", init: { direction: "recvonly" } },
    ]);
    expect(livePc.remoteDescription?.type).toBe("answer");
    // Still connecting until remote track AND connected state arrive.
    expect(store.status).toBe("connecting");

    const { stream: firstMediaStream } = livePc.emitRemoteVideoTrack();
    expect(store.status).toBe("connecting");
    livePc.setConnected();
    expect(store.status).toBe("live");
    expect(store.mediaStream).toBe(firstMediaStream);

    // Re-asserting setSurfaceActive(true) (e.g. Fleet <-> Vehicle switch) keeps the exact same PC and MediaStream.
    const pcCountBeforeWorkspaceSwap = FakeRTCPeerConnection.instances.length;
    store.setSurfaceActive(true);
    store.reconcileSelection(skg.getEntity(quadAId), skg.vehicles);
    expect(FakeRTCPeerConnection.instances.length).toBe(
      pcCountBeforeWorkspaceSwap,
    );
    expect(store.status).toBe("live");
    expect(store.mediaStream).toBe(firstMediaStream);

    // Entering Diagnostics/Analysis (setSurfaceActive(false)) closes PC and fires redirect:"error" DELETE.
    store.setSurfaceActive(false);
    await flushMicrotasks();
    expect(livePc.closed).toBe(true);
    expect(store.mediaStream).toBeNull();
    const deleteCalls = calls.filter((c) => c.init?.method === "DELETE");
    expect(deleteCalls).toHaveLength(1);
    expect(deleteCalls[0]?.url).toBe(
      "http://127.0.0.1:8889/quad-a/whep/sessions/live-1",
    );
    expect(deleteCalls[0]?.init?.redirect).toBe("error");

    // Unambiguous single-vehicle bare sysid=2 resolves rover2, and negotiation timeout transitions to unavailable.
    store.setSurfaceActive(true);
    store.reconcileSelection(skg.getEntity(rover2Id), skg.vehicles);
    await flushMicrotasks();
    expect(store.hasConfiguredStream).toBe(true);
    expect(store.status).toBe("connecting");
    vi.advanceTimersByTime(WHEP_NEGOTIATION_TIMEOUT_MS + 50);
    await flushMicrotasks();
    expect(store.status).toBe("unavailable");

    store.dispose();
    skg.disconnect();
  });

  // spec: cop-ui / Zero-dependency browser WHEP live video store, bandwidth-shedding pause control, and Pilot/COP workspace integration
  it("closes locally immediately on pause(), best-effort DELETEs known and late-arriving validated sessions across vehicle switches, and isolates external contacts and poisoned entities", async () => {
    vi.useFakeTimers();
    vi.stubGlobal("RTCPeerConnection", FakeRTCPeerConnection);
    vi.stubGlobal("MediaStream", FakeMediaStream);

    const { skg, quadAId, rover2Id, contactId, poisonedId } = seedSkgEntities();
    const answerSdp =
      "v=0\r\no=- 2 2 IN IP4 127.0.0.1\r\ns=-\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\na=sendonly\r\n";

    let pendingPostResolver: ((resp: Response) => void) | null = null;
    let holdNextPost = false;
    const deletedUrls: string[] = [];
    let postCount = 0;

    const fetchMock = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url === "/video/streams") {
        return Promise.resolve(
          new Response(
            JSON.stringify({
              streams: [
                {
                  id: "whep-v4-127-0-0-1-p14561-s1",
                  vehicle_key: "v4-127-0-0-1-p14561-s1",
                  sysid: 1,
                  has_endpoint: true,
                  protocol: "whep",
                  media_type: "video",
                  whep_url: "http://127.0.0.1:8889/quad-a/whep",
                  origin: "http://127.0.0.1:8889",
                },
                {
                  id: "whep-v4-127-0-0-1-p14563-s2",
                  vehicle_key: "v4-127-0-0-1-p14563-s2",
                  sysid: 2,
                  has_endpoint: true,
                  protocol: "whep",
                  media_type: "video",
                  whep_url: "http://127.0.0.1:8889/rover-2/whep",
                  origin: "http://127.0.0.1:8889",
                },
              ],
            }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          ),
        );
      }
      if (init?.method === "POST") {
        postCount += 1;
        const seq = postCount;
        if (holdNextPost) {
          return new Promise<Response>((resolve) => {
            pendingPostResolver = resolve;
          });
        }
        return Promise.resolve(
          new Response(answerSdp, {
            status: 201,
            headers: {
              "Content-Type": "application/sdp",
              Location: `/session/${seq}`,
            },
          }),
        );
      }
      if (init?.method === "DELETE") {
        expect(init.redirect).toBe("error");
        deletedUrls.push(url);
        return Promise.resolve(new Response(null, { status: 200 }));
      }
      return Promise.reject(new Error(`unexpected ${url}`));
    });
    vi.stubGlobal("fetch", fetchMock);

    const store = createVideoStreamStore();
    await flushMicrotasks();
    store.setSurfaceActive(true);
    store.reconcileSelection(skg.getEntity(quadAId), skg.vehicles);
    await flushMicrotasks();

    const pc1 = FakeRTCPeerConnection.instances[0]!;
    const { track: track1 } = pc1.emitRemoteVideoTrack();
    pc1.setConnected();
    expect(store.status).toBe("live");

    // 1. pause() on Live immediately closes local PC + stops track + sets status="paused" + DELETEs /session/1.
    store.pause();
    expect(store.status).toBe("paused");
    expect(store.mediaStream).toBeNull();
    expect(pc1.closed).toBe(true);
    expect(track1.stopped).toBe(true);
    expect(deletedUrls).toEqual(["http://127.0.0.1:8889/session/1"]);

    // 2. Switching to another configured ownship vehicle while paused preserves paused state with ZERO new POSTs.
    store.reconcileSelection(skg.getEntity(rover2Id), skg.vehicles);
    await flushMicrotasks();
    expect(store.hasConfiguredStream).toBe(true);
    expect(store.status).toBe("paused");
    expect(postCount).toBe(1);

    // 3. Selecting an external contact or poisoned entity reports "unavailable" with zero POSTs.
    store.reconcileSelection(skg.getEntity(contactId), skg.vehicles);
    expect(store.hasConfiguredStream).toBe(false);
    expect(store.status).toBe("unavailable");

    store.reconcileSelection(skg.getEntity(poisonedId), skg.vehicles);
    expect(store.hasConfiguredStream).toBe(false);
    expect(store.status).toBe("unavailable");

    // Returning to rover2 while still operator-paused stays "paused".
    store.reconcileSelection(skg.getEntity(rover2Id), skg.vehicles);
    expect(store.status).toBe("paused");

    // 4. resume() starts a fresh handshake; if pause() is clicked while POST is in flight AND a late 201 response
    // resolves with a validated same-origin Location, pause() stays "paused" and immediately DELETEs the late session!
    holdNextPost = true;
    store.resume();
    expect(store.status).toBe("connecting");
    await flushMicrotasks();
    const pc2 = FakeRTCPeerConnection.instances[1]!;
    expect(postCount).toBe(2);

    store.pause();
    expect(store.status).toBe("paused");
    expect(pc2.closed).toBe(true);

    // Resolve the late 201 response after pause() already closed locally.
    pendingPostResolver!(
      new Response(answerSdp, {
        status: 201,
        headers: {
          "Content-Type": "application/sdp",
          Location: "/rover-2/whep/late-session-2",
        },
      }),
    );
    await flushMicrotasks();
    expect(store.status).toBe("paused");
    expect(store.mediaStream).toBeNull();
    expect(deletedUrls).toEqual([
      "http://127.0.0.1:8889/session/1",
      "http://127.0.0.1:8889/rover-2/whep/late-session-2",
    ]);

    // 5. resume() again completes normally to Live, and peer failure / track end transitions to unavailable.
    holdNextPost = false;
    store.resume();
    await flushMicrotasks();
    const pc3 = FakeRTCPeerConnection.instances[2]!;
    pc3.emitRemoteVideoTrack();
    pc3.setConnected();
    expect(store.status).toBe("live");

    pc3.setFailed();
    expect(store.status).toBe("unavailable");
    expect(store.mediaStream).toBeNull();
    expect(deletedUrls).toContain("http://127.0.0.1:8889/session/3");

    store.dispose();
    skg.disconnect();
  });

  // spec: cop-ui / Zero-dependency browser WHEP live video store, bandwidth-shedding pause control, and Pilot/COP workspace integration
  it("issues strictly one DELETE across late POST headers, held SDP body reads, and held setRemoteDescription, without subscribing reconcileSelection to status", async () => {
    vi.useFakeTimers();
    vi.stubGlobal("RTCPeerConnection", FakeRTCPeerConnection);
    vi.stubGlobal("MediaStream", FakeMediaStream);

    const { skg, quadAId, rover2Id } = seedSkgEntities();
    const answerSdp =
      "v=0\r\no=- 2 2 IN IP4 127.0.0.1\r\ns=-\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\na=sendonly\r\n";

    let holdMode: "none" | "headers" | "body" | "setRemote" | "rejectRemote" =
      "none";
    let resolveHeldHeaders: ((resp: Response) => void) | null = null;
    let resolveHeldBody: ((text: string) => void) | null = null;
    let resolveHeldRemote: (() => void) | null = null;
    let rejectHeldRemote: ((err: Error) => void) | null = null;
    const deletedUrls: string[] = [];
    let postSeq = 0;

    class ControllablePeerConnection extends FakeRTCPeerConnection {
      override async setRemoteDescription(
        desc: RTCSessionDescriptionInit,
      ): Promise<void> {
        if (holdMode === "setRemote") {
          await new Promise<void>((resolve) => {
            resolveHeldRemote = resolve;
          });
        } else if (holdMode === "rejectRemote") {
          await new Promise<void>((_, reject) => {
            rejectHeldRemote = reject;
          });
        }
        await super.setRemoteDescription(desc);
      }
    }
    vi.stubGlobal("RTCPeerConnection", ControllablePeerConnection);

    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url === "/video/streams") {
          return Promise.resolve(
            new Response(
              JSON.stringify({
                streams: [
                  {
                    id: "whep-v4-127-0-0-1-p14561-s1",
                    vehicle_key: "v4-127-0-0-1-p14561-s1",
                    sysid: 1,
                    has_endpoint: true,
                    protocol: "whep",
                    media_type: "video",
                    whep_url: "http://127.0.0.1:8889/quad-a/whep",
                    origin: "http://127.0.0.1:8889",
                  },
                  {
                    id: "whep-v4-127-0-0-1-p14563-s2",
                    vehicle_key: "v4-127-0-0-1-p14563-s2",
                    sysid: 2,
                    has_endpoint: true,
                    protocol: "whep",
                    media_type: "video",
                    whep_url: "http://127.0.0.1:8889/rover-2/whep",
                    origin: "http://127.0.0.1:8889",
                  },
                ],
              }),
              { status: 200, headers: { "Content-Type": "application/json" } },
            ),
          );
        }
        if (init?.method === "POST") {
          postSeq += 1;
          const seq = postSeq;
          if (holdMode === "headers") {
            return new Promise<Response>((resolve) => {
              resolveHeldHeaders = resolve;
            });
          }
          const resp = new Response(answerSdp, {
            status: 201,
            headers: {
              "Content-Type": "application/sdp",
              Location: `/quad-a/whep/s-${seq}`,
            },
          });
          if (holdMode === "body") {
            vi.spyOn(resp, "text").mockImplementation(
              () =>
                new Promise<string>((resolve) => {
                  resolveHeldBody = resolve;
                }),
            );
          }
          return Promise.resolve(resp);
        }
        if (init?.method === "DELETE") {
          deletedUrls.push(url);
          return Promise.resolve(new Response(null, { status: 200 }));
        }
        return Promise.reject(new Error(`unexpected ${url}`));
      }),
    );

    const store = createVideoStreamStore();
    await flushMicrotasks();
    store.setSurfaceActive(true);

    // Prove reconcileSelection inside a reactive $effect does NOT subscribe to store.status changes.
    const quadEntity = skg.getEntity(quadAId);
    const vehiclesSnap = skg.vehicles;
    const reconcileEffectProbe = createReactiveProbe(() => {
      store.reconcileSelection(quadEntity, vehiclesSnap);
    });
    flushSync();
    expect(reconcileEffectProbe.runs).toBe(1);
    await flushMicrotasks();
    const pcInitial = FakeRTCPeerConnection.instances[0]!;
    const { track: initialTrack } = pcInitial.emitRemoteVideoTrack();
    pcInitial.setConnected();
    flushSync();
    expect(store.status).toBe("live");
    expect(reconcileEffectProbe.runs).toBe(1);

    // Direct track.onended transitions Live -> Unavailable, sends 1 DELETE, and does NOT re-trigger reconcileEffectProbe!
    initialTrack.readyState = "ended";
    initialTrack.onended?.();
    flushSync();
    expect(store.status).toBe("unavailable");
    expect(store.mediaStream).toBeNull();
    expect(reconcileEffectProbe.runs).toBe(1);
    expect(deletedUrls).toEqual(["http://127.0.0.1:8889/quad-a/whep/s-1"]);

    // Same-target reconcileSelection keeps Unavailable latched without starting a second POST.
    store.reconcileSelection(skg.getEntity(quadAId), skg.vehicles);
    await flushMicrotasks();
    expect(postSeq).toBe(1);
    expect(store.status).toBe("unavailable");

    // 1. Late headers after pause() -> strictly 1 DELETE.
    holdMode = "headers";
    store.resume();
    await flushMicrotasks();
    expect(postSeq).toBe(2);
    store.pause();
    resolveHeldHeaders!(
      new Response(answerSdp, {
        status: 201,
        headers: {
          "Content-Type": "application/sdp",
          Location: "/quad-a/whep/s-2",
        },
      }),
    );
    await flushMicrotasks();
    expect(deletedUrls).toEqual([
      "http://127.0.0.1:8889/quad-a/whep/s-1",
      "http://127.0.0.1:8889/quad-a/whep/s-2",
    ]);

    // 2. Held resp.text() body read after Location was stored -> pause() deletes immediately, resolving body issues ZERO duplicate DELETEs.
    holdMode = "body";
    store.resume();
    await flushMicrotasks();
    expect(postSeq).toBe(3);
    store.pause();
    expect(deletedUrls).toEqual([
      "http://127.0.0.1:8889/quad-a/whep/s-1",
      "http://127.0.0.1:8889/quad-a/whep/s-2",
      "http://127.0.0.1:8889/quad-a/whep/s-3",
    ]);
    resolveHeldBody!(answerSdp);
    await flushMicrotasks();
    expect(deletedUrls).toHaveLength(3);

    // 3. Held setRemoteDescription after Location was stored -> pause() deletes immediately, resolving setRemoteDescription issues ZERO duplicate DELETEs.
    holdMode = "setRemote";
    store.resume();
    await flushMicrotasks();
    expect(postSeq).toBe(4);
    store.pause();
    expect(deletedUrls).toHaveLength(4);
    expect(deletedUrls[3]).toBe("http://127.0.0.1:8889/quad-a/whep/s-4");
    resolveHeldRemote!();
    await flushMicrotasks();
    expect(deletedUrls).toHaveLength(4);

    // 4. Held setRemoteDescription rejecting after pause() also issues ZERO duplicate DELETEs.
    holdMode = "rejectRemote";
    store.resume();
    await flushMicrotasks();
    expect(postSeq).toBe(5);
    store.pause();
    expect(deletedUrls).toHaveLength(5);
    rejectHeldRemote!(new Error("closed peer connection"));
    await flushMicrotasks();
    expect(deletedUrls).toHaveLength(5);

    // 5. ICE disconnection while Live transitions to latched Unavailable until target change (quadA -> rover2).
    holdMode = "none";
    store.resume();
    await flushMicrotasks();
    const pcLive =
      FakeRTCPeerConnection.instances[
        FakeRTCPeerConnection.instances.length - 1
      ]!;
    pcLive.emitRemoteVideoTrack();
    pcLive.setConnected();
    expect(store.status).toBe("live");
    pcLive.iceConnectionState = "disconnected";
    pcLive.oniceconnectionstatechange?.();
    expect(store.status).toBe("unavailable");
    expect(deletedUrls).toHaveLength(6);
    store.reconcileSelection(skg.getEntity(quadAId), skg.vehicles);
    await flushMicrotasks();
    expect(postSeq).toBe(6);
    store.reconcileSelection(skg.getEntity(rover2Id), skg.vehicles);
    await flushMicrotasks();
    expect(postSeq).toBe(7);

    reconcileEffectProbe.dispose();
    store.dispose();
    skg.disconnect();
  });
});
