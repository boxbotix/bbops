# Establish three-step sans/mono hierarchy, control-role grammar, WCAG AA Dark and Daylight themes, target sizing, single-task mobile layout, and plain-English workspace polish

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When rendering labels, headings, status indicators, and controls across all four workspaces, use three inherited system sans-serif text sizes for interface copy while reserving tabular monospace for live numeric readouts, coordinates, identifiers, and shortcut keycaps, give passive status badges, on-and-off switches, segmented tabs, and action buttons distinct visual shapes and resting borders so turned-off filters never look like plain text, and size interactive controls to desktop and touch minimums while preserving safety control heights and the fixed single-row fine-pointer safety header, rather than rendering almost every word in tiny monospace with one shared pill outline.
- When displaying interface surfaces and canvas charts or maps indoors or outdoors, preserve vehicle safety stroke hues while using accessible foreground and background contrast pairs for every panel badge and every painted canvas label in both dark and daylight themes including waiting and missing-data notices, default the theme to the system higher-contrast preference with an in-session toggle override in the viewport store while respecting operating-system forced-colors mode independently, and under reduced motion stop or skip background graph layout workers to keep existing or seeded node positions while snapping camera and optics changes on the first frame and keeping safety hold progress fills visible, rather than shipping low-contrast dark-only text, adding browser storage overrides, or running reduced-motion layout passes.
- When opening the station on narrow phone-width screens, present one active task pane at a time using the available pane height with full-width scrollable map drawers, label the visible narrow vehicle surface directly as map or live video while placing the attitude horizon inside the controls pane and restoring the chosen wide layout and its full heading upon returning to wider screens, and keep primary stop, arm, and disarm actions reachable on the single command panel while releasing manual control on leaving controls and preserving desktop-zoom stacked scrolling, rather than stacking all panels over a sliver of map or showing inaccurate split headings on narrow screens.
- When framing sections and engineering tools across the fleet, vehicle, diagnostics, and analysis workspaces, replace internal protocol and storage headings with plain operator English while keeping technical codes in hover tooltips, drive diagnostics chart time ticks, horizontal sample positions, and visible amplitude bounds from one shared rolling timestamp window that leaves unrecorded history blank, default the local sample parameter disclosure closed with baseline source and staged count visible while letting the operator expand or collapse freely with or without drafts, and sync updated labels in the root documentation, rather than leading with implementer jargon, index-stretched sparklines, or auto-opening sample racks.

Track: design (adds one legibility, theme, target-size, and narrow-layout requirement and modifies five existing requirements in `openspec/specs/cop-ui/spec.md`).
Issue: #140
Author: gemini (gemini-4-carbon, medium)
Approved-by:
Judged-by: codex (gpt-6.3-astra, medium) sha256:a12718121692

## Why

From the `#136` human-operator UX review (Claude `#issuecomment-8069142577` `#2`, `#3`, `#5`, `#8`, Codex `#issuecomment-8069329093` `#5`, and owner decision `#issuecomment-8071795251`):
1. 78–95% of visible words use `<= 11 px` monospace, `--ui-text-muted` (`#64748b` on `#101726`, `~3.76:1`), `#ef4444` badge text (`~3.63:1`), and `Diagnostics` canvas waiting/unmeasured `#64748b` on `#0b111e` (`~3.96:1`) miss WCAG 2.2 AA (`4.5:1`), 70–80% of controls are `< 24 px` tall, and status pills, off/on toggles, tabs, and buttons share one pill style.
2. There is no outdoor Daylight / High-Contrast theme or `prefers-contrast` / `prefers-reduced-motion` handling, and at `390×844` stacked panels leave a `238 px` map, push `Disarm` to `y=910`, and clip `Draw` / `Copilot` drawers.
3. Headings across `Fleet`, `Vehicle`, `Diagnostics`, and `Analysis` expose internal terms (`0xB1 MCU`, `Lane 3`, `SKG (16)`, `Ranked Retrieval Hits`, `Grounded Provenance`), `Diagnostics` stripcharts stretch sample indices without time/amplitude scale marks, and the local-only sample parameter rack occupies half of `Diagnostics`.

## What changes

- Define `--ui-font-sans` / `--ui-font-mono`, 3 inherited type sizes (`12 px` / `13 px` / `15 px`), distinct CSS grammar for status badges vs `aria-pressed` toggles vs segmented tabs vs action buttons, and `>= 24 px` fine-pointer desktop / `>= 44 px` coarse-pointer & `<= 480 px` target sizes across `ui/src/styles/colors.css` and workspace components (preserving `#138` safety minima and `#139`'s fixed `60 px` fine-pointer header).
- Preserve `#ef4444`/`#f59e0b`/`#22c55e` safety stroke hues while meeting `>= 4.5:1` WCAG 2.2 AA text/background contrast across DOM and all Canvas2D/Sigma copy (including waiting and missing-data states) in Dark and `:root[data-theme="daylight"]` themes; default `uiTheme` to `prefers-contrast: more` with an in-session `ViewportStore` toggle override (`data-testid="theme-toggle"`) while respecting `forced-colors` independently; and under `prefers-reduced-motion: reduce` stop/skip `LayoutController`'s worker (retaining existing or seeded positions in both graph views), snap Sigma camera zooms and CSS transitions, and settle `OpticsCrossfadeMachine` directly on the target on the first reduced-motion frame (including same-timestamp steps, with `normal` inactive) while preserving `600 ms` hold feedback.
- Add a narrow (`<= 480 px`, `390×844`) single-task layout using available pane height across `CopWorkspace` (`Map` / `Inspector` / `Fleet`), `PilotWorkspace` (`Map / Video` labeled `Vehicle · Map` or `Vehicle · Live Video` + compact `ControlPanel` safety dock vs `Controls` with `VehicleHud` horizon, retaining the selected wide `pilotLayout` and accurate wide heading on return), and `CortexWorkspace` (`Matches` / `Graph` / `Fields`) with full-width scrollable map drawers, keeping `481–899 px` `200%` zoom stacked scroll intact.
- Replace implementer-jargon headings across all four workspaces with plain English, drive `Diagnostics` stripchart ticks (`-15s..0s`), trace `x` positions, and visible Y-amplitude bounds from one `15 s` timestamp window (leaving missing history blank), collapse `Parameter Drafts (Local Sample Only)` closed by default (`bench-tuning-toggle` operator-controlled with visible count and baseline badges, preserving per-vehicle drafts), and sync labels in `README.md`.

## Capabilities

- Modified: `cop-ui` (`openspec/specs/cop-ui/spec.md`)
- Unchanged: Go `/control/*`, `/video/streams`, `/cop/*`, and `0xB1` MAVLink v2 runtime packages; `#...` URL hash schema.

## Impact

- Code, docs & specs: `ui/src/styles/colors.css`, `ui/src/routes/+page.svelte`, `ui/src/lib/stores/viewport.svelte.ts`, `ui/src/lib/viewport/optics/crossfade.ts`, `ui/src/lib/bench/ring-buffer.ts`, `ui/src/lib/skg/{graphology-adapter,sigma-layout}.ts`, `ui/src/lib/components/{WorkspaceShell,AuthorityBanner,FleetFilmstrip,CopWorkspace,PilotWorkspace,TacticalCanvas,ControlPanel,VehicleHud,WhiteboardTools,CopilotPanel,BenchWorkspace,CortexWorkspace,SkgPane}.svelte`, `README.md`, `openspec/specs/cop-ui/spec.md`, Vitest suites, and Playwright E2E suites (`1440×900`, `1280×720`, `1024×768`, `200%` zoom, `390×844`).
- Verification: Vitest unit/component suites, 6-step UI mutation `detection`, Playwright Chromium E2E, `ateam test-spec`, and `task verify` exit `0`.
