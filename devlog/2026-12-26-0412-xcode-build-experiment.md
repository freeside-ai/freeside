# Build the Mac Release Check Without Optimization, Whole Module Kept

Recommends compiling CI's Mac Release check with `-Onone`, whole-module
compilation forced on, over keeping build output between jobs. It halves the
build on both runner pools, adds no `fleet-mini` work and no cache, and still
fails on #4935's compiler crash. The agent measured and recommends this for
#5056; the owner decides in #5057. Nothing in CI changed here.

## Recommendation by Pool

| Pool | Change | Mac Release build | iOS build |
| --- | --- | --- | --- |
| Both | 1. Build settings | mini 125 to 52 s (58%); hosted 401 to 201 s (50%) | mini 25 to 23 s (10%); hosted 162 to 139 s (14%) |
| `xcode-27` | 2. Compilation cache on top | about 132 s (67%) | about 82 s (49%) |
| `fleet-mini` | None beyond 1 | Kept DerivedData would average 24 s | 13 s |

- **The 40 to 50% objective is met for the Mac build by change 1 alone.** It
  isn't met for iOS by settings. The hosted cache is estimated to meet it for
  iOS. On the mini, only kept DerivedData gets there (about 49%), and this
  note recommends against it; see Reuse of Compiled Output.
- **Change 1 should shorten many hosted pull requests, up to a floor.** In 5
  of the 7 hosted runs since 2026-12-19 that ran both jobs, the Mac job
  finished after `convergence`, queueing included. With 200 s off the Mac job,
  it would still finish last in 2 of the 7, both after long queues. So change 2
  saves mostly runner time, and wall time only sometimes.

**Decision criteria, from #5056.** An option clears the bar when it cuts
`build-mac` by at least 30%, adds no `fleet-mini` work, keeps Actions caches
under 8 GB, and still fails on `2efe53997`. Changes 1 and 2 both clear it. The
iOS settings alone don't cut 30%, and on the mini their saving is within
noise. They ride along in unit 1 because they cost little: see What
`-Onone` Stops Catching.

The "about" figures weight measured times for an edit in each module by how
often the 102 app merges since 2026-12-01 needed that rebuild: 28 rebuild from
`FreesideAPI`, 30 from `FreesideModel`, 15 only `FreesideCore`, 25 nothing,
and 4 everything. They assume the cache holds the tree the pull request
started from, so an older cache saves less. The hosted estimates come from
edits built against a cache on the same machine. They leave out about 10 s to
download and unpack it. The packed round trip was built only on the mini,
where it hit fully for both apps.

## Follow-On Units

1. **Build settings, both pools.** In `scripts/check.sh`, `app_build_mac`
   passes `SWIFT_OPTIMIZATION_LEVEL=-Onone SWIFT_WHOLE_MODULE_OPTIMIZATION=YES`
   and `app_build_ios` passes `DEBUG_INFORMATION_FORMAT=dwarf
   GCC_GENERATE_DEBUGGING_SYMBOLS=NO`. `scripts/test-check.sh` asserts both.
   `.freeside/verify.json` runs the same two steps, so Freeside's own macOS
   verification changes with CI. `app/README.md` describes `build-mac` as the
   Release build and lists its gaps, so it changes in the same unit.
   The project file stays as it is, because the installers and
   `scripts/mac-release.py` read its Release settings.
2. **Hosted compilation cache, after 1.** `scripts/check.sh` accepts a cache
   directory and passes `COMPILATION_CACHE_ENABLE_CACHING=YES` and
   `COMPILATION_CACHE_CAS_PATH`. The four-hour hosted writer,
   `.github/workflows/swift-build-cache.yml`, builds both apps and saves it.
   `apps` and `apps-mac` in `app-ci.yml` restore it when they run on
   `xcode-27`. The key names the Xcode build, the toolchain,
   `app/Package.resolved`, the `app/` tree, and a version to raise when the
   build settings change, because the writer skips its build on an exact hit.
   The restore prefix stops before the tree. The writer starts from an empty
   cache each time, so old entries don't pile up: 265 MB is one tree's size.
   `scripts/prune-actions-caches.py` gains a rule for it. The
   writer grows by about six hosted minutes per changed tree.
3. **One Mac job for both apps, optional, after 1.** Join `apps` and
   `apps-mac` in `app-ci.yml`. See Scheduling.

## What `-Onone` Stops Catching

- **Crashes in the optimizer, and errors only optimized code generation
  raises.** After change 1, the first optimized build of a change would be an
  installer's or a release's. This is the cost the owner has to accept.
- **#4935 isn't one of those.** Both builds of `2efe53997` stop with "Possible
  non-terminating type substitution detected" on the same type, at
  `DecisionDetailView.swift:242`. So does one with the extra flags Freeside's
  own macOS verification passes. The crash comes from replacing SwiftUI's
  opaque types across files, which needs the whole module, not the optimizer.
- **`-Onone` alone is not enough.** It drops the package targets to per-file
  compilation, and `2efe53997` then builds clean, though `-showBuildSettings`
  still reports `wholemodule`. The second setting restores the check.

The iOS settings stop CI from running `dsymutil` and emitting debug info, so a
failure in either would first show in a developer or installer build.

## Settings Measured

| Setting | Saving on the mini | #4935 crash | Verdict |
| --- | --- | --- | --- |
| Mac: baseline against itself | -1.2 to 1.3% (3 pairs) | Caught | Noise floor |
| Mac: `-Onone`, whole module on | 58.0%, range 39.5 to 59.6 (5 pairs) | Caught | Recommended |
| Mac: the same, no debug symbols | 59.5%, range 54.7 to 60.0 (5 pairs) | Not run | Adds nothing clear |
| Mac: `GCC_GENERATE_DEBUGGING_SYMBOLS=NO` | 3.1%, range 2.3 to 7.0 (5 pairs) | Caught | Too small |
| Mac: `SWIFT_EMIT_LOC_STRINGS=NO` | 5.2% (1 pair) | Caught | Too small |
| Mac: `-parallelizeTargets` | 6.1% (1 pair) | Caught | Too small |
| Mac: per-file compilation, optimizer on | 57.7% (1 pair) | Missed | Ruled out |
| iOS: baseline against itself | 0.8 to 25.0% (3 pairs) | Not applicable | Noise floor |
| iOS: `dwarf` and no debug symbols | 10.3%, range 6.0 to 14.5 (5 pairs) | Not applicable | Within noise here, 11 to 18% hosted |
| iOS: `dwarf` alone | -17.0% (1 pair) | Not applicable | Noise |
| iOS: no debug symbols alone | 7.5% (1 pair) | Not applicable | Too small |
| iOS: `SWIFT_EMIT_LOC_STRINGS=NO` | 8.2% (1 pair) | Not applicable | Too small |

`SWIFT_COMPILATION_MODE=incremental` does nothing: Xcode's value is
`singlefile`, and the build stays whole-module. The per-file row forces it.

On hosted `xcode-27`, `-Onone` saved 60, 51, and 49% in three pairs, and the
iOS settings saved 16, 18, and 11%. The first hosted pair ran on a cold
machine. No hosted baseline was run against itself, so the smaller iOS saving
is likely, not proven.

## Reuse of Compiled Output

- **Third-party packages only: no archive built.** They finish 12.6 s into a
  124 s build, so a perfect cache saves about 10%.
- **DerivedData kept on the mini: the fastest there, but uneven.** The table
  replays the last five app merges with `swift-build-times.py`. Without that
  script, the Mac build at the old settings saved only 33, 15, 33, 33, and 29%.
  A merge that changed all three first-party modules made the kept iOS build
  slower than a clean one.
- **DerivedData archive on hosted runners.** At the old settings, an edit in
  `FreesideCore` took 176 s, in `FreesideModel` 254 s, and in `FreesideAPI`
  376 s, against 401 s clean. It packs to 221 MB. Reuse needs the same
  checkout and DerivedData paths, and an archive format that keeps file times
  below a second. A plain `tar` recompiled most of the app.
- **Xcode's compilation cache: the best for hosted runners.** It keys on
  content, so it needs no file times, and whole-module builds hit it. An
  unchanged tree builds in 7.5 s on the mini and 42 s hosted. With `-Onone`,
  hosted edits took 107 s in `FreesideCore`, 157 s in `FreesideModel`, and 185
  s in `FreesideAPI`. Filling an empty cache cost between nothing and 19% more
  than a plain build. A new checkout path misses the Swift modules.
- **Size.** One cache for both apps packs to 265 MB. Keeping two brings the
  Actions total from 5.19 GB to about 5.7 GB, under the 8 GB limit.
- **A warm build never passed where a clean one fails.** For the Mac, that
  covers kept DerivedData and the compilation cache at both optimization
  levels: a type error in each first-party module, a removed declaration a
  later module uses, and the `2efe53997` crash all failed. For iOS, it covers
  the compilation cache with change 1's settings and the same cases except the
  crash, which is Release only. Kept iOS DerivedData didn't get this
  test.

| Kept DerivedData, saving per merge | Average build, clean to kept |
| --- | --- |
| Mac, old settings: 32, 13, 66, 97, 97% | 125 to 48 s |
| Mac, change 1: 29, 11, 52, 93, 93% | 53 to 24 s |
| iOS, old settings: 69, -34, 77, 83, 86% | 25 to 11 s |
| iOS, change 1: 70, -24, 77, 23, 78% | 23 to 13 s |

**Not recommended: any output kept on the minis.** After change 1, kept
DerivedData saves about 29 s per Mac build and 11 s per iOS build, averaged
over those five merges. A kept compilation cache saves about 24 s per Mac build
on the same five, or 20 s for Mac and 7 s for iOS weighted over the 102 merges.
So a pull request gains at most about 40 of its 310 runner-seconds on average.
In exchange, one approved pull request's
build output would reach the next one's check, which #5057 would have to
accept. It would also need its own CI-only path and size limit, because #5014
(`044b308a7`) put build output in the checkout so that nothing outlives it.

## Scheduling

Each cell is modeled wall seconds, the median over job orders, for one and
then two app-and-daemon pull requests at once. Queue time for hosted Macs is
left out. "Joined" builds both apps in one job; its builds took the same time
as separate ones, so it saves only the second checkout and package setup,
about 8 s on a mini and 45 s hosted.

| Pool | Settings | Separate jobs | Joined job |
| --- | --- | --- | --- |
| `fleet-mini`, 2 slots | Today | 218 / 418 | 218 / 408 |
| | Change 1 | 178 / 322 | 174 / 308 |
| `xcode-27`, 5 slots | Today | 500 / 718 | 633 / 718 |
| | Change 1 | 497 / 652 | 497 / 631 |
| | Changes 1 and 2 | 497 / 603 | 497 / 523 |

Hosted runner-seconds per pull request go from 1,396 today to 1,173 with
change 1 and 1,065 with both.

- **Order matters more than joining on the minis.** Today's single pull
  request takes 213 to 251 s by job order, and 170 to 218 s after change 1.
  The Mac installer job adds 101 s of work: 262 s today, 229 s after.
- **`fleet-mini` time falls.** A pull request goes from 385 to 310
  runner-seconds. Its push to `main` stays at 715, so the pair goes from 1,100
  to 1,025, about 7%.
- **Join only after change 1.** Today a joined hosted job would outlast
  `convergence`. Afterwards it doesn't, and it needs one less hosted Mac,
  which GitHub often can't supply. The cost is that a Mac failure can hide an
  iOS one until the next run.

Inputs are median successful first attempts from 2026-12-23 to 2026-12-26 for
every job, less the savings measured here. The samples are small: 6 hosted runs
each for the two app jobs and the daemon job, and 13 mini runs for each app
job. Two of the 13 mini Mac runs took 15 and 24 s, so they were probably warm
builds from before #5014. #5049's frozen baseline hadn't merged.

## How It Was Measured

- **Machines.** `mini-m6-24-02` (Apple M6, 12 cores, 24 GB, macOS 27.2.1) and
  hosted `xcode-27` (virtual M1, 3 cores, 7 GB), both on Xcode 27.2 (27B52),
  at `fc2f76b45` with `scripts/check.sh`'s exact arguments.
- **Quiet builds.** Other work shared the mini. In the settings runs, any
  build that overlapped another compiler, a runner job, or more than 1.5 cores
  of other work (2.5 for iOS) was discarded and repeated. Rounds shared one
  baseline between candidates.
- **Single runs.** The merge replay, the archive and cache timings, and the
  one-pair rows are one build each, except the `FreesideModel` edits, which
  ran three times. A few of these ran beside more than 1.5 cores of other work
  and were kept, among them a 133 s clean replay build at 1.79 cores.

## Revisit When

- An optimizer-only failure reaches an installer or a release.
- Xcode or Swift changes, since the crash check and the cache both depend on
  the compiler.
- `convergence` gets faster than the hosted Mac build after change 1, which
  would make change 2 shorten most single pull requests too.
