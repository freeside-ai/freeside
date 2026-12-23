# Remove the Unused Not-Applicable Check Constructor

Removed `domain.NewNotApplicableCheckState` over keeping it for symmetry with
the other `CheckState` constructors, because neither production code nor any
test called it (#2288).

- **The field stays.** `CheckState.NotApplicable` and its `not_applicable`
  JSON key are unchanged, because validation and readiness evaluation still
  read the field and the evaluation-set digest encodes it. No serialized
  shape changes.
- **`NewNonPassingCheckState` stays.** Only tests call it, but they do use it,
  so it was left out of this change.

Revisit when code needs to build a not-applicable check state: add the
constructor back together with its first caller.
