# Restore main's Swift Build for App PRs, Not Only on an Exact Key

Chose a fallback restore of main's newest Swift build for the same image,
Xcode, and toolchain, made safe by restoring each unchanged file's recorded
modification time, over the exact-key-only policy of
`2026-10-24-1753-swift-build-cache.md`. Under that policy every app PR
missed by construction and built cold: 139 to 279 s of build alone in the
held-out jobs. The owner set the goal (an app PR's restore plus build at a
third of a cold build, with no stale object ever producing a false green)
and asked for this note if the exact-key policy changed.

## What Changed and Why

- **Fallback key plus times.** A restored `app/.build` is only useful if
  SwiftPM trusts it, and a fresh checkout gives every file a new
  modification time, so SwiftPM recompiles everything. The save job records
  each tracked file's time and SHA-256 after the build
  (`scripts/swift-build-times.py`, #3330); after a fallback restore, the
  hook gives each file whose content still matches its recorded time back.
  A changed, new, or renamed file keeps its checkout time, so SwiftPM sees
  it as changed. #2249's objection to a fallback key (a partial build still
  recompiled every module) most likely came from the checkout's new times,
  which this record undoes, not from the fallback itself.
- **Fixed environment.** SwiftPM keys its manifest and plugin caches on the
  whole process environment, and every CI job's differs, so a restored
  build re-evaluated its manifests each time (about 15 s on CI). Both jobs
  now run `swift build` through `scripts/swift-fixed-env.sh` (PATH, HOME,
  DEVELOPER_DIR, LANG), and the hook carries the 200 KiB manifest cache in
  the entry.
- **Spotlight off and early xcrun lookups.** On a fresh runner, Spotlight
  indexes the restored tree while the build competes for three cores, and
  the first build shells out to `xcodebuild` for the macOS SDK's tool and
  platform paths. Turning Spotlight off (`sudo mdutil -a -i off`; a
  `.metadata_never_index` marker was not honored) and starting the macOS
  lookups in the background right after checkout moves both off the build.
- **LLVM verification off.** Every target compiles with
  `-Xfrontend -disable-llvm-verify`: the verifier checks the compiler, not
  the app, and the flag doesn't change the emitted code.

## Evidence

The climb's frozen local check (9 change footprints weighted by the 166 app
merges from 2026-11-07 to 2026-12-07) went from 61.92 to about 30 s, with its
stale-object guards passing: #3295's cases, a new source plus a new
failing test, and a restored build byte-identical to an in-place
incremental or a cold build of the same edit. On CI (draft PR #4342, slow
runner group, cold build 306 s), the same footprints' weighted restore plus
build went from about 156 s with the times alone to 103.8 s with the fixed
environment and Spotlight off, 0.34 of cold.

On held-out edits the climb never saw (another API schema change and
edits to other app files), the local check scored 30.34 against 61.32 for
`main`. On CI, five real app PRs whose cold
jobs took 139 to 279 s rebuilt in 17 to 224 s from their base's entry
(mean 87 s against 222 s, about 0.4 of cold with the restore). The two slow
ones change the generated API client, which most of the app depends on.
Every build passed, and a build restored from an entry made by the previous
Xcode and toolchain rebuilt all 647 of its objects.

## Rejected

- **Turning off the SDK stat cache.** `clang-stat-cache` spends about 6 s
  before every CI build, and carrying its output doesn't help, because it
  revalidates against the runner's file-system events. Swift Build has
  `SDK_STAT_CACHE_ENABLE`, but SwiftPM passes no build-setting override,
  and it ignores `XCODE_XCCONFIG_FILE`.
- **Keeping the stat cache in the entry.** Same reason: no gain on CI.
- **Starting the other platforms' lookups early.** The first build also
  asks for the tvOS, iOS, watchOS, and visionOS platform paths, about 9 s
  of `xcodebuild` on a fresh runner. Running the same lookups right after
  checkout didn't stop the build from repeating them.
- **Splitting the generated `Types.swift`.** Cross-module incremental
  builds already limit an API change's rebuild to the files that use the
  changed types; the file itself recompiles in about 5 s locally, so a
  split would save little for a large change to the generated client.

## Trust

The stale-object risk moved from the key to the times record, and the
climb's guards are what test it. The writer still runs only on pushes to
`main`, so a PR run restores only `main`'s entries unless the PR adds a
workflow that saves one. The open gap of the earlier note widens with the
fallback: such a PR scope entry now matches on the prefix, not only on the
exact key. Collaborators remain trusted and the owner's review remains the
gate.

A fresh-context review before push found no blocker. Its findings:

- **Confirmed, fixed:** a PR changing only the restore scripts selected no
  build that runs them. They now join the `app` and `convergence`
  selectors and app CI's push paths.
- **Disproved by a check:** a deleted resource surviving in a restored
  bundle. Deleting a copied font and a processed test resource, then
  building incrementally, removed both from every bundle.
- **Confirmed, deferred to #4343:** an exact hit that still selects the app
  tests builds without the times, and the non-app build path runs outside
  the fixed environment. Both cost time; neither can pass a stale object.
- **Allowed:** `-disable-llvm-verify` reaches every build of the package,
  Xcode's included, since it skips a check of the compiler and changes no
  emitted code.

Revisit when a stale-object case slips past the times record, when SwiftPM
offers a build-setting override (the stat cache), when an Xcode or
toolchain change leaves app PRs building cold for long, or when the
runner's first-build lookups change.
