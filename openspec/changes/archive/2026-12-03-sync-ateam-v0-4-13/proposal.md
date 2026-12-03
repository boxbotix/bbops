# Sync the agent harness with ateam v0.4.13

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When contributors prepare a milestone or verify a checkout, give all three agent clients the same preparation instructions and use the workstation release in CI.
- When a review starts in herdr, use the app by default and keep the older terminal launcher available by name. Each supported host sends the review result back to the requester.

Track: design (host manifests control reviewer launch).
Issue: #67
Author: codex (gpt-6.2-astra, high)
Approved-by: coby (2026-12-03) sha256:cf8b3fa98e91

## Why

The repository pins v0.4.9. The v0.4.13 workstation reports seven doctor violations across the pin, the missing prepare skill and adapters, and two review contracts. Its herdr app also uses a different launcher from the one in this checkout.

## What changes

Sync the pin, contracts, canonical skills and adapters, agent rule tables, shared protocol and OpenSpec guidance against C360Studio/ateam at `17fb68ed176cc5ea757fc9a86134ca69e7db0b6b`. Carry forward bbops clean-room rules and GitHub gate-file approval. Record upstream authorship and revision for adapted material.

Install the herdr app and legacy CLI manifests and update Enjoy and T3 Code notification instructions. Retain the local reviewer effort floor, host capability checks and permission limits.

## Capabilities and impact

The review-workflow delta describes host selection and result delivery. This affects contributors, reviewers and CI. Product runtime, review policy and branch protection are outside scope.
