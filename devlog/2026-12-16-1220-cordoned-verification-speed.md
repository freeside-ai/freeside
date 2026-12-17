# Keep Go Test Inputs Stable Across Cordoned Checkouts

For #4817 the daemon test step outlasted the other lane, including
convergence. Removing the container's limits alone left complete checks
above six minutes. The representative change touches the engine, so a
new binary can still make the first verification expensive. A repeated
pass and a first use need separate evidence.

The cordoned recipe gives Go four package workers, eight logical processors
per process, and a GC target of 200. Each integration partition has its own
Go process alongside the other packages. Starting more workers spent more
memory without reliably shortening verification. Keep the smaller heap
and worker limits in the 2048 MiB proof container. The recipe opts in and
the launcher layout selects the settings. A changed layout falls back to
the container limits.

Go's test input log showed thousands of lookups of PATH in integration.
The launch-specific directory held the commit-plan tool that daemon tests
do not use. Remove just that prefix inside the test subshell. Keep the
existing host tool order, decoy, sandbox, slot, and cgo checkout pins.
Run the integration families that read checkout fixtures together. Those
reads include the drift replay corpus, the publication template, and the
Claude usage capture. A new workspace invalidates their results. We chose
compiled discovery and a final multiset check so a stale grouping hint
cannot drop a test. CI keeps its original shard plan.

A private copy of a sealed Go build cache saved time against a cold build.
Validation and copying alone cost about 0.4 seconds for 564 MB on the mini.
A build on the normal warm cache already took only a few seconds. A new
cache trust boundary would leave the dominant test work in place. Keep
the existing cache policy and measure real execution with a separate
uncached control. The benchmark uses only trusted revisions in a private
campaign. Host account caches remain untrusted under plan §5.7.

Repeating a patch can reuse the integration results even though each
import has a new commit ID. A pilot fell from 415 to 248 seconds that way.
Report this separately. For a first application to warm inputs, reverse
the real patch during warm-up and start each trial from an independent
copy of that cache. Reject any cached engine or integration result in
that comparison. This keeps the measured edit identical across sides
without changing production cache keys or passing a test bypass flag.

## Checks That Could Have Disproved the Change

- The vocabulary gate must still report every matching file. A comparison
  on tracked and exported trees produced identical output across 1,230
  inputs in each mode. Literal pathspecs keep wildcard names from bringing
  an excluded test file back into scope. A failed batch fails the check.
- A connection to a reused port can reach a different listener during
  verification. Check the original Ward proxy listener and completion
  signal at network deletion. Delaying its close until after deletion
  failed the revised assertion. The real teardown passed 25 repetitions.
- A passing timing with missing or stale evidence would understate the
  cost. Replaying saved reports with altered checkout, recipe, admission,
  release, milestone, and artifact fields caused the validator to reject
  them. Concurrent failure tests compare the transcript with serial
  evidence and require drained lanes before a base comparison.

Revisit the grouping when the suite changes its checkout reads, and the
limits if a smaller eligible host shows sustained memory pressure.
