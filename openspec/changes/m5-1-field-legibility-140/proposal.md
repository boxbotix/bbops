# Establish three-step sans/mono hierarchy, control-role grammar, WCAG AA Dark and Daylight themes, target sizing, single-task mobile layout, and plain-English workspace polish

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When rendering labels, headings, status indicators, and controls across all four workspaces, use a three-step system sans-serif scale for interface copy while reserving tabular monospace for live numeric readouts, coordinates, identifiers, and shortcut keycaps, give passive status badges, on-and-off switches, segmented tabs, and action buttons distinct visual shapes and resting borders so turned-off filters never look like plain text, and size every interactive control to comfortable desktop and touch minimums without breaking the fixed single-row desktop safety header, rather than rendering almost every word in tiny monospace with one shared pill outline.
- When displaying text and charts indoors or outdoors, raise muted and badge foreground contrast to meet accessibility standards across the default dark palette, add a toggleable outdoor daylight high-contrast palette saved in local browser storage that activates automatically when the operating system requests higher contrast without cluttering shared page addresses, and snap non-essential interface, camera, optics, and graph layout animations immediately when reduced motion is requested while keeping the safety hold progress fill visible, rather than shipping a dim dark-only screen that ignores contrast and motion preferences.
- When opening the station on narrow phone-width screens, present one active task pane at a time in the fleet, vehicle, and analysis views so the map or live video gets full usable height, anchor open map tool drawers across the full map width with internal scrolling so drawers never clip, and keep primary vehicle stop and disarm controls immediately reachable from a compact safety dock on the shared command panel without duplicating hold timers or disturbing wide-screen and desktop-zoom layouts, rather than stacking every toolbar and panel over a sliver of map.
- When framing sections and engineering tools across the fleet, vehicle, diagnostics, and analysis workspaces, replace internal protocol and storage headings with plain operator English while keeping technical codes in hover tooltips, add amplitude and rolling time axis marks to diagnostics telemetry charts, collapse the local-only sample parameter staging rack behind a disclosure by default so live controller health, charts, and vehicle events lead while auto-expanding whenever local edits are staged, and sync the updated workspace labels in the root documentation, rather than leading with implementer jargon, unscaled sparklines, and a half-screen non-actuating parameter rack.

Track: design (adds one legibility, theme, target-size, and narrow-layout requirement and modifies four existing requirements in `openspec/specs/cop-ui/spec.md`).
Issue: #140
Author: gemini (gemini-4-carbon, medium)
Approved-by:

## Why

From the `#136` human-operator UX review (Claude `#issuecomment-8069142577` `#2`, `#3`, `#5`, `#8`, Codex `#issuecomment-8069329093` `#5`, and owner decision `#issuecomment-8071795251`):
1. 78–95% of visible words use `<= 11 px` monospace, `--ui-text-muted` (`#64748b` on `#101726`, `~3.76:1`) and `#ef4444` badge text (`~3.63:1`) miss WCAG 2.2 AA (`4.5:1`), 70–80% of controls are `< 24 px` tall, and passive status pills, off/on toggles, tabs, and action buttons share one pill grammar (off toggles lose their border).
2. There is no outdoor Daylight / High-Contrast theme or `prefers-contrast` / `prefers-reduced-motion` handling, and at `390×844` stacked panels leave a `238 px` map, push `Disarm` to `y=910`, and clip `Draw` / `Copilot` drawers.
3. Headings across `Fleet`, `Vehicle`, `Diagnostics`, and `Analysis` expose internal terms (`0xB1 MCU & Trunk Diagnostics`, `Lane 3 Transition & STATUSTEXT Console`, `SKG (16)`, `Ranked Retrieval Hits`, `Grounded Provenance`), `Diagnostics` stripcharts lack time/amplitude scale marks, and the local-only sample parameter rack occupies half of `Diagnostics`.

## What changes

- Define `--ui-font-sans` / `--ui-font-mono`, a 3-step type scale (`12 px` / `13 px` / `15 px`), distinct CSS grammar for status badges vs `aria-pressed` toggles vs segmented tabs vs action buttons, and `>= 24 px` desktop / `>= 44 px` coarse-pointer & narrow-mobile target heights across `ui/src/styles/colors.css` and workspace components (preserving `#139`'s fixed `60 px` fine-pointer desktop topbar and `#138`'s `>= 32/36 px` command slots).
- Raise dark-theme text/badge contrast to `>= 4.5:1`, add a `:root[data-theme="daylight"]` outdoor Daylight / High-Contrast theme (persisted under `localStorage` `bbops.uiTheme` with `prefers-contrast: more` default and topbar `Daylight` toggle, plus theme-aware Canvas2D/Sigma palettes), and honor `prefers-reduced-motion: reduce` across CSS, WebGL2 optics cross-fade, Sigma camera zoom, and one-shot ForceAtlas2 layout while preserving `600 ms` `Hold to Arm`/`Disarm` progress fills.
- Add a one-task-at-a-time narrow (`<= 480 px`, `390×844`) layout across `CopWorkspace` (`Map` / `Inspector` / `Fleet`), `PilotWorkspace` (`Map / Video` + compact `ControlPanel` primary-safety dock vs full `Controls`), and `CortexWorkspace` (`Matches` / `Graph` / `Fields`), with full-width scrollable `TacticalCanvas` drawers while keeping `481–899 px` (`512×384`, `720×450`) desktop `200%` zoom stacked scroll intact.
- Replace implementer-jargon headings across all four workspaces with plain English, add `Diagnostics` stripchart Y-axis amplitude and `15 s` X-axis (`-15s..0s`) scale marks, collapse `Parameter Drafts (Local Sample Only)` behind a default-closed disclosure (`aria-expanded` auto-opening when `> 0 staged`) so live health leads, and sync labels in `README.md`.

## Capabilities

- Modified: `cop-ui` (`openspec/specs/cop-ui/spec.md`)
- Unchanged: Go `/control/*`, `/video/streams`, `/cop/*`, and `0xB1` MAVLink v2 runtime packages; `#...` URL hash schema.

## Impact

- Code, docs & specs: `ui/src/styles/colors.css`, `ui/src/routes/+page.svelte`, `ui/src/lib/stores/viewport.svelte.ts`, `ui/src/lib/bench/ring-buffer.ts`, `ui/src/lib/skg/{graphology-adapter,sigma-layout}.ts`, `ui/src/lib/components/{WorkspaceShell,AuthorityBanner,FleetFilmstrip,CopWorkspace,PilotWorkspace,TacticalCanvas,ControlPanel,VehicleHud,WhiteboardTools,CopilotPanel,BenchWorkspace,CortexWorkspace,SkgPane}.svelte`, `README.md`, `openspec/specs/cop-ui/spec.md`, Vitest suites, and Playwright E2E suites (`1440×900`, `1280×720`, `1024×768`, `200%` zoom, `390×844`).
- Verification: Vitest unit/component suites, 6-step UI mutation `detection`, Playwright Chromium E2E, `ateam test-spec`, and `task verify` exit `0`.
