// Package stage implements the provider-neutral durable stage-driver state
// machine. A six-method Provider port supplies handoff rendering, prompt
// rendering, prompt delivery, stable run and workspace identities, and the
// preparation-failure status; persistence, recovery, import, and result
// delivery stay shared.
//
// # Ports and Trust
//
// The driver holds no store, transport, or container-runtime handle. Every
// side effect beyond its private intent directory goes through a narrow port
// from daemon composition, and containment properties (plan §5.4, §5.7) belong
// to the gate so no unaudited driver-side shortcut exists. The cordon port is
// declared here rather than imported so the cordon's cgo stays out of this
// package's build.
//
// Reconstructed intent files are untrusted and re-gated against durable
// admission plus the current policy required by their lifecycle phase before
// use. The protected-path list only informs the writer's prompt; import
// re-derives its own patterns. A PromptDelivery member names a whole launch
// command (recovery rebuilds it from the stored member and ward refuses digest
// drift), so change a provider's command by adding a member, never by changing
// what an existing one builds.
//
// # Runner Ports and Runner Classes
//
// Everything that differs by runner class sits behind one port per class.
// A class with no port starts nothing, and no class falls back to another's
// port. The ward's port reads, drains, cancels, and releases the runs it
// already has; it launches only through Config.WardLauncher, which daemon
// composition never sets (its ward driver's configuration has no such field)
// and only fakes pass.
//
// An omitted class means two things, kept apart by where the spec comes from.
// A caller's new start that names no class is a cordoned one. A stored intent
// that names no class is the ward's, since every build before the cordon wrote
// it that way, and the ward's intents are still written without one so an
// older build reads them. The stored reading is applied as the file is
// decoded, before the comparison with the durable admission, so an intent
// can't change class by leaving its class out.
//
// # Intent Format
//
// Each durable intent file carries an integer format_version (omitted in
// version 1, written as IntentFormatWrite in version 2). decodeIntent checks
// format_version against [IntentFormatReadMin, IntentFormatReadMax] before
// strict decoding and refuses unsupported versions loudly. Update handover
// negotiates that version range on /update-drain/status/v3, while IntentFormat
// remains on /update-drain/status/v2 for older daemons.
//
// TestIntentFormatNamesTheDurableShape derives IntentFormat from the intent's
// JSON shape, nested types included, and the accepted prompt deliveries, and
// fails with the new digest when either changes. When it moves, decide whether
// IntentFormatWrite must rise; if it does, add golden fixtures of the prior
// version under testdata/intent/ and keep reading it in [IntentFormatReadMin,
// IntentFormatReadMax]. The shape test can't see a change in which values of
// the same shape a build writes or accepts. For such a change, add a line
// naming it to intentReaderChanges, which moves the digest too:
//
//   - A stricter or looser validate, an added or removed phase or other named
//     value, a changed custom codec, or a new refusal when recovery rebuilds
//     the launch (cordonLaunch and the provider's CordonLaunch).
//   - A different value for anything derived again and compared on read: the
//     run ID, the workspace, the seed path, and the start spec rebuilt from
//     the admission (exec.StartSpecFromAdmission). Started cordoned writers
//     authenticate their stored prompt against their durable
//     LaunchPromptBinding rather than re-rendering under a new template.
//
// # An ACP Writer's Launch and Result
//
// An Antigravity writer's harness, instruction vendor, instruction delivery,
// and prompt delivery come together, on the cordon, or the intent is refused
// (acp_writer.go). Its rendered prompt holds the trusted instructions, because
// the CLI reads no instruction file. The driver derives a
// runnerio.ACPWriterLaunch from the authenticated intent and puts it on the
// launch, the export, and the recovery. A provider that names one itself is
// refused. A run that exits or stalls with evidence that doesn't match that
// launch ends failed, with no retry; a canceled run stays canceled.
//
// The driver puts the project's protected paths on the launch
// (CordonLaunch.ProtectedPaths), and the cordon's edit policy refuses them, so
// a run learns of one when it asks, not at import. A refused end or export that
// carries this launch's own evidence (CordonExportRefusal.Writer) ends failed
// with a reason per cause: signed out, refused call, canceled, failed, or lost.
//
// Usage has one source per path. A run whose export is accepted reads it from
// the kept transcript (UsageExtractor). A failed, refused, or canceled one
// reads it from the turns of its evidence (TurnUsageExtractor), so partial
// usage is kept and no prompt counts twice.
//
// # Cordon, Gate Release, and Base Fetches
//
// Releasing finished runs is best effort in both gates: a failed release
// leaves names or directories bound (the safe direction) for the next
// reconcile. Callers hold either a terminal intent for every released run or
// the driver lock so the next start rebinds them.
//
// A cordon Launch blocks until run end is proven, and canceling its context
// cancels the run for good. On shutdown, the daemon makes waiting Launches
// return ErrCordonDetached before canceling their contexts so runs continue
// under their supervisor for Recover. For a lost host, the cordon port sends
// nothing and a call already waiting on that host returns ErrCordonDetached
// (the host may have taken what was sent). A cordon export refusal that will
// repeat carries a summary naming the rule and item, or a fixed phrase, never
// matched text. A canceled run returns ErrCordonCanceled, not a refusal, and
// is recorded canceled, not failed.
//
// FetchBaseWorktree populates working-tree files for workspace seeding (ward's
// observer proves the raw worktree against HEAD, so a repository-only
// directory reads as dirty and is refused before the writer starts). FetchBase
// omits them for the import lane, which applies an export over the checkout
// and must not inherit stray files.
//
// # Failed Writers and Advisory Hooks
//
// Failed writer results come from diagnostic evidence and never import the
// source tree. Live and restart paths classify the same verified bytes at the
// intent's recorded instant so both commit the same quota refusal, spent
// usage, and memory-limit cause (read from ward's journal rather than the live
// handoff error).
//
// Optional failure hooks (QuotaRefusalClassifier, FailureUsageExtractor) read
// untrusted agent output and grant nothing: quota refusals only park the task
// and mark a window exhausted, and failure usage is advisory. Providers
// without them record no quota cause and no failure usage.
//
// # Records, Errors, and Recovery
//
// The error sentinels keep the identities and text the Claude driver's errors
// had before its durable state machine moved here; provider adapters re-export
// the ones their callers use. ErrSeedBaseLeftBranch is always paired with
// ErrSeedRefused.
//
// Durable recorders are write-once: identical retries converge, and differing
// records for one invocation conflict rather than overwrite. Export-rejection
// detail is diagnostic, not execution authority. Evidence released by an
// export is copied to durable storage before a terminal result names it,
// because the gate's export directory is deleted afterward.
//
// Recovery declares a run lost only on confirmed absence, never on a read
// error. ErrAuthorityUnavailable means unknown, not refused: restart re-checks
// retry it as ErrRecoveryRetryable and never pass it. Mutable daemon config
// may block new work, but cannot retarget or strand terminal replay of a
// released export.
package stage
