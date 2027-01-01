// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { describe, expect, it } from "vitest";
import { createSeededRng } from "../stores/test-helpers";
import {
  CLOSE_RANGE_LOD_THRESHOLD_M,
  COMPACT_ZOOM_THRESHOLD_PX_PER_M,
  type OverlayCandidate,
  type ScreenRect,
  clampDeclutterDensity,
  computeRangeAndBearing,
  declutterDensityFromPreset,
  declutterPresetFromDensity,
  formatRangeBearingCallout,
  nextDeclutterDensity,
  placeMissionRouteLabel,
  planScreenSpaceOverlays,
  rectsOverlap,
  resolveEntityLod,
} from "./reticle-lod";

describe("viewport/reticle-lod — frustum culling, < 3 km / zoom LOD, and priority AABB declutter", () => {
  // spec: cop-ui / Screen-space contact reticle, range/bearing callouts, and scale-aware LOD/density declutter overlay
  it("switches LOD cleanly at the 3000 m range boundary, 0.08 px/m zoom threshold, and frustum boundary", () => {
    // Close range + tactical zoom -> articulated.
    expect(
      resolveEntityLod({
        rangeM: 2999.9,
        zoomPxPerM: COMPACT_ZOOM_THRESHOLD_PX_PER_M,
        visible: true,
      }),
    ).toBe("articulated");

    // Exact 3000 m boundary and > 3000 m -> compact tactical symbol.
    expect(
      resolveEntityLod({
        rangeM: CLOSE_RANGE_LOD_THRESHOLD_M,
        zoomPxPerM: 4,
        visible: true,
      }),
    ).toBe("compact");
    expect(
      resolveEntityLod({
        rangeM: 4500,
        zoomPxPerM: 4,
        visible: true,
      }),
    ).toBe("compact");

    // Zoomed-out regional scale (< 0.08 px/m) -> compact even within 3 km.
    expect(
      resolveEntityLod({
        rangeM: 500,
        zoomPxPerM: 0.079,
        visible: true,
      }),
    ).toBe("compact");

    // Off-screen frustum -> culled.
    expect(
      resolveEntityLod({
        rangeM: 120,
        zoomPxPerM: 4,
        visible: false,
      }),
    ).toBe("culled");
    expect(
      resolveEntityLod({
        rangeM: Number.NaN,
        zoomPxPerM: 4,
        visible: true,
      }),
    ).toBe("culled");

    // Independent range/bearing math oracle (N/E/S/W + diagonal).
    expect(computeRangeAndBearing([0, 0], [100, 0])).toEqual({
      rangeM: 100,
      bearingDeg: 0,
    });
    expect(computeRangeAndBearing([0, 0], [0, 250])).toEqual({
      rangeM: 250,
      bearingDeg: 90,
    });
    expect(computeRangeAndBearing([0, 0], [-50, 0])).toEqual({
      rangeM: 50,
      bearingDeg: 180,
    });
    expect(computeRangeAndBearing([0, 0], [0, -80])).toEqual({
      rangeM: 80,
      bearingDeg: 270,
    });
    const diag = computeRangeAndBearing([10, 20], [40, 60]);
    expect(diag.rangeM).toBeCloseTo(50, 6);
    expect(diag.bearingDeg).toBeCloseTo(53.130102, 4);

    expect(formatRangeBearingCallout(142.4, 45)).toBe("142m 045°");
    expect(formatRangeBearingCallout(3250, 270)).toBe("3.3km 270°");
    expect(formatRangeBearingCallout(999.4, 359.8)).toBe("999m 000°");
  });

  // spec: cop-ui / Screen-space contact reticle, range/bearing callouts, and scale-aware LOD/density declutter overlay
  it("maps 0..100 declutter density to presets (0..49 none, 50..99 minimal, 100 tactical) and advances H cleanly", () => {
    expect(clampDeclutterDensity(-10)).toBe(0);
    expect(clampDeclutterDensity(142)).toBe(100);
    expect(clampDeclutterDensity(Number.NaN)).toBe(0);

    expect(declutterPresetFromDensity(0)).toBe("none");
    expect(declutterPresetFromDensity(49)).toBe("none");
    expect(declutterPresetFromDensity(50)).toBe("minimal");
    expect(declutterPresetFromDensity(75)).toBe("minimal");
    expect(declutterPresetFromDensity(99)).toBe("minimal");
    expect(declutterPresetFromDensity(100)).toBe("tactical");

    expect(declutterDensityFromPreset("none")).toBe(0);
    expect(declutterDensityFromPreset("minimal")).toBe(50);
    expect(declutterDensityFromPreset("tactical")).toBe(100);

    // H advances to the next preset above current density, wrapping tactical -> none.
    expect(nextDeclutterDensity(0)).toBe(50);
    expect(nextDeclutterDensity(25)).toBe(50);
    expect(nextDeclutterDensity(49)).toBe(50);
    expect(nextDeclutterDensity(50)).toBe(100);
    expect(nextDeclutterDensity(75)).toBe(100);
    expect(nextDeclutterDensity(99)).toBe(100);
    expect(nextDeclutterDensity(100)).toBe(0);
  });

  // spec: cop-ui / Screen-space contact reticle, range/bearing callouts, and scale-aware LOD/density declutter overlay
  it("enforces priority-ordered AABB occlusion and monotonic density suppression while protecting selected and faulted ownship", () => {
    const candidates: OverlayCandidate[] = [
      // Off-screen entity must be frustum-culled.
      {
        entityId: "boxbotix.local.situational.cop.contact.offscreen",
        isOwnship: false,
        safetyTone: "contact-live",
        isSelected: false,
        isTethered: false,
        isStale: false,
        x: -200,
        y: -200,
        visible: false,
        rangeM: 200,
        bearingDeg: 10,
        primaryLabel: "OFFSCREEN",
      },
      // Selected healthy ownship.
      {
        entityId: "boxbotix.local.robotics.uxs.vehicle.1",
        isOwnship: true,
        safetyTone: "success",
        isSelected: true,
        isTethered: false,
        isStale: false,
        x: 300,
        y: 260,
        visible: true,
        rangeM: 120,
        bearingDeg: 45,
        primaryLabel: "#1 quadcopter",
      },
      // Unselected P4 McuFailsafe faulted ownship overlapping a nearby contact.
      {
        entityId: "boxbotix.local.robotics.uxs.vehicle.2",
        isOwnship: true,
        safetyTone: "error",
        isSelected: false,
        isTethered: false,
        isStale: false,
        x: 420,
        y: 300,
        visible: true,
        rangeM: 350,
        bearingDeg: 120,
        primaryLabel: "#2 rover",
      },
      // Unselected P1 DirectCrsfOverride warning ownship at far range (>= 3 km).
      {
        entityId: "boxbotix.local.robotics.uxs.vehicle.3",
        isOwnship: true,
        safetyTone: "warning",
        isSelected: false,
        isTethered: false,
        isStale: false,
        x: 560,
        y: 340,
        visible: true,
        rangeM: 3200,
        bearingDeg: 210,
        primaryLabel: "#3 surface-boat",
      },
      // Contact sitting right on top of faulted UXS #2 -> must be AABB-occluded even at 0%.
      {
        entityId: "boxbotix.local.situational.cop.contact.overlap",
        isOwnship: false,
        safetyTone: "contact-live",
        isSelected: false,
        isTethered: false,
        isStale: false,
        x: 424,
        y: 302,
        visible: true,
        rangeM: 360,
        bearingDeg: 121,
        primaryLabel: "AIS-OVERLAP",
      },
      // Four spatially separated non-protected contacts across close and far ranges.
      {
        entityId: "boxbotix.local.situational.cop.contact.a",
        isOwnship: false,
        safetyTone: "contact-live",
        isSelected: false,
        isTethered: false,
        isStale: false,
        x: 120,
        y: 120,
        visible: true,
        rangeM: 400,
        bearingDeg: 15,
        primaryLabel: "TRACK-A",
      },
      {
        entityId: "boxbotix.local.situational.cop.contact.b",
        isOwnship: false,
        safetyTone: "contact-live",
        isSelected: false,
        isTethered: false,
        isStale: false,
        x: 120,
        y: 220,
        visible: true,
        rangeM: 900,
        bearingDeg: 75,
        primaryLabel: "TRACK-B",
      },
      {
        entityId: "boxbotix.local.situational.cop.contact.c",
        isOwnship: false,
        safetyTone: "contact-live",
        isSelected: false,
        isTethered: false,
        isStale: false,
        x: 120,
        y: 320,
        visible: true,
        rangeM: 3400,
        bearingDeg: 165,
        primaryLabel: "TRACK-C",
      },
      {
        entityId: "boxbotix.local.situational.cop.contact.d",
        isOwnship: false,
        safetyTone: "contact-muted",
        isSelected: false,
        isTethered: false,
        isStale: true,
        x: 120,
        y: 420,
        visible: true,
        rangeM: 4100,
        bearingDeg: 255,
        primaryLabel: "TRACK-D",
      },
    ];

    const plan0 = planScreenSpaceOverlays(candidates, {
      declutterDensity: 0,
      zoomPxPerM: 2,
    });
    const plan25 = planScreenSpaceOverlays(candidates, {
      declutterDensity: 25,
      zoomPxPerM: 2,
    });
    const plan50 = planScreenSpaceOverlays(candidates, {
      declutterDensity: 50,
      zoomPxPerM: 2,
    });
    const plan75 = planScreenSpaceOverlays(candidates, {
      declutterDensity: 75,
      zoomPxPerM: 2,
    });
    const plan100 = planScreenSpaceOverlays(candidates, {
      declutterDensity: 100,
      zoomPxPerM: 2,
    });

    // Off-screen contact is frustum-culled across all plans.
    expect(plan0.culledCount).toBe(1);
    expect(
      plan0.byEntityId.has("boxbotix.local.situational.cop.contact.offscreen"),
    ).toBe(false);

    // At 0% declutter ("none"), all visible callouts render; at > 0% density,
    // the overlapping lower-priority contact is AABB-occluded behind faulted UXS #2.
    expect(
      plan0.byEntityId.get("boxbotix.local.situational.cop.contact.overlap")
        ?.showCallout,
    ).toBe(true);
    expect(
      plan25.byEntityId.get("boxbotix.local.situational.cop.contact.overlap")
        ?.showCallout,
    ).toBe(false);

    // LOD tier verifies < 3 km articulated vs >= 3 km compact.
    expect(
      plan0.byEntityId.get("boxbotix.local.robotics.uxs.vehicle.1")?.lod,
    ).toBe("articulated");
    expect(
      plan0.byEntityId.get("boxbotix.local.robotics.uxs.vehicle.3")?.lod,
    ).toBe("compact");
    expect(
      plan0.byEntityId.get("boxbotix.local.situational.cop.contact.c")?.lod,
    ).toBe("compact");

    // Protected ownship (selected #1, error #2, warning #3) NEVER lose callout even at 100%.
    for (const plan of [plan0, plan25, plan50, plan75, plan100]) {
      for (const id of [
        "boxbotix.local.robotics.uxs.vehicle.1",
        "boxbotix.local.robotics.uxs.vehicle.2",
        "boxbotix.local.robotics.uxs.vehicle.3",
      ]) {
        expect(plan.byEntityId.get(id)?.showCallout).toBe(true);
        expect(plan.byEntityId.get(id)?.protected).toBe(true);
      }
    }

    // Non-protected callout counts shrink monotonically: 5 (0% all) -> 3 (25%) -> 2 (50%) -> 1 (75%) -> 0 (100%).
    const nonProtShown = (plan: ReturnType<typeof planScreenSpaceOverlays>) =>
      plan.items.filter((i) => !i.protected && i.showCallout).length;
    expect(nonProtShown(plan0)).toBe(5);
    expect(nonProtShown(plan25)).toBe(3);
    expect(nonProtShown(plan50)).toBe(2);
    expect(nonProtShown(plan75)).toBe(1);
    expect(nonProtShown(plan100)).toBe(0);
  });

  // spec: cop-ui / Screen-space contact reticle, range/bearing callouts, and scale-aware LOD/density declutter overlay
  it("satisfies monotonic callout-set inclusion and pairwise non-overlap across generated dense scenes", () => {
    const rng = createSeededRng(0x43010d);
    const densities = [0, 20, 49, 50, 75, 99, 100];
    let sawOverlapOcclusion = false;
    let sawCompactAndArticulated = false;

    for (let trial = 0; trial < 30; trial += 1) {
      const candidates: OverlayCandidate[] = [];
      for (let i = 0; i < 18; i += 1) {
        const isOwnship = i < 5;
        const safetyTone =
          i === 1
            ? "error"
            : i === 2
              ? "warning"
              : isOwnship
                ? "success"
                : i % 2 === 0
                  ? "contact-live"
                  : "contact-muted";
        candidates.push({
          entityId: isOwnship
            ? `boxbotix.local.robotics.uxs.vehicle.${i + 1}`
            : `boxbotix.local.situational.cop.contact.c${i}`,
          isOwnship,
          safetyTone,
          isSelected: i === 0,
          isTethered: false,
          isStale: !isOwnship && i % 2 === 1,
          x: Math.floor(rng() * 500),
          y: Math.floor(rng() * 320),
          visible: rng() > 0.1,
          rangeM: rng() < 0.5 ? rng() * 2900 : 3000 + rng() * 5000,
          bearingDeg: rng() * 360,
          primaryLabel: isOwnship ? `#${i + 1} uxs` : `CNT-${i}`,
        });
      }

      let prevShownIds: Set<string> | null = null;
      for (const density of densities) {
        const plan = planScreenSpaceOverlays(candidates, {
          declutterDensity: density,
          zoomPxPerM: 1.5,
        });

        const lods = new Set(plan.items.map((item) => item.lod));
        if (lods.has("articulated") && lods.has("compact")) {
          sawCompactAndArticulated = true;
        }
        if (density > 0 && plan.occludedCalloutCount > 0) {
          sawOverlapOcclusion = true;
        }

        // At density > 0, no two non-protected shown callouts may overlap each other or any protected callout.
        if (density > 0) {
          const shownNonProt = plan.items.filter(
            (item) => !item.protected && item.showCallout,
          );
          const shownProt = plan.items.filter((item) => item.protected);
          for (let a = 0; a < shownNonProt.length; a += 1) {
            for (let b = a + 1; b < shownNonProt.length; b += 1) {
              expect(
                rectsOverlap(
                  shownNonProt[a]!.calloutRect,
                  shownNonProt[b]!.calloutRect,
                ),
              ).toBe(false);
            }
            for (const prot of shownProt) {
              expect(
                rectsOverlap(shownNonProt[a]!.calloutRect, prot.calloutRect),
              ).toBe(false);
            }
          }
        }

        // Strict set monotonicity: every callout shown at higher density was also shown at lower density.
        const currentShown = new Set(
          plan.items.filter((i) => i.showCallout).map((i) => i.entityId),
        );
        if (prevShownIds !== null) {
          for (const id of currentShown) {
            expect(prevShownIds.has(id)).toBe(true);
          }
        }
        prevShownIds = currentShown;
      }
    }

    expect(sawOverlapOcclusion).toBe(true);
    expect(sawCompactAndArticulated).toBe(true);
  });

  // spec: cop-ui / Screen-space contact reticle, range/bearing callouts, and scale-aware LOD/density declutter overlay
  it("aligns occupied AABBs with painted 3-line vehicle height and uncapped contact title width", () => {
    const longContactTitle =
      "MARITIME-HARBOR-PILOT-VESSEL-NORTH-CHANNEL-ALPHA-1";
    const candidates: OverlayCandidate[] = [
      // Protected 3-line vehicle at (200, 200): painted text spans y-14..y+26 (height 40).
      {
        entityId: "boxbotix.local.robotics.uxs.vehicle.1",
        isOwnship: true,
        safetyTone: "error",
        isSelected: true,
        isTethered: false,
        isStale: false,
        x: 200,
        y: 200,
        visible: true,
        rangeM: 120,
        bearingDeg: 45,
        primaryLabel: "#1 quadcopter",
        secondaryLabel: "123.4m/s · 1234.5m",
      },
      // Contact whose callout starts at y-12 = 222 overlaps the vehicle's 3rd painted line (y+23..y+26 + 4px pad = 230).
      {
        entityId: "boxbotix.local.situational.cop.contact.below-third-line",
        isOwnship: false,
        safetyTone: "contact-live",
        isSelected: false,
        isTethered: false,
        isStale: false,
        x: 200,
        y: 234,
        visible: true,
        rangeM: 250,
        bearingDeg: 90,
        primaryLabel: "OVERLAP-LINE3",
      },
      // Contact cleanly below the vehicle's 3-line footprint (y-12 = 248 > 230) stays unobstructed.
      {
        entityId: "boxbotix.local.situational.cop.contact.clear-below",
        isOwnship: false,
        safetyTone: "contact-live",
        isSelected: false,
        isTethered: false,
        isStale: false,
        x: 200,
        y: 260,
        visible: true,
        rangeM: 300,
        bearingDeg: 100,
        primaryLabel: "CLEAR-BELOW",
      },
      // Long contact title > 220px wide (50 chars -> ~358px) must occlude a neighbor placed 260px to its right.
      {
        entityId: "boxbotix.local.situational.cop.contact.long-title",
        isOwnship: false,
        safetyTone: "contact-live",
        isSelected: false,
        isTethered: false,
        isStale: false,
        x: 100,
        y: 420,
        visible: true,
        rangeM: 200,
        bearingDeg: 180,
        primaryLabel: longContactTitle,
      },
      {
        entityId: "boxbotix.local.situational.cop.contact.right-of-long",
        isOwnship: false,
        safetyTone: "contact-live",
        isSelected: false,
        isTethered: false,
        isStale: false,
        x: 380,
        y: 420,
        visible: true,
        rangeM: 500,
        bearingDeg: 185,
        primaryLabel: "COLLIDING-RIGHT",
      },
    ];

    const plan = planScreenSpaceOverlays(candidates, {
      declutterDensity: 1,
      zoomPxPerM: 2,
    });

    const vehicleItem = plan.byEntityId.get(
      "boxbotix.local.robotics.uxs.vehicle.1",
    )!;
    expect(vehicleItem.calloutRect.y).toBe(186);
    expect(vehicleItem.calloutRect.height).toBe(40);
    // Vehicle width reflects the longer secondary telemetry line ("123.4m/s · 1234.5m", 18 chars).
    expect(vehicleItem.calloutRect.width).toBeGreaterThanOrEqual(
      Math.ceil("123.4m/s · 1234.5m".length * 7) + 8,
    );

    expect(
      plan.byEntityId.get(
        "boxbotix.local.situational.cop.contact.below-third-line",
      )?.showCallout,
    ).toBe(false);
    expect(
      plan.byEntityId.get("boxbotix.local.situational.cop.contact.clear-below")
        ?.showCallout,
    ).toBe(true);

    const longContactItem = plan.byEntityId.get(
      "boxbotix.local.situational.cop.contact.long-title",
    )!;
    expect(longContactItem.calloutRect.width).toBeGreaterThan(220);
    expect(longContactItem.showCallout).toBe(true);
    expect(
      plan.byEntityId.get(
        "boxbotix.local.situational.cop.contact.right-of-long",
      )?.showCallout,
    ).toBe(false);
  });

  // spec: cop-ui / Screen-space contact reticle, range/bearing callouts, and scale-aware LOD/density declutter overlay
  it("applies single rangeBearingLabel override for self 2-line height, prefixed AABB width, and tethered-reference secondary telemetry at reduced detail", () => {
    const prefixedCollisionLabel = "from #1 (127.0.0.1:14561) · 74m 118°";
    const candidates: OverlayCandidate[] = [
      // Tethered, unselected reference ownship (rangeBearingLabel: ""):
      // 2-line height 27 (y-14..y+13) and showSecondaryLine === true even at >=50% declutter.
      {
        entityId: "boxbotix.local.robotics.uxs.vehicle.v4-127-0-0-1-p14561-s1",
        isOwnship: true,
        safetyTone: "success",
        isSelected: false,
        isTethered: true,
        isStale: false,
        x: 200,
        y: 200,
        visible: true,
        rangeM: 0,
        bearingDeg: 0,
        primaryLabel: "#1 quadcopter",
        secondaryLabel: "0.0m/s · 30.0m",
        rangeBearingLabel: "",
      },
      // Contact at y=234 (top y-12 = 222): previously occluded by 3-line height 40 (bottom+pad = 230),
      // now unobstructed under 2-line self height 27 (186 + 27 + 4 = 217 < 222)!
      {
        entityId: "boxbotix.local.situational.cop.contact.below-self-two-line",
        isOwnship: false,
        safetyTone: "contact-live",
        isSelected: false,
        isTethered: false,
        isStale: false,
        x: 200,
        y: 234,
        visible: true,
        rangeM: 85,
        bearingDeg: 90,
        primaryLabel: "CLEAR-BELOW-SELF",
        rangeBearingLabel: "from #1 (127.0.0.1:14561) · 85m 090°",
      },
      // Selected relative vehicle with wide colliding-endpoint prefix (36 chars -> width 260 px).
      {
        entityId: "boxbotix.local.robotics.uxs.vehicle.v4-127-0-0-1-p14562-s2",
        isOwnship: true,
        safetyTone: "success",
        isSelected: true,
        isTethered: false,
        isStale: false,
        x: 100,
        y: 360,
        visible: true,
        rangeM: 74,
        bearingDeg: 118,
        primaryLabel: "#2 rover",
        secondaryLabel: "2.4m/s · 0.0m",
        rangeBearingLabel: prefixedCollisionLabel,
      },
      // Contact 200px right of #2 rover: clear of "#2 rover" / "2.4m/s · 0.0m" (~100px),
      // but occluded by the 260px prefixed separation line!
      {
        entityId: "boxbotix.local.situational.cop.contact.occluded-by-prefix",
        isOwnship: false,
        safetyTone: "contact-live",
        isSelected: false,
        isTethered: false,
        isStale: false,
        x: 310,
        y: 370,
        visible: true,
        rangeM: 210,
        bearingDeg: 140,
        primaryLabel: "RIGHT-OF-PREFIX",
        rangeBearingLabel: "from #1 (127.0.0.1:14561) · 210m 140°",
      },
      // Unanchored fallback candidate omitting rangeBearingLabel -> uses default formatter.
      {
        entityId: "boxbotix.local.situational.cop.contact.unanchored",
        isOwnship: false,
        safetyTone: "contact-live",
        isSelected: false,
        isTethered: false,
        isStale: false,
        x: 520,
        y: 120,
        visible: true,
        rangeM: 142.4,
        bearingDeg: 45,
        primaryLabel: "UNANCHORED",
      },
    ];

    const plan1 = planScreenSpaceOverlays(candidates, {
      declutterDensity: 1,
      zoomPxPerM: 2,
    });
    const plan50 = planScreenSpaceOverlays(candidates, {
      declutterDensity: 50,
      zoomPxPerM: 2,
    });
    const plan100 = planScreenSpaceOverlays(candidates, {
      declutterDensity: 100,
      zoomPxPerM: 2,
    });

    const self50 = plan50.byEntityId.get(
      "boxbotix.local.robotics.uxs.vehicle.v4-127-0-0-1-p14561-s1",
    )!;
    const self100 = plan100.byEntityId.get(
      "boxbotix.local.robotics.uxs.vehicle.v4-127-0-0-1-p14561-s1",
    )!;
    expect(self50.rangeBearingLabel).toBe("");
    expect(self50.calloutRect.height).toBe(27);
    expect(self50.showCallout).toBe(true);
    expect(self50.showSecondaryLine).toBe(true);
    expect(self100.showCallout).toBe(true);
    expect(self100.showSecondaryLine).toBe(true);

    // Contact sitting in the omitted 3rd-line space below 2-line self is unobstructed at 1% declutter.
    expect(
      plan1.byEntityId.get(
        "boxbotix.local.situational.cop.contact.below-self-two-line",
      )?.showCallout,
    ).toBe(true);

    // Wide prefixed separation label widens #2 rover's AABB and occludes the contact 210px to its right.
    const veh2 = plan1.byEntityId.get(
      "boxbotix.local.robotics.uxs.vehicle.v4-127-0-0-1-p14562-s2",
    )!;
    expect(veh2.rangeBearingLabel).toBe(prefixedCollisionLabel);
    expect(veh2.calloutRect.height).toBe(40);
    expect(veh2.calloutRect.width).toBe(
      Math.ceil(prefixedCollisionLabel.length * 7) + 8,
    );
    expect(
      plan1.byEntityId.get(
        "boxbotix.local.situational.cop.contact.occluded-by-prefix",
      )?.showCallout,
    ).toBe(false);

    // Unanchored fallback candidate uses formatRangeBearingCallout(142.4, 45) -> "142m 045°" when shown, and suppresses at 100% density.
    const unanchored1 = plan1.byEntityId.get(
      "boxbotix.local.situational.cop.contact.unanchored",
    )!;
    expect(unanchored1.rangeBearingLabel).toBe("142m 045°");
    expect(unanchored1.showCallout).toBe(true);
    expect(
      plan100.byEntityId.get(
        "boxbotix.local.situational.cop.contact.unanchored",
      )?.showCallout,
    ).toBe(false);
  });

  // spec: cop-ui / Convex boustrophedon survey generation, 2D SITL mission planning drawer, and live progress overlay
  it("places mission route labels clear of vehicle/contact callouts, symbol reticles, canvas bounds, and earlier route badges across named collisions and seeded multi-label scenes", () => {
    // Independent axis-aligned interval overlap oracle (derived directly from half-open intervals, not rectsOverlap).
    const oracleBoxesIntersect = (
      a: ScreenRect,
      b: ScreenRect,
      pad = 0,
    ): boolean => {
      const aLeft = a.x - pad;
      const aRight = a.x + a.width + pad;
      const aTop = a.y - pad;
      const aBottom = a.y + a.height + pad;
      return (
        Math.max(aLeft, b.x) < Math.min(aRight, b.x + b.width) &&
        Math.max(aTop, b.y) < Math.min(aBottom, b.y + b.height)
      );
    };

    // 1. Unobstructed waypoint keeps compact right-above placement and drawHudTextBacking coordinates.
    const unobstructed = placeMissionRouteLabel({
      anchorX: 200,
      anchorY: 220,
      boxWidthPx: 52,
      calloutObstacles: [],
      symbolObstacles: [],
      viewportWidthPx: 640,
      viewportHeightPx: 480,
      minTopPx: 48,
    });
    expect(unobstructed.x).toBe(unobstructed.rect.x + 3);
    expect(unobstructed.baselineY).toBe(unobstructed.rect.y + 11);
    expect(unobstructed.rect).toEqual({
      x: 208,
      y: 203,
      width: 52,
      height: 14,
    });

    // 2. Coincident vehicle + active waypoint (300, 200) with 3-line colliding-<host:port> callout and 40x40 reticle:
    //    default right-above (308, 183, 52, 14) collides with both reticle and vehicle callout; placement shifts clear of both!
    const vehicleReticle: ScreenRect = {
      x: 280,
      y: 180,
      width: 40,
      height: 40,
    };
    const vehicleCallouts: ScreenRect[] = [
      { x: 322, y: 185, width: 96, height: 14 },
      { x: 322, y: 199, width: 92, height: 14 },
      { x: 322, y: 213, width: 196, height: 14 },
    ];
    const onVehicle = placeMissionRouteLabel({
      anchorX: 300,
      anchorY: 200,
      boxWidthPx: 92,
      calloutObstacles: vehicleCallouts,
      symbolObstacles: [vehicleReticle],
      viewportWidthPx: 640,
      viewportHeightPx: 480,
      minTopPx: 48,
    });
    for (const obs of vehicleCallouts) {
      expect(oracleBoxesIntersect(onVehicle.rect, obs, 2)).toBe(false);
    }
    expect(oracleBoxesIntersect(onVehicle.rect, vehicleReticle, 2)).toBe(false);

    // 3. Top-toolbar & right-edge clamped waypoint near vehicle still stays inside [4..636, 48..476] and clear of callouts.
    const topRightCallout: ScreenRect = {
      x: 520,
      y: 50,
      width: 110,
      height: 28,
    };
    const edgePlaced = placeMissionRouteLabel({
      anchorX: 626,
      anchorY: 54,
      boxWidthPx: 64,
      calloutObstacles: [topRightCallout],
      symbolObstacles: [{ x: 495, y: 48, width: 32, height: 32 }],
      viewportWidthPx: 640,
      viewportHeightPx: 480,
      minTopPx: 48,
    });
    expect(edgePlaced.rect.x).toBeGreaterThanOrEqual(4);
    expect(edgePlaced.rect.y).toBeGreaterThanOrEqual(48);
    expect(edgePlaced.rect.x + edgePlaced.rect.width).toBeLessThanOrEqual(636);
    expect(edgePlaced.rect.y + edgePlaced.rect.height).toBeLessThanOrEqual(476);
    expect(oracleBoxesIntersect(edgePlaced.rect, topRightCallout, 2)).toBe(
      false,
    );

    // 4. Generated seeded multi-vehicle + multi-badge property check (64 scenes x 3 route badges = 192 placements):
    const rng = createSeededRng(0x185_c0de);
    for (let scene = 0; scene < 64; scene += 1) {
      const calloutObstacles: ScreenRect[] = [];
      const symbolObstacles: ScreenRect[] = [];
      for (let v = 0; v < 4; v += 1) {
        const vx = 40 + Math.floor(rng() * 540);
        const vy = 64 + Math.floor(rng() * 380);
        const lines = 1 + Math.floor(rng() * 3);
        const cw = 72 + Math.floor(rng() * 120);
        symbolObstacles.push({ x: vx - 20, y: vy - 20, width: 40, height: 40 });
        for (let ln = 0; ln < lines; ln += 1) {
          calloutObstacles.push({
            x: vx + 22,
            y: vy - 15 + ln * 14,
            width: cw,
            height: 14,
          });
        }
      }
      // Place 3 mission badges (active WP, START, END), including deliberate vehicle-coincident anchors.
      const baseAnchor = symbolObstacles[0]!;
      const anchors = [
        { x: baseAnchor.x + 20, y: baseAnchor.y + 20, w: 94 },
        {
          x: baseAnchor.x + 20 + Math.floor((rng() - 0.5) * 30),
          y: baseAnchor.y + 20 + Math.floor((rng() - 0.5) * 30),
          w: 52,
        },
        {
          x: 24 + Math.floor(rng() * 600),
          y: 52 + Math.floor(rng() * 412),
          w: 44,
        },
      ];
      for (const a of anchors) {
        const placed = placeMissionRouteLabel({
          anchorX: a.x,
          anchorY: a.y,
          boxWidthPx: a.w,
          calloutObstacles,
          symbolObstacles,
          viewportWidthPx: 640,
          viewportHeightPx: 480,
          minTopPx: 48,
        });
        expect(placed.x).toBe(placed.rect.x + 3);
        expect(placed.baselineY).toBe(placed.rect.y + 11);
        for (const prior of calloutObstacles) {
          expect(oracleBoxesIntersect(placed.rect, prior, 2)).toBe(false);
        }
        calloutObstacles.push(placed.rect);
      }
    }
  });
});
