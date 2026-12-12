## MODIFIED Requirements

### Requirement: Hold-my-beer judge delegation preserves owner-only gate approvals
When `.agents/review-policy.json` sets `"hold_my_beer": true`, `ateam state spec-check` SHALL accept an OpenSpec proposal whose `Judged-by:` line carries the current `ateam state spec-queue` digest while `Approved-by:` is empty, and coordinated runs MAY route eligible non-gate rulings to an independent cross-provider judge with one judged continuation per pull request. Gate-file pull requests, unopted gate-file proposals, fourth rejections, and releases SHALL require direct owner approval.

#### Scenario: Proposal judged under hold-my-beer mode
- **WHEN** `.agents/review-policy.json` sets `"hold_my_beer": true` and a proposal carries `Judged-by:` with the current `ateam state spec-queue` digest covering `proposal.md`, `design.md`, and any `specs/*/spec.md` deltas and no open approval task block
- **THEN** `ateam state spec-check` accepts the change without requiring `Approved-by:` to be filled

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
