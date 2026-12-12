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
// Apart from CollectorReassigned, which clears backoff, CaptureArrived is the
// only trigger that starts a collection during backoff, and it alone reruns
// after a collection that fails into backoff. Backoff spares a provider
// repeated calls, whereas a collector answering from memory costs the provider
// nothing and backoff built while memory was empty after restart would
// otherwise delay the first capture for hours. Never feed a provider-calling
// collector from CaptureArrived.
package usagecollect
