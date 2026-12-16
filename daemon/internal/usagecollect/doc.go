// Package usagecollect schedules usage collection and refreshes each usage
// pool's observation record (plan §10, usage collection rules). It decides
// when to call the pool's runnerio.UsageCollector and what of its result enters
// the record.
//
// Collection is observe-only: it calls the pool's collector (never another
// enrollment) and writes only the observation record. It never redeems a reset
// credit, refreshes a token, or writes an auth store. containment_test.go pins
// this import boundary.
//
// Collection details reach every paired client and can carry external text
// such as an agent-written window name, so overlong details are truncated on
// rune boundaries, keeping the head and a longer tail because wrapped errors
// put their cause last. This mirrors exec.TruncateFailureSummary locally
// because containment_test.go forbids importing internal/exec.
//
// Backoff and reset timers live in memory; a restart clears backoff and rearms
// timers from stored records. The daemon sets RefreshAge to twice the doctor
// interval, marking a reading stale after one missed scheduled pass. Records
// are stamped inside their write transaction so an earlier commit never holds
// a later timestamp. Call CollectorReassigned only after a recorded
// reassignment commits, or a collection started earlier would read the old
// collector.
//
// With Config.Periodic set, Start also checks every Codex pool at once and on
// each PeriodicInterval tick, and reads a pool whose readings are due by
// PeriodicReadAge, reset, or RefreshAge. A periodic read joins one in flight
// without asking for another, and rechecks the pool when it starts, so a scan
// taken before another read finished asks nothing. A read that leaves the pool
// due, such as an empty answer, holds the next periodic read for
// PeriodicReadAge, and an unsupported answer holds it for the run; both are
// kept in memory per collector and generation, and reassignment or restart
// clears them. An operator refresh joins a Codex read in flight and reruns
// only when that read is discarded; for other collectors it still reruns.
//
// Apart from CollectorReassigned, which clears backoff, CaptureArrived is the
// only trigger that starts a collection during backoff, and it alone reruns
// after a collection that fails into backoff. Backoff spares a provider
// repeated calls, whereas a collector answering from memory costs the provider
// nothing and backoff built while memory was empty after restart would
// otherwise delay the first capture for hours. Never feed a provider-calling
// collector from CaptureArrived.
package usagecollect
