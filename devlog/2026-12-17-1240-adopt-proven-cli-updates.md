# Adopt a Vendor's CLI Update Only After Proving It

Work unit: #4833, plan revision 176 (`docs/plan.md` §5.7, Unattended CLI
Updates). Tier A: it lets the daemon change which agent and Codex CLI binary
a cordoned launch starts, with no person behind the change.

## Decision

The owner of a local `prod` may name Claude, Codex, or both in the `cordon`
section's `adopt_vendor_updates`. The daemon then proves a newer build that
CLI's own updater installed, pins it, and restarts into it. Without the field,
only the owner changes a pin, as before.

`devlog/2026-12-16-0836-refresh-cordon-cli-pins.md` rejected "re-pinning
automatically at start" because it would trust whatever an updater installed,
with no owner looking at it. Two things changed that answer:

- **The owner grants it**, per CLI, in a setting that records who set it and
  when. Nothing turns it on by default.
- **The proof comes first.** That option would have replaced a working pin and
  then found out. Here the working pin stays until the new build has passed on
  this host, so a bad release costs a log line and not the cordon.

Rejected options:

- **Adopting on the signature and version alone.** A real signature also
  covers an old release, and says nothing about whether the new one still
  behaves as the cordon needs.
- **Recording the candidate's results as ordinary proofs.** One failed
  candidate would close a healthy host, and one passed candidate would open a
  host whose running build it never tested. The candidate keeps its results in
  memory. After the restart, the saved configuration earns its own.
- **An execution pause around the switch.** A pause belongs to an operator, so
  the daemon lifting its own could lift theirs. The adoption's record is the
  hold instead: new work is refused while one is draining, saved, or going
  back, and its end is the only thing that lifts it.

## What Stays True

- **Nothing runs unauthenticated.** The vendor's signature is checked on the
  installed file and again on the private copy, before its first `--version`.
- **A version comes only from the program**, run from that copy with no network
  and an empty home. Path names decide nothing. The floor is the newer of the
  pinned build and the newest build an adoption ever served, so a manual
  rollback doesn't reopen the versions between.
- **A build the host moved off stays off.** A build that any earlier `cordon`
  revision pinned, and the current one doesn't, isn't adopted again, whether
  the owner or the daemon moved off it. The owner can still pin it by hand.
- **The save re-checks everything in one transaction:** the policy revision,
  the settings revision, other controls, the host configuration's digest, the
  proof's age, and the installed file. A stored "proved" mark alone saves
  nothing, and an attempt whose daemon stopped before the save starts over.
- **Going back needs authority too.** The earlier pin returns only under the
  same policy revision and only with its copy intact. Otherwise the update
  ends as `unserved`, and the same write withdraws every launch proof that
  wasn't earned on the running build.

## Findings That Shaped It

- **Home-folder writes looked like a changed build.** The installed build's
  check compares the times of every folder above it, and the CLI writes
  `~/.claude.json` constantly, so every long proof would have been thrown away.
  The save finds, hashes, and verifies the build afresh and compares the pin,
  and its folder check stops at the vendor's install root.
- **macOS refuses a lone copy of a bundled Claude executable**, so the version
  check and the offline check run the whole retained bundle.
- **The §5.7 probes needed an automatic form.** Minimal writable state, config
  poisoning, exact resume, fresh-session isolation, crashes, and concurrent
  sessions had been proved by hand for each version. `internal/cordon/clicontract`
  runs them offline against a stand-in provider. Codex has no resume case,
  because a cordoned Codex review is ephemeral.
- **Admission reads a launch proof by adapter, not by CLI build.** The first
  version trusted the update's hold alone. When going back was impossible, the
  hold ended and the earlier build's launch proof still admitted work on a
  build whose own launch proof had failed. An independent review found it
  before the push. Ending a saved update without proof now withdraws those
  proofs, so a later proof must pass before those launches open again.

## Refute-First Record

Three independent reviews ran before the push. The first found the launch-proof
gap above. The second found that an owner's rollback was undone when the bad
build had never finished proving: saving the earlier pin makes a new policy
revision, so the installed build looked new again. The settings history now
answers that. The third found no blocker. Their other findings, each checked
against the code:

- **Fixed:** a failed review launch raised no card; a switch could hold new
  work for 12 hours at a time (now 4, then a 6-hour wait); the confirming
  proof ran under an operator's stop or pause; a home-folder write could still
  discard a finished proof at the save; a `codesign` timeout rejected a good
  build for good; a build that always hung never counted as failed;
  `refresh-cordon` could lose a race with a new attempt; the status had no
  running version; the card and README advised `refresh-cordon` where it saves
  nothing; a host fault, such as a credential in the daemon's environment,
  counted against the build; and a launch that failed its proof after the
  restart held new work for 30 minutes before the daemon went back.
- **Kept:** any cordon setup fault after the restart, such as a missing
  projects folder, goes back to the earlier build. The daemon configures the
  same cordon seconds before it saves the pin, so the fault has to arrive
  during the restart. The result is an authorized earlier build, or a card.
- **Kept:** a daemon started from flags leaves a leftover update's hold in
  place. It can't tell whether its own pins are the ones being confirmed, and
  the hold is the safe side. `daemon/README.md` names the way out.
- **Kept:** one failed proof after the restart goes back at once, with no
  second try, and that build isn't tried again. New work is held meanwhile, and
  the vendor's next build starts afresh.
- **Kept:** a stop, pause, or drain that arrives during a confirming launch
  proof waits for it, a few minutes per launch at most.

## Limits

- Both proofs spend a little of the enrolled subscriptions, twice per update:
  once for the candidate, once after the restart.
- A provider outage during three proof attempts, spread over about seven hours,
  rejects a good build until the vendor's next one or the owner's next save.
- The short window between a launch's pin check and its start is the one
  `devlog/2026-12-16-0836-refresh-cordon-cli-pins.md` describes (#4799). The
  daemon now runs private copies, which the cordon denies writing.
- Every build tried leaves its private copy behind until #4838 removes the
  ones no pin uses.

Revisit when remote hosts adopt CLI updates (#4637), or when a vendor changes
its signing identity or its `--version` output, which stops adoption for that
CLI until the code changes.
