// Package inference owns daemon-side model calls made at explicit judgment
// sites. It is separate from execution drivers: requests carry no tool,
// workspace, or ward capability.
//
// A Driver performs one structured completion without tools or a workspace.
// It must stop provider work and return when its context is canceled; Client
// also keeps a non-conforming driver from accumulating more than one orphaned
// call per site. A driver may name why a call failed by returning a
// *DriverFailure, directly or wrapped, and Client keeps that cause only when
// it is one of AllDriverFailureCauses. Any other error is a plain driver
// failure, and Client classifies a deadline from its own context too.
//
// A Site's Instruction is daemon-owned and not refinable, unlike the role
// prompt, and a driver refuses a site with none. Bump a site's OutputContract
// whenever its ValidateOutput accepts or refuses something new, so the site's
// digest moves with what it admits. Bump codeOwnedRolePromptVersion whenever
// a code-owned role prompt body changes; task lines that name the old version
// stop resolving until the new one is adopted.
//
// AdjudicationDissent has a closed shape so conversational text cannot reach
// the adjudicator as routing authority. The adjudicator and drift auditor
// send diff_metrics at operational sensitivity because it carries counts and
// commit ids only, never repository text.
//
// Call slots are granted in arrival order per pool and site. A raised pool
// call limit admits waiting calls only when the next call arrives or one
// ends. A place granted just as a waiter's context ends passes to the next
// waiter rather than being lost.
//
// AdvisoryWriter exposes append and prune only, so advisory output can never
// be read back into a later policy-affecting call. HealthReporter
// implementations see repeated reports and must keep them idempotent; no
// HealthReporter method can fail a call.
//
// A role call records its requested effort as a Freeside effort level; an
// effort that names none leaves the role unbound. A role's sites differ only
// in their deadline, so checkRoleSites takes the first site's failure as the
// role's result. RoleSource implementations read RoleCall.LaunchProof from
// the deployment's record and never build it from the Adapter.
//
// An unavailable answer is a fallback for the caller, not an error to
// surface. With no duplicate-search answer the caller proposes no filing.
// With no follow-up filing author answer the caller composes the filing as it
// did before the author existed. A FollowUpFilingDraft's text is untrusted:
// the caller screens each field, and only the label of the draft's kind
// reaches the target repository.
//
// The publication-author explain and propose sites are advisory. Their output
// never feeds trust computation or publish_eligible, and never supplies a
// Closes or Refs line, a CI-skip marker, or a commit trailer.
//
// Limits are cumulative maxima inside one window. A zero AttentionItems limit
// disables the attention sink, since the first reservation already exceeds
// it; calls, compute units, and starvation must be positive.
package inference
