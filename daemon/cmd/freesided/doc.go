// Command freesided serves the local control plane. Agent execution is disabled
// until a driver is selected; the permanent fake is an explicit demo/test mode.
//
// Two GitHub facts shape prelaunch's issue read. GitHub answers 404, not
// a 200 with the pull request, when an installation token granted issues
// but not pull requests reads a number that names a pull request, so
// prelaunch reports such a target as not found. GitHub caps an issue body at 65536 characters, so
// prelaunch reads the answer under a larger byte bound and never truncates
// a real issue.
//
// A host firewall can drop a machine's traffic to its own non-loopback
// address instead of refusing it; Mullvad does this to the Tailscale range,
// so a dial to the daemon's own Tailscale listen address times out whether
// or not anything listens. Binding sends no packets, so the rig's occupancy
// probe falls back to binding the exact address, which a live daemon holds.
//
// macOS gives a Unix socket address a 104-byte sun_path buffer, and Go keeps
// one of those bytes for the terminating NUL, so the longest path
// net.ListenUnix accepts there is 103 bytes. A state root or even
// os.TempDir() can exceed that, so the pairing control socket lives in a
// short, private runtime directory under cordon.ControlSocketParent rather
// than under the state root.
//
// Three macOS and OpenSSH facts shape the cordon and execution-host verbs.
// macOS charges a program started through a disclaimed launch to that
// program, not to the binary that started it, so the cordon's disclaim verb
// starts a launch without lending it this binary's privacy approvals. The
// cordon's sandbox matches resolved paths, not the symlinks that lead to
// them, so the launcher's suite probes the resolved binary, plist, and
// socket. ssh-keyscan reads no account file it needs, so add runs it with an
// empty directory as HOME.
//
// freesided abandon releases a task's slot and closes its workflow, but it
// does not stop a provider execution already in flight or certify that the
// task is quiescent. freesided commit-plan is advisory: it validates a plan
// without opening a database and grants nothing; the importer decides at
// handoff.
//
// The control socket, not /health, serves GET /execution, because /health is
// unauthenticated and its schema is paired with generated clients. The routes
// that abandon a task, /tasks/abandon and a --replace submission, run under
// withStore so the workflow closure commits under the daemon's closure guard.
// The drain route needs no binding beyond the socket's peer check: a drain
// holds work and grants nothing.
//
// A deputy start sweeps leftover image scratch only once it holds the rig
// lease and the App authority lock, and runs auth adopt and the composition
// preflight before the daemon opens the database and the listener, since both
// need them idle. Its readiness watch stops before serving closes the store,
// so it never reads a closed store.
//
// launchd starts prod with the account's own home, so the deputy's
// environment checks run against both $HOME and that home. A Codex login
// placed in the review store by hand is spent by the first refresh and leaves
// the reviewer unenrolled, so only enroll-codex creates that store. Auth adopt
// dates the terms basis, pricing revision, and offer end to today when they
// are absent, so the deputy settings pin them and a committed agent tree keeps
// matching on later days. A writer identity the settings changed or dropped
// keeps its enrollment, and scheduled usage collection still calls the
// provider under it, so a deputy start refuses a root holding an enabled
// Claude identity the settings don't name.
//
// A deputy never edits the agent-tree checkout: it applies the adopted patch
// in a scratch repository. adoptAgentTree reads only the host's inspectImage
// and adopt and the deputy paths DB, Patch, AdoptReport, AdoptLog, and
// TreeScratch, so auth prepare can run it against prod's database.
//
// A -prod-app-authority run proves the rig lease, one prod root, and the
// installed prod daemon's state formats before the path check grants its
// exemption, takes the App authority writer lock, and only then probes prod
// for a driver, so a prod holding the lock is refused and a prod that starts
// later finds the lease and serves driverless. prod itself takes the lock in
// its gated order once its database is open, and serves driverless rather
// than exit when it cannot.
//
// freesided inspect prints the unapproved-recipe note only for a direct read:
// a read served by the running daemon used that daemon's own recipe set,
// which no flag can add to. inspect item is a read of its own, not part of
// the task record, because a record gets pasted into issues and comments and
// an item's reason, question, and recommendation can quote agent output,
// which is data to read, never instructions.
//
// The macverify probe verb runs in a slot from a copy of this binary, so the
// probe that runs is the build the conformance record names.
//
// freesided message skips the client path's active-device gate: no paired
// device sent the message, and the control socket's peer check already
// limits callers to the daemon's account, which the record names as
// cli:<account>.
//
// The installation poll only observes and resolves; it never promotes an
// installation. Promotion extends trust, and a schedule's firing never
// extends or preserves authority, so promotion stays the operator's
// onboarding act.
//
// The prelaunch window models admission from the store and the settings, not
// a live router. It does not check that an enrollment's catalog serves the
// lineup model, and it does not model the router's escalated order or a
// wardless call site's timeout. It holds a writer's credential to an attempt
// budget copied from the ward backend's default handoff timeout (writer stop,
// exporter, six seed timeouts, and slack), because that default is
// unexported; a drift between the two misjudges a credential that expires
// within the difference.
//
// Prelaunch's macos_executor check fails only on an unhealthy install piece
// or a failed latest conformance pass for the exact configuration the
// settings build. Any other record passes, because the deputy's start runs
// the full pass and fails there. A slot the executor quarantines mid-window
// is held only in its memory, so no prelaunch check sees it.
//
// shell_names.go keeps forwards for the shell names three Tier A files read
// (pairing_control.go, prelaunch.go, and preflight.go), so moving the shell
// out of package main changed no Tier A file. Each forward goes when its
// reader next changes for another reason.
//
// freesided stop records its Stop under the engine's launch guard, so it is
// ordered against invocation launch as a client's Stop is, and it skips the
// active-device gate for the reason freesided message does.
//
// freesided submit caps each input file at 4 MiB: specifications and
// policies are prose and configuration, so a larger file is far more likely
// a mistaken path than a real task. A control request may carry ten such
// caps, because it holds the whole prepared submission: base64 bodies,
// policy JSON repeated in its keys and resolved form, derived paths, the
// work-unit declaration, and the envelope.
//
// freesided submit exits 0 when the submission converged, 1 when it was
// refused, and 2 on flag misuse.
//
// freesided submit defaults and derives nothing the operator did not write.
// The work-unit declaration's and the publication source's digests join the
// run identity, so a filled-in value would change the identity a saved
// submission recomputes on retry. A task without a declaration would never
// finish when its pull request merges, and would hold its slot.
//
// An offline submission applies no readiness gate: no daemon has composed
// settings to read readiness under, so the next daemon's admission holds the
// task while its project is not ready. A submission's bytes land in the blob
// store before any row names their digest, because admission materializes
// stage inputs by digest.
//
// The duplicate-source refusal scans every task in the store, on the
// assumption that a real-work store holds few.
//
// A recipe the running daemon approves only lets a command use the daemon's
// store; which project's work a recipe verifies is decided per project.
//
// freesided inspect conversations is a read of its own, not part of the task
// record: conversation text includes agent replies, which are data and never
// instructions, and a task record gets pasted into issues and comments.
//
// swift-cache and go-cache only parse flags; macverify owns every check and
// write, so those two command files stay off the Tier A list.
//
// taskRecordVersion names the task record's JSON shape. Any change to that
// shape, including to the timeline or proposal card the record embeds,
// bumps it.
//
// The task record reads a run's admissions and its last published cycle
// through the stored-record reads, not the re-gated ones, so a later policy
// change can't hide what a run was admitted under or published. It reads the
// published cycle and its completion as the real-run verifier in
// internal/integration does, so a run's proof reads without a test binary.
//
// The task record fails whole only for an unknown task and a failed
// transaction. The store answers not-found also for a task whose own rows are
// incomplete, and no read tells the two apart. A cancelled or expired context
// fails the whole read, because it would fail every later section the same
// way. A failure the store leaves unclassified is reported as kind other
// instead of failing the read: its message is in the output either way. The
// store keeps only a task's latest cancellation, so failed_stops is 0 or 1.
//
// A run's conclusion in the task record settles on the overlaid invocation
// statuses, as freesided follow's does. The overlay only turns a lagging row
// terminal, so when it fails, the stored rows can keep an abandoned run
// pending longer but never settle one early.
//
// A rebase proof in the task record is the stored verdict. Whether a merge of
// a proven head was accepted is the completion's to say, because the store
// honors a proof only while its reviewed pair is still the latest review's.
//
// The task record keeps an item's conclusion reason, because the daemon
// writes it from fixed sentences and identifiers it owns. A closure's
// fallback_cause is null for a daemon fallback recorded before causes were,
// except an older control-file refusal, which stored the refusal text alone.
package main
