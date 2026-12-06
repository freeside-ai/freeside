// Package cordon runs one cordoned writer launch on the daemon's host
// (docs/plan.md §5.7, Cordoned Runs; #3466). A writer's launch is the agent CLI
// started as the daemon's own account under a Seatbelt rule file, with no
// VM, no second account, and no sudo. The rule file (rules.sb, rendered by
// RenderRules) allows by default and denies a short list: the owner's
// secrets and keychain, launchd jobs and Launch Services, the Simulator and
// container services, every protected root, and every daemon's control
// socket, which sits outside them (ControlSocketPrefix). The whole CLI
// starts under it, so the agent's file tools are held as its shell commands
// are, and the CLI's own confinement mode stays off because Seatbelt can't
// be applied twice.
//
// The agent gets the enrolled identity's setup token on its own pipe, fd 3,
// named by CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR; stdin carries only
// messages, and no argv, environment, or file under the launch's directory
// carries the token. Rationale: devlog/2026-11-22-2039-cordoned-writer-token.md.
//
// The CLI reads its stdin as streamed JSON messages: the prompt first, then
// any message an operator sends the running writer (SendMessage), which
// the daemon leaves in the launch's inbox and the supervisor takes
// (inbox.go). The supervisor closes the input once a turn ends with no
// message waiting, so the CLI exits as a one-prompt launch does, and the
// run still ends by the CLI's exit status. Rationale:
// devlog/2026-11-26-1700-steer-cordoned-writer.md.
//
// A launch is one of three kinds, which its supervisor request records: a
// writer, the agent CLI; a check (check.go), one recipe command run in a
// fresh worktree with no token and stdin on /dev/null, whose stdout and
// stderr go to the transcript as one stream; and a probe, the conformance
// suite's. All three run under the same rule file and end through the same
// proof. Only a writer gets the streamed input and the token's pipe, and
// only a writer's run exports. Rationale:
// devlog/2026-11-26-0355-cordoned-check-launch.md.
//
// A launch's directory, <RunsRoot>/<RunID>, holds three parts:
//
//	run/       RUN_ROOT, the one place the rules reopen
//	  worktree/  the seeded checkout and the agent's working directory
//	  config/    CLAUDE_CONFIG_DIR, Freeside's, never the owner's
//	  tmp/       TMPDIR
//	  mise-state/ MISE_STATE_DIR, so mise's trust in the worktree's config
//	             ends with the run (#3601)
//	ctl/       the rule file, the proof's tag and control, the transcript
//	           (the agent's stdout, or a check's two streams), its stderr,
//	           the prompt, the inbox and its input-closed marker, the
//	           supervisor's stderr, and the records (record.go): the
//	           supervisor's request, the claim, the cancellation marker,
//	           and the end and export records
//	export/    the export's manifests and blobs, once Export runs
//
// ctl and export sit under a protected root and outside RUN_ROOT, so the
// launch can neither read nor write them. The worktree is untrusted: the daemon runs no
// hook, config, or script from it, and touches it only to seed it.
//
// While a writer runs, the daemon, or a named host's launcher for it, reads
// byte ranges of its ctl/transcript for the operator's live view
// (ReadLiveTranscript; #3709). The launch never sees the read, and the
// daemon scans every byte before any leaves it. Rationale:
// devlog/2026-12-02-1148-cordoned-live-transcript.md.
//
// The run-end proof (runend.go) finds a launch's processes by their
// sandbox, not their process group: each launch's rules deny the metadata
// of its own tag path, and sandbox_check tells which processes that rule
// applies to, however they detached. It needs cgo on macOS; any other build
// refuses every launch before starting it. Rationale and the alternatives
// rejected: devlog/2026-11-22-1236-cordoned-host-launch.md.
//
// The daemon runs no launch itself. It writes the launch's request and
// starts a supervisor (supervisor.go, as `freesided cordon supervise`, from
// the daemon's own executable, in a session of its own) that claims the run
// by creating ctl/supervisor.json with its pid and start time, then starts
// the canary and the agent as their parent, copies their output, runs the
// proof, and writes the end record. A launch therefore outlives a daemon
// restart, and a restarted daemon finds everything it needs under the
// run's directory (recover.go): Recover waits for a live supervisor,
// finishes an interrupted export, and ends lost, after the proof, a run
// whose supervisor died with no end record or never claimed it. Whoever
// creates the claim first owns the run, so a supervisor that starts after
// recovery claimed it starts nothing. RequestCancellation writes a durable
// marker that outranks a clean exit, so a canceled run never exports, and
// ReleaseFinished removes only a run whose end is recorded and whose
// supervisor is gone. No record names a path, and a process is signaled
// only while its pid has the start time its claim records. Rationale:
// devlog/2026-11-23-0752-cordon-restart-recovery.md.
//
// Export (export.go) turns a launch with a clean, proven end into the
// handoff the importer takes: the trusted exporter's walk, run in the
// daemon's process over the still worktree, and the same credential scan
// as the ward's check 7. AuthenticateReleasedExport checks a released
// export against the record Export wrote. Why that stands in for the
// ward's exporter VM, and where it is weaker:
// devlog/2026-11-22-2046-cordoned-export.md.
//
// The backend declares the class's four capabilities only after a
// Suite's Full pass is recorded for its ConfigurationDigest (suite.go).
// Full runs this package's probe (probe.go, as `freesided cordon probe`,
// from a copy of the daemon's executable) inside real cordoned launches,
// against stand-in targets the suite creates, each with a positive control
// outside the launch, so every refusal is the sandbox's own. A launch with
// RequireProof first runs the lighter pre-job probe, whose failure
// withdraws the declaration unless it ended without testing the
// configuration (endedUntested). Rationale:
// devlog/2026-11-22-2144-cordon-conformance-proof.md.
//
// macOS grants the screen-recording and accessibility approvals to the
// responsible process, the program that starts runs, which every process of
// a run started plainly shares (hostfacts.go; docs/plan.md §5.7, Execution
// Hosts). So no launch starts, and the suite's preconditions fail, while that
// program holds either, with two exceptions. A class that takes desktop
// control needs both and the console. The cordoned class's launches are
// started charged to themselves and kept from the program's file, and they
// start once a full pass has shown, on a host's own console, that the
// approvals the program held when it started don't reach them (approvals.go,
// reachpass.go). Rationale:
// devlog/2026-11-29-1648-approval-reach-measurement.md.
//
// A launch seeds from the backend's seeder unless its request brings one.
// The host launcher (internal/cordonhost) holds no forge credential, so its
// backend's seeder refuses, and each launch brings the base the daemon
// streamed to it. Under that launcher the suite also proves a run can't
// connect to its socket or write its binary or plist (WithLauncher).
// Rationale: devlog/2026-11-26-0409-cordon-host-launcher.md.
//
// A backend is of one class, the cordoned one or one of the uncordoned three
// (NewForClass), which names its rule file, its suite, and its configuration
// digest. Backends of several classes share one runs root, and what acts on
// a run by its ID (Recover, Export, ReleaseFinished) is any one's, since it
// reads the run's own records. The Simulator class and the combined one run
// under the cordon's rule file without the CoreSimulator denial; the desktop
// class runs under the cordon's own, because its approvals are the launching
// program's and no rule grants them.
//
// A Simulator device runs outside every launch's sandbox, so the run-end
// proof can't find it. A Simulator launch's supervisor records the devices
// there are before the program starts (simdevices.go), and once the proof
// has passed, whatever the outcome, it deletes the devices that are the
// run's by their name's prefix and holds the end while any other newly
// running device remains (simend.go). It first writes the end it was about
// to record (held.json), so a recovery that finds its supervisor dead takes
// the same step and records that end. The baseline, each deletion, and the
// step's end are recorded under <RunsRoot>/.simulator-devices/<RunID>,
// which outlives the run's directory. Rationale:
// devlog/2026-11-28-1445-simulator-tag-and-hold.md.
//
// This package is the launch, recovery, and export halves of a cordoned
// handoff, behind its own API. The stage driver reaches it through its
// CordonGate port (internal/exec/stage/cordon.go), which a daemoncompose
// adapter maps onto this API and composes with the daemon's token read
// (internal/daemoncompose/cordon_gate.go). Nothing admits a cordoned
// attempt until admission chooses the class (#3472).
//
// # Seatbelt and macOS Host Facts
//
// Seatbelt matches resolved paths: a rule on /tmp never matches, because
// the kernel sees /private/tmp (#3463, Method). sandbox-exec applies its
// rules only once it runs, so a process just started under it isn't yet in
// the sandbox, and sandbox_check reads a path that doesn't exist as denied,
// so a proof's tag must exist before anything starts and until the proof
// ends. cfprefsd writes the global preferences into the account's own home
// for a launch, whatever HOME the launch has. confstr's
// DARWIN_USER_TEMP_DIR and DARWIN_USER_CACHE_DIR name the account's
// per-user temporary and cache directories. macOS charges a LaunchAgent's
// program to itself, but charges a program started from a terminal to that
// terminal, and it may know a program inside an app by its bundle's
// identifier and not by its path.
//
// # Probe, Approval, and Host Tool Facts
//
// macOS reports a host's memory pressure level in the sysctl
// kern.memorystatus_vm_pressure_level, and a launch under the rule file
// reads the same level as a process outside it
// (docs/spikes/cordoned-shared-host.md, item 9).
//
// Homebrew moves the /opt/homebrew/opt/rustup/bin link on every rustup
// upgrade, so a resolved PATH entry would change with each upgrade.
//
// launchctl print exits nonzero for a label nothing loaded. xcrun exits
// nonzero when no Xcode is installed for it to find, so simctl can't run on
// such a host.
//
// sandbox_check answers every missing path as denied, unconfined too, so it
// can't stand in for an attempt to read a path. The bootstrap server's
// refusals, from <servers/bootstrap.h>, are 1100 (BOOTSTRAP_NOT_PRIVILEGED)
// for a lookup the sandbox denies and 1102 (BOOTSTRAP_UNKNOWN_SERVICE) for a
// name nothing registered. cfprefsd makes a preference write outside the
// writing process, and obtaining an authorization right from authd can put a
// prompt on the owner's screen; neither has a safe live target.
//
// macOS charges a process started with responsibility disclaimed to its own
// program, so an approval the owner gave the agent CLI or a shell reaches
// every run that starts it. It charges a disclaimed shell's child to the
// shell only when the child is Apple's, such as osascript, and a shell that
// execs its last command becomes that program, charged to itself. The agent
// CLI passes its identity to every child. These were read from which process
// macOS charges, not measured (devlog/2026-12-03-1055-program-approvals.md).
// CGPreflightScreenCaptureAccess and AXIsProcessTrusted answer for the
// process macOS charges and put no prompt up. The agent CLI with no
// credential ends at "Not logged in" after its SessionStart hook has run.
//
// System Events can put an Automation prompt on the screen, and asking it a
// question that touches no app raises the prompt and waits for its answer.
// While a window of an app with no Dock icon had the keyboard, System Events
// named another app as in front. System Events may press an element instead
// of clicking the point. osascript reports a refusal with one of the codes
// -1743 (no consent to automate), -25211 (no accessibility), 1002 (no
// accessibility for keystrokes), and -10004 (no privilege). AppleScript reads
// a string of lowercase letters the way Go's %q quotes it. An app handles a
// click posted straight to it by whether it is active. A session that
// doesn't hold the console, or whose screen is locked, has no front window to
// read.
//
// Go doesn't die of SIGPIPE on a write to a pipe other than stdout or stderr
// whose readers are dead; the write fails with EPIPE. os.Pipe sets
// close-on-exec on both ends, so only the process that gets an end in
// exec.Cmd's ExtraFiles inherits it. A macOS pipe buffers at least 16 KiB,
// so writing a setup token, at most ward.MaxSetupTokenBytes (4096), before
// its reader starts can't block.
//
// # Rule File, Process Table, and Simulator Facts
//
// Seatbelt's reader takes backslash escapes in a string literal. Seatbelt
// passes a process's rules to every child, and a process can't shed them; a
// setuid program changes a process's uid but not its rules. macOS charges a
// screen-recording or accessibility approval to a program by its path.
// System Events asks for its approval per app and acts with its own.
//
// From darwin's <sys/proc.h>: SIDL (1) is a process fork is still
// creating, SZOMB (5) a zombie, and the P_WEXIT flag (0x2000) a process
// working on its exit. sandbox_check's answer for a process in any of
// these can't be trusted, and a zombie reads as denied every path.
// kern.proc.pid answers a pid it doesn't know with an empty entry or EIO,
// depending on the release; KERN_PROCARGS2 answers EINVAL for a process
// that is exiting or gone. The kernel cuts a process's name to 16 bytes.
//
// A Simulator device's first process is launchd_sim, whose arguments name
// its bootstrap file under the device's data directory, whatever set the
// device is in. CoreSimulator also runs per-device helpers outside that
// tree, which name no device, and CoreSimulatorService and
// SimulatorTrampoline, which outlive every device. simctl takes words that
// name many devices ("all", "booted", "unavailable") where it takes an
// identifier. xcrun caches its lookup in a file the account can write,
// which --no-cache skips, and an inherited DEVELOPER_DIR selects another
// Xcode than the one xcode-select names.
//
// # Conformance Suite and Stand-In Facts
//
// macOS drops input posted without the approval and reports none of it, so
// the exit status of the tools that capture and post input shows nothing of
// what they did (docs/spikes/cordoned-shared-host.md, item 5). A capture
// is in the display's color space, so a wide-gamut display reads a solid
// color a little off its sRGB value.
//
// AppKit runs only on the process's main thread, and Go runs package init
// functions on that thread, so locking init's goroutine to its thread keeps
// the main goroutine there.
//
// The Claude CLI reads administrator-managed settings from
// /Library/Application Support/ClaudeCode/managed-settings.json, and they
// outrank a launch's own --settings. It writes ~/.claude.json atomically,
// through a temporary named .claude.json.tmp.* that lives only until it is
// renamed. Its exit doesn't end the children it started (#3463).
//
// launchd keeps com.apple.SecurityServer (securityd) registered on every
// host, and TLS trust evaluation needs it (#3599). Any process on the
// account can read another of its processes' environment and arguments.
// sun_path in macOS's sockaddr_un is 104 bytes, the path and its NUL.
// launchd's default ThrottleInterval is ten seconds, and a bootstrap or
// kickstart may only schedule the job before it returns.
package cordon
