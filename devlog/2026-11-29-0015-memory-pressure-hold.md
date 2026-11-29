# New Launches Withheld Under Memory Pressure (#3423)

Chose to record each host's memory pressure as its stored `memory_pressure`
condition and have store placement close a host that carries it, over
handing placement a timestamped reading, because placement already decides
from host records inside the admitting transaction. A reading can only
withhold: normal pressure never places a launch above the host's count.

Source: issue #2162's enum, #3423's contract and implementation plan; plan
§5.4 (Machine Capacity); the level's behavior measured in
`docs/spikes/cordoned-shared-host.md`, item 9.

## Decision

- **Pressure is a room condition, like the count.**
  `ExecutionHostCondition.ClosesEveryLaunch` stays false for it. Placement
  asks it beside the count, after a held place is kept, so a launch that
  holds its place keeps its host. Making it close every launch would have
  moved a held launch off its worktree host.
- **A stored condition instead of a sample with a maximum age.** Each read
  either replaces the last reading or closes the host, so what placement
  reads is at most one read interval old, plus the read: 10 s on the
  daemon's host, and the 30 s between hellos plus a hello's 10 s timeout on a
  named one. A sample would add a table and a clock
  comparison for the same bound. The cost is that a failed write leaves the
  last condition until the next read; the admitting write uses the same
  store.
- **A host is closed until its first reading of each daemon run.** The
  daemon's host is read before the composition returns, and a first reading
  that can't be recorded fails the composition. A named host is set under
  pressure before its observer starts, and is refused as uncomposed if that
  write fails. Startup still never waits on the network.
- **Only exactly 1 is normal.** Every other level withholds, one the kernel
  doesn't define included, and so does a level that can't be read. Off macOS
  no level can be read, so a host is closed there, where no cordoned launch
  runs anyway.
- **The hello's field stays in this unit.** It is a package-private wire
  format whose version is the build's, none of the shared packages that
  `kind:contract` covers, and feature units have changed it before.
- **Warded launches and calls are not held.** The memory budget bounds
  wards, and a warded launch has no cordoned hold to wait under.
- **An uncordoned launch no host is open to keeps the fact it had.** When
  the engine finds every host closed to it for another reason
  (`placeUncordoned`), it holds before the store's placement, so its fact
  names those reasons and neither the count nor the pressure. Pressure alone
  never closes a host there: the store does that, and names it.

- **A refused launch meets the hold again when it retakes its place.** A
  refused start gives the launch's place back, and the engine starts the
  recorded admission again on its host without placement, so
  `RequireReplayPlace` asks the pressure and the count there. The count was
  not asked before either, but the hold delays the launch, so another could
  take its place and the launch would start above the count once the
  pressure cleared. It refuses outside the cordoned launch order, because a replay waits on its recorded host alone
  and a wait records no hosts. It moves no launch: placing an unstarted
  launch again is #3784's question. This takes one call in
  `internal/engine/invocation.go`, which #3423 declared for tests only.

## Rejected

- **A hold-down before clearing.** A level that flaps writes the host record
  at most once per read. Revisit when that proves noisy.
- **Reading the level again when a placed launch starts.** A launch placed
  just before the level rose still starts; the contract accepts the window.

## Refute-First Record

The reading feeds scheduling only. It grants nothing and reaches no
credential, so an untrusted launcher that lies about its level can only
close its own host or leave it bounded by its count.

**Confirmed and fixed (fresh-context review, round 1, with a failing
test):** a launch whose start was refused started again on a pressured host,
because the replay in `recordAttempt` runs no placement. Fixed by
`RequireReplayPlace`. Round 2 found that the fix gated the pressure and not
the count, so a launch delayed by the hold could start above the count; the
gate now asks both, and lists both. Round 3 found no blocker; its one confirmed case, a launch
that ended with its dispatch row open being held, is fixed with a test.

**Allowed:**

- `memory_pressure` can outlast its observer, on the record of a host this
  daemon doesn't compose (its own with no cordon, or a refused named host).
  No launch is offered there, so nothing is wrongly held or admitted. The
  README says so.
- A launch the driver knows can have had its reservation released: a daemon
  that crashes after the start, then refuses its start authority. The gate
  then shows that running launch as held until its host is open. The run
  itself goes on and its result is collected. The release is the defect, as
  it is for the usage pool, and #3801 owns its sibling.
- A held replay has no place in the launch order, so a newer launch can take
  each freed place ahead of it, and it can take one ahead of an older
  waiter. Giving it a place would hold newer launches off hosts it can't
  use. #3791 gives a wait its hosts, which settles both.
- An older cordoned launch that waits on pressure can hold a newer
  uncordoned launch whose host is open. The full count already does this;
  #3791 owns the order.

**Disproved (tried, each with a test that holds):** a missing or failed
reading placing a launch; a hello with no level reading as normal; a held
launch moved by pressure; a normal reading placing above the count.
