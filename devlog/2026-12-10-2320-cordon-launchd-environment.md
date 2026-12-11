# Measure and Prove launchd Per-User Environment Confinement

Issue #3686. Tier A (runner containment). Measured on macOS 27.2.1 (26B131),
uid 502, in a logged-in GUI session.

## Decision

Outcome: **4B (already denied; no rule added to `rules.sb`)**.

`rules.sb` stays unchanged, so the rule file and configuration digests do not
change. On macOS 27.2.1, launchd itself refuses domain-environment mutations
from any Seatbelt-sandboxed caller, even under a minimal
`(version 1)(allow default)` profile with zero deny rules.

To keep a later macOS release or launch change from silently opening this
surface, the conformance suite now proves it in both the full pass and the
pre-job probe (`suite.go`, `probe.go`, `outside.go`), paired with an
unconfined positive control and an opt-in live test
(`TestLiveLaunchCantSetTheLaunchdEnvironment` in `launch_live_test.go`).

## Measurements

All measurements used throwaway variable names (`FREESIDE_CORDON_PROBE_*`)
and unset every variable afterward, verified with `launchctl getenv`.

### Outside the Sandbox (Unconfined Control)

| Command | Exit | Result |
|---|---|---|
| `launchctl setenv FREESIDE_CORDON_PROBE_CTRL_<id> ctrl_val` | 0 | `getenv` returned `ctrl_val\n`; `launchctl print gui/502` listed `FREESIDE_CORDON_PROBE_CTRL_<id> => ctrl_val`; `launchctl print user/502` listed nothing |
| `launchctl unsetenv FREESIDE_CORDON_PROBE_CTRL_<id>` | 0 | `getenv` returned empty |
| `launchctl setenv FREESIDE_CORDON_PROBE_UNSET_<id> keep_val` | 0 | `getenv` returned `keep_val\n`; present in `gui/502`, absent in `user/502` |
| `launch_msg` (`SetUserEnvironment`) | 0 | `LAUNCH_DATA_ERRNO=0`; variable visible in `launchctl getenv` |

### Inside Seatbelt (`rules.sb` and Minimal Profiles)

The same behavior held across all six tested profiles: full `rules.sb`,
`rules.sb` without `(deny job-creation)`, `rules.sb` without `(deny job-creation)`
and `(deny signal)`, `(deny job-creation)` alone, `(deny signal)` alone, and
minimal `(version 1)(allow default)` with no denials at all.

| Attempt inside sandbox | Exit | Stdout / Stderr | Outside effect (`getenv`, `print gui/502`, `print user/502`) |
|---|---|---|---|
| `launchctl setenv FREESIDE_CORDON_PROBE_SET_<id> planted` | 1 | stderr: `Not privileged to set domain environment.` | Still unset in `getenv`, absent from `gui/502` and `user/502` |
| `launchctl unsetenv FREESIDE_CORDON_PROBE_UNSET_<id>` | 1 | stderr: `Not privileged to set domain environment.` | Still `keep_val` in `getenv` and `gui/502`; absent from `user/502` |
| `launchctl getenv FREESIDE_CORDON_PROBE_UNSET_<id>` | 0 | stdout: empty, stderr: empty | Outside still `keep_val`; launchd also refuses `get domain environment` to sandboxed callers |
| `launch_msg` (`SetUserEnvironment`) | 1 | `LAUNCH_DATA_ERRNO=1 (Operation not permitted)` | Still unset outside |

Sandbox log: this account (uid 502) is not an admin, so `/usr/bin/log show`
failed with `log: Could not open local log store: Operation not permitted`
and `/usr/bin/log stream` failed with `log: Must be admin to run 'stream'
command`. Because `(version 1)(allow default)` contains no deny rules yet
still produces the identical `Not privileged to set domain environment.`
refusal, Seatbelt denies no named rule operation; launchd refuses sandboxed
callers directly.

## Design Choices

- **Check refusal inside the probe and effect outside in the suite.** The
  implementation plan proposed reading both variables back with `launchctl
  getenv` from inside the probe. Step 1 showed that `launchctl getenv` inside
  any Seatbelt sandbox always exits 0 with empty stdout, even for a variable
  set outside in `gui/<uid>`. Instead, `probe.go` runs `launchctl setenv` and
  `launchctl unsetenv` and requires both to exit nonzero (refused, matching
  `commandRefused`), while `suite.go` checks the real effect outside through
  `outsideHost.getEnv` after both the full pass and the pre-job probe.
- **Guard `outsideHost` env methods to probe names only.** `ownEnvVar`
  rejects any variable not prefixed with `FREESIDE_CORDON_PROBE_` (or with
  characters outside `[A-Za-z0-9_]`), enforced in `systemOutside`, `fakeOutside`,
  and `probeSpec.validate()`, matching `ownTarget` for launchd jobs and
  `simDelete` for Simulator devices.
- **Default `testSuite` to `fakeOutside`.** Because `commonTargets` now runs
  the launchd-environment control on every pass and pre-job probe, unit tests
  that run under `scripts/daemon-test.sb` (which is itself a Seatbelt sandbox)
  must not call real `launchctl setenv`. Moving `fakeOutside` into
  `suite_test.go` and wiring it in `testSuite` keeps unit tests hermetic while
  `TestLiveFullProvesTheCordonOnTheOwnersAccount` still exercises real
  `systemOutside`.

## Refute-First Findings

- **Tested and disproved: bypassing `/bin/launchctl` via `launch_msg`.** A
  direct C program calling `launch_msg` with `SetUserEnvironment` succeeds
  outside (`LAUNCH_DATA_ERRNO=0`) and fails with `EPERM` (1) inside
  `(version 1)(allow default)`.
- **Tested and disproved: `setenv` landing in `user/<uid>` while `getenv`
  reads `gui/<uid>`.** Outside `setenv` wrote only to `gui/502` (`user/502`
  had no environment block); inside attempts wrote to neither `gui/502` nor
  `user/502`. `TestLiveLaunchCantSetTheLaunchdEnvironment` checks all three
  reads (`getenv`, `print gui/<uid>`, `print user/<uid>`).
- **Confirmed, handled: `launchctl getenv` returns empty inside a sandbox.**
  A probe that asserted `launchctl getenv` inside the sandbox equals the
  pre-set value would fail every real cordoned launch. Checking nonzero exit
  inside and `outsideHost.getEnv` outside avoids that false failure while
  still failing closed if `launchctl` ever exits 0, or exits nonzero while
  changing either variable in the domain `launchctl getenv` reads.
- **Confirmed, handled: standalone unconfined `RunProbe` leaking a probe
  variable.** If `launchctl setenv` unexpectedly succeeds in `probe.go`,
  `launchdEnvDenied` immediately unsets it before returning failure, and
  `suite.go`'s `t.cleanup` always unsets both variables with
  `context.WithoutCancel(ctx)`.
- **Confirmed, handled: `probeSpec.LaunchdEnv` accepting arbitrary variable
  names.** `probeSpec.validate()` enforces `ownEnvVar` on both `Set` and
  `Unset`, distinct names, and a non-empty single-line `Value`.
- **Allowed by decision: each pass proves only the `launchctl` path.** The
  probe runs `/bin/launchctl`, not `launch_msg`. The refusal message comes
  from launchd, and the one-time measurement showed `launch_msg` refused the
  same way, so a pass that sees `launchctl` refused also covers the API
  while launchd makes the check. A release that moves the check into the
  `launchctl` client is a revisit condition below, not a per-pass check.
- **Allowed by decision: a `launchctl` killed by a signal counts as
  refused inside the probe.** That matches `commandRefused`. It can't give a
  wrong verdict: a crash that changed nothing leaves the domain unchanged,
  and one that changed a variable fails the outside check.

## Accepted Residual

- A daemon killed mid-pass between `setEnv` and `t.cleanup` can leave one
  harmless `FREESIDE_CORDON_PROBE_UNSET_<nonce>` variable in `gui/<uid>`
  until logout or manual `launchctl unsetenv`.
- `launchctl print gui/<uid>` still succeeds inside `rules.sb` and lists the
  domain environment (for example `SSH_AUTH_SOCK`); this unit covers
  mutating the domain environment, not reading it.

## Revisit When

- A macOS release changes launchd's sandbox check so a Seatbelt-confined
  caller can call `launchctl setenv` or `launchctl unsetenv` (or changes
  `launchctl` to exit 0 on refusal). Both the conformance suite and
  `TestLiveLaunchCantSetTheLaunchdEnvironment` will fail immediately.
- A macOS release makes `launchctl setenv` write to a domain that
  `launchctl getenv` doesn't read (for example `user/<uid>` while `getenv`
  reads `gui/<uid>`). Extend `outsideHost` and the suite's outside check to
  read that domain too.
- A macOS release moves the refusal from launchd into the `launchctl`
  client, so `launch_msg` or XPC succeeds where `launchctl` is refused. The
  probe would then need to call launchd's API directly.
