// Package scheduler is the §5.16 durable scheduler: one component owns
// every durable deferred check — PR watches, deadlines, subject-bound
// polls — as fires over the closed domain.ScheduleKind union. It performs
// fire-time validation (operating-mode eligibility, expiry, activation
// state, subject existence, project binding, and resolved-policy authority)
// before constructing a trusted domain.ScheduleEvent. It coalesces missed
// fires to the latest nominal occurrence with a recorded gap, and commits
// each occurrence's consumption and its handler's durable outcome in one
// store transaction, so a crashed
// or failed consumption leaves the occurrence durably pending for
// redelivery.
//
// The scheduler owns cadence and delivery only. Handlers own meaning: what
// a fire does, and whether a stale event re-arms (a new generation with a
// corrected binding) or records proof the condition no longer applies.
// Firing never extends or preserves authority — an event carries identity
// and expectations, and every credential a handler needs comes from its own
// composition, never from the scheduler.
//
// The doctor, janitor, image upkeep, and agent base bump kinds are armed only
// from daemon-owned trusted configuration and carry no per-run authority. The
// daemon composition treats Run's error return as a durable in-process stop.
package scheduler
