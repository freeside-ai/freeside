// Package reviewjournal holds what a review run leaves behind and how the
// daemon reads it: the prompt a reviewer gets, the output it returns, the
// outcome the journal keeps, and the checks that run each time that outcome
// is read. It starts no process and knows no container, so a review that
// runs in Ward, in a cordon, or on a named host is read the same way.
//
// # Untrusted output
//
// A reviewer's result and events bytes are agent output. NormalizeCollection
// is the one way they become findings. A run that exited nonzero, or a Codex
// run whose last turn failed or never completed, is a failure; a Codex
// transcript with no turn events isn't one by itself. The findings document
// is decoded strictly, and a malformed one is a failure too, never a clean
// review. The size limits live here, but whoever reads the bytes applies
// them; validating an outcome refuses a kept collection over either limit.
//
// # Evidence
//
// An outcome carries two digests. CollectionEvidence covers the bytes the
// reviewer returned, and the result's CompletionEvidence covers the findings
// read from them. Both are recomputed before an outcome is returned to the
// engine or served to a client. They catch a collection, a result, and a
// provider that don't belong together; they aren't a defense against someone
// who can write the daemon's database.
//
// # Readings
//
// A ReviewReading is the half of a review provider that interprets a
// finished run: where the findings document sits, what a failed run says,
// what it used, and the version strings its evidence is bound to. A
// RoutedReview adds what a configuration digest covers.
// The Codex names on shared records (CodexReviewCollection and its kind)
// predate the other providers and cover all of them.
//
// # Files
//
// Layout, by concept:
//
//   - schema.go the JSON schema a reviewer's findings document must match
//   - prompt.go the review prompt: the daemon's rules, the request, and the
//     operator input listing, within a byte budget
//   - instructions.go rebuilding a review's instructions from the digests its
//     admission recorded
//   - model_configuration.go which model names and reasoning efforts a review
//     may run
//   - collection.go the bytes a finished review returned, and the part kept
//   - normalize.go turning a collection into a result, and the strict decode
//     of its findings document
//   - terminal_failure.go classifying a run that ended in failure
//   - outcome.go the persisted outcome, its validation, and its evidence
//   - journal.go Journal, the store a review source writes through, and the
//     errors it reports
//   - review_reading.go the ReviewReading interface and the Codex reading
//   - claude_review_reading.go the Claude reading
//   - antigravity_review_reading.go the Antigravity reading: the one result
//     line its findings come from
//   - codex_review_usage.go usage measurements from a Codex transcript
//   - cordoned_review.go the prompt, parsing, usage, and evidence checks by
//     provider, for a review that ran outside Ward
//   - routed_review.go which review provider answers for each harness
//   - review_configuration.go the digest a review's approval names: its image
//     settings, model, credential, and command template
//   - review_command.go the container command that template hashes. No
//     container runs it, but it stays an input, so the digests that approvals
//     already name stay the same
//   - review_evidence.go decoding a kept review for the read-only client
//     API, and withholding output that matches a credential pattern:
//     ServableCollection for the kept bytes, and ServableText for a failure
//     message or finding text, which it replaces whole with one fixed
//     sentence that names no rule
package reviewjournal
