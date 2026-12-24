# LaunchAgent Supervisor Survival, AbandonProcessGroup, and Fast Update Polling

Issue #5026 (tracker #5032). Builds on `devlog/2026-12-24-0015-launchd-exit-timeout.md` (PR #5022, `985b340af`).

## Decision

Chose to set `AbandonProcessGroup` to `true` in both bundled macOS LaunchAgent plists (`app/Apps/macOS/LaunchAgents/ai.freeside.daemon.plist` and `app/Apps/macOS/LaunchAgents/release/ai.freeside.daemon.plist`), keep `ExitTimeOut` at `60` in both plists and installer assertions following PR #5022 (`985b340af`), and switch the five macOS update waits to 0.5-second initial polling for five seconds before backing off to five-second intervals using elapsed-second deadlines.

Chose to keep `AbandonProcessGroup = true` even though `setsid()` alone already places the local cordon supervisor in a new process group and session, because the key provides defense in depth against launchd signaling same-process-group children at job exit and matches the execution-host launcher plist (`daemon/README.md`).

Chose to preserve `ExitTimeOut = 60` over #5026's original `ExitTimeOut = 0` wording (departing from #5026 per owner direction after PR #5022 landed on `main`), because macOS 27.2.1 launchd treats `0` as an immediate `SIGKILL` and caps higher values at `60` seconds.

Chose a shared Bash 3.2 elapsed-time polling helper (`sleep_poll_interval`) with `0.5`-second fast intervals and `date +%s` deadlines over poll counters or shorter sub-100 ms intervals, because poll counters shorten waits and can misclassify stability when polling accelerates, while `0.5` seconds detects sub-second readiness cleanly under macOS Bash 3.2 without floating-point shell arithmetic or excessive process spawning.

## Real macOS SMAppService Fixture

### Environment and Method

Tested on real macOS 27.2.1 (Build `26B131`, arm64) inside a logged-in GUI session (`gui/502`) without touching any installed `prod` daemon, `prod` LaunchAgent, or live logs.

Each run built a temporary, uniquely labeled `.app` bundle outside the repository checkout (ad-hoc signed with `codesign --force --sign -`), containing:

- A Swift runner mirroring `app/Sources/FreesideCore/DaemonService.swift` (`SMAppService.agent(plistName:)`, `.register()`, and `try await service.unregister()`, timing `unregister()` with monotonic and wall clocks).
- A bundled LaunchAgent plist with `KeepAlive = true`, `ProcessType = Standard`, and `ExitTimeOut = 60` (plus controls with `ExitTimeOut = 0`, omitted, `10`, `-1`, and `86400`), run once with `AbandonProcessGroup` omitted and once with `AbandonProcessGroup = true`.
- A C agent helper that spawned a detached C child via `fork()` + `setsid()` + `execv()` (mirroring `daemon/internal/cordon/supervisor.go`, plus a non-`setsid()` same-PGID control), recorded `SIGTERM` directly inside the signal handler via an already-open descriptor, ran a bounded 1.5-second (or 1.0-second in controls) drain delay within the 60-second teardown budget before exiting with code `42`, and wrote start and heartbeat files.
- An independent C observer using macOS `kqueue` `EVFILT_PROC` (`NOTE_EXIT | NOTE_EXITSTATUS`) watching both the agent PID and child PID to capture kernel-verified exit status (`WEXITSTATUS`) or fatal signal (`WTERMSIG`) and monotonic exit timestamps independently of agent logs.

Before each stop, `ps`, `launchctl print gui/502/<label>`, and advancing heartbeat files confirmed the agent (`ppid = 1`) and detached child (`pid = pgid = sid != agent_pid`, `ppid = agent_pid`) were running. Every child had a bounded lifetime and was stopped and verified gone alongside `launchctl print` confirming unregistration after each run.

### Observed Signals, Exit Timing, and Child Survival

#### Primary Comparison (`ExitTimeOut = 60`, Matching `main` After #5022)

| `AbandonProcessGroup` | `launchctl` Exit Timeout | Stop Method | Parent Signal and Exit (Independent `kqueue`) | `unregister()` Duration | Child Outcome After Stop |
| --- | --- | --- | --- | --- | --- |
| Omitted | `60` | `SMAppService.unregister()` | `SIGTERM` (`sig=15`, `sender_pid=1`) 2 ms after call, 15 drain ticks (1521 ms), clean `exit(42)` (`0x2a00`) | 1529 ms (5 ms after exit) | Survived (`pid=1049`, reparented `ppid=1`, `pgid=sid=1049`, no signal, 30 heartbeats continuing >3.4 s post-exit) |
| `true` | `60` | `SMAppService.unregister()` | `SIGTERM` (`sig=15`, `sender_pid=1`) 3 ms after call, 15 drain ticks (1519 ms), clean `exit(42)` (`0x2a00`) | 1527 ms (4 ms after exit) | Survived (`pid=14069`, reparented `ppid=1`, `pgid=sid=14069`, no signal, 30 heartbeats continuing >3.4 s post-exit) |

#### Diagnostic Controls (`ExitTimeOut` Bounds and Same-PGID Control)

| `AbandonProcessGroup` | `ExitTimeOut` | Child Mode | `launchctl` Exit Timeout | Stop Method | Parent Signal and Exit (Independent `kqueue`) | `unregister()` Duration | Child Outcome After Stop |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Omitted | `0` | `setsid()` | `0` | `SMAppService.unregister()` | `SIGTERM` handler fired, then `SIGKILL` (`sig=9`) in 2 ms; 0 drain ticks | 5 ms | Survived (`ppid=1`, no signal, heartbeats continued >3.4–5.9 s) |
| `true` | `0` | `setsid()` | `0` | `SMAppService.unregister()` | `SIGTERM` handler fired, then `SIGKILL` (`sig=9`) in 2 ms; 0 drain ticks | 5–6 ms | Survived (`ppid=1`, no signal, heartbeats continued >3.4–5.9 s) |
| `true` | `0` | `setsid()` | `0` | `launchctl kickstart -k` | `SIGTERM` handler fired (`SIG=15`), then `SIGKILL` (`sig=9`) in 6 ms | n/a | Survived (`ppid=1`, no signal) |
| `true` | Omitted | `setsid()` | `5` (default) | `SMAppService.unregister()` | `SIGTERM` (`sig=15`, `sender_pid=1`), 15 ticks (1511 ms), clean `exit(42)` | 1519 ms | Survived (`ppid=1`, no signal) |
| `true` | `86400` | `setsid()` | `60` (clamped) | `SMAppService.unregister()` | `SIGTERM` (`sig=15`), 1002 ms, clean `exit(42)` | 1007 ms | Survived (`ppid=1`, no signal) |
| Omitted | `10` | Same PGID | `10` | `SMAppService.unregister()` | `SIGTERM` (`sig=15`), 1001 ms, clean `exit(42)` | 1006 ms | Received `SIGTERM` (`sig=15`, `sender_pid=1`) 1 ms after parent exit |
| `true` | `10` | Same PGID | `10` | `SMAppService.unregister()` | `SIGTERM` (`sig=15`), 1000 ms, clean `exit(42)` | 1006 ms | No signal (suppressed by `AbandonProcessGroup = true`) |

### Findings

1. **Detached `setsid()` supervisors survive `SMAppService.unregister()` with `AbandonProcessGroup = true` (and with it omitted).** The same-PGID control proves `AbandonProcessGroup = true` actively suppresses launchd's post-exit process-group `SIGTERM`, protecting any child still sharing the daemon's process group.
2. **With `ExitTimeOut = 60`, `SMAppService.unregister()` delivers `SIGTERM` with time for clean teardown within the 60-second budget.** The `ExitTimeOut = 0` and `86400` controls independently corroborate `devlog/2026-12-24-0015-launchd-exit-timeout.md` (PR #5022): `0` causes `SIGKILL` ~2 ms after `SIGTERM`, and launchd clamps higher values to `60` seconds.
3. **First-upgrade job definition.** Because `installed_daemon_matches_new` requires byte-identical LaunchAgent plists, adding `AbandonProcessGroup` forces a drain and re-registration rather than the unchanged-daemon shortcut. The upgrade that first ships the key stops the old daemon under its prior launchd job definition; `AbandonProcessGroup = true` takes effect once the new app re-registers the agent and governs subsequent stops and updates. Handling the first upgrade from an older installed daemon belongs to #5027 planning.

### Limits of the Evidence

- Measured on one host (`macOS 27.2.1`, Build `26B131`, arm64) using ad-hoc signed disposable bundles rather than a Developer ID or personal-team signed `Freeside.app`.
- The bounded 1.5-second drain delay in the `ExitTimeOut = 60` runs proves `SIGTERM` delivery and clean exit over that interval inside the 60-second budget; it does not empirically wait out the full 60-second ceiling (`devlog/2026-12-24-0015-launchd-exit-timeout.md` measured 40-second completion and ~60-second termination).
- Production `freesided` shutdown and credential-lease teardown latency were not measured against the installed `prod` daemon.

## Fast Initial Polling and Real-Sleep Timing Comparison

`app/scripts/mac-update-transaction.sh` defines `sleep_poll_interval` (`0.5` s while elapsed `< 5` s, then `5` s clamped to any remaining deadline, with fractional strings kept out of Bash integer arithmetic) and applies it to `wait_for_drain`, `wait_for_reopen`, `watch_update`, `confirm_target_serves`, and `cancel_drain_with`. `restore_checkpoint` and `cancel_restored_drain` remain untouched.

Interleaved real-sleep A/B timing of `wait_for_drain` clearing on its first retry (isolated from build and swap, running under `/bin/bash` 3.2.57 on macOS 27.2.1 arm64, 12 CPUs, 1-minute load 10.06 before and 6.78 after):

- A/A calibration (2 rounds, base vs. base): medians 5.180 s and 5.171 s (0.009 s spread).
- Interleaved A/B (5 pairs, base `origin/main` vs. candidate): base median **5.172 s** (5.160–5.175 s), candidate median **0.665 s** (0.660–0.677 s), a **4.507 s** reduction (500× the A/A spread).

## Tier A Refute-First Findings

Both `app/scripts/mac-update-transaction.sh` and `app/scripts/freeside-update.sh` are Tier A paths (`docs/tier-a-paths.md`, Signed Mac releases and updates). Before committing, an adversarial differential harness reconstructed `origin/main:app/scripts/mac-update-transaction.sh` and ran both old and new `watch_update` implementations under `/bin/bash` 3.2 across 26 timed scenarios plus boundary and clock-step probes:

| Claim / Attack | Check | Disposition |
| --- | --- | --- |
| Fast 0.5 s initial polls let 12 samples in ~5–10 s satisfy stability and misclassify a crash loop as `update_still_checking` | `checking-fast-samples-not-steady` plus differential scenarios (`zero_timeout_lifted_crash_loop`, `lift_then_2_replacements_fail`, `lift_then_2_replacements_with_gaps_fail`) | Disproved by check: stability requires `now - stable_since >= 60` elapsed seconds; fast samples never establish stability. |
| Fast polling or deadline clamping shortens `reopen_timeout`, the 120 s extension, `confirm_target_serves` (60 s), or `cancel_drain_with` (60 s) | Differential `no_lift_timeout_{1,7,10}`, `checking-steady-59-extends` vs. `60-no-extend`, `checking-extension-boundary-{59,60}` asserting `sim-clock-ms`, and `test-freeside-update.sh` 60 s budget cases | Disproved by check: every wait hits its exact deadline without shortening or overshooting; old poll-count code actually ended early at 55 s on 12 samples (`steady_less_than_60s_at_outer_fails`), which elapsed seconds fixes. |
| Pre-lift runtime or a PID gap masks a later failure as 60 s continuous stability | `checking-late-lift-crash-loop`, `checking-pid-gap-resets`, `checking-pid-gap-recovers`, and `multi_pid_when_untracked_not_steady` | Disproved by check: `stable_since` stays empty before lift, resets on lift/gap/change, and requires 60 continuous post-lift seconds. |
| A PID change on the lift sample counts as a post-lift replacement | `checking-late-lift-steady` and differential `change_on_lift_sample_plus_{1,2}_replacements` | Disproved by check: `lifted_before == true` preserves exact replacement accounting. |
| A backward wall-clock step (`date +%s` jumping back) causes negative sleep arguments, premature stability, or a hang | Explicit backward-clock harness (`1000 -> 995 -> 996 -> ... -> 1070`) and `sleep_poll_interval` unit probes (`now < started_at`) | Disproved by check: `elapsed` clamps at `0`, `stable_since` resets when `now < stable_since`, and `sleep` receives only positive intervals. |
| Re-reading `now >= outer_deadline` on the first post-main sample (for example after host sleep) prints a misleading "checking for up to 120s more" message before failing | Code trace during design | Confirmed and fixed before commit: `((now < outer_deadline)) || return "$update_failed"` runs before emitting the extension message. |
| `restore_checkpoint` or `cancel_restored_drain` retries were altered | Diff audit of `app/scripts/mac-update-transaction.sh` | Disproved by check: both retry loops remain untouched. |

## Revisit When

Revisit when a daemon stop no longer depends on launchd's 60-second `ExitTimeOut` cap, or if Apple changes `SMAppService` `AbandonProcessGroup` or `ExitTimeOut` semantics in a future macOS release.
