# Remove the Store's 0062 Scaffolding

## Bottom Line

Removed the last of the 0062 data migration's scaffolding from
`daemon/internal/store/` (#4205): the `ReadTx.beforeTasks` flag with its
three branches in `entities.go`, and the one-line
`validateReadyItemPRBindingAgainst` wrapper in `ready_resource.go`. The
migration that used both, `migration_ready_return_action.go`, left with the
`0120_baseline.sql` squash, so neither had a caller that could change what
the store does. Behavior is unchanged for every database the daemon opens.

## Tier A by Path

Classified as Tier A over Tier B because `internal/store/entities.go` is on
the Tier A Paths list and this change edits its Go code, not only its
comments, so `freeside-comment-proof` can't move it to Tier B. Deleting dead
code grants nothing new, but the classification is by path, and the run
reconstruction gate in `scanRunSnapshot` (`gateRunTask`) is a Tier A read.
The unit therefore kept the refute-first pass, one fresh-context pre-push
review, and this note.

## Refute-First Outcome

Each claim that the change could alter behavior, and the check that
settled it:

- **A `ReadTx` might carry `beforeTasks == true`.** Disproved. At the base
  commit, `git grep beforeTasks` finds the field's declaration and three
  reads, and no write. Every `ReadTx` literal (`Store.Read`,
  `local_backup.go`, and the internal tests) names other fields only. With
  the field deleted the package still compiles, which a write anywhere,
  including a test, would prevent. So every `ReadTx` had the zero value
  `false`.
- **The simplified branches might differ from the old ones.** Disproved by
  substitution. With `beforeTasks` fixed at `false`,
  `(!false && run.TaskID == "")` is `run.TaskID == ""`, `if !false { gate }`
  is `gate`, and `if false { rewrite query }` never runs. The new code is
  that substitution and nothing else, so `scanRunSnapshot` still rejects a
  run with no task and still runs `gateRunTask`, and `GetRunSnapshot`
  selects `task_id` as it always did.
- **Inlining the wrapper might change the ready gate.** Disproved. The
  wrapper's only caller was `validateReadyItemPRBinding`, and the inlined
  call passes the same item, binding, and `AttentionReadyForFinalReview`
  kind, as `validateHeldItemPRBinding` already does for its kind.
- **Tests:** the store package suites pass with the change, including
  `TestGetRejectsInconsistentRow`,
  `TestTaskReconstructionRejectsCoherentRunRetarget`,
  `TestReadyItemBindingRegatesEveryResourceCoordinate`, and
  `TestReadyItemPRBindingAnchorsToReadyItem`.

A generated-input comparison of old and new implementations was not run:
the only input that separates them is a `ReadTx` with `beforeTasks` set,
which the compile check shows no code could build.

## Scope Kept

- Left `devlog/2026-10-06-1740-review-validation-reuse.md`, which mentions
  `beforeTasks`, unchanged: notes are frozen once their PR merges
  (`devlog/README.md`), and this note records the removal.
- Left other retired migrations' absent-table fallbacks to #4206.
