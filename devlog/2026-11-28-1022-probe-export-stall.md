# The Probe's Export Is Slow Under Load: Give It 8 Minutes, and Prove the Container Gone

#3718 found `freesided auth add` failing on every attempt at the provider
probe's teardown: the export of the stopped probe container ran out of its
two-minute budget, and the network delete then failed because the container
still used it. The export wasn't stuck. Apple `container` 1.1.0 builds the
whole archive before it writes a byte, and a heavily loaded host slows that
build to minutes. Chose remedy 1 of the issue's three: the export budget
goes from 2 to 8 minutes, and the enrollment lease from 15 to 30 minutes so
it still covers the whole enrollment. Teardown now proves the container
gone before it touches the network, retrying the reap while the API server
is busy.

## Evidence

Measured on 2026-11-28 with
`daemon/internal/ward/testdata/copy_export_stall.sh` on the affected host
(Mac13,1, `container` 1.1.0, the pinned Claude agent image, a 766 MB
rootfs). The API server had left launchd since the incident, so the runs
started on a fresh one from `container system start`.

- **Quiet host: 4 to 9 seconds.** Copy-then-export, the probe's sequence,
  took 4 to 8 seconds in 37 runs, at 0, 30, and 120 seconds after the stop,
  and 44 seconds once at 300 seconds while the ward tests ran; the no-copy
  baseline took 9. Alpine took 1 second. After `container system stop` and
  `start`, copy-then-export took 8 seconds.
- **Loaded host: up to 213 seconds.** With the daemon's test suites running
  beside it (load 15 to 85):
  - With a 2-minute limit, 3 exports ran out, the same failure as the
    incident: the last of 35 cycles, once load reached 15, and both cycles
    of a run beside the full daemon check. One of those containers, exported again with a 15-minute
    limit, finished in 213 seconds, about five and a half minutes after its
    stop.
  - With a 15-minute limit, 12 of 12 exports finished, in 8 to 196 seconds.
  - The no-copy baseline took 63 seconds under load, so copying into the
    container is not what makes the export slow.
- **What the runtime answers during a slow export.** `container inspect` and
  `container ls` fail after 38 to 109 seconds with `XPC timeout for request
  to com.apple.container.apiserver/containerList`, including after the
  export's CLI was killed, since the service keeps building. Freeside's reap
  starts with an inspect, so it never reached the delete, and the network
  delete then refused because a container still used the network. That is
  the incident's leak.
- **What delete returns.** `container delete --force` on a container whose
  export is running, or ran out, returned 0 in 1 to 3 seconds, and a fresh
  listing showed it gone; `container network delete` then returned 0 in
  about a second. On an absent container or network both exit 1 with a
  not-found error.
- **Freeside's own path.** The `invalid token` case of
  `TestLiveClaudeAuthProbe` passed in 8.7 seconds and left no container or
  network.
- **Upstream.** apple/container#1873 (open) reports `container cp` leaving
  the API server unresponsive when a mounted volume is involved; the probe
  mounts nothing, so it is related, not the same. Later releases (1.5.0,
  1.6.1) exist; Freeside pins 1.1.0.

The incident's API server had run for six days and its exports wrote
nothing for 60 to 200 seconds, the same range as a loaded build here, so
"the server's age" was not needed to explain it.

## Why Remedy 1

The issue's rule takes the first remedy the reproduction supports, and
remedy 1's test, that the export finishes within 10 minutes of the stop in
every trial, held: the slowest finished five and a half minutes after its
stop.

- **Chose 8 minutes.** It is a little over twice the slowest export
  measured and inside the issue's 10-minute ceiling. The cost is a longer
  silent wait when an export never finishes, which nothing measured did.
- **Raised the enrollment lease to 30 minutes.** The probe alone can now take
  16 minutes (two 1-minute copies, its 4-minute run, the 8-minute export, a
  2-minute teardown), and its export is the one step measured taking
  minutes. The lease covers an enrollment as it runs, not the sum of every
  step's bound: the authoring and read-back helpers took seconds, against
  bounds of several 5-minute seed timeouts, which would sum past 30
  minutes. A lease that expires mid-enrollment fences the generation's
  append, so an enrollment that outlasts it fails closed and removes its
  volume. The cost is that a crashed enrollment, or adoption, which shares
  the default, holds its identity for up to 30 minutes, not 15.
- **Rejected remedy 2, a restart.** A restart did not change the export's
  time: 8 seconds after it on a quiet host, as before it. The error still
  names it, as the step after a second failure.
- **Rejected remedy 3, a seeder and a separate observer.** The no-copy
  baseline slowed just as much under load, so avoiding the export of a
  container the host copied into would not avoid the wait, and it would
  change how the probe receives its credential, a non-goal.

## Teardown Proves the Container Gone

Teardown used to reap the probe container and go straight to the network,
trusting the reap. It now lists containers after each reap, whatever the
reap returned, because a runtime can report a delete it didn't do and a busy
one can't answer at all. It tries three times, five seconds apart, inside
the 2-minute teardown budget, for a runtime that answered one inspect or
listing with a timeout. While a killed export's build still runs, each
inspect can take most of that budget, so the retry rarely helps then; the
export budget is the fix, and the retry a fallback that fails closed. A
reap error beside a proven absence is dropped, since a retry's inspect
fails on the container an earlier attempt deleted. When the listing still doesn't prove the container gone,
teardown leaves the network, which the runtime refuses to delete while a
container uses it, and returns one error that names both objects, says the
container's filesystem held the staged credential and was not checked, and
gives the two delete commands. The text is fixed apart from the probe's own
names, so it carries no runtime output. Rejected: changing the helper-role
runner, whose failed proof read leaves the container to teardown on
purpose.

## Refute-First Findings

A fresh-context pass tried to refute the teardown change. It found no path
that deletes an object the probe doesn't own and none that reports the
credential clean when the container's absence is unproven. Its four
suspected findings:

- **A listing failure leaves the network when the container is in fact
  gone.** Kept: teardown can't tell that case from a container still there,
  the error says it could not prove the container gone, and the rig
  manifest already names the network for later cleanup. A test covers it.
- **The first export error text claimed a cause it can't observe.** Fixed:
  the text now says the budget ran out and what slows an export, then gives
  the operator's steps.
- **The golden's new export row repeats state other rows show.** Declined:
  the issue's contract asks for the row.
- **The create row's teardown failure predates this change.** Resolved by
  the change: a create that made nothing now proves the container absent,
  so that row's teardown reads `ok`.

A second fresh-context review of the whole diff found nothing blocking.
Its findings:

- **The lease comment's tally undercounted the bounds.** Fixed: the
  comment and this note now say the lease covers an enrollment as it runs
  and that one outlasting it fails closed.
- **A retry could fail a teardown that proved the container gone.** Fixed:
  the reap error is dropped once the container is proven absent, and a
  test covers a listing that fails once after the delete.
- **The retry rarely helps while a killed export's build still runs.**
  Agreed; the comments and this note now say so.
- **The error text spells out the budget apart from its constant.** A test
  now pins the text to the constant.
- **No test pinned the attempt count.** The unproven cases now count the
  deletes.
- **The token read-back's 1-minute export budget sees the same load.** Out
  of scope; filed as #3779.

Revisit when an export outlasts 8 minutes, when Freeside moves off
`container` 1.1.0, or when the probe moves to another runtime. The script's
`--stress N` mode with `STALL_BUDGET` measures a host's export times.
