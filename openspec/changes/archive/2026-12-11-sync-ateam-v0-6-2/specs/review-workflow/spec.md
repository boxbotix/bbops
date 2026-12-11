## MODIFIED Requirements

### Requirement: Hold-my-beer judge delegation preserves owner-only gate approvals
When `.agents/review-policy.json` sets `"hold_my_beer": true`, `ateam state spec-check` SHALL accept an OpenSpec proposal whose `Judged-by:` line carries the current `ateam state spec-queue` digest while `Approved-by:` is empty, and coordinated runs MAY route eligible non-gate rulings to an independent cross-provider judge. Gate-file pull requests, unopted gate-file proposals, and releases SHALL require the owner's direct approval.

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

### Requirement: Review host selection and result delivery
The harness SHALL select the herdr app launcher for `herdr` and the legacy terminal launcher for `herdr-cli`. Each supported host manifest SHALL use the host-bound notification command to return the review result to the requesting session.

#### Scenario: A reviewer starts on a herdr host
- **WHEN** the requester selects the herdr app or legacy CLI
- **THEN** the selected manifest starts the review using the corresponding client and identifies the reviewer and the return destination for notification

#### Scenario: A reviewer completes on a supported host
- **WHEN** the reviewer on herdr, herdr-cli, or Enjoy submits its review record
- **THEN** its launch instructions route the completion notification through that host to the original requester
