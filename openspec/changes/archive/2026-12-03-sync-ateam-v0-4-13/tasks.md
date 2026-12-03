## Approval

- [x] 1.1 Owner approved the proposal and design at the current digest.
  Premise: `.agents/protocol.md:19`. Acceptance: the owner's approval names the current proposal/design digest, and the approval line and hold are updated together.

## Implementation and verification

- [x] 2.1 Update the pin and reconcile all five contracts, skills, adapters (including prepare), protocol, root rules, mirror and OpenSpec config. Premises: `.agents/ateam.json:1`, `AGENTS.md:16`, `.agents/rules-index.md:22`, `openspec/config.yaml:5`. Check the pinned template diff, doctor parity, the rules budget and repository-specific clean-room and gate instructions.
- [x] 2.2 Sync the four host manifests with upstream and preserve local launch constraints. Premises: `.agents/hosts/herdr.toml:12`, `.agents/hosts/enjoy.toml:18`, `.agents/hosts/t3code.toml:20`, `THIRD_PARTY_NOTICES:7`. Check both herdr commands, all four notification paths, effective effort and sandbox arguments. Match SPDX notices, source paths and full upstream SHA.
- [x] 2.3 Confirm zero diff to review policy and run clean-tree verification. Premises: `.agents/review-policy.json:61`, `Taskfile.yml:99`. Acceptance: doctor and task verify pass and CI Required is green at the ready PR head.
- [x] 3.1 Obtain cross-provider APPROVE, promote the spec and archive this change in one docs-only commit. Premises: `.agents/protocol.md:23`, `.agents/protocol.md:59`. Follow coordinator release, required checks and direct owner live-head confirmation before the SHA-pinned merge and worktree cleanup.

At reviewed head `e0eedb6854d6f137fb2af49b2cd0142a252755f9`, [Required](https://github.com/boxbotix/bbops/actions/runs/47135817777) passed the full verification suite and [Merge check](https://github.com/boxbotix/bbops/actions/runs/47139765574) passed after the [independent approval](https://github.com/boxbotix/bbops/pull/68#issuecomment-7383312509). The two non-blocking findings are tracked in #69 and #70.
