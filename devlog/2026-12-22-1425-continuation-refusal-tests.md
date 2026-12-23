# Continuation Refusal Tests

## Decisions

**Chose to test eight continuation refusals at the layer that decides them
over running each through a whole published cycle.** Every
`reevaluation-continuation*` scenario first publishes a pull request, returns
it, blocks its successor, and rechecks it. Eight of them did that only to reach
one local check in `engine` or `store`. The seven that stay change GitHub state
under a live continuation, run a continuation to its end, or need a complete
remediation.

| Scenario suffix | Outcome | Owning test |
| --- | --- | --- |
| (none), `-repeated` | Kept | `integration`, successful continuations |
| `-moved`, `-missing`, `-foreign`, `-closed` | Kept | `integration`, external state |
| `-upgrade` | Moved; stale answer already covered | `engine` `TestPublicationContinuationOffersALegacyDisputeOnce`; `signet` `TestSubmitSupersededVersion` |
| `-stop` | Moved | `engine` `TestOnlyApproveQueuesAPublicationContinuation`, `TestStoppedLegacyDisputeIsNotOfferedAgain` |
| `-discuss` | Moved | `engine` `TestOnlyApproveQueuesAPublicationContinuation` |
| `-completed-before-approve`, `-completed-after-approve`, `-completed-after-queue` | Moved | `engine` `TestCompletedPublicationRefusesItsContinuation` |
| `-corrupt` | Moved | `engine` `TestMalformedContinuationIntentIsQuarantinedPerRun`, `TestMalformedIntentOfAnApprovedContinuationIsHeld` |
| `-unfinished` | Moved | `store` `TestPublicationContinuationRequiresAFinishedSourceTask` |
| `-cyclic` | Kept; the plan moved it | `integration`, proof failed three times |

**Chose a store test for the unfinished source task over an engine test.** The
engine refuses the same state after the store does, with the same error, so an
engine test would pass with the store's check gone.

**Gave up the restart before each moved check.** The kept scenarios still
restart the daemon in the middle of a continuation.

**Kept `-cyclic` in `integration`, against the plan.** The scenario proves that
a run whose remediation names an authority the store refuses is held without
stopping other runs. The plan counted that as already covered by
`TestRemediationMarkerQuarantinesMissingAuthenticatedChain` and
`TestMalformedRemediationMarkerIsQuarantinedPerRun`, but those guard the
dispatch lane, which it never reaches. Three attempts to replace it each let a
different production check go missing unnoticed:

1. The plan's named tests passed with the refusal's error left unclassified.
2. An engine test naming a missing authority failed as "not found", not as
   refused, so it missed the same mutation for stored authorities.
3. An engine test storing the cyclic authority passed with the refusal itself
   ignored. Its remediation had no agent invocation, so it was held anyway.

The scenario catches all of these because everything else about its remediation
is valid. Building that in `engine` means rebuilding the integration harness.

## Refute-First Findings

Each production check was removed in a scratch copy and its owning test run.

- **Confirmed and fixed: nothing would have caught a stopped legacy dispute
  being offered again.** The plan named
  `TestPublicationContinuationOfferDoesNotAdvanceRevisionForClosedDispute` as
  the owner. That test has no recheck behind its card, so it passes with the
  closed-card check removed. `TestStoppedLegacyDisputeIsNotOfferedAgain` stops
  a card that could otherwise be offered, and it fails without the check.
- **Confirmed and fixed: a test that copied the pass proved too little.** The
  first malformed-intent test decoded and advanced each row itself, so it
  missed the branch in `startPass` that chooses between a quarantine and a
  failed pass. A mutation there passed every remaining test. The test now runs
  the real pass, beside a second run whose continuation must still conclude.
- **Confirmed and fixed: a damaged intent also has to pass the lane that
  queues continuations.** That lane finds an approved command's stored intent
  and must skip it without reading it. The first malformed-intent test used a
  run with no Approve command, so it never got there.
  `TestMalformedIntentOfAnApprovedContinuationIsHeld` does.
- **Allowed: one refusal has two checks.** After Approve, completion is
  checked in the read and again in the write. Removing one changes nothing a
  test can see, so the proof removed both.

Revisit when a continuation's checks move between layers, because each owning
test assumes the layer it sits in decides.
