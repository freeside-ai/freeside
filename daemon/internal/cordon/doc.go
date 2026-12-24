// Package cordon runs one cordoned writer launch on the daemon's host
// (docs/plan.md §5.7, Cordoned Runs). A writer launch starts the agent CLI as
// the daemon's own account under a Seatbelt rule file (rules.sb, from
// RenderRules), with no VM, no second account, and no sudo. The rules allow by
// default and deny a short list: the owner's secrets and keychain, launchd
// jobs and Launch Services, Simulator and container services, every protected
// root, and every daemon's control socket, which sits outside them
// (ControlSocketPrefix). Running the whole CLI under these rules holds its
// file tools like its shell commands; its own confinement mode stays off
// because Seatbelt can't be applied twice.
//
// The denied ~/.config/fleet holds the fleet's code-signing key, its keychain
// and the keychain's password, and the sign script: with them a run could sign
// a program as the identity the host's privacy approvals trust.
//
// The agent receives the enrolled identity's setup token on its own pipe, fd
// 3, named by CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR. Stdin carries only
// messages; no argv, environment, or file under the launch directory holds the
// token. Rationale: devlog/2026-11-22-2039-cordoned-writer-token.md.
//
// The CLI reads stdin as streamed JSON messages: the prompt first, then any
// operator message (SendMessage) queued in the launch inbox for the supervisor
// to take (inbox.go). Once a turn ends with no message waiting, the supervisor
// closes stdin so the CLI exits like a one-prompt launch and its exit status
// still ends the run. Rationale:
// devlog/2026-11-26-1700-steer-cordoned-writer.md.
//
// A writer launched with LaunchRequest.AskUsage (an implementation or
// remediation turn and its conformance proof, never a specification or a
// review) also runs with CLAUDE_CODE_OAUTH_SCOPES set to the inference and
// profile scopes (usage.go). When its turn ends with no message waiting, the
// supervisor marks the input closed, so a late SendMessage is refused as
// before, then writes one fixed get_usage control request and closes stdin
// when a control response with that request's id arrives, the CLI exits, or
// 15 seconds pass. It reads that answer only to know when to close stdin and
// matches only lines of at most 64 KiB; the answer reaches the daemon in the
// transcript, unchanged, and nothing the CLI prints chooses what is written to
// it. The supervisor request records the flag, so a record without it, or one
// an older launcher wrote, reads as off. Rationale:
// devlog/2026-12-16-1027-cordoned-writer-usage-read.md.
//
// A launch's kind, which its supervisor request records, is a writer (the
// agent CLI), a check (check.go: one recipe command in a fresh worktree with
// no token, stdin on /dev/null, and stdout and stderr combined in the
// transcript), a review (review.go), a probe (the conformance suite's), or an
// Antigravity review, call, session, or writer (below). All share the rule file
// and run-end proof; only writers and reviews of the agent CLI get the token
// pipe, only those and an Antigravity session get streamed input, and only
// writers export.
// Rationale: devlog/2026-11-26-0355-cordoned-check-launch.md.
//
// A review runs the agent CLI over a copy of the candidate the daemon places
// at given/checkout, which is its working directory, so the rules' read-only
// reopen of GIVEN_ROOT refuses every write, create, rename, link, and removal
// in it; it seeds no run/worktree. Its instructions are the request's bytes,
// written to given/CLAUDE.md and never composed from the checkout. Its input
// files are staged as a writer's are. A cancellation outranks its clean exit,
// as a writer's does, and RecoverReview waits for the end after a restart.
// The full suite pass probes a stand-in checkout (checkoutTarget). Rationale:
// devlog/2026-12-10-1900-cordoned-claude-review.md.
//
// Each launch directory, <RunsRoot>/<RunID>, has four parts:
//
//	run/       RUN_ROOT, the one place the rules reopen for writing
//	  worktree/  the seeded checkout and the agent's working directory
//	  config/    CLAUDE_CONFIG_DIR, Freeside's, never the owner's
//	  tmp/       TMPDIR
//	  mise-state/ MISE_STATE_DIR, so mise's trust in the worktree's config
//	             ends with the run
//	given/     GIVEN_ROOT, what the daemon hands a launch to read:
//	           CLAUDE.md, its instruction bundle, inputs/, the
//	           launch's input files, and a review's checkout/
//	ctl/       rule file, proof tag and control, transcript (agent stdout
//	           or a check's combined streams), stderr, prompt, inbox and
//	           input-closed marker, supervisor stderr, and records
//	           (record.go: request, claim, cancellation, end, and export)
//	export/    export manifests and blobs, once Export runs
//	withheld/  an Antigravity writer's repository configuration, kept from it
//
// given, ctl, and export sit under a protected root outside RUN_ROOT. The
// launch can neither read nor write ctl and export. The rules reopen given
// for reading only, so the launch can't change, replace, rename, or add to
// what the daemon wrote there. The worktree is untrusted: the daemon runs no
// hook, config, or script from it, and after seeding it reads only its
// CLAUDE.md files and their imports, as data.
//
// A writer's instructions (instructions.go) are the bundle the ward gives a
// warded writer: after seeding and before any process starts, Launch composes
// it with runnerio.ComposeClaudeInstructions from the worktree and the
// operator's host instruction, adds the Simulator section for a Simulator
// class, writes it to given/CLAUDE.md, and names that file with
// --append-system-prompt-file. The worktree holds exactly the base then, so
// the bytes equal the ward's for the same base and host instruction. It
// composes on the launching host, so a named host's launcher does it from the
// host instruction its launch frame carries. No argument carries instruction
// text, and Launch refuses a request whose arguments set a system prompt. A
// base the composer refuses fails the launch after its directory is claimed,
// so the run ends lost, with nothing started. Rationale:
// devlog/2026-12-09-2010-cordon-instructions-file.md.
//
// A launch's input files (LaunchRequest.Inputs: an operator's task
// attachments and message files) are staged under given/inputs/ at the names
// a warded writer sees, before the seed and before any process of the run
// (inputs.go). Launch copies each from the request's source, and a file whose
// bytes differ from its admitted size or digest ends the launch there. The
// agent finds the directory through FREESIDE_INPUT_FILES. The rules' read-only
// reopen of GIVEN_ROOT covers it, so the protected root's denial still refuses
// a write, a new file, a removal, a rename, a hard link, and a mode change,
// though the files belong to the account the launch runs as. Another launch's
// given/ stays unreadable. Rationale:
// devlog/2026-12-09-1959-cordoned-input-files.md.
//
// While a writer runs, the daemon (or a named host's launcher) reads byte
// ranges of ctl/transcript for the live view (ReadLiveTranscript). The launch
// never sees the read, and the daemon scans every byte before any leaves it.
// Rationale: devlog/2026-12-02-1148-cordoned-live-transcript.md.
//
// The run-end proof (runend.go) finds a launch's processes by sandbox, not
// process group: each launch's rules deny metadata on its own tag path, and
// sandbox_check finds every process under that rule, however it detached. This
// needs cgo on macOS; other builds refuse every launch before starting it.
// Rationale and rejected alternatives:
// devlog/2026-11-22-1236-cordoned-host-launch.md.
//
// The daemon never runs a launch directly; it writes the request and starts a
// supervisor (supervisor.go, `freesided cordon supervise`, from its own
// executable in a new session). The supervisor claims the run in
// ctl/supervisor.json (pid and start time), starts the canary and the agent as
// their parent, copies their output, runs the proof, and writes the end
// record. Whoever creates the claim file first owns the run, so a late
// supervisor starts nothing after recovery claims it. Launches outlive a
// daemon restart, and a restarted daemon finds everything it needs under the
// run's directory (recover.go): Recover waits for live supervisors, finishes
// interrupted exports, and ends lost, after the proof, a run whose supervisor
// died with no end record or never claimed it. Cancellation
// (RequestCancellation) writes a durable marker that outranks a clean exit so
// canceled runs never export, and ReleaseFinished removes only ended runs with
// no live supervisor. No record names a path, and signaling checks that the
// pid still has its claimed start time. Rationale:
// devlog/2026-11-23-0752-cordon-restart-recovery.md.
//
// Cross-build handover (handover.go) publishes HandoverFormats, naming each
// on-disk record a kept run depends on, its written version, its accepted read
// range, and its direction (run_to_daemon or daemon_to_supervisor for
// cancel.json and inbox messages read by surviving older supervisors). End
// records write freeside.cordon.end/v2 carrying kind and configuration so
// Export, RecoverCheck, RecoverReview, and ReadLiveTranscript do not strictly
// decode request.json after a run ends; for v1 end records and live runs, a
// header reader decodes only version, run_id, kind, and configuration with
// unknown fields allowed, while the supervisor keeps strict request decoding
// for its own build's launch. Every cordoned run stages its own digest-checked
// copy of freesided in run/tools/ for freeside-commit-plan so replacing the
// installed bundle never breaks a surviving writer. Rationale:
// devlog/2026-12-24-1705-versioned-writer-handover.md.
//
// Export (export.go) turns a proven clean run into the importer's handoff
// using the trusted exporter's walk over the still worktree in the daemon
// process plus the ward's check 7 credential scan. AuthenticateReleasedExport
// checks a released export against Export's record. Why this stands in for the
// ward's exporter VM, and where it is weaker:
// devlog/2026-11-22-2046-cordoned-export.md.
//
// A backend declares its class's four capabilities only after a Suite's Full
// pass is recorded for its ConfigurationDigest (suite.go). Full runs
// `freesided cordon probe` (probe.go, from a copy of the daemon binary) inside
// real cordoned launches against stand-in targets the suite creates, each
// paired with an unconfined positive control so every refusal is the sandbox's
// own. RequireProof first runs the lighter pre-job probe; failure withdraws
// the declaration unless it ended untested (endedUntested). Rationale:
// devlog/2026-11-22-2144-cordon-conformance-proof.md. Both passes stage a
// second run's directory in the runs root (otherRunTarget), named with the
// probe's prefix so Leftovers skips it, and prove the launch can neither read
// a file in its worktree/, config/, or ctl/ nor create one there. No path
// names a task, so one staged run stands for a run of the same task and of
// another. Both passes also include every daemon secret file passed through
// WithDaemonSecrets in their read probes, covering the daemon's SSH key and
// the .probe file inside the host Claude token store
// (<state-dir>/claude-tokens/.probe), which sits inside the state-directory
// protected root.
//
// macOS grants screen-recording and accessibility approvals to the launching
// program (responsible process), which plain runs inherit (hostfacts.go;
// docs/plan.md §5.7, Execution Hosts). While that program holds either, no
// launch starts and suite preconditions fail, with two exceptions: desktop
// classes require both approvals and the console, and the cordoned class
// starts launches charged to themselves and kept from the program's file once
// a full pass on a host's console proves the program's startup approvals don't
// reach them (approvals.go, reachpass.go). Rationale:
// devlog/2026-11-29-1648-approval-reach-measurement.md.
//
// Launches seed from the backend's seeder unless the request supplies one. The
// host launcher (internal/cordonhost) holds no forge credential, so its seeder
// refuses and each launch carries the base streamed by the daemon; under that
// launcher the suite also proves a run can't connect to its socket or write
// its binary or plist (WithLauncher). Rationale:
// devlog/2026-11-26-0409-cordon-host-launcher.md.
//
// Each backend serves one class, cordoned or one of three uncordoned classes
// (NewForClass), setting its rules, suite, and configuration digest. Classes
// share one runs root, so run-ID operations (Recover, Export, ReleaseFinished)
// work on any backend from the run's records. Simulator and combined classes
// drop the CoreSimulator denial; desktop keeps the cordon rules unchanged
// because approvals belong to the launching program and no rule grants them.
//
// Simulator devices run outside the sandbox, invisible to the run-end proof. A
// Simulator supervisor snapshots devices before starting (simdevices.go);
// after the proof passes, whatever the outcome, it deletes devices matching
// the run's name prefix and holds the end while any other newly running device
// remains (simend.go). Writing the intended end first (held.json) lets
// recovery after a dead supervisor finish the step. Baseline, deletions, and
// end state live in <RunsRoot>/.simulator-devices/<RunID>, outliving the run
// directory. Rationale: devlog/2026-11-28-1445-simulator-tag-and-hold.md.
//
// This package provides the launch, recovery, and export halves of a cordoned
// handoff behind its own API. The stage driver calls it through CordonGate
// (internal/exec/stage/cordon.go), adapted and paired with the daemon's token
// read in internal/daemoncompose/cordon_gate.go.
//
// # Antigravity
//
// The Antigravity CLI (agy) holds its own Google sign-in, so the launch hands
// it no credential: it must let the CLI, and nothing the CLI starts, read a
// file. AntigravityReview (antigravity_review.go) runs `agy -p` over a copy of
// the candidate, and AntigravityCall (antigravity_call.go) runs the two account
// calls that start no model turn. Both take these steps:
//
//   - The sign-in's home is a directory under the state directory, outside
//     every run, named by a locator no container volume matches
//     (antigravity_home.go). A launch gets its own writable .gemini holding the
//     home's setup files and a symlink to the sign-in. Settings naming
//     trustedWorkspaces or useG1Credits refuse.
//   - The launch's rules (antigravity_rules.go) add to rules.sb: only a process
//     whose executable is the retained agy may read the sign-in, and only
//     sandbox-exec may start that executable, so a command can't start a second
//     one. They also deny the CLI's configuration names in every directory
//     above the checkout, in any letter case.
//   - Every launch and call first runs the probe under those rules with a
//     stand-in home (antigravity_probe.go). It isn't part of Suite.Full, so a
//     failure refuses that launch and leaves the class declared.
//   - One account call runs at a time under a state directory, whichever
//     process asks, and each first proves that the calls left there ended.
//   - The launch removes repository configuration from its checkout
//     (antigravity_tree.go).
//
// AntigravitySession (antigravity_acp.go) takes the review's steps too, then
// runs `agy acp` with --disable-telemetry and a settings file that grants
// nothing, and relays it through internal/acp: the supervisor's acpFeed is the
// process's stdin and stdout, the relay's records are the transcript, and
// stderr stays apart. The inbox steers a running turn, Cancel sends
// session/cancel before the process is ended, and the relay's turn records are
// written to acp-result.json for the launch to return; a clean exit alone
// proves no turn. Once the process has ended, the feed discards its unread
// input and closes that input only after the relay has read the end of its
// output, so a turn the CLI left unfinished reads lost, never failed,
// whichever pipe closes first. Nothing routes to a session, and it never exports.
// Rationale: devlog/2026-12-17-1940-antigravity-acp-relay.md and
// devlog/2026-12-18-2101-antigravity-feed-close-order.md.
//
// AntigravityWriter (acp_writer.go, antigravity_writer.go,
// antigravity_writer_configuration.go) runs that relay
// over a seeded worktree under a kind of its own, with no inbox and
// acp.EditPolicy. In order, it:
//
//   - Withholds. Repository configuration (the names the review removes, every
//     path a registry names, and every link and target that configuration
//     reaches inside the checkout) moves from the worktree to withheld/ in the
//     launch directory, outside RUN_ROOT, where the rules let nothing the run
//     starts read or write. A link that reaches the whole checkout, .git, or a
//     loop refuses the checkout.
//   - Records its scope. ctl/writer-scope.json names what was withheld, the
//     paths configuration names that don't exist, and the protected path
//     patterns. The supervisor's policy and the export read it.
//   - Stages input files under WriterInputFilesDir in the worktree, because the
//     policy lets the agent read nothing outside it. One named like an
//     instruction file gets a .txt suffix (WriterInputPath). An export never
//     carries evidence-directory files that no source names.
//   - Runs. The policy refuses an edit of configuration, a withheld or missing
//     configured name, a protected path, .git, or an input file, in any letter
//     case. The rules deny creating or writing the configuration names in the
//     worktree, to the CLI and to all it starts. They match paths, so they
//     don't stop a process from moving in a directory that already holds such
//     a name, and they don't cover a path only a registry or a link names. The
//     policy, which allows no command, and the export's check cover both.
//   - Exports a view (withheldView). Withheld entries read from withheld/ and
//     the rest from the worktree, so their content, modes, and links come out
//     as seeded and nothing is ever moved back. A retry reads the same two
//     trees. ErrWriterConfiguration refuses a worktree that holds
//     configuration, an entry at a withheld or missing configured name, or a
//     changed directory above a withheld one.
//   - Hands over. The scope and the result are handover formats, so an update
//     to a build that reads neither keeps no cordoned launch. An export learns
//     the kind from the end record and the launch from the result, never from
//     request.json.
//
// A writer's result has its own file, acp-writer-result.json, which names the
// launch it is for, so a session's acp-result.json never passes for one.
// Export, recovery, and AuthenticateReleasedExport check that result against
// the launch the caller names, and refuse a run that holds one when the caller
// names none. A refusal over a result that names the right launch carries it
// (UnprovenWriterError), so its usage and a sign-out are still recorded. A
// recovery whose export is refused after a proven run carries it too
// (WriterExportError).
// Rationale: devlog/2026-12-19-2032-antigravity-writer-contracts.md and
// devlog/2026-12-24-1400-antigravity-acp-writer.md.
//
// SignInAntigravity (antigravity_signin.go) runs the sign-in at the host's own
// terminal, creates a fresh home, and checks it with a confined model list.
// The executable is pinned by digest in the source (antigravity_pin.go), so a
// new version is a new daemon build.
//
// Facts about agy 1.5.22 (docs/spikes/cordoned-credentials.md and
// docs/spikes/antigravity-harness.md): with the keychain denied it keeps its
// sign-in in <home>/antigravity-cli/antigravity-oauth-token; a renewal stays in
// memory; only `agy acp` takes --gemini-dir, and the other commands find
// .gemini through HOME; signed out, it exits 1 and prints "Please sign in"; it
// takes a review's prompt only as an argument; and it has no switch for
// telemetry outside `agy acp`, so the sign-in, its check, and the session pass
// --disable-telemetry there. No permission action names its web search or
// subagents, which run on Google's side.
// Rationale: devlog/2026-12-17-1045-antigravity-on-cordon.md.
//
// # Seatbelt and sandbox_check
//
// Seatbelt matches resolved paths (a rule on /tmp never matches because the
// kernel sees /private/tmp), accepts backslash escapes in string literals, and
// passes rules to every child with no way to shed them (setuid changes uid,
// not rules). sandbox-exec applies rules only once it runs, so a newly started
// process isn't yet sandboxed. sandbox_check treats every missing path as
// denied, even unconfined, so a proof's tag must exist before anything starts
// and stay until the proof ends, and sandbox_check can't stand in for a read.
//
// # Process Table
//
// From Darwin's <sys/proc.h>: SIDL (1) is a process fork is still creating,
// SZOMB (5) is a zombie, and the P_WEXIT flag (0x2000) marks a process working
// on its exit. sandbox_check can't be trusted for any of these, and a zombie
// reads as denied every path. kern.proc.pid answers an unknown pid with an
// empty entry or EIO depending on release; KERN_PROCARGS2 returns EINVAL for
// an exiting or gone process. The kernel truncates process names to 16 bytes.
// Any process on the account can read another of its processes' environment
// and arguments.
//
// # Responsibility and Approvals
//
// macOS charges screen-recording and accessibility approvals to a program by
// path, though it may identify a program inside an app by bundle identifier
// instead. It charges a LaunchAgent's program to itself and a
// terminal-started program to that terminal. CGPreflightScreenCaptureAccess
// and AXIsProcessTrusted answer for the charged process without prompting.
//
// macOS charges a process started with responsibility disclaimed to its own
// program, so approvals on the agent CLI or a shell reach every run starting
// it. A disclaimed shell's child is charged to the shell only when the child
// is Apple's (such as osascript), and a shell that execs its last command
// becomes that program, charged to itself. The agent CLI passes its identity
// to every child. These were read from which process macOS charges, not
// measured (devlog/2026-12-03-1055-program-approvals.md).
//
// # launchd, Bootstrap Server, and Preferences
//
// launchctl print exits nonzero for an unloaded label. launchd's default
// ThrottleInterval is ten seconds, and bootstrap or kickstart may only
// schedule the job before returning. launchd keeps com.apple.SecurityServer
// (securityd) registered on every host, and TLS trust evaluation needs it.
// From <servers/bootstrap.h>, bootstrap lookup refusals are 1100
// (BOOTSTRAP_NOT_PRIVILEGED, denied by sandbox) and 1102
// (BOOTSTRAP_UNKNOWN_SERVICE, unregistered). cfprefsd writes global
// preferences into the account's home regardless of HOME and outside the
// calling process; obtaining an authorization right from authd can put a
// prompt on the owner's screen. Neither has a safe live target. Apple's
// /usr/bin/nohup calls _vprocmgr_detach_from_console(0) before execvp and exits
// 127 ("can't detach from console") inside a headless LaunchDaemon with no Aqua
// console session.
//
// On macOS 27.2.1 (26B131), launchctl setenv writes to gui/<uid> (not
// user/<uid>), readable with launchctl getenv and launchctl print gui/<uid>.
// launchd refuses domain-environment changes from any Seatbelt-sandboxed
// caller, even under (version 1)(allow default) with no denials: inside a
// launch, launchctl setenv and launchctl unsetenv exit 1 ("Not privileged to
// set domain environment."), legacy launch_msg SetUserEnvironment returns
// EPERM, and launchctl getenv exits 0 with empty output even for variables set
// outside. Because getenv reads empty inside a sandbox, the probe requires
// setenv and unsetenv to exit nonzero while the suite checks outside that
// neither variable changed.
//
// # System Events, AppleScript, and Input
//
// System Events asks for its approval per app and acts with its own. It can
// put an Automation prompt on the screen, and asking it a question that
// touches no app raises the prompt and waits for its answer. When a window of
// an app with no Dock icon had keyboard focus, System Events named another app
// as frontmost, and it may press an element instead of clicking the point.
// osascript refuses with -1743 (no automation consent), -25211 (no
// accessibility), 1002 (no accessibility for keystrokes), or -10004 (no
// privilege). AppleScript reads a string of lowercase letters the way Go's %q
// quotes it. Direct clicks depend on whether the target app is active, and a
// session without the console or with a locked screen has no front window.
// macOS silently drops unapproved input, so capture and posting exit statuses
// reveal nothing (docs/spikes/cordoned-shared-host.md, item 5). Captures use
// the display's color space, so a wide-gamut display reads a solid color
// slightly off sRGB.
//
// # Simulator and xcrun
//
// A Simulator device's first process is launchd_sim, whose arguments name its
// bootstrap file under the device's data directory regardless of device set.
// CoreSimulator also runs per-device helpers outside that tree naming no
// device, plus CoreSimulatorService and SimulatorTrampoline, which outlive
// every device. simctl takes words that name many devices ("all", "booted",
// "unavailable") where it takes an identifier. xcrun exits nonzero with no
// Xcode installed (preventing simctl), caches lookups in an account-writable
// file (--no-cache skips it), and honors inherited DEVELOPER_DIR over
// xcode-select.
//
// # Claude CLI
//
// The Claude CLI reads administrator-managed settings from
// /Library/Application Support/ClaudeCode/managed-settings.json, which outrank
// a launch's --settings. It writes ~/.claude.json atomically via a temporary
// .claude.json.tmp.* file that lives only until renamed, and its exit doesn't
// end the children it started. With no credential, it ends at "Not logged in"
// after its SessionStart hook has run.
//
// Built-in plugins load under --safe-mode, and no one switch turns them all
// off. Each needs its own id set to false in enabledPlugins. Some ignore the
// short id, <name>@builtin, so use the full one, cc-plugin-<name>@builtin. An
// id the build doesn't know is ignored. cc-plugin-sec-default reads only
// managed settings, so a launch's --settings can't turn it off.
//
// The CLI sends the definition of every built-in tool it offers with each
// turn, 24 of them at pin 2.1.346, and --tools names the ones a launch keeps.
// The structured-output tool that --json-schema adds stays without being
// named. A foreground shell command ends at BASH_DEFAULT_TIMEOUT_MS, two
// minutes when unset, unless the call asks for longer, up to
// BASH_MAX_TIMEOUT_MS, ten minutes when unset. A command that outlives its
// limit moves to the background, where the agent polls it one turn at a time,
// and every turn replays the whole context. While a foreground command runs,
// the CLI writes a tool_progress heartbeat to its output every 30 seconds, so
// a long check doesn't read as a stalled run. Rationale:
// devlog/2026-12-17-2245-cut-turns-and-turn-context.md.
//
// # Go Runtime and Pipes
//
// Go doesn't die of SIGPIPE on a write to a pipe other than stdout or stderr
// whose readers are dead; the write fails with EPIPE. os.Pipe sets
// close-on-exec on both ends, so only exec.Cmd.ExtraFiles passes an end to a
// child. macOS pipes buffer at least 16 KiB, so writing a setup token (at most
// ward.MaxSetupTokenBytes, 4096) before its reader starts can't block. AppKit
// requires the process's main thread; since Go runs package init there,
// locking init's goroutine keeps the main goroutine on it.
//
// A process forked while retain copies a CLI inherits the copy's write
// descriptor until it execs. Linux refuses to start a file that any process has
// open for writing ("text file busy"), so there retain blocks forks through
// syscall.ForkLock until it closes the copy. macOS starts such a file, so the
// daemon doesn't hold every fork for as long as copying a CLI takes. Rationale:
// devlog/2026-12-23-1800-retained-copy-fork-lock.md.
//
// # Other Host Facts
//
// confstr's DARWIN_USER_TEMP_DIR and DARWIN_USER_CACHE_DIR name the account's
// per-user temp and cache directories; LookupAccount takes them from confstr
// rather than HOME or TMPDIR, which a test harness or a shell may replace.
// macOS exposes host memory pressure in kern.memorystatus_vm_pressure_level,
// readable equally inside and outside the rule file
// (docs/spikes/cordoned-shared-host.md, item 9). Homebrew moves
// /opt/homebrew/opt/rustup/bin on each rustup upgrade, so a resolved PATH
// entry changes across upgrades. sun_path in macOS's sockaddr_un is 104 bytes,
// including the path and its terminating NUL.
package cordon
