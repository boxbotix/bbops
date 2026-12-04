## MODIFIED Requirements

### Requirement: Hold-my-beer judge delegation preserves owner-only gate approvals
When `.agents/review-policy.json` sets `"hold_my_beer": true`, `ateam state spec-check` SHALL accept an OpenSpec proposal whose `Judged-by:` line carries the current `proposal.md` and `design.md` digest while `Approved-by:` is empty, and coordinated runs MAY route eligible non-gate rulings to an independent cross-provider judge. Gate-file pull requests and proposals (`.agents/protocol.md` § 4 *Gate files*) and releases SHALL continue to require the owner's direct approval.

#### Scenario: Proposal judged under hold-my-beer mode
- **WHEN** `.agents/review-policy.json` sets `"hold_my_beer": true` and a proposal carries `Judged-by:` with the current `ateam state spec-queue` digest and no open approval task block
- **THEN** `ateam state spec-check` accepts the change without requiring `Approved-by:` to be filled

#### Scenario: Gate-file edit still stops for the owner
- **WHEN** a pull request modifies `.agents/review-policy.json`, `.github/workflows/`, `.agents/hosts/`, or `Taskfile.yml` while `"hold_my_beer": true` is active
- **THEN** neither a coordinator nor a judge approves the gate-file change and merge waits for cross-provider review plus the owner's head-bound approval

#### Scenario: Gate-file proposal stays with the owner
- **WHEN** a change's `tasks.md` names a gate file, or its developer handoff does not say whether the change touches one, while `"hold_my_beer": true` is active
- **THEN** the coordinator starts no judge for its proposal and a judge asked to rule answers "cannot decide"
