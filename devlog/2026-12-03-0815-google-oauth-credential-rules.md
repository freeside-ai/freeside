# Google OAuth Credential Rules From Google's Sample Responses

Decision scope: #3949, for tracker #3937. Context:
[`2026-12-02-1100-antigravity-spike.md`](2026-12-02-1100-antigravity-spike.md)
(spike report items 2 and 5: `agy` holds a Google OAuth token, and a
workspace hook can read a file beside it).

## Decision

**Chose two rules keyed on the token forms Google's own sample responses
show, over a rule keyed on the Antigravity token file,** because nobody
has read that file and this unit doesn't either. The rules sit in
`daemon/internal/credentialpattern/`, so the export scan, the importer,
the live transcript view, the cordon's failure evidence, and the
repository's literal check all apply them with no consumer change.

| Rule ID | Form | Source |
|---|---|---|
| `google_oauth_access_token` | `ya29.` then 20 or more of `[0-9A-Za-z_.-]` | The DPoP adoption guide's sample code-exchange and refresh responses, developers.google.com/identity/protocols/oauth2/resources/dpop-adoption |
| `google_oauth_refresh_token` | `1//` then 40 or more of `[0-9A-Za-z_-]`, then a character outside the standard base64 alphabet or the end of the scanned text | The sample code-exchange response in "Using OAuth 2.0 for Web Server Applications", developers.google.com/identity/protocols/oauth2/web-server |

Google publishes no format for either token and treats both as opaque.
The rule IDs are persisted in import findings, so they never change once
shipped.

## Bounds and Why

- **No leading boundary on either rule.** A token glued to a word
  character (`token` plus the token) or inside JSON still matches, as the
  GitHub rule already requires.
- **Access token: 20 characters.** Google's DPoP samples carry about 250
  characters after `ya29.`; 20 keeps a bare `ya29.` mention or a short
  placeholder clean while catching any truncated real token long enough to
  be useful.
- **Refresh token: 40 characters.** The web-server guide's sample has 43
  characters after `1//`, and the DPoP guide's has 100, so 40 sits below
  every sample Google shows.
- **Refresh token: a trailing bound.** Standard base64 contains `1//` runs,
  and those runs go on with `+`, `/`, or `=`. At `0cd1a490`,
  `docs/design/handoff-2026-11-04-task-page-density/Task Page Density -
  Counter-Proposal - 4 Nov 2026.html` carries five embedded base64 runs
  that match the rule without the bound and none that match with it. A
  real token ends at a quote, a comma, whitespace, `&`, or the end of a
  line, all outside the alphabet.

## Not Covered

- **The token file's own layout.** It was never read, by the spike or by
  this unit.
- **Google's older single-slash refresh form** (`1/` plus text): too
  generic to match safely.
- **A JSON-escaped token** (`1\/\/`) and **a URL-encoded one**
  (`1%2F%2F`): Google's current samples show neither.
- **Google API keys and other Google secrets** the #3937 units don't
  handle.

## Accepted False Positives

Both fail safe: an honest export is refused, or the live view withholds a
transcript.

- **A base64 run that ends at a scan edge.** The refresh rule's `$`
  matches at the end of the scanned bytes, so a standard base64 run of 40
  or more characters after `1//` that ends exactly at the export scan's
  1 MiB chunk edge, or at the end of a live-transcript pull, matches. In
  the live view that withholds the rest of the run. Both scans carry 4 KiB
  forward, so a real token split at an edge is still seen whole.
- **Line-wrapped base64.** A newline ends the run with a character
  outside the alphabet, and the importer scans line by line, so a wrapped
  base64 line (PEM or MIME) whose tail after a `1//` holds no `+` or `/`
  matches. Measured on 48 MiB of random data: about one line in 130,000
  at width 64 and one in 37,000 at width 76, roughly one hit per 3 to 9
  MiB of wrapped base64 (from 2 and 6 hits, so the rate is rough). Chose this over dropping the newline from the bound, because a
  real token at the end of a line, as in an `.env` file, is the commonest
  leak.

Two more effects, found by the fresh-context review, are accepted:

- **Redaction drops the character after a refresh token.** The trailing
  bound is part of the match, and RE2 has no lookahead, so
  `redactCredentials` in `internal/domain/` replaces the terminator with
  the token: a newline goes and two evidence lines join, or a closing
  quote goes. Nothing leaks and the re-check after redaction still fails
  closed. Keeping the terminator needs a change in that consumer, which
  this unit's contract rules out; revisit if an operator misreads
  redacted evidence.
- **Stored records read under the new rules.** The handoff check
  evidence, required-check excerpt, and readiness detail validators
  refuse text any rule matches, so a record screened before these rules
  that carries a matching run now fails to read. That fails loudly, not
  safe, but it takes a Google token or a wrapped base64 tail in an
  already stored excerpt, and every earlier rule addition had the same
  effect.

## Refute-First Pass

Each claim was tried against the change before commit.

- **A real token slips past the rules.** Disproved for the forms Google
  shows: the web-server sample matches in JSON, after `=`, at the end of
  a line or the text, before `&`, and in quotes, and the DPoP samples'
  characters all sit in the access rule's class. Allowed by decision: a
  refresh token followed directly by `+`, `/`, or `=` is missed, the cost
  of the trailing bound; none of Google's samples is followed by one.
- **The rules fire on ordinary text.** Disproved on the tree: the literal
  check is clean, the only tracked `ya29.` runs are split test fixtures,
  and the only tracked unbounded `1//` runs are the design handoff's base64.
  Python floor division (`total1//2`) doesn't match. Confirmed and allowed
  for wrapped base64 and scan edges, above.
- **A refusal or finding echoes the token.** Disproved by the export scan
  and importer tests, which check that neither the refusal nor the finding
  carries the matched text.
- **A consumer doesn't apply the new rules.** Disproved: each consumer's
  new test row fails with the rules removed and passes with them.

Revisit when the token file's layout is read, or when Google publishes a
token format or changes the form its samples show.
