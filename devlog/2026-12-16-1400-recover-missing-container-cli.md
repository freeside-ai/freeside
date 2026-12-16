# A Missing Container CLI Restarts Prod When It Returns

An installed `prod` that started driverless because its container CLI was
gone now starts again on its own once the file is back (#4832). A failed
cordon proof on the daemon's host already recovered without a restart; this
unit only proves that with tests. Tier A by path, in
`internal/daemoncompose/`: `host_checks.go`, `stored_execution.go`,
`start.go`, `app_authority_gate.go`, and `execution_pause.go`.

## Retry One Typed Cause, Not Start Failures in General

Chose a typed `MissingContainerCLIError` that only the `host_tools.container`
stat check raises, for `fs.ErrNotExist` alone, over retrying every
`host_check_failed` start. The missing file is the one host-check failure
that a routine event (a CLI update that removes and reinstalls the binary)
both causes and fixes without an operator. A file that is there but not
executable, a parent that can't be read, a settings fault, or any other
check needs a decision, and a timer would only repeat the failure.

- **Single cause only.** `MissingContainerCLIOnly` walks the error chain the
  way `JanitorMintHoldsOnly` does and refuses a join of two or more faults, so
  a missing CLI beside anything else keeps the ordinary card and no retry.
- **Installed `prod` only.** The classification runs only where mint-hold
  recovery runs, so a deputy or a flag-composed daemon never retries.

## Recovery Is a Process Restart, Not a Resume

Chose to stop serving and run the whole start again in the same process, as
mint-hold recovery does, over calling `execution resume` or skipping gates.
The new start reads the settings, the pause, the drain, the writer lock, the
rig lease, and every host check afresh, so a pause or stop taken while
waiting, a drain, a held lease, or a second blocker wins exactly as it would
after a reboot, and nothing the retry does clears a human's control. Queued
work starts once because the fresh start is the only driver that composes.

- **The probe reads current settings.** Each probe resolves the configured
  path from the stored instance settings, so a setting changed to another
  path also starts again (that new path may itself be missing, which the
  start then reports). A settings read error keeps waiting and logs it.
- **Restart only once the container system answers.** A probe on the
  unchanged path restarts only when the file is executable and
  `container image inspect` of the exporter image either finds it or
  reports it missing. After a CLI update the binary returns before the
  operator runs `container system start`; a restart in that gap would fail
  the image check, which is not retried, and leave `prod` driverless for
  good. An image genuinely missing from the store still restarts, so the
  start reports that fault itself.
- **Bounded backoff across starts.** 15 seconds, doubling to 10 minutes, and
  the backoff survives each restart, so a CLI that appears and vanishes
  can't make `prod` restart more often than that. A stop cancels the wait.
- **The restart waits out a brief lock holder.** Between two attempts the
  database lock is free, and a `freesided inspect` or `execution status` run
  in that window takes it to read the stopped database. The restart retries
  the lock every 100 milliseconds for up to 5 seconds, and only then fails
  the process as before. This also covers mint-hold recovery, which had the
  same window.
- **No moving text in the card.** The card's reason names the path and says
  `prod` checks again; the last attempt is shown by `execution status`
  (`recheck`), so a probe never rewrites or duplicates the card.

## A Failed Local Cordon Proof Needs No Restart

The cordon proof is per host: a failed pass sets `proof_not_current` on that
host and holds its cordoned work, while the driver, the ward, and other
hosts keep running. The doctor schedule reruns the full pass, and a pass
whose record failed to write (`cordon.ErrConformanceRecord`) leaves the
condition set. Chose tests over new code here: one in
`cordon_proofs_test.go` for each host, and one engine test showing a queued
writer stays held across reconciliations, isn't admitted by a pass for
another configuration, and starts once after a fresh pass.

## Refute-First Findings

A fresh-context reviewer tried to prove the change wrong before commit.

- **Confirmed and fixed:** the brief-lock-holder race above (found by an
  end-to-end test run under load); the root-run CI case where a 0o000
  directory reads as absent, so that test case skips as root; the card
  promised a restart once the CLI was back, though a non-executable file
  never restarts it, so it now says once an executable CLI is there; a probe
  could run after a stop and log a spurious warning; the end-to-end test
  checked only one failed probe; and, from the pre-push review, a probe
  landing between a CLI update and `container system start` restarted into
  an image-check failure with no retry.
- **Disproved by a check:** a card regexp mismatch, an unhandled enum
  state, a typed-nil error, recheck state carried across starts, a restart
  that skips a gate or calls resume, retries for other causes, duplicate
  cards, and timer or goroutine leaks.
- **Allowed:** a stat on a hung network mount delays a stop until the stat
  returns; a container CLI path on such a mount is not a supported setup.
  Settings that stop loading keep the card's recheck promise while the
  probe logs each failure, since `execution status` shows the probes. An
  operator restart that ends serving as a probe timer fires may log one
  spurious probe warning; it changes nothing.

Revisit when another start check gains a cause that clears without an
operator, which would be the third retried cause after mint holds and the
container CLI, and a shared retry type would pay off.
