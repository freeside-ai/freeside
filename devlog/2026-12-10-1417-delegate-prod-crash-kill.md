# A Delegated Proof Session Lands Its Crash Kill (Plan Revision 156)

Chose to let a delegated proof session kill `prod` with one fixed-pattern
`pkill -KILL` line for a crash step the proof's contract names over
keeping the crash kill a timed cue to a person, because the cue arrived
late in practice and the fixed line stays narrow enough for a permission
rule to match.

Decider: the owner, 2026-12-10, filing tracker #4507 from the 2026-12-09
exit-run automation review. Work unit: #4504.

## Evidence

In the #3208 proof the crash step's kill cue went out as a notification.
The owner saw it about an hour later, and the kill landed 72 minutes into
the attempt (`.claude/skills/exit-run/SKILL.md`, Timed Asks). The kill
needs no judgment: the window and the target are both fixed by the proof's
contract and the record. Revision 147's delegation already covered a
`TERM` kill by the same fixed pattern, guarded by a single-PID `pgrep`,
and the LaunchAgent's `KeepAlive` restarts the daemon on any exit.

## Decision

- **One more fixed line.** The delegation adds
  `pkill -KILL -P 1 -f '^freesided -environment prod '`, run only after
  `pgrep -P 1 -f '^freesided -environment prod '` prints exactly one PID,
  the same guard as the `TERM` line. The pattern matches only a process
  whose parent is launchd and whose command line starts with the bare
  `freesided` the LaunchAgent names.
- **Crash steps only.** The session uses the `KILL` line only for a crash
  step the proof's contract names, at the moment its window opens. Every
  other restart still uses `TERM`. A permission rule matches the line,
  not its purpose, so the session checks the contract itself.
- **No timed ask under a grant.** The session runs the crash kill as soon
  as the window opens. It falls back to the timed ask to the operator
  when there is no grant, when the harness refuses the line, or when
  `pgrep` doesn't print exactly one PID.
- **The operator's cue uses the same pair.** The Timed Ask example's
  `Run:` line changes from "`kill -9` that PID" to the `pgrep`/`pkill
  -KILL` pair, so a person and a session run the same line.
- **The grant's phrase changes** from `Delegate prod lifecycle and run
  setup for this run` to `Delegate prod lifecycle, crash kill, and run
  setup for this run`. Revision 147's phrase grants nothing now, as
  revision 147 did to revision 139's, so an owner using a phrase learned
  earlier doesn't silently grant the kill.

## Rejected Options

- **Arbitrary `kill -9 <pid>`.** A permission rule can't tell the
  daemon's PID from any other, so it would grant a kill of any process the
  account owns.
- **`KILL` for every restart.** Ordinary restarts want an orderly
  shutdown; a crash belongs only in a step that tests recovery from one.
- **Keeping the timed human cue.** It relies on the owner seeing a message
  inside the window, which failed by about an hour in #3208.
- **Keeping revision 147's phrase.** An owner repeating the phrase they
  already know would grant the kill without asking for it.

Revisit when Stage 1 of tracker #3201 puts real work on `prod`, or when a
delegated crash kill matches anything but the one daemon. Change the
pattern with the LaunchAgent's program arguments
(`app/Apps/macOS/LaunchAgents/ai.freeside.daemon.plist`), and replan if
its `KeepAlive` becomes conditional.
