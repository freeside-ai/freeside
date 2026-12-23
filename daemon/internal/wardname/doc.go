// Package wardname is the one definition of the runtime object names ward
// creates: the name prefixes, the run-ID shapes, and the role suffixes each
// shape may carry.
//
// Ward builds its names from the constants here, and a ward test fails when
// ward can produce a name RigShapes doesn't admit, or RigShapes admits a role
// no ward enumerator produces. No daemon command acts on these names any more:
// the rig cleanup and stale recovery that did were removed with the rig lease.
//
// Outside this definition on purpose: the enrollment credential observer
// (freeside-enroll-credential-), which never bound to the rig; the audit
// marker, a path inside a container; and host temporary directories. The
// shapes record the run IDs their producers mint (exec/claude.RunIDFor, the
// conformance driver, and the review gate) but don't bind those producers.
package wardname
