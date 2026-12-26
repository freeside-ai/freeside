# Overlap the Daemon and Swift Checks, and Leave the Test Slices Alone

Chose to run the daemon build and `darwin` shard beside the Swift steps of the `convergence` job on both `xcode-27` and `fleet-mini`, and chose not to move any suite out of the main `--all-tests` process (#5053). This updates Trial 1 of `devlog/2026-12-10-0656-macos-ci-slot-trials.md`, which put the daemon checks in this job but ran them in sequence. The job still takes one macOS slot.

Trial 1's revisit condition had been met: over 44 successful `xcode-27` daemon-only jobs from 2026-12-17 to 2026-12-26, the median was 446 s, past the 330 s bar.

## Overlap on `xcode-27`: Kept

Chose overlap over sequence because it cut the median job by 30%, past the 10% bar. Run `51901323729` alternated both arms on one commit, so the runners' speed differences fell on both:

| Arm | Job execution, four runs | Median |
|---|---|---|
| Sequential | 284, 334, 345, 410 s | 339.5 s |
| Overlapped | 183, 204, 268, 275 s | 236 s |

No run failed. The convergence pass itself got slower (100 to 152 s, against 55 to 80 s), because the two sides share three cores, but the daemon checks (115 to 145 s) no longer add to it.

## Overlap on `fleet-mini`: Kept, Unproven

Chose to turn it on without a trial there, because an agent can't add the `approved` label that selects that runner. The evidence is indirect: the three-core runner gained, and a run of the workflow's own steps on a 12-core Mac passed. #5058 measures the real runs.

## Moving Suites Between Test Processes: Rejected

The plan expected the main process to be bound by its main actor, so that moving a heavy suite into the lighter screenshot slice would shorten the phase. On a 12-core Mac it did: 67 s with no suite moved, 61 s with `ReadyCardAccessibilityTests` moved, and 56 s with `SpecApprovalReaderLayoutTests` moved too. On `xcode-27` it didn't. Run `51908918995` compared the three on one commit:

| Suites moved | Test phase | Median |
|---|---|---|
| None | 163, 231, 238 s | 231 s |
| One | 252, 261 s | 256.5 s |
| Both | 224, 228 s | 226 s |

Two of its nine jobs never got a runner, so two arms have two samples. Runs differ by up to 100 s with the machine. Dividing by slice 0, whose tests are the same in every arm, removes most of that and leaves 1.67, 1.67, and 1.62 once other runs are included (none: jobs `159604929865`, `159323069530`, `159314287681`, and `159275799913`; one: the three attempts of run `51901240720`). A change that small doesn't justify a second place that lists suites.

The likely reason, not proven, is that three test processes already use all three cores, so moving work between them doesn't remove any.

`TaskPagePlaceHostedTests`, the largest single share of the main process, wasn't tried: it needs a window server session, and without one it prints "skipped", which would fail the check that a moved suite passed.

## Revisit When

- A test fails only under overlap: empty `OVERLAP` for that runner; don't loosen the test.
- `xcode-27` runners get more than three cores: the suite move helped on 12.
- #5058's `fleet-mini` runs don't show a gain.
