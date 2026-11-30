# Vet and Lint Key Cgo Packages by Checkout (#3880)

Chose to give `check.sh daemon vet` and `daemon lint` a `CGO_CPPFLAGS` with a
macro that names the checkout, over giving up the shared build cache or the
cgo files, because it splits only the few packages that carry another
checkout's path.

Source: issue #3880's contract and implementation plan. Tier B.

## Finding

Go's build cache keeps the source cgo generates, and its `//line` directive
names the original file by absolute path. `-trimpath`, which #2664 added to
share compiled packages, leaves the package directory out of the cache key
but doesn't change that directive (golang.org/issue/36072). So the first
checkout to compile a cgo package puts its path in the entry every other
checkout reads.

`go vet` and golangci-lint open that path. Once the first checkout is removed
they fail. While it exists, lint in the second checkout checks the first one's
files, so a clean result says nothing about the second one's own. The
`GOLANGCI_LINT_CACHE` isolation from #2030 can't help, because the path comes
from the Go build cache. `go build` and `go test` don't open it.

## Why This Works

Go hashes `CGO_CPPFLAGS` into the key of packages with cgo files only, and
their dependents hash the compiled output, not the flags (go1.27.4
`cmd/go/internal/work/exec.go`). A changed value also makes these steps stop
reading stale entries, so nothing has to be deleted.

Planning measured one run each on a busy machine. With a warm cache, a new
checkout's lint wrote 12 cached files (about 30 MB) and took 21 s, against
18 s without the macro; vet took about 1 s either way. The first checkout
under a new key recompiles the standard library's cgo packages once.

## Rejected

- **Lint without `-trimpath`.** It also fixes lint, but each checkout then
  writes its own copy of every daemon package, about 0.9 GB, which #2664
  removed.
- **A private `GOCACHE` per checkout.** About 1.1 GB each, with nothing
  shared.
- **`CGO_ENABLED=0`.** It drops the cgo files from lint and vet, which weakens
  both checks.
- **The macro in every daemon step.** Builds and tests of cgo packages would
  stop being shared, and neither opens the path.
- **A short macro name.** The macro reaches system headers; `-DX=3` broke
  Apple's framework headers in planning's trial.

Revisit when Go stops writing absolute paths under `-trimpath`
(golang.org/issue/36072).
