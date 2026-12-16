# Refresh Retains The Approved Codex Before It Saves The Pin

Work unit: #4840. Tier A: the change writes the executable a cordoned
Codex review runs, and it sits in the command that rewrites the cordon's
pins.

## Decision

Chose to make `freesided settings refresh-cordon` keep the private Codex
copy (`<state-dir>/cordon-tools/<sha256>/codex`, mode `0500`, from #4813)
before it commits a changed Codex path or digest, over leaving the copy to
the next proof. An offline refresh can leave hours between the owner's
approval and that proof, and a Homebrew upgrade in between left a saved pin
with no matching bytes anywhere, so the first start failed its proof on a
build the owner had just approved.

The copy comes only from the build the same save has just verified: fresh
discovery, signature, and digest checks run first, the proposal must match
them, and the settings revision and saved pins are checked before any bytes
are staged. A complete copy whose bytes match the digest is reused;
anything else is replaced through `atomicfile`, with the new directory
entries synced. The settings write then repeats the revision and pin checks
and the discovery's recheck, and takes the owned pause in the same
transaction as before. A copy or check failure saves nothing and takes no
pause.

Online, the daemon writes into its own state directory, the one its
cordon configuration reads. Offline, the command writes beside the
canonical database path, and the store opens at that same path, which is
the daemon's state directory in the documented `prod` and `dev` layouts.
A custom installation that keeps its database elsewhere must refresh
online; the README says so. The control payload carries no destination.

Rejected options:

- **Copying inside the settings transaction.** A copy can be up to 1 GiB,
  and holding the writer for it would stall every other write.
- **Accepting a `PATH` candidate or an existing copy as the source.** The
  proof's own recovery keeps those, but a refresh is where the owner
  approves bytes, so new bytes come only from the vendor build just
  verified. An existing copy is reused only when its bytes already match
  the verified digest.
- **Deleting the unused copy a refused save leaves.** It grants nothing,
  since only a saved pin naming its digest leads the proof to it, and a
  rerun reuses it. Retained-copy cleanup stays with #4838.
- **A new flag for the offline state directory.** The issue rules out new
  flags; the documented layouts already put the database in the state
  directory.

## Refutation

An independent fresh-context reviewer tried to prove the change wrong
before commit and found no blocker. It confirmed that the destination
comes from the daemon's own state directory, the bytes from the fresh
discovery, and that a forged proposal, a non-matching file, or a failed
copy commits nothing. Its non-blocking claims:

- **A restart-only refresh makes no copy** for a pin saved earlier by
  `settings set`. Allowed by decision: the contract limits retention to
  a save that changes the Codex pin, and that path's proof recovers from
  the source as before.
- **A daemon without `-state-dir` refuses a Codex change online.**
  Allowed: such a daemon composes no cordon, so the pin could never be
  proved there.
- **An offline database outside the state directory gets an unread
  copy.** Allowed: the README tells that layout to refresh online.
- **An offline run as another account could own `cordon-tools`.**
  Allowed: the README requires running the command as the cordon's
  account, the same rule every offline settings write follows.
- **No decision note.** Disproved: this note was untracked when the
  reviewer read the diff.

## Revisit When

The daemon's state layout separates the database from the state directory
in a documented layout, or retained-copy cleanup (#4838) starts deleting
copies a saved pin may still name.
