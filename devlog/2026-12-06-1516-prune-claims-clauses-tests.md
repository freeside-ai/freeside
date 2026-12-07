# Prune the Comment-Drain Claims and Clauses Tests

## Bottom Line

Chose to delete 80 of the 442 tests in the 122 comment-drain
`*_claims_test.go` and `*clauses*_test.go` files under `daemon/` (#4245),
and to move the other 362 into sibling test files, over deleting the gate
tests that a reading audit said another test already covered. No deleted
test checks a Tier A gate, so no deleted gate test needs a named survivor.
Every deletion is a test of mechanics, a private helper, a message's
wording, or a duplicate, and each one has a production mutation that fails
it. No previously covered block of a Tier A file lost coverage.

The 442 include the two tests #4269 added to `seed_claims_test.go` after
planning; both moved into `seed_test.go`.
`daemon/internal/engine/summary_claims_test.go`,
`daemon/internal/store/agent_claims_test.go`, and
`scripts/test-guards-baseline.json` are unchanged; the three files left in
`claims_clauses_files` are the pre-drain feature tests.

## Why Keep Every Gate Test

- **A survivor named by reading isn't evidence.** The first audit marked
  72 deleted tests as gate tests and named a survivor for each. A recheck
  found 25 of those survivors missing or checking something else. Of four
  mutation spot checks on the rest, one survivor failed: with the
  prior-run clause removed from the store re-entry gate
  (`prior.RunID != successor.RunID` in
  `daemon/internal/store/publication_successor.go`),
  `TestReentryAuthorityRegatesCurrentState` still passed.
- **A mutation of the whole clause proves too little.** The three
  survivors that passed their spot checks caught the clause being removed,
  but a narrower break can still slip past one: limiting the domain
  category refusal to the secret class passes
  `TestCandidateFindingValidation` and fails only the deleted
  `TestCandidateFindingRefusesACategoryOnEveryNonControlPlaneClass`. So
  those three were restored too.
- **Rejected: proving a survivor for each gate test.** That takes one
  mutation per clause the test checks, while a kept test costs only its
  lines. A later unit can still delete one with that proof.
- **Rejected: keeping every test.** The 80 deletions check no gate, so
  keeping them adds suite time and no gate coverage.

## Reading Missed 28 Gate Tests

The first audit called 108 deleted tests non-gate. Reading alone kept
missing gate tests among them, so the last pass replaced reading with a
mutation per test. All 28 found were restored:

- **Fresh-context review and rechecks (20).**
  - Confirmed by a mutation that fails only the restored test across its
    package suite (5): `ward`
    `TestHandoffSpecRefusesAnUppercaseImageDigestBecauseThePinIsLowercaseHex`
    (allow `A-F` in `digestPinnedImagePattern`); `engine`
    `TestReentryStopOffersNoTrustReevaluation` (add
    `ActionRerunTrustEvaluation` to `reentryStopActions`); `store`
    `TestHandoffConflictTargetLeasesAgainstTheAdoptedHeadNotItsOwn` and
    `TestHandBackHeadBeforeStopsAtTheCyclesPublishedFix`, which decide the
    head a publish's force-push lease expects, and
    `TestPublicationReadPathKeepsChainsWhoseKeysConcatenateAlikeApart`,
    which keeps cached re-gate results of different ancestries apart.
  - Restored on the recheck's trace alone (15, all `ward`): time bounds on
    the lineup probe, seed copy, suite, pre-job, and release calls; the
    seed copy's one-byte-past-budget limit; host scratch removal when
    recovery fails; the conformance container size of the suite and the
    credential manifest probe; the registry-port rule in `splitImageRef`;
    the lineup probe's object naming and reap retry delay; and the
    exclusion writer's non-terminating payload.
- **Second pre-push review (3).** `ward`
  `TestCreationDateFingerprintIsComparedAsRawTextNeverAsAnInstant` and
  `TestDecodeInspectKeepsAnUnknownStateVerbatimSoVerificationRejectsIt`;
  `store` `TestRecordedAdmissionResolvesItsOwnGenerationAfterASuccessor`.
- **Mutation pass (5).** Two isolated agents broke the production rule
  behind each of the 85 tests still marked for deletion and ran the whole
  package suite. Five mutations failed only the deleted test and break a
  Tier A rule: `ward`
  `TestReadReviewAuthRereadsTheSnapshotSoAChangeBetweenTwoChecksIsSeen`,
  `TestHandoffRemovesTheBaseProofArchiveBeforeTheWriterIsCreated`, and
  `TestSuiteFullReapsTheExclusionVolumeAfterTheContainersThatHeldIt`;
  `engine` `TestPublicationClosureSkipsARecipeWithoutAnAuthor` and
  `TestRenderAuthoredPublicationKeepsIdentifiersOnOneLine`.

## What the 80 Deletions Test

- **Mechanics (62):** ordering, naming, wiring, or bookkeeping that no gate
  decision reads, such as which start call a helper role uses.
- **Private helpers (6):** an unexported helper's output, where a public
  path's test covers the rule the helper serves.
- **Literal substrings (7):** the wording of an error or message.
- **Duplicates (5):** the same assertion as a test that stays.

Every one of the 80 fails under its mutation. For 37, the mutation also
fails a surviving test (16 in `ward`, 21 elsewhere). The other 43 are the
only test their mutation fails, and each was judged against the Tier A
list; none breaks a rule that grants authority, screens input, bounds a
resource, or cleans up state:

- **Fails closed:** the break refuses, fails, or keeps more than before,
  such as rejecting invalid UTF-8 in a re-evaluation request, a smaller
  author-output cap, or treating an abort of an unknown review as a
  failure.
- **Wording or diagnosis:** which error or exit code a failure names, such
  as an operation wrapped twice or a canceled run named as a writer step.
- **Pacing and liveness:** backoff and retry caps, a rerun per failed run
  attempt, and contexts that outlive a caller's cancellation.
- **Replay determinism:** evidence stamped with the task's time rather than
  the wall clock, and stable choices such as the first recorded image.
- **Display and bookkeeping:** list indentation, a proposal listing, and a
  journal outcome list.

## Where Moved Tests Went

- **Into an existing test file in the same package,** with insert-only
  edits: no existing line of a destination file changed, apart from import
  grouping. Most went to their production sibling's test file; some went
  to the file that already tests the function they call, such as
  `remediation` tests that exercise drift audits going to
  `drift_audit_test.go`.
- **Moved code is byte-identical** to its source, except two tests from
  `production_review_gate_claims_test.go` that call `execfake.AdmitReview`
  in place of `fake.AdmitReview`, the alias their destination file
  imports the package under.
- **Store raw-SQL tamper tests** went only into the test file of their
  Tier A production sibling, so `store_raw_mutation_tests` gains nothing.
- **Prompt-prose placement.** A file that declares a `Test*Prompt*` or
  `Test*Instruction*` function may not gain `strings.Contains(` calls past
  its baseline. Tests that would have pushed `handoff_test.go`,
  `spec_test.go`, or `instruction_test.go` over went to `runtime_test.go`,
  `handoff_role_table_test.go`, and `prompt_test.go`.

## Coverage

Before-profiles ran at `37ae203c3`, the branch's base; after-profiles ran
on the branch head, with the four commands in the #4245 plan. The
comparison takes every block with a count above zero before, in a file
`scripts/tier-a-lookup.sh` lists, and requires a count above zero after.

| Group | Tier A files | Covered blocks before | Lost |
| --- | --- | --- | --- |
| `ward` | 79 | 7,806 | 0 |
| `engine` and `integration` | 139 | 12,084 | 0 |
| `store` | 48 | 5,706 | 0 |
| The other packages | 137 | 10,236 | 0 |

Five blocks are covered in some runs at the base and not in others:
`ward/verification_ownership.go:183`, `store/entities.go:132` and `:315`,
`store/image_policy_adoption.go:177`, and `store/project_settings.go:126`.
Earlier comparisons on this branch reported some of them as lost; this
run lost none.

Block coverage can't see a static proof. signet's route-table tests in the
former `http_clauses3_test.go`, `http_clauses4_test.go`, and
`http_clauses5_test.go` parse the package's source to prove every route
passes `NewHTTPHandler`'s auth wrapper; they moved with `isRoutesCall`.
Coverage also can't see an assertion on a branch another test runs, which
is how all 28 missed gate tests above kept their blocks covered.

## Refute-First Findings

- **Confirmed and fixed:** the 25 missing survivors, the failed store
  survivor, the narrower domain mutation, and the 28 missed gate tests.
  Each led to a restore.
- **Disproved:** `task_judgments.go:123` showed as uncovered after the
  prune in one run, but its coverage also varies between runs at the
  base. No test was added for it.

## Revisit When

- A later unit deletes one of the kept gate tests: it needs a mutation of
  each clause the test checks that fails a surviving test.
