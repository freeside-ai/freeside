// Package usagecollect runs usage collection and refresh over each usage
// pool's observation record (plan §10, usage collection rules). It decides
// when the pool's one collector is asked and what of its answer reaches the
// record; the collector itself is a ward.UsageCollector.
//
// Collection only observes. It calls the collector, never another enrollment,
// and writes nothing but the observation record: it redeems no reset credit,
// refreshes no token, and writes no auth store. Its imports are held to that
// by containment_test.go.
//
// A collection detail can carry text from outside the daemon, such as a
// window name an agent wrote, and every paired client receives it, so it is
// bounded. An over-long detail keeps its head and a longer tail, because a
// wrapped error carries its cause last, and is cut on rune boundaries as
// exec.TruncateFailureSummary cuts a failure summary; the package may not
// import internal/exec (containment_test.go), so the cut is its own.
//
// Backoff and reset timers live in memory: a restart starts with no backoff
// and rearms the timers from the stored records. The daemon sets RefreshAge
// to twice the doctor interval, so a reading is stale once one scheduled pass
// is missed. Records are stamped inside their write transaction, so no writer
// that committed first holds a later instant. CollectorReassigned runs only
// after a recorded reassignment has committed, since a collection that
// started earlier would read the old collector.
//
// CaptureArrived alone starts a collection during backoff and reruns after a
// collection that fails into backoff: backoff spares a provider repeated
// requests, but a collector answering from memory costs the provider nothing,
// and the backoff an empty memory built after a restart would otherwise hold
// the first capture for hours. A collector that calls the provider must not
// be fed by this trigger.
package usagecollect
