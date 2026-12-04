## Context

- `.agents/ateam.json:1` pins `v0.4.13`. CI installs that pin at `.github/workflows/ci.yml:55`, and both merge-check jobs install it at `.github/workflows/merge-check.yml:55` and `:93`; the gate job checks out the base commit (`merge-check.yml:80`), so this PR is judged by the v0.4.13 binary and later PRs by v0.4.14. Local verification runs the workstation binary through `Taskfile.yml:92` (`ateam doctor --check`).
- Upstream `17fb68ed..4816b3ad` changes nine harness files: three contracts, `.agents/hosts/enjoy.toml`, `.agents/protocol.md`, `.agents/rules-index.md`, `AGENTS.md`, `.github/workflows/merge-check.yml`, and `.github/workflows/gate-files.yml` (absent in bbops, `.agents/protocol.md:7`).
- `.agents/contracts/developer.md:25` carries the upstream `scripts/gate-files.sh <pr>` sentence that v0.4.14 rewrites (#599); `:27` holds the bbops adaptation replacing it with the pathspec check. v0.4.14 also adds a ready-head recovery paragraph after `:9` and asks the handoff at proposal approval to name the gate files `tasks.md` will change.
- `.agents/contracts/judge.md` and `.agents/contracts/coordinator.md` each gain one sentence keeping gate-file proposals with the owner (#608).
- `.agents/hosts/enjoy.toml:23` is the launch tool text; `:15`–`:20` hold the bbops permission-inheritance and effort-floor notes, and `:23` carries the `antigravity` provider mapping. v0.4.14 adds the `origin/HEAD` read fallback for the review skill and reviewer contract (#600).
- `.github/workflows/merge-check.yml:19`–`:20` trigger on every `pull_request` base; v0.4.14 adds `branches: [main]` (#604).
- `AGENTS.md:78` and `.agents/rules-index.md:44` list code-PR paths with only `review-pr` skills; `AGENTS.md:79` and `.agents/rules-index.md:45` list gate files without `Taskfile.yml`. `.agents/protocol.md:59`–`:62` hold the bbops gate-file paragraph and pathspec command. `AGENTS.md` is 13,141 bytes against a 24,000-byte cap.
- `openspec/specs/review-workflow/spec.md:19`–`:28` state the hold-my-beer requirement and its gate-file scenario, naming `.agents/review-policy.json`, `.github/workflows/` and `.agents/hosts/`.
- `THIRD_PARTY_NOTICES:7`–`:8` record the template and host-manifest revision `17fb68ed`. Eighteen tracked files carry `17fb68ed` headers; only the modified ones move.

## Goals / Non-Goals

Clear every doctor violation and the Enjoy warning, and keep the documented gate-file list equal to the pathspec check. Non-goals: `.agents/review-policy.json`, `cmd/ateam/review.go` and `internal/review/` (ateam-internal, absent here), `.github/workflows/gate-files.yml`, issues #69 and #70, and product code.

## Decisions

1. **Sync the nine upstream changes and keep bbops adaptations (recommended).** Port each hunk, keep the clean-room preamble, the GitHub-only gate-file flow, the Enjoy effort floor, provider mapping, `--from` and permission inheritance, and move only modified files' headers to `4816b3ad`. Cost: a hunk-by-hunk port across eleven files. Alternative: fix only the four doctor findings; cheaper, but leaves the merge-check trigger, judge and coordinator gate-file rules and the code-PR list on v0.4.13 and forecloses doc parity with the gate binary CI now runs. Adopter seam: contributors install v0.4.14; CI follows the pin with no action.
2. **Add `Taskfile.yml` to the gate-file list (recommended).** It decides which gates `Required` runs (`Taskfile.yml:99`–`:110`), so weakening it can pass `Required` without owner sight. Cost: Taskfile edits wait for the owner's head-bound approval. Alternative: leave it out; fewer owner stops, but a PR could drop a gate from `task verify` and merge after peer review only, and the bbops list would diverge from upstream's tested list. Adopter seam: an agent editing `Taskfile.yml` sees `gate-files at <sha>: Taskfile.yml` and stops for the owner; doing nothing on their side is safe.
3. **Widen the code-PR file list in the docs (recommended).** The v0.4.14 gate binary already classifies these paths as code once the pin moves; the docs must say so. Alternative: keep the narrower wording; then the rule tables misstate what `Merge check` enforces. Adopter seam: an instruction-only PR needs `implemented-by:`, `reviewed-by:` and a review record.

## Risks / Trade-offs

This PR touches two gate files and widens what counts as code, so it stops for the owner at both proposal approval and the live head. The pinned-binary switch lands with the merge, so a doctor or gate regression in v0.4.14 surfaces on the next PR; rollback reverts this change and the workstation binary together. Doctor checks contract drift and manifest text, not that a reviewer actually read from `origin/HEAD`.

## Migration Plan

1. Owner approves this packet at the digest `task spec:queue` prints.
2. Port the hunks, headers and notices; run `ateam doctor --check` and `task verify` on a clean tree.
3. Cross-provider APPROVE, docs-only archive commit, coordinator release, green `Required` and `Merge check`, then the owner's live-head confirmation and SHA-pinned squash merge.

## Open Questions

None beyond approval: the issue fixes the release, scope and gate-file additions, and each decision above takes the issue's wording.
