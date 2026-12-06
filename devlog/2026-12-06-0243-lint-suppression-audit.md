# Lint Suppression Audit

## Bottom Line

The audit of the daemon's 1,447 lint suppressions (#4086) kept 1,420
unchanged, removed 21, dropped a dead linter name from 5, and corrected
one `#nosec` rule list. Every kept suppression covers an issue that
golangci-lint 2.15.0 reports once all suppressions are stripped, on macOS
with cgo or with `GOOS=linux`. Seven of the edited lines sit in Tier A
files; each edit changes only a comment, so the compiled code is the same.

## Method

- **Inventory by parser, not grep.** A scratch `go/parser` walk recorded
  each `//nolint:` comment and each comment carrying `#nosec`. Grep finds
  1,499 lines; the 52 it adds are fixtures, string literals, and package
  prose in `internal/gocomment` (`strip_test.go` 22, `compare_test.go` 18,
  `doc.go` 10, `survivor.go` 2), which are not suppressions and stay.
- **Strip-all runs.** A scratch copy of `daemon/` had every suppression
  blanked in place, keeping line numbers, and was linted on macOS with
  `CGO_ENABLED=1` and with `GOOS=linux`. Every file with a suppression
  builds in at least one run; the one `!unix` file carries none. Every
  issue the runs report maps to a suppression, and every suppression of an
  enabled linter but 3 maps to an issue.
- **Per-line deduplication off.** golangci-lint keeps one issue per line by
  default and picks which one nondeterministically, so a line with G302
  and G304 showed a different rule on each run. Runs with
  `--uniq-by-line=false` gave the same gosec issues on two runs per
  platform, and those runs decided every rule-ID check.

## Decisions

- **Directives naming linters that never run are removed.** `noctx`,
  `nilerr`, `forcetypeassert`, and `unconvert` aren't enabled, so
  golangci-lint never runs them and `nolintlint` can't report them unused.
  Chose deleting them over enabling the linters, because enabling one is a
  `daemon/.golangci.yml` change this unit excludes.
- **A reason that names one of several reported rules stays.** 50
  `nolint:gosec` reasons name G204 or G304 where gosec also reports G702,
  G703, or G122 at the line. The named rule is reported, so the reason is
  true; rewording it would be the style sweep #4086 excludes. Only a
  `#nosec` naming a rule gosec doesn't report changed.
- **"See above" reasons stay.** Four kept reasons
  (`cmd/freesided/check_database.go`'s `forbidigo`,
  `daemoncompose/supervision.go`'s `errorlint`, and both store ledgers'
  `errorlint` lines) point to a comment above them that is still there. A comment drain that deletes that comment owns rewording them.
- **The G703 trio in `ward/codex_review.go` is a judged keep.** gosec
  reported G703 at all three sites in all six strip-all runs here, but
  `devlog/2026-11-07-1209-golangci-lint-2-15.md` records it firing on only
  some runs, so the `nolintlint` exemption stays.

## Tier A Changes and Refute-First

Edited lines in Tier A files: `cmd/freesided/rig.go` (`#nosec G304` on the
token-file read; gosec reports nothing there), `internal/exec/claude/spec.go`
(`G101` on `credentialTokenPath`; nothing reported), the three `nilerr`
directives in `internal/cordon/suite.go`, `internal/daemoncompose/cordon_desktop.go`,
and `internal/exec/stage/lost_host.go`, `unconvert` in
`internal/export/links_unix.go`, and `noctx` dropped from
`internal/cordon/supervisor.go`.

Claims the refute-first pass tried, each disproved by a check:

- **A removal changes behavior.** Disproved: every changed file, parsed
  without comments and printed, is byte-identical to `origin/main`'s.
- **A removed directive still covered an issue the mapping missed.**
  Disproved: golangci-lint passes on the edited tree on both platforms,
  with `nolintlint` on.
- **A `nilerr` site's fail-open return is no longer the intent.** Disproved
  by reading each caller: `reportedSoFar` treats an unread report as no
  check failed, as the removed reason said; this note is now the only
  record of that intent, and no test pins the unreadable case;
  `inUse` answers in use when a host can't say, the safe side for a
  desktop pass; `onLostHost` returns false for an unknown class, and
  `StartWithInputs` then refuses that class through `runnerClassOf`
  before anything is probed or saved.

Revisit when golangci-lint moves off 2.15.0, or when `daemon/.golangci.yml`
enables any of `noctx`, `nilerr`, `forcetypeassert`, or `unconvert`.
