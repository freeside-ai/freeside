# Sweep Unnamed Ward Exports at Daemon Start (#387)

Work unit: #387. Mandatory note: Tier A (`internal/ward/export_sweep.go`
deletes directories under `<state dir>/ward-exports`). Answers the "Revisit
when" condition in `2026-07-28-1845-claude-driver.md`.

A crash can strand a verified or half-written export in the export root, up
to 2 GiB each. #378 moved exports there from the host temp directory, so
nothing else reaps them. `ward.Backend.SweepUnnamedExports` now runs once
per Claude-driver start, after `Reconcile`.

## Decision

- **Remove only on positive evidence.** Chose to remove
  `freeside-handoff-<run>-out-<digits>` only when the journal returns a
  valid, closed record for that run and the record's `ExportDir` has another
  base name, or none. A closed record never changes
  (`amendHandoffJournal`), and a live handoff or recovery holds its record
  open until it has recorded its directory, so the answer can't go stale
  while the sweep acts on it. Every other case keeps the directory.
- **Compare base names.** Chose the base name over the full path, so a named
  export stays protected when the state directory moved or is spelled
  another way. The decoded path is only compared, never opened or removed.
- **A completed record with no location is invalid.** The issue's rule read
  literally would remove that run's directories, and
  `HandoffJournalRecord.Validate` allows the row. `Recover` and
  `AuthenticateReleasedExport` refuse it, so the sweep does too and keeps the
  directory. Agent's choice: the one departure from the contract's letter,
  toward keeping.
- **Log and carry on.** A failed entry is kept, reported, and never stops
  the rest of the sweep or the start. The summary names what was removed,
  because nothing else records it.

## Rejected

- **Remove by age.** An export the stage driver keeps on purpose only gets
  older, and nothing about its age says whether someone still needs it.
- **Remove a directory whose run has no record.** A missing record is
  absence of evidence: another instance or a restored older database looks
  the same. `handoffRecordFinished` treats missing as finished, which is
  right for releasing names and wrong for deleting, so the sweep doesn't
  reuse it.
- **Sweep inside `Recover`.** Recovery sees only open runs, so it would miss
  residue from closed ones, and it would put deletion into the path that
  decides what is released.
- **A `doctor` check.** #238's doctor contract is closed, and a check would
  still leave a person to delete by hand.

## Refute-First Record

An independent refuter attacked the first version, with throwaway tests and
traces, and a fresh-context reviewer read the second. The agent's 13
mutations of the first version found one gap, the run ID pattern check, now
tested; 16 on the final code are all killed. A throwaway real-store run
covered all four outcomes and a store reopen; a canceled context removed
nothing.

Confirmed, and fixed in this unit:

- **Removed names went unlogged.** They are now in the summary record.
- **No test tied the parser to the name ward makes.** `TestHandoffSuccess`
  now parses a released export's real name.

Confirmed, and allowed by decision:

- **The removed directory can be the only copy of a verified export.**
  Recovery replaces out-1 with out-2, tears down the workspace, and fails to
  close the record, so out-2 is removed; the next recovery closes the run as
  a loss that names out-2; the sweep removes out-1. The issue's rule asks
  for this. No code consumes out-1, and the daemon re-runs the stage. The
  README says so.
- **A database restored to before a run closed has the same effect.**
  Recovery then finds the run open with its workspace gone and closes it as
  a loss. Only a run whose intent is also still running gets there; a
  released intent with an open row is quarantined, and its open record
  keeps the directory.
- **The sweep reads only the journal.** It protects a quarantined intent's
  export because the intent's directory always equals the record's
  (`authenticateReleasedExport`). An intent that names another directory
  needs a corrupted or hand-edited file.
- **A root swapped for a symlink between the `Lstat` and `OpenRoot` is
  followed.** The refuter reproduced it at sweep 11,615. It needs write
  access to the state directory, which the threat model trusts.
- **A named directory is kept even when its run closed as a loss.**
  `Handoff` records the location, teardown removes the workspace, the
  process dies before the close, and the next recovery closes the run as a
  loss or canceled record that names an existing directory. Nothing
  consumes or reclaims it. Keeping it follows the rule; reclaiming it would
  mean opening the recorded path. Found by the fresh-context review.
- **Removal is synchronous and delays the start.** 10,000 files took 7
  seconds on a loaded machine. Residue is rare, and a partial removal
  finishes at the next start.

Left untested: the startup call itself. No test composes
`ComposeClaudeWorkflow`, so the call's place after `Reconcile` and its
logged, unreturned error rest on reading the code. Building that composition
harness for one call was rejected as out of proportion.

Disproved by a check:

- **Names.** A run ID holding `-out-` parses whole, because an all-digit
  suffix makes the last `-out-` unambiguous. Newlines, Unicode digits, and
  33-character runs are refused.
- **Symlinks.** Nested symlinks, hard links, FIFOs, and an entry swapped for
  a symlink (20,000 sweeps, 674 removals) never reached outside the root.
- **Concurrency.** The driver's running and recovering sets exclude a second
  recovery of one invocation, and no path sets `ExportDir` after the close.
- **Rows.** The store cross-checks columns against the body, and only
  `store.ErrNotFound` maps to a missing record.
- **Shared root.** Production sets the root to `<state dir>/ward-exports`;
  conformance run IDs are random, and a run ID is journaled once, ever.

Revisit when a closed handoff record can be reopened, amended, or deleted;
when another consumer starts reading exports the journal doesn't name; or
when #371 makes `Recover` reuse a recorded directory.
