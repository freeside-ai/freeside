// Package inference owns daemon-side model calls at explicit judgment sites.
// Unlike execution drivers, a Driver runs one structured completion with no
// tool, workspace, or ward capability.
//
// Drivers must stop provider work and return when their context is canceled;
// Client also bounds a non-conforming driver to at most one orphaned call per
// site. A driver may classify a failure by returning a *DriverFailure (direct
// or wrapped), which Client keeps only if its cause is in
// AllDriverFailureCauses. Any other error becomes a plain driver failure, and
// Client also classifies deadlines from its own context.
//
// A Site's Instruction is daemon-owned and not refinable (unlike the role
// prompt), and drivers refuse a site without one. Bump OutputContract whenever
// ValidateOutput accepts or rejects something new so the site digest tracks
// what it admits, and bump codeOwnedRolePromptVersion whenever a code-owned
// role prompt body changes (task lines naming the old version stop resolving
// until the new one is adopted). Each role call records a Freeside effort
// level, leaving the role unbound if the effort names none. Because a role's
// sites differ only in deadline, checkRoleSites takes the first site's failure
// as the role's result. RoleSource implementations read RoleCall.LaunchProof
// from the deployment record and never build it from Adapter.
//
// Call slots are granted in arrival order per pool and site: raising a pool
// call limit admits waiting calls only when a call arrives or finishes, and a
// slot granted just as a waiter's context ends passes to the next waiter rather
// than being lost. Limits are cumulative maxima within one window: a zero
// AttentionItems limit disables the attention sink because the first
// reservation already exceeds it, while calls, compute units, and starvation
// must be positive.
//
// HealthReporter implementations see repeated reports and must keep them
// idempotent; no HealthReporter method can fail a call.
//
// Site and output contracts isolate advisory and untrusted output, set input
// sensitivity, and define caller fallbacks:
//
//   - AdvisoryWriter exposes append and prune only so advisory output cannot
//     be read back into a policy-affecting call.
//   - AdjudicationDissent has a closed shape so conversational text cannot
//     reach the adjudicator as routing authority; the adjudicator and drift
//     auditor send diff_metrics at operational sensitivity because it holds
//     only counts and commit ids, never repository text.
//   - Publication-author explain and propose sites are advisory: their output
//     never feeds trust computation or publish_eligible, and never supplies a
//     Closes or Refs line, CI-skip marker, or commit trailer.
//   - An unavailable answer triggers a caller fallback, not a surfaced error.
//     With no duplicate-search answer, the caller proposes no filing; with no
//     follow-up filing author answer, the caller composes the filing as it did
//     before the author existed. FollowUpFilingDraft text is untrusted: the
//     caller screens every field, and only the label of the draft's kind
//     reaches the target repository.
//
// TaskJudgments keeps a private record per call a task's run made, so a task
// Stop confirms only after every one of them joined and its process is proved
// gone.
package inference
