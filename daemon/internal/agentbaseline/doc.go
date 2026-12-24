// Package agentbaseline holds what the code knows about the two agents the
// daemon ran before agent selection (plan §5.4, "The baseline is honest"):
// the launch each ward stage hands a harness, the adapter fragments for the
// pinned Claude Code and Codex builds, and the baseline tree `freesided auth
// adopt` proposes. A tree may also select a Codex implementer through
// CodexImplementationAdapter, which shares the ChatGPT subscription route
// with the Codex reviewer; adoption never selects one. The same holds for the
// Antigravity adapters: AntigravityImplementationAdapter names the edit
// launch, apart from the read-only AntigravityReviewAdapter, so a review
// proof never covers a writer.
//
// The adapters' capability sets are declarations. The Claude stage contract
// suite in exec/claude observes the real harness before the daemon records
// its proved set. Codex review proof belongs to its admission cutover
// (#1980). Capabilities no launch control backs (auxiliary-inference control,
// exact resume) remain absent, so a launch needing one fails admission
// closed. Neither the Claude ward adapter nor the Codex review adapter
// declares auxiliary-inference control, so the review launch's forbidden
// policy stays uncovered until an adapter proves that control.
//
// ClaudeCallHarnessBuild is the Claude CLI build the judgment call launch was
// hand-audited on (devlog/2026-09-09-2145-subscription-judgments.md), not an
// image pin: a call runs the operator's host binary, which
// -judgment-claude-sha256 pins by content. The audit is evidence about the
// build it ran against, so the call adapters name that build and write out
// their sendable efforts; neither a ward image bump nor a change to the
// claude_code effort table moves a call adapter digest, and sending a new
// effort takes a new adapter and a new audit. The call adapter is in no
// conformance record: wardless admission proves it by the audit record that
// names its digest and build.
//
// Adapter build ids name the Freeside launch code each fragment describes;
// bump one when the launch changes what it honours. A superseded adapter
// (ClaudeCallAdapterV1, CodexReviewAdapterV1) stays defined after the
// baseline tree stops naming it, because a deployment that adopted it holds
// its digest in a committed tree, and the audit or conformance record for
// that digest is held to the definition.
//
// # Selection and Enrollment
//
//   - Every baseline launch passes an explicit model and effort, so a
//     selection naming the native-default model or harness_default is refused
//     rather than written as a line that runs on the pinned CLI's default,
//     which the operator can neither see in the tree nor pin.
//   - An escalated specifier shares the specifier's enrollment: escalation
//     changes the model and effort, never the credential.
//   - A second writer enrollment must be another identity's claude_code
//     enrollment on the first one's route, since one identity under both
//     would be one usage pool under two names.
//   - A judgment call shares the writer's enrollment, and its model is taken
//     as exact; the driver refuses an answer that reports another model.
package agentbaseline
