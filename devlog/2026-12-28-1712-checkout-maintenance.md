# Require Exclusive Host Control Through Checkout Maintenance

For #5087, keep the executor disconnected from production. A clean scan
and a Git lock cannot detect an open editor, a launch in progress, or a
branch deleted and recreated at its old commit. Require a protected host
lease that rules out those cases before acting and through observation.
Only disposable fixtures supply that guarantee today.

Use a private Git directory with bounded copies of loose objects. Running
Git in the checkout would give repository settings a chance to select
helpers or change which files and refs Git sees. Refuse layouts that
cannot be reproduced exactly. Check the raw files and staged entries
separately. Keep the branch when removing its linked checkout.

Authenticate bytes before unpacking and bound inflation and delta results
before handing them to Git. Seed a second private repository only from
the declared prerequisites. An unrelated local object must never fill a
hole in an incoming pack. Prove the target graph and both ancestry
relations before installing any objects. A conditional update uses only
the registered comparison, independent of advertised names.

## Refutation

- Disposable tests disproved that an unchanged index or clean status
  suffices. They preserved a hidden edit, an index-only edit, and ignored
  user data. Hook and helper tripwires stayed untouched.
- Replaced paths, a sibling using the branch, withdrawn proof after
  admission, and a moved base during import all prevented completion.
- Digest-valid corrupt packs, excess objects, a missing target, and a
  mismatched merge left the local object count and base unchanged.
- Interrupted deletion left the registration visible. Interrupted import
  left the old base intact. Neither result settled the attempt.
- Review confirmed that a worktree reflog can be the only reference to
  a detached commit. Require its tips to belong to the merged history.
  Check Git's owner execute bit and reject control bytes in symbolic
  HEADs because a truncated name could hide occupancy.
- A loose ref may occupy a requested directory prefix or vice versa.
  Neither layout has the exact requested ref. Continue inspecting the
  base in both cases.
- Reproduced a missing blob escaping an unrooted integrity check. Require
  connectivity from each commit used as evidence. Also reproduced a
  staged deletion of an empty file hidden by intent-to-add. Compare the
  cached diff with those entries invisible as well as checking the raw
  index entries.
- A clean cached diff can retain conflict stages in the index's
  resolve-undo data. Include those entries in the comparison so the
  worktree remains available for recovery.
- Reproduced loss of a macOS resource fork with an unchanged Git blob.
  Refuse deletion or ref replacement when extended attributes are
  present or cannot be inspected. Git cannot prove that data redundant.
- A replacement ref made the registered clone see a parentless commit
  where the isolated verifier saw a descendant. Refuse replacement refs
  alongside grafts so both views agree before a base update.
