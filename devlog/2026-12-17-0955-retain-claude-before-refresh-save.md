# Refresh Retains The Approved Claude Before It Saves The Pin

Work unit: #4845. Tier A: the change writes the Claude executable a
cordoned launch runs, in the command that rewrites the cordon's pins, and
its repair path deletes the staging and damaged copies it makes.

## Decision

Chose to extend #4840's Codex rule to Claude: when `freesided settings
refresh-cordon` changes the Claude path or digest, it keeps the protected
copy from #4830 before it commits the settings revision. Leaving the copy
to the first proof lost the approved build when Claude's updater removed it
in between, which an offline refresh can stretch to hours.

`PinDiscovery.RetainClaude` binds the copy to the discovery that the same
save has just verified: its path, its digest, its layout, and its vendor
signature check. The only source for new bytes is that build. It shares the
check, the repair lock, and the bundle staging with the daemon's own pin
check, so the copy a refresh reuses or publishes is exactly one the first
proof accepts. A bundle is signature-checked in its staged layout before
the rename.

**A leftover copy can't authorize execution.** A refused or interrupted
save can leave a complete copy under its digest. The daemon looks only
under the digest the saved pin names, so a copy under any other digest
is never read. After a refused path-only change the digest is the saved
one, and the copy holds the bytes that pin already approved. Nor does a
valid copy shorten the save: discovery checks the vendor build's
signature and digest again, and the write rechecks the vendor link and
the build's path even when the copy is reused. The saved pin then still
needs a proof at `prod`'s next start before work runs.

When both CLIs change, both copies are kept before the one settings write,
so a failure of either commits neither. The first copy then stays behind
unused, under the rule above.

## Layout Of The Copy

The verified build decides the layout: a build inside an app bundle is kept
as one. A lone copy already under the digest doesn't count for it, because
macOS kills a lone copy of a bundle's executable, and the daemon prefers the
bundle once it exists. The reverse, a verified lone build whose digest
already has a bundle, can't happen: the signature binds a bundle's
executable to its companions, so it fails the vendor check alone.

## Durability

The commit now follows the copy, so the copy must survive a power loss the
committed pin survives. The shared bundle repair synced only the executable.
It now also syncs the two companion files, the staged directories, and the
digest directory after the rename.

## Rejected Options

- **Taking a copy from the saved path, the vendor link, or any other place
  that holds matching bytes.** The proof's recovery does that, but a refresh
  is where the owner approves bytes.
- **Deleting the unused copy.** A rerun reuses it; cleanup stays with #4838.

## Refutation

An independent fresh-context reviewer tried to prove the change wrong before
commit and found no blocker. Replaced bytes, altered or missing companions,
forged pins, a proposal that hides the Claude change, and a failure of
either copy all committed nothing. Both it and the author ran the real
signature check on an installed 2.1.351 bundle: the copy verified, was
reused, and ran. Its claims:

- **No test showed the save rechecks the source when it reuses a copy.**
  Confirmed; a test now moves the vendor link while the kept bundle is
  checked and expects the save refused.
- **The layout rule had an unreachable branch and no test.** Confirmed; the
  branch is gone and a lone copy under a bundle's digest is tested.
- **This note said an unused copy is never looked at.** Confirmed for a
  path-only change and corrected above.
- **The copy lengthens the window in which the recheck can refuse.**
  Allowed: the recheck compares every parent directory, the home directory
  included, so an unrelated file made there can refuse the save. It fails
  closed, the copy adds under half a second, and a rerun reuses the copy.

## Revisit When

Anthropic changes the bundle's signed layout, a documented layout separates
the database from the state directory, or cleanup (#4838) starts deleting
copies a saved pin may still name.
