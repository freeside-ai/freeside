# Screen a Routed Reviewer's Kept Output on Read (Plan Revision 157)

Unit #4412, from the reviewer live-view note
(`devlog/2026-12-09-1302-reviewer-live-view.md`).

## Decision

Chose to run `credentialpattern.Match` over a routed reviewer's kept events
and result when a client reads them, withholding the whole collection as
`unavailable` on a match, over dropping the collection when the outcome is
stored or persisting a separate withheld flag.

- **Scan on read, not when kept.** `verifyCompletionEvidence` re-hashes the
  retained events, result, and exit status against `CollectionEvidence` on
  every decode, and `DecodeRetainedCodexReview` runs that check before any
  evidence is served. Dropping or redacting bytes at collection time would
  break that digest (or force a second stored shape) and would leave every
  review round stored before this change unscanned unless migrated. Scanning
  on read leaves the stored row and its digest untouched and covers existing
  rows immediately with no migration.
- **Store no withheld flag.** The check is deterministic over bytes that
  `retainedReviewEvidence` already decodes and digests on each read (up to
  8 MiB of events and 1 MiB of result per round, linear under RE2). Storing
  a flag would add persistence state that goes stale whenever
  `credentialpattern`'s rules grow, and would require a write path for a
  read-only boundary.
- **Withhold whole, with no match details.** `ServableCollection` scans
  `Events` and `Result` separately and returns nil on a match without
  logging or exposing a rule ID. `retainedReviewEvidence` then returns
  `availability: unavailable` with null `collection_evidence`, `events`,
  `result`, and `exit_status`, and the run review timeline picks up the same
  `unavailable` state through the same function.
- **Settles #4398's kept-copy coupling with no stored link.** Verified
  across the warded review commands and collection path:
  `ReadLiveCodexReview` (`daemon/internal/ward/live_transcript.go`) streams
  `codexReviewEventsPath`, and `readCodexReviewOutput`
  (`daemon/internal/ward/codex_review_collection.go`) extracts that file
  verbatim into `CodexReviewCollection.Events`, which `retained()` copies
  unchanged. Codex redirects stdout and stderr directly to that path;
  Antigravity redirects stderr and tees stdout into it; Claude streams
  stdout to it and appends `stderr.log` afterwards, so the kept bytes are a
  superset of the streamed prefix. Cordoned reviews
  (`daemon/internal/daemoncompose/cordon_review.go`) likewise read the
  transcript file verbatim into `Events`. Because the read-time screen
  scans the whole kept events and result with the same rules, a credential
  those rules match in the kept bytes never reaches clients from the kept
  copy, with no stored link between the live tail and the retained outcome.
  A live-view match almost always recurs in the kept bytes because they are
  a superset of what was streamed, with two exceptions: `liveTailer.ingest`
  (`daemon/internal/exec/stage/live_transcript.go`) scans growing chunks
  with a short overlap, so a rule with an end-of-input or boundary check can
  match at a chunk end and fail to recur once later characters arrive in the
  whole file (a false positive on a longer token); and, as already part of
  #4411's root-reviewer model, a reviewer that overwrote or truncated its
  own events file after printing a token could have shown the live view
  bytes that are no longer in the kept file.

## Rejected Options

- **Drop or redact the collection at keep time.** Breaks
  `verifyCompletionEvidence` against `CollectionEvidence` unless the
  evidence contract changes, and leaves pre-existing database rows unscanned
  without a migration.
- **Persist a withheld bit alongside the outcome.** Adds durable state for a
  pure function of the retained bytes and would miss future rule additions
  on older rows.
- **Widen `credentialpattern` to decode JSON escapes.** Out of scope here;
  keeping one rule set keeps the live view, retained writer transcript,
  export scan, and kept reviewer output aligned.

## Residual: Escaped Credentials

`credentialpattern.Match` scans raw bytes. A CLI that writes a token
JSON-escaped inside an event record (for example `1\/\/...` for a Google
refresh token) passes the scan, just as it passes the live view and the
other callers of `credentialpattern`. Plan revision 157 names this raw-byte
limit in Section 14 beside shapes no rule names (such as a Codex sign-in,
#4435).

## Related Channel

Two derived channels carry reviewer output to clients with no credential
screen: a failed round's reason, which includes the provider's own terminal
failure message, and a finding's text, which run outcomes serve with only a
length bound. This unit leaves both alone so the change stays scoped to kept
review output. Follow-up: #4552.

## Refute-First Findings

The lead, a fresh-context reviewer, and checks each tried to prove the change
wrong.

- **The screen decides, confirmed by a check.** With `ServableCollection`
  stubbed to return the collection unscreened, the events and result cases of
  `TestServableCollectionWithholdsCredential` fail; with the screen in place
  they pass.
- **Every client read goes through it, confirmed by a trace.**
  `retainedReviewEvidence` is the only function that serves the kept
  collection. The evidence route returns its bytes, and the run review
  timeline takes only its availability. Other readers of the kept outcome
  are internal.
- **A withheld round leaks nothing, confirmed by a trace.** The early return
  leaves availability `unavailable` and the digest, events, result, and exit
  status null, and the screen returns no rule and logs nothing.
- **No test fails if the signet call reverts to the unscreened collection,
  allowed by decision.** No fixture outside `ward` can build a valid kept
  outcome, since its digests and journal binding come from `ward`'s test
  helpers. The plan placed the gate's decision, and its test, in `ward`, and
  left the one-line call in `signet` to review.
- **The live-view coupling was overstated, confirmed and fixed.** A live
  match at a chunk boundary can fail to recur in the whole kept file, so the
  plan and this note now claim only that a credential the rules match in the
  kept bytes is withheld.
- **Residuals, allowed by decision.** JSON-escaped tokens and shapes no rule
  names (#4435) pass, and every read rescans up to 9 MiB per round. The plan
  and Revisit When name them.
- **Derived channels, confirmed and deferred.** The failure reason and
  finding text reach clients unscreened (Related Channel, #4552).

## Revisit When

- Timeline reads over runs with many large review rounds show measurable
  latency from re-scanning up to 8 MiB of events per round on every read.
- A collection path stops storing the raw bytes that the live view streams
  or starts rewriting them.
- `credentialpattern` gains JSON-unescaped or structured scanning, or a new
  reader of `CodexReviewSourceOutcome.Collection` is added outside
  `internal/signet/review_evidence.go`.
