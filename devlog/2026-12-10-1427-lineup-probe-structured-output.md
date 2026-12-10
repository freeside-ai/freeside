# Check Each Lineup Probe Answer Through Its Stage's Decoder

`freesided probe-lineup` now asks each call for a small answer in the
shape its stage asks for and runs that answer through the stage's own
decoder. Before, a call passed on any successful result, so a CLI envelope
change (#4087's nested `agy` result line, #2314's prose preamble) surfaced
only mid-run, on a paid exit run. Work unit: #4505. The change is Tier A by
path (`internal/ward/lineup_probe.go`, `internal/claudeinference/probe.go`).

## Decisions

- **Decode in the package that owns each stage decoder, over a copy in
  `cmd/freesided`.** The writer check calls `specify.TranscriptPayload`,
  split out of `specify.DecodeTranscript`; the reviewer check calls the
  review source's document checks, moved into
  `decodeReviewFindingsDocument` in `ward/codex_review_source.go`; the
  judgment check calls `claudeinference.DecodeProbe`, which runs the
  driver's unchanged `decodeCompletion`. A copy in `cmd` would drift from
  the decoder it is meant to exercise, which is the failure this unit
  exists to catch. The probe's command flags are still copies (of the
  specifier launch in `exec/claude/spec.go`, `claudeReviewCommand`, and
  `codexReviewCommand`); only the decoders are shared. A flag change in a
  stage needs the matching change in `lineupProbeCommand`; no test
  compares the two.
- **A one-field `answer` schema for writers and judgment, over the real
  stage schemas.** The specifier's output schema and the judgment sites'
  contracts ask for long structured answers; the probe needs only proof
  that the CLI's structured-output path and envelope still decode. The
  reviewer is the exception: it asks for an empty findings list under the
  real `reviewFindingsJSONSchema`, because the review file is built by
  the CLI from that schema (the single result record's
  `structured_output` for Claude Code, `--output-schema` for Codex) and a
  smaller schema would not exercise it. The probe follows
  `claudeReviewCommand` as #4519 left it (`stream-json --verbose` and the
  single-result `jq` filter), not the `--output-format json` and
  `jq -e .structured_output` it had when this unit was planned.
  Cost rises by the schema's few hundred tokens on the reviewer's call.
- **Reuse verdict `refused` with a `structured output:` refusal, over a new
  verdict.** `lineup-probe.json` stays `freeside-lineup-probe-v1`, so the
  record golden, the prelaunch report, and any reader stay unchanged; the
  prefix tells a decode failure from a model refusal. The decode runs only
  after the liveness verdict passes, so a model refusal reads as before.
- **A required shape on every `LineupProbe`, over an optional field.**
  The enum rules make the zero value invalid, so the enrollment probe and
  the model-discovery probes name the one-word shape, and their commands
  stay byte for byte (the command golden pins them). The enrollment probe
  is a credential path; its command and `classifyEnrollmentProbe`'s input
  did not change.
- **Antigravity left to #4042.** `probe-lineup` has no Antigravity probe
  yet; that unit should run the probe's answer through
  `decodeAntigravityResultLine`.

## Refute-First Findings

- **The transcript split preserves `DecodeTranscript`.** Disproved by a
  check: the old and new functions agreed on 200,000 generated
  transcripts (result, non-result, malformed, duplicate, and unsuccessful
  records in random order), on output, error text, and error identity.
- **The findings helper preserves the review source's messages.**
  Disproved by a check: the old inline decode and the helper agreed on
  400,000 generated documents, 3,401 of them decoding, on message and
  decoded findings.
- **Trailing data after the findings document reports "trailing
  structured output".** Confirmed false before this change and kept:
  `RejectDuplicateJSONKeys` runs first and refuses a second top-level
  value as malformed, so the trailing branch is not reached by trailing
  JSON. The probe's test asserts the message the decoder gives.
- **A flat `--output-format json` writer answer could pass the
  transcript decode.** Disproved: it passes `TranscriptPayload` only with
  `subtype: success`, and its `result` text then fails the answer
  object's strict decode. A test covers the flat answer.
- **Claude Code's `--json-schema` may need a tool or a second turn under
  `--tools ''` and `--max-turns 1`.** Not checked: the real specifier and
  Claude reviewer run without those two flags, and no live run was
  possible here. `TestLiveProbeLineup` now probes a Claude Code writer and
  reviewer through the decoders and settles it. If it fails, mirror the
  stage's flags more closely, but never give a probe tools.

Revisit when the specifier's or reviewer's launch flags change, or when
a probe's structured answer fails on a lineup that runs for real.
