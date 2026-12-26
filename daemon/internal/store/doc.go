// Package store is the daemon's durable storage layer. It opens SQLite with
// the plan §5.2 pragmas (WAL, synchronous=FULL, foreign_keys=ON, configured
// busy_timeout) and holds the embedded transactional migrations
// (daemon/migrations), persisted domain types, inbox and outbox tables with
// idempotency keys (§5.9), and ServerState sync counters (§5.14). Schema
// changes land only through kind:contract units. No sync endpoints and no
// engine live here.
//
// # Opening the Database
//
//   - Pure-Go driver: modernc.org/sqlite is pure Go, so the daemon stays one
//     static binary and CI builds on both platforms without cgo.
//   - DSN pragmas: pragmas ride _pragma= DSN parameters, never db.Exec,
//     because every pragma except journal_mode is per-connection and a PRAGMA
//     on the pool would leave replacement connections at SQLite's defaults.
//     Every connection also sets a 64 MiB page cache (cache_size=-65536) and
//     in-memory temp storage (temp_store=MEMORY).
//     Options.ExclusiveLocking adds locking_mode=EXCLUSIVE, which a supervised
//     daemon sets to hold its live file against every other process. The driver
//     applies _pragma parameters in lexicographic order rather than DSN order,
//     so locking_mode may follow journal_mode; the lock holds from Open either
//     way.
//   - Timeout and URI escaping: busy_timeout has millisecond resolution, so
//     Open refuses sub-millisecond timeouts rather than truncating them to
//     zero. The path rides a file: URI with '%', '?', and '#' escaped so every
//     legal path opens that exact file.
//   - Single-connection pool: SetMaxOpenConns(1) serializes access in Go to
//     avoid SQLITE_BUSY under self-contention while busy_timeout guards
//     cross-process access. That single connection also holds ExclusiveLocking
//     for the whole process: a second handle on the same file, even inside the
//     daemon, fails busy under ExclusiveLocking, though not in tests that open
//     in normal mode. If the pool replaces the connection after a driver error,
//     the lock drops until the replacement opens (the same cross-process window
//     normal mode always has).
//   - Immediate transactions: writable handles set _txlock=immediate, so every
//     transaction, Read included, takes SQLite's write lock at BEGIN. That
//     turns upgrade deadlocks into busy_timeout waits and lets derived counts
//     and admission inserts serialize as one decision. A future read pool must
//     use a separate reader DSN with deferred _txlock.
//   - Checkpoints: SQLite refuses VACUUM inside a transaction, so Checkpoint
//     runs VACUUM INTO on a bare connection. VACUUM INTO reads one snapshot of
//     the database, so the copy is consistent even under WAL while other
//     writers proceed.
//
// # Options and Live Evidence
//
// Open copies the boundary policy in Options (approved recipes, admission
// floors, approved credential modes, waiver grant approvals, and trusted
// requirement sets), so caller mutations afterwards can't alter a live store,
// and an empty or missing entry approves nothing. The compiled effect registry
// ships its authority with the binary, and the compiled requirement set always
// wins its own digest, so configuration can't redefine either.
//
// Backup health is live evidence, not Open-time policy: the store queries
// Options.BackupHealthSource live, once per transaction, at admission writes
// and reconstructions. Stale evidence closes the gate for recorded work too,
// and every row in a list sees one consistent verdict. RevisionChanged and
// ReadyItemCreated are process-local latency signals, never a source of truth;
// consumers still reconcile from durable state.
//
// # Transactions
//
// ReadTx embeds in InternalTx, which embeds in WriteTx, so each wider handle
// keeps narrower capabilities while compile-time types enforce revision rules:
//
//   - Write passes a WriteTx for client-visible changes and bumps
//     ServerState.Revision once at commit. All exported Put methods live only
//     on WriteTx, so InternalTx can't call a synchronized write at compile
//     time.
//   - WriteInternal passes an InternalTx for daemon-internal bookkeeping
//     (queues, scheduler clocks and occurrence ledgers, project bindings,
//     images, and readiness, memory budget, and work-unit capture rows) with
//     no revision bump. Exported InternalTx writes use Record or a domain
//     verb, never Put.
//   - Read passes a ReadTx with no write methods. Its authority caches
//     (initial attempt authorities, publication successor reads, and review
//     validation marks) live only for Store.Read, so writes always see their
//     own mutations.
//
// Ordinary transactions build their ReadTx through newReadTx, so a new store
// policy added there reaches all of them. Independent-review recipe authority
// is run-scoped (profile plus adoption), so callers that re-derive it assert
// each recipe through AuthorizeIndependentReviewRecipe; the check-proof gate
// fails closed for any unasserted recipe.
//
// Invocation usage observations sit behind ReadUsage and UsageReadTx, which
// does not embed ReadTx, keeping them out of admission and policy decisions.
// Only the render-only aggregates (BillableCostSoFar and InvocationUsage)
// cross into ordinary reads, using the transaction's own connection because
// the store holds one connection.
//
// # Rows, Reconstruction, and Lists
//
// Existing domain entities persist as aggregate-root rows: identity and join
// keys in real columns (for foreign-key enforcement), entity_version and
// as_of_revision for §5.14 sync, and canonical JSON in body, with children
// embedded (Runs carry stages; Conversations carry messages) to match
// whole-snapshot sync. Extracting a field into a column later is a
// json_extract backfill migration, not an API change. New tables store each
// fact once per daemon/README.md (Adding a Migration).
//
//   - Lookups and writes: required lookups wrap sql.ErrNoRows in ErrNotFound;
//     optional lookups report absence separately. Typed writes validate first,
//     Put stamps Snapshot.EntityVersion and Snapshot.AsOfRevision (never
//     callers), and aggregates with domain transitions enforce old-to-new
//     moves. Write-once records accept only byte-identical replays;
//     putImmutableInserted reports a first insert so first-write side effects
//     (such as observation milestones) aren't minted again on replay.
//   - SQLite text binding: JSON bodies bind as string because Go []byte binds
//     as BLOB, which a STRICT TEXT column refuses.
//   - Reconstruction: a decoded type that canonicalizes legacy fields rewrites
//     them losslessly before Validate; decoders re-validate decoded values and
//     re-run current trust gates on authority-bearing reads so corrupt rows
//     fail loudly at the boundary. Don't add a check that compares an extracted
//     column with the same fact in the row's own body: AGENTS.md (Assurance
//     Tiers) says which checks stay and when an existing one goes. One scan
//     function serves both Get and List so a gate added to one path can't be
//     missed on the other.
//   - Timestamp ordering: RFC3339Nano trims trailing fractional zeros, so
//     sub-second instants misorder as text. The adapter conformance log picks
//     its newest row by id, never proved_at, and launch wait times compare as
//     parsed time.Time values.
//   - Lists and diagnostics: List methods materialize whole collections at
//     local-daemon scale; pagination belongs to the sync surface. Command
//     lists select bare IDs and reconstruct each row through GetCommand so
//     column checks and backup bindings stay in the read. A refused diagnostic
//     row (AttentionItemRow) reports its extracted ID and subject columns only
//     to identify and route the failure; those columns are untrusted and must
//     never be treated as facts about the item.
//
// # Queues
//
// Inbox and outbox rows (§5.9) share one shape: Kind names the action or event
// and Payload is opaque to the store. Outbox rows move from pending at enqueue
// to dispatching once reserved before provider handoff, then to dispatched
// once handed off; the provider's durable intent record is the effectively-once
// guard, and dispatched only bounds rescans. Quarantined preserves an intent
// whose authority can no longer be reconstructed, out of recovery scans but
// kept as evidence that a missing claim is damage, not permission. Inbox rows
// stay pending until their writer proves the outcome against the source
// (settled).
//
// # Admission and Intake
//
// RequireGenerationUnmarked, like RequireBackendConformant, is a start-time
// precondition, not part of a recorded admission's meaning. Role resolution
// and admitting transactions call it while reconstruction doesn't, so a later
// mark stops future admissions without making recorded history unreadable.
//
// Label-intake admission bindings are minted, not accepted: admission derives
// the whole subject binding from the occurrence and admitted proposal through
// deriveIntakeAdmission, which read re-gating also calls. A stored binding is
// authentic only when it byte-equals the re-derivation as one value, so no
// dimension can drift unchecked.
//
// On read, an intake binding names its policy artifact rather than re-resolving
// it: the digest is pinned to the run's resolved policy and availability is a
// start-time check, so an authentic occurrence stays readable if its artifact
// later disappears. Its project is re-resolved because projects rows are
// undeletable and repository IDs never change. A durable reconstruction
// failure is authority corruption and holds the occurrence; a transient fault
// propagates without holding so a consumer retries. A missing proposal item is
// an error, never "not open", so a freshness guard can't pass on corrupt
// state. Reads that issue follow-up queries drain their keys first so no read
// runs against an open cursor.
//
// CountActiveProjectRuns uses milestone-only terminality and can't
// authenticate accepted signet commands, so production intake keeps its own
// resolution-aware count, separate from the usage pool's concurrent-launch
// limit (which no run cap may reuse). Agent claims persist as a
// package-private record (not a golden-pinned contract shape) using
// domain.AgentClaim's wire shape, which has no publish_eligible field and
// therefore no decoded trust bit to honor.
//
// The adapter conformance log is append-only (repeated outcomes are real
// passes, not conflicts). A build's record is every row that carries its
// adapter digest, and the current declaration per adapter digest, runner
// class, and launch stage is the newest row by id, never proved_at (see
// Timestamp ordering above), so a warded pass and a cordoned pass never
// replace each other and neither do two cordoned launches. Every
// execution-host write bumps ServerState.Revision, so callers observing a host
// condition open Write only when observed state differs from stored state.
// Removing a host keeps its conformance records as history; re-adding a host
// by name assigns a fresh ID so it never inherits old history.
//
// # Launch Waits and Memory
//
// A launch still pursued refreshes its wait on retry at most once every
// LaunchWaitRefresh, and the engine keeps live waits alive (KeepLaunchWaits)
// across sequential tasks in the production publication lane until no task
// runs. Wait timestamps compare parsed rather than as text (see Timestamp
// ordering above). A stored reservation that fails validation fails the memory
// gate closed rather than counting an undeclared size. A launch leaves its
// wait when refused for something other than its resource, and rejoins at its
// task's place.
//
// The memory budget is daemon-only configuration (InternalTx); a launch it
// refuses records that hold on the run (WriteTx). A machine capacity hold's
// detail columns are all present or all absent.
//
// # Review Records
//
// Completed review passes, review failures, finding dispositions, and review
// admissions are immutable (review_retries is the mutable exception,
// overwritten in place). Every keyed or run-scoped read enumerates the whole
// table and reconstructs each row before filtering, so a corrupted copied key
// can't hide a row and make history look complete by omission. Replays
// reconstruct the stored row before byte comparison so corruption in a copied
// column can't hide behind an unchanged body.
//
// A disposition supersession checks scope separately from its loads because
// decision-time reads take the disposition from their own causal slice. The
// decision-time load checks scope and never follows the authority: a human
// authority names the reversing round's diminishing-returns item, and loading
// that item rebuilds its convergence state, which reads this record again and
// would recurse through every reversing round. Authority is proven on write
// and on every public read.
//
// An external review cycle read already reconstructing a successor or ready
// item gates only the authority, not the whole successor chain: a remediation
// successor's gate reads this round's adjudication, so re-gating the chain
// would re-enter the successor being authenticated. The read that started
// reconstruction decides what it trusts.
//
// An adjudication's concluding command comes from authenticated command
// history, not item-version arithmetic, so later delivery-driven version
// advances can't detach a terminal decision from its cause. Omitted-finding
// evidence authenticates from the first non-human revision without
// reconstructing a human answer (whose validation reads the same card);
// because every successor preserves the finding batch, revision 1 proves
// membership for every later revision.
//
// Shadow review passes live in separate tables from review_records and
// review_record_findings and re-bind their copied round and commits to the
// routed record on every read. A Codex review's opaque record is
// vocabulary-free: ward owns and validates its JSON body while store owns the
// immutable bytes and transitions.
//
// Review configuration recovery reads wrap determinate rejections in
// domain.ErrReviewConfigRecoveryIneffective and propagate only operational
// failures (driver error, canceled context, dead connection or transaction)
// for retry. Classification defaults to ineffective because a misclassified
// operational error costs one parked tick, whereas the inverse would
// error-loop the lane on a tampered row. A recovery row's presence grants no
// authority; consumers advancing a run re-gate the latest one.
//
// ReviewConvergencePolicy is a daemon-internal resolved policy, not a sync or
// persistence contract. EvaluateReviewConvergence counts a new finding as
// material when the round's adjudication marks it so, or, for a historical
// round without reconstructable adjudication, when it has no disposition or
// was fixed, so missing evidence keeps review running. A growth round needs
// metrics on both rounds over the same base; otherwise the two nets measure
// different comparisons and the round doesn't count.
//
// # Schedules and Holds
//
// Scheduler persistence (plan §5.16) splits by visibility: the schedules
// aggregate lives on WriteTx while the timer clock and occurrence ledger stay
// on InternalTx so recurring fires don't invalidate client caches. A run's
// current hold lives only in run_hold_observations, which hold-span reads
// return as the open span; the stored current hold is display state, and
// closed spans are written once when a hold ends, so holds open before the
// span table existed are still recorded.
//
// # Tasks
//
// Task lifecycle facts live in task_lifecycle_facts, never in the task body.
// Reconstruction corroborates each fact against authoritative tables before
// WIP derivation trusts it, because a completion or abandonment releases a WIP
// slot: the fact's run must belong to the task, a started or completed fact's
// campaign must match that run's persisted campaign exactly (NULL included),
// and a completion's binding must resolve to a recorded completion of that
// run. A campaign's current episode can carry a synthetic start pointing to
// its newest launched run, so a completion paired with that start may come
// from an earlier run in the campaign, and a result predating every start is
// history.
//
// A label-intake release and an operator abandonment record the same fact kind
// under different source IDs: a release leaves the card startable through
// RecordTaskStartAfterRelease and never binds a workflow closure, while an
// abandonment binds one and bars restarting the abandoned start.
// AcceptManualSubmission's callers create the specification run and command
// result in the same transaction. A workflow closure forbids advancement, not
// observation or resource release.
//
// The task-line chain check (versions from 1 with no gaps, each naming its
// predecessor) catches in-place edits and missing first or middle versions,
// but not a tail truncation or rows rewritten together with their IDs (an ID
// is an unkeyed hash of the row's columns); callers acting on a line as the
// operator's choice also verify it against SetBy.
//
// Operator feedback reads reconstruct command, input, and retry lineage;
// engine-specific publication task and blob checks stay at dispatch, and the
// post-publication retry parent never manufactures retry authority for a
// generic failed stage or a terminal export read as a failure.
//
// # Attention Lookups
//
// Attention lookup columns can fail open only by omission: a row whose column
// disagrees with its body is invisible to a WHERE clause on that column. Run-
// and task-scoped reads therefore compare the column view with the body view
// in SQL before selecting, covering subject run_id (or task_id), type, and
// status; any repeated or case-variant key among those fields or subject also
// marks the row divergent. Every body walk is json_valid-guarded so an
// unreadable unrelated row can't abort the query.
//
// # Operating State
//
// Unattended operation transitions are append-only and a repeated state is a
// real decision, not deduplicated. The unattended operating-state gate is a
// recording-time precondition, not part of a record's meaning: reconstruction
// never re-runs it, so an operator stop leaves recorded history readable and
// blocks only what starts next. A system_health item blocks unless its
// BlockingSupersession holds against the transaction's live policy, and
// unreadable backup health can't prove that, so the item still blocks. An
// update drain, unlike an operator stop, holds attended work too because a
// restart would cut it short all the same; its rows hold work and grant
// nothing, so they carry no command binding.
//
// # Sign-Ins a CLI Holds
//
// One Antigravity enrollment signs in once per execution host (plan §5.4), so
// its home lease, reader holds, and approvals are keyed by host, and "current"
// means the latest generation on that host. CurrentEnrollmentGeneration and the
// identity-wide lease and hold refuse this auth method; the calls that take a
// host serve it.
//
//   - Exclusion: the home lease and the reader holds each check the other in
//     the transaction that takes them. A hold may name no end, and then only
//     its release ends it, after a restart too.
//   - Starting a sign-in ends that host's approval in the same transaction.
//   - RequireAntigravityCallApproved is the one check for use and recovery: the
//     exact generation is current on the host, its approval is live and covers
//     the kind, and it has no integrity mark and no recorded lapse.
//     RequireAntigravitySignIn asks the same of a launch no call kind covers,
//     leaving the kind to the call that takes the hold.
//   - A generation recorded before hosts were names none. It stays readable, is
//     current nowhere, and grants nothing; its volume serves only as the place
//     the daemon's host signs in next.
//   - The host columns have no foreign key, so removing a host keeps the
//     history that names it.
//
// # Usage
//
// Usage pool occupancy is derived from write-once execution and review
// records, so there is no counter to leak across a crash, and _txlock=immediate
// serializes the derived count with the admission insert. A pre-start dispatch
// reservation or an accepted handoff counts against the pool, a synchronous
// driver refusal releases its reservation, and a replay excludes its own
// invocation.
//
// # Update Checkpoints and Rollback
//
// A v2 update checkpoint carries update.env (CHECKPOINT_VERSION=2,
// CHECKPOINT_SHA256, NEW_DAEMON_DIGEST, NEW_DAEMON_BUILD, REQUIRE_EXECUTION,
// DATABASE_PATH), freeside.db, and the swap marker. Before opening or migrating
// the live database under the daemon lock, PrepareProvisionalUpdate seals a
// once-only pre-migration copy (final.db and final.env) so late writes made
// between the installer's snapshot and the old daemon's exit survive rollback,
// and never refreshes it on a candidate retry.
//
// UndoUpdate reads both databases' drain logs without opening either as a
// store and refuses with ErrUpdateDrainLifted once the new build lifted the
// drain. Under v2, it restores final.db when sealed, or proves the live
// database untouched (same schema, drain lineage, and no daemon_starts row for
// NEW_DAEMON_BUILD) and preserves it in place under a fresh sync_epoch when no
// candidate ever sealed it. Any unresolved mint strikes recorded by a failed
// candidate are carried into the restored database without erasing or
// shortening one: one row per strike in publish_installation_mint_strikes, or,
// when the restored schema predates that table, one row per installation with
// the latest deadline in publish_installation_mint_holds. The undo refuses when
// the candidate added columns the restored schema cannot represent.
// UpdateRecoveryPending reports pending rollback state so stopped-daemon
// commands refuse direct database access while an undo is pending.
//
// # Internal Records and Work Units
//
// Project authority bindings (projects), project images, project readiness
// records, and work-unit capture rows live on InternalTx. A readiness record
// is an observation, never a grant: it decodes with plain validation and the
// readiness gate decides what it means. Advisory (Tier C) projections grant
// nothing and skip undecodable rows instead of failing the read: cause rows
// (freesided cause-counts) skip and report rows that can't decode, and
// ready-share rows project only the fields the report needs rather than
// running full attention-item integrity checks.
//
// Work-unit capture writes are write-once or append-on-material-change, and
// reads re-derive each row from the records it describes and fail closed on
// anything the current vocabulary can't express. Completions re-evaluate
// against stored fact timelines rather than only the latest facts, so a
// recorded completion stays readable after a later observation (such as an
// issue reopened after merge). IsRowVerdict separates a row's fail-closed
// verdict from an infrastructure failure so startup completion reconciliation
// can skip one damaged row without starting on a transient error.
package store
