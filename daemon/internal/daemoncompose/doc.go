// Package daemoncompose builds and starts a freesided daemon. Start takes the
// database lock, opens the control socket, listeners, and store, composes one
// execution lane, runs the startup doctor pass and convergences, starts every
// loop, and publishes readiness. A failed start releases what it acquired in
// reverse order.
//
// Start is the only function here that starts loops; the Compose functions
// build and return. The lanes and phases it composes are:
//
//   - The Claude lane (-driver claude): ComposeClaudeWorkflow builds the
//     driver, its GitHub wiring, the judgment roles, the agent selection, and
//     the engine. ComposeClaudeLoops builds the durable scheduler, the intake
//     and active-resource reconcilers, and the image-upkeep trigger.
//     ClaudeStartupConfig carries the StartOptions inputs both read.
//     composeHostChecks builds the run behind freesided check-host, and only
//     for this lane.
//   - The scenario lane (-driver scenario, ComposeScenario): shares
//     ProductionEngine with Claude. Start passes it a bare import authority
//     and a bare export recorder in ScenarioParts, but reuses the Claude
//     composition's AgentExpiryMargin.
//   - The fake lane (-driver fake, ComposeFakeWorkflow and SeedWalkingSkeleton)
//     and startup storage (SeedStartupFixture and MaintainLocalBackups).
//
// Package main owns the CLI flags, control routes, and subcommands.
// StartOptions carries the inputs only main has (including OpenControl, which
// returns the ControlSocket serving main's routes), and StartSeams holds test
// seams that production leaves unset. Some exports exist only for main's tests
// that need fixtures main owns; main's production code uses none of them.
// Some test helpers are copied into both packages' test files, identical
// apart from package qualifiers, so a change to one copy belongs in the other.
//
// Usage collection runs one collector per harness client. Claude's collector
// answers from the writer turns' captures, fed by the engine's sink.
// Antigravity's collector runs `agy usage --json` as a cordoned process on one
// host whose sign-in is approved for it, and is composed only when the daemon
// uses an unattended CLI-held reviewer.
//
// # Host and Runtime Facts
//
// The agent-base bump reads npm's @anthropic-ai/claude-code package at /latest,
// which names the latest dist-tag release. The start checks look up git on PATH
// alone because launchd's default PATH includes /usr/bin, where macOS keeps
// git once the command line tools are installed. CheckImageInStore runs
// `container image inspect` against the local container store only, with no
// rig lease and no registry pull: a
// pinned digest whose seeding registry is gone fails the check instead of
// pulling again.
//
// Each forward's local socket sits in a short directory of its own,
// <stateDir>/hosts/, to fit the sun_path limit cordon describes. TCP
// sends buffered bytes from either machine again no later than about a minute
// after a dropped path returns, which bounds how long a launch whose connection
// dropped can still reach a lost host's launcher.
//
// # Startup Order and Storage
//
// Claude startup carries several invariants:
//
//   - Close the host checks ahead of the sessions and wait for them. The stop
//     also detaches the cordon gates, so a running check may outlive the daemon.
//     Its place then stays held until a later daemon proves its end.
//   - Register the session closer as soon as the driver exists, because
//     Reconcile can resume credential-bearing sessions before startup ends.
//   - Recover daemon memory reservations before any site reserves, and sweep
//     image scratch after builder recovery and before any upkeep or rebuild.
//   - Serve HTTP and the control socket before the host checks and driver
//     composition, so a client can read and decide while they run. Until
//     startChecks finishes, one open start_checks_running item holds unattended
//     admission, ProjectReadinessGate refuses submissions, and the control
//     socket answers only status reads. The full control routes, the loops,
//     and the deliveries start after it.
//   - Bind each composed part through StartupBindings: served requests read the
//     bindings while composition still writes them. While the checks run, an
//     unbound part that would otherwise read as "nothing to check" refuses.
//   - Stop startup if the lineup cannot fill a review role. Attempt
//     orphaned-handoff adoption before the engine loop starts, log a failed
//     stranded-export sweep without stopping startup, and settle any operator
//     messages a stopped daemon left before startChecks finishes, because
//     writer messages are refused until then.
//   - Run LiftUpdateDrain before serving, so it precedes the first client write.
//     Composition runs it again just before the ward proof, or at that same
//     point when the ward is off, which changes nothing once lifted.
//   - Derive cordon paths from stateDir, not SeedRoot, because the cordon
//     denies writes under the daemon's root and SeedRoot can sit outside it.
//   - Hold new work for a CLI update through its cordon_adoptions record, not
//     an execution pause, so ending the update never lifts an operator's
//     pause, stop, or drain. Keep a candidate build's proof results in
//     memory, so they never reach the proofs that admit work.
//   - Allow 20 calls per root in the inference ledger. Because the ledger
//     reserves each call site's full bound per call, 20 is the call ceiling
//     when every call uses the largest bound (120 seconds).
//
// CheckWriterImage runs selection without a proved image: a restored proof can
// change which serving image is picked, never whether one serves, because the
// pointer or record-order rule can pick every image the proved-image rule can.
// ComposeJudgments commits its digest to configuration only and reads no
// credentials; each call uses its enrollment generation's token, which is
// recorded on the call. A held-work notice from freesided raise-item uses an ID
// the engine's held-work sweep cannot parse, so the startup stall sweep
// resolves it in the same write as the stall notices.
//
// MaintainLocalBackups runs before anything can admit work because orphan
// reconciliation resumes writers through the unattended admission gate, which
// reads backup health. First, it rebuilds effect-proposal evidence bodies from
// the durable proposal rows for carrier rows written before proposal paths
// persisted those bodies, so the same pass sees them. A durable row this binary
// cannot reconstruct is reported through backup health instead of failing
// startup: startup is the one pass an operator cannot retry past, and the usual
// cause is a downgrade that starting lets the operator undo.
// ConvergeStoredState runs the store-only startup steps in Start's order for
// both Start and freesided check-database.
//
// # Supervision, Doctor, and Upkeep
//
// The doctor and janitor run in every mode, attended_dev included. Startup runs
// each once directly, then arms them on the durable scheduler so a fresh
// schedule fires one interval later while an unchanged schedule keeps its
// durable clock across restarts. Startup's doctor pass omits the live
// credential-integrity probe so startup launches no observer containers.
// Scheduled passes run the probe except during an update drain or an execution
// pause. The probe runs before the pass takes doctorConvergenceLock because it
// lasts as long as its observer containers and the unattended engine waits on
// that lock before every dispatch. Doctor reruns only store-local
// project-readiness checks (each project's own loop reads GitHub), and a failed
// doctor check still refreshes readiness. Usage readings go stale after one
// missed scheduled pass (2 * DoctorInterval), matching bootstrap's stale_at.
//
// Usage collection and model discovery are unsupervised observers whose
// failures never stop the daemon. Attention delivery is supervised, except a
// publish failure degrades phone notifications instead of stopping the daemon
// (pairing already fails closed on the same check, and the inbox still works).
// Label intake polls beside ActiveResourceReconciler, logging and isolating
// failures per initiator or occurrence. JudgmentSites is shared with preflight,
// so new sites are checked there too.
//
// ActiveResourceReconciler runs on a process cadence, not a durable schedule.
// Run logs reactions refusals before handling the pass error because
// noteReactionsRefusal has already marked them reported. Each project's run
// re-lists attention items instead of reusing the pass's list because a prior
// run can outlive the pass and write newer versions, avoiding stale-version
// refusals.
//
// The reconciler concludes a publication successor's blocked card once that
// cycle's task is dispatched and its pull request has merged, because nothing
// else re-evaluates that card: the engine has finished with the cycle, and a
// merge at a head the work unit isn't bound to never records completion. A
// hold whose task is still queued stays the engine's, and the reconciler only
// records its pull request's end. A pull request closed without merging leaves
// the card open for the owner's Stop.
//
// Image upkeep shares the publication lane's project-image rebuild. Without
// -base-build-ref that rebuild is nil, so upkeep keeps current images and
// records what it cannot rebuild. The rebuild builder holds no token source;
// it reads the candidate from the publication lane's checkout and never
// contacts the forge. A failed image-upkeep or agent-base-bump fire changed
// nothing, so the daemon logs it and the next fire retries instead of stopping
// the daemon as a doctor or janitor failure does. A tip handed off but not run
// when the daemon stops is covered by the next start pass, which reads the tip
// itself. The agent-base bump is armed only where its handler is registered,
// and it checks at fire time whether to open a task so a setting change applies
// without a restart.
package daemoncompose
