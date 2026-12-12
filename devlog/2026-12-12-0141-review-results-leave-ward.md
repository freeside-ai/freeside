# Review Results Leave Ward, Split From Their Containers

Chose to move what a review run leaves behind, and every check on it, into
`internal/reviewjournal`, and to split Ward's review provider into a
reading half that moves and a container half that stays, for #4689. This
is the review part of the move that
`devlog/2026-12-11-1652-runner-types-leave-ward.md` split out: the
outcomes live on after Ward (tracker #4634) is gone, and a cordoned
review's source and the transcript API shouldn't compile a VM runner to
read one.

## The Provider Split

Ward's `reviewProvider` had 25 methods that mixed two jobs. Seven interpret
a finished run: its source label, its topology version, the two evidence
versions, the failure message, the usage, and the findings document. They
are now `reviewjournal.ReviewReading`. The other 18 build and watch a
container and stay in Ward, whose interface embeds the reading.

- **Embedding, not a second lookup.** A Ward provider is its reading plus
  container methods, so the two halves can't disagree about which source
  or topology version they are.
- **Two lists, one order.** Retained decode needs every reading without
  Ward, so `AllReviewReadings` repeats Ward's provider list.
  `TestReviewProvidersMatchReviewReadings` fails when they differ.
- **The topology version stays a reading fact.** It names a container
  layout, but the retained decode picks a reading by the version a stored
  binding carries, so it has to be readable without Ward.

`reviewjournal.Journal` is the same cut on the store: the five of Ward's
twenty journal methods a review outside Ward uses. Ward's journal embeds
it.

Rejected: moving the whole provider (it would have carried the container
runtime along) and a separate reading registry keyed by name (a second
place to register a provider, with nothing tying it to Ward's).

## What Isn't a Pure Move

- **Four methods became functions.** Normalizing a collection, stamping
  usage, rebuilding instructions, and reading one instruction artifact
  were methods on Ward's review source. They now take the provider, the
  clock, or the artifact store they used to find there. Ward's source
  keeps one-line methods for the three it still calls.
- **Some names are exported** because Ward still calls them:
  `NormalizeCollection`, `CollectionEvidence`, `VerifyCompletionEvidence`,
  `DecodeReviewFindingsDocument`, `RawReviewFinding`, and their kind. Two
  size constants that forwarded to each other collapsed into one.
- **Two helpers went to `runnerio`:** the CLI argument rule and Codex's
  token endpoint, which both sides use.

Ward keeps the old names in `moved.go` until #4631 deletes it, for the
reason the earlier note gives.

## Refute-First Pass

`reviewjournal` turns untrusted reviewer output into findings, so it joins
the Tier A paths, and the move got the refute-first pass. Because some
code was reshaped, not only moved, it compared both code and runs:

- **Old and new give the same answers.** One seeded driver ran in Ward's
  test package at the base and after the move, over 60,000 generated
  reviews across the three providers (with mutated bytes), their stored
  outcomes decoded back (half of them altered first), 4,000 instruction
  sets, and 12,000 prompts. The two outputs are byte-identical, error text
  included. No generated review held a credential, so withholding one rests
  on its existing test.
- **Moved code is the same code.** A Go AST comparison against the base
  found 80 production declarations identical after the export renames. The
  rest differ only as listed above. No string literal, JSON tag, version
  string, or limit changed.
- **Callers changed only qualifiers.** Mapping `reviewjournal.` back to
  `ward.` leaves one difference outside Ward: a test fake that embeds
  `Journal` instead of Ward's larger interface.
- **Stored bytes are pinned.** Both outcome goldens and the
  rejected-credential transcript moved as byte-for-byte renames, so the
  records already on disk decode as before.
- **Every base test still exists,** with one added. The moved ones changed
  how they build a collection, not what they assert.

## Fresh-Context Review

One reviewer, briefed to refute, found no blocker and no change of
behavior. It confirmed three defects in the branch, all fixed:

- **A false sentence in the new package doc.** It said a Codex run with no
  completed final turn is a failure. A transcript with no turn events at
  all isn't: with exit status 0 and an empty findings list, it reads as a
  clean review. That rule predates this change and stays; the doc now says
  what the code does.
- **A looser live test.** The Antigravity soft-deny test lost the
  duplicate-key refusal when its decoder moved. It checks for duplicate
  keys again.
- **An unchecked file list.** `doclayout` checks only a list introduced by
  "Layout", so the new doc's list could have gone stale in silence.

## Revisit When

- #4629 moves review off Ward: Ward's half of the split loses its callers,
  and `cordoned_review.go`'s per-provider wrappers may have no reason to
  stay apart from the readings.
- #4631 deletes Ward: the aliases, the 18-method half, and the test that
  compares the two lists go with it. So do the tests of moved code that
  stayed because they need Ward's runtime or store fake: instruction
  reconstruction through the source, usage and terminal failure through
  Poll, and the prompt's fit on a Ward command line. That unit must move
  or replace each one it still needs.
- A Codex run with no turn events turns up in practice: refusing it would
  change review behavior, so that is its own unit.
