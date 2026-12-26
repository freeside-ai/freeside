// Package reviewstore keeps a review's request and outcome in the daemon's
// store, behind the reviewjournal.Journal port. It checks each record's body
// digest, shape, and invocation on every read. It depends on no runner.
//
// Handover format: JournalFormatName ("freeside.review.journal", currently
// write 1, read 1 to 1) covers the two JSON payloads persisted for an in-flight
// cordoned review, exec.ReviewRequest and reviewjournal.CodexReviewSourceOutcome.
// Both payloads are strictly decoded without changing the stored JSON on disk;
// any incompatible change to either shape must bump the version constants and
// update the golden fixtures in testdata/.
package reviewstore
