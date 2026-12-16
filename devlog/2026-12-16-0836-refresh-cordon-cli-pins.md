# A Changed CLI Pin Fails The Cordon's Proof, Not The Daemon's Start

Work unit: #4731. Tier A: the change decides which agent and Codex CLI
binaries a cordoned launch may start, and the command that rewrites those
pins.

## Decision

An unavailable agent CLI or an unrecoverable Codex pin no longer
stops `prod`'s start. The daemon builds its cordon configuration
with a lenient pin resolution (`cordon.NewDaemonConfig`), composes its
driver, and lets the cordon's conformance pass fail on the `agent CLI
pin` or `Codex CLI pin` check, which names the path, the cause, and the
remedy. The host then declares no cordon capabilities, so work that needs
the local cordon holds under `proof_not_current` and never falls back to
the ward, while ward work and other proved hosts go on. The host
launcher keeps the strict `cordon.NewConfig`.

The owner chose to keep #4813's recovery when Homebrew replaces or
removes the source. Proof and launch check the retained Codex executable.
Only bytes matching the approved digest can repair it, first from the
configured source and then from `PATH`. Requiring the original package
would interrupt work even when the approved build is still available.
The restarted proof retains a newly approved build under its own digest
and leaves older copies available to running processes. Restart status
reports the source path and digest so the command can compare them with
the saved settings. The execution path stays in the proof configuration.

Chose a failed proof over a failed start because vendor updaters replace
these binaries routinely, and a driverless `prod` also stopped every ward
task that never touched the cordon. Malformed settings, a missing
`projects` directory or protected root, and a failure to record the proof
stay fatal: none of them is routine drift, and each would otherwise let
the daemon run on settings nobody checked.

Rejected options:

- **Re-pinning automatically at start.** It would trust whatever an
  updater installed, with no owner looking at it; the issue's non-goals
  rule it out.
- **An "unavailable" pin state in the configuration.** The proof's
  failure already holds exactly the work that needs the cordon, so a new
  state would add a second path to the same hold.

## Pins Are Checked At Every Launch, Not Only At The Pass

The pin check runs first in the suite's preconditions, again in an
attended launch before the approval probe starts every pinned program,
and again in each writer, Claude review, Codex review, and check just
before the run starts, after its preparation. A pass is a point in time
and an updater can replace a binary at any moment after it, so the last
check before the start is the one that keeps a changed binary from ever
receiving a credential. Both pins are in the configuration digest, so a
pass or a standing adapter binding recorded under old pins never applies
to new ones (`TestAStandingCordonedProofAppliesAtStartOnlyOnItsUnchangedHost`
covers the binding). The all-program approval rule from #3912 and #4422 is
unchanged; #3988 owns narrowing it. The check reads the file by path and
the start then runs that path, so a concurrent run that can write the
install root could still swap the file inside that short window.
Follow-up: #4799.

## The Refresh Command

`freesided settings refresh-cordon` finds the installed build of each
configured CLI through one fixed vendor link and install root each:
`~/.local/bin/claude` inside `~/.local/share/claude/versions`, and, only
when a Codex CLI is already pinned, `/opt/homebrew/bin/codex` inside
`/opt/homebrew/Caskroom/codex`. It refuses a target outside the root, a
file that isn't a regular executable, and one that changes while it is
checked and hashed, and it never runs a candidate.

A cordoned run uses the daemon's account and the rule file allows it to
write both install roots and both links, so a path proves nothing: a run
could plant a build there, change the pinned file to force a failed
proof, and wait for the owner to refresh. The command therefore also
requires the vendor's Developer ID signature (Anthropic, team
`Q6L2SF6YDW`; OpenAI, team `2DC432GLL2`), checked by `codesign` against
a Developer ID requirement on the same file it hashes. The identity,
modification time, and change time of the file and of every directory
above it are compared around both reads, so a rename anywhere on the
path that hands `codesign` a different file fails the refresh. `codesign`
reads the signature without running the build.

The team check alone accepted the installed `codex-exec-server` and
`codex-code-mode-host` helpers. Requiring the signed identifier as well
accepted the installed `codex` and `com.anthropic.claude-code` binaries
and rejected both helpers. No candidate ran during this check.

An attended pin refusal also updates the host condition from the
latest proof. Other attended errors still require no proof. Only
the local notice recommends refreshing the daemon's pins. An
unresolved agent path with a colon in its directory stays out of
the launch PATH so an unavailable symlink cannot stop the driver.
Proof also refuses a matching file in that directory, since launching
without the configured directory would change program lookup. A pin
failure during a scheduled proof invalidates its generation so it
cannot publish an earlier observation as a new pass.

Chose the signature over denying cordoned writes to the install roots,
because a new deny changes what the class's conformance pass has to prove
and still leaves each parent directory a run could swap for a link. A run
can still plant an older build the vendor really signed; the owner sees
its version in the path before confirming (unless they pass `-yes`), and
the proof and the live checks run against it. Chose fixed sources over a `PATH` search, which
adds more run-writable places without adding a check. Chose an owner
confirmation, or an explicit `-yes`, over saving silently, because the
pin is the authority over which binary gets the credential.

The save re-reads the installed builds and refuses when they differ from
what was shown, and it refuses inside the write when the instance settings
revision moved, so a concurrent change never leaves a partial or stale
write. When `prod` executes, the same write takes an execution pause; the
command later resumes only a pause whose history since its revision is
its own request followed by the daemon's release, so it never clears an
operator's or a deputy's pause. Chose the existing execution pause over a
new maintenance mode because it already drains running work without
canceling it and restarts the daemon; ownership was the only missing
piece. It refuses under another pause, an update drain, or running start
checks rather than waiting on or overriding them.

Review found that a second pause request could succeed without leaving
a revision. Recording the current state again lets the operator keep
the pause even after the daemon has released it. The save checks for
maintenance even offline or without an executing driver. It compares the
proposed original pins to the saved ones so a partial request cannot
remove or enroll Codex. A refresh with unchanged pins reports the
running daemon's execution state.

Pin reads open without blocking and check the open file's type before
hashing. A named pipe could otherwise stall startup or refresh. The
second ancestry check follows hashing so a directory replacement during
either signature verification or hashing invalidates the result.
Discovery also resolves the vendor link again because an updater can
retarget it while leaving the old build and its parents untouched.
The command quotes filenames to keep control characters out of the
confirmation prompt. A superseded proof counts as pending.

An inaccessible CLI or a link loop could still prevent startup. Only
the daemon can defer resolution of a clean, absolute agent path. Proof
and launch recheck that path before reading the file. The launcher
still requires successful resolution during configuration.

Review traced the same pinned file into Claude model discovery. Its
blocking open could hold all dispatch on a named pipe even after the
cordon refused the file. That reader now opens nonblocking too. A
signed agent build whose directory contains a colon cannot become a
launch PATH entry, so discovery refuses it. The save rechecks both
vendor links and both sets of file and directory identities together
inside the transaction. This catches an updater moving the first
link while the other vendor's signature is checked.

An agent link redirected to an unusable launch directory fails proof
without stopping the driver. A failed launch pin check withdraws a
standing declaration and records the failure, including when the pin
changed during preparation. If the daemon already restarted before
the resume request, the command checks that response directly.
The retained Codex path remains under the trusted state directory.
The daemon creates regular copies there. A symlink substituted inside
that protected directory still fails configuration validation.

An execute bit for another user does not establish that the daemon
account can run a vendor build. Refresh checks the account's access.
Review also traced unbounded reads from writable install roots into
startup and Codex recovery. The pin readers use the Codex usage
reader's 1 GiB limit for vendor binaries and check the original size
against the bytes read. An oversized replacement cannot fill the
state volume while the daemon checks whether it matches.

The report keeps three facts apart: the saved revision, whether the
restarted `prod` executes and which pins it runs, and the proof under
those pins (`passed`, `failed`, or `pending`).

## Verification

The recovery test rejects an unapproved replacement, recovers matching
bytes, checks the reported source, and verifies both retained digests
after a pin change. Startup with a missing or changed agent CLI or an
unrecoverable Codex build composes with a failed, named proof.
A binary replaced before or during
preparation starts nothing for writers, both review vendors, and checks,
and reaches no credential; discovery refuses targets outside the root,
non-executables, unsigned builds, and dangling links; the refresh
refuses without a section, under a concurrent settings change, and after
the install moved; the pause is taken in the save's write and only the
owned pause resumes; the restart follower reports a pass, a failure, and
other pins, and an interrupted wait names the recovery. The live suites
did not run: `prod` and the vendor pins were left unchanged.

Revisit when either vendor changes its install layout, or when #3988
narrows the approval rule.
