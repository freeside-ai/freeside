# Pinning That Composed Upkeep and Proof Passes Wait for Memory

Work unit: #3785, assigned by the owner on 2026-11-29. It closes the gap
`devlog/2026-11-28-1153-proof-step-classification.md` found in #3208's memory
step: no test read the wait the daemon composes for a follower's proof pass,
or the memory it composes for image upkeep.

## Decision

**Chose one package-private function, `followerProve`, as the only change to
non-test code.** It holds the `true` that makes a follower or scheduled proof
pass wait, and a test calls it. The upkeep half needed no change:
`newProjectImageRebuild` and `composeImageUpkeeps` already compose in a test.

The unit is Tier A by path only, because `claude_driver.go` is on the list.
The function reads no credential, sends no token, and grants nothing.

Options turned down for the seam:

- **A named constant and a test of its value.** It would pin the constant,
  not that a pass composed with it waits.
- **A wait argument on `followerConfig.Prove`.** Every caller in the follower
  would then choose, so the fact moves to more places instead of one.
- **Composing `composeClaudeDriver` in a test.** It needs the real publish
  transport, App authority, and ward backend.

## What the Tests Leave Unpinned

Two facts are read in the code, as #3785's non-goals say:

- `runClaudeConformance` passes its `wait` argument to the work runner
  unchanged. The proof-pass test puts a stand-in where that function sits.
- `composeClaudeDriver` gives the follower `followerProve(proveImage)`.

The upkeep test puts stand-ins where the tip read and the fetch, which need
the publish transport, and the builder and the recipe room, which need the
container runtime, sit. Its builder builds no agent base, so the memory wait
of an agent base build, through the same rebuild, isn't driven. It calls the
same loop and upkeep constructors a start calls, but not
`ComposeClaudeWorkflow`, so that the start hands them one `DaemonMemory` is
read in the code too.

## Refute-First Findings

- **"The new function changes what the follower passes": disproved.** The old
  closure and `followerProve` agreed on the context, image, wait value, and
  returned error over 200,000 generated calls.
- **"The proof-pass test passes whatever the wait value": disproved.** With
  `false`, the scheduled pass returns while the budget is full and the test
  fails.
- **"The upkeep test passes with no memory composed": disproved.** With
  `Memory` dropped in `newProjectImageRebuild`, the pass builds while the
  budget is full and the test fails.
- **"A reservation that is never released goes unnoticed": confirmed in the
  planned assertion, fixed.** `DaemonMemory.ListLeft` leaves out reservations
  this process holds, so it would list none for one the work never released.
  Both tests read the store's open daemon reservations instead.
- **"Only the builder and the recipe room are stand-ins": confirmed false by
  the fresh-context review, fixed.** The paragraph above now names all four.
- **"The start pass moved too": disproved by reading.** Its closure still
  passes `false`, and that line is untouched.

Revisit when a test can compose `composeClaudeDriver` without the real
publish transport and ward backend: it could pin both facts above.
