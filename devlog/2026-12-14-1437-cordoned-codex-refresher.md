# Set the Codex Refresher on the Shared Reviewer Config (#4743)

Work unit: #4743. Scope: `daemon/internal/daemoncompose/` and this note.
Tier A: the change decides which reviewer's composition can refresh the Codex
sign-in. Follows `2026-12-10-1846-cordoned-codex-review.md`, which added the
cordoned Codex review.

## Finding

On `prod`, every proof of the cordoned Codex review launch failed with
`subscription host refresh dependencies are required`. The proof and the
review both get their access-only credential from a function that reads the
shared reviewer config, and that config had no refresher. Only the Ward
source had one, set on its own copy. Earlier tests missed it because each
built its config by hand, refresher included.

For a Codex reviewer, the refresher was the only field the Ward source set on
its copy. Nothing else was missing from the shared config.

## Decisions

**Chose the shared reviewer config over a second assignment in the access
function.** Two assignments can drift apart again, which is how this failed.
The Ward source and the access function now read one config.

**Chose `routedReviewerConfig` over `RoutedReviewConfig`.**
`RoutedReviewConfig` also serves the configuration digest and `freesided
preflight`, neither of which refreshes a sign-in. A refresher there would
hand both a way to spend the refresh token.

**Kept the refusal in `acquireCodexReviewAuth`.** It stopped a review that
couldn't refresh its sign-in, which is the safe result.

## What Was Checked

- **The digest doesn't change.** For one fixed config, the review
  configuration digest is the same before and after the change, for a Codex
  and a Claude reviewer, and the same with and without a refresher.
- **The rest of the proof has what it needs.** Read from the daemon's
  composition through the access snapshot, the cordon launch, and the judge,
  nothing else is missing.
- **The newer CLI runs the launch.** The cordoned Codex review was measured
  on `codex-cli 0.172.0`; hosts now run 0.177.4. With a made-up token and a
  local stand-in for the provider, 0.177.4 ran the proof's exact arguments
  and prompt under the cordon's rendered rules. The judge granted all four
  capabilities.

Claims tried against the change:

- **The refresh token could reach a review.** Disproved: the snapshot still
  comes from the function the Ward review uses, which blanks that token, and
  the cordon is handed only the snapshot.
- **A Claude or Antigravity reviewer could gain a refresher.** Disproved by a
  test over all three.
- **Sharing one refresher could race.** Disproved: it holds only an HTTP
  client and an address, and the sign-in's lease already allows one refresh
  at a time.

## Limits

- **No proof has passed with a real sign-in since this change.** The
  stand-in can't show that the provider serves the model or accepts the
  token, or how the model answers.
- **A dead sign-in found by the proof raises no card.** The proof's run id
  names no stored run, so recording the card fails. The proof still refuses.
  Follow-up: #4746.
- **Stopping the daemon during a refresh can cost the sign-in.** The refresh
  request ends with the daemon, the result is unknown, and the identity then
  needs re-enrollment. Ward reviews already carry this risk; now the start
  proof does too, only when the stored token has under two hours left.

Revisit when the access function needs a value the Ward review must not have,
or when something other than a review reads the shared reviewer config.
