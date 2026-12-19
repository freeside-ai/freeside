// Package reviewstore keeps a review's request and outcome in the daemon's
// store, behind the reviewjournal.Journal port. It checks each record's body
// digest, shape, and invocation on every read. It depends on no runner: the
// cordon's reviews use it directly, and wardstore builds the ward's larger
// journal on top of it.
package reviewstore
