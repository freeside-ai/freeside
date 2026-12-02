# A Cordoned Writer's Live View Reads Its Supervisor's Transcript

#3709 gives a running cordoned writer the live view a warded one has. Chose
to read the run's `ctl/transcript`, the agent's stdout its supervisor
writes, from the daemon (or, on a named host, from that host's launcher)
through the cordon's port, and to feed it to the stage driver's existing
tailer. Rejected having the supervisor push bytes to the daemon, because
that adds a channel the run's side drives. The tailer's scan, bounds, pull
rate, and withhold rule are unchanged; only the reader it pulls through is
new.

Prior context: `devlog/2026-11-20-2253-live-transcript-read.md` (the warded
route and the scan) and `devlog/2026-11-19-1526-live-writer-view.md`
(revision 132's conditions).

## The Route

- **Daemon's host.** `cordon.Backend.ReadLiveTranscript` reads a byte range
  of `<RunsRoot>/<run>/ctl/transcript`. It checks the run's request names
  a writer, opens the file with `O_NOFOLLOW|O_NONBLOCK`, refuses anything
  but a regular file, and reads at most the asked bytes. A missing request
  or transcript reads as nothing yet; a missing run directory is
  `ErrNoRun`, which the tailer treats as nothing yet.
- **Named host.** The daemon's `cordonhost.Client` sends one
  `read_transcript` frame per pull; the launcher runs the same backend
  read and replies with the bytes. Both sides refuse a range past 1 MiB
  (the tailer's pull cap), and the client refuses a reply longer than it
  asked for, so a launcher can't make the daemon hold more than it pulls.
- **Gate.** `cordonGate.ReadLiveTranscript` refuses a lost host before
  sending anything and bounds the read at the hello timeout, since a
  client's view waits on it.
- **Lifetime.** `cordonHandoff` opens the tailer just before
  `CordonGate.Launch` and closes it as soon as Launch returns, whatever
  the result, as the warded handoff does around `Gate.Handoff`. Recovery
  opens none, so a restart drops the view, as it does for a warded run.

## How the Five Conditions Hold

- **Read-only.** The read has no write path; steering stays its own
  primitive (#3632, #3702).
- **The daemon pulls.** `ctl/` sits outside `RUN_ROOT` under a protected
  root, so the launch can neither see nor change the file or the read.
  The path is fixed by the run's layout, never chosen by the agent; the
  symlink and file-type refusals are a second line. The read touches no
  record and no credential, and `rules.sb` and the configuration digest
  don't change.
- **Scanned before display.** Every byte, from either host, reaches the
  daemon's tailer and its credential scan before any leaves the daemon,
  exactly as a warded writer's.
- **Grants nothing.** The tailer is closed before the export runs, and
  closing it cancels a read still in flight, as the ward cancels one when
  its writer deregisters. It feeds no outcome, evidence, or stream. A
  failed or hung read only leaves the view stale; it never reaches the
  launch's wait or end proof.
- **Labeled unverified and inert.** The API, `signet`, and the clients
  don't change, so the view keeps its label and rendering.

## Accepted Costs

- **A launcher connection per pull.** At most one pull every 2 seconds
  per invocation, plus up to 8 catch-up pulls, and only while a client is
  reading, each bounded at 10 seconds, so a full 1 MiB pull needs about
  140 KB/s. If that proves slow over the SSH forward, raise it then rather
  than change the tailer's pacing here.
- **Uncordoned classes get the view too.** They run through the same
  handoff, and the conditions don't depend on class; `signet` still limits
  the view to implementation writers.

## Refute-First Findings

One fresh-context reviewer tried to refute the change, and the linter
found one more.

- **Confirmed, fixed: a read in flight outlived the launch.** Closing the
  tailer only marked it closed, so a pull could keep reading, through a
  named host's connection, for up to the gate's 10-second bound after the
  launch returned. The tailer now cancels it on close, and a stage test
  that fails without the cancel pins it.
- **Confirmed, fixed: the client skipped a stray `read_transcript` frame**
  from a launcher instead of refusing it (the exhaustive linter found it).
- **Allowed by decision: the backend read doesn't check the writer still
  runs.** Its only caller, the tailer, exists only while the launch runs,
  and every byte is scanned anyway; the method's comment says the caller
  bounds it.
- **Allowed by decision: a host declared lost mid-read isn't abandoned
  early.** The read changes nothing on the host and is bounded at 10
  seconds; the port's comment says so.
- **Allowed by decision: the 1 MiB launcher bound equals the tailer's
  pull cap with nothing tying them.** Changing the pacing is a non-goal; a
  mismatch would show as one warning per failing streak.
- **Disproved by checks:** the read target is fixed and outside
  `RUN_ROOT` (symlink, directory, and FIFO refused, tested); a check's run
  is refused (tested); no transcript byte reaches an error or a log; every
  byte passes the tailer's credential scan (withheld-match test); a lost
  host is sent nothing (tested); `rules.sb` and the configuration digest
  are unchanged.

Revisit when the cordon gives a launch any reach into `ctl/`, or when the
supervisor's transcript stops being the agent's raw stdout.
