// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { describe, expect, it } from "vitest";
import { UXS_DOMAIN_KINDS, type UxsDomainKind } from "../uxs";
import {
  FLIR_RAMPS,
  OPTICS_PRESETS,
  clampOpticsContrast,
  clampOpticsGain,
  type FlirRamp,
  type OpticsPreset,
} from "../viewport/optics/shaders";
import {
  declutterDensityFromPreset,
  declutterPresetFromDensity,
  nextDeclutterDensity,
} from "../viewport/reticle-lod";
import {
  UI_THEMES,
  computeWcagContrastRatio,
  resolveCanvasThemePalette,
} from "../viewport/theme-palette";
import { createSkgStore } from "./skg.svelte";
import { buildVehicleStoredPayload, createSeededRng } from "./test-helpers";
import {
  CHARACTER_SHORTCUTS_STORAGE_KEY,
  COP_LAYERS,
  type CopLayer,
  createViewportStore,
  DECLUTTER_LEVELS,
  type DeclutterLevel,
  defaultViewportSnapshot,
  hasExplicitCameraInHash,
  parseViewportHash,
  PILOT_LAYOUTS,
  type PilotLayout,
  serializeViewportHash,
  type ShortcutStorageLike,
  type ViewportSnapshot,
  WORKSPACE_MODES,
  type WorkspaceMode,
} from "./viewport.svelte";

describe("viewport.svelte.ts — deterministic COP controller verbs & URL hash codec", () => {
  // spec: cop-ui / Deterministic COP viewport controller verbs and URL hash serialization
  it("mutates selection, tether, chase lock, domain filters, layers, and declutter deterministically and gates selectedCommandableVehicle", () => {
    const skgStore = createSkgStore();
    const quadPayload = buildVehicleStoredPayload(1, {
      "uxs.domain.kind": "quadcopter",
    });
    const contactId = "boxbotix.local.tak.cop.responder.team1";
    const contactPayload = {
      id: contactId,
      triples: [
        {
          subject: contactId,
          predicate: "dc.terms.title",
          object: "Team 1",
          source: "cop-ingest",
          timestamp: "2026-11-24T11:00:00Z",
          confidence: 1,
        },
      ],
    };

    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: quadPayload.id,
        revision: 1,
        payload: quadPayload,
      }),
    );
    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: contactId,
        revision: 2,
        payload: contactPayload,
      }),
    );
    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: 2,
      }),
    );

    const viewport = createViewportStore({ skgStore });
    expect(viewport.toUrlHash()).toBe("");
    expect(viewport.selectedEntity).toBeNull();
    expect(viewport.selectedCommandableVehicle).toBeNull();

    // Chase lock with neither tether nor selection stays false.
    viewport.setChaseLock(true);
    expect(viewport.chaseLock).toBe(false);
    expect(viewport.tetheredEntityId).toBeNull();

    // Selecting ownship UXS vehicle populates selectedCommandableVehicle; enabling chaseLock auto-tethers selected entity.
    viewport.selectEntity(`  ${quadPayload.id}  `);
    expect(viewport.selectedEntityId).toBe(quadPayload.id);
    expect(viewport.selectedCommandableVehicle?.sysid).toBe(1);

    viewport.setChaseLock(true);
    expect(viewport.tetheredEntityId).toBe(quadPayload.id);
    expect(viewport.chaseLock).toBe(true);

    // Clearing camera tether MUST clear chaseLock automatically.
    viewport.tetherEntity(null);
    expect(viewport.tetheredEntityId).toBeNull();
    expect(viewport.chaseLock).toBe(false);

    // Selecting an external contact populates selectedEntity while selectedCommandableVehicle MUST be null!
    viewport.selectEntity(contactId);
    expect(viewport.selectedEntity?.kind).toBe("external-contact");
    expect(viewport.selectedCommandableVehicle).toBeNull();

    // Domain filters deduplicate and preserve canonical ordering.
    viewport.setDomainFilter(["surface-boat", "quadcopter", "surface-boat"]);
    expect(viewport.domainFilter).toEqual(["quadcopter", "surface-boat"]);
    expect(viewport.isDomainVisible("quadcopter")).toBe(true);
    expect(viewport.isDomainVisible("rover")).toBe(false);

    // Layer toggles support implicit flip and explicit boolean.
    viewport.toggleLayer("grid");
    expect(viewport.isLayerVisible("grid")).toBe(false);
    viewport.toggleLayer("grid", false);
    expect(viewport.isLayerVisible("grid")).toBe(false);
    viewport.toggleLayer("grid", true);
    expect(viewport.isLayerVisible("grid")).toBe(true);

    viewport.setDeclutter("tactical");
    expect(viewport.declutter).toBe("tactical");
  });

  // spec: cop-ui / Deterministic COP viewport controller verbs and URL hash serialization
  it("round-trips non-default and empty-filter viewport state through URL hash and sanitizes malformed fragments", () => {
    const source = createViewportStore();
    source.selectEntity("boxbotix.local.robotics.uxs.vehicle.7");
    source.tetherEntity("boxbotix.local.robotics.uxs.vehicle.7");
    source.setChaseLock(true);
    source.setDomainFilter(["rover", "surface-boat"]);
    source.toggleLayer("grid", false);
    source.toggleLayer("trails", false);
    source.setDeclutter("minimal");

    const hash = source.toUrlHash();
    expect(hash).toBe(
      "#sel=boxbotix.local.robotics.uxs.vehicle.7&tether=boxbotix.local.robotics.uxs.vehicle.7&chase=1&domains=rover%2Csurface-boat&layers=vehicles%2Ccontacts%2Calerts%2Cannotations&declutter=minimal",
    );

    const hydrated = createViewportStore({ initialHash: hash });
    expect(hydrated.snapshot()).toEqual(source.snapshot());

    // Empty domain and layer filters round-trip losslessly via `none` sentinel.
    source.setDomainFilter([]);
    source.toggleLayer("vehicles", false);
    source.toggleLayer("contacts", false);
    source.toggleLayer("alerts", false);
    source.toggleLayer("annotations", false);
    const emptySetHash = source.toUrlHash();
    hydrated.applyUrlHash(emptySetHash);
    expect(hydrated.domainFilter).toEqual([]);
    expect(hydrated.visibleLayers).toEqual([]);
    expect(hydrated.snapshot()).toEqual(source.snapshot());

    // Malformed fragments sanitize safely to canonical defaults without throwing:
    // - chase=1 without tether or with malformed tether -> chaseLock false
    // - incomplete / non-6-part / forbidden-character / >256-byte IDs -> null
    // - unknown domain/layer tokens -> defaults
    // - unknown declutter -> "none"
    const malformedHashes = [
      "#sel=bad%00id&chase=1&domains=submarine,spaceship&layers=radar&declutter=ultra&extra=ignored",
      "#sel=incomplete&tether=incomplete&chase=1",
      "#sel=a.b.c.d.e._leading&tether=a.b.c.d.e.-dash&chase=1",
      "#sel=a.b.c.d.e.bad$char&tether=a.b.c.d.e.bad%2Fslash&chase=1",
      "#sel=a.b.c.d.e&tether=a.b.c.d.e.f.g&chase=1",
      `#sel=${"a".repeat(250)}.b.c.d.e.f&tether=${"x".repeat(250)}.b.c.d.e.f&chase=1`,
    ];
    for (const badHash of malformedHashes) {
      expect(parseViewportHash(badHash)).toEqual(defaultViewportSnapshot());
    }

    // Programmatic verbs likewise reject malformed ADR-102 IDs and keep chaseLock false.
    const guarded = createViewportStore();
    guarded.selectEntity("incomplete");
    guarded.tetherEntity("a.b.c.d.e._bad");
    guarded.setChaseLock(true);
    expect(guarded.selectedEntityId).toBeNull();
    expect(guarded.tetheredEntityId).toBeNull();
    expect(guarded.chaseLock).toBe(false);

    // Valid 6-part external contact IDs with underscores and hyphens round-trip cleanly.
    const validContactId =
      "boxbotix.local_1.tak-bridge.cop.responder_track.bravo-2";
    const contactHydrated = parseViewportHash(
      `#sel=${validContactId}&tether=${validContactId}&chase=1`,
    );
    expect(contactHydrated.selectedEntityId).toBe(validContactId);
    expect(contactHydrated.tetheredEntityId).toBe(validContactId);
    expect(contactHydrated.chaseLock).toBe(true);

    // Mixed valid + unknown tokens retain only the valid subset in canonical order.
    const mixed = parseViewportHash(
      "domains=surface-boat,unknown-domain,quadcopter&layers=alerts,bogus,vehicles",
    );
    expect(mixed.domainFilter).toEqual(["quadcopter", "surface-boat"]);
    expect(mixed.visibleLayers).toEqual(["vehicles", "alerts"]);
  });

  // spec: cop-ui / Deterministic COP viewport controller verbs and URL hash serialization
  it("enforces strict opt-in across all 64 COP_LAYERS subsets and pre-M4.4 legacy #layers= hashes while preserving unrelated state on full opt-in", () => {
    const expectedAllLayers: readonly CopLayer[] = [
      "vehicles",
      "contacts",
      "trails",
      "grid",
      "alerts",
      "annotations",
    ];
    expect(COP_LAYERS).toEqual(expectedAllLayers);

    // Empty, bare `#`, non-`layers`, and empty `layers=` hashes default all layers (including annotations) on.
    for (const defaultLayersHash of [
      "",
      "#",
      "#sel=boxbotix.local.robotics.uxs.vehicle.7",
      "#layers=",
    ]) {
      const parsed = parseViewportHash(defaultLayersHash);
      expect(parsed.visibleLayers).toEqual(expectedAllLayers);
      expect(parsed.visibleLayers).toContain("annotations");
    }

    // Exhaustively check all 2^6 = 64 subsets against the independent expected layer order.
    for (let mask = 0; mask < 64; mask += 1) {
      const expectedSubset = expectedAllLayers.filter(
        (_, idx) => (mask & (1 << idx)) !== 0,
      );
      const rawTokens =
        expectedSubset.length === 0
          ? "none"
          : [...expectedSubset]
              .reverse()
              .concat([expectedSubset[0]!])
              .join(",");

      const store = createViewportStore({
        initialHash: `#sel=boxbotix.local.robotics.uxs.vehicle.7&layers=${rawTokens}&declutter=minimal`,
      });
      expect(store.visibleLayers).toEqual(expectedSubset);
      expect(store.isLayerVisible("annotations")).toBe(
        expectedSubset.includes("annotations"),
      );

      const serialized = store.toUrlHash();
      if (mask === 63) {
        // When all layers are active, only `layers=` is omitted while preserving other viewport state.
        expect(serialized).toBe(
          "#sel=boxbotix.local.robotics.uxs.vehicle.7&declutter=minimal",
        );
      } else if (mask === 0) {
        expect(serialized).toBe(
          "#sel=boxbotix.local.robotics.uxs.vehicle.7&layers=none&declutter=minimal",
        );
      } else {
        expect(serialized).toBe(
          `#sel=boxbotix.local.robotics.uxs.vehicle.7&layers=${encodeURIComponent(expectedSubset.join(","))}&declutter=minimal`,
        );
      }
      expect(parseViewportHash(serialized)).toEqual(store.snapshot());
    }

    // Pre-M4.4 three-layer explicit URL stays strict opt-in (annotations hidden) and remains a 4-layer subset after opt-in.
    const threeLayerLegacy = createViewportStore({
      initialHash: "#layers=vehicles,contacts,alerts",
    });
    expect(threeLayerLegacy.visibleLayers).toEqual([
      "vehicles",
      "contacts",
      "alerts",
    ]);
    expect(threeLayerLegacy.isLayerVisible("annotations")).toBe(false);
    threeLayerLegacy.toggleLayer("annotations", true);
    expect(threeLayerLegacy.visibleLayers).toEqual([
      "vehicles",
      "contacts",
      "alerts",
      "annotations",
    ]);
    expect(threeLayerLegacy.toUrlHash()).toBe(
      "#layers=vehicles%2Ccontacts%2Calerts%2Cannotations",
    );

    // Pre-M4.4 five-layer explicit URL with no other state hides annotations and collapses to empty hash once annotations is enabled.
    const fiveLayerLegacy = createViewportStore({
      initialHash: "#layers=vehicles,contacts,trails,grid,alerts",
    });
    expect(fiveLayerLegacy.visibleLayers).toEqual([
      "vehicles",
      "contacts",
      "trails",
      "grid",
      "alerts",
    ]);
    expect(fiveLayerLegacy.isLayerVisible("annotations")).toBe(false);
    fiveLayerLegacy.toggleLayer("annotations", true);
    expect(fiveLayerLegacy.visibleLayers).toEqual(expectedAllLayers);
    expect(fiveLayerLegacy.toUrlHash()).toBe("");

    // Pre-M4.4 five-layer explicit URL with other state omits only `layers=` once annotations is enabled.
    const fiveLayerWithSelection = createViewportStore({
      initialHash:
        "#sel=boxbotix.local.robotics.uxs.vehicle.7&layers=vehicles,contacts,trails,grid,alerts&declutter=tactical",
    });
    expect(fiveLayerWithSelection.isLayerVisible("annotations")).toBe(false);
    fiveLayerWithSelection.toggleLayer("annotations", true);
    expect(fiveLayerWithSelection.toUrlHash()).toBe(
      "#sel=boxbotix.local.robotics.uxs.vehicle.7&declutter=tactical",
    );
  });

  // spec: cop-ui / Deterministic COP viewport controller verbs and URL hash serialization
  it("satisfies round-trip, idempotence, and reference-model equivalence across seeded controller verb histories", () => {
    const rng = createSeededRng(0x71e39047);
    const store = createViewportStore();
    let ref: ViewportSnapshot = defaultViewportSnapshot();

    let sawEmptyDomains = false;
    let sawChaseAutoTether = false;
    let sawUntetherClearsChase = false;

    const sampleIds: Array<string | null> = [
      null,
      "boxbotix.local.robotics.uxs.vehicle.1",
      "boxbotix.local.robotics.uxs.vehicle.254",
      "boxbotix.local.tak.cop.contact.echo",
    ];

    for (let step = 0; step < 250; step += 1) {
      const op = rng();
      if (op < 0.2) {
        const id = sampleIds[Math.floor(rng() * sampleIds.length)] ?? null;
        store.selectEntity(id);
        ref = { ...ref, selectedEntityId: id };
      } else if (op < 0.4) {
        const id = sampleIds[Math.floor(rng() * sampleIds.length)] ?? null;
        if (id === null && ref.chaseLock) {
          sawUntetherClearsChase = true;
        }
        store.tetherEntity(id);
        ref = {
          ...ref,
          tetheredEntityId: id,
          chaseLock: id === null ? false : ref.chaseLock,
        };
      } else if (op < 0.58) {
        const enable = rng() < 0.6;
        if (
          enable &&
          ref.tetheredEntityId === null &&
          ref.selectedEntityId !== null
        ) {
          sawChaseAutoTether = true;
        }
        store.setChaseLock(enable);
        if (!enable) {
          ref = { ...ref, chaseLock: false };
        } else if (ref.tetheredEntityId !== null) {
          ref = { ...ref, chaseLock: true };
        } else if (ref.selectedEntityId !== null) {
          ref = {
            ...ref,
            tetheredEntityId: ref.selectedEntityId,
            chaseLock: true,
          };
        }
      } else if (op < 0.74) {
        const chosen: UxsDomainKind[] = UXS_DOMAIN_KINDS.filter(
          () => rng() < 0.5,
        );
        if (chosen.length === 0) {
          sawEmptyDomains = true;
        }
        store.setDomainFilter([...chosen].reverse());
        ref = { ...ref, domainFilter: chosen };
      } else if (op < 0.9) {
        const layer = COP_LAYERS[
          Math.floor(rng() * COP_LAYERS.length)
        ] as CopLayer;
        const explicit = rng() < 0.5 ? undefined : rng() < 0.5;
        store.toggleLayer(layer, explicit);
        const shouldEnable =
          explicit !== undefined
            ? explicit
            : !ref.visibleLayers.includes(layer);
        const nextLayers = COP_LAYERS.filter((l) =>
          l === layer ? shouldEnable : ref.visibleLayers.includes(l),
        );
        ref = { ...ref, visibleLayers: nextLayers };
      } else {
        const level = DECLUTTER_LEVELS[
          Math.floor(rng() * DECLUTTER_LEVELS.length)
        ] as DeclutterLevel;
        store.setDeclutter(level);
        ref = {
          ...ref,
          declutter: level,
          declutterDensity: declutterDensityFromPreset(level),
        };
      }

      // 1. Reference-model state equivalence
      const snap = store.snapshot();
      expect(snap).toEqual(ref);

      // 2. Round-trip law: parse(serialize(snap)) === snap
      const hash = store.toUrlHash();
      const reparsed = parseViewportHash(hash);
      expect(reparsed).toEqual(ref);

      // 3. Idempotence law: serialize(parse(hash)) === hash
      expect(serializeViewportHash(reparsed)).toBe(hash);
    }

    expect(sawEmptyDomains).toBe(true);
    expect(sawChaseAutoTether).toBe(true);
    expect(sawUntetherClearsChase).toBe(true);
  });

  // spec: cop-ui / Task-modal 4-workspace shell, invariant safety topbar, and Fleet Filmstrip
  it("preserves default #sel=... URL hashes while round-tripping workspace, pilotLayout, and lightsOut across seeded histories", () => {
    const store = createViewportStore();
    store.selectEntity("boxbotix.local.robotics.uxs.vehicle.2");
    expect(store.workspace).toBe("cop");
    expect(store.pilotLayout).toBe("map");
    expect(store.lightsOut).toBe(false);
    expect(store.toUrlHash()).toBe(
      "#sel=boxbotix.local.robotics.uxs.vehicle.2",
    );

    store.setWorkspace("pilot");
    store.togglePilotLayout();
    store.setLightsOut(true);
    expect(store.toUrlHash()).toBe(
      "#mode=pilot&pilot=split&chrome=lights-out&sel=boxbotix.local.robotics.uxs.vehicle.2",
    );

    const hydrated = createViewportStore({ initialHash: store.toUrlHash() });
    expect(hydrated.snapshot()).toEqual(store.snapshot());

    // Malformed mode, pilot, and chrome tokens fall back safely to cop / map / false.
    const sanitized = parseViewportHash(
      "#mode=spacedock&pilot=vr&chrome=neon&sel=boxbotix.local.robotics.uxs.vehicle.2",
    );
    expect(sanitized.workspace).toBe("cop");
    expect(sanitized.pilotLayout).toBe("map");
    expect(sanitized.lightsOut).toBe(false);
    expect(sanitized.selectedEntityId).toBe(
      "boxbotix.local.robotics.uxs.vehicle.2",
    );

    // Seeded property check across workspace, pilotLayout, and lightsOut transitions.
    const rng = createSeededRng(0x524d3234);
    let ref: ViewportSnapshot = defaultViewportSnapshot();
    store.reset();
    let sawAllModes = new Set<WorkspaceMode>();
    let sawSplit = false;
    let sawLightsOut = false;

    for (let step = 0; step < 160; step += 1) {
      const pick = rng();
      if (pick < 0.45) {
        const mode = WORKSPACE_MODES[
          Math.floor(rng() * WORKSPACE_MODES.length)
        ] as WorkspaceMode;
        sawAllModes.add(mode);
        store.setWorkspace(mode);
        ref = { ...ref, workspace: mode };
      } else if (pick < 0.75) {
        if (rng() < 0.5) {
          store.togglePilotLayout();
          const nextLayout: PilotLayout =
            ref.pilotLayout === "map" ? "split" : "map";
          if (nextLayout === "split") {
            sawSplit = true;
          }
          ref = { ...ref, pilotLayout: nextLayout };
        } else {
          const layout = PILOT_LAYOUTS[
            Math.floor(rng() * PILOT_LAYOUTS.length)
          ] as PilotLayout;
          if (layout === "split") {
            sawSplit = true;
          }
          store.setPilotLayout(layout);
          ref = { ...ref, pilotLayout: layout };
        }
      } else {
        const explicit = rng() < 0.5 ? undefined : rng() < 0.5;
        store.setLightsOut(explicit);
        const nextLights = explicit !== undefined ? explicit : !ref.lightsOut;
        if (nextLights) {
          sawLightsOut = true;
        }
        ref = { ...ref, lightsOut: nextLights };
      }

      const snap = store.snapshot();
      expect(snap).toEqual(ref);
      const encoded = store.toUrlHash();
      const decoded = parseViewportHash(encoded);
      expect(decoded).toEqual(ref);
      expect(serializeViewportHash(decoded)).toBe(encoded);
    }

    expect(sawAllModes.size).toBe(WORKSPACE_MODES.length);
    expect(sawSplit).toBe(true);
    expect(sawLightsOut).toBe(true);
  });

  // spec: cop-ui / Conventional keyboard traversal, WAI-ARIA tablist navigation, focus management, and character-key shortcut gating
  it("persists characterShortcutsEnabled in storage without leaking into ViewportSnapshot or shared URL hashes", () => {
    const backing = new Map<string, string>();
    const storage: ShortcutStorageLike = {
      getItem: (key) => backing.get(key) ?? null,
      setItem: (key, value) => {
        backing.set(key, value);
      },
    };

    const store = createViewportStore({ storage });
    expect(store.characterShortcutsEnabled).toBe(true);

    store.selectEntity("boxbotix.local.robotics.uxs.vehicle.4");
    const hashBeforeToggle = store.toUrlHash();
    const snapBeforeToggle = store.snapshot();

    // Implicit toggle -> false; persisted in storage, omitted from snapshot & URL hash.
    store.setCharacterShortcutsEnabled();
    expect(store.characterShortcutsEnabled).toBe(false);
    expect(backing.get(CHARACTER_SHORTCUTS_STORAGE_KEY)).toBe("false");
    expect(store.toUrlHash()).toBe(hashBeforeToggle);
    expect(store.snapshot()).toEqual(snapBeforeToggle);

    // Applying a shared URL hash or resetting tactical viewport state preserves operator shortcut preference.
    store.applyUrlHash("#mode=bench&sel=boxbotix.local.robotics.uxs.vehicle.9");
    expect(store.characterShortcutsEnabled).toBe(false);
    store.reset();
    expect(store.characterShortcutsEnabled).toBe(false);

    // Fresh store hydrates false from storage; explicit true writes "true".
    const rehydrated = createViewportStore({ storage });
    expect(rehydrated.characterShortcutsEnabled).toBe(false);
    rehydrated.setCharacterShortcutsEnabled(true);
    expect(rehydrated.characterShortcutsEnabled).toBe(true);
    expect(backing.get(CHARACTER_SHORTCUTS_STORAGE_KEY)).toBe("true");

    // Malformed storage token falls back to initialCharacterShortcutsEnabled (default true).
    backing.set(CHARACTER_SHORTCUTS_STORAGE_KEY, "corrupted");
    expect(createViewportStore({ storage }).characterShortcutsEnabled).toBe(
      true,
    );
    expect(
      createViewportStore({
        storage,
        initialCharacterShortcutsEnabled: false,
      }).characterShortcutsEnabled,
    ).toBe(false);

    // Throwing storage (e.g. sandboxed iframe) degrades gracefully in memory without throwing.
    const brokenStorage: ShortcutStorageLike = {
      getItem: () => {
        throw new Error("SecurityError");
      },
      setItem: () => {
        throw new Error("QuotaExceededError");
      },
    };
    const sandboxed = createViewportStore({ storage: brokenStorage });
    expect(sandboxed.characterShortcutsEnabled).toBe(true);
    sandboxed.setCharacterShortcutsEnabled(false);
    expect(sandboxed.characterShortcutsEnabled).toBe(false);
  });

  // spec: cop-ui / Terrain-clamped geodesy, chase and cockpit camera choreography, and shareable URL view-state handoff
  it("round-trips Cockpit lock, 35° oblique pitch, North-Up reset, camera pose, and map layers across seeded histories while sanitizing malformed fragments", () => {
    const store = createViewportStore();
    const vehicleId = "boxbotix.local.robotics.uxs.vehicle.3";
    const allMapLayers = ["coastline", "hadr-dem", "noaa-wms"];

    // Default state still serializes to ""
    expect(store.toUrlHash()).toBe("");

    // Cockpit lock auto-tethers selected entity and is mutually exclusive with chaseLock.
    store.selectEntity(vehicleId);
    store.setChaseLock(true);
    expect(store.chaseLock).toBe(true);
    store.setCockpitLock(true);
    expect(store.cockpitLock).toBe(true);
    expect(store.chaseLock).toBe(false);
    expect(store.toUrlHash()).toContain("cockpit=1");
    expect(store.toUrlHash()).not.toContain("chase=1");

    // Oblique 35° toggle exits cockpitLock into 35° oblique pitch; North-Up clears pitch & heading locks.
    store.toggleObliquePitch();
    expect(store.cockpitLock).toBe(false);
    expect(store.pitchDeg).toBe(35);
    expect(store.toUrlHash()).toContain("pitch=35");

    store.setCameraPose({
      latDeg: 37.774912,
      lonDeg: -122.419401,
      zoomPxPerM: 6.5,
      bearingDeg: -42.5,
    });
    store.toggleMapLayer("noaa-wms", allMapLayers, false);

    const encodedShareHash = store.toUrlHash();
    expect(encodedShareHash).toContain(
      "cam=37.774912%2C-122.419401%2C6.5%2C-42.5",
    );
    expect(encodedShareHash).toContain("maplayers=coastline%2Chadr-dem");

    const hydrated = createViewportStore({ initialHash: encodedShareHash });
    expect(hydrated.snapshot()).toEqual(store.snapshot());
    expect(serializeViewportHash(hydrated.snapshot())).toBe(encodedShareHash);

    hydrated.resetNorthUp();
    expect(hydrated.pitchDeg).toBe(0);
    expect(hydrated.chaseLock).toBe(false);
    expect(hydrated.cockpitLock).toBe(false);
    expect(hydrated.cameraPose?.bearingDeg).toBe(0);

    // Re-enabling all known map layers collapses activeMapLayers back to null (canonical default),
    // even when a shared link carried an unknown/retired layer ID alongside active layers.
    store.toggleMapLayer("noaa-wms", allMapLayers, true);
    expect(store.activeMapLayers).toBeNull();

    const sharedWithUnknownLayer = createViewportStore({
      initialHash: "#maplayers=coastline,hadr-dem,retired-radar",
    });
    expect(sharedWithUnknownLayer.isMapLayerVisible("coastline")).toBe(true);
    expect(sharedWithUnknownLayer.isMapLayerVisible("noaa-wms")).toBe(false);
    sharedWithUnknownLayer.toggleMapLayer("noaa-wms", allMapLayers, true);
    expect(sharedWithUnknownLayer.activeMapLayers).toBeNull();

    // Reserved "none" token is never accepted as a layer ID and #maplayers=none means zero active map layers.
    store.setActiveMapLayers(["none", "NorthSea"]);
    expect(store.activeMapLayers).toEqual(["northsea"]);
    expect(parseViewportHash("#maplayers=none").activeMapLayers).toEqual([]);

    // Malformed cam, ned, pitch, cockpit, and maplayers tokens sanitize safely without throwing.
    const badCameraHashes = [
      "#cockpit=1&pitch=notanumber&cam=999,-122,4,0&maplayers=$$$",
      "#cam=37.77,-122.41,-5,0",
      "#cam=37.77,-122.41,NaN,10",
      "#ned=10,20,0,0",
      "#ned=10,20",
    ];
    for (const bad of badCameraHashes) {
      expect(parseViewportHash(bad)).toEqual(defaultViewportSnapshot());
    }

    // Out-of-bounds pitch clamps to [0, 60], and dual-lock URL fragments enforce cockpitLock over chaseLock.
    expect(parseViewportHash("#pitch=95").pitchDeg).toBe(60);
    expect(parseViewportHash("#pitch=-15").pitchDeg).toBe(0);
    const dualLock = parseViewportHash(
      `#tether=${vehicleId}&cockpit=1&chase=1`,
    );
    expect(dualLock.cockpitLock).toBe(true);
    expect(dualLock.chaseLock).toBe(false);

    // Requirement-derived independent reference model for 220 seeded order-dependent history steps.
    const refRound = (val: number, dec: number): number => {
      const f = Math.pow(10, dec);
      const r = Math.round(val * f) / f;
      return Object.is(r, -0) ? 0 : r;
    };
    const refWrapBearing = (deg: number): number => {
      let w = ((((deg + 180) % 360) + 360) % 360) - 180;
      if (w <= -180) w += 360;
      return refRound(w, 2);
    };
    const refModelPose = (
      input: {
        latDeg?: number | null;
        lonDeg?: number | null;
        northM?: number;
        eastM?: number;
        zoomPxPerM?: number;
        bearingDeg?: number;
      } | null,
    ): ViewportSnapshot["cameraPose"] => {
      if (input === null) return null;
      let latDeg: number | null = null;
      let lonDeg: number | null = null;
      if (
        input.latDeg !== undefined &&
        input.latDeg !== null &&
        input.lonDeg !== undefined &&
        input.lonDeg !== null
      ) {
        if (Math.abs(input.latDeg) > 90 || Math.abs(input.lonDeg) > 180) {
          return null;
        }
        latDeg = refRound(input.latDeg, 6);
        lonDeg = refRound(input.lonDeg, 6);
      }
      const northM =
        latDeg !== null
          ? 0
          : refRound(
              Math.max(-10_000_000, Math.min(10_000_000, input.northM ?? 0)),
              2,
            );
      const eastM =
        latDeg !== null
          ? 0
          : refRound(
              Math.max(-10_000_000, Math.min(10_000_000, input.eastM ?? 0)),
              2,
            );
      const rawZ = input.zoomPxPerM ?? 4;
      if (!Number.isFinite(rawZ) || rawZ <= 0) return null;
      const zoomPxPerM = refRound(Math.max(0.00001, Math.min(80, rawZ)), 6);
      const bearingDeg = refWrapBearing(input.bearingDeg ?? 0);
      if (
        latDeg === null &&
        lonDeg === null &&
        northM === 0 &&
        eastM === 0 &&
        zoomPxPerM === 4 &&
        bearingDeg === 0
      ) {
        return null;
      }
      return { latDeg, lonDeg, northM, eastM, zoomPxPerM, bearingDeg };
    };

    const rng = createSeededRng(0x4d34_0116);
    store.reset();
    store.selectEntity(vehicleId);
    let ref: ViewportSnapshot = {
      ...defaultViewportSnapshot(),
      selectedEntityId: vehicleId,
    };

    let sawCockpitAutoTether = false;
    let sawCockpitClearedByChase = false;
    let sawUntetherClearedCockpit = false;
    let sawPitchClampedLow = false;
    let sawPitchClampedHigh = false;
    let sawGeoCam = false;
    let sawNedCam = false;
    let sawWideSub005Zoom = false;
    let sawEmptyMapLayers = false;
    let sawCollapsedFullMapLayers = false;

    for (let step = 0; step < 220; step += 1) {
      const pick = rng();
      if (pick < 0.16) {
        const on = rng() < 0.65;
        if (
          on &&
          ref.tetheredEntityId === null &&
          ref.selectedEntityId !== null
        ) {
          sawCockpitAutoTether = true;
        }
        store.setCockpitLock(on);
        if (!on) {
          ref = { ...ref, cockpitLock: false };
        } else if (ref.tetheredEntityId !== null) {
          ref = { ...ref, chaseLock: false, cockpitLock: true };
        } else if (ref.selectedEntityId !== null) {
          ref = {
            ...ref,
            tetheredEntityId: ref.selectedEntityId,
            chaseLock: false,
            cockpitLock: true,
          };
        }
      } else if (pick < 0.3) {
        const on = rng() < 0.65;
        if (on && ref.cockpitLock) {
          sawCockpitClearedByChase = true;
        }
        store.setChaseLock(on);
        if (!on) {
          ref = { ...ref, chaseLock: false };
        } else if (ref.tetheredEntityId !== null) {
          ref = { ...ref, cockpitLock: false, chaseLock: true };
        } else if (ref.selectedEntityId !== null) {
          ref = {
            ...ref,
            tetheredEntityId: ref.selectedEntityId,
            cockpitLock: false,
            chaseLock: true,
          };
        }
      } else if (pick < 0.4) {
        const nextTether = rng() < 0.45 ? null : vehicleId;
        if (nextTether === null && ref.cockpitLock) {
          sawUntetherClearedCockpit = true;
        }
        store.tetherEntity(nextTether);
        ref = {
          ...ref,
          tetheredEntityId: nextTether,
          chaseLock: nextTether === null ? false : ref.chaseLock,
          cockpitLock: nextTether === null ? false : ref.cockpitLock,
        };
      } else if (pick < 0.54) {
        if (rng() < 0.45) {
          store.toggleObliquePitch();
          if (ref.cockpitLock) {
            ref = { ...ref, cockpitLock: false, pitchDeg: 35 };
          } else {
            ref = { ...ref, pitchDeg: ref.pitchDeg === 35 ? 0 : 35 };
          }
        } else {
          const rawPitch = Math.floor(rng() * 90) - 12;
          if (rawPitch < 0) sawPitchClampedLow = true;
          if (rawPitch > 60) sawPitchClampedHigh = true;
          store.setPitchDeg(rawPitch);
          ref = {
            ...ref,
            pitchDeg: refRound(Math.max(0, Math.min(60, rawPitch)), 1),
          };
        }
      } else if (pick < 0.74) {
        const sub = rng();
        if (sub < 0.18) {
          store.setCameraPose(null);
          ref = { ...ref, cameraPose: null };
        } else if (sub < 0.6) {
          const zRoll = rng();
          const input = {
            latDeg: (rng() - 0.5) * 140,
            lonDeg: (rng() - 0.5) * 340,
            zoomPxPerM:
              zRoll < 0.25 ? 0.0005 + (zRoll / 0.25) * 0.04 : 0.2 + zRoll * 25,
            bearingDeg: (rng() * 2 - 1) * 200,
          };
          store.setCameraPose(input);
          ref = { ...ref, cameraPose: refModelPose(input) };
          if (ref.cameraPose !== null && ref.cameraPose.latDeg !== null) {
            sawGeoCam = true;
            if (ref.cameraPose.zoomPxPerM < 0.05) {
              sawWideSub005Zoom = true;
            }
          }
        } else {
          const input = {
            northM: (rng() - 0.5) * 800,
            eastM: (rng() - 0.5) * 800,
            zoomPxPerM: 0.5 + rng() * 20,
            bearingDeg: (rng() * 2 - 1) * 200,
          };
          store.setCameraPose(input);
          ref = { ...ref, cameraPose: refModelPose(input) };
          if (ref.cameraPose !== null && ref.cameraPose.latDeg === null) {
            sawNedCam = true;
          }
        }
      } else if (pick < 0.9) {
        if (rng() < 0.2) {
          store.setActiveMapLayers([]);
          ref = { ...ref, activeMapLayers: [] };
          sawEmptyMapLayers = true;
        } else {
          const layer = allMapLayers[Math.floor(rng() * allMapLayers.length)]!;
          store.toggleMapLayer(layer, allMapLayers);
          const cur =
            ref.activeMapLayers !== null
              ? [...ref.activeMapLayers]
              : [...allMapLayers];
          const next = cur.includes(layer)
            ? cur.filter((x) => x !== layer)
            : [...cur, layer].sort();
          const collapsed =
            next.length === allMapLayers.length &&
            next.every((v, idx) => v === allMapLayers[idx]);
          if (collapsed && ref.activeMapLayers !== null) {
            sawCollapsedFullMapLayers = true;
          }
          ref = { ...ref, activeMapLayers: collapsed ? null : next };
        }
      } else {
        store.resetNorthUp();
        ref = {
          ...ref,
          chaseLock: false,
          cockpitLock: false,
          pitchDeg: 0,
          cameraPose:
            ref.cameraPose !== null
              ? refModelPose({ ...ref.cameraPose, bearingDeg: 0 })
              : null,
        };
      }

      const snap = store.snapshot();
      expect(snap).toEqual(ref);
      const hash = store.toUrlHash();
      const parsed = parseViewportHash(hash);
      expect(parsed).toEqual(ref);
      expect(serializeViewportHash(parsed)).toBe(hash);
    }

    expect(sawCockpitAutoTether).toBe(true);
    expect(sawCockpitClearedByChase).toBe(true);
    expect(sawUntetherClearedCockpit).toBe(true);
    expect(sawPitchClampedLow).toBe(true);
    expect(sawPitchClampedHigh).toBe(true);
    expect(sawGeoCam).toBe(true);
    expect(sawNedCam).toBe(true);
    expect(sawWideSub005Zoom).toBe(true);
    expect(sawEmptyMapLayers).toBe(true);
    expect(sawCollapsedFullMapLayers).toBe(true);

    // Explicit camera intent distinguishes absent/non-camera hashes from #ned=0,0,4,0, #cam=, #tether=, and store mutations.
    expect(hasExplicitCameraInHash("")).toBe(false);
    expect(
      hasExplicitCameraInHash(`#mode=pilot&sel=${vehicleId}&declutter=minimal`),
    ).toBe(false);
    expect(hasExplicitCameraInHash("#ned=10,20,0,0")).toBe(false);
    expect(hasExplicitCameraInHash("#cam=999,-122,4,0")).toBe(false);
    expect(hasExplicitCameraInHash("#ned=0,0,4,0")).toBe(true);
    expect(
      hasExplicitCameraInHash("#cam=37.774912,-122.419401,0.02288,0"),
    ).toBe(true);
    expect(hasExplicitCameraInHash(`#tether=${vehicleId}`)).toBe(true);

    const intentStore = createViewportStore();
    expect(intentStore.hasExplicitCamera).toBe(false);
    intentStore.applyUrlHash(`#mode=pilot&sel=${vehicleId}`);
    expect(intentStore.hasExplicitCamera).toBe(false);

    // #ned=0,0,4,0 normalizes cameraPose to null yet records explicit camera intent so initial auto-fit is suppressed.
    intentStore.applyUrlHash("#ned=0,0,4,0");
    expect(intentStore.cameraPose).toBeNull();
    expect(intentStore.hasExplicitCamera).toBe(true);

    intentStore.reset();
    expect(intentStore.hasExplicitCamera).toBe(false);

    intentStore.setCameraPose({
      northM: 0,
      eastM: 0,
      zoomPxPerM: 4,
      bearingDeg: 0,
    });
    expect(intentStore.cameraPose).toBeNull();
    expect(intentStore.hasExplicitCamera).toBe(true);

    intentStore.setCameraPose(null);
    expect(intentStore.hasExplicitCamera).toBe(false);

    // Tethering (or Chase/Cockpit auto-tether) sets hasExplicitCamera and untethering retains prior camera intent.
    intentStore.selectEntity(vehicleId);
    intentStore.setChaseLock(true);
    expect(intentStore.tetheredEntityId).toBe(vehicleId);
    expect(intentStore.hasExplicitCamera).toBe(true);
    intentStore.tetherEntity(null);
    expect(intentStore.hasExplicitCamera).toBe(true);

    intentStore.applyUrlHash("");
    expect(intentStore.hasExplicitCamera).toBe(false);
  });

  // spec: cop-ui / Basemap and video-only WebGL2 sensor optics shaders and safety HUD color invariance
  // spec: cop-ui / Screen-space contact reticle, range/bearing callouts, and scale-aware LOD/density declutter overlay
  it("round-trips optics preset, FLIR ramp, contrast, gain, and 0-100 declutter density in URL hash and sanitizes malformed values", () => {
    const store = createViewportStore();
    expect(store.toUrlHash()).toBe("");
    expect(store.opticsPreset).toBe("normal");
    expect(store.flirRamp).toBe("white-hot");
    expect(store.opticsContrast).toBe(1);
    expect(store.opticsGain).toBe(1);
    expect(store.declutterDensity).toBe(0);
    expect(store.declutter).toBe("none");

    // Intermediate density 75% maps declutter -> "minimal" and serializes as declutter=75.
    store.setDeclutterDensity(75);
    expect(store.declutterDensity).toBe(75);
    expect(store.declutter).toBe("minimal");
    store.setOpticsPreset("flir");
    store.setFlirRamp("ironbow");
    store.setOpticsContrast(1.45);
    store.setOpticsGain(0.8);
    expect(store.toUrlHash()).toBe(
      "#declutter=75&optics=flir&ramp=ironbow&contrast=1.45&gain=0.8",
    );

    const hydrated = createViewportStore({ initialHash: store.toUrlHash() });
    expect(hydrated.snapshot()).toEqual(store.snapshot());

    // cycleDeclutter advances from 75 -> 100 (tactical) -> 0 (none) -> 50 (minimal).
    store.cycleDeclutter();
    expect(store.declutterDensity).toBe(100);
    expect(store.declutter).toBe("tactical");
    store.cycleDeclutter();
    expect(store.declutterDensity).toBe(0);
    expect(store.declutter).toBe("none");
    store.setDeclutterDensity(25);
    expect(store.declutter).toBe("none");
    store.cycleDeclutter();
    expect(store.declutterDensity).toBe(50);
    expect(store.declutter).toBe("minimal");

    // Malformed optics/ramp/contrast/gain/declutter sanitize safely.
    const bad = parseViewportHash(
      "#optics=xray&ramp=neon&contrast=abc&gain=NaN&declutter=150",
    );
    expect(bad).toEqual(defaultViewportSnapshot());

    // Out-of-range numeric contrast/gain clamp cleanly to [0.5, 2.0].
    const clamped = parseViewportHash("#contrast=0.1&gain=9.5");
    expect(clamped.opticsContrast).toBe(0.5);
    expect(clamped.opticsGain).toBe(2);

    // Seeded generated property check across optics + declutterDensity transitions.
    const rng = createSeededRng(0x430971c5);
    store.reset();
    let ref: ViewportSnapshot = defaultViewportSnapshot();
    let sawIntermediateDensity = false;
    let sawAllPresets = new Set<OpticsPreset>();
    let sawAllRamps = new Set<FlirRamp>();

    for (let i = 0; i < 160; i += 1) {
      const op = rng();
      if (op < 0.25) {
        const preset =
          OPTICS_PRESETS[Math.floor(rng() * OPTICS_PRESETS.length)]!;
        sawAllPresets.add(preset);
        store.setOpticsPreset(preset);
        ref = { ...ref, opticsPreset: preset };
      } else if (op < 0.45) {
        const ramp = FLIR_RAMPS[Math.floor(rng() * FLIR_RAMPS.length)]!;
        sawAllRamps.add(ramp);
        store.setFlirRamp(ramp);
        ref = { ...ref, flirRamp: ramp };
      } else if (op < 0.65) {
        const c = Math.round((0.2 + rng() * 2.4) * 100) / 100;
        const g = Math.round((0.2 + rng() * 2.4) * 100) / 100;
        store.setOpticsContrast(c);
        store.setOpticsGain(g);
        ref = {
          ...ref,
          opticsContrast: clampOpticsContrast(c),
          opticsGain: clampOpticsGain(g),
        };
      } else if (op < 0.85) {
        const d = Math.floor(rng() * 101);
        if (d > 0 && d < 100 && d !== 50) {
          sawIntermediateDensity = true;
        }
        store.setDeclutterDensity(d);
        ref = {
          ...ref,
          declutterDensity: d,
          declutter: declutterPresetFromDensity(d),
        };
      } else {
        store.cycleDeclutter();
        const nextD = nextDeclutterDensity(ref.declutterDensity);
        ref = {
          ...ref,
          declutterDensity: nextD,
          declutter: declutterPresetFromDensity(nextD),
        };
      }
      expect(store.snapshot()).toEqual(ref);
      const hash = store.toUrlHash();
      const parsed = parseViewportHash(hash);
      expect(parsed).toEqual(ref);
      expect(serializeViewportHash(parsed)).toBe(hash);
    }

    expect(sawIntermediateDensity).toBe(true);
    expect(sawAllPresets.size).toBe(OPTICS_PRESETS.length);
    expect(sawAllRamps.size).toBe(FLIR_RAMPS.length);
  });

  // spec: cop-ui / Three-step sans/mono typography, control-role grammar, WCAG 2.2 AA Dark and Daylight themes, target sizing, and single-task narrow layout
  it("tracks uiTheme (defaulting to prefers-contrast: more with session override and zero localStorage or URL hash churn), prefersReducedMotion, and >= 4.5:1 WCAG 2.2 AA Dark/Daylight DOM and canvas pairs", () => {
    const writes: Array<[string, string]> = [];
    const storage: ShortcutStorageLike = {
      getItem: () => null,
      setItem: (k, v) => {
        writes.push([k, v]);
      },
    };

    const defaultStore = createViewportStore({ storage });
    expect(defaultStore.uiTheme).toBe("dark");
    expect(defaultStore.uiThemeOverride).toBeNull();
    expect(defaultStore.prefersReducedMotion).toBe(false);
    expect(defaultStore.toUrlHash()).toBe("");

    // Live OS prefers-contrast: more switches default uiTheme when no session override is set.
    defaultStore.setSystemPrefersHighContrast(true);
    expect(defaultStore.uiTheme).toBe("daylight");
    expect(defaultStore.uiThemeOverride).toBeNull();
    expect(defaultStore.toUrlHash()).toBe("");
    expect(writes).toHaveLength(0);

    // Operator session override takes precedence over OS prefers-contrast changes without touching storage or URL hash.
    defaultStore.toggleUiTheme();
    expect(defaultStore.uiTheme).toBe("dark");
    expect(defaultStore.uiThemeOverride).toBe("dark");
    defaultStore.setSystemPrefersHighContrast(true);
    expect(defaultStore.uiTheme).toBe("dark");
    defaultStore.setSystemPrefersHighContrast(false);
    expect(defaultStore.uiTheme).toBe("dark");

    defaultStore.toggleUiTheme();
    expect(defaultStore.uiTheme).toBe("daylight");
    expect(defaultStore.uiThemeOverride).toBe("daylight");
    expect(defaultStore.toUrlHash()).toBe("");
    expect(writes).toHaveLength(0);

    // Clearing override returns precedence to live OS prefers-contrast; reset() clears override too.
    defaultStore.setSystemPrefersHighContrast(true);
    defaultStore.setUiTheme(null);
    expect(defaultStore.uiThemeOverride).toBeNull();
    expect(defaultStore.uiTheme).toBe("daylight");
    defaultStore.setUiTheme("dark");
    expect(defaultStore.uiTheme).toBe("dark");
    defaultStore.reset();
    expect(defaultStore.uiThemeOverride).toBeNull();
    expect(defaultStore.uiTheme).toBe("daylight");

    // Initial high-contrast & reduced-motion constructor flags hydrate cleanly with zero URL hash churn.
    const hcReducedStore = createViewportStore({
      initialSystemPrefersHighContrast: true,
      initialPrefersReducedMotion: true,
    });
    expect(hcReducedStore.uiTheme).toBe("daylight");
    expect(hcReducedStore.prefersReducedMotion).toBe(true);
    hcReducedStore.setPrefersReducedMotion(false);
    expect(hcReducedStore.prefersReducedMotion).toBe(false);
    hcReducedStore.setPrefersReducedMotion(true);
    expect(hcReducedStore.prefersReducedMotion).toBe(true);
    expect(hcReducedStore.toUrlHash()).toBe("");

    // Independent WCAG 2.2 relative luminance & contrast ratio oracle (W3C WCAG 2.2 § 1.4.3).
    const oracleContrast = (fgHex: string, bgHex: string): number => {
      const toLinear = (hex2: string): number => {
        const s = Number.parseInt(hex2, 16) / 255;
        return s <= 0.04045 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4;
      };
      const lum = (hex: string): number => {
        const h = hex.replace(/^#/, "");
        return (
          0.2126 * toLinear(h.slice(0, 2)) +
          0.7152 * toLinear(h.slice(2, 4)) +
          0.0722 * toLinear(h.slice(4, 6))
        );
      };
      const l1 = lum(fgHex);
      const l2 = lum(bgHex);
      return (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
    };

    const blendRgbaOverHex = (
      rgba: readonly [number, number, number, number],
      bgHex: string,
    ): string => {
      const h = bgHex.replace(/^#/, "");
      const br = Number.parseInt(h.slice(0, 2), 16);
      const bg = Number.parseInt(h.slice(2, 4), 16);
      const bb = Number.parseInt(h.slice(4, 6), 16);
      const a = rgba[3];
      const mix = (fg: number, b: number) =>
        Math.round(fg * a + b * (1 - a))
          .toString(16)
          .padStart(2, "0");
      return `#${mix(rgba[0], br)}${mix(rgba[1], bg)}${mix(rgba[2], bb)}`;
    };

    for (const theme of UI_THEMES) {
      const p = resolveCanvasThemePalette(theme);
      // Reserved safety stroke hues stay strictly invariant across both themes.
      expect(p.statusErrorStroke).toBe("#ef4444");
      expect(p.statusWarningStroke).toBe("#f59e0b");
      expect(p.statusSuccessStroke).toBe("#22c55e");

      const surfaces = [
        p.surfacePrimary,
        p.surfaceSecondary,
        p.surfaceElevated,
        p.surfaceInset,
      ];
      const domTexts = [
        p.textPrimary,
        p.textSecondary,
        p.textMuted,
        p.statusErrorText,
        p.statusWarningText,
        p.statusSuccessText,
        p.statusInfoText,
      ];
      for (const bg of surfaces) {
        for (const fg of domTexts) {
          const ratio = oracleContrast(fg, bg);
          expect(computeWcagContrastRatio(fg, bg)).toBeCloseTo(ratio, 6);
          expect(
            ratio,
            `${theme} DOM text ${fg} on ${bg} = ${ratio.toFixed(2)}:1`,
          ).toBeGreaterThanOrEqual(4.5);
        }
      }

      // Blended status tint fills (error, warning, success, info) over secondary card surface.
      const statusTintPairs: ReadonlyArray<
        readonly [string, readonly [number, number, number, number]]
      > =
        theme === "dark"
          ? [
              [p.statusErrorText, [239, 68, 68, 0.16]],
              [p.statusWarningText, [245, 158, 11, 0.16]],
              [p.statusSuccessText, [34, 197, 94, 0.16]],
              [p.statusInfoText, [56, 189, 248, 0.16]],
            ]
          : [
              [p.statusErrorText, [220, 38, 38, 0.12]],
              [p.statusWarningText, [217, 119, 6, 0.14]],
              [p.statusSuccessText, [22, 163, 74, 0.12]],
              [p.statusInfoText, [2, 132, 199, 0.12]],
            ];
      for (const [fg, rgba] of statusTintPairs) {
        for (const baseSurface of [
          p.surfacePrimary,
          p.surfaceSecondary,
          p.surfaceElevated,
        ]) {
          const blendedBg = blendRgbaOverHex(rgba, baseSurface);
          expect(
            oracleContrast(fg, blendedBg),
            `${theme} status tint ${fg} on ${blendedBg} (over ${baseSurface})`,
          ).toBeGreaterThanOrEqual(4.5);
        }
      }

      // Painted Canvas2D & Sigma foreground/background pairs across TacticalCanvas, VehicleHud, BenchWorkspace, and Sigma.
      const canvasPairs: ReadonlyArray<readonly [string, string, string]> = [
        ["gridRangeLabel", p.gridRangeLabelText, p.gridSurfaceFill],
        ["gridRangeLabelBg", p.gridRangeLabelText, p.gridRangeLabelBg],
        ["gridNorth", p.gridNorthText, p.gridSurfaceFill],
        ["hudCalloutPrimary", p.hudCalloutPrimaryText, p.hudCalloutBg],
        ["hudCalloutSecondary", p.hudCalloutSecondaryText, p.hudCalloutBg],
        ["hudCalloutMuted", p.textMuted, p.hudCalloutBg],
        ["pfdUnavailable", p.pfdUnavailableText, p.pfdUnavailableBg],
        ["pfdTapeText", p.pfdTapeText, p.pfdTapeBg],
        ["pfdStaleText", p.pfdStaleText, p.pfdStalePillBg],
        ["scopeTitle", p.scopeTitleText, p.scopeBandBg],
        ["scopeWaiting", p.scopeWaitingText, p.scopeBandBg],
        ["scopeAxis", p.scopeAxisText, p.scopeBandBg],
        ["scopeSeriesSky", p.scopeSeries.sky, p.scopeBandBg],
        ["scopeSeriesViolet", p.scopeSeries.violet, p.scopeBandBg],
        ["scopeSeriesCyan", p.scopeSeries.cyan, p.scopeBandBg],
        ["scopeSeriesBlue", p.scopeSeries.blue, p.scopeBandBg],
        ["scopeSeriesPurple", p.scopeSeries.purple, p.scopeBandBg],
        ["scopeSeriesIndigo", p.scopeSeries.indigo, p.scopeBandBg],
        ["missionDraftOnGrid", p.missionDraftStroke, p.gridSurfaceFill],
        ["missionDraftOnPill", p.missionDraftStroke, p.hudCalloutBg],
        ["missionCandidateOnGrid", p.missionCandidateStroke, p.gridSurfaceFill],
        ["missionCandidateOnPill", p.missionCandidateStroke, p.hudCalloutBg],
        [
          "missionRemainingOnGrid",
          p.missionCommittedRemainingStroke,
          p.gridSurfaceFill,
        ],
        [
          "missionRemainingOnPill",
          p.missionCommittedRemainingStroke,
          p.hudCalloutBg,
        ],
        [
          "missionReachedOnGrid",
          p.missionCommittedReachedStroke,
          p.gridSurfaceFill,
        ],
        [
          "missionReachedOnPill",
          p.missionCommittedReachedStroke,
          p.hudCalloutBg,
        ],
        [
          "missionActiveRingOnGrid",
          p.missionCommittedActiveRingStroke,
          p.gridSurfaceFill,
        ],
        ["sigmaLabel", p.sigmaLabelText, p.sigmaStageBg],
        ["sigmaHover", p.sigmaHoverText, p.sigmaHoverPillFill],
      ];
      for (const [name, fg, bg] of canvasPairs) {
        const ratio = oracleContrast(fg, bg);
        expect(
          ratio,
          `${theme} canvas ${name} (${fg} on ${bg}) = ${ratio.toFixed(2)}:1`,
        ).toBeGreaterThanOrEqual(4.5);
      }

      // Independent RGB->HSL hue-band oracle: mission route tokens must never use reserved safety red/amber/green hues.
      const hueDegFromRgb = (
        r8: number,
        g8: number,
        b8: number,
      ): number | null => {
        const r = r8 / 255;
        const g = g8 / 255;
        const b = b8 / 255;
        const max = Math.max(r, g, b);
        const min = Math.min(r, g, b);
        const d = max - min;
        if (d < 1e-6) {
          return null;
        }
        let h: number;
        if (max === r) {
          h = ((g - b) / d) % 6;
        } else if (max === g) {
          h = (b - r) / d + 2;
        } else {
          h = (r - g) / d + 4;
        }
        return (((h * 60) % 360) + 360) % 360;
      };
      const isForbiddenSafetyHue = (hue: number | null): boolean =>
        hue !== null && (hue >= 340 || hue <= 175);

      for (const hex of [
        p.missionDraftStroke,
        p.missionCandidateStroke,
        p.missionCommittedRemainingStroke,
        p.missionCommittedReachedStroke,
        p.missionCommittedActiveRingStroke,
      ]) {
        const lower = hex.toLowerCase();
        expect(["#ef4444", "#f59e0b", "#22c55e"]).not.toContain(lower);
        const raw = lower.replace(/^#/, "");
        const hue = hueDegFromRgb(
          Number.parseInt(raw.slice(0, 2), 16),
          Number.parseInt(raw.slice(2, 4), 16),
          Number.parseInt(raw.slice(4, 6), 16),
        );
        expect(
          isForbiddenSafetyHue(hue),
          `${theme} mission token ${hex} hue=${hue}`,
        ).toBe(false);
      }
      const rgbaMatch =
        /^rgba\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)\s*,\s*([0-9.]+)\s*\)$/.exec(
          p.missionDraftFill,
        );
      expect(rgbaMatch).not.toBeNull();
      const fillHue = hueDegFromRgb(
        Number(rgbaMatch![1]),
        Number(rgbaMatch![2]),
        Number(rgbaMatch![3]),
      );
      expect(isForbiddenSafetyHue(fillHue)).toBe(false);
    }
  });
});
