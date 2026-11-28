# A Simulator Run's Devices Are Tagged, and Others Hold Its End

#3630 runs a project's writer with the iOS Simulator on a host whose run
account isn't the daemon owner's. The cordon's run-end proof finds only
processes in the run's sandbox, and a Simulator device runs outside it, so
a run's end needed a rule of its own for devices. This note records that
rule, the limits the owner accepted, and how the unit keeps it. Classes and
placement: `devlog/2026-11-28-0947-uncordoned-classes.md`.

## Tag the Run's Devices and Hold for the Rest

Chose, as the owner decided on 2026-11-28, to give each run a prefix for its
devices' names, delete at its end only devices that carry the prefix and
weren't there at launch, and hold the end while any other device that wasn't
running at launch is running. A device's record on disk names no creator,
and the owner's sessions share the run account, so nothing else tells whose
a device is. The rule's routine mistake delays an export until somebody stops
a device. Rejected:

- **Let the run own the window:** delete every device that appears while it
  runs. Its routine mistake deletes a device one of the owner's sessions made.
- **Trust the one-at-a-time rule alone.** It separates runs from each other
  but not from those sessions.
- **A per-run device set, and a broker.** Rejected before, for the reasons
  in `devlog/2026-11-25-0151-cordoned-runs-on-hosts.md`.

The owner accepted two limits. A stopped device without the prefix stays,
with whatever the run put in it, so a run can stop one before it ends and
avoid the hold. A device already running at launch isn't covered, so a run
could use one of the owner's and leave its app there.

## The Hold Has No Timeout and Covers Every End

Chose a hold that waits for the devices however long that takes, over one
that gives up. Giving up could only export a run whose device may still be
writing its worktree, or end it lost while the device lives. Canceled,
stalled, and lost runs take the same step, because their devices outlive
them the same way. The supervisor holds, since it already outlives a daemon
and launcher restart, and it writes the end it was about to record first,
so recovery after its death or a reboot records that end and a clean run
still exports.

## One Simulator Run per Host, Under `cordoned_count_full`

Chose to count Simulator runs per host in the admitting write and to show
the wait as `cordoned_count_full`, 1 of 1, as #3631 plans for a desktop run.
Rejected `no_simulator`: it means the host can't run the Simulator, so using
it for a busy host would change its meaning, which the contract rules treat
as a rename. A new condition would be an API change with no reader that
needs one. The launch joins no cordoned launch order, so it holds back no
cordoned launch. Placement (`devlog/2026-11-28-1028-cordoned-host-placement.md`)
passes over a host another run holds, and the write's own gate refuses one
there, so placement stays ordinary scheduling.

## A Backend per Class on One Runs Root

Chose one backend and suite per class, over one backend that takes the class
per launch. The class decides the rule file, the suite's expectations, the
capabilities, and the configuration digest, so a backend of one class can't
run or prove another. `New` stays the cordoned constructor and `NewForClass`
takes the class. A run's later operations read the run's own records, so any
backend on the root performs them, and the launcher's frames for them carry
no class. The cordoned rule file and digest are pinned by a test to their
values from before this unit, so a cordoned proof stands.

## Where the Delete's Evidence Lives

The supervisor decides from the baseline it read into memory before the
program started, and recovery from the record of it. The records are under
the runs root, outside the run's directory, so they outlive it and #2167 can
read a missing end half as devices that may remain. `deviceEnd.owned` is the
one gate on a delete. It is checked again on a fresh list right before each
delete, and simctl gets an identifier it must match, never a name or a word
such as `all`.

Chose a wait that reads processes from the kernel beside `simctl`'s list,
because `simctl` lists one device set at a time and XCTest's clones are in
another. A `launchd_sim` whose device can't be told holds unless the same
process was there at launch. Three device helpers run outside a device's
process tree and name no device, so they count only when the run had a
device and no device from before it runs.

## The Plan Edit Rides in the Pull Request

The `docs/plan.md` §5.7 edit is material: it narrows "the devices the run
created" to the devices the run marked, plus the hold. It rides in #3630's
pull request, in its own commit, because it states the rule that pull request
implements, and either alone would leave the plan and the code disagreeing.
Revision 141.

## Refute-First Pass

Two checks tried to prove the change wrong, aimed first at the delete path:
fresh-context reviews of the whole change, and a mutation run that broke each
part of the delete gate, the hold, and the records in turn, every one of
which a test caught. Neither found a path that deletes a device that was
there at launch or lacks the prefix.

- **Confirmed, fixed:** the supervisor wrote the end it held only after the
  step's first pass, so dying during an ordinary shutdown ended a clean run
  lost. It now writes it before the step's first command.
- **Confirmed, fixed:** a device's processes were read once per pass, before
  another device's shutdown could take minutes, and a later boot's were kept
  only in memory. They are now read right before each shutdown, and the
  record grows with them.
- **Confirmed, fixed:** a hold with an unreadable list wrote the same error
  every five seconds, with no end.
- **Allowed by §14:** a process the run moved out of its device's tree, by a
  double fork or by stopping the device itself, isn't seen, so it can outlive
  the step and still write the worktree. Plan §14 accepts that a Simulator
  run's device processes run outside the rule file and the run-end proof and
  reach everything the run account can, which includes removing the records
  or killing the supervisor. While the supervisor lives, no record a device
  process rewrites makes it delete another device. A forged end record makes
  it skip the rest of the step.
- **Allowed by §14:** a run could rename a device the owner made during it to
  its prefix and have it deleted. It could delete that device itself.
- **Allowed:** a supervisor that dies between the baseline and the program's
  start leaves a run that takes the device step, so a device the owner boots
  meanwhile holds it. It fails safe.
- **Confirmed, fixed:** one run per host was counted by the pool slots held.
  A start that fails gives its slot back and starts later under the admission
  it has, with no second admitting write, so two Simulator runs could share a
  host. The count is now of every admission there that hasn't ended. A closed
  task's launch that never started would then hold its host for good, so
  retiring it records that it ended.
- **Confirmed, fixed:** before a host's first answer, a started attempt there
  read as admitted under another configuration, which raised a false notice
  and held every launch. Now only that attempt waits.
- **Confirmed, fixed:** a start refused by an extra host's proof,
  configuration, or probe ended the whole pass, so a host that was off held
  back every other launch. It now holds only that attempt.
- **Confirmed, fixed:** an extra host's pre-job check ran under the stage
  driver's lock with no deadline, full pass included, so one busy or silent
  host stalled every inspection, start, and cancellation. An uncordoned job
  now waits for no pass, its probe is bounded, and a changed configuration is
  proved when the host's hello names it. The driver's other question of a
  host under that lock, whether a run started, is bounded too.
- **Confirmed, fixed:** a launcher that restarted under the same configuration
  had lost its declaration, and a pass a dropped connection cut short counted
  as run, so either refused every start until the next doctor pass. Each hello
  now names the launcher's process, and both are proved again at the next one.
- **Confirmed, fixed:** a probe cut short by that bound or a dropped connection
  withdraws the launcher's declaration with no record of it in the store,
  which left the class refused the same way, and a hung host was asked again
  on every pass. The class is now proved again at the next hello and asked
  nothing before it.
- **Confirmed, fixed:** a start the driver refused before it saved an intent
  has an outcome already, so retiring it in a closed workflow failed on every
  pass.
- **Confirmed, fixed:** a host that named its configuration while an attempt
  was being admitted again made the fresh admission equal the stored one, and
  that refusal stopped the engine's loop. The stored admission then stands.
- **Confirmed, fixed:** a closure committed between retirement's read and its
  write retired a launch without its end, which held its host for good. The
  write now runs only once the read found the workflow closed.
- **Confirmed, fixed:** the publication lane and a discussion's answer retire
  a closed workflow's work beside the engine's pass, so either could end a
  launch the pass was starting and free its host. Only the pass ends one now.
- **Declined:** an extra host that answers its probe slowly holds the stage
  driver's lock for up to the probe's bound of a minute. The driver probes a
  cordoned launch under that lock the same way, with no bound.
- **Deferred:** a held run whose host's Simulator configuration then changes,
  as a launcher update does, isn't recovered, since a started run ends only
  under the configuration it was admitted with. It exports nothing, and Stop
  ends it.
- **Deferred:** a launch the driver had saved but not started when its daemon
  stopped isn't restarted once its task is closed, as for every class, so its
  host stays taken until Stop records its end.
- **Deferred:** a connection lost during a launch's own probe records a failed
  run that the launcher may still claim and start, so two runs can share a
  host. Neither deletes the other's devices, which carry their own prefix.
- **Deferred:** a full pass on a host that accepts and never answers has no
  deadline, so it holds the doctor's passes of later hosts. It was so for the
  cordoned class.
- **Deferred:** a removed host stays in the proof runner until a restart, so
  the next doctor pass can fail on it. It did before this change.
- **Deferred:** a Stop of an admitted launch that never started can't be proven
  for an uncordoned class
  (`devlog/2026-11-28-1325-confirm-unlaunched-stop.md`), so its host stays
  taken until its workflow is closed.
- **Declined:** a host removed between the read of its proof and the admitting
  write ends one dispatch pass. No admission is stored, so the next pass
  places anew.
- **Declined:** a forced drain waits on a held run. It asks for that run's
  end, which the hold exists to withhold; the notice names what to shut down,
  and the operator can leave.
- **Allowed by §14:** a device caught shutting down or being created at the
  baseline counts as already running, so a run that later boots it isn't
  held.
- **Disproved:** a failed Inspect stranding a closed task's unstarted launch.
  An unstarted launch's Inspect fails only when the store does, and then the
  write that would retire it fails too.
- **Allowed:** a run that makes devices until a record outgrows 1 MiB holds
  its own end, and a helper that outlives its deleted device holds it with no
  device to name. Both fail safe.
- **Allowed:** when a wait on a host fails and the read after it fails too,
  the notice stays open until the next wait on the run or the next start. A
  stale notice is safer than none.
- **Disproved:** a class's passes overlapping another's on one host. Each
  pass's stand-ins carry a nonce of its own. The comment that said they never
  overlap was wrong and is fixed.
- **Allowed:** after a reboot CoreSimulator's service may not be registered
  until something uses it, which would fail the Simulator suite's control. The
  cordoned pass runs first on every join and schedule, and uses it. If that
  isn't enough, the class stays unproven until the next pass.

Revisit when macOS records a device's creator, when a live run shows that
`launchd_sim`'s arguments don't name its device's data path (then the pid
rule alone stays), or when a desktop run and a Simulator run share a host
(#3631).
