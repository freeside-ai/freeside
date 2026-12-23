# Screen Reviewer Text Where Clients Read It

Unit #4552, the channels that
`devlog/2026-12-10-2041-screen-kept-reviewer-output.md` left open.

## Decision

Chose to run `credentialpattern.Match` over a reviewer's failure reason, its
finding text, and the adjudicator's text about a finding each time a client
reads them, and to replace a matching text whole with one fixed sentence, over
screening the text when it is stored or redacting only the match.

- **Screen on read.** Finding ids, completion evidence, and the store's checks
  of a card against its finding are computed from the raw text, so changing
  the stored text would break them. Reading also covers rounds and cards
  stored before this change, and any rule added later.
- **Screen before a new failure message is cut, too.**
  `exec.TruncateFailureSummary` removes the middle of a long message. A token
  across the cut no longer matches a rule, but its first characters are still
  served. So the message is screened before the cut and again on read. The
  failure class still comes from the raw message, and the daemon's own prefix
  stays outside the screen.
- **Withhold the whole text.** The private-key rule matches only the header
  line, so removing the match would leave the key itself.
- **Screen every card's reason.** The review-contradiction,
  review-configuration, and finding-adjudication cards quote a reviewer in
  their reason today. A list of card types would miss the next one that does.
- **Name nothing.** The screen logs nothing, and the sentence doesn't say
  which rule matched. The sentence is never empty, because clients expect
  text in these fields.

## Rejected Options

- **Screen in the store's finding read or write.** `daemon/internal/store/`
  compares a card's text with the raw finding, so stored cards would stop
  validating.
- **Redact the match and serve the rest.** It leaks the body of a private key,
  and it shows where the credential was.

## Residuals, Allowed by the Issue

- Encoded tokens and shapes no rule names pass, as they do for the kept
  output.
- A reason stored before this change whose token was already cut keeps the
  part that is left, since no rule can match it.
- A false match hides a useful sentence. The failure class and the card's
  actions remain.
- Finding locations, operator commands that read the database on its host, and
  text people write are not screened.

## Refute-First Findings

Failing tests written before the fix, a fresh-context reviewer, and traces
each tried to prove the change wrong.

- **Every channel served the token, confirmed by tests.** The failure reason,
  both run-outcome texts, the card fields, and the cut failure message each
  failed before the fix. The values that match no rule passed before and after.
- **Cited rules were left out, confirmed and fixed.** The issue's field list
  omits a proposal's `cited_rules`, but they are free model text like the
  fields beside them, so they are screened too.
- **Four other copies still pass, confirmed by a trace and deferred.** Discuss
  replies repeat a revised rationale and attach the adjudication, a card's
  reason quotes or cuts an external finding's text before the screen sees it,
  and the drift audit's explanation is served as written. They are outside the
  issue's fields and paths. Follow-up: #4979.
- **Replies to stale commands and push notifications, disproved by a trace.**
  The stale-command replies go through `itemSnapshot`, and a notification
  carries no card text.

## Revisit When

- A new client field carries reviewer or adjudicator text.
- `credentialpattern` starts matching decoded text or whole key bodies.
