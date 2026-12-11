# Live Transcript Reads

Issue #4014 reported a running writer's transcript sheet that stayed blank
or stale on a long run. Chose a bounded one-second wait over a background
catch-up in the daemon, plus keeping same-epoch answers and shown content
in the app, over eager tailing of every running writer and over a
tail-first cold read.

## Measured With a Synthetic Stand-In

The plan called for live timing against an installed `prod` running a
warded writer whose transcript was past 8 MiB. Mance had no such run, and
the owner chose a synthetic stand-in over waiting for one. The numbers
below come from that stand-in, not from a live run:

- **VM read:** a throwaway container from the agent image on this host. A
  1 MiB transcript pull (container inspect plus exec read) took a median of
  102 ms (p90 120 ms, max 125 ms), and 100 ms with the container's CPUs
  saturated. VM reads are not slow.
- **Daemon:** a test harness drove `LiveTranscripts` over a generated
  9.7 MB Claude stream-json transcript, holding back its last 200 KB until
  the reader caught up, then appending it. Pull latency was injected at the
  measured 100 ms and at a 1,000 ms stress value.
- **Client:** a release-build timing of the 8 MiB window: an 11.2 MB JSON
  body, 12 ms to decode, and 0.3 s to build `AgentTranscriptPresentation`.
  Network transfer was not measured.

| Pull latency | Measure | `main` | Branch |
| --- | --- | --- | --- |
| 100 ms | First open request | 1,228 ms | 1,005 ms |
| 100 ms | Caught up | 4.5 s | 4.3 s |
| 100 ms | New output shown after a write | 3.1 s | 3.1 s |
| 1,000 ms | First records shown | 8.5 s | 4.0 s |
| 1,000 ms | Caught up | 13.5 s | 15.0 s |
| 1,000 ms | New output shown after a write | 4.0 s | 8.0 s |

## Which Mechanism Dominated

The app's discard dominated. On `main`, `SyncCoordinator` threw away any
answer that arrived after a bootstrap, and the heartbeat bootstraps about
once a second during a busy run. A cold request already takes about 1.2 s
in the daemon before an 11 MB body crosses the network, so on a slower link
such as Tailscale the answer is likely to be discarded on every poll and
the sheet never fills. This is an inference from the stand-in: the daemon
alone meets the five-second bound at the measured pull latency, so a sheet
that stays blank needs the client discard to explain it.

The app now discards only when the sync epoch changes, and it keeps shown
content with a notice on `unavailable`, a refused offset, or a failed read.
A `withheld` answer still clears the sheet.

## Why a Bounded Wait

- **Over eager tailing:** tailing every running writer from the daemon
  pulls transcripts nobody is reading and multiplies exec reads into every
  ward. A read-triggered catch-up that outlives its request gets most of the
  benefit: the next poll finds the pulled records already scanned.
- **Over a tail-first read:** seeking past the head of a long transcript
  is a non-goal of #4014 unless head-first catch-up missed the bound. The
  stand-in showed head-first catch-up meets the bound at the
  measured latency, so the follow-up the issue allowed for is not needed.
- **Cost:** when one pull takes as long as the wait, a request returns
  before the pull lands and its records wait for the next three-second
  poll. At the 1,000 ms stress latency that made new output slower (8.0 s
  against 4.0 s), while first records came twice as fast.

## Refute-First Findings

A refute-first review of the sheet found two defects, both fixed before the
PR: a parse canceled by the sheet's task restart left a stale presentation
that later polls skipped re-parsing, and an empty answer after a refused
offset cleared the notice over stale content. It also proposed treating an
`unknown` answer as a drop. Declined: the plan keeps content on `unknown`,
and the daemon sends only `available`, `unavailable`, `live`, and
`withheld`, so `unknown` reaches the sheet only from a newer daemon.

The fresh-context pre-push review found that an answer discarded for a
sync-epoch change showed "Couldn't refresh" and kept the old buffer, whose
offset belongs to the old epoch. Fixed: the sheet now resets its buffer
and reconnects from the start, keeping the shown content until the new
window parses. It raised `unknown` again, declined for the same reason.

Revisit when the daemon's debug lines (`live transcript catch-up` and
`live transcript read`) show pulls near the one-second wait on a real host,
or when a live run on a remote link still shows a blank sheet.
