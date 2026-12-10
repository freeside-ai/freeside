# Seed Build-Cache Reuse Test From Host Build Objects

Chose to seed the synthetic module's `GOCACHE` inside `TestUnpackedCacheReusesNoTestResult` using a positional-verb `GOCACHEPROG` helper driven by `go test -c` and `go test -c -cover` (issue #4449), rather than compiling Go's standard library from scratch twice or copying the host `GOCACHE` directory wholesale.

## Why This Design

`TestUnpackedCacheReusesNoTestResult` is a Tier A gate test: it proves that `buildcache.Store.Put` and `Unpack` strip Go test-result input lists and coverage profiles and expire cached test results so later `go test` runs re-execute. Previously it ran `go test` twice against empty `GOCACHE` directories (`built` and `cold`), compiling the Go standard library from scratch twice and spending 65.09s on Linux CI (run `48463516834`, job `148869645412`).

Copying the host `GOCACHE` directory directly was rejected because a host cache can hold gigabytes of unrelated entries, cached test results, and `fuzz/` state. Seeding via `GOCACHEPROG` during compile-only invocations (`go test -c` and `go test -c -cover`) copies only the exact build-object entries the synthetic module needs into a clean `seed` directory:

- **Positional-verb `TestMain` dispatch:** `TestMain` enters seeder mode only when `os.Args[1] == "buildcache-seed-prog"`, rejecting any `-test.*` argument or wrong argument count with a non-zero exit so a malformed invocation can never silently skip `m.Run()`. An environment-variable trigger was rejected because it can leak from an outer shell into nested `go test` runs.
- **Validated host reads and scratch `GOCACHE`:** On `get`, the helper checks `dstDir` first and then `hostDir`, verifying the exact 175-byte `v1` `-a` entry format, regular-file mode, exact byte size, `sha256` match against `OutputID`, and `!testData(data)` before copying into `dstDir`. Any mismatch or concurrent host pruning degrades to a clean cache miss. Passing a dedicated scratch `GOCACHE` to the two `-c` commands keeps `cmd/go` from writing `README` or `fuzz/` into the inherited host cache.
- **Conditional `-trimpath` inheritance:** The test passes `GOFLAGS="-mod=mod -trimpath"` when `slices.Contains(strings.Fields(os.Getenv("GOFLAGS")), "-trimpath")` (matching `scripts/check.sh` and CI's warm cache without matching `-trimpath=false`), and `GOFLAGS="-mod=mod"` otherwise. Every nested `go test` call sets `GOENV=off` and clears `GOCACHEPROG=` on the real test runs (while `go env GOCACHE` still reads the caller's `GOENV` to locate the host cache), so a `go env -w GOCACHEPROG=...` setting cannot intercept the gate or bypass Go's built-in on-disk `GOCACHE` format.
- **Cold-host fallback:** When `go env GOCACHE` does not name an existing directory or the binary and directory paths cannot be quoted for `cmd/go`'s `quoted.Split`, seeding falls back to compiling directly into `seed` (`GOCACHE=seed`, `GOCACHEPROG=`), compiling stdlib once instead of twice.

## Independence of the Gate

`runSeedCacheProg` calls `testData` to skip test-result entries on `get` and omit `-a` index entries on `put`. Because that reuses the production helper, it is defense in depth rather than an independent guard. Independence comes from two other guarantees: `go test -c` compiles test binaries without executing any test, and `TestUnpackedCacheReusesNoTestResult` explicitly asserts `!strings.Contains(coldOut, "(cached)")` on the `profiled(seed)` baseline run.

## Refute-First Verification

All four fault checks failed as required when each guard was broken and were reverted afterward:

1. **Disabled `testData` stripping:** returning `false` from `testData` in `daemon/internal/buildcache/archive.go` caused `TestUnpackedCacheReusesNoTestResult` to fail on the unpacked copy, unmarked plain, unmarked profiled, and relisted `-cover` assertions.
2. **No-op `expireTestResults`:** making `expireTestResults` in `daemon/internal/buildcache/archive.go` a no-op caused `TestUnpackedCacheReusesNoTestResult` to fail because `go-build/testexpire.txt` was absent from the unpacked copy.
3. **Seeded test-result contamination:** pre-running `profiled(seed)` before `coldOut, cold := profiled(seed)` tripped the new `the seeded cache reused a test result` assertion.
4. **Malformed `TestMain` invocation:** invoking the compiled `buildcache.test` binary with `buildcache-seed-prog` plus `-test.v` (before, after, or instead of directories) or a wrong argument count exited with status `2` rather than skipping tests.

Additional checks confirmed zero stdlib compiles on the first `run(built, ".")` against a warm cache (wall time 2.81s locally, and 3.18s against a fresh CI-style host cache warmed without `-cover`), clean pass against an empty host cache directory (4.51s, leaving the host directory untouched), and clean pass on the missing-host fallback path (4.41s).

## Fresh-Context Pre-Push Review

One fresh-context review by Claude Opus 5.5 at the pre-push revision (`b836bb7018eeb79e0c30643505f14bef528f87ef`) reported zero blocking findings and one non-blocking finding: an empty `GOCACHEPROG=` environment variable falls back to `GOENV` in `cmd/go/internal/cfg`, so a developer with `go env -w GOCACHEPROG=...` could intercept the nested `go test` runs. Fixed by adding `GOENV=off` to the nested `go test` commands (while leaving `go env GOCACHE` reading the host `GOENV`) and folding the fix into the seeding commit.

## Revisit When

Go changes the 175-byte `v1` on-disk cache index format or the `GOCACHEPROG` wire protocol (which would silently fall back to cold compiles in `TestUnpackedCacheReusesNoTestResult`), or `scripts/check.sh` stops adding `-trimpath` to `GOFLAGS`.
