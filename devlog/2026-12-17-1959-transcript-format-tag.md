# Tag an Invocation Transcript With Its Protocol

Work unit: #3958, a `kind:contract` unit across `api/`, `daemon/`, and
`app/`. Tier A by path: `internal/signet/invocation_transcript.go` decides
which invocations a live transcript is served for.

## Decision

`InvocationTranscript` gains a required `format` naming the protocol of its
bytes: `claude_stream_json`, `codex_jsonl`, `acp`, or
`antigravity_stream_json`. `unknown` is listed for tolerant clients; the
daemon never sends it.

The daemon derives the tag from the recorded admission alone: which kind of
admission names the invocation, and the harness client on its agent binding.

| Admission | Harness | Format |
| --- | --- | --- |
| Execution | none, `""`, `claude_code` | `claude_stream_json` |
| Execution | `codex_cli` | `codex_jsonl` |
| Execution | `antigravity_cli` | `acp` |
| Review | `""`, `claude_code` | `claude_stream_json` |
| Review | `codex_cli` | `codex_jsonl` |
| Review | `antigravity_cli` | `antigravity_stream_json` |

Any other nonempty harness fails the read. The tag is computed in the same
read transaction that resolves the admission, before the run binding and claim
checks, so every successful answer carries it (kept, live, withheld,
unavailable, an omitted prompt, a missing blob), and live and kept bytes for
one invocation can't disagree.

Rejected options:

- **Inferring the protocol from the bytes.** The bytes are agent output, and
  a writer can print a line that looks like another protocol's event. The
  admission is daemon-written and names the harness that produced them.
- **Inferring it from the caller, the run's lineup, or the model name.** A
  lineup can change after admission and a model name doesn't identify a
  harness; only the binding records what ran.
- **One format per harness.** Antigravity speaks ACP as a writer and a
  stream-JSON event file as a reviewer, so the admission kind has to take
  part.

## Legacy and Unknown Handling

- **Empty harness reads as Claude.** Bindings gained `harness_client` on
  2026-11-02, and every writer before then ran Claude, so a legacy execution
  is tagged correctly. Review admissions date from 2026-10-11, so a review
  older than the field could have been Codex and is still tagged Claude.
  That is harmless: reviews record no kept agent transcript, only a live
  tail while they run, and no review from before 2026-11-02 is still running.
- **The app treats a missing field as `unknown`.** A narrow decoding overload
  in `FreesideAPI` defaults only this response's absent `format` key; every
  other required field still fails to decode when missing, and an explicit
  `null` still fails. So a newer app against an older daemon keeps working,
  and the compatibility level and floor stay at 8.
- **`unknown` and `acp` show inert raw lines.** The app never parses them as
  Claude events, so a missing Claude `result` line can't read as a failure.
  This holds on open, while polling, and after the live-to-kept switch,
  because the polled answer's tag replaces the sheet's format on each read.
  ACP gets a reader in #3960. The Raw/Conversation toggle is hidden while
  the format has no reader, and the existing redaction and clearing of
  withheld bytes are unchanged.
- **The untagged attachment path keeps its Claude default.** A transcript
  opened from a decision attachment carries no tag; it stays Claude, as
  before.

## Verification Notes

The execution-side harness mapping is checked as a pure function in the
package's golden test, not through seeded admissions: a bound execution
admission needs a client enrollment, credential generation, and vendor
instruction snapshot, which no existing fixture provides. Review admissions
are seeded through the store for every harness.

## Refute-First and Review

- **Cross-run access: disproved.** `admittedInvocation` only adds a field to
  what the old `admittedInvocationRun` returned; the run binding check that
  answers 404 for another run's invocation still runs before any live read.
- **Claim precedence: disproved.** The tag is set before the kept-claim and
  live branches and neither branch reads it, so a kept claim still wins.
- **Raw display of untrusted bytes: disproved.** The raw view shows each line
  as verbatim text, the same view the existing Raw toggle used; no markup or
  link is interpreted.
- **An invalid harness leaking existence across runs: allowed.** It is
  checked before the run binding, so it would answer 500 rather than 404,
  but the store already refuses an invalid harness on write, so the state
  isn't reachable.
- **An older Codex or Antigravity review tagged Claude: allowed.** The
  fresh-context reviewer found that a review admitted before 2026-11-02 with
  an `openai` or `google` lineage group and no harness is tagged
  `claude_stream_json`, where the old app picked its parser from that
  lineage group, and proposed falling back to the lineage group. Declined:
  such a review has no bytes to show. A review keeps no transcript claim, and
  its live tail exists only in the running daemon's memory while the review
  runs, so the read answers `unavailable` with nothing to parse. Reading the
  lineage group would add a second source for the tag to cover a state that
  can't return bytes.
- **The running sheet hides the Raw toggle until its first answer:
  allowed.** The sheet starts in raw until the daemon names the format; before
  that there are no lines to toggle between.
