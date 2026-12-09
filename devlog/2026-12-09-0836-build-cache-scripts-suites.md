# Clear the Go Cache Variables in the Scripts Suites, and Log a Failed Cache Build's Output

## Bottom Line

`prod` never built a build cache for Freeside because two hermetic `scripts`
suites read the caller's `GOCACHE`, and the cache-build room sets it (#4367).
`scripts/test-check.sh` case 55 and `scripts/test-daemon-test-report.sh`
assert that a run without a slot hands its stand-in `go` no `GOCACHE`,
`GOMODCACHE`, `GOPATH`, or `GOENV`, but neither cleared those from its own
environment. A cold
verification room sets none of them, so the same recipe command passed there
and failed at every tip in the cache room. Both suites now clear the four
variables. The upkeep's error for a failed command now ends with the last
8 KiB of the command's output, so the next failure names its cause in the
log.

## Choices

- **Fix the suites, not the room or the recipe.** The suites claim to be
  hermetic and weren't; the room's `GOCACHE` and `GOLANGCI_LINT_CACHE` are
  what makes a cache worth building. Removing the variables from the room
  would store an empty cache, and dropping the suites from the recipe would
  stop checking them in every verification.
- **Seeded verification had the same failure waiting.** A verification
  seeded from a stored cache runs its commands through `RunWithBuildCache`
  too, so once any cache existed, the `scripts` command would have failed in
  every seeded verification. The suite fix closes both.
- **Keep 8 KiB of output, in the error.** `check.sh` stops at the first
  failing suite, and test-check's failure line sat about 3 KB from the end of
  its output; the image builder keeps 2 KiB for the same purpose, which would
  have cut it. Keeping the full output in a file is a non-goal of #4367.

## Refute-First

The tail is untrusted text from merged code's checks, so the change was
checked as a credential-leak and log surface:

- **A credential in the tail: disproved by trace.** The cache room runs with
  `--network none` (`internal/ward/verification_room.go`, `runImageCommand`),
  mounts only the cache directory and a workspace materialized from the tip's
  tree with no `.git` (`internal/verify/materialize.go`), and sets only
  `HOME`, `LC_ALL`, and the two cache variables. The same room's output
  already reaches verification reports.
- **The tail reaching anything but the log: disproved by trace.** The only
  caller, `internal/daemoncompose/build_cache_trigger.go`, logs the error
  with `logger.Warn` and drops it.
- **Forged log lines: disproved.** The daemon logs through `slog`'s text
  handler (`cmd/freesided/main.go`, `newLogger`), which quotes a value
  holding spaces, newlines, or invalid UTF-8.

Revisit when the cache room gains network access or a mounted credential,
or when the upkeep's error starts going anywhere but the daemon's log.
