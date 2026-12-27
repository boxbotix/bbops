# Proposal: Raise CI Job Headroom, Cut 2x SwiftShader Raster Load, and Harden E2E Polls (`#154`, `#148`)

Approved-by: cglusky (2026-12-27) sha256:64cf4a26bc35

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When continuous integration runs full-stack checks on hosted runners, allow a longer workflow runtime ceiling and always upload browser failure screenshots and traces even when a timed-out job is cancelled.
- When browser end-to-end tests run in continuous integration under software graphics rendering, render standard workflow suites at normal display density while keeping high-density canvas backing-store verification dedicated to the canvas qualification suite.
- When browser end-to-end tests resize viewports before issuing vehicle commands or sample shader and safety overlay pixels, use density-aware pixel scanning and bounded multi-second observation windows suited to software graphics runners.

## Why

Post-merge main workflow runs hit the twenty-minute single-job timeout twice because Go race tests and compilation consume roughly ten minutes before eighteen software-rendered browser suites begin, leaving no margin when two-core software WebGL rasterization at double display density slows pixel and command-status polls, and job cancellation skips trace uploads.

## What Changes

- **CI workflow headroom and trace capture**: Increase the required workflow timeout budget from twenty to thirty-five minutes and upload browser test results on both failed and cancelled runs (touches gate file `.github/workflows/ci.yml`).
- **Software-rendered display density**: Run continuous-integration browser tests at standard display density by default while explicitly pinning double display density onto the dedicated canvas backing-store qualification scenario.
- **Software-graphics poll hardening**: Settle post-resize command reconciliation (`#148`) and make optics safety-pixel sampling density-aware across one-times and two-times backing stores.

## Capabilities

### Modified Capabilities
- `cop-ui`: Scope explicit double-density backing-store browser verification to the canvas qualification scenario while preserving full-stack headless browser legibility, post-resize command reconciliation, and failure/cancellation trace capture.

## Impact

- Affected files: `.github/workflows/ci.yml` (gate file), `ui/playwright.config.ts`, `ui/e2e/cop-workspace.spec.ts`, `ui/e2e/ui-optics.spec.ts`.
