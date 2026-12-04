# Decode Independent-Review Check Proofs Without Run Authority

## Bottom Line

The pre-update database check (`freesided check-database`) now walks check
proofs with a decode-only read that runs the full reconstruction and the
recipe gate for every class except independent review (#4049). Before this,
the walk called `GetCheckProof`, whose recipe gate passes an
independent-review proof only when the engine has asserted that run's
recipe through `AuthorizeIndependentReviewRecipe`. The walk asserts
nothing, so every stored independent-review proof failed, and `prod`
refused every update once it had reviewed one candidate. `GetCheckProof`
is unchanged and stays the only read that returns a proof.

## Decisions

1. **Skip only the run-scoped gate, in a read that returns no proof.** Chose
   an unexported `decodeStoredCheckProof` that returns only an error over
   any read that hands back a proof. It runs the same reconstruction as
   `GetCheckProof` (row read, body digest, decode, column match, resolution
   read, binding), then the recipe gate for clean verification and repo
   change policy as before. The pre-update check asks "can the new build
   decode every stored row", not "would the daemon trust this proof now",
   and independent review's authority (trust profile plus adoption) is
   scoped to a run, so a row at rest can't carry it. Because the read
   returns no proof and the stored-row walk is its only caller, nothing it
   passes can reach a trust decision.
2. **Rejected: asserting the authority in the walk.** Calling
   `AuthorizeIndependentReviewRecipe` with each proof's own recipe would
   pass the walk, but it is a caller-supplied trust bit the walk never
   derived, which is exactly what the gate exists to refuse. It would also
   leave an assertion on a read transaction that a later change could
   reuse.
3. **Rejected: re-deriving profile plus adoption in the walk.** The walk has
   no run context to derive it from, and doing so would answer the trust
   question the check deliberately doesn't ask.
4. **Not done here: dropping the recipe gate in the walk for every class.**
   Clean verification's authority is the daemon's own recipe set, which the
   check can rebuild from the copy, so the contract keeps that gate and
   changes the walk's answer for one class only. The fresh-context review
   found that the set holds each project's current recipe, so a proof
   recorded under a recipe a project later replaced would still fail the
   walk though it decodes. Whether the walk should keep that gate is
   deferred to #4056.
5. **`readiness.go` joins the Tier A list.** It holds the check-proof recipe
   gate, which re-checks a verification proof's recipe approval against
   current policy on write and read, so it belongs under "Verification
   verdicts, recipe approval, and trusted export". `stored_rows.go` stays
   off the list: the walk only reports which kinds failed.

## Refute-First Pass

- **Disproved by a check: the split changes `GetCheckProof`.** A
  differential test, run once outside the tree, compared the pre-change
  `GetCheckProof` (from `origin/main`) with the new one over 127 stored-row
  variants (three classes, two heads, three recipes, and corruptions: body
  digest mismatch, undecodable body, edited body, column mismatch,
  dangling resolution, missing row) under three authorization states and
  two approved-recipe sets. Every proof, error string, and sentinel error
  matched.
- **Disproved by the same check: the decode-only read passes a row the
  daemon can't reconstruct.** It passed exactly the reconstructable
  independent-review rows, under every authorization state, and failed
  every corrupted row and every clean-verification row with an unapproved
  recipe. It never passed a row `GetCheckProof` failed for any reason but
  the independent-review recipe gate.
- **Disproved by a trace: the skipped gate reaches a trust decision.**
  `git grep decodeStoredCheckProof` finds only its definition and the
  `check proof` entry in `storedRowKinds`; `DecodeStoredRows` keeps only
  the kind's name on failure.

## Fresh-Context Review

One reviewer, given the diff and the intended outcome, found no blocker.
It confirmed `GetCheckProof`'s order and messages are unchanged and that
`decodeStoredCheckProof` has one caller. Its one substantive finding, the
clean-verification recipe case above, was confirmed by a trace and
deferred to #4056. Its nit, that the explicit switch arm repeats the
fallback, was declined: the project's enum-switch rule asks for exactly
that shape.

## Revisit When

- A new verification check class is added: the switch in
  `decodeStoredCheckProof` has no `default`, so the `exhaustive` linter
  forces a choice between gating it and skipping it.
- Independent review's authority becomes daemon-owned (an Open-time
  registry like approved recipes): the walk should then gate it too.
