// Package cordonhost serves cordoned launches from a host launcher (a
// freesided LaunchAgent in a run account's desktop session) to a client on the
// same machine or, through a Forward, on the daemon's host (docs/plan.md §5.7,
// Execution Hosts). Client exposes *cordon.Backend's operations and its
// suite's two passes so the daemon's gate drives remote launches like local
// ones; Server runs each operation on a real backend.
//
// # Protocol
//
// Each frame is a 4-byte big-endian length followed by a strict-JSON body of
// at most maxFrame bytes carrying only its kind's fields. Each operation uses
// its own connection: client hello, launcher hello, request, then reply. A
// launch or check seed follows its request, a launch's input files follow its
// seed, and a clean run's export follows the reply reporting it (each a tree
// stream; see Seeds, Input Files, and Exports). Suite
// record frames, each answered by a recorded frame, may precede the reply.
//
//   - Build handshake: the version is the launcher build (a hash of the
//     launcher's source closure, carried as launcher_build). Both sides decode
//     hello leniently so it can name a different launcher build, and refuse
//     mismatches with ErrBuildMismatch before anything else crosses (no token
//     crosses before a matching hello). A launcher answers a mismatch with a
//     launcher-build-only hello and closes; BuildMismatchError carries that
//     launcher-chosen string for display only (it decides nothing). Older
//     launchers that sent build instead of launcher_build, or refused with a
//     code, leave their launcher build unknown.
//   - Launcher hello: carries each served class's configuration digest, run
//     account, host facts (desktop session, whether the serving program holds
//     screen-recording or accessibility approval, and whether a pass covers
//     them), and memory pressure. Omitting coverage reads as not covered.
//   - Token: crosses once in the launch frame; both sides clear their copy
//     once wrapped or written, and the launcher hands it straight to the
//     backend.
//   - Instructions: the launch frame carries the operator's host
//     instruction, and the launcher's backend composes the launch's
//     instruction file from it and the worktree it seeds.
//   - Runner class: launch and suite frames name their class (the launcher
//     refuses a class it holds no backend for); operations keyed by run ID
//     name none.
//   - device_hold: reports what holds a Simulator run's end. The client
//     validates reason and device IDs; they feed the notice and decide
//     nothing.
//   - leftovers: lists remaining runs (including staged seeds) and devices on
//     a lost host, and answers Holds on the host itself. If reads fail, the
//     host marks the report incomplete while still naming what it found so the
//     daemon can cancel it. The client validates IDs and refuses missing lists
//     because complete, empty reports clear lost.
//   - read_transcript: reads a byte range of a running writer's transcript for
//     live view. Both sides cap ranges at MaxLiveTranscriptReadBytes, the
//     client refuses longer replies, and the daemon's tailer scans the
//     untrusted bytes before any leave it.
//   - check: crosses like a launch without a token. Its end carries the
//     untrusted output tail capped by the request (at most MaxCheckOutputBytes
//     to fit one frame). Check recovery never exports.
//   - message: delivers an operator message (run, ordinal, command ID, text)
//     to the shared cordoned inbox; the reply is empty once taken. The client
//     rejects bad shapes before dialing (including invalid UTF-8, which JSON
//     would rewrite). Neither side logs the text or puts it in an error.
//   - antigravity_call: runs one Antigravity account call (a model list or a
//     usage reading) on the host's own sign-in. The frame carries the home's
//     locator and the operation's name, and the reply an exit code, at most
//     cordon.MaxAntigravityAnswer of output, and whether the CLI said it is
//     signed out. No credential or home crosses, and no frame starts a sign-in:
//     `freesided cordon antigravity-sign-in` runs it at the host's console.
//   - antigravity_writer: crosses like a launch, with the seed and input files
//     after it, and no token: it carries the ACP writer launch the daemon
//     derived, the prompt, the home's locator, and the protected paths. The
//     launcher checks the prompt and input list against that launch before it
//     reads the seed. The client checks the evidence in
//     a launch's end, an export, or a recovery against its own copy of the
//     launch, never the reply's, and a receipt keeps that evidence so a replay
//     with no launcher is checked the same way. A refusal over the launch's own
//     evidence carries it back, checked the same way.
//   - started: a run the host has received but not yet claimed answers with
//     ErrRunEndUnproven, never "no", for every kind of launch, so nobody reads
//     a launch still preparing as one that never ran.
//   - Refusals: cross as codes that the client maps back to backend errors
//     (protocol.go, tested in protocol_test.go), so the gate classifies remote
//     refusals like local ones. Typed errors carrying fields are
//     *ScanRefusalError (client supplies its own reason because the host's
//     names an export item), *BlockedError (for the requested run), and
//     *ConformanceFailure (check and reason, joined with ErrConformanceRecord
//     when its record wasn't written).
//   - End reports: the client refuses any end no backend reports. Failed ends
//     carry transcript and stderr, each bounded at
//     ward.MaxFailureTranscriptBytes, saved under the client's scratch root
//     for the gate to screen; a clean exit's transcript stays on the launcher
//     except as export evidence or live-view reads.
//
// # Seeds
//
// A host holds no forge credential, so the launcher's backend has no forge
// seeder (NoForgeSeeder refuses). The client seeds each launch's base on the
// daemon's host with the daemon's seeder, or with the seeder a launch or a
// check brings (.git included), and streams a tar of directories, regular
// files, and symlinks bounded at 1 GiB and 1<<20 entries. The launcher stages
// it under its seed root via os.Root and seeds the run with the launch's
// Seeder. Sparse entries, which extract bytes the stream never carried, are
// refused in any tree.
//
// # Input Files
//
// A launch frame lists its input files by name, digest, and size. The client
// stages them from the daemon's blob store under its scratch root with
// cordon.StageInputs, which checks each file's size and digest, before it
// dials, so bytes that don't match cross to no host. It then streams that
// directory as a second tree after the seed. The launcher refuses a list
// task-attachment validation refuses, and admits from the stream only the
// listed files and their parent directories, each as the type the list
// implies, within the listed total (inputRules). It stages them beside the
// seed and hands the launch the list with those bytes as its source, so the
// host's backend checks size and digest again as it stages them into the
// launch's given/inputs/. A refusal crosses as the launcher's own; the staged
// copy goes with the staged seed. The client removes its own copy when the
// launch returns, and ReleaseFinished removes one a daemon restart left.
// Rationale: devlog/2026-12-09-1959-cordoned-input-files.md.
//
// # Exports
//
// On Export and a recovery that ends exported, the launcher runs the backend's
// own Export, which refuses a run with no proven clean end before it reads the
// worktree, and streams the export directory after the reply. Export and
// recovery for one run serialize on the launcher so recovery never deletes an
// export another connection is writing.
//
// The client receives the stream as untrusted input (receipt.go), matching the
// ward's exporter VM archive rules: bounded at 4 GiB streamed, 2 GiB
// extracted, and 10,000 entries, unpacked via os.Root into
// <ExportRoot>/<runID>/.receiving (directories and regular files only). It
// validates manifests (at most 64 MiB), runs the export credential scan, makes
// the tree durable, renames it to export/, and writes a receipt binding run,
// base commit, and three member digests. Refused or cut receipts are removed:
// content refusals return ErrExportRefused (ending the run refused because
// asking again brings the same bytes), while cut streams retry. A recorded
// receipt is returned locally without dialing, so a restarted daemon finds it;
// AuthenticateReleasedExport checks only that record. ReleaseFinished removes
// the launcher's run directory and the local receipt. The client removes only
// the names a receipt puts in a run's directory, and refuses a directory that
// holds any other.
//
// # Disconnects and Records
//
// Disconnecting mid-launch or mid-check (as on daemon shutdown) leaves the run
// running; only a cancel frame cancels it, and a restarted daemon recovers it.
// Every other operation ends on disconnect. For message, disconnecting leaves
// the message waiting and the client's error wraps none of the refusals, so
// the daemon keeps it to offer again. Suite records cross on the operation's
// connection (ConnectionRecorder, carried in the suite's context), so a
// pre-job probe's withdrawal crosses on its launch connection. The client
// checks each record against the hello's digest for that class before its
// recorder keeps it; no answer within recordTimeout fails the step and leaves
// the class undeclared on the launcher.
//
// # Forward
//
// The daemon reaches a named host's launcher via Forward: `ssh -N -L` with a
// fixed option set pinning the host key in a single-key known-hosts file,
// using the daemon's key (EnsureDaemonKey, under the state directory). The
// forward moves bytes only: hello still enforces build match, and a dropped
// forward mid-launch behaves as a disconnect, leaving the run running.
//
// # Install
//
// CheckInstall refuses to serve from an install the run account could change,
// or from a socket a run could reach. While any work runs, the launcher holds
// a power assertion keeping the host from idle sleep.
//
// # OpenSSH and macOS Facts
//
// Forward and key tools rely on OpenSSH behavior. ssh expands ~ from passwd,
// not HOME, so only -F none (skipping user and system configs) with explicit
// known-hosts and identity files keeps ~/.ssh out. ssh splits unquoted -o
// values on whitespace, expands % and $ in these paths, and treats : in -L as
// a separator; ClearAllForwardings clears -L forwards too. ssh binds an -L
// local socket only after host authentication, and ExitOnForwardFailure exits
// on bind failure; StreamLocalBindUnlink replaces stale sockets, and
// StreamLocalBindMask=0177 sets mode 0600. ServerAliveInterval and
// ServerAliveCountMax end a session when the host stops answering.
// HostKeyAlias looks up the host key under that alias regardless of dialed
// address. ssh-keyscan is unauthenticated, so pinning it is trust on first
// use. OpenSSH prints fingerprints as "SHA256:" plus unpadded base64 of the
// key blob's SHA-256; an ed25519 blob is a uint32 length and type name then a
// uint32 length and the 32-byte key.
//
// macOS Unix socket paths must fit the sun_path limit cordon describes.
// Keeping a Mac from idle sleep takes an IOKit power assertion, which needs
// cgo; a host that sleeps mid-run stalls the run.
//
// Tier A: the launcher carries a launch's token and reports the end the
// daemon's gate trusts, and the client admits the export the importer reads
// and the report that clears a lost host. The forward holds the daemon's SSH
// key and decides which host key the daemon trusts.
//
// Rationale: devlog/2026-11-26-0409-cordon-host-launcher.md,
// devlog/2026-11-26-0848-cordon-host-export.md, and
// devlog/2026-11-28-1006-named-host-forward.md.
package cordonhost
