# Serve a Running Specifier's Transcript Live

## Bottom Line

The live view of a running writer (plan §5.7, revision 132) now covers
specification writers, not only implementation writers. The owner decided
on 2026-12-08 that having no live view outside implementation is a
problem (#4356): in #3475's exit run six specifiers ran for minutes each
with nothing on screen but the stage name and the agent. This revises
`devlog/2026-11-20-2253-live-transcript-read.md`, whose "the API serves it
only for implementation writers, remediations included" was a scope
choice, not a safety finding.

## What Changed in the Gate

`recordedWriter` in `daemon/internal/signet/invocation_transcript.go`
now accepts an attempt recorded under a stage whose canonical role is
`specification` or `implementation`, unless the attempt's purpose is
`discussion_reply`. Review and verification stay refused, and so does a
Discuss reply, which the daemon records as a specification attempt: plan
§5.7 keeps discussion replies unread while they run, and widening by stage
alone would have served them. `TestInvocationTranscriptReadsOnlyARunningWriterLive`,
a Tier A gate test, no longer lists specification among the stages never
read live and now refuses a specification discussion reply;
`TestInvocationTranscriptServesARunningWriter` now runs its live,
withheld, unavailable, and kept-claim cases for both writer stages. The
app's Current Run panel applies the same rule before it offers a live
transcript.

Chose widening the stage rule over a per-role or per-request switch,
because nothing on the read side differs for a specifier:

- **Same launch.** A specifier starts through the same stage driver
  pipeline (`handoffAndImport`, or the cordon path) as an implementer,
  writes the same fixed transcript file, and the driver opens the same
  tailer around the launch. The tailer never branches on stage.
- **Same screening.** Every byte passes the retained transcript's
  credential rules before it leaves the daemon, as an implementer's does.
- **Nothing newly exposed in kind.** A specifier's kept transcript was
  already served after its run ended. The live view shows the same
  content earlier.

## Residual

Plan §5.7's accepted residual now covers specifiers too: content the
credential rules miss reaches the operator's clients while the specifier
runs, and content shown before a later match can't be taken back. A
specifier reads issue text and research fetches, so its transcript can
carry more third-party text than an implementer's; that text was already
shown after the run, and it grants nothing on display.

## Rejected

- **A separate specifier stream outside the stage driver.** The specifier
  already runs as a writer under the driver, so a second read path would
  add a route to screen and prove with no gain.
- **Serving the live view through `StageDriver.Stream`.** Rejected again
  for the reason the earlier note gave: the specification engine reads its
  outcome from that stream, so live bytes there would become an outcome
  source.

## Revisit When

A writer stage gains a launch path that doesn't open the driver's tailer,
or the specifier starts running somewhere the tailer can't reach.
