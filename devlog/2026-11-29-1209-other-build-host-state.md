# A Host On Another Build Has Its Own State (#3112)

Chose to have a launcher answer a client of another build with a hello that
carries its build alone, and to keep that build in the daemon's memory, over
parsing the refusal's sentence or storing the build, because the build decides
nothing: the mismatch does, and the build only tells the operator which side
to update.

Source: issue #3112's contract and implementation plan.

## Decision

- **The launcher answers with a hello.** The hello frame and its `build` field
  exist, and a client reads a hello leniently, so nothing joins the protocol.
  It carries no digest, account, facts, or pressure: another build gets no
  state of the host. A launcher that predates this still refuses with a code,
  which reads as a mismatch that names no build.
- **A mismatch isn't a reach.** It sets `other_build` and clears `unreachable`
  in one write, and runs no pass and no `settleLost`. Any hello of the
  daemon's build clears `other_build`, even one with unreadable host facts,
  which sets `unreachable`. Any other failure leaves `other_build`, since only
  a hello tells, so a host can carry both states.
- **The build is read from memory.** Each hello tells it again within 30
  seconds, and a stored copy could only be staler. The cost is a restart while
  the host is silent: an open notice then keeps its text as long as its
  binding holds, so it doesn't flap at every restart, and a new one says the
  launcher hasn't said which build it runs. An open notice can therefore name
  the daemon's previous build until the host answers.
- **The gate takes either state.** `declare_host_lost` is about a host whose
  runs the daemon can't read. `unreachable` and `other_build` both mean that,
  and a host moves between them by itself, so accepting only the state the
  notice was raised for would refuse an offer whose facts still hold. Every
  other check stays: not lost, and exactly the launches and enrollments the
  notice names.
- **A host in both states shows both notices** over one binding. Declaring
  through one concludes it, and the next pass takes the offer off the other.
- **The drain check counts runs alone.** `freesided cordon holds` asks the
  launcher, on the host, through the leftovers frame that exists. A run with
  an end record isn't held: the daemon can't read that end until the builds
  match, so counting it would keep the host from ever draining. Devices and
  the suite's probes aren't launches. It exits 0 only on a whole answer, and
  its answer settles only while the daemon is on another build, so the daemon
  is updated first.

## Rejected

- **Parsing the launcher's refusal for its build.** The sentence is prose from
  an untrusted peer, and every launcher from this unit on names its build.
- **A protocol field or a stored build.** Neither is needed, and the contract
  excludes both.
- **Keeping the notice's text whenever no build is named.** An older launcher
  that was heard is known to name none, so its notice says so. Only a launcher
  not heard since the daemon started keeps the text.
- **Reading the host's control root for the drain check.** It would read
  records a launcher is writing, and miss a launch whose seed is arriving.

## Refute-First Record

A fresh-context reviewer read the diff to refute it, without running tests. It
found no way to clear `lost`, send a token or a launch on another build, start
a second writer, report a held run as drained, or have a launcher's text
decide anything beyond the notice. Its findings, each traced in the code:

- **Confirmed, not fixed here (#3855): an unattended run isn't recovered once
  its host's build is replaced.** Its admission binds a digest that covers the
  launcher binary's hash, and `AuthenticateStart` re-checks it before recovery
  asks the host anything. The attempt holds under `backend_not_conformant`
  with its lease and place, and Stop frees it, since `Cancel` checks only the
  recorded admission. It fails safe: nothing starts twice and nothing is
  exported. The check is older than this unit, a returning host with a new
  binary meets it too, and relaxing it is a Tier A decision in `admissionauth`
  and `exec/stage`, outside the declared paths. An attended run, a host back
  on its old build, and a daemon put back on the host's build all recover.
- **Confirmed, fixed in the README:** exit 1 can last for a run whose record
  is unreadable or whose seed is partial, a failed device read is exit 2, and
  a launcher that predates `holds` has no such verb.
- **Allowed: a launcher that names a new build at each hello rewrites its
  notice,** so a prepared declaration can go stale. It grants nothing, and a
  host that does this is one whose forward the operator closes.
- **Allowed: a failed device read is exit 2** though devices aren't launches.
  The report doesn't say what it couldn't read, and only a whole one is clean.
- **Pre-existing: a launcher that answers the hello with the `detached` code
  sets no condition,** since the observer reads that code as a dropped
  forward. No launcher of ours sends it there.

A second fresh-context reviewer (Fable 5.2, high effort), asked to refute the
diff and to work out #3855, found no blocking defect in the code:

- **Reproduced: the #3855 gap.** A scratch test in `internal/exec/stage` gave a
  started cordoned intent a changed digest. Startup held it, each Inspect
  returned the mismatch, and the cordon was asked nothing. The same intent
  with an unchanged digest was recovered.
- **Confirmed, fixed in the README:** exit 0 said to replace the build, which
  is what strands an ended, unread run.
- **Confirmed, recorded on #3855: dropping the digest check alone would
  relaunch a writer.** `recoverIntent` returns a running intent whose host
  shows no start to seeding and resumes it, with no further current-policy
  check. Only the check this gap comes from stands before that launch.
- **Allowed: a host keeps its last good digest through `other_build`** within
  one process. A started run then passes the digest check and is refused,
  retryably, at the hello, and the condition keeps the host closed.

Revisit when #3855 decides what recovery re-checks, and when a launcher can
answer a client of another build with more than its hello.
