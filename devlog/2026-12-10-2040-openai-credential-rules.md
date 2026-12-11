# OpenAI API Key and Codex Sign-In Token Credential Rules

Decision scope: #4435. Context:
[`2026-12-09-2000-reviewer-live-view.md`](2026-12-09-2000-reviewer-live-view.md)
(#4398's refute-first review noted that the credential rules matched no OpenAI
API key or Codex ChatGPT sign-in token, so a prompt-injected Codex reviewer
that printed its own `auth.json` would pass the live-transcript scan).

## Decision

**Chose three rules keyed on OpenAI's API-key prefixes (`sk-proj-`,
`sk-svcacct-`, `sk-admin-`, unscoped `sk-None-` from the OpenAI community
forum, and legacy `sk-` keys with `T3BlbkFJ`), OpenAI's JWT payload prefix,
and OpenAI's refresh-token prefix (the OAuth tokens are issued by
`auth.openai.com` and stored by Codex), over matching generic JWTs or JSON
keys such as `"access_token"`,** because generic shapes would raise noisy
false positives on unrelated text, while these three forms anchor on
OpenAI-specific structure. The rules sit at the end of `rules` in
`daemon/internal/credentialpattern/credentialpattern.go`, so the export scan,
the importer, redaction, the live transcript view, the cordon, the ward, and
the repository's literal check all apply them with no consumer change.
Appending them after the existing rules keeps an Anthropic `sk-ant-` key
reporting `anthropic_token` when a consumer reports the first matching rule.

| Rule ID | Form | Source |
|---|---|---|
| `openai_api_key` | `(?:\b\|\\[bfnrt])sk-(?:proj\|svcacct\|admin\|None)-[A-Za-z0-9_-]{40,}` or `(?:\b\|\\[bfnrt])sk-[A-Za-z0-9]{20}T3BlbkFJ[A-Za-z0-9]{20}\b` | Public OpenAI API-key forms (`sk-proj-`, `sk-svcacct-`, `sk-admin-`, and legacy `sk-` keys carrying the base64 `"OpenAI"` marker `T3BlbkFJ`), plus unscoped user keys (`sk-None-`, reported on the OpenAI community forum); no real API key was captured |
| `openai_oauth_token` | `eyJ[A-Za-z0-9_-]{10,}\.eyJodHRwczovL2FwaS5vcGVuYWkuY29t[A-Za-z0-9_-]{20,}\.[A-Za-z0-9_-]{20,}` | Redacted host capture recorded in #4435 from a ChatGPT-mode Codex `auth.json` (written by codex-cli 0.172.0; tokens issued by `https://auth.openai.com`): RS256 `access_token` and `id_token` JWTs of about 1.7 to 1.9 KB whose payload starts with `{"https://api.openai.com/auth` |
| `openai_oauth_refresh_token` | `(?:\b\|\\[bfnrt])rt\.[0-9]{1,4}\.[A-Za-z0-9_-]{40,}` | Redacted host capture recorded in #4435 from the same Codex `auth.json`: `rt.`, a short number, `.`, and about 200 base64url characters (`[A-Za-z0-9_-]`) |

`account_id` (a UUID) and `login_owner_id` in `auth.json` are identifiers, not
credentials, so neither gets a rule. The three rule IDs are persisted in
import findings, so they never change once shipped.

## Bounds and Why

- **API key: leading guard `(?:\b|\\[bfnrt])` on both branches.** Without a
  leading guard, hyphenated slugs such as `task-proj-` or `risk-proj-`
  followed by a long run would match. A plain `\b` alone misses keys inside
  raw JSONL events scanned by the live transcript view, where a newline or tab
  before a key is stored as the two characters `\n` or `\t` (so the character
  before `sk-` is a word character). Admitting either `\b` or one of the
  two-character JSON escapes `\b`, `\f`, `\n`, `\r`, or `\t` matches keys
  after `=`, whitespace, quotes, start of line, and escaped control
  characters, without consuming a raw newline (so `freeside-credential-literals`
  still reports the key's own line) and while keeping `task-proj-` and
  `risk-proj-` clean.
- **API key: 40-character minimum on prefixed keys and exact 20/8/20 legacy
  shape with trailing `\b`.** Real `sk-proj-`, `sk-svcacct-`, `sk-admin-`, and
  unscoped `sk-None-` keys (reported on the OpenAI community forum, not
  captured) run well past 40 characters, so the 40-character floor sits below
  them and above short placeholders such as the 39-character near-miss the
  tests cover. Legacy `sk-` keys have no distinct prefix beyond `sk-`, so
  requiring 20 alphanumeric characters, `T3BlbkFJ`, 20 alphanumeric characters,
  and a trailing word boundary avoids matching arbitrary `sk-` identifiers or
  `sk-ant-` keys.
- **OAuth token: fixed base64url payload prefix and three segments.**
  `{"https://api.openai.com` is 24 bytes (an exact multiple of 3), so its
  base64url encoding `eyJodHRwczovL2FwaS5vcGVuYWkuY29t` is invariant regardless
  of what follows `.com`. Both captured `access_token` and `id_token` JWTs
  open their payload with `{"https://api.openai.com/auth`, so one rule covers
  both while ordinary JWTs (such as `{"sub":...`) stay clean. Requiring a
  header (`eyJ` plus at least 10 base64url chars), at least 20 trailing
  payload chars, and a third signature segment of at least 20 base64url chars
  keeps a bare payload prefix or unsigned two-segment string from matching.
- **Refresh token: leading guard `(?:\b|\\[bfnrt])`, 1 to 4 digits, and at
  least 40 base64url chars.** The leading guard keeps words such as `part.1.`
  clean while matching tokens inside quotes, after `=`, or immediately after a
  JSON escape (`\b`, `\f`, `\n`, `\r`, or `\t`) in the raw JSONL bytes of the
  live transcript scan, without consuming a raw newline. Limiting the middle
  segment to 1 to 4 ASCII digits matches the short numeric prefix seen in
  capture while rejecting non-numeric dotted names (`rt.x.`). Real refresh
  tokens run about 200 characters after the second dot; 40 sits well below that
  while staying above short dotted identifiers.

## Not Covered

- **Older or future OpenAI refresh-token forms** that do not start with
  `rt.<digits>.`.
- **A JWT whose claim order changes.** `openai_oauth_token` relies on
  `https://api.openai.com/auth` appearing first in the JSON payload. If
  `auth.openai.com` reorders claims, the rule will miss new tokens silently.
- **Unverified OpenAI API-key shapes.** No real API key was captured during
  planning; a key prefix, character class, or marker offset outside
  `openai_api_key` will pass.
- **A `\u00XX` escape or an ANSI color sequence directly before a key or
  refresh token.** The leading guard admits `\b`, `\f`, `\n`, `\r`, and `\t`,
  so a `\u00XX` JSON escape or an ANSI color sequence directly before a key or
  refresh token is still missed.
- **JSON-escaped or URL-encoded token contents** of any of the three tokens,
  and **split or obfuscated tokens**.
- **Kept output from a routed reviewer.** That consumer gap is tracked
  separately in #4412.

## Accepted False Positives

All fail safe on live scans and exports: an honest export is refused, or the
live view withholds a transcript.

- **Stored records read under the new rules.** The handoff check evidence,
  required-check excerpt, and readiness detail validators refuse text any rule
  matches, so a record stored before these rules that carries a matching token
  now fails to read. That fails loudly rather than silently, and every earlier
  rule addition had the same effect.
- **Synthetic or documented OpenAI-shaped strings.** Any test fixture or prose
  that writes a full-length `sk-proj-`, `rt.<digits>.`, or three-segment
  OpenAI-prefixed JWT on one line trips the rules and the repository literal
  check. Test fixtures avoid this by building tokens with string
  concatenation.

## Refute-First Pass

Each claim was tried against the change before commit.

- **A real sign-in token slips past the rules.** Disproved on the host's
  ChatGPT-mode `auth.json`: the literal checker reports
  `openai_oauth_token` on the `id_token` and `access_token` lines and
  `openai_oauth_refresh_token` on the `refresh_token` line, and nothing
  else. Allowed by decision: an API key outside the public forms passes,
  since no real key was captured.
- **A rule fires on tracked text or an ordinary JWT.** Disproved: the
  literal check is clean on the tree, and a JWT whose payload opens with
  any other claim, such as `sub`, doesn't match.
- **A refusal, finding, or redaction leaves token text behind.**
  Disproved: every consumer reports a rule ID or name, never the matched
  text, and on each captured token the rule's match spans the whole
  value, so redaction replaces all of it.
- **A consumer doesn't apply the new rules.** Disproved: every consumer
  reads the set through `All()` or `Match`, and the export scan and live
  transcript carry a 4 KiB overlap between reads, more than the largest
  captured token (about 1.8 KB).
- **A key or refresh token after a JSON escape slips past the rules.**
  Confirmed and fixed: a key or refresh token after a JSON escape such as `\n`
  slipped past the word boundary; the guard now admits the two-character
  escapes.
- **An unscoped user key slips past the rules.** Confirmed and fixed: the
  prefix list missed `sk-None-`, which OpenAI issues for keys not tied to a
  project.
- **Redaction leaves part of a token behind.** Allowed by decision: handoff
  evidence redaction applies the rules in order, so an earlier rule matching
  inside a long token would cut it before the OpenAI rule runs. That needs
  an earlier rule's whole form to appear by chance inside random base64url,
  about once in 100,000 tokens, and the redaction order belongs to a
  consumer this unit doesn't change.

Revisit when a real OpenAI API key is captured and shows a different prefix,
length, or marker offset; when `auth.openai.com` changes JWT claim order or
the refresh-token format; or if the pinned codex-cli build (0.162.1) stores
tokens differently in `auth.json` than the host capture (0.172.0).
