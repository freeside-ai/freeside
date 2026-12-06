# Comment Drain Closeout: Keep the Tools, Prompt on doc.go Size

## Bottom Line

The owner decided two things on 2026-12-06 (#4085) as the comment drain
closes. The strip and proof tools stay for re-draining instead of being
removed with the drain. A `doc.go` past roughly 150 lines prompts the
reviewer to ask what in it belongs in a test or a name; it is a review
prompt, not a limit.

## Keep the Tools for Re-Draining

Chose to keep `freeside-comment-strip`, `freeside-comment-proof`,
`daemon/internal/gocomment/`, and the Swift tools #4083 builds over
removing them once the drain units on #4031 finish. Enforcement of the
no-comments rule is the AGENTS.md instruction alone: no hook or check
fails on a comment, so comments come back. Re-running the strip tool is
the cheap way to clear them, and the proof tool is what keeps such a
change on a Tier A path at Tier B. Removing the tools would make each
re-drain a hand edit with no proof.

## Prompt on doc.go Size at 150 Lines

The drain moved reasons that no test or name could hold into each
package's `doc.go`, so those files grew. Chose a review prompt at roughly
150 lines over a hard limit or no prompt, matching the plan's size check
in AGENTS.md (What Belongs in the Plan). A hard limit would force cuts
without judgment; no prompt would let `doc.go` become the new home for
every comment. The prompt asks the reviewer what in the file belongs in a
test or a name instead.

At `d706c4342` the prompt flags domain, ward, store, cordon, engine,
cordonhost, and exec. By `318563609` daemoncompose (253 lines) has passed
it too. AGENTS.md lists no packages, because that list goes stale.

Revisit when a hook or check starts failing on comments, since the tools'
reason to stay rests on enforcement being the instruction alone.
