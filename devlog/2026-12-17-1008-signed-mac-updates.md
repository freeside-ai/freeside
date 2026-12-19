# Signed Mac Releases and the In-App Update

Scope: #2939, under plan revision 173
(`2026-12-17-0827-optional-signed-distribution.md`). Tier A: it adds code that
signs releases, accepts an untrusted download, and replaces the app and its
database.

## Owner Decisions on Distribution

The owner settled the two questions that note left open:

- **Distributor:** the owner, under their personal Developer ID.
- **Key custody:** the Developer ID signing keys, the Sparkle signing keys, and
  the Apple notarization credentials stay together in a separate account that
  runs no agents, on a Mac where agents can't get admin rights without a
  password. The owner starts every signing run by hand. Signing doesn't run in
  CI.

The owner first asked for one dedicated signing Mac, and changed that to a
separate account on 2026-12-19. They have no spare Mac without agents, and
buying one is more than releases for their own machines need. The account keeps
the keys away from the agents. It doesn't stop an attacker who gets the
administrator password or uses a macOS flaw. Three alternatives lost:

- **The everyday account:** every agent that runs there could use the keys once
  the keychain is unlocked.
- **CI signing:** it would hand the Apple keys to GitHub and to each action the
  workflow runs.
- **Splitting the Apple and Sparkle keys:** an in-app update needs both, so one
  breach wouldn't be enough, but the release tools would have to change.

This records policy only. It authorizes no use of those credentials, and no
signing, notarization, release, install, production change, or merge.

## Decisions

**Chose Sparkle for reading the feed only, over its installer.** Sparkle's
installer can finish on quit, with no drain, checkpoint, or undo. The app calls
only the information check and refuses every later step Sparkle offers. A signed
fixture feed showed that the pinned version, 2.10.1, authenticates the feed and
passes our extra fields through in that mode. It never verifies an archive it
didn't download, so the app checks the archive itself, against the same pinned
key.

**Chose one shared transaction over a second update path.** The installer's
drain, checkpoint, swap, and undo moved into `mac-update-transaction.sh`, which
the source installer and the release helper both run. Two copies of the undo
rule would drift, and that rule decides whether a database is replaced.

**Chose a helper outside the app over one inside it.** The update replaces the
bundle that the helper ships in, so the app copies the helper into the private
operation directory and starts the copy. It is a shell script sealed as a
resource, not nested signed code, so the plan's "sign the update helper" is met
by the app's seal. The running app's signature covers the copy's source.

**Chose the app's own executable as the release LaunchAgent's program.** A
source install writes its listen address into the LaunchAgent plist. A
notarized bundle can't be edited, so its sealed plist runs
`FreesideMac daemon exec`, which reads the address from the app's preference and
replaces itself with `freesided`. launchd still owns the daemon, and the daemon
still never updates itself.

**Chose a separate launcher build for hosts over reusing the app's daemon.** A
host must read a release sequence sealed in the launcher. Putting it in the
app's daemon would change its bytes on every release, so every update would
restart an unchanged daemon.

**Chose "Finish Checking" over guessing after an interruption.** The helper
holds a lock for the whole operation. An unfinished status with a free lock is
an interrupted update. It blocks a new one until the shared recovery settles it,
because only `undo-update` may say the old database can come back.

**Chose to require the key rotation release to be signed by the old key.** An
installed copy knows only the key it shipped with. One release carries the new
key under the old signature; the next is signed with the new one.

## Trust Boundaries

- **The feed host is untrusted.** One unverified or unchannelled entry refuses
  the whole feed. Values that name the app, team, architecture, or order are
  compared with the installed app's own sealed values, never adopted.
- **The archive is untrusted until its length, digest, and signature match.** It
  is then unpacked privately and refused if anything leaves the bundle.
- **The staged app is untrusted until Apple's checks pass.** The helper requires
  the pinned team and identifiers, notarization with a stapled ticket,
  Gatekeeper's acceptance, the hardened runtime, and an `Info.plist` that
  matches the request before any of it runs.
- **The operation directory is trusted.** It is owner-only. Anything that can
  write there as the operator can already replace the app.
- **A host gets no authority from the feed** (#4635).

## Refutations

Confirmed, and fixed:

- Sparkle accepts an unsigned or badly signed feed again after a failure period,
  20 days by default. A release sets that period to 0, which turns the recovery
  off, and the app also refuses any entry that isn't marked verified.
- A symbolic link to a missing path outside the bundle passed the first unpack
  check, because Foundation returns an unresolved link unchanged. The check now
  refuses a link it can't resolve.
- Testing the helper's lock to see whether it had started could take the lock
  first and make the helper exit as busy. The app now waits for a new status
  file instead.
- Two quick clicks could start two feed reads, or confirm a forced update. One
  operation starts at a time, and "Keep Waiting" takes the first button's place.
- `ditto` wrote extended attributes into the archive as files beside the app,
  which the unpack check refuses. The driver leaves them out.

A fresh-context review of the finished change confirmed these, now fixed, each
with a regression case unless it says otherwise:

- A drain outlives a daemon that stops, and the same build never lifts it. The
  helper took a stopped daemon for a lifted drain and forgot it, so the daemon
  would have started no new work after its next start. The helper now keeps the
  record and offers Finish Checking. It doesn't block a later update, because a
  daemon that can't start must stay replaceable.
- A source install has no Finish Checking, so a terminal install stopped partway
  left no way on. Running `install` again now settles the first one.
- `lockf` could die while the helper ignored the same signal, which freed the
  lock under a running update. The helper now holds the lock itself, and
  everything it starts inherits it.
- A second stop signal, which a process group and the helper can both send,
  could start the undo again inside itself and exit before the first pass
  finished. CI on Linux showed it. The undo now ignores further signals.
- Recovery ran the staged app's rename tool after a signature check alone. It
  now prefers an installed release, and the staged app must pass every check.
- The menu hid that an undo had discarded changes.
- An app downloaded in a browser kept its quarantine mark once installed. The
  helper clears it after Apple's checks pass. Only a stand-in covers this.

A second fresh-context review of those fixes confirmed these, each now fixed
with a case that fails without the fix:

- The helper checked the architecture with `lipo`, which is only a developer
  tools shim on a Mac without Xcode, so every release would have been refused
  there. It now reads the architecture from `codesign`. The suite's stand-in
  had hidden this.
- An interrupted undo told the previous app from the failed one by the digest
  of the unsigned daemon, which two releases of the same sources share. The undo
  could then never finish. The checkpoint now records the previous app's inode.
- The menu learned of a drain left behind from the last run's status, which the
  next check or download discarded, along with the only control that lifts the
  drain. It now reads the durable record.
- The suite still passed without the daemon's own signature, runtime, and
  architecture checks, the check of which build answers, the cancel check
  after the drain, and the signal handler. Each now has a case.

A third fresh-context review found no blocker. It confirmed these, each now
fixed with a case:

- A source build signed by the release's own team always has bundle version 1,
  so `install` refused a first release with sequence 1 as "the same or newer".
  It now compares sequences only with an installed release.
- A release with the same daemon skipped the check for another update's drain,
  swapped the app, and could then never be confirmed. It now refuses first.
- Fourteen of the helper's guards, including the two above, now each have a case
  that fails when the guard is removed.

Two more came from repeated test runs:

- The helper sometimes refused a good release, because `grep -q` closed the pipe
  that `codesign` was still writing to. It now reads the whole output first. No
  case forces that timing.
- The app's lock could outlast its release when another child was starting at
  that moment and held a copy. The app now unlocks explicitly. No case forces
  that timing either.

Disproved by a check:

- "The helper dies with the app that started it." A child started the same way
  outlived its parent's exit.
- "The refactor changes the source installer." Its regression suite gives the
  same results before and after the move.
- "The feed that the driver writes may not be one Sparkle accepts." A feed and
  archives signed by Sparkle's own tool with a throwaway key were read by the
  app's adapter, matched the pinned key, and were refused after one byte range
  changed.

## Known Limits

- Fixtures stand in for Apple. Signing, notarization, stapling, Gatekeeper, the
  LaunchAgent of a notarized app, the quarantine mark of a first install, and a
  live update with pairing and recovery need the owner's authorization and an
  isolated Mac. No release is proved until that evidence exists.
- The checkpoint is taken after the drain. An undo discards what the old daemon
  recorded between it and the swap, as #3108 accepted.

## Revisit When

- Sparkle is upgraded: repeat the feed fixture, since the split relies on how
  2.10.1 treats an information check.
- A second signer or CI signing is proposed.
- People other than the owner are about to install releases: weigh a Mac that
  runs no agents, or split keys, again.
