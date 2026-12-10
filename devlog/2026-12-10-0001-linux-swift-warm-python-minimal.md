# Install `python3-minimal` in `swift:6.3` for Linux Swift Warm Restore

Chose installing `python3-minimal` at runtime (`apt-get update -qq &&
apt-get install -y -qq --no-install-recommends python3-minimal`, guarded by
`! command -v python3`) inside `.github/workflows/app-ci.yml`'s `linux` and
`comment-tools` jobs over rewriting `scripts/swift-build-times.py` in Perl
or shell, or maintaining a custom CI container image (#4450).

## Why

The hosted `container: swift:6.3` probe (`run 48481664151`,
`run 48482239863`) established that Ubuntu 24.04's `swift:6.3` image ships
`libpython3.12-stdlib` and `libpython3-dev` (for LLDB) but omits the
`python3` and `python3.12` binaries. Installing only `python3-minimal` adds
`python3.12-minimal` and `python3-minimal` on top of the preinstalled
stdlib in 5 to 9 s, and passes every stdlib import `swift-build-times.py`
uses (`argparse`, `hashlib`, `os`, `re`, `stat`, `subprocess`, `sys`,
`tempfile`).

Keeping one shared `scripts/swift-build-times.py` implementation across
macOS and Linux preserves a single tested stale-object hash/mtime boundary
(`scripts/test-swift-build-times.sh`) with no second implementation to drift
and no custom Docker image to build or keep in sync with upstream Swift
releases. Guarding the install inside the PR prepare step
(`cache-matched-key != ''`) and the push-only record step
(`cache-hit != 'true'`) avoids running `apt-get` on cold PR misses or
`main` exact cache hits.

## Evidence

In hosted probe `run 48483143048` on throwaway draft PR `#4478`, including
the `python3-minimal` install:

- Warm incremental `app / linux (FreesideModel)` completed in 105 s (12 s
  for `python3-minimal` plus `swift-build-warm.sh restore`, 32 s build and
  test), down from 292 to 322 s and inside the 150 s acceptance limit.
- Warm incremental `app / linux (comment-tools)` completed in 61 s versus
  108 s cold in the same run (47 s faster, clearing the 20 s threshold).
- All five stale-object safety cases (modified file, newly added failing
  `@Test`, deleted referenced file, `Package.swift` edit, and corrupted
  `source-times.tsv` exit-3 wipe) passed in `swift:6.3`.

## Rejected

- **Rewriting `swift-build-times.py` in Perl or shell.** Duplicates the
  trust-sensitive content-hash verification and nanosecond mtime restore
  logic that already has one shared Python implementation and test suite.
- **Building a custom `swift:6.3` + `python3` container image.** Adds image
  build, publishing, and upstream-patch upkeep for a 5 to 9 s package
  install.

## Revisit When

Revisit if upstream `swift:6.3` adds `python3` (the `! command -v python3`
guard will automatically skip `apt-get`, and the install lines can be
removed), if Ubuntu apt mirror flakiness causes recurring CI failures, or
if Freeside adopts a pinned project-owned Linux CI image.
