// Package observedb is the whole of the follow path's access to the daemon's
// database: open it, read one run's bounded supervision snapshot, close it.
// Nothing else is exported, so the follow view cannot reach the store's write,
// checkpoint, restore, or backup-file surfaces even though this package
// imports the store to build on them.
//
// The package's proof is that it is small enough to read whole and exports
// only the openers, bounded reads, and close. An import allowlist limits which
// packages a caller names, not which methods it calls, so containment has to
// stop at a surface small enough to check by eye. This package is that
// surface, and internal/observe/containment_test.go says so rather than
// claiming its allowlist is complete.
package observedb
