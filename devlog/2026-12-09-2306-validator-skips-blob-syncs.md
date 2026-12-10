# The Validator's Throwaway Export Skips Per-Blob Syncs

#3739 makes `freeside-commit-plan validate` (#988) fast enough to keep
running. Its export goes to a temporary directory the run deletes, so it now
commits each blob without a file or directory sync. Tier A by path
(`internal/export/`). Every handoff export keeps its syncs.

## Only the Validator Opts Out, and the Zero Value Is Durable

Chose an `export.Options.SkipBlobSync` field whose zero value keeps every
sync over a `SyncBlobs` field that callers must set to stay durable. With
the opt-out shape, `DefaultOptions()`, `Options{}`, and every existing
caller (`cmd/freeside-export`, the cordon export, the scenario driver) stay
durable without an edit, and a caller that forgets the field gets the safe
behavior. Only `internal/commitplancheck` sets it. A test pins that both
`DefaultOptions()` and `Options{}` sync, and another shows the export's
manifest and blobs are byte-identical with and without the option, for plain
files and evidence sources.

Skipping is safe there because nothing reads the export after a crash: the
validator writes into a fresh `os.MkdirTemp` directory, reads the blobs back
in the same process (the page cache serves them unsynced), and removes the
directory when the run ends. A crash leaves at worst a torn temporary
directory that no later run reads.

## `atomicfile` Gained `CommitWithoutSync`

Chose a `Writer.CommitWithoutSync` method over a second staging path in
`internal/export/blob.go` that renames the temporary file itself. The
method keeps `Commit`'s same-directory check and atomic rename, so the blob
path differs from a durable commit only in the two syncs it skips, and the
export doesn't grow its own rename code. Internally, `commit` takes a
file-sync choice next to its directory sync, and `CommitWithoutSync` passes
a named no-op directory sync, so `commit` still requires a non-nil one and
`CommitWithSync` still refuses nil.

## Measured Effect

One `validate -base origin/main` run on a clean Freeside checkout (6,156
tracked files) on the same macOS machine, binaries built beforehand, two
runs each: 49.5 and 32.8 seconds before, 3.1 and 3.7 seconds after. The
report was identical. Nearly all the old wait was `F_FULLFSYNC` under the
per-blob commit; CPU time was under 5 seconds either way.

## Refute-First Pass

- Disproved by a check: a production export besides the validator's skips
  syncs. Every other caller builds its options from `DefaultOptions()` or
  `Options{}`, and `SkipBlobSync` is set only in
  `internal/commitplancheck/commitplancheck.go`.
- Disproved by a check: the option changes what the export writes. The
  identical-output test compares every file of both exports, evidence blobs
  included, and the existing goldens pass unedited.
- Disproved by a check: another `atomicfile` commit path lost a sync.
  `Commit`, `CommitWithSync`, `WriteFile`, and `WriteFileNoReplace` all
  still pass a file sync and their directory sync to `commit`.

Revisit when another caller wants `CommitWithoutSync` or `SkipBlobSync`:
each is only for output deleted before anything relies on it surviving a
crash.
