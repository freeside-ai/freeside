// Package publicationrecord owns the durable, store-independent publication
// intent and outcome contracts. Both the publisher and data migrations decode
// through this package so historical rows cannot acquire authority under a
// weaker reconstruction rule.
//
// A SuccessorTarget names the exact predecessor resource an authenticated
// successor may update; it never authorizes ordinary branch creation. Callers
// bound a body's size before they pass it to ContainsVerificationHeading.
package publicationrecord
