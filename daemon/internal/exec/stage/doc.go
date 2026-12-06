// Package stage implements the provider-neutral durable stage-driver state
// machine. A five-method Provider port supplies handoff rendering, prompt
// rendering, stable run and workspace identities, and the provider's
// preparation-failure status; persistence, recovery, import, and result
// delivery remain shared.
//
// The driver holds no store, transport, or runtime handle. Every side effect
// beyond its private intent directory arrives through a narrow port supplied
// by daemon composition. Reconstructed intent files are untrusted and are
// re-gated against durable admission plus the current policy required by their
// lifecycle phase before use.
//
// The error sentinels keep the Claude driver's error identities and text from
// before its durable implementation moved here; provider adapters re-export
// the identities their callers consume. ErrSeedBaseLeftBranch is always
// paired with ErrSeedRefused.
//
// A failed writer's result is built from its diagnostic evidence and never
// imports its source tree. The live and restart paths classify the same
// verified bytes at the intent's recorded instant, so both commit the same
// quota refusal, spent usage, and memory-limit cause. The memory-limit kill
// comes from ward's journal, not the live handoff error, for the same reason.
//
// A PromptDelivery member names a whole launch command, not only how the
// prompt travels: recovery rebuilds a running launch's command from its
// stored member, and ward refuses a rebuilt spec whose digest differs. A
// provider changes its command by adding a member, never by changing what an
// existing one builds.
//
// The optional provider hooks read untrusted agent output and grant nothing.
// A quota refusal only feeds scheduling: it parks the task and marks a window
// exhausted. Failure usage feeds advisory readings only. A provider that
// implements neither records no cause and no usage.
//
// The driver never talks to a container runtime directly. Every containment
// property plan §5.4 and §5.7 require belongs to the gate, and a driver-side
// shortcut would be a second, unaudited path to the same effects. The cordon
// port is declared here rather than imported so the cordon's cgo stays out of
// this package's build.
//
// Releasing finished runs is best effort in both gates: a failed release
// leaves names or directories bound, the safe direction, for the next
// reconcile. The caller holds a terminal intent for every run it releases, or
// holds the driver lock so the next start rebinds them.
//
// A cordon Launch blocks until the run's end is proven, and canceling its
// context cancels the run for good. A shutting-down daemon therefore makes
// every waiting Launch return ErrCordonDetached before it cancels any
// launch's context; the run continues under its supervisor for the next
// Recover. For a host declared lost, the cordon port sends the host nothing;
// a call already waiting on that host returns ErrCordonDetached, since the
// host may have taken what was sent.
//
// A cordon export refusal that will repeat carries a summary that names the
// rule and item, or a fixed phrase, and never matched text. A canceled run is
// ErrCordonCanceled, not a refusal, and is recorded canceled, not failed.
//
// FetchBaseWorktree carries the working-tree files a workspace seed needs:
// ward's observer proves the raw worktree against HEAD, so a repository-only
// directory reads as dirty and the run is refused before the writer starts.
// FetchBase omits them for the import lane, which applies an export over the
// checkout and must not inherit files nobody put there.
//
// The durable recorders are write-once: an identical retry converges and a
// differing record for the same invocation is a conflict, never an overwrite.
// Recovery may declare a run lost only on a confirmed absence, never on a
// read error. An export rejection's detail is diagnostic, not an execution
// authority.
//
// ErrAuthorityUnavailable means the verdict is unknown, not a refusal: the
// restart re-check retries it as ErrRecoveryRetryable and never treats it as
// a pass. Mutable daemon configuration may block new work but cannot retarget
// or strand the terminal replay of a released export. The protected-path list
// only informs the writer's prompt; import re-derives its own patterns.
//
// Evidence an export released is copied to durable storage before a terminal
// result names it, because the gate's export directory is deleted afterward.
package stage
