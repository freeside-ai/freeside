# Confirm a Stop Whose Warded Invocation Never Launched (#3573)

Chose a ward observation over the missing stage intent as the evidence that
confirms a task Stop whose invocation is held before its launch. Until now
such a Stop could never confirm: the driver doesn't know the invocation, so
the Stop failed and retried for as long as the daemon ran, and the engine
held the invocation again on every pass. The owner chose this rule on
2026-11-28, in #3573's work contract.

## What This Revises

`devlog/2026-09-17-1200-task-runtime-stop.md` recorded: "**Confirmed and
corrected:** A missing stage intent may follow an entered pre-job probe. It
cannot serve as no-launch evidence. Pre-journal host work without recoverable
proof remains failed-to-stop."

The first two sentences still hold, and a missing intent alone still proves
nothing. What changed is the last one's assumption, that such work leaves no
proof to recover. A warded pre-job probe is now found by its container name,
which is derived from the invocation. So for the warded class the ward can be
asked directly, and the answer is final, because three things already hold
when the Stop asks:

- The store's fence refuses new registrations for the task, and the task's
  execution context is canceled and its local launch paths are joined.
- A Start holds the driver's lock from its context check through its probe to
  its saved intent, and the proof reads under that lock. So a Start in its
  probe is waited for and then found, and one parked earlier is refused by
  its context check.
- Nothing deletes a saved intent, so an invocation that launched is known to
  the driver and never reaches this proof.

## Decision

- **Confirm only the warded class.** The stored admission names the class,
  read without re-applying current policy, because a Stop must work whatever
  the policy is now. The warded class is matched positively.
- **Settle every other class.** A cordoned or uncordoned process, a host
  verification, an unknown class, and an attempt with no admission have no
  proof. Retrying can't produce one, so the Stop records `failed_to_stop`
  once, with the reason, and isn't retried in that process.
- **Settle only when nothing clearable remains.** A Stop with one unprovable
  child and one failing child keeps retrying, so the failing child still gets
  asked again. The reasons come from the inventory taken after the local
  launch paths joined, since an earlier one can name a child that has since
  gained an intent.
- **Prove and change nothing.** The proof reads the handoff journal, then the
  runtime's lists, then inspects each name, then the journal again. It
  deletes nothing, and each read it can't finish is an error that retries.

Rejected options:

- **Confirm on the missing intent alone.** An entered probe leaves none.
- **A durable marker written before the probe.** It would make each launch
  write one more record, add a state that recovery must read, and still say
  only that a probe might have run. The ward's answer is needed either way.
- **A never-launched proof for the cordon.** It would need a search for host
  processes, across more than one host, with no name derived from the
  invocation to search by. The contract leaves it out.
- **A durable or client-visible reason.** It would change the store schema
  and the API. The one log line names the reason.

## Accepted Risk

A `container create` that a crashed daemon orphaned could still finish after
the proof's reads and leave the pre-job container. That container is created
and never started, and has no network, mount, or credential, so the owner
accepted it rather than add a wait that can't be bounded. The review found a
second way to the same container: the Stop itself cancels a Start in its
probe, which kills the CLI and can leave the runtime service finishing the
create. The object and its harm are the same, so the same acceptance is taken
to cover it.

## Refute-First Findings

- **Confirmed and fixed: an expired context read as absence.** The runtime's
  inspects report "not found" and "couldn't ask" the same way, so a proof
  whose deadline passed after the lists would have found every name absent.
  The proof now refuses when its context ended, and a test covers it.
- **Disproved: a launched invocation has no intent.** Nothing in the stage
  package removes an intent file, and `ErrUnknownInvocation` has one source
  there, the missing file.
- **Disproved: a review or verification is proven by the writer's ward
  names.** Only `recordAttempt` appends a run's stage attempts. Reviews stop
  through their own records, and a host verification's class settles.
- **Disproved: a re-admission hides a cordoned probe behind a warded record.**
  Re-admission keeps the first writer admission's class
  (`Engine.writerClass`), so the class read is the class any earlier Start
  ran under.
- **Confirmed and fixed: a confirmed Stop retired nothing.** The plan expected
  the confirmation to close the workflow episode, whose intents the dispatcher
  already retires. It only abandons the task; the one writer of a closure is
  `freesided abandon`. The intent stayed pending, and its run was held again
  each time dispatch was. The engine's pass now retires it
  (`Engine.retireStoppedInvocations`) once the Stop is confirmed and the
  driver doesn't know the invocation. Rejected: closing the workflow at
  confirmation, which changes what every Stop does to cards and late results.
- **Confirmed and fixed: retiring with the confirmation raced the pass.** An
  earlier revision wrote the outcome in the confirming transaction and retired
  the intent in the closure pass. The coordinator and the publication lane run
  beside the engine's pass, so either write could land between a dispatch's
  reads, conflict with the failed outcome it was about to record, and stop the
  daemon, or show a discussion's collector a retired pair as a damaged one.
  Both writes are now one transaction at the start of the engine's own pass,
  before dispatch lists any intent. A crash before it loses nothing: the next
  pass decides the same thing from the confirmed Stop and the admission.
- **Confirmed and fixed: the retired intent would have failed every pass.**
  Acceptance reads a dispatched intent the driver doesn't know as a lost
  launch. It now leaves one alone that ended under a Stop. The specification
  expiry check failed the pass on any unknown invocation past its limit, a
  held one included. It now leaves the answer to collection.
- **Allowed: a pass already dispatching can leave one hold behind.** A hold it
  records after the confirmation is cleared by the next acceptance pass.
- **Confirmed and fixed: the retired intent held its pool slot for good.** A
  refused Start returns its dispatch reservation, but retirement marks the
  intent dispatched, and a dispatched admission with no terminal record holds
  its slot and memory and blocks restart readiness. Nothing would ever record
  a terminal for an attempt the driver never saw. The retirement now records the
  canceled outcome a launched attempt would have, in the same write, unless a
  refused Start already recorded a failed one. Rejected:
  leaving the intent pending (it is retired by contract, and a `dispatching`
  row a crash left would still hold), and a slot rule that skips stopped tasks
  (a stopped task can still hold real containers).
- **Allowed: a coverage refusal still settles beside a clearable failure.**
  The coverage hook keeps its own one-attempt rule, which this work doesn't
  change.

Revisit when a second runner class gains a name derived from the invocation
that a stopped daemon's successor can look up, or when a Start can reach its
pre-job probe without holding the driver's lock.
