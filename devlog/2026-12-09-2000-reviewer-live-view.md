# Serve a Running Reviewer's Transcript Live

## Bottom Line

The live view of a running writer (plan §5.7, revision 152) now covers
the routed reviewer (#4398). The daemon reads a running Codex-lifecycle
review container's events file at the fixed path it reads the result
from, scans it with the same tailer and credential rules as a writer's
transcript, and serves it through the existing transcript route to a
Transcript chip on the Current Run review row. The shadow reviewer's view
is deferred to #4429. Codex and Antigravity events show as unread lines
until #4430 renders their shapes; the Claude reviewer shows nothing until
it exits, because it keeps `--output-format json` (#4410).

## The Read

Chose the writer's read script, run inside the review container, over a
new read from outside it, because a running review container has no
outside read path: its result is collected only after it stops, by
exporting the whole root filesystem.

- **Fixed place, fixed records.** `ReadLiveCodexReview` in
  `daemon/internal/ward/live_transcript.go` reads only
  `codexReviewEventsPath`, the file the result collection reads once the
  review ends. The script refuses a symlink or anything but a regular
  file at the last path component, then reads a bounded byte range.
- **Ownership first.** The read authenticates the container with the same
  intent, binding, and label check result collection uses, and answers
  `ErrNoLiveWriter` unless the intent is started, the binding names this
  invocation, and the container is running.
- **No gate, no state.** The read takes no review run gate and writes
  nothing, and its exec has a timeout, so it can't delay or change the
  result, stop, or teardown.

### Where the Read Falls Short of §5.7

The refute-first review confirmed that the read doesn't meet the "daemon
pulls" condition as written. It runs `sh`, `tail`, and `head` from the
review container, which the reviewer, running as root, can replace, and a
linked parent directory of the events file is followed. The argument for
shipping it is that the read execs as root inside the reviewer's own
container, so a replaced program or a followed link reaches only what the
reviewer already controls, and every byte still passes the scan. That
argument is the agent's, not an owner decision: #4434 holds the choice
between a hardened read and recording the argument in the plan, and the
PR asks the owner to make it.

The scan also has a known hole here: the credential rules match no OpenAI
or ChatGPT credential, so a Codex reviewer that prints its own credential
store would pass the scan (#4435). A routed reviewer's kept output already
reaches clients unscanned (#4412).

## Who Opens a Tail

Chose to open a reviewer's tail from the engine's review observation over
having the review source open one at launch, because the observation is
already where the engine decides a review is running, and it is the fact
the app reads. `observeReviewInvocation` in
`daemon/internal/engine/production_review_gate.go` tracks a tail only for
a running review whose source implements the live read, records the
observation live, and ends the tail on any other status. Recording a
review failure, aborting a recovered review, and a closed workflow's
review outcome also end it. A repeated track keeps the open tail, so its
offsets survive each observation.

## The Gate

`GetInvocationTranscript` in `daemon/internal/signet/invocation_transcript.go`
falls back to the review admission when an invocation has no execution
admission. A review admitted for the requested run is read live, a review
admitted for another run is 404, and a kept transcript claim still wins.
The gate is role-agnostic, so a shadow review admitted for the run answers
`unavailable` until #4429 gives it a tail. The Tier A gate test that
asserted a review invocation is never read live is renamed
`TestInvocationTranscriptReadsOnlyARunningWriterOrThisRunsReviewerLive`
and asserts the new rule; a review-stage invocation with only an
execution admission is still never read live.

## Rejected

- **A separate reviewer route.** The transcript route already carries the
  scan's result and its availability states, so a second route would add
  a contract to screen and prove with no gain.
- **A Transcript link on ended review rows.** The daemon keeps no reviewer
  transcript, so the link would open to nothing. An ended reviewer only
  stops a sheet already open.
- **A committed `task-page-live-reviewer` screenshot.** The plan asked for
  one, but the test-growth guard holds the screenshot digest total. The PR
  carries selected renders instead.

## Revisit When

- A reviewer runs outside its own container, or not as root there: the
  argument above no longer holds, and #4434's hardened read is required.
- #4412 scans a routed reviewer's kept output: a live match should then
  also withhold what is kept, as it does for a writer.
