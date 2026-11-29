# Run Desktop-Control Launches on an Approved Host

Work unit: #3631. Two things here are decisions the issue's plan didn't
settle: when a pass skips, and where a launch waits. The rest records why the
plan's choices were kept.

## A Pass Skips for a Run That Started, Not for One That Was Admitted

The plan skipped the desktop passes while the store's
`DesktopControlLaunches` was non-empty. That list includes an admitted launch
that never started, and skipping for it can hold both forever. A restarted
launcher declares nothing, so `PreJob` refuses the launch until a joining pass
proves its class, and that pass would skip because the launch is admitted.
Its work could move on only if the task were closed.

Chose to skip only when a listed launch may have started: this process is
waiting on its launch, its directory exists on the host, or the host doesn't
answer. Acceptance 5 asks for a skip while a launch runs, so the contract is
kept. The stage driver's `Inspect` was the other source for "never started".
It was rejected because it has side effects on recovery, takes the driver's
lock, and is composed after the proofs.

## A Launch Takes the Desktop Before It Starts

A pass that holds the host's desktop refuses a job at `PreJob`, but a pass can
begin after `PreJob` passes and before the run starts. A mark set at `PreJob`
was rejected: it's lost with the daemon, and a saved start resumes without a
second `PreJob`. Instead the launch itself takes the desktop, after its
token read and before it reaches the host, and waits out a pass that has it.
Nothing holds the driver's lock there, and a shutdown during the wait leaves
the start for recovery with nothing started.

The desktop lock is separate from each class's pass lock and is the same one
for both desktop classes, since both type at one console. `PreJob` checks it in
every operating mode: passes run under `attended_dev` too, where no launch
requires proof.

A skipped pass waits for nothing. A run can last hours, and one doctor pass
covers every class on every host, so waiting would hold up all of them.

## The Launcher Holds the Desktop Too

The daemon's lock ends with its knowledge of a pass or a launch, and a
dropped connection ends that early. The launcher can go on with a pass until
it reads the drop, and a launch goes on by design. So the launcher keeps one
lock for both desktop classes. It refuses a pass that finds the lock taken,
with an error the daemon reads as no answer, so nothing is recorded and a
later hello joins the class again. A launch waits, and ends when its client
cancels or leaves: a daemon that reconnects may already have been told the
run never started.

## A Refused Check Marks the Class for a New Proof

Hellos are 30 seconds apart, so a host can lose and regain the console with no
hello seeing it. A probe in that gap withdraws the proof durably, and with no
condition to clear, nothing would have proved the class again before the
doctor. So any check of a desktop class that fails on the approvals or the
console marks the class, and the next hello that has all three proves it. The
alternative was a probe that fails without withdrawing the proof. It was
rejected because every other failed probe withdraws, and an exception in the
suite is harder to see than a pass that runs once more.

A desktop class is now joined only on a hello that has all three. Otherwise a
host that isn't approved would record a refused pass at every hello.

## The Own-Proof Rule Is at the Call Sites

A host's `proof_not_current` condition is the cordoned class's proof. An
uncordoned launch is judged by its own class's proof, so placement and the
admitting write both ignore the recorded condition for it. A rule in the
domain's host conditions would state this once, but the contract forbids a
domain change, so the two call sites state it.

## The Stand-In Is a Verb of the Daemon

A desktop class's pass proves capture and input by what they did to a window,
so something outside the sandbox has to show one. Chose a hidden verb of the
daemon binary over a separate program, which would add an install path and a
second signed binary. The cost is that the darwin build links AppKit. Only the
verb pins the main thread and starts an app, and every other command starts as
before.

The window is an accessory app's ordinary window raised above the others,
because the spike measured capture and input on an ordinary window. The
probe types only once the suite has seen its click in the window's log,
because unaddressed keys would go to the owner's own window. The color
tolerance allows for a wide-gamut display and excludes black, white, and gray,
which are what a capture without the approval could show.

## Accepted Limits

- **`attended_dev` on an approved host.** No proof is needed there and no
  condition says a host is approved, so a Simulator-only launch can be placed
  on one. `PreJob` refuses it on the newest hello's facts, which holds the
  attempt, and the launcher's own check would fail it. The held attempt
  keeps its place, so it blocks the host's Simulator and combined launches
  until its task is closed or the approvals go. An approval that changes after
  that hello still fails one attempt.
- **An orphan probe after its launcher dies.** The probe has its own
  supervisor, so it outlives the launcher, and a new launcher's lock starts
  empty. Its window went with the launcher, so its capture fails and it clicks
  nothing, unless the launcher died between that capture and the click.
- **A file written into a probe launch's directory while a failed pass removes
  it** can leave that directory behind. The pass has failed already, and
  nothing reads the directory again.
- **A lock on the screen.** A locked session still reports that it holds the
  console. Its pass fails, and isn't repeated until the doctor runs. The
  README asks for screen lock to be off instead.
- **A Simulator run on a host approved under it** gains the approvals, since
  they reach every process the launcher started. The README asks for an idle
  host.
- **Whether a running launcher sees a changed approval is unmeasured.** The
  README asks for a restart, and the owner's live session should check both
  directions.
- **A launch that waits out a failing pass ends failed rather than held.**
  Every class behaves so when its proof is lost between `PreJob` and launch,
  and the failure card offers a retry.
- **The effects are unproven on hardware until the owner runs the live test.**
  The spike measured them under its own rules and program. If capture or input
  fails under the production rules, the proof changes and no rule is loosened.

## Refute-First Findings

Fresh-context reviews ran on each complete revision until one confirmed no
blocker. Outcomes:

| Claim | Outcome |
|---|---|
| Two desktop launches can be admitted on one host | Disproved |
| The desktop and pass locks can deadlock | Disproved |
| A class can launch under another class's rule file or approvals | Disproved |
| An `attended_dev` Simulator launch on an approved host fails and can return there | Confirmed, fixed: `PreJob` reads the newest hello |
| A dropped connection lets a pass and a launch share the console | Confirmed, fixed: the launcher's own lock |
| A locked screen passes for the console | Allowed, see Accepted Limits |
| A launch that waits out a failing pass ends failed | Allowed, see Accepted Limits |
| Approving a busy host lifts a running Simulator run | Allowed, see Accepted Limits |
| A probe refused between two hellos leaves the class unproved until the doctor | Confirmed, fixed: the refused check marks the class |
| A held `attended_dev` Simulator launch blocks others on its host | Confirmed, allowed, see Accepted Limits |
| A probe whose launcher died can click another window | Confirmed, narrowed: it clicks only what it captured |
| An `attended_dev` desktop launch can start before its host's first hello | Confirmed, fixed: `PreJob` refuses it until then |
| A launch waiting on the launcher's lock can outlast a half-open connection | Declined: the run's exclusive directory refuses a second start, and the daemon's own lock makes the wait rare |
| A failed pass can leave its probe launch's directory | Allowed, see Accepted Limits |

Fixing the dropped connection exposed another: a launch waiting for the
launcher's lock would have started after its client left. It now ends instead.

Revisit when a host condition says a host is approved, which would close it to
a Simulator-only launch at admission.
