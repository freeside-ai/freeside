# Count a Shared Launch in the Newest Affected Cohort

For #5075, each PR stays in the cohort of its first presentation or
other qualifying event. A single human action can span cohorts. Charge
that action once to the newest cohort it touches. If a trial batch
starts for one new PR and one baseline carryover, the baseline may
already be frozen. Charging the launch to the oldest PR would then
lose it from both windows. Charging each PR would double it.

Report late actions solely on carryovers separately for reconciliation.
They add no presentations to the new cohort. Revisit this rule if the
trial moves from independent window replays to a single shared ledger
with retrospective attribution.
