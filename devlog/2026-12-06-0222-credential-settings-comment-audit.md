# Credential Injection and Stored Settings Comment Audit

## Bottom Line

The audit of the 69 Tier A files #4069 names (credential injection,
admission, and runner capabilities; stored run settings; agent bases; build
caches; and the verification files in those lists) gave each of their 1,199
comment blocks one disposition. A test already held most rules (726 rows);
126 rows needed new tests; one false claim, stated in three blocks, is filed
as #4177; 116 rows are dropped with a reason; 224 blocks only restate their
code. #4075 can delete these comments once this lands. As in #4074, the
mutation check decided what counted: a new test stands only if a mutation of
the rule it names fails it.

## Counts

Blocks are `ast.CommentGroup`s in the listed non-test files, excluding tool
directives and `doc.go` package docs. Anchors are at the PR head.

| Outcome | Rows |
|---|---|
| Existing test | 726 |
| New test | 126 |
| Moved to doc.go | 4 |
| False claim filed | 3 |
| Dropped with a reason | 116 |
| Restates its code (count only) | 224 |

By package: daemoncompose 354, macverify 346, domain 127, engine 65,
exec/claude 63, exec 61, buildcache 53, claudeinference 36, store 33,
projectimage 31, and cmd/freesided 30. New tests: 106 test functions. Each
failed under a mutation of the rule its row names, and every mutation was
reverted. 160 rows hold part of their block and name the dropped clause. No identifier
was renamed.

## Decisions

- **One false claim, one issue.** Three settings-gate comments
  (`daemoncompose/settings_gate.go:17`, `:41`, and `:82`) say domain cannot
  hold the forge transport's repository rule. Domain's repository pattern is
  stricter than the transport grammar, so the gate's repository checks can
  never fire. The three rows link #4177; the test cases written for those
  branches were dropped, because a test there would pass around the claim.
- **Equivalent mutants are dropped, not tested.** Ignoring the error from the
  instruction policy's base check (`exec/claude/spec.go:712`) changes nothing:
  the policy is the fixed `ClaudeInvocationInstructionPolicy`, and the seed's
  base has already passed ward's check (`ward/spec.go:353`).
- **A surviving mutation with no reachable input is dropped.** Appending an
  unresolved substitute (`daemoncompose/agent_selection.go:263`) survives the
  adapter-proof tests because no fixture yields such a substitute; the row
  says so rather than claiming a test.
- **Only facts about outside systems moved to doc.go.** Moved: npm's
  `/latest` document and launchd's default PATH (`daemoncompose/doc.go`), the
  pf anchor and SwiftPM facts (`macverify/doc.go`), and `os.Pipe`'s
  close-on-exec and the CLI's `modelUsage` (`claudeinference/doc.go`).
  `claudeinference`'s package doc sat in `driver.go`, where the strip would
  delete it, so it moved to a new `doc.go` unchanged.
- **Composition wiring with no seam is dropped.** Several `claude_driver.go`
  claims (the empty hand-back label, label-issue eviction, the open-issues
  grant, adapter-proof retry, and the export recorder's use) hold only inside
  `ClaudeComposition`'s start, which no test can reach without a seam the
  code doesn't have. The cancellation race during a check copy
  (`cordon_check.go:171`) and model discovery stopping on an unreadable drain
  (`model_discovery.go:215`) are dropped for the same reason.

## Method

The lead audited store, claudeinference, buildcache, exec, exec/claude, and
domain. Two delegated sessions audited daemoncompose with cmd/freesided, and
engine with macverify and projectimage, each in its own worktree; the lead
merged their commits, reviewed their production diffs (doc.go additions
only), and checked their false claim against the code.

A script mapped each cited test line from its session's head to the PR head
and flagged cited lines that are not assertions. Both delegated sessions had
cited test function headers, which the first version of the check accepted;
the check now rejects them. Two fresh sessions corrected 519 such
citations and reported where no assertion held the claim; the lead
reclassified those clauses as dropped and added one test (a partial account
install did not begin is refused, `macverify/install.go:434`).

Locally, the exec/claude and ward usage-driver tests that start node fail
because the machine's mise node shim is broken; they fail the same way on
`main`, and CI runs them.

## Review

Refute-first: `freeside-comment-proof 0a1922699 HEAD` over the 69 files
compares the two that changed and reports only `macverify/doc.go`, whose
package doc gained the moved facts, so the unit stays Tier A. Each new test's
recorded mutation is the refuting check for its row.

A fresh-context reviewer confirmed the false claim and found no blocking
defect. Its findings changed the result in four places:

- **Rule blocks counted as restatements.** A sample of 25 unrowed blocks held
  five that state a rule. A full read of the 240 found 16; each now has a
  row, and one needed a new test (`InstanceSettings.Validate` skips an unset
  optional section but still checks a required one).
- **A test weaker than its claim.** The settings import test caught a
  section written twice but not one skipped. It now compares the written
  sections with the file's set sections, and a mutation that skips the review
  section fails it.
- **A derivation no test can vary.** `macverify.BackendName` is defined from
  the domain class; the row now says the literal check pins the shared value
  and drops the derivation.
- **Opt-in live tests stay cited.** Two macverify host rows rest on
  `install_live_test.go`; #4069 allows citing a live test marked opt-in, so
  they keep that evidence. One of them now also drops the atomic replace,
  which no test observes.

The full daemon check also caught one of the audit's new tests starting an
httptest server outside `strayrequest.Ignore`; the test now wraps it and
requests a non-root path.
