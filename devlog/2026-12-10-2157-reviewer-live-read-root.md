# A Reviewer's Live Read Runs in Its Own Container (Plan Revision 161)

Chose recording the root-in-own-container argument over hardening the read,
because the read runs as root inside the reviewer's own container where the
reviewer already runs as root, so a replaced program or a linked parent
directory can return only what the reviewer could already print into its
own output, and every byte still passes the credential scan.

Decider: the owner, 2026-12-10, answering #4434's planning question with
"record". Work unit: #4434. This note supersedes the `#4434 holds the
choice` line in `devlog/2026-12-09-2000-reviewer-live-view.md`, which stays
frozen.

## Evidence

Grounded at `5337a9ce1c39a5b217c57b8d760698300bc989c8` and rechecked at
`6c42d1a0d726295527e01ca042219326bbaf2642`, after #4606:

- **In-container exec read.** `ReadLiveCodexReview` in
  `daemon/internal/ward/live_transcript.go` reads `codexReviewEventsPath`
  (`/freeside-review-output/events.jsonl`) by running
  `liveTranscriptReadScript` (`sh`, `tail`, and `head`) through `ExecRead`
  as root inside the running review container. The script checks
  `[ -L "$p" ]`, which rejects a link only at the last path component,
  follows a linked parent directory, and runs before `tail` opens the
  file, so the reviewer can swap the file for a link after the check.
- **No review launch or image drops root.** None of the three review
  launches (`daemon/internal/ward/codex_review.go`,
  `daemon/internal/ward/claude_review.go`, and
  `daemon/internal/ward/antigravity_review.go`) uses `setpriv`, and none of
  the agent container images under `images/` (`images/agent-codex/Containerfile`,
  `images/agent-claude/Containerfile`, `images/agent-agy/Containerfile`)
  sets `USER`.
- **No running outside-the-container read path.** A review's output is
  collected only after the container stops, by exporting the root
  filesystem (`readCodexReviewOutput` in
  `daemon/internal/ward/codex_review_collection.go`).
- **Named volumes only.** The ward refuses every mount type except named
  volumes (`AllMountTypes` in `daemon/internal/ward/runtime.go`).

## Decision

- **Record the root-in-own-container argument in plan §5.7.** Because the
  read runs as root inside the reviewer's own container, where the reviewer
  also runs as root, it reaches nothing outside that container (no daemon
  state or host credential). A program the reviewer replaced, a directory it
  linked, or a file it swapped after the link check can return only what the
  reviewer could already print into its own output, its credential or home
  included, and every byte still passes the scan. Plan §5.7 already accepts
  that a reviewer's output can carry the credential its run holds (revision
  152). So the read meets the "daemon pulls" condition and grants the
  reviewer nothing.
- **Align Antigravity's live-view wording in plan §5.4 and §14.** The same
  argument covers an Antigravity reviewer's sign-in, so §5.4's invariant
  holds and its wording (and the §14 Antigravity row) now says how.
- **Record the reviewer's residual in plan §14.** The owner accepts the
  revision 161 residual in the "Live view of a running writer or reviewer"
  risk row.
- **Leave the writer's condition unchanged.** The writer's condition in
  §5.7 and §14 is unchanged, and the "daemon pulls" bullet now scopes its
  no-change, no-link, and no-credential terms to the writer, whose read
  meets them since #4414. The shadow reviewer's view stays out of scope
  (#4429).

## Rejected Options

- **Dropping the reviewer's root in all three review launches.** A Tier A
  change across Codex, Claude, and Antigravity review launches that
  protects nothing new while the reviewer already holds its credential and
  home in the container and can print them into its own output.
- **Reusing the writer's read-only reader mount for the reviewer.** Since
  #4414 (PR #4606), the writer's read runs a static reader from a per-run
  read-only volume mounted directly under `/`, and no ward container can
  hold `CAP_SYS_ADMIN` to remount it (`daemon/internal/ward/doc.go`), so
  the remount question this option first rested on is settled. Reusing it
  would close the swap and the link, but like dropping root it protects
  nothing the reviewer couldn't already print into its own output, at the
  cost of a Tier A change to every review launch. The owner kept the
  recording decision after #4606 landed.
- **A host bind mount.** The ward refuses bind mounts and accepts only
  named volumes (`AllMountTypes` in `daemon/internal/ward/runtime.go`).

## Revisit When

A reviewer runs as any user other than root, or as root with fewer
privileges than its live read (such as a reduced capability set), or either
the reviewer or its read runs outside the reviewer's own container (such as
in a separate observer container or on the host). The argument holds only
while both the reviewer and its read run inside the reviewer's own
container, with the reviewer as root and holding every privilege the read
has; otherwise the read must run nothing the reviewer can
change and follow no link at any path component.
