# Approvals and Client Authority Comment Audit

## Bottom Line

The audit of 58 Tier A files in approvals, decision binding, trust records,
and client authority (#4073) gave each of their 938 comment blocks one
disposition, checked clause by clause. 498 blocks are held entirely by
existing tests, 325 needed some of the 319 new tests, 21 state something
false and are filed as 20 issues, 19 are dropped with a reason, 3 moved to
a package doc, and 57 only restate their code. Fifteen blocks state a true
rule whose only enforcement sits outside this unit's packages, with no test
there; they are deferred to five issues.

The table is not exact. After a full clause-by-clause re-check, the third
review still found a clause without a holder in 15 of 64 sampled citation
rows. Those were fixed, but unsampled rows likely miss at a similar rate.
The owner chose to hand off with that rate stated, so the drain (#4076)
re-checks each row's clauses before it deletes a comment (#4150).

## Counts

Blocks are `ast.CommentGroup`s in the non-test files, excluding strip-tool
survivors and doc.go package docs. Anchors are at the PR's base,
`1dc347dc4`. The audit ran at `67c188cd2`; the base then moved, and its
only change to a listed file deleted two `project_loops.go` comments
(the `Projects` field and `repositoryLoops`), so those two rows left the
table and that file's other rows were re-anchored.

| Outcome | Blocks |
|---|---|
| Existing test | 498 |
| New test | 325 |
| Moved to a name | 0 |
| Moved to doc.go | 3 |
| False claim filed | 21 |
| Dropped with a reason | 19 |
| Deferred, rule held only out of scope | 15 |
| Restates its code (count only) | 57 |

New tests: 319 test functions, each run against a mutation of the
production rule it names and failing there; every mutation was reverted,
and no production code changed. No test carries a comment. False claims:
#4113 to #4123, #4126 to #4128, #4142, #4143, #4148, #4149, #4151, and
#4160.
Out-of-scope test gaps: #4124 (the issue comment dispatcher), #4125 (a
refused Claude setup token), #4144 (the publisher's trust re-gate), and
#4145 (the stage's strict decode and the importer's content-free
findings), and #4152 (the posted reply for a human decline).

## Decisions

- **A row holds only if every clause holds.** The owner chose a full
  re-check after the second review found that about half the sampled
  "existing test" rows cited a test for one clause of several. Each block
  was split into clauses (each rule, branch, "only" or "never", ordering,
  and read-versus-write check), and each clause got its own holder: an
  assertion that fails when that clause alone breaks, a new
  mutation-proved test, a deferral, a false-claim issue, or a reasoned
  drop. A row's outcome is its weakest clause's, by the precedence false
  claim, deferred, new test, existing test, dropped. The re-check moved
  about 75 rows from existing test to new test and filed four more false
  claims.
- **Partly true is false.** A block whose rule holds but whose stated
  reason or scope does not (the seal transaction, #4114; `ComputeDigest`'s
  payloads, #4127; the completion sentinel, #4142) is filed rather than
  cited. A drain that deleted it on the strength of a test for its true half
  would lose the finding that the other half is wrong.
- **A description of the current order is not a claim that it's
  required.** Eight store comments explain why a cursor is drained before
  the next query. Only `store/effect_proposal.go:1999` says a nested query
  would contend, which is false inside a transaction, so #4113 now covers
  that one. The other seven describe the order the code uses; they are
  dropped as implementation choices no test can observe.
- **A rule enforced outside the declared packages is deferred, not tested
  in passing.** Testing it would widen this unit into `internal/publish`,
  `internal/exec`, `internal/importer`, or `internal/verify`, against the
  scope rule, so the rows cite what in-scope tests hold and file the rest.
  This adds a seventh outcome the contract doesn't list; the PR names it as
  a departure. A gap in an in-scope package got a test instead, such as the
  remediation source gate's read of the bound profile's stance.
- **Doc.go only for what no test can hold; nothing moved to a name.** Three
  clauses state facts about outside systems or a release rule: the macOS
  socket address limit (`cmd/freesided/doc.go`, a new file), that a written
  HTTP status can't be replaced (`signet/doc.go`), and that changing what a
  decision surface derives needs a same-release migration
  (`domain/doc.go`). The original comments stay for the drain. Every other
  rule was testable at its own layer, and a test is a stronger home than a
  name.
- **Drops are test seams, history, unobservable choices, or unreachable
  branches.** Unreachable means a refusal earlier on the same path already
  catches the case (`store/effect_proposal.go:931`, `signet/pairing.go:267`,
  the replay's stance read refused before release at
  `exec/stage/pipeline.go:877`), or only a write to the trusted database
  reaches it (`store/effect_proposal.go:1246`). Each row names the earlier
  guard or the reason.
- **A branch that changes only wording is covered by its condition.** The
  re-entry stop on a head off the reviewed base (`store/publication_successor.go:290`)
  is pinned for one origin; the other origins reach the same check and
  differ only in the stop's text, which no comment states.

## Review

Refute-first: every new-test row's mutation is the refuting check for that
clause, and a citation checker confirms that each of the 1,563 cited lines
at the PR head is an assertion.

Fresh-context reviews (Codex), each asked to refute rows:

- **Round 1** sampled citations, mutations, restates, drops, and drafts and
  found 60 blocking and 73 minor problems: a citation covering one branch
  of several, a restatement that defines behavior, a lint rule cited for a
  claim it doesn't enforce, and drops whose reason didn't hold. All were
  fixed or answered; one was wrong (`daemoncompose/project_loops.go:37`,
  whose test already reaches the precedence it named).
- **Round 2** found the partial-citation problem was systematic, not
  sampled noise, which led to the clause-by-clause re-check above. It also
  narrowed #4113 and corrected #4124's reference.
- **Round 3** sampled 64 citation rows and 64 restatements after the
  re-check and found 22 blocking and 12 minor problems: 15 citation rows
  still left a clause unheld, 7 restatements defined behavior, and a drop
  and a deferral didn't hold. All 18 false-claim issues it checked held.
  Three fix passes closed all 34, adding 18 tests, three doc.go moves, and
  #4151. Because the sample showed a systematic rate, the owner chose to
  hand off with it stated (#4150) rather than run another full sweep.
- **Round 4** checked only that the 34 fixes hold and found 6 blocking and
  10 minor problems: citations and new tests that still passed under a
  broken clause, such as a structural check that never compared the
  registered handler. Two fix passes closed all 16, adding 8 tests and
  #4152.
- **Round 5** checked only the round-4 fixes and found 2 blocking and 6
  minor problems: the exact-set test passed under an inclusion-only
  check, the route-table test allowed a conditional mount, a read-order
  clause was stale, and four citations pointed at the wrong assertion.
  One fix pass closed them, adding 3 tests and #4160.
- **Round 6** checked only the round-5 fixes and found 2 blocking and 2
  minor problems: an early return could still skip the route table under
  the daemon's own constructor arguments, a gap issue (#4159) asked for
  an operator choice the route rules forbid, an internal defer's reason
  was unheld, and the store-level screening cited only domain calls. One
  fix pass added 3 tests and closed #4159 as unreachable.
- **Round 7** checked only the round-6 fixes and found 1 blocking and 1
  minor problem: the probe under the daemon's arguments skipped the two
  pairing routes, and an internal remediate's reason was unheld. Both got
  mutation-proved assertions. Review stopped there: rounds 4 to 7 found
  problems only in tests earlier rounds added, each finding about half as
  many as the last (16, 8, 4, 2).

## Cost

Eight parallel chunk audits, two gap passes, four fix passes, eight
re-check sweeps with two follow-ups, eight fix passes after rounds 3 to
7, and seven reviews. The measures comment on #4031 records the session time.
About one block in three needed a new test once every clause had to hold,
against one in eight for the importer pilot: the store's approval and
ledger gates have many branches that earlier tests reached only one way.
