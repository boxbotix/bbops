## Context

- `.agents/ateam.json:1` pins v0.4.9. CI reads that value at `.github/workflows/ci.yml:55`; local verification invokes the installed binary at `Taskfile.yml:92`. On base e9d9c96, v0.4.13 reports two version violations, three missing prepare files and drift in the developer and reviewer contracts.
- `AGENTS.md:16` names the clean-room authority. `.agents/rules-index.md:22` mirrors the rule-table and size check. `openspec/config.yaml:5` defines the proposal format.
- `.agents/protocol.md:53` and `.agents/contracts/developer.md:21` adapt upstream gate approval to the bbops GitHub workflow. `openspec/specs/review-workflow/spec.md:25` already requires owner confirmation for host changes.
- `.agents/hosts/herdr.toml:12` describes the legacy CLI launch. Its effort floor and Gemini guard start at line 19. Enjoy documents inherited permissions and its effort floor at `.agents/hosts/enjoy.toml:18`; T3 Code documents its floor and Gemini guard at `.agents/hosts/t3code.toml:20`.
- `.agents/review-policy.json:61` selects cross-provider review and agent launch. `THIRD_PARTY_NOTICES:7` records the template revision separately from the host manifest lineage.
- Upstream v0.4.13 resolves to 17fb68ed176cc5ea757fc9a86134ca69e7db0b6b. Its tree contains the prepare skill, both adapters and both herdr manifests.

## Goals / Non-Goals

Align the installed tooling, repository templates and review launch instructions. Keep the change within the harness and its specification. Existing model tiers, effort bands, judge policy and the product build stay outside the migration.

## Decisions

1. **Sync against the pinned release and retain local adaptations (recommended).** Compare all five contracts, canonical skills and adapters, protocol, root rules, mirror and OpenSpec config. Apply relevant upstream changes and retain their provenance. This requires a file-by-file comparison but keeps repository-specific verification and owner approval intact. Contributors install the pinned release; CI consumes the pin automatically. Updating only the files doctor flags costs less but leaves coordination and pickup instructions on the older release and prevents consistent behavior across clients.
2. **Select herdr by client and use the release notification placeholder (recommended).** Install the hc manifest under herdr and move the pane-based launcher to herdr-cli. Use the host-bound notification command in all four manifests, explicit reviewer identity where the launcher needs it, and the unattended workspace-write Codex arguments in both herdr launchers. Carry forward the local high effort floor, supported-provider checks and permission inheritance. This requires reviewing four launch paths. App users select herdr; legacy users select herdr-cli. Keeping the old meaning of herdr avoids that migration but sends app users to the pane launcher and forecloses automatic host selection on the app.

## Risks / Trade-offs

Doctor can check manifest structure and drift. It cannot establish that every host delivered a real review message. Inspect each launch and return command against the pinned source, including the effective model, effort, permissions, sender and destination. Preserve distinct source revisions for unrelated material in the notices.

## Migration Plan

1. Obtain owner approval of this packet at its printed digest.
2. Sync the templates, notices and manifests. Check doctor, OpenSpec and the full clean-tree verification task.
3. Obtain independent cross-provider approval, archive in a docs-only commit, then wait for coordinator release and green required checks. Confirm the owner-approved SHA matches both local HEAD and the remote PR head before posting the gate approval and using the SHA-pinned squash merge.
4. A rollback reverts the harness update as a unit and restores the matching workstation release and legacy host selection.

## Open Questions

The issue settles the release and host names. The remaining owner action is approval of this proposal and design at the digest printed by the queue. Both recommended decisions above implement the issue as written.
