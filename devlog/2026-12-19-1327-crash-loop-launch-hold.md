# Hold Launches After Repeated Daemon Crashes

[Issue #4921](https://github.com/freeside-ai/freeside/issues/4921) sets
the threshold at three starts within ten minutes without a clean stop.
The third start follows two losses, before a third loss can exhaust a
chain's two re-runs. Ten minutes catches both rapid supervisor restarts
and crashes about five minutes into startup. Slower loops remain subject
to the per-chain limit.

## Process History and Recovery

One row per process replaces the proposed append-only start log. Startup
can retry without execution or recover in process. Using the same start
time as `/health` keeps those attempts from adding a loss or raising
another item after resume. A completed shutdown marks the row in the
last write before closing the store.
A crash on either side leaves an unclean or clean stop, respectively.

The open health item is the hold. Recording it with the start prevents a
restart from seeing the threshold crossed without the item. A separate
flag could diverge from the operator's decision. Resume concludes the
item and keeps the history because a decision gives no evidence that
the next start will succeed.

## Refutation

- **Confirmed and fixed.** A recorded attended attempt skipped new-work
  admission on replay. Injecting a failure before driver start reproduced
  a launch during the hold. Checking the item before attended dispatch
  keeps that attempt pending without changing drain or pause replay.
- **Confirmed and fixed.** A held review slot lets publication run under
  a drain or pause. Replay can launch a previously admitted review. The
  crash hold takes precedence over that exception.
- **Confirmed and fixed.** Skipping the publication loop also skipped
  cleanup of interrupted reviews. Run that recovery alone under the
  publication lock and record the hold on pending publications.
- **Confirmed and fixed.** Startup itself can launch a cordoned proof.
  Refusing a ward proof during startup can also leave execution off after
  resume. The daemon restores recorded proofs while held and runs the
  normal startup checks in the same process after resume. If restoration
  fails, it still serves the item without the driver.
- **Confirmed and fixed.** Always omitting the driver also stopped
  cancellation on host reconnect. The restored driver observes existing
  stages and handles lost hosts and task stops. A stage still at seeding
  would launch on recovery, so its launcher returns a retryable hold.
- **Confirmed and fixed.** A clock step backward could count starts days
  apart. Compare the earliest and latest of the three process times.
- **Confirmed and fixed.** The deputy's direct serve path did not recover
  in process. It now shares the recovery loop and keeps the process's App
  authority lock across retries. Usage refresh could launch a CLI even
  without a driver, so the held service starts without those collectors.
- **Confirmed and fixed.** Checking judgment roles can start a credential
  observer when a host token is unavailable. Configuring every role as
  off would falsely resolve existing role failures. The owner authorized
  deferring role lookup during startup instead. The existing task
  ownership records still support cancellation.
- **Confirmed and fixed.** The cordon starts sandbox probes even when
  adapter proofs are off. The owner extended the scope to guard both
  local startup and named host reconnects where those probes begin.
  The host observer stays active to cancel lost work. A canceled job
  must still report a failed probe, so only the hold read ignores job
  cancellation. The probe keeps the original context.
- **Confirmed and fixed.** Accepting earlier results could start research
  fetches or a diagnostic call. The recovery loop waits for its workers
  on exit, holds research until resume, and skips optional diagnoses.
- **Confirmed and fixed.** Marking an internal retry as a clean stop
  would lose a crash between attempts. The shell now distinguishes that
  cancellation from a signal and leaves the start unclean.
- **Disproved.** A crash at either side of the start transaction cannot
  separate the row from its item. Reopening the database showed neither
  change before commit and both afterward.
- **Disproved.** An acknowledged item still blocked dispatch, and a real
  resume decision let the same unattended engine launch on its next
  reconciliation pass. Reusing the process start then left the gate open.
