# Keep Five Builds That Exercise Different Upgrades

The owner authorized pruning repeated captures from the stored-state
corpus. Keep all three scenarios from each of five builds. The oldest
two exercise histories starting at version 1. The other three start at
the squashed baseline, version 120.

| Schema | What the build preserves |
| --- | --- |
| 134 | Early runs and attention items without `review_guide_notice` |
| 142 | Attention items with that field but without `required_check` |
| 156 | Attention items with `required_check` but without `host_loss_binding` |
| 160 | Enrollment generations with a nullable digest before host binding |
| 180 | The pre-strike database used directly by the janitor upgrade test |

For each scenario, the five builds cover the populated table definitions,
row and JSON shapes, and scenario and artifact formats observed in all 28.
That comparison ignores changing identifiers and many scalar values. It
cannot establish that every intermediate version behaves identically.
Keep focused migration tests for value-dependent conversions.

The profile recovery test changes the stored trust profile and requires
reapproval. All 28 pending publications carried byte-identical profile
bodies. Each retained build still exercises that refusal and recovery.
The earlier captures remain available in Git if a new failure needs one.
