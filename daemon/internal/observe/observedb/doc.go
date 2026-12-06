// Package observedb is the whole of the follow path's access to the daemon's
// database: open it, read one run's bounded supervision snapshot, close it.
// Nothing else is exported, so the follow view cannot reach the store's write,
// checkpoint, restore, or backup-file surfaces even though this package
// imports the store to build on them.
//
// Its own proof is not another assertion: it is that this file is short
// enough to read in full and exports only the openers, bounded reads, and close. An import
// allowlist bounds which packages a caller can name, never which methods of
// a permitted package it calls, so the regress has to stop at a surface
// small enough to check by eye. This is that surface, and
// internal/observe/containment_test.go says so rather than claiming its
// allowlist is total.
package observedb
