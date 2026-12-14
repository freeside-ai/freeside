# The Launch Proof Skips the Recorded Expiry of a Sign-In Freeside Refreshes

Issue #4735. Tier A (agent admission). Follows
`2026-12-10-1846-cordoned-codex-review.md`.

## Decision

The adapter launch proof checks an enrollment generation's recorded expiry
only when the enrollment isn't `refresh_on_demand`. Review admission already
had this rule.

The recorded expiry is the first access token's, read at enrollment. A
refresh updates the credential store and not the record. So a Codex sign-in
older than its first token never reached the proof, however good its token
was, and the cordoned Codex review could get no passing row.

The check that counts for such a sign-in is the one on the real token. The
Codex review proof takes its credential through the same access path as a
review launch. That path refreshes a token close to its expiry, under the
store's lease, and refuses one that won't outlast the proof by an hour.

## Why Not Record the New Expiry on Refresh

- **It would change what a generation means.** Generations are append-only,
  so each refresh would add one. Proofs, admissions, and integrity marks are
  tied to a generation, and a refresh would make a proof already under way
  stale.
- **It wouldn't fix the case.** After a daemon has been idle past the last
  recorded expiry, the proof would still be skipped, though a refresh would
  work.

## Why the Exception Isn't in `ValidateGenerationExpiryMargin`

It would loosen every caller, and most of them lead to launches that refresh
nothing:

| Caller | Expiry check | Why |
| --- | --- | --- |
| Review admission | Skipped for `refresh_on_demand` | The launch refreshes the token |
| Prelaunch check | Skipped for `refresh_on_demand` reviewers, kept for other roles | Matches each role's admission |
| Writer and specifier admission | Kept | Both need `mutation_tools`, which the Codex adapter lacks, and nothing on that path refreshes a token |
| Alternate-agent offers | Kept | Offers only writers, admitted as above |
| Wardless admission | Kept | Accepts only `claude_code` |

## What Changes for a Dead Sign-In

Before, the proof skipped it and the last row stood. Now:

- **A sign-in that can't be refreshed fails the proof.** The failed row holds
  cordoned Codex reviews, which is right: a review couldn't launch on that
  sign-in either.
- **Trouble with the lease, the store, or the recorded state is retried.**
- **A refresh request that gets no clear answer is final.** The provider may
  have used the refresh token, so the access path asks for re-enrollment
  instead of trying again. That rule is older than this change, but a daemon
  start can now be what meets it: one that starts offline with a token close
  to its expiry, and no standing pass, can cost the sign-in. The next review
  launch would have met the same rule, so this was accepted.

## What the Refute-First Review Found

- **Confirmed, text corrected:** an early draft said any temporary failure is
  retried. The last point above is the correction.
- **Confirmed, deferred to #4736:** with a second enabled Codex subscription,
  the proof also tries an identity the daemon never delivers, and that
  refusal can cancel a retry. It already happened with an unexpired second
  sign-in; this change widens it to an expired one.
- **Disproved:** a `refresh_on_demand` sign-in can reach a launch without the
  refreshing path. Only Codex enrollments have that strategy, the adapter
  check keeps them out of every other proof, and the Codex proof takes its
  credential before it launches.
- **Disproved:** skipping the expiry check loses the generation's binding
  check. The store runs it on every read.

The test for a skipped sign-in had passed for another reason: its fixture had
no store digest, so the binding check refused it before its expiry was
compared. The fixture now has one, and a sign-in with time left launches.

## Revisit When

An enrollment that is `refresh_on_demand` can reach a proof whose launch
doesn't refresh its token first. Today only Codex enrollments have that
strategy.
