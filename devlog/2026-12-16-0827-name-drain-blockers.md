# Name What A Drain Waits On

On 2026-12-15 the #4617 cutover's installer waited over an hour on
"1 execution_launch". The launch was a closed task's attempt that never
started (#4753), and its fix (#4762) was in the build being installed, so
the old daemon could never release it. `-force` would not have helped,
because it cancels only root implementations. Stopping the daemon and
re-running the installer worked, and nothing in the installer's output
pointed there (#4786).

Chose to name each blocker and warn once after ten minutes of the same
blockers over a
timeout, an automatic stop, or a wider `-force`. A count can't show whether
the work is the same work, and only the operator can judge whether stopping
the daemon cuts real work short. So the installer reports and advises, and
only `"ready": true` ends the wait.

- **One list, counted once.** The store read builds a `kind` and `id` entry
  for every blocker it counts, in the loops that already counted them, and
  derives the counts from those entries. Counts and details can't disagree,
  and the launch-and-lease deduplication and the kept cordoned launches
  apply to both. The daemon's in-process work records its entry when it
  registers and removes it at its own end, so one snapshot gives both.
- **IDs a person can look up, stable while the work runs.** A launch,
  review, verification job, or lease holder shows its invocation ID; a
  run's publication work or rebuild its run ID; reserved daemon work its
  reservation ID. Work with no record gets its operation name and the
  lowest number no running instance of it holds, taken when it registers.
  A number taken per read or per registration would change on every poll
  or every pass of a loop and hide a stall.
- **A new local route, not a new field on the old ones.** `-status` reads
  `/update-drain/status`. The existing control routes decode strictly, so
  an older binary would refuse a field it doesn't know, and Signet's
  `GET /restart-readiness` stays unchanged for paired clients. A missing
  route, including an older daemon's start-up refusal of unknown routes,
  falls back to the earlier reads, so a new installer still shows counts and
  can still warn against an older daemon.
- **The installer times each blocker, it doesn't time out.** It keeps, for
  each kind and ID line (or kind and count line from an older daemon), when
  it began to show without a break, ignoring order, `as_of`, and kept work,
  and warns once every line shown has held for 600 seconds. A blocker
  replaced at the same count is new and restarts the interval. Comparing
  the whole set instead let a publication pass, which runs beside a held
  review launch every second and so shows in some polls and not others,
  restart the interval forever. The cost: when one of several blockers
  ends, the rest can warn at once if each has held for 600 seconds.

The #4762 proof stays where it is: the engine's reconciliation pass, under
the reconcile lock, ends a closed workflow's attempt only when the driver
says it never knew the invocation. A test now shows that this releases the
launch's blocker under an active drain, and that a closed workflow or a
missing start record alone leaves it blocking. The status read never runs
that sweep.

Revisit when an update stalls on a blocker the warning names but the
operator can't act on, or when a blocker kind is added without an ID.

## Refute-First Record

Tier A by path (`host_check.go`, `production_publication.go`,
`daemoncompose/daemon_memory.go`, and other listed files), though those
files only pass an ID to the running-work registration they already made.
No gate, admission, credential use, or deletion changed.

A fresh-context reviewer attacked counts against details, regressions in
the existing routes and fallback, the IDs exposed, the installer under
`set -euo pipefail`, and test coverage.

- **Confirmed, fixed:** a held review launch keeps the publication pass
  registering and ending about every second, and each registration took a
  new number, so the stuck interval could restart forever. Operation IDs
  now reuse the lowest free number, and the installer times each blocker
  (above); `drain-stuck-flicker` covers it.
- **Allowed:** a host check's cordoned room releases under its run key,
  which falls back to the invocation ID, so it shows as `run:<invocation>`.
  The ID still finds the work in `freesided inspect`.
- **Allowed:** lease holder IDs such as a Codex enrollment container's
  ownership label are random names, not credentials, and the route answers
  only the daemon's own account over its local socket.
- **Disproved:** counts and details can't disagree, since counts derive from
  details; the existing responses, the `-update-target` keep rule, and the
  fallback on other errors are unchanged.
