# review-workflow Specification

## Purpose
Define when GitHub evaluates the required merge check as a pull request moves through review and how judge delegation preserves owner-only gate approvals.

## Requirements

### Requirement: Awaiting a review keeps the required merge check pending
The GitHub workflow SHALL reserve the exact required check name for a full review-gate evaluation. On a non-draft PR it SHALL use the base-pinned ateam awaiting probe and run the full gate unless the probe explicitly reports that review is pending.

#### Scenario: Ready code PR awaits its first review
- **WHEN** a ready code PR lacks the reviewer line and has no successful merge check at its current head
- **THEN** the full job is skipped under a different name and the required check remains outstanding

#### Scenario: PR state needs a decision
- **WHEN** the reviewer adds the description line, removes it after a pass at the same head, or the probe cannot determine the state of a ready PR
- **THEN** the workflow runs the full merge check with its required name and reports its actual result

### Requirement: Hold-my-beer judge delegation preserves owner-only gate approvals
When `.agents/review-policy.json` sets `"hold_my_beer": true`, `ateam state spec-check` SHALL accept an OpenSpec proposal whose `Judged-by:` line carries the current `ateam state spec-queue` digest while `Approved-by:` is empty, and coordinated runs MAY route clean non-gate rulings to an independent cross-provider judge (`Yes`, `No`, or wording-only `Yes, with these edits`, one judged continuation per PR). Gate-file PRs and proposals, fourth rejections, and releases SHALL require owner approval.

#### Scenario: Proposal judged under hold-my-beer mode
- **WHEN** `"hold_my_beer": true` is active, `ateam state spec-check` prints no error or warning on the change, and `Judged-by:` carries the current `ateam state spec-queue` digest (written directly on `Yes` or after the same judge checks exact old/new wording pairs on `Ruling: Yes, with these edits`) with the approval hold removed
- **THEN** `ateam state spec-check` accepts the change without requiring `Approved-by:` to be filled

#### Scenario: Later judge round evaluates requested edits without blocking on unintroduced points
- **WHEN** an earlier judge ruling on the same change required revisions and a subsequent judge evaluates the updated OpenSpec documents
- **THEN** the judge verifies each required revision first and blocks on a new point only when the edit introduced it or a real input reaches it, listing any other point under `Non-blocking:` without preventing a `Yes`

#### Scenario: Gate-file edit still stops for the owner
- **WHEN** a pull request modifies `.agents/review-policy.json`, `.github/workflows/`, `.agents/hosts/`, or `Taskfile.yml` while `"hold_my_beer": true` is active
- **THEN** neither a coordinator nor a judge approves the live-head gate-file change and merge waits for cross-provider review plus the owner's head-bound approval

#### Scenario: Coordinator keeps a gate-file proposal with the owner
- **WHEN** `"hold_my_beer": true` is active without `"judge_gate_proposals": true` on the default branch and a proposal's developer handoff names a gate file the change will touch, or does not say whether it will touch one
- **THEN** the coordinator starts no judge for that proposal and stops its unit for the owner

#### Scenario: Judge declines a proposal that plans a gate-file change
- **WHEN** `"judge_gate_proposals": true` is absent or false on the default branch and a judge is asked to rule on a proposal whose `tasks.md` names a path matching the gate paths in `.agents/protocol.md` § 4 *Gate files*
- **THEN** the judge answers "cannot decide" and writes no `Judged-by:` line

#### Scenario: Third-rejection judge separation from implementer and reviewer
- **WHEN** `"hold_my_beer": true` is active and a pull request receives a third `Verdict: REQUEST CHANGES`
- **THEN** the coordinator selects a judge on a third provider when available, or otherwise a model distinct from both runs on a non-implementer provider while `cross_provider` is `true`, stopping for the owner when no run qualifies

#### Scenario: Fourth review rejection stops for the owner
- **WHEN** a pull request already granted a third-rejection judged continuation receives a fourth or later `Verdict: REQUEST CHANGES`
- **THEN** the coordinator starts no further judge for that pull request and stops the unit for the owner

### Requirement: Review host selection and result delivery
The harness SHALL select the herdr app launcher for `herdr` and the legacy terminal launcher for `herdr-cli`. Each supported host manifest SHALL use the host-bound notification command to return the review result to the requesting session.

#### Scenario: A reviewer starts on a herdr host
- **WHEN** the requester selects the herdr app or legacy CLI
- **THEN** the selected manifest starts the review using the corresponding client and identifies the reviewer and the return destination for notification

#### Scenario: A reviewer completes on a supported host
- **WHEN** the reviewer on herdr, herdr-cli, or Enjoy submits its review record
- **THEN** its launch instructions route the completion notification through that host to the original requester

### Requirement: Parallel CI verification legs aggregate behind the single Required check
The `CI` GitHub workflow SHALL run static/specification gates (`fmt:check`, `lint`, `spec:check`, `test:spec`, `doctor`), Go `-race` + Vitest tests (`test`), and headless Chromium Playwright suites (`test:e2e`) in parallel jobs on non-draft PRs and `main` pushes, and gate them behind one aggregate `Required` check that succeeds only when every leg succeeds while withholding `Required` on draft PRs.

#### Scenario: Non-draft pull request or main push runs parallel legs behind Required
- **WHEN** a push to `main` or a non-draft pull request triggers the `CI` workflow
- **THEN** the static/specification, Go+Vitest, and Playwright E2E legs execute concurrently with per-leg clean-tree verification (uploading Playwright traces if the E2E leg fails or cancels), and the `Required` job runs after them and succeeds if and only if all three legs report `success`

#### Scenario: Draft pull request withholds the Required check name across all legs
- **WHEN** a draft pull request triggers the `CI` workflow
- **THEN** all three verification legs and the aggregate gate job skip under `(draft, skipped)` display names without publishing a passing `Required` check
