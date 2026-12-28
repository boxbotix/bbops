# Proposal: Split CI into Parallel Verification Legs Behind Aggregate Required Check (`#156`)

Approved-by: cglusky (2026-12-27) sha256:31264a44b961

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When continuous integration runs on non-draft pull requests and default-branch pushes, run static checks, unit and integration tests, and headless browser end-to-end tests concurrently in separate runner jobs gated behind one combined required status check so branch protection and review gates need no configuration changes.
- When each parallel continuous-integration leg prepares its runner environment, install only the language linters, governance binaries, or headless browser packages that specific leg executes while checking clean working-tree invariance inside every leg.

## Why

Even after cutting software-graphics display density in continuous integration, running setup, static analysis, race-enabled backend suites, frontend unit tests, and full-stack browser suites serially inside one job takes fifteen to eighteen minutes per commit and will grow further as milestone work adds live simulator coverage.

## What Changes

- **Parallel verification legs (`.github/workflows/ci.yml` — gate file)**: Split the single monolithic workflow job into three concurrent jobs (static lint and specification checks, backend race and frontend unit tests, and headless browser end-to-end tests with trace uploads on failure or cancellation).
- **Single aggregate required check**: Add a lightweight fan-in job keeping the exact required check display name on non-draft runs (and the draft-skipped display name on draft pull requests) that succeeds only when every upstream leg succeeds.
- **Per-leg tool installation and working-tree cleanliness**: Restrict headless browser downloads to the browser leg and linter/specification tool installs to the static-analysis leg, asserting zero working-tree drift inside each leg while keeping local `task verify` unchanged.

## Capabilities

### Added Capabilities
- `review-workflow`: Parallel continuous-integration verification legs aggregate behind the single required merge status check while withholding the required check name on draft pull requests.

## Impact

- Affected files: `.github/workflows/ci.yml` (gate file) and `openspec/specs/review-workflow/spec.md` (via archive). Local `Taskfile.yml` and active GitHub branch rulesets remain unchanged.
