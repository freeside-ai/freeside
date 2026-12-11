// Package daemonlock owns the process-lifetime database lock and the
// operator-held production acceptance rig lease.
//
// The database lock is an flock on a file beside the database, so the kernel
// releases it when the daemon's process exits or dies; it is not a PID-file
// lease.
//
// The rig's authority log in the state root's lock file is append-only, and
// each record after the acquisition record signs the byte offset where its
// line starts. A reader verifies only the acquisition record and the last two
// records, from fixed-size windows at each end of the file: a copied older
// record sits at a different offset than the one it was signed for, so the
// offset check refuses a replay that the whole-log sequence check used to
// catch. Earlier records stopped being authority when a later record was
// appended and are not re-read. A log whose last record, or whose
// second-to-last record after the acquisition record, carries no offset was
// written at least in part before offsets existed, and is verified whole.
package daemonlock
