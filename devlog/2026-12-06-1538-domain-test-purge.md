# Domain Test Boilerplate Purge and Stored-Body Compatibility Pins

## Bottom Line

`daemon/internal/domain` keeps one snapshot test, the decision-surface
preimage, whose stored digest a frozen fixture also pins. `golden_test.go`,
the `golden.Assert` calls in 31 other test files, and 251 snapshot-only
`.golden` files are gone. One table-driven `stored_decode_compat_test.go` now
reads 123 frozen fixtures: one per encoding branch of every stored body whose
id, digest, or gate comparison is recomputed from its own JSON, with every
preimage field that `main`'s fixtures carried. The Tier A refusal of a legacy
`"attended": true` admission binding moved into `execution_test.go`.
Enum mirror tables, cross-product enum loops, Tier B `Detach` aliasing tests,
and repeated single-field validation rows were trimmed. Every distinct rule
keeps a test, and all 39 Tier A files keep at least their baseline
`-covermode=set` statement coverage.

## Why This Unit Is Tier A

Moving the `"attended": true` `ErrAdmissionInconsistent` refusal out of
`golden_test.go` removes and adds a test of a Tier A gate (AGENTS.md, Assurance
Tiers). So the full bar applies: refute-first verification, a fresh-context
pre-push review, and this note.

## Decisions

### One Frozen Fixture per Encoding Branch

Chose read-only fixtures, decoded strictly and checked by recomputing their id
or digest, over keeping `golden.Assert` snapshots. `-update` rewrites a
snapshot from current code, so a snapshot can't hold a historical encoding, and
it churns on view structs nobody hashes.

Chose one fixture per encoding branch over one fixture per type, which the
issue contract planned (44 fixtures). Several types choose their preimage by
field presence or kind: `ExecutionAdmission.ComputeID` picks one of nine
encoding versions, and `AutomationTrustProfile`, `EffectProposal`,
`StageInputSnapshot`, `ProjectImage`, `TaskLine`, `TaskLineChange`,
`FindingAdjudication`, `CheckProof`, `ImageUpkeepRefusal`, and the Tier A
`PublicationSuccessor` (seven stored versions) branch the same way. With one
fixture per type, changing the v6 admission version string passed every test
in the package, although every stored v6 admission would then fail its id
re-check. A branch isn't enough either: renaming the `cost_owner` tag in
`AdmissionAgentBinding` also passed, because the one fixture that carried the
field had been deleted. The contract's non-goal against weakening Tier A
preimage bindings outranks its fixture count. So the branch keeps 121 of
`main`'s fixtures byte for byte, and five new frozen fixtures cover what
`main` never pinned in a stored admission: admission v1, the admission v5
capability manifest and the manifest it names, stage input v1, and a CLI-held
admission, whose `auth_store_volume` only a `ReviewAdmission` snapshot carried
on `main`.

The rule going forward: a stored type keeps fixtures when an id, digest,
encoding, or gate comparison is recomputed from its body. That covers a method
(`Validate`, `ComputeID`, `ComputeDigest`, `Digest`, `Encode`, a custom
marshal), a free function over it (`ComputeEvidenceSnapshotDigest` over
`[]Artifact`, `Conversation.PrefixContent` over messages), and a gate that
re-derives or compares values from a stored body (`DecisionSurface.Matches`
over an attention item's evidence, claims, and adjudication binding; the
signet and re-entry gates over its alternate-agent, execution-failure
admission, host-loss, review-dispute, recovery, required-check, readiness, and
review-diminishing slots; `BlockingSupersession.Supersedes` against live
admission policy; and the operator-feedback request's heads against its
task). It keeps one fixture
per branch that path dispatches on, and its fixtures together carry every field
the path reads, optional ones included. Statement coverage can't see a JSON
tag or field order, so it can't stand in for this. Attention-item fixtures that
only display card facts stay deleted, as the contract intends. Fixtures are
read with `os.ReadFile`, never `golden.Assert`. A type with a production
`Decode*` function is decoded through it, so the fixture also meets the
`strictjson` rules (duplicate and case-folded keys, UTF-8, size limits); other
types use `DisallowUnknownFields` with trailing-token rejection. Types with
custom marshalers (`TaskLine`, `TaskLineChange`, `FindingAdjudication`), and
types whose gate compares re-marshaled JSON (`AttentionItem`, `Conversation`),
must also marshal back to the fixture's exact compacted bytes.
`DisallowUnknownFields` doesn't reach a custom `UnmarshalJSON`, so for
`TaskLine` and `TaskLineChange` that exact-bytes check is what refuses an
unknown key.

### Enum Registration and Uncalled `valid()` Predicates

Chose the AST check in `TestEnumRegistration` over the 700-line
`TestEnumValidity` mirror and the `daemon/README.md` rule that every slice be
referenced from a test. The mirror restated each slice. The AST check catches
both real failures: a constant missing from its slice, and a slice member that
the type's `valid()` switch has no case returning true for. The second half
was added after the sixth review; `exhaustive` can't catch it, because a
`valid()` switch ends in `default`.

Deleting the mirror showed that 27 Tier B `valid()` predicates have no
production caller, which golangci-lint's `unused` check then flags. This unit
may not edit production files, so `TestUncalledEnumValidPredicates` in
`enums_test.go` calls those 27 through one generic helper. Issue #4286 decides,
per type, whether production should call the predicate or drop it.

### Tier B Trimming Stops at Distinct Rules

Chose removing repeated `ErrEmptyField`, `ErrEmptyID`, `ErrNonPositive`,
`ErrMissingTimestamp`, and `ErrTimestampNotUTC` rows, Tier B `Detach` aliasing
tests, and cross-product enum loops, while keeping one rejecting case for
every distinct error a Tier B validator returns and for every cross-field or
boundary rule, over meeting the plan's LOC estimate. The estimate assumed the
mirror table was the only test of most `ErrInvalid*` sentinels; deleting it
left 29 of them with no rejecting case, and whole validators such as
`UsagePool.Validate` with no test at all. Each got its case back. Six
validators whose only checks are single-field ones (`WorkUnitPRBinding`,
`UsageRefreshReceipt`, `CollectorReassignmentReceipt`, `Classification`, and
`ReviewRetry`, with non-empty, positive-number, or UTC checks, and
`AttentionItemView`, whose test file the contract names, with a digest-format
check too) were left without a direct test, as the contract allows. The
criterion counts per validator, not per sentinel: twelve validators that had
lost their only rejecting row for a distinct error, such as
`Command.Validate`'s action, got that row back, and so did the negative and
non-token boundary rows of the usage readings. `ReviewRecord`'s instruction
digest stays without its own row, because its sentinel has another rejecting
row in the same validator. Domain test Go fell by about 13% rather than the
planned 60%, because the acceptance criteria bind and the LOC figure doesn't.
All 10 Tier A `Detach` tests, the 12 baselined claims and clauses files, and
the Tier B domain algorithms stay.

## Refute-First Verification

- **The relocated attended refusal could pass vacuously.** Disproved by a
  mutation. Re-adding `LegacyAttended *bool` (`json:"attended,omitempty"`)
  after `EffectiveEgress` in `AdmissionAgentBinding` makes
  `TestExecutionAdmissionRefusesLegacyAttendedFlag` fail, because the decoded
  body then recomputes exactly the historical id
  `sha256:30c98a416a17ac8c357accdf8cfca31370765dad9e6dafab9a4e427ad647822c`.
  Its control case, the same admission without `"attended"`, passes
  `Validate`.
- **Deleting fixtures could leave a self-verifying type unpinned.** First
  disproved per type, then found true per branch and per field by the pre-push
  reviews (see below). After the fixes, each of the package's 55 versioned
  encoding literals was changed in turn: every change a test on `main` catches
  is caught here too, and three more are now caught: admission v1 and v5 and
  the invocation inputs. The ten that survive on both, such as the
  project-image environment versions, were never pinned on `main` either. Each
  of the second and third reviews' tag and field-order mutations now fails a
  test. A reflection scan then decoded every deleted `main` fixture into the
  stored types and listed each struct tag that only deleted fixtures carried.
  The tags left on that list are attention-item card facts that only the
  operator sees and no gate or digest reads: review guides, cost, blocked
  waits, deadlines, previous answers, health diagnostics, interpretation
  failures, and publish-block display. That scan decoded only into the compat
  types, so it missed `auth_store_volume`, which the ninth review found. Each
  tag that only deleted fixtures of the compat types' families or of
  admissions carried, 82 in all, was then renamed in turn, and every rename
  passed. Only `auth_store_volume` sits in an id, digest, or gate preimage;
  the rest are display fields, rows the store keeps in columns, or the
  read-time admission facts the API shows. The tenth review found the same gap
  for empty values: adding `omitempty` to a hashed tag passed where only a
  deleted fixture held null or an empty list. Adding `omitempty` to each of
  182 tags whose zero value only deleted fixtures held then showed 59 that
  `main` caught and the branch didn't. Eight of them sit in hashed preimages:
  the admission, duplicate-search, and publication-authoring canonical forms,
  both alternate-retry versions, the effect proposal's filing and closure
  parameters, and workflow policy revisions. Restoring nine `main` fixtures as
  compat rows catches all eight, and the ninth, an invocation with no
  conversation, also pins the canonical `through_sequence`, which `main`
  didn't. The other 51 sit in no hash: a missing key decodes to the same zero
  value, so `omitempty` there changes nothing stored.
- **Removing `golden.Assert` calls could drop non-snapshot assertions.**
  Partly confirmed: two legacy-decode tests that went through the production
  decoders became plain `encoding/json` decodes. Fixed by decoding every
  compat row through its type's `Decode*` function where one exists. Per-file
  Tier A coverage was compared against the baseline after every commit; the
  two drops it caught in `execution.go` were restored with minimal cases.

## Fresh-Context Pre-Push Review

Fresh-context reviewers read the branch with the fixed brief from
`docs/agent-workflow.md` §pre-push-review.

- **First review:** one blocker, the per-type fixture rule above, reproduced
  with the v6 mutation. Three non-blockers, all fixed: compat rows bypassing
  the production decoders, whole validators left with no test, and a schedule
  eligibility test that covered two of seven kinds although `doc.go` cites it
  for the janitor's attended-mode obligation.
- **Second review:** four blockers of one class, each a tag or field-order
  mutation that `main` caught and the branch didn't: the follow-up filing
  `kind` (Tier A), `AdmissionAgentBinding.cost_owner` (Tier A), the
  `CandidateAuthorization` finding `detail` (Tier A), and the blocked-outcome
  branch of `AgentQuestionFacts.ComputeDigest`; plus the Tier B
  `DriftReversal` fields. Fixed by restoring the five fixtures that carried
  them, which gave the per-field rule above, plus the adjudication entry's
  `proposed_route`, which a key scan found next. Its non-blockers were partly
  fixed: `DisplayName` and `InterpretationFailureFacts` got a rejecting case
  back, as did the negative `VerificationCommand` ordinal and the two lost
  `FailureCause` mappings; the single-field enum rows were declined then and
  restored after the eighth review, as the trimming section says.
- **Third review:** two blockers of the same class, both reached through
  attention items, which have no id of their own: the `Artifact` tags inside
  `ComputeEvidenceSnapshotDigest`, which re-entry and remediation recompute
  from stored checkpoints, and `FindingAdjudicationBinding.adjudication_digest`,
  which `DecisionSurface.Matches` re-derives on every decision-surface read.
  Fixed by widening the rule to free functions and gate comparisons, and by
  the reflection scan above, which also found the conversation messages under
  `PrefixContent` and the intake proposal admission key. That restored 15
  more fixtures. Its non-blocker, that the scope-conflict branch of
  `AgentQuestionFacts.ComputeDigest` has no attention-item fixture, was
  declined: the encoding that branch hashes is pinned by
  `scope_conflict.golden`, and `main` didn't pin the branch choice either.
- **Fourth review:** two blockers. `ExecutionFailureFacts.Admitted`, which
  `OffersSameAgentRetry` reads from stored attention items for the
  alternate-agent retry, had lost its only fixture; a method reader hid it
  from the earlier field search. And the rule that a failed execution names a
  valid cause had lost its only rejecting case. Both were restored, as were
  its two non-blockers: a cordoned check with no commands and a blank drift
  explanation. Reading every field still on the scan's list against its
  production readers then restored two more fixtures the rule covers: the
  blocking supersession that the unattended gate compares with live policy,
  and the operator-feedback request heads its task must match.
- **Fifth review:** one finding, not Tier A: the projection of a waiver onto
  a readiness detail had lost its only test, a deleted snapshot. Its class,
  a rule whose only test was a snapshot, was swept by comparing per-block
  statement coverage with `main`. The sweep found two more: the command
  receipt suite, whose `Validate` acceptance went with its snapshot call, and
  a closure flag from the propose site with no gate, lost in the enum-loop
  collapse. All three got their assertion back. The other blocks `main`
  covered and the branch doesn't are the single-field checks, uncalled
  predicates, and `Detach` copies this unit drops on purpose, plus nested
  validation of optional fields that no test on `main` refused either. The
  `Decline` recommendation sentence is still asserted by the engine's
  adjudication test. Its other minor note, that the custom unmarshalers skip
  `DisallowUnknownFields`, is now stated above.
- **Sixth review:** one finding, not Tier A: with the mirror gone, no test
  checked that `valid()` accepts every `AllX` member, and dropping a member
  from the switch passed for 21 of a sample of 60 enums. Fixed in the AST
  check, as the enum section above says. Its nit, that the uncalled
  predicates helper tried only the first member, is fixed too: the helper
  now tries every member.
- **Seventh review:** one blocker of the second review's class. The
  committed successor adjudication had lost its only fixture, so its
  `decision_surface_digest` tag, in both the preimage and the stored
  encoding, was unpinned: the other successor fixtures leave it empty, and
  `omitempty` drops it. The earlier key scan worked per type, not per
  branch. Restored, with a row that requires both a predecessor and the
  digest. The reviewer then renamed each of 214 tags in the branching
  types' canonical, encoded, wire, and legacy structs: only those two
  survived, plus the stage-input `attachments` tag on the unbound-vendor
  branch, which `main` doesn't pin either.
- **Eighth review:** no Tier A finding. It read the criterion per validator
  and showed that dropping `DriftAudit`'s verdict check passed the package,
  though an unknown verdict then skips the reversal-count rule. The rows
  above came back for that class and for the usage readings' boundary
  rules, and coverage shows each of their rejecting returns reached again.
  The opening claim that no snapshot test remained was wrong and is fixed.
  Stale Swift comments that cite deleted goldens are out of scope and go to
  an issue.
- **Ninth review:** one blocker of the second review's class. Renaming
  `AdmissionAgentBinding`'s `auth_store_volume` tag, which the admission id
  hashes for CLI-held auth, passed, because its only fixture was a
  `ReviewAdmission` snapshot. A frozen CLI-held execution admission now
  fails on that rename and on a field swap. It also asked to restore
  `AttentionItemView`'s digest row, declined because the contract names its
  test file for deletion.
- **Tenth review:** one blocker of a new variant. Three deleted fixtures were
  the only pins on a null or empty value in a hashed body: admission
  `capabilities`, duplicate-search `candidates`, and publication-authoring
  `reviewer_notes`. Adding `omitempty` to any of them passed. The sweep above
  found five more and an unpinned invocation digest; all are fixed. Its other
  notes repeat earlier declines: the project-image environment digest has no
  frozen value on `main` either, and the six untested validators are the
  contract's.
- **Eleventh review:** no blocker. Its one note, that about 20 Tier B
  validators lost their only rejecting row for a generic `ErrEmptyField`,
  `ErrEmptyID`, `ErrNonPositive`, `ErrMissingTimestamp`, or
  `ErrTimestampNotUTC` check, is the collapse the contract's single-field
  criterion asks for, so it was declined.

## Revisit When

Revisit when a new content-addressed or body-hashed domain type, or a new
encoding version of an existing one, lands without a compat row. Also revisit
when #4286 settles the 27 uncalled predicates, so
`TestUncalledEnumValidPredicates` can go.
