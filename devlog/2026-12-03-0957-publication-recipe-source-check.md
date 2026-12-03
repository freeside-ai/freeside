# Publication Lane's Recipe-Source Check Moves to `engine.New`

Decision scope: #3973. Context: #3209 (commit `d010d1e82`), which made each
task's recipe set its own project's recipe plus the operator's set, and the
Stage 1 proof #3208, where the installed `prod` daemon stayed driverless.

## Decision

**Chose to check, in `engine.New`, that an active publication lane has some
source of recipe approval (a non-empty operator set or a project authority
source), over adding stored project recipes to the operator set,** because
the operator set is shared by every task: a stored recipe there would let a
task pass on another project's recipe, the hole #3209 closed.

The old check refused an empty operator set inside
`newProductionPublicationWorkflow`, which runs from the
`WithProductionPublication` option before `engine.New` wires the project
authority source. It could not see that each task's project supplies the
recipe, so the installed daemon, whose LaunchAgent passes no recipe flag,
always failed with `approved recipe set is empty`.

## What Still Holds

- **Fail closed without a source.** An unattended, non-hold-only lane with
  an empty operator set and no project authority source still fails
  `engine.New` with the same message, since its recipe set would approve
  nothing.
- **Per-task gating is unchanged.** The new check only asks whether a source
  exists. Each recipe gate still reads the run's own project's recipe
  through `recipes`, so a project that approves no recipe holds its task
  with a card, and another project's approval never counts.
- **A source that names no recipe starts and holds.** The check asks
  whether a source exists, not whether it can approve anything. An
  unattended start composed from flags that names no project and passes no
  `-approved-recipe` installs a fixed authority with an empty recipe, so
  it now starts and holds every task at its recipe gate instead of failing
  at startup. A fresh-context review raised this; it fails closed, and the
  contract accepts the same outcome for a project that approves no recipe,
  so a louder startup refusal for that composition is left to a follow-up.
- **Operator-set call sites stay.** Each remaining caller that passes the
  operator set builds a daemon artifact with no verification recipe or an
  attention item with no evidence snapshot, so an empty set changes nothing
  there.

Revisit when a remaining operator-set caller starts carrying recipe-bound
evidence, which would need the task's set from `recipes` instead.
