# Pin the Composed Wiring Without Running Start

Unit #3797 pins with tests that the composed daemon applies the project
readiness gate at each way work starts, and hands a new tip to image upkeep.
The tests are Tier A, because they check refusals of that gate. They are the
reason its moving-tip and readiness steps can leave #3208's live run
(`2026-11-28-1153-proof-step-classification.md`). The owner handed the unit
over with an implementation plan; the agent made the choices below.

## Decisions

- **Moved the gate from `ProductionEngine` into an engine constructor over
  leaving it an option field.** `ComposeClaudeWorkflow` set the field and
  built the engine inline, after `composeClaudeDriver`, which needs a
  container runtime, an agent tree, the App authority, and GitHub. No test
  could reach either line. `newClaudeEngine` takes the composition, adds its
  gate, and calls `engine.New`, so the line that was untestable is inside
  the function a test calls. Behavior is unchanged: the engine reads the
  gate only after every option has applied.
- **Composed the parts with the functions `Start` calls over running
  `Start`.** The tests call `newAttentionService`, `newClaudeEngine`,
  `composeImageUpkeeps`, `servedLoops`, and `ComposeClaudeLoops` over a
  hand-built `ClaudeComposition`. Fakes stand in only for the stage driver,
  the image builder and its room, and the GitHub reads.
- **Asserted once per wiring over once per re-entry kind.** The reconciler's
  four re-entries read one `readinessGate` field, and the engine's re-entry
  reads the engine's gate. An assertion per kind would repeat the same
  wiring (`daemon/README.md`, Test shapes not to write).
- **Ran the upkeep trigger's start pass at the old tip before observing the
  new one.** The start pass builds whatever tip it sees. Without that order
  it would build the new tip itself, and a dropped `upkeepTipAdvance` would
  fail nothing.

## Lines No Test Reaches

The tests stand in for these lines, so dropping any of them fails nothing.
Review and the live run cover them.

- **The route inputs:** `Start` copies `late.ProjectReadinessGate` into the
  control route inputs (`start.go:622`). It also starts the loops.
- **The late binding:** `ComposeClaudeWorkflow` assigns `late.ClaudeWiring`.
  Without it the gate that client submission and the control routes read
  allows everything.
- **The constructor's call site:** `ComposeClaudeWorkflow` calls
  `newClaudeEngine`. A direct `engine.New` there would compile and drop the
  gate.
- **The readiness set:** `composeClaudeDriver` builds
  `composition.readiness`, only for an unattended composition.

The first was known when the unit was planned; the fresh-context review
found the other three.

**Revisit when** a unit moves S1, S2, or S3 out of #3208's live run: it should
weigh all four lines, not only the first.

## Refute-First Findings

Independent checks and a fresh-context review tried to prove the change
wrong.

- **Disproved: the moved gate changes the engine.** No other option reads
  the gate, the engine copies it only after the options apply, and nothing
  but the Claude composition set the removed field.
- **Disproved: an assertion passes whatever the wiring does.** Each of the
  contract's six mutations, alone, failed its test. A gate that always
  refuses also fails the readiness test, so the accepting half holds too.
- **Disproved: the upkeep test relies on timing.** The trigger blocks only on
  bubble channels, and the review ran it 40 times under the race detector
  with one and four processors.
- **Confirmed, fixed: the test comments claimed more than they pin.** They
  said each assertion fails alone, but client submission and the control
  routes share the late-bound gate and fail together. They also named none
  of the lines above.
- **Confirmed, fixed: the socket test migrated its store from empty.** That
  is a shape new tests avoid; it opens the template store instead.
- **Allowed: the three further unreached lines.** The contract rules out
  running `Start` or `composeClaudeDriver`, so this note and the test file
  list them.
