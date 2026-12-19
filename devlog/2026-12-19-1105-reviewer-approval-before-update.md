# Check Reviewer Approval Before An Update Drains

Chose to have the candidate build check, on its migrated database copy, that
every active trust profile approves the reviewer configuration it would
compose, and to have an update refuse to replace an executing `prod` daemon
before the drain when that check fails. The update steps live in
`app/scripts/mac-update-transaction.sh`, so the source installer and the
release helper (#4884) share the refusal. Rejected leaving the failure
to the post-start comparison, which in #3111's Run J reported it only after
the drain had lifted, when undo-update refuses and three tasks sat with no
driver (#4946).

## The Check Reuses Start's Own Calculation

Chose to run start's own steps on the copy: the stored switches and served
projects (`decideStoredExecution`, `storedRunConfig`), the pinned local agent
tree (`LoadAgentSelection`), the reviewer line and its enrollment
(`ResolveReviewSelection`), and the approval read
(`requireApprovedReviewConfiguration`) under the installed daemon's
unattended launch defaults. Rejected computing the digest in the update
steps or in a second implementation, which would drift from what start
refuses.
Rejected the native-only shortcut in `StoredCodexPinApproval`, which returns
early for any reviewer that isn't the cordoned Codex launch and so wouldn't
catch a change of another reviewer's digest. Rejected a full driver
composition dry run, which probes credentials and host tools and is out of
this unit's scope.

Accepted gap: the check covers the primary reviewer only. Start also refuses
an unapproved shadow review configuration and other composition failures;
those still surface after the drain lifts. A pass also covers only the moment
of the copy, so start keeps its own check.

## Only An Executing Daemon Requires It

Chose a `check-database` flag that an update passes only when a changed
`prod` daemon replaces one that reports it executes. Rejected requiring the
approval on every update: an installation that serves without executing, a
first install, and a stopped daemon must still be able to update, often to
repair the very cause. An owner who accepts losing execution can stop the
daemon and install; with nothing running, there is nothing to protect.

Chose to fail closed when the check can't resolve the reviewer (a tree that
doesn't read, settings that compose no driver) and to say only that the
check could not complete. A refusal stops before the drain and is
recoverable; a false pass reproduces Run J. Both messages are fixed text:
the underlying errors can quote repository names, digests, and paths.

Chose to read execution status before the check and, when it wasn't positive
then, again before the drain, running the reviewer check at that point if the
daemon has begun executing. Rejected reading it once before the check, which
would miss a daemon that starts executing during the copy, and rejected
reading it only before the drain, which would check after the copy was gone.

The release helper decides whether its daemon changed only after the check,
so the early read skips a release whose daemon bytes match the installed
ones. Rejected reading status for such a release before the check: an
unchanged daemon keeps running, and requiring the approval there would
refuse an update that stops no execution. A running same-bytes release whose
registration isn't current is refused before any drain, so only a daemon that
starts after that decision, or a source install whose re-signed daemon
matches the installed bytes, reaches the drain unchecked; the read before the
drain runs the reviewer check for it, at the cost of a second copy.

## Refutation Findings

The author's pass tried to make the check pass where start would refuse. A
disabled project's trust profile still counts, because the approval read
walks every latest profile, so a test pins that case. A tree that doesn't
read or settings that compose no driver fail closed with the unchecked
message. Against the update steps before this change, the new cases fail 24
installer and 5 release-helper assertions: they drain and swap an executing
daemon whose reviewer is unapproved, which reproduces Run J.

The independent pass (Antigravity Gemini 4 Neon, high) found no blocker and
three non-blockers, all fixed. The exported check returned approved for a
launch that wasn't unattended, because the reviewer resolution and approval
read return early outside that mode; it now refuses such a launch. The
installer test cases carried body comments, which the comment rule forbids,
and one stray blank line; both are gone.

After the rebase onto #4884 moved the steps into the shared library, a
second pass on the port found no blocker and three non-blockers, all fixed:
the same-bytes guard had no test, and the identical-daemon release case now
fails without it; the late check's log line misnamed why it ran; and this
note misstated which same-bytes release reaches the drain. With no confirmed
blocker, that round ended pre-push review.

Revisit when start gains another composition gate that updates commonly trip,
such as a shadow review or judgment digest change; then consider a check
that covers composition as a whole.
