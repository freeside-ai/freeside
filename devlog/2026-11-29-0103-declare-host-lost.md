# Show a Host's Trouble and Declare a Host Lost

Issue #2167. Tier A (approvals and decision binding, runner admission,
cordon containment). The plan is §5.7, Host states and A host lost mid-run.
The owner kept the unit whole on 2026-11-29 ("Don't split large items")
after its plan proposed three parts.

## Decision

A named host that can't be reached and holds a launch offers the operator
one action, `declare_host_lost`. Accepting it sets the host's `lost`
condition and nothing else. Each attempt on the host is ended when the
driver next reads it, without asking the host. `lost` clears by itself, when
the returned host reports that nothing of a run is left on it and the daemon
holds no attempt there.

## Why the Accepting Write Only Sets the Condition

The attempts end from the stored condition, so a restart between the
declaration and the last attempt's end loses nothing, and no second record
can disagree with the first. Rejected ending each attempt in the accepting
write: an attempt's end is the stage driver's, with its intent on disk, and
a write that spanned both could fail between them.

The write trusts no part of the stored offer. It reads the host's conditions
and launches again and compares them with the binding, so the operator
decided about every attempt that ends. A launch added or ended since is a
refusal, not a smaller or larger declaration.

## Why the Driver Answers as Well as the Gate

The plan put the refusals in the host's cordon gate. After a restart a lost
host has no proof its starts can pass and may have no gate, so current policy
refuses its intents before any gate is asked, and the attempts would stay
open. The driver therefore ends them itself. It still checks each intent
against its admission, and skips only current policy, which decides whether
work may start or be imported. Nothing on that path does either: it commits
lost or failed. An attempt whose export the daemon already holds takes its
ordinary path.

The engine skips re-admission for a never-started attempt on a lost host for
the same reason. Re-admitting it would place it on another host with nobody
choosing to, which is #3784's decision and not this one's. A loss on a named
host is never retried by the daemon either.

## Why an Intent Remembers That It Was Handed Over

The plan read `Started` to tell a launch the host had from one it never got.
That can't be asked of a lost host, and it isn't sticky: it answers no until
the run claims its directory, after the launch was sent. The intent records
the handoff before the launch is sent, so a launch that may have reached the
host always ends lost, never failed as refused.

## Why an Interrupted Wait Reads as Detached

A call waiting on a silent host when the operator declares it would wait on.
It is given up as detached, not as a refusal, because the host may have taken
what was sent. Only the driver's recovery then ends the attempt, from the
intent's own record.

## Why the Report Is a Read and an Empty Report Is Strict

The report is what stands between a lost host and a second writer beside the
first, so one that couldn't read everything isn't complete and never clears
`lost`. It still names what it read. Rejected an error in its place: one bad
record, or a device process a live run just started, would hide that run from
the cancellation that ends it. A run counts until its end record exists, its
claim is recovery's, or the run-end scan, proved by its canary, finds no
process of it. A run nothing claimed counts unless its cancellation is
recorded, and so does a staged seed, because a launch can still be in flight
when the host answers. Devices come from the durable records, which outlive a
run's directory.

A lost host's runs are never released, since release removes what the report
reads. Clearing also needs the same `lost` the report was asked for, so a
report made before a second declaration can't clear it.

An empty report proves nothing about a launch still on its way. So clearing
needs that the daemon held no attempt on the host before it asked, that no
launch call to the host is unreturned (one abandoned on the declaration may
still be sending), and that the reports stay empty for three minutes, which
covers a launch left in the buffers of a connection that dropped: TCP sends
it again within about a minute once the path returns.

The report ends nothing. Rejected having it kill what it finds: `lost` is
set without proof of what runs there, and the run-end proof's kill belongs
to the supervisor and to recovery. The daemon asks the host to cancel each
run the report names, which a live supervisor acts on.

## Why an Operating Hold Doesn't Keep an Attempt

An attempt recorded and never started is ended by its dispatch, and an
unattended stop, a blocking notice, or another intent's refusal ends the
dispatch pass first. The attempts of lost hosts are therefore dispatched
before any of them, in every operating mode. That can't start work under a
hold: a host can't stop being lost, or be removed, while it holds the attempt.
The refused start saves its intent before its outcome for the same reason: the
outcome ends the hold.

## Why the Desktop Gate Reads `lost`

Desktop-control launches (#3836) landed while this unit was open. Their gate
decides whether a conformance pass may type on a host's console from the
attempts the store lists there. Declaring the host lost ends those attempts
while their runs may be alive, so the gate also begins no desktop pass while
the host is lost, and reads that after the attempts: a declaration between the
two reads is then still seen. Rejected listing the ended attempts until the
host's report clears them, which would keep a second record of what `lost`
already says.

A launch waits for a pass to let go of the desktop, with no limit. The
declaration ends that wait, and the host is read again once the desktop is
gained, so a wait that ends either way sends nothing to a lost host. The
desktop is let go when the launch call has returned and its refusal is
settled, not when the daemon gives up on it: an abandoned launch may still
reach the console. The attempt ends as lost, since the handoff is recorded
before the gate is asked. Rejected recording it after the desktop is gained,
which moves the record into the gate and lets a crash leave a sent launch
unrecorded.

The host's one `proof_not_current` covers only the cordoned class (#3836), so
its notice says it closes cordoned launches and no others.

## Refute-First

The report and the killing scan share one member loop. The old and new
`killMembers` agreed on every result and call over 200,000 generated process
tables. Fresh-context reviews of the whole change found these; each was
confirmed by a trace and fixed unless it says otherwise:

- `lost` could clear on a report taken before the last launch arrived.
- An unreadable run or device stopped every cancellation.
- The report read the claim before the cancellation, the reverse of the
  supervisor, so a run between the two could read as never to start.
- A run directory with no `ctl/` could never be canceled, so `lost` stayed.
- An operating hold kept a never-started attempt open.
- The pre-job probe, under the driver's lock, outlasted the declaration.
- An intent an earlier build launched forgot its handoff on returning to
  seeding.
- A closed workflow's launch that never started held its named host for good,
  so `lost` could never clear. Closing the workflow now ends it, as it did a
  Simulator launch.
- An attended restart kept a never-started production attempt open.
- A crash between a refused start's outcome and its intent could start the
  attempt again once `lost` cleared.
- The first settle time, 30 seconds, was shorter than TCP's longest wait before
  it sends a dropped connection's bytes again.
- A task Stop confirms an attempt on a lost host with no run-end proof.
  Allowed: the operator's word stands in for the proof (plan §5.7).
- A desktop pass already running when its host is declared lost goes on.
  Allowed: it began because the host had no started desktop-control run and no
  unreturned launch call, and no launch begins while it holds the desktop, so
  it shares the console with nothing. The launcher runs it, and can't be
  reached to stop it.
- A Simulator hold notice outlives its attempt until the next daemon start.
  Allowed: it changes nothing but the notice list.

## Accepted Limits

- **A run whose supervisor died with a process alive** isn't ended by a
  cancellation, and its marked devices aren't deleted. The operator ends
  them; `lost` stays until then.
- **A device the owner boots** on a host with an unfinished Simulator run
  counts as started during it until it is shut down.
- **A seed that arrived in part** stays a run in the report until the launcher
  restarts or the host drops the dead connection.
- **A quarantined intent** keeps its place until the next restart ends it, so
  its host stays closed until then.
- **A host removed and added again** is a new host and isn't lost. Removal is
  the operator's word that the machine is done with.

Revisit when a report keeps a host closed for something the operator can't
see or end from the machine itself.
