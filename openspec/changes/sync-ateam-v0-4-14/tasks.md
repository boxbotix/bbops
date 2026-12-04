## Approval

- [ ] 1.1 Owner approves the proposal and design at the current digest.
  Hold: OPEN-Q proposal awaits owner approval
  Premise: `.agents/protocol.md:19`. Acceptance: `Approved-by:` names the digest `task spec:queue` prints and the hold is removed in the same edit. Gate files this change will modify: `.agents/hosts/enjoy.toml`, `.github/workflows/merge-check.yml`.

## Implementation and verification

- [ ] 2.1 Bump the pin and port the contract hunks. Premises: `.agents/ateam.json:1`, `.agents/contracts/developer.md:9`, `.agents/contracts/developer.md:25`, `.agents/contracts/developer.md:27`. Acceptance: `ateam doctor --check` reports no version or contract drift; the bbops adaptation paragraph still replaces `scripts/gate-files.sh` with the pathspec check.
- [ ] 2.2 Port the Enjoy `origin/HEAD` fallback and the merge-check `branches: [main]` trigger. Premises: `.agents/hosts/enjoy.toml:23`, `.github/workflows/merge-check.yml:19`. Acceptance: doctor's Enjoy warning is gone; effort floor, `antigravity` mapping, `--from` and permission inheritance are unchanged by diff.
- [ ] 2.3 Widen the code-PR list and add `Taskfile.yml` to the gate-file list and pathspec. Premises: `AGENTS.md:78`, `AGENTS.md:79`, `.agents/rules-index.md:44`, `.agents/rules-index.md:45`, `.agents/protocol.md:59`, `.agents/protocol.md:62`, `openspec/specs/review-workflow/spec.md:26`. Acceptance: the pathspec prints `Taskfile.yml` on a scratch diff touching it; `AGENTS.md` stays under 24,000 bytes and the rule-row counts match.
- [ ] 2.4 Move provenance headers of modified files and `THIRD_PARTY_NOTICES` to `4816b3ad5ac97c32ca1bf6f5f4c265d41587952e`. Premise: `THIRD_PARTY_NOTICES:7`. Acceptance: unchanged upstream files keep `17fb68ed`; `git diff --stat` shows `.agents/review-policy.json` untouched; `task verify` passes on a clean tree.
- [ ] 3.1 Obtain cross-provider APPROVE, promote the spec delta and archive this change in one docs-only commit. Premises: `.agents/protocol.md:23`, `.agents/protocol.md:64`. Acceptance: coordinator release, green `Required` and `Merge check`, owner live-head confirmation, then the SHA-pinned squash merge.
