// Package daemonlock owns the process-lifetime database lock.
//
// The database lock is an flock on a file beside the database, so the kernel
// releases it when the daemon's process exits or dies; it is not a PID-file
// lease.
package daemonlock
