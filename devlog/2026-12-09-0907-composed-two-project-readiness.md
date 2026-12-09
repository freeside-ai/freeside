# Show a Composed Two-Project Daemon Holds Only the Broken Project

Unit #3878 is the substitute the owner accepted for S2 of #3848
(`2026-11-29-2145-live-step-classification.md`,
`2026-12-03-1119-proof-substitution-answers.md`): a test that lets #3216's
clause 5, "Breaking one project's readiness holds only that project," leave
the live run. The test checks refusals of the readiness gate, so the unit is
Tier A, as #3797's wiring tests were
(`2026-11-29-1229-composed-wiring-tests.md`). The owner handed it over with
an implementation plan; the agent made the choices below.

## Decisions

- **Built the readiness set with `composeProjectReadiness` from stored
  settings over a set built by hand.** The merged tests either build the set
  by hand (`TestProjectReadinessPerProject`, and #3797's one-project test)
  or build it and never gate with it (`TestReadinessIsComposedPerServedProject`).
  The new test records two projects' settings, serves both through
  `ClaudeDriverConfig.serving`, and installs the set `composeProjectReadiness`
  returns as the composition's readiness set. Its evaluators read authority
  through `projectAuthoritySource`, which reads the stored settings because
  the configuration carries settings revisions.
- **Drove three gates over five.** The test drives engine start (through
  `newClaudeEngine`), client submission, and the control routes' gate for
  both projects. Label intake and reconciler re-entry read the same
  late-bound gate that client submission reads, and #3797's test already
  shows each passes its own work's project; a two-project case for them
  would repeat that wiring.
- **Broke each project in turn over breaking one.** A set that holds only
  the first served project's evaluator, or only the last, refuses the other
  project, so breaking the first catches both. Breaking the second as well
  catches a set whose gate admits the last project without asking its
  evaluator, which breaking the first alone misses.
- **Checked the refusal names the broken project and `trust_profile` over
  checking `ErrProjectNotReady` alone.** A set without the project's
  evaluator also refuses with `ErrProjectNotReady` ("evaluates readiness
  only for"), so the weaker check would pass a missing evaluator.
- **Approved both runs before requesting either stage.** The engine starts
  a stage on the reconcile after its discuss decision, and approving a run
  reconciles. Approving the second project's run after the first's discuss
  decision started the first stage before the break.
- **Moved the composition #3797's fixture builds into one constructor both
  tests use over a second copy.** `composeWiredDaemon` builds the attention
  service, the composition, the engine, and the paired device. The one-
  project test's assertions and inputs are unchanged.

## Lines No Test Reaches

The composed wiring note's list stands. In particular, `composeClaudeDriver`
still assigns `composition.readiness` only for an unattended composition,
which needs a container runtime, an agent tree, the App authority, and
GitHub; this test installs the set by hand, so dropping that assignment
fails nothing. The live run of #3216 or review covers it.

**Revisit when** `composeClaudeDriver` becomes testable without those
services: the test should then reach the real assignment.

## Refute-First Findings

Independent checks tried to prove the change wrong.

- **Disproved: the test passes whatever `composeProjectReadiness` does.**
  Each mutation, applied alone, failed the test: the set holds only the
  first project's evaluator; only the last's; one evaluator for the first
  project appended once per served project; the set's gate always refuses;
  it always admits; it admits the last project without asking.
- **Disproved: moving the fixture weakened #3797's test.** Under the
  always-admit and always-refuse mutations, the one-project test failed with
  the same messages on the old and new fixture.
- **Disproved: the test relies on timing.** It starts no goroutine of its
  own and passed five runs under the race detector.
- **Allowed: the break never needs a stored record.** `trust_profile` is a
  store-local check that the gate recomputes on every call, so the test
  passes with the evaluators' refresh made a no-op, and it doesn't show each
  evaluator storing its own remote results. The contract asks for one
  broken project; the gate's choice of evaluator by project is what the
  mutations above pin.
