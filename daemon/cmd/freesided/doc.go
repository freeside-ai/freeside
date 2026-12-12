// Command freesided serves the local control plane. Execution stays off until
// a driver is selected; -driver fake is an explicit demo and test mode.
// Package main owns the flags, subcommands, and control routes;
// daemoncompose.Start starts the daemon, and daemonshell.Serve runs it.
//
// # External Host and Forge Facts
//
// Two GitHub API behaviors shape prelaunch's issue read: an issues-only
// installation token gets 404 (not 200) for a pull request number (reported as
// not found), and GitHub caps issue bodies at 65536 characters, so prelaunch
// reads under a larger byte bound to avoid truncation.
//
// A host firewall (such as Mullvad on the Tailscale range) can drop
// self-addressed non-loopback traffic instead of refusing it, so dialing the
// daemon's own Tailscale address times out either way. Because binding sends
// no packets, rig's occupancy probe falls back to binding the exact address.
//
// On macOS, sun_path is 104 bytes and Go keeps one byte for the terminating
// NUL, so net.ListenUnix accepts at most 103 bytes. Because a state root or
// os.TempDir() can exceed that limit, the pairing control socket sits in a
// short, private directory under cordon.ControlSocketParent. ssh-keyscan reads
// no account file it needs, so execution-host add runs it with an empty
// directory as HOME.
//
// # Control Socket and Operator Commands
//
// GET /execution lives on the control socket instead of /health because
// /health is unauthenticated and paired with generated clients. /tasks/abandon
// and --replace run under withStore so workflow closure commits under the
// daemon's closure guard. freesided abandon releases the slot and closes the
// workflow without stopping an in-flight execution or certifying quiescence.
//
// freesided message and freesided stop skip the active-device gate because no
// paired device sent them and the control socket's peer check limits callers
// to the daemon's account (cli:<account>). freesided stop still runs under the
// engine's launch guard to order stops against invocation launches.
//
// Installation polling only observes and resolves; promotion stays an operator
// act. swift-cache and go-cache only parse flags while macverify owns the
// checks and writes, keeping both off Tier A. shell_names.go forwards three
// daemonshell symbols that Tier A files read (pairing_control.go,
// prelaunch.go, and preflight.go); drop each forward when its reader next
// changes.
//
// # Deputy and App Authority
//
// freesided deputy composes from stored settings under a caller-held App
// authority writer lock, without taking a Ward rig lease or running start-time
// adoption or preflight. launchd starts prod with the account's own home, so
// deputy environment checks inspect both $HOME and that home before taking the
// writer lock, checking prod's formats and driverless state, verifying any
// stored review.input_root, opening task runtime coverage, concluding legacy
// deputy-preflight cards, and starting through daemoncompose's stored-execution
// path; it stops its readiness watch before closing the store.
//
// A Codex login placed in the review store by hand is spent by the first
// refresh and leaves the reviewer unenrolled, so only enroll-codex creates
// that store. auth adopt defaults a missing terms basis,
// pricing revision, and offer end to today, so deputy settings pin them to
// keep a committed agent tree matching on later days. A writer identity that
// the settings changed or dropped keeps its enrollment, and scheduled usage
// collection still calls the provider under that credential, so auth prepare
// refuses a root holding an enabled Claude identity that the settings don't
// name. auth prepare applies the adopted patch in a scratch repository and
// never edits the agent-tree checkout. adoptAgentTree uses only the host's
// inspectImage and adopt and a few deputy paths, so auth prepare can run it
// against prod's or a deputy's database.
//
// A -prod-app-authority run proves the rig lease, one prod root, and prod's
// state formats before granting the path-check exemption, takes the App
// authority writer lock, and then probes prod for a driver: a prod holding the
// lock is refused, while a prod that starts later finds the lease and serves
// driverless. prod takes the lock in gated order after opening its database
// and serves driverless rather than exiting when it cannot.
//
// # Prelaunch
//
// Prelaunch models admission from the store and settings, not a live router:
// it checks neither whether an enrollment's catalog serves the lineup model
// nor the router's escalation order or wardless call-site timeouts. It holds a
// writer credential to an attempt budget copied from the ward backend's
// unexported default handoff timeout; any drift between the two misjudges a
// credential that expires within the difference.
//
// Prelaunch's macos_executor check fails only on an unhealthy install piece or
// a failed latest conformance pass for the exact configuration the settings
// build. Any other record passes because the deputy's stored-settings start
// runs the full pass.
// Mid-window slot quarantines live only in executor memory and are invisible
// to prelaunch.
//
// # Submission
//
// freesided submit exits 0 when converged, 1 when refused, and 2 on flag
// misuse. Input files cap at 4 MiB (specs and policies are prose and config,
// so larger files usually mean a wrong path), and control requests allow ten
// times that cap because they carry the whole prepared submission.
//
// freesided submit defaults and derives nothing the operator didn't write: the
// work-unit declaration and publication source digests join the run identity,
// so filled-in values would alter retry identity, and a task without a
// declaration would hold its slot instead of closing on pull request merge. An
// offline submission skips the readiness gate because no daemon has composed
// settings to read readiness under; the next daemon's admission holds the task
// while its project is not ready. Bytes land in the blob store before any row
// names their digest because admission materializes stage inputs by digest.
// The duplicate-source refusal scans every stored task, on the assumption
// that a real-work store holds few.
//
// # Inspect and Task Record
//
// freesided inspect prints the unapproved-recipe note only on a direct read,
// because a running daemon uses its own approved recipe set, which no flag can
// widen. A recipe the running daemon approves only lets a command use the
// daemon's store; which project's work a recipe verifies is decided per
// project.
//
// inspect item and inspect conversations stay outside the task record because
// a task record gets pasted into issues and comments, while an item's reason,
// question, and recommendation and a conversation's replies can quote agent
// output (data, never instructions). The task record keeps an item's
// conclusion reason because the daemon writes it from fixed sentences and
// identifiers it owns.
//
// Any change to the task record JSON shape (including embedded timeline or
// proposal cards) must bump taskRecordVersion. The record reads a run's
// admissions and last published cycle through the stored-record reads, not
// the re-gated ones, so a later policy change can't hide what a run was
// admitted under or published. It reads them as internal/integration's
// real-run verifier does, so a run's proof reads without a test binary.
//
// The task record fails whole only on an unknown task, a failed transaction,
// or a canceled or expired context, which would fail every later section too.
// The store also returns not-found for a task with incomplete rows, and no
// read tells the two apart. A store error it leaves unclassified is reported
// as kind other rather than failing the read. The store keeps only a task's
// latest cancellation, so failed_stops is 0 or 1.
//
// A run's conclusion settles on overlaid invocation statuses (as in freesided
// follow): the overlay only moves lagging rows terminal, so an overlay failure
// can keep an abandoned run pending longer but never settles one early. A
// rebase proof is the stored verdict; completion decides whether a merge of a
// proven head was accepted, because the store honors a proof only while its
// reviewed pair remains the latest review's. A closure's fallback_cause is
// null for daemon fallbacks recorded before causes existed, except older
// control-file refusals, which stored the refusal text alone.
package main
