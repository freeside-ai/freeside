# Keep Stored Fixtures for Distinct Upgrade Cases

A new migration number does not tell us whether the old daemon wrote
anything different in a parked run. Capturing all three scenarios for each
migration made every subsequent CI run replay them, even for an empty new
table. The owner asked to end that practice.

Keep the promise in plan §5.9 that each build reads earlier state. Use
focused tests for row conversions and retain real stopped daemons for
failures that depend on startup, history, or resuming work. Keep each
fixture tied to the build that produced the relevant state across rebases.
The schema baseline and the owner’s authority over pruning are unchanged.
