# Run Onboarding Inside the Running Daemon

Issue #3219. Tier A (`freesided onboard` and its App authority, the keystore,
and the image-build gate). Replaces the stop in #3213's procedure
(`devlog/2026-11-28-1037-prod-onboard-command.md` describes the script that
still stops) for a repository the daemon doesn't serve yet.

## Decision

`freesided onboard` against a database an executing `prod` holds sends its
arguments to that daemon's control socket, and the daemon runs the command
with what it already holds: the App authority writer lock, authority store,
keystore, installation janitor, scheduler, store, and image-build gate. The
running daemon never serves the new project; its next start does. With no
daemon holding the database, `onboard` runs as before.

## Chose the Daemon's Own Authority Over Handing the Lock Across

Releasing the writer lock to the CLI, or letting two processes share it, would
put two janitors and two keystore writers on one App. Running the command in
the process that holds the lock keeps one writer. The two paths share one body
(`runOnboardWithEnv`) and differ only in an environment value that supplies
the store, authority, waits, and builder, so a check added to onboarding
applies to both.

The daemon builds its own image builder rather than taking anything from the
client. The client's tool, state, credentials, and scratch paths are refused
unless they match the daemon's, because the daemon would otherwise run its
tokens through a path its owner didn't configure.

## Chose Refusing a Served Repository Over Re-Onboarding It Live

The daemon fixes its served projects and approved recipes at start. Changing
a served repository's profile, recipe, or installation under running work
would split what admission reads from what the store records. The command
refuses before any write and names the stop-and-start procedure.

## Chose One Command at a Time Over Concurrent Commands

Pending intents and the installation poll are per registration, so two
commands could replace each other's intent and wait on one schedule. A second
command is refused as busy until the first has finished unwinding, including
after its client went away.

## Chose the Daemon's Context for Janitor Passes

A janitor pass that is canceled midway withdraws coverage from repositories
the daemon serves. An on-demand pass therefore runs on the daemon's shutdown
context, serialized and throttled, and the command's own context only bounds
how long that command waits. Interrupting an onboarding can't take coverage
from another project.

## Chose a Deadline on Every Write Over One Deadline After Cancel

Shutdown, the build gate, and the one onboarding slot all wait for the
command, so a client that stopped reading must not block it. A single deadline
set at the cancel lost the final record of any command that took longer to
unwind than the grace, and bounding only writes after the cancel left a
suspended client able to block a running one. Each write gets its own
deadline, 30 seconds while the command runs and 500 ms after the cancel. A
write that misses it ends the stream and cancels the command.

## Departure: the Stop Table Still Lists the Review

The plan asked the stop table to say `scripts/prod-onboard.sh` stops for the
review only in the refused cases. The script stops whenever a daemon holds the
database and the review remains, and `scripts/` is outside this unit, so the
table says what the script does. Moving the script to the running-daemon path
is separate work.

## Refute-First Pass

Confirmed and fixed before commit:

- A client that stopped reading blocked daemon shutdown forever.
- A failed start closed the driver and released the lock without joining a
  command already running.
- Two in-daemon commands could run at once.
- `-install-wait` didn't bound a wait behind a slow janitor pass.
- A canceled command that unwound slowly lost its final record.
- Back-to-back commands could meet the first one's slot before it was
  released; the CLI now reads to the end of the stream.
- After #3829, the daemon's builder would have been refused for naming no
  database. It names the database the daemon opened, so registry retirement
  counts images onboarded this way.
- The in-daemon build had no time limit, so a hung one would hold the only
  build slot and block every served project's rebuild, a pause, and a drain.
  It runs under the same bound as the daemon's other builds.
- The pending wait relied on the daemon's scheduler to end it. It now ends at
  the intent's own expiry even when the scheduler loop has exited.
- `-recipe` naming a pipe or a `/dev` path would have read the daemon's
  descriptors or blocked a handler nothing joins. Both are refused.
- A wait requested a janitor pass every two seconds, each minting and
  revoking a token per installation, for up to a day. Running out of GitHub
  quota withdraws coverage from served projects. After the first pass, a wait
  requests one at most every 15 seconds, inside the plan's two-second floor.
- A client that stopped reading without hanging up (a suspended terminal)
  blocked a stream write that only cancellation bounded. During a build the
  progress log writes under a lock the build's steps take, so even the
  build's time limit couldn't end it. Every write now has a deadline.

Disproved by a check:

- A new name for a served repository, or a served name with another
  repository ID, reaching activation: the mint verifies both against GitHub's
  answer (`internal/publish/mint.go`).
- Concurrent intent and janitor writes losing an update: both are
  compare-and-swap inside one document update.
- Arming the poll from the command racing the scheduler: it is one store
  transaction.
- A build starting after a pause was requested: the build registers its
  running work only while new work is open, and a pause or drain waits for it.
- The refactor changing the stopped path: the code before and after it ran
  400 generated cases (812 commands) against a fake GitHub and a container
  tool that always fails. With no daemon holding the database, stdout, stderr,
  errors, the authority file, trust profiles, audit and settings counts, and
  the poll schedule matched. With one holding it, the only difference is that
  the lock is now reported ahead of an unreadable recipe or source, because
  whichever process runs the command reads them.

Declined:

- A pause or drain that starts during an installation wait doesn't stop the
  steps after it. They start no build (`RunBuild` re-checks), and a restart
  cancels and joins the command, leaving a state the same command reruns.
- A `-recipe` path spelled `/DEV/fd/N`, a huge recipe file, or one swapped for
  a pipe between the check and the read: the caller is the operator, who
  already chooses what the daemon reads.
- The requested passes while `AwaitAllowsRepository` polls: bounded to a
  minute.
- A failed requested pass withdrawing coverage until the next one: a
  scheduled pass that fails does the same.

Found, not fixed here:

- A cordoned run can connect to the control socket, which plan §5.7 denial 4
  says it must not: the rules deny sockets only under the protected roots,
  and this one sits in `/tmp`. The gap predates this unit (pairing codes, run
  settings, and task submission are already behind that socket) and the fix
  belongs in `internal/cordon/`, outside this unit. Reproduced under the
  rendered rules and filed as #3832. Until it lands, `/onboard` is one more
  route such a run reaches.

Allowed by decision:

- The daemon runs git in a directory the client names with `-source`. The
  socket admits only the daemon's own user, who can already run the same
  command with the daemon stopped. That reasoning doesn't cover a cordoned
  run, which #3832 has to keep off the socket; the hardened git plumbing in
  `verify.ReadRecipeAtCommit` limits what the read runs.

## Revisit When

- A start no longer fixes the served projects: the served-repository refusal
  can then narrow.
- `scripts/prod-onboard.sh` moves to the running-daemon path: the stop table's
  row goes with it.
