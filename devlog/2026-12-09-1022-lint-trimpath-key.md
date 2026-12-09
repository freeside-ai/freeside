# Lint the Daemon With the Static Job's Go Flags, Keyed by Them

Chose to run CI's golangci-lint with `GOFLAGS=-trimpath`, the flag
`scripts/check.sh` gives every daemon step, and to add that value to the
`daemon-lint-v1` key and restore key. Profiling showed package loading, not
analysis, was most of the step (#4390). `GOGC=400` with `GOMEMLIMIT=12GiB`
came second: it cut about ten more seconds in both cases measured. Changing
`run.concurrency` was not tried, because it already defaults to the
runner's four CPUs.

## Finding

golangci-lint v2.15.0 loads the daemon with `go list -export -test`, which
compiles every package to read its export data. The static job writes
`daemon-build-v2` under `-trimpath`, and without the flag Go hashes each
package's directory into its cache keys, so the lint job restored that
cache and then missed nearly every daemon package. With every cache
restored, loading took 103 to 143 seconds of a 105 to 199 second step, and
analysis from a warm lint cache took one to four seconds. With the flag,
loading falls to about 30 seconds on a narrow change. The run links and
per-case numbers are in PR #4396.

The lint job still runs beside the static job rather than after it. It
restores the build cache from `main`'s last push and never saves it, so the
static job's push-time save stays the only writer of `daemon-build-v2`.

The remaining load time is the test variants and test mains that
`go list -test` compiles. `go build` and `go vet` don't compile them, so the
static job's cache can't serve them.

## Why the Key Carries the Flag

The 2026-10-21 note (`2026-10-21-1512-lint-cache-salt-key.md`) keys the lint
cache by every input golangci-lint salts its entries with, so a restore never
crosses salts and reopens the false SA5011 reports of #2127. golangci-lint
salts with its version, the linter settings, the build tags, and `go.mod`
(`computeConfigSalt` and `initHashSalt` in `pkg/commands/run.go`), not with
`GOFLAGS`. But `-trimpath` changes the export data the analyzers read for
dependency packages, so an entry saved without the flag is not known to be
valid with it. The key therefore carries `env.GOFLAGS`, the one place the
lint job sets it. The first `main` push after the change lints with a cold
lint cache and saves under the new key.

`scripts/test-daemon-test-shards.sh` refused any `GOFLAGS` key in
`daemon-ci.yml`, because the convergence-harness key leaves out the Go
build environment (#3293). That guard now skips the `linux-lint` job, which
never builds the harness, and checks that the lint key carries `GOFLAGS`.
Setting the flag through `go env -w` would have passed the guard unchanged,
but only by hiding the setting from it.

## Why GOGC Comes With a Memory Limit

With `GOGC=400` alone, golangci-lint peaked at about 10 GB on a change to
`internal/domain`, against 4 GB at the default, on a 16 GB runner. The
headroom shrinks as the daemon grows. `GOMEMLIMIT=12GiB` is a soft limit
for each Go process, not for the job: it makes golangci-lint's collector
run more often as that one process nears 12 GiB, which gives back the
`GOGC` slack before the runner runs out. It doesn't cap the job. The
compiles `go list` starts each get their own limit, but they finish before
analysis starts and stay small. Neither variable changes what golangci-lint
computes, so neither is in the cache key.

## Not Done Here

`CGO_CPPFLAGS` stays as the lint job had it. `scripts/check.sh` adds a
checkout macro for vet and lint so local checkouts don't share cgo output,
but the daemon's cgo files are darwin-only and CI always builds from one
path, so the Linux lint job doesn't need the macro.

## Revisit When

golangci-lint salts its cache with `GOFLAGS` or stops loading export data,
`scripts/check.sh` changes the daemon Go flags, another job becomes a
writer of `daemon-build-v2`, or the lint job's peak memory nears the limit.
