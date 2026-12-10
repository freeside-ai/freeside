# End a Ward Writer That Thrashes at Its Memory Limit

A ward writer that sits at its memory limit while rereading its file cache
from disk is now named and ended as a memory-limit failure. On #2382's real
root, 2 GiB writers were never killed for memory: their builds kept going
while the guest reread cache from disk, and they were lost at the 45-minute
stop limit. The ward now samples the running writer's `container stats`
every 30 seconds inside the wait it already runs. After 5 minutes of
pressure the stall notice says so; after 10 it ends the agent's processes,
so the writer fails as `memory_limit` with its declared size and #2503's
larger-size retry can take it. Work unit: #3412. Tier A by path
(`internal/ward/`, `internal/exec/stage/`, `internal/exec/claude/spec.go`,
and `internal/exec/claude/driver.go`).

## Decisions

- **Measure on the host with `container stats`, over reading inside the
  guest.** The stats read needs no exec into a guest that is already short
  of memory, and it reports both the limit and a running total of block
  reads. A sample counts as pressure when usage is at least 90% of the limit
  and reads since the last sample run at or above 4 times the declared
  memory per minute. Being at the limit alone is normal, because file cache
  fills any room; only the reread rate separates thrash from a full cache.
- **Set the multiple at 4, from the live proof.** On Apple container 1.1.0,
  `bash scripts/check.sh daemon lint` at 2 GiB sat at 98 to 99% of its limit
  and reread 34 to 127 times its declared memory a minute; at 6 GiB it
  peaked at 0.07 times and stayed under half its limit
  (`docs/spikes/ward-density.md`, Memory Thrash). The contract allows any
  multiple from 0.15 to 16.9. Four leaves a wide margin above healthy work
  and still catches #2382's production cases, which averaged 15 and 24
  times over whole attempts, so slower thrash than the proof's is caught.
- **Treat any doubtful sample as no pressure.** A failed read, a missing
  field, a limit that isn't the declared size, or a counter that went
  backward resets the run of pressure samples. The watch can only end a
  writer early, never keep one running past its stop limit, so a false
  negative costs what the stop limit already costs, and a false positive
  would cost a healthy writer.
- **End the writer with an in-guest kill of the agent's UID, over stopping
  the container.** A root exec drops to UID 1001 and signals each process
  whose real UID is 1001 by PID, then sweeps with `kill -KILL -1`, so it
  reaches only the agent's processes. The command succeeds only when one of
  the per-PID signals landed, because a bare `kill -1` from UID 1001 exits 0
  whenever any root process but PID 1 exists, even with no agent running.
  Until an agent process exists, as during root preparation, the end fails
  and the ward tries again at the next sample. The root launcher survives and writes the outcome
  marker with status 137, so the end takes the existing path: the journal's
  memory-limit mark, `writerFailureError`, `MemoryLimitError`, and recovery
  from the journal bit. Stopping the container would leave no marker and
  read as a loss. The live proof showed the exec took 12.5 s on a thrashing
  guest and left the marker. The agent's UID and GID moved from
  `exec/claude/spec.go` into `ward` so the end command and the launch
  command name the same account.
- **Keep the evidence on the notice and the log, over a journal field.** The
  measured rate is in the stall notice and the `ward launch` log line; the
  journal records only the memory-limit kill it already records. A new
  journal field would be a contract change for evidence nothing decides
  from.
- **Report memory pressure as its own stall state, over re-reporting each
  sample.** The stall hook fires when the stalled flag or the presence of
  pressure changes, carrying the rate measured then. Re-reporting every
  sample would resolve and reopen the notice each minute as the rate moved.
  The notice keeps the code `invocation_stalled`, so the app and API see no
  new diagnostic.

## Refute-First Record

- **The end could reach the wrong container.** Disproved by trace: the end
  runs only from the writer wait's `running` callback, which
  `waitStoppedObserving` calls after the same poll's inspect proved the
  container is this run's and running (`handoff.go`).
- **The end could outlive the stop limit or lengthen the wait.** Disproved
  by trace and test: every stats read and the end exec run under the wait's
  own deadline context, and
  `TestHandoffThrashWatchLeavesTheWriterStopLimit` shows a thrashing writer
  with a stop limit shorter than the end window ends at the same poll, with
  the same error, as one whose stats never read.
- **The kill could stop the launcher before it writes the marker.**
  Disproved live: the launcher runs as root and survived, writing
  `proof-nonce 137`.
- **A successful end could kill nothing (fresh-context review).**
  Confirmed and fixed. Linux's `kill_something_info` ignores EPERM targets
  and returns 0 when it counted any process, and the root launcher shell is
  never PID 1, so the first end command exited 0 in a guest with no UID-1001
  process. The watch would then have stopped watching, and a writer
  thrashing during root preparation would have been recorded as
  memory-limit killed whatever its outcome. Reproduced live in the project
  image: the old command exited 0 with only root processes; the new one
  exits 1 there, and 0 with agent processes running, leaving the agent's
  status at 137 and the root processes alive.
- **Declined from the same review.** The notice keeps the rate and duration
  from the report that opened it, by the decision above; a rate dip resets
  pressure and reopens the notice after another 5 minutes, at most once per
  notice window. A phase-aware notice for thrash during root preparation was
  declined: the end now waits for the agent to start, which the notice's
  wording already allows, and the failure log is written once per writer.
- **Declined from the second review, which found no blocker.** An end whose
  exec loses its status because the launcher exits and the container stops
  first would fall back to a plain writer failure; three live runs where the
  launcher exited as soon as the agent died all returned exit 0, so the race
  wasn't reproduced. An end landing after the agent exited, on a leftover
  UID-1001 process, marks the kill bit on a writer that may succeed, as a
  kernel kill of the same process already does. An agent that interferes
  with the end shell, which runs as its own UID, only leaves the writer to
  its stop limit and gains nothing.

## Revisit When

- The ward's container runtime moves past 1.1.0, since the stats fields and
  their meaning are read from 1.1.0's output.
- A second provider's writer runs in the ward under a different UID.
