# Keep Cordoned Runs Across a Matching Update

Chose to let an update swap builds while cordoned writer launches still run,
when the new build's stamped `launcher_build` equals the running daemon's,
over making every update wait until every launch ends. Planned in #4636;
plan revision 162 (`docs/plan.md` §5.2 Update drain and §10 Environments).

## Why `launcher_build` Is the Test

A cordoned run's supervisor (`freesided cordon supervise`) outlives a daemon
restart, and since #3855 a new build collects a running cordoned run it
didn't launch: the collect check accepts the new configuration's passed proof
in place of an equal configuration digest
(`devlog/2026-11-29-1719-collect-after-build-replaced.md`). That note accepts
losing a run whose records the new build can't read. A matching
`launcher_build` (#4614, `devlog/2026-12-11-0003-launcher-build.md`) rules
that out: `internal/cordon`, which writes and reads a run's records, recovers
it, and exports it, is inside the launcher closure, so both builds handle the
run with the same source.

The comparison uses the raw `main.launcherBuild` stamp on both sides, never
`launcherBuildName()`, whose `buildVersion()` fallback would let two
unstamped dev builds match. An empty stamp on either side waits for every
launch, as before.

## What Stays Counted

The exemption covers a held execution slot whose admission's backend is
`cordoned_host_process`, on any host, with no export or outcome record. Its
own auth-store mutation lease stays counted with it, so it doesn't come back
as a `credential_lease` blocker. Everything else holds the swap:

- **Uncordoned classes (Simulator, desktop control):** the collect check's
  configuration exemption names `cordoned_host_process` only.
- **Reviews, routed, shadow, or cordoned:** they run under the review
  admission, which the collect check doesn't cover.
- **A launch past its run (an open handoff), ward runs, and in-process work**
  (verification jobs, image builds, probes, publication passes): they die
  with the daemon or run inside it.
- **`drain -force`** still cancels every running implementation, and **the
  execution pause** keeps counting every launch, because it releases the App
  authority.

## Why Per Query, on a New Control Route

Readiness is computed per query, so the exemption needs no column on the
drain record and no migration. The installer runs the new bundle's
`freesided`, so the caller carries the target build's stamp:
`freesided drain -status -update-target` sends it to a new control route,
`/update-drain/readiness`, and the running daemon compares it with its own.
Chose a new route over a field on `/update-drain` because the control
payloads decode strictly, so an old daemon would refuse the field; against a
daemon without the route (HTTP 404 or 405, which only the mux returns), the
client falls back to the plain status read, so the first update after this
lands still waits on everything. `GET /restart-readiness`, plain
`drain -status`, and the API schema keep counting every launch.

## Accepted Gaps

**Undo after the old build collects a run.** The old daemon keeps serving
between the installer's checkpoint and the new daemon's start, so it can
collect a cordoned run that ends then. If the update is then undone,
`undo-update` restores a database from before that collection. Traced at
`61617b935`: under the drain the old build gets no further than the export.
Review and verification launches are held, and a drained publication pass
runs only while a review launch holds its slot. `undo-update` replaces only
the database; the stage driver's intent files stay, and the collected run's
intent is `committed` with its result. So the restored old build's Inspect
reads the committed status and Collect returns the same result, and the
engine records the export again. Nothing is lost silently, nothing re-runs,
and nothing publishes twice. If the run ended lost, the restored build reads
`gone` and re-runs it under the ordinary rules.

**The commit-plan shim during the swap.** A cordoned writer on the daemon's
host without kept approvals runs `freeside-commit-plan`, a shim that execs
the daemon binary at its bundle path (`internal/cordon/launch.go`,
`writeCommitPlanTool`). During the installer's two-rename swap that path is
briefly missing, so a call then fails, the agent sees a failed tool call,
and it can call again. Afterwards the path holds the new binary. The
contract assumed its `commit-plan` lies outside the launcher closure, but
`internal/commitplancheck` is one of the closure's two roots; only the
one-line dispatch in `cmd/freesided` sits outside it. So under a matching
`launcher_build` the command behaves the same. A run with kept approvals
copies `freesided` into its own tools directory and isn't affected.

**The stage intent format sits outside the launcher closure.** A kept run's
driver intent was written by the old build, and the new build decodes it
strictly (`decodeIntent` in `internal/exec/stage/state.go`). An update that
changes the intent's fields without touching the launcher closure leaves
`launcher_build` equal, so the run is kept, and the new build then
quarantines its intent as unreadable. That is loud, not silent: it raises a
health item and the attempt waits for the operator, though the item's repair
text (restore the intent file) doesn't fit a format change. Before this
change only a forced update crossed builds with a running intent. Widening
the launcher build to cover the stage package would change every host
launcher's hash on unrelated stage edits; a format stamp of its own is the
follow-up (#4664).

**A launch still seeding counts as kept.** The store sees an admission's
outbox row, not the intent's phase, and a cordoned `Start` returns once its
intent is written and seeds in the background. A launch the swap catches
while seeding is resumed by the new build under the start check, which its
new configuration digest fails, so it is held or admitted again. No agent
work had started, so only the seeding repeats, and the installer's count of
kept launches includes it.

**launchd's process-group kill becomes the ordinary path.** Until now an
installer update stopped the daemon only once no cordoned run was live on
its host. Now every matching update stops it under a running supervisor,
which survives only because it leaves the daemon's process group with a new
session. `devlog/2026-11-23-0752-cordon-restart-recovery.md` (Risks Not
Closed Here) records that this was never tested under the real LaunchAgent.
If launchd ends the supervisor anyway, the run ends lost and re-runs under
the ordinary rules, and the fix is in the plist.

Revisit when the collect check stops covering a running cordoned run across a
configuration change, `internal/cordon` leaves the launcher closure, or the
installer stops calling the drain through the new bundle's `freesided`.
