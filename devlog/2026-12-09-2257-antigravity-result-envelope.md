# Reading agy's Stream-JSON Result Envelope

Chose to select and decode the `{"event":"result","result":{...}}`
envelope that pinned `agy` 1.5.22 writes under `--output-format
stream-json`, and to stop accepting the flat `{"type":"result",...}` line
the Antigravity review provider was written against (#4087). The flat
shape never matched a real stream, so every real review round stored an
empty result file and failed as a contradiction. The envelope's shape
comes from the harness spike (`docs/spikes/antigravity-harness.md`, the
`i13-stream` run) and the app's reader of the same events (#3953); no raw
capture is committed.

## Selection Stays in the Shell Pipe, Unanchored

Chose to keep selecting the result line from agy's stdout pipe with
`grep -E '"event": *"result"'`, and to keep the match unanchored, over
moving selection to Go reading `events.jsonl`.

- **The pipe is the anti-forgery boundary.** The events file is one a
  model command can overwrite, so it stays advisory, as
  `devlog/2026-12-04-1454-antigravity-review-provider.md` records.
- **Unanchored doesn't widen what is trusted.** The grep only narrows the
  candidates; `tail -n 1` keeps the last, and the Go decode then requires
  the outer `"event"` to be `"result"`. A `step_update` line whose tool
  output carries `\"event\":\"result\"` doesn't match, because the quotes
  inside a JSON string are escaped. Anchoring on the outer key order would
  add a dependency on agy's key order for no gain.

## The Envelope Decode Is the Gate

`decodeAntigravityResultLine` accepts a line only when the whole object
has no duplicate key at any depth and no trailing value, `"event"` is
`"result"`, and `"result"` is a JSON object. It rejects the flat shape, a
`result` object under another event, and a missing, null, or non-object
`result`, so none of them can reach the findings or the failure class.
`usageMeasurements` reads `result.usage` from the last line that passes
the same decode, so per-step `usage` in `step_update` lines never counts.

## Refute-First Findings

A fresh-context reviewer tried to prove the change wrong before commit.

- **Confirmed and fixed: the escaped-line rejection was unobservable.**
  Every script case ended with a real result line, which `tail -n 1`
  keeps, so a looser grep that also selected the escaped `step_update`
  line passed. A case where agy exits after a tool step with no result
  line now expects an empty result, and fails under a looser pattern.
- **Confirmed and fixed: `daemon/README.md` described the flat line.**
- **Disproved by trace: an unescaped nested `"event":"result"`.** A
  `step_update` whose tool parameters carry that object is selected by
  the grep, but it is the kept line only when agy writes no result line,
  and the decode then rejects its outer `step_update` event.
- **Disproved by check: forged stderr trailers and result files.** The
  existing script test still writes both and still gets agy's own line
  and exit status.
- **Allowed: a lone case variant of a key** (`"RESULT"`) decodes through
  Go's case-insensitive field matching. Only agy's stdout reaches the
  decode, the old `type` field had the same property, and duplicate keys
  are rejected case-folded.
- **Allowed: usage keeps the previous envelope's counts** when the last
  envelope carries invalid UTF-8, because the usage decode rejects what
  the result decode tolerates. That predates this unit and touches only
  the advisory usage reading.
- **Allowed, unverified until a live run: the failure shape.** The
  `ERROR` cases assume agy reports quota and sign-in errors as
  `result.status` with `result.response`, as the provider assumed
  before. If agy ends some failures with another event or no result
  line, the round fails as a contradiction instead of its class. That
  fails closed; it can misroute the quota park and re-sign-in.

Revisit when the pinned `agy` version in `images/agent-agy/Containerfile`
moves past 1.5.22, or the first live run shows a different envelope.
