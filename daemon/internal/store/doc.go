// Package store is the daemon's durable storage layer: SQLite opened with the
// plan §5.2 pragmas (WAL, synchronous=FULL, foreign_keys=ON, configured
// busy_timeout), an embedded transactional migrations mechanism
// (daemon/migrations), the persisted form of the domain types, inbox/outbox
// tables with idempotency keys (§5.9), and the ServerState sync counters
// (§5.14). It is spine shared-contract territory; schema changes land only
// through kind:contract work units. Storage only: no sync endpoints and no
// engine live here.
//
// # Conventions
//
// These patterns are set here for every later lane to copy (recorded for
// spine review in the Wave 0 store devlog entry):
//
//   - Pragmas ride the DSN, never a db.Exec: with a database/sql pool every
//     pragma except journal_mode is per-connection, so only the driver's
//     _pragma= DSN parameters guarantee each new connection is configured.
//     Options.ExclusiveLocking adds locking_mode=EXCLUSIVE, which a
//     supervised daemon sets to hold its live file against every other
//     process. The driver applies DSN pragmas in lexicographic order, not
//     DSN order, so locking_mode may follow journal_mode; the lock holds
//     from Open either way.
//   - The existing domain entities persist as aggregate-root rows: identity
//     and join keys as real columns (so foreign keys actually enforce),
//     entity_version and as_of_revision for §5.14 sync, and the domain
//     type's canonical JSON as the body. Children stay embedded in their
//     root's body (a Run carries its Stages; a Conversation its Messages),
//     matching Phase 1 whole-snapshot sync. Extracting a field into a column
//     later is an ordinary migration (json_extract backfill), not an API
//     change. A new table doesn't copy this shape: it stores each fact once,
//     under the rule in daemon/README.md (Adding a Migration).
//   - Every write happens inside Write or WriteInternal. Write is for
//     client-visible transactions; its callback receives a WriteTx and it
//     increments ServerState.revision exactly once at commit. WriteInternal
//     is for bookkeeping invisible to clients (inbox intake, dispatch
//     status); its callback receives the narrower InternalTx, which carries
//     only the queue methods. Transactions that do not increment the revision
//     cannot mutate any state exposed through synchronization: the Put methods
//     live only on WriteTx, so they are unreachable from an InternalTx at
//     compile time. This is a store invariant, not a convention for future
//     callers. Read callbacks receive a ReadTx, which exposes no write methods
//     at all. The three tiers embed in order (ReadTx in InternalTx in
//     WriteTx), so each wider handle keeps every narrower capability, and
//     choosing Write is still the only path to a revision bump.
//   - The pool is a single connection: SQLite has one writer regardless, and
//     serializing in Go avoids SQLITE_BUSY under self-contention;
//     busy_timeout still guards cross-process access. Widening later (a
//     read pool) is internal to this package, with one recorded caveat: the
//     DSN's _txlock=immediate makes every transaction, Read included, take
//     the write lock at BEGIN, so a read pool must use a separate reader
//     configuration (deferred _txlock) rather than reuse this DSN.
//     The single connection is also what holds an exclusive lock for the
//     whole process: a second handle on the same file, even in the daemon,
//     fails busy under ExclusiveLocking but not in tests, which open in
//     normal mode. If the pool ever replaces its connection after a driver
//     error, the lock drops until the replacement opens, the same
//     cross-process exposure normal mode always has.
//   - Reads that must be consistent run inside Read; Puts validate before
//     writing and Gets validate after reading, so a corrupt row fails loudly
//     at the boundary instead of leaking an invalid value into the daemon.
//
// SQLite refuses VACUUM inside a transaction. VACUUM INTO takes the write
// lock itself and writes a consistent copy, so Checkpoint runs it on a bare
// connection.
//
// # Records and Reads
//
// An invocation's agent claims persist as a package-private record, not one
// of the contract shapes the goldens pin. Claims marshal through
// domain.AgentClaim's wire shape, which carries no publish_eligible field, so
// no decoded trust bit exists to honor.
//
// The adapter conformance log is append-only: it is the audit trail of every
// completed pass, so a repeated outcome is a real pass, not a conflict. The
// newest row per adapter digest is the current declaration, ordered by id,
// never by proved_at, because RFC3339Nano trims trailing zeros and sub-second
// instants misorder as text.
//
// Cause rows (freesided cause-counts) are advisory (Tier C) and grant
// nothing: a row that can't be decoded is skipped and reported, never a
// reason to fail the read.
//
// A Codex review's opaque record is vocabulary-free: ward owns and validates
// its JSON body, and the store owns the immutable bytes and transitions.
//
// Before migration 0118 (command receipts) or 0151 (operator messages) the
// table doesn't exist, so the command_id uniqueness check skips it.
//
// decodeComprehensionRows lives in comprehension.go because the
// advisory-segregation guard lets only that file name the observation-only
// comprehension reader.
//
// A disposition supersession's scope rule is separate from its loads because
// decision-time reads take the disposition from their own causal slice. The
// decision-time load checks scope and never follows the authority: a human
// authority names the diminishing-returns item of the record's own reversing
// round, and loading that item rebuilds its convergence state, which reads
// this record again, so following it would recurse through every reversing
// round. The authority is proven on write and on every public read.
//
// Every execution host write moves the server revision, so a caller that
// observes a host condition opens a Write only when the state it read differs
// from what it observed. Removing a host keeps its conformance records as
// history; a host named again gets a fresh id, so it never reads them as its
// own.
//
// An external review cycle read that is already reconstructing a successor or
// ready item gates only the authority, not the whole successor chain: a
// remediation successor's gate reads this round's adjudication, and gating the
// chain again would re-enter the successor being authenticated. The read that
// started the reconstruction decides what it trusts.
//
// An adjudication's concluding command is selected from authenticated command
// history, not inferred from item-version arithmetic, so later delivery-driven
// item-version advances can't detach a terminal decision from its cause. The
// omitted-finding evidence is authenticated from the first non-human revision,
// without reconstructing a human answer whose validation reads the same card;
// every successor preserves the finding batch, so revision 1 proves membership
// for every later one.
//
// RequireGenerationUnmarked, like RequireBackendConformant, is a
// precondition on what starts next, not part of a recorded admission's
// meaning: role resolution and the admitting transaction call it, and
// reconstruction doesn't, so a mark that lands after an admission was
// recorded stops the next admission without making recorded history
// unreadable.
//
// A daemon-internal write that doesn't bump the server revision is named
// Record, not Put: Put names a synchronized write.
//
// A label-intake occurrence's admission binding is minted, not accepted:
// admission derives the whole subject binding from the occurrence and the
// admitted proposal, and deriveIntakeAdmission is the one derivation both the
// mint and the read re-gate share, so a stored binding is authentic only when
// it byte-equals the re-derivation. The binding is compared as one value
// because a re-gate dimension by dimension kept missing one more dimension.
//
// An intake binding's policy artifact is named, not re-resolved, on read: its
// digest is pinned to the run's resolved policy, and its current availability
// is a start-time refusal, so an authentic occurrence whose artifact later
// disappears stays readable. Its project is re-resolved, because a projects
// row is undeletable and its repository id never changes. A durable failure to
// reconstruct it is authority corruption and holds the occurrence; a transient
// fault propagates without the hold so a consumer retries. A missing proposal
// item is an error, never "not open", so a freshness guard can't pass on a
// corrupt state. Reads that issue follow-up queries drain their keys first,
// so no read runs against an open cursor.
//
// CountActiveProjectRuns uses milestone-only terminality and can't
// authenticate accepted signet commands, so production intake keeps its own
// resolution-aware count. It is not the usage pool's limit on concurrent
// launches, which no run cap may reuse.
//
// # Kernel
//
// The persistence kernel supplies common mechanisms each entity picks from.
// Required lookups wrap a missing row in ErrNotFound; optional lookups report
// absence separately. Typed writes validate the proposed value, and
// aggregates whose domain defines transitions enforce old-to-new moves.
// Write-once records accept only byte-identical replays. Reconstruction
// re-validates decoded values and cross-checks extracted columns, and
// authority-bearing reads re-run current trust gates. Snapshot's
// EntityVersion and AsOfRevision are stamped by the store's own Puts, never
// by callers. A body binds as a string, because a []byte binds as BLOB and a
// STRICT TEXT column refuses it. A decoded type that canonicalizes legacy
// fields rewrites them losslessly before Validate. One scan function serves
// both a Get and a List, so a gate added to one path can't be missed on the
// other. putImmutableInserted reports a first insert so side effects that
// belong to the first write (observation milestones) aren't minted again by a
// replay, migration 0024's no-backfill rule.
//
// # Launch Waits
//
// A launch still pursued refreshes its wait each time its lane retries it,
// at most once every LaunchWaitRefresh. The production publication lane runs a
// run's tasks one after another, so the engine keeps alive the waits it may
// still pursue (KeepLaunchWaits) until no task of the lane runs. A wait whose
// latest refusal and keepalive are both older than the lease is dropped: it
// costs only its place in the order, never the budget. Wait times compare
// parsed, not as text, because RFC3339Nano trims trailing zeros. A stored
// reservation that doesn't validate fails the memory gate closed rather than
// counting a size no launch declared.
//
// # Lists
//
// List methods materialize whole collections: they run at local-daemon
// scale, and pagination is the sync surface's concern. A diagnostic row
// refused during reconstruction reports its own extracted ID and subject
// columns, which aren't trusted: a caller may use them only to say which row
// failed and route the failure, never as facts about the item. Command lists
// select bare ids and reconstruct each through GetCommand, so the extracted
// columns and backup binding stay part of the read. AcceptManualSubmission's
// callers create the specification run and command result in the same
// transaction.
//
// The memory budget is daemon configuration no client syncs, so recording it
// takes no revision; a launch it refuses records that on the run, which does.
// A launch leaves its wait when something other than its resource refused
// it, and rejoins at its task's place.
//
// A machine capacity hold's detail columns are all present or all absent.
// The operator feedback reads reconstruct command, input, and retry lineage;
// engine-specific publication task and blob checks stay at dispatch, and the
// post-publication retry parent never manufactures retry authority for a
// generic failed stage or a terminal export read as a failure.
//
// # Queues
//
// Inbox and outbox rows (§5.9) share one shape: Kind names the action or
// event and Payload is opaque to the store. An outbox row is pending at
// enqueue, dispatching once reserved before its provider handoff, and
// dispatched once handed off; the provider's own durable intent record is the
// effectively-once guard, and the dispatched mark only bounds rescans.
// Quarantined preserves an intent whose authority can no longer be
// reconstructed, out of the recovery scan but kept as evidence that a missing
// claim is damage, not permission. An inbox row is pending until its writer
// proves its outcome against the source (settled).
//
// # Internal Records
//
// Project authority bindings, project images, and project readiness records
// are daemon-internal, never synchronized, so they are written on InternalTx
// and don't bump the server revision. A readiness record is an observation,
// never a grant: it decodes with plain validation and the readiness gate
// decides what it means. The ready-share rows are an advisory (Tier C)
// projection of attention items: the read projects only the fields the
// report needs and skips and lists a row it can't decode, rather than
// decoding a whole item whose integrity checks would fail the read.
//
// # Review Records
//
// Completed review passes, review failures, finding dispositions, and review
// admissions are immutable, and every keyed or run-scoped read enumerates the
// whole table and reconstructs each row before it filters, so a corrupted
// copied key can't move a row out of every keyed read and make a history look
// complete by omission. A replay reconstructs the stored row before the byte
// comparison, so corruption in a copied column can't hide behind an unchanged
// body. review_retries is the exception: a mutable current-state aggregate a
// same-round transient retry overwrites, daemon-internal pacing that the
// engine re-derives, never a trust bit a reader acts on.
//
// A review configuration recovery read wraps every determinate rejection in
// domain.ErrReviewConfigRecoveryIneffective and propagates only operational
// failures (a driver error, a canceled context, a dead connection or
// transaction) for retry. Classification defaults to ineffective: a
// misclassified operational error costs one parked tick, while the inverse
// would error-loop the lane on a tampered row. Presence of a recovery row is
// authority-free; every consumer that advances a run re-gates the latest one.
//
// ReviewConvergencePolicy is the daemon-internal resolved policy the
// convergence controller reads, not a sync or persistence contract; a zero
// drift key means the key is unset and its rule off, so a policy that
// predates the key resolves as before. EvaluateReviewConvergence counts a
// new finding as material when the round's adjudication marks it so, or,
// for a historical round with no reconstructable adjudication, when it has no
// disposition or was fixed, so missing evidence keeps review running. A
// growth round needs metrics on both rounds over the same base; otherwise
// the two nets measure different comparisons and the round doesn't count.
//
// # Schedules and Holds
//
// Scheduler persistence (plan §5.16) is split by visibility: the schedules
// aggregate is synchronized state written on WriteTx with a revision bump,
// while the timer clock and the occurrence ledger are daemon-internal
// bookkeeping on InternalTx, so a recurring fire doesn't invalidate client
// caches. A run's current hold lives only in run_hold_observations, and the
// hold-span reads return it as the open span; a closed span is written once,
// when the hold ends, so a hold open before the span table existed is still
// recorded. The stored current hold is display state: one that can't make a
// valid span is skipped, and the clear or replacement still goes ahead.
//
// Shadow review passes live in their own tables: review_records and
// review_record_findings stay the only evidence for readiness, round
// derivation, adjudication, and remediation. A shadow worker's copied round
// and commits are observations, re-bound to the routed record on every read.
// The SQLite driver is pure Go, so the daemon stays one static binary and CI
// builds on both platforms without cgo.
//
// # Open and Options
//
// Open applies the §5.2 pragmas through the DSN because every pragma but
// journal_mode is per-connection state: a PRAGMA issued through the pool
// would configure one connection and leave the rest at the defaults. Writes
// take the write lock at BEGIN, turning upgrade deadlocks into busy_timeout
// waits, and the pool holds one connection, since SQLite has one writer
// anyway. busy_timeout has millisecond resolution, so a smaller timeout is
// refused rather than truncated to zero. The path rides a file: URI, so '%',
// '?', and '#' are escaped and every legal path opens exactly that file.
//
// The boundary policy in Options (approved recipes, admission floors,
// approved credential modes, waiver grant approvals, and trusted requirement
// sets) is copied at Open, so a caller mutating its maps afterwards can't
// change it under a live store, and each empty or missing entry approves
// nothing. Backup health is live evidence, not policy: it is queried at every
// admission write and reconstruction rather than snapshotted, so stale
// evidence closes the gate for recorded work too. The compiled effect
// registry is a deterministic recipe whose authority ships with the binary,
// and the compiled requirement set always wins its own digest, so
// configuration can't redefine it. RevisionChanged and ReadyItemCreated are
// process-local latency signals, never a source of truth: a consumer still
// reconciles from durable state.
//
// # Tasks
//
// A task's lifecycle facts live in task_lifecycle_facts, never in its body,
// and reconstruction corroborates each fact against the authoritative tables
// before WIP derivation trusts it, because a completion or an abandonment
// releases a WIP slot: a fact's run must be one of the task's runs, a
// started or completed fact's campaign must equal that run's persisted
// campaign exactly (NULL included), and a completion's binding must resolve
// to a recorded completion of the fact's own run. Migration 0072 collapsed
// each task's current campaign into one episode whose synthetic start is its
// newest launched run, so a completion paired with that start may come from
// an earlier run in the campaign, and a result predating every start is
// history. A label-intake release and an operator abandonment record the
// same fact kind under different source ids: a release leaves the card
// startable through RecordTaskStartAfterRelease and never binds a workflow
// closure, while an abandonment binds one and bars restarting the start it
// abandons. Task attachments are operator input, not evidence, so they live
// beside the task rather than among the artifacts.
//
// Task lines are append-only: a row is one line version and a change is the
// next version for its task and role. The chain check (versions from 1 with
// no gap, each naming its predecessor) catches a row edited in place and a
// missing first or middle version, but not a chain cut short at its end or
// rows rewritten together with their ids, since an id is an unkeyed hash of
// the row's own columns; a reader that acts on a line as the operator's
// choice also holds it against the command that set it (SetBy). Task triages
// are one Tier B row per task, written once; admission's anchor of a
// triage-sourced line is the Tier A gate that reads it. A workflow closure
// forbids advancement, not observation or resource release, and a confirmed
// Stop frees the task's reserved memory, verification rooms included.
//
// # Transactions
//
// Read takes SQLite's immediate write lock too, through the DSN's _txlock;
// splitting reader and writer connection settings waits for a read pool.
// ReadTx caches of authenticated authority (initial attempt authorities,
// review validation marks) live only for a Store.Read, so a write
// transaction always observes its own mutations. Backup health is evaluated
// once per transaction, so a list applies one consistent verdict to every
// row. Independent-review recipe authority is run-scoped (profile plus
// adoption), so it can't be an Open-time registry: a caller that re-derived
// it asserts each recipe through AuthorizeIndependentReviewRecipe, and the
// check-proof recipe gate fails closed for any recipe not asserted. Usage
// observations are readable only through ReadUsage, so they never reach
// admission or policy decisions. A new policy reaches every ordinary
// transaction kind through newReadTx.
//
// # Attention Lookups
//
// The attention lookup columns can fail open only by omission: a row whose
// column disagrees with its body is invisible to a WHERE clause on that
// column. The run- and task-scoped reads therefore compare the column view
// with the body view in SQL before selecting, mirroring encoding/json's
// lookup: the last case-insensitive member wins, repeated subject run_id
// occurrences count as ambiguous, and every body walk is json_valid-guarded
// so an unreadable unrelated row can't abort the query. Keep the run and
// task divergence SQL identical apart from the binding name.
//
// # Operating State
//
// Unattended operation transitions are an append-only audit log of operator
// stop and resume decisions; the latest row is the operating state, an empty
// log means never stopped, and a repeated state is a real decision. A
// transition's state is a decoded trust bit ("resumed" lifts a safety gate),
// so it is re-derived from the immutable command it names on write and read.
//
// The unattended operating-state gate is a recording-time precondition, not
// part of a record's meaning: reconstruction never re-runs it, so an operator
// stop leaves recorded history readable and stops only what happens next.
// A system_health item blocks unless its BlockingSupersession holds against
// the transaction's live policy, and unreadable backup health can't prove
// that, so the item still blocks. An update drain, unlike the operator stop,
// holds attended work too, since a restart would cut it short all the same;
// its rows hold work and grant nothing, so they carry no command binding.
//
// # Usage
//
// Usage pool occupancy is derived from the write-once execution and review
// records, so there is no counter to leak across a crash. Writes take
// SQLite's immediate lock, so the derived count and the admission insert
// serialize as one decision. A pre-start dispatch reservation or an accepted
// handoff counts against the pool, a synchronous driver refusal releases its
// reservation, and a replay excludes its own invocation. A step never raises
// an identity's concurrency: a characterized identity's pool takes the lower
// of each limit. Usage observations sit behind UsageReadTx, which doesn't
// embed ReadTx; only the render-only aggregates (BillableCostSoFar,
// InvocationUsage) cross into ordinary reads, through the transaction's own
// connection, since the store holds one connection. An unpriced selection
// binding records the literal unpricedRevision because the column is NOT
// NULL and non-empty.
//
// # Work Units
//
// Work-unit capture rows (declarations, PR bindings, merge and issue facts,
// completions, and rebase proofs) are not synchronized client state, so
// their writes sit on InternalTx. They are authority for later derivation,
// so writes are write-once or append-on-material-change, and reads re-derive
// each row from the records it describes and fail closed on anything the
// current vocabulary can't express. A completion is re-evaluated against the
// stored fact timelines, not only the latest facts, so a recorded completion
// stays readable after a later observation, such as an issue reopened after
// the merge. IsRowVerdict separates a row's fail-closed verdict from an
// infrastructure failure, so the start-up completion reconcile can skip one
// damaged row without starting on a transient error.
package store
