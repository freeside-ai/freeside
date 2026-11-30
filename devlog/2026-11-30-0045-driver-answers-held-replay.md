# The Driver Answers a Held Attempt's Replay (#3893)

Chose letting the stage driver answer the replay of a started attempt whose
configuration moved over the engine judging the attempt from Inspect, because
Inspect answers running both for an attempt the driver is collecting and for
one it has quarantined. The engine could only hold both, so an attempt whose
outbox entry was still pending when its host's build was replaced kept a notice
that said the daemon couldn't recover it, while the driver was recovering it.

Source: issue #3893's contract and implementation plan.

## Decision

- **The driver checks what it holds.** `Driver.AuthenticateStart` asks the
  start check of an invocation it has no intent for. For one it holds, it
  checks the admission and leaves current policy to the intent's own re-check
  under the lock, which reaches `ErrDuplicateStart` for an attempt the driver
  still owns. A new invocation passes the start check there and again before
  its intent is saved.
- **A quarantined intent keeps the start check.** Nothing in this process
  collects it, so it isn't an attempt the driver still owns, even where the
  check that quarantined it would now pass.
- **The engine marks a duplicate dispatched.** The existing bookkeeping does
  it. Nothing launches, and no notice is raised.
- **A refusal holds the attempt and keeps its reservation.** The writer may be
  running, so its pool slot isn't given away.
- **Only a refusal for the moved configuration raises the notice.** Any other
  is handled as a refused start's is, so a stored policy that disagrees
  surfaces instead of reading as a moved configuration.
- **A retryable refusal waits** as a pending start check does. An unreachable
  authority is the main one, because the restart that replaced the build also
  emptied the authority's cache.
- **Inspect's refusal for the moved configuration is replayed too.** The plan
  left that branch alone. Inspect gives the refusal and running in turn, and
  dispatch and acceptance each inspect once a pass, so dispatch could read only
  the refusal and never file the notice. With #3894 it always would.

## Rejected

- **Exempting cordoned attempts in the engine:** it can't see the intent's
  phase, so a seeding intent would look like a running one.
- **Marking the entry dispatched without calling Start:** it would skip the
  driver's re-check.
- **Waiting for a terminal before settling:** the pool wouldn't count a running
  attempt whose entry was still pending.

## Refute-First Record

A fresh-context reviewer read the uncommitted change, prompted to refute it. It
ran the affected tests and read the rest.

- **A launch, an intent, or a credential on a weaker check:** not found. Under
  the lock a found intent answers duplicate, and an unknown one passes the
  start check before its intent is saved. The relaunch makes its own.
- **A forged field selecting the weaker path:** not found. The spec is compared
  with the stored admission, and the class comes from stored records.
- **A hidden cause, confirmed and fixed:** a draft held every unclassified
  refusal with the notice, to keep the engine running past a quarantined
  intent. It also hid store faults and filed a wrong remedy for them. The start
  check a quarantined intent now gets refuses it for the moved configuration,
  so the conversion is gone.
- **README overclaim, fixed:** a passed proof that lacks a capability also
  holds with no notice.
- **Accepted, a run handed over that its host never started:** it settles as
  dispatched, the relaunch then refuses it, and its run holds. #3855 gives a
  dispatched entry the same end. #3894 covers that hold's missing notice.
- **Accepted, one pass of released reservation:** a host whose build is put
  back between a refused check and the pass that reads it has the attempt
  released as an ordinary refusal, and the next pass takes it again and
  settles. The pool can run one over its limit for that pass.
- **Accepted, readiness:** the kept reservation counts against a drained
  restart's readiness, as a dispatched attempt's does, until Stop. The contract
  requires the reservation kept.
- **Deferred, older than this unit (#3907):** with the configuration
  unmoved, a refused replay of a started attempt still releases its
  reservation, and an unclassified refusal stops the engine.

The pre-push review, by three more fresh-context reviewers in turn, found no
launch on a weaker check either.

- **A quarantined intent settled as dispatched, confirmed and fixed:** a probe
  quarantined a run on a check that later passed, and the replay answered
  duplicate, so the entry was marked dispatched though no process would collect
  it until a restart. The draft and the refute pass had taken the duplicate answer
  as proof the driver owned the run.
- **A notice never filed, confirmed by reading and fixed:** the Inspect answer
  above.
- **A failed notice write read as the hold, fixed:** it was joined with the
  refusal, so it ended the pass quietly. It surfaces alone now, as it used to.
- **Accepted, a late started milestone:** an attempt acceptance ends while its
  check runs outside the pass gets its started milestone after its terminal.
  The contract asks for the milestone, and an unmoved replay already did this.
- **Accepted, a stale notice:** a named host that stops naming its
  configuration while a check runs, and names it again, files the notice from
  the old answer. The next check settles the attempt and releases it. A notice
  filed under one build also stays while the next build waits for its proof.

## Revises

- `2026-11-19-2325-readmit-unstarted-attempts.md`: a started attempt no longer
  holds with a notice by itself. The driver decides, and a held one keeps the
  reservation that note had every refusal release.
- `2026-11-29-1719-collect-after-build-replaced.md`: settles the failure its
  refute-first record deferred to this issue.

Revisit when the driver can answer `ErrDuplicateStart` for an intent it hasn't
re-checked against current policy, or when #3807 decides the uncordoned class.
