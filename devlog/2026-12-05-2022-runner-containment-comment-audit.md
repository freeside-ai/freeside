# Runner Containment Comment Audit

## Bottom Line

The audit of the runner containment group (#4067: `cordon`, `cordonhost`,
and the group's files in `daemoncompose`, `wardstore`, `projectimage`,
`engine`, `buildproxy`, `daemonshell`, and `cmd/freesided`) gave each of
the 1,521 comment blocks in the 88 listed files one disposition. Most rules
were already held by a test (878 blocks); 241 blocks needed new tests; one
false claim is filed (#4175); 94 blocks are dropped with a reason; 268
blocks only restate their code. #4075 can delete these comments once this
lands. Four dropped clauses guard a credential choice or a host's run state,
so their missing tests are filed as #4176 and #4178 rather than left only
in the table.

## Counts

Blocks are `ast.CommentGroup`s in the listed non-test files, excluding tool
directives and the `cordon` and `cordonhost` package docs in `doc.go`. That
exclusion is why the count is 1,521, not the plan's 1,523. Anchors are at
`0a1922699`; the 88 files are unchanged from the grounding revision
`67c188cd2`.

| Outcome | Blocks |
|---|---|
| Existing test | 878 |
| New test | 241 |
| Moved to doc.go | 39 |
| False claim filed | 1 |
| Dropped with a reason | 94 |
| Restates its code (count only) | 268 |

By package: `cordon` 789, `cordonhost` 257, `daemoncompose` 181,
`wardstore` 129, `projectimage` 79, `engine` 35, `buildproxy` 21,
`cmd/freesided` 20, `daemonshell` 10. New tests: 169 test functions plus a
few new table cases, each run against a mutation of the rule it names and
failing on an assertion; every mutation was reverted and the revert checked
with `git diff --quiet`. No identifier was renamed.

171 rows hold part of their block and drop the rest, naming the dropped
clause and why.

## Decisions

- **The audit ran as eight slices in isolated worktrees.** At 4.9 times the
  pilot, one context could not hold the work. Slices split by package, and
  `cordon` by source file, so each test file had exactly one author and
  cited test lines are the same on every slice's branch and on the merged
  head. Only `cordon/doc.go` had several authors; each slice appended its
  own section.
- **Timing, interleaving, and crash claims are dropped, not tested.** The
  largest drop class (about 40 blocks) is a timeout's value, a race under a
  lock, a poll pace, or durability after a power cut. No deterministic test
  holds those, as the pilot found.
- **Rules owned by another file are dropped here, not re-tested.** A
  comment that describes wiring in a file another audit owns (for example
  `wardstore/credential_read.go:61`, bound in
  `daemoncompose/judgment_credential.go`) is dropped with the owning file
  named, so its audit holds the rule.
- **Real-host-only claims are dropped.** Claims that need real input
  posting, screen capture, a root-owned install, or a live sandbox denial
  are reachable only by the opt-in live suites or a conformance pass on a
  real host.
- **A surviving mutation decides the row.** Where a mutation passed every
  test, the clause became a new test or a named drop. Notable survivors:
  `cordon/backend.go:86` (New keeps no approvals; the test fact reader is a
  package variable only `TestMain` may set, and swapping it races parallel
  tests), `cordon/runend_darwin_cgo.go:143` (this host's `sandbox_check`
  never returns -1 for a gone pid), and `wardstore/adapters.go:544` (a later
  generation never retargets an admitted attempt). Each guards a credential
  choice or a host's run state, so each is filed (#4176, #4178) rather than
  left only in the table, as is `cordon/suite.go:1113`'s run-ID invariant,
  which nothing checks where run IDs are minted.
- **Only facts about outside systems moved to doc.go.** OpenSSH and
  launchd facts went to `cordonhost`, Seatbelt, `sandbox_check`, process
  table, Simulator, System Events, and responsibility facts to `cordon` in
  four sections, socket-path and TCP facts to `daemoncompose`, Tailscale
  facts to `daemonshell`, the registry facts to `projectimage`, and the
  launcher facts to `cmd/freesided`. `buildproxy` and `wardstore` had their
  package doc in a listed file, where the strip would delete it; each now
  has a `doc.go` holding the doc.

## Review

Refute-first: the non-test diff is only `doc.go` files and the two package
doc moves (`buildproxy/proxy.go`, `wardstore/adapters.go`); no mutation is
left in production code. Each new test's mutation is the refuting check for
its row. A script checked every cited test line at the head; about 110
citations pointed at a test's `func` line rather than its assertion and
were rewritten to the assertion.

One fresh-context reviewer, asked to refute rows, re-ran 14 recorded
mutations (each failed on its assertion), read 42 existing-test citations,
70 unrowed blocks, and every drop. Its findings:

- `cordonhost/receipt.go:268` was dropped as unreachable, but `commit`
  renames the tree into place before the directory sync and the record
  write, so either failing leaves an export with no record for `discard` to
  remove. A new test now pins both branches of `discard`.
- `cordon/doc.go` said both that a Seatbelt rule on /tmp never matches and
  that one matched on the hosts measured. The second came from a surviving
  mutation, not a measurement, so it was removed and the `rules.go:34` row
  names the unpinned clause as dropped. A duplicated sun_path sentence and
  a design sentence were removed with it.
- `cordon/record.go:315` had no row but states a cross-package reason; it
  now has one.
- Three citations named the wrong line and were corrected.
- The reviewer proposed a test for `cordon/backend.go:86` that calls `New`
  and reads its approvals function. Declined: `New` doesn't keep that
  function, and with the test fact reader reporting no approvals it never
  runs, so the test would pass under the mutation. Filed in #4178 instead.

## Cost

Eight slices ran two at a time; the measures comment on #4031 records the
session time. The cordon package's own conformance and supervisor suites
already held most of its rules, so new tests per block stayed below the
importer's rate.
