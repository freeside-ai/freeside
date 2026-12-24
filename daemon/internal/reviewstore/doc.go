// Package reviewstore keeps a review's request and outcome in the daemon's
// store, behind the reviewjournal.Journal port. It checks each record's body
// digest, shape, and invocation on every read. It depends on no runner.
package reviewstore
