## ADDED Requirements

### Requirement: Parallel CI verification legs aggregate behind the single Required check
The `CI` GitHub workflow SHALL run static/specification gates (`fmt:check`, `lint`, `spec:check`, `test:spec`, `doctor`), Go `-race` + Vitest tests (`test`), and headless Chromium Playwright suites (`test:e2e`) in parallel jobs on non-draft PRs and `main` pushes, and gate them behind one aggregate `Required` check that succeeds only when every leg succeeds while withholding `Required` on draft PRs.

#### Scenario: Non-draft pull request or main push runs parallel legs behind Required
- **WHEN** a push to `main` or a non-draft pull request triggers the `CI` workflow
- **THEN** the static/specification, Go+Vitest, and Playwright E2E legs execute concurrently with per-leg clean-tree verification (uploading Playwright traces if the E2E leg fails or cancels), and the `Required` job runs after them and succeeds if and only if all three legs report `success`

#### Scenario: Draft pull request withholds the Required check name across all legs
- **WHEN** a draft pull request triggers the `CI` workflow
- **THEN** all three verification legs and the aggregate gate job skip under `(draft, skipped)` display names without publishing a passing `Required` check
