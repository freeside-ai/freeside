# Name the Judgment Driver's Failure Cause

In the #3208 installed-`prod` proof, the source-issue closure's propose call
fell back with `driver_failed`, so its closure kept `Refs #3081` and the
owner closed the issue by hand (#4019). Nothing recorded why: the Claude
judgment driver returned one opaque error for every refusal and discarded
the CLI's stderr. The daemon now names the cause, so the next failure on
`prod` names itself.

## Decisions

- **A cause is one member of a fixed list, never CLI or provider text.**
  Chose `inference.DriverFailureCause`, a closed enum, over carrying the
  CLI's stderr, its exit status, or the completion's `result` into the
  record. A completion's text is a model's or provider's words, and stderr
  can name paths or carry provider output; the task record and daemon log
  must hold neither. `Client.Call` keeps a cause only when `valid()` accepts
  it, so a driver that returned free text in that field is dropped, not
  printed. The cost is that a cause says which check refused, not what the
  provider said; reading the provider's words is the opt-in live check's
  job, under the owner's token.
- **The error text stays the same.** `DriverFailure.Error()` returns the
  wrapped error's text, and the Claude driver wraps its existing
  `errCompletion`, so `errors.Is` and every error string are unchanged. The
  cause travels only as a typed field: `CallResult.DriverCause`, the
  `driver_cause` log attribute, and the closure's `fallback_cause` suffix.
- **One cause per check, not per group.** The completion checks stay
  separate (`completion_turns`, `completion_stop_reason`,
  `completion_tool_use`, `completion_usage`, `completion_model_mismatch`,
  `answer_too_large`, `answer_not_found`, and the rest) because `prod`'s
  records put the #3208 failure among them or at the CLI's exit, and a
  grouped cause would have left the same question open.
- **A nonzero exit after a reported error names the reported error.** The
  CLI prints a result marked `is_error` and exits nonzero when the provider
  refuses (an overload or a usage limit). Chose to read only that one bit
  from stdout and name `completion_reported_error` over `cli_exit_failed`,
  because a transient provider refusal and a CLI that failed on its own call
  for different responses, and the bit carries no text.
- **Other sites gain the log attribute only.** Specifier triage and the
  adjudication park cause still read `driver_failed`; only the closure's
  `fallback_cause` gains the suffix, because it is the one record the
  #3208 failure was read from.

## Refute-First Findings

- **Splitting `decodeCompletion` could change which completions pass.**
  Disproved by a check: the old function, rebuilt from
  `git show dfe6fb662:daemon/internal/claudeinference/driver.go`, and the
  new one agreed on all 300,000 generated completions over the classifier
  and propose sites (102,532 accepted, the rest refused).
- **A driver could put free text in a record through the cause.**
  Disproved: `TestCallKeepsOnlyAListedDriverCause` passes an unlisted cause
  carrying a marker and finds no cause and no marker in the result or log.
- **The task-judgment journal's `errors.Join` could hide the cause.**
  Disproved: the same test reads a cause through a joined error.
- **Reading `overflowed` or stdout after a failed call could race the
  output copy, notably after `exec.ErrWaitDelay`.** Raised by the
  fresh-context review; disproved by trace: `procbound.Run` calls `cmd.Run`,
  whose `awaitGoroutines` closes the pipes when `WaitDelay` fires and then
  still receives from the copying goroutine before returning, so every read
  of `output` follows its last write.
- **A clean exit whose stdout a descendant held reads as
  `cli_exit_failed`.** Allowed: that call was refused before this change
  too, the label names a failed process run, and a tool-free CLI turn
  starts no descendant to hold the pipe.
- **The live check could leak the setup token.** Allowed by design: the
  token reaches the CLI only on its descriptor, as in production; the
  wrapper script holds no token; the test logs the completion's checked
  fields and answer, and stderr only after a failed exit, with the token
  and any `sk-ant-` token-shaped run cut out (the review asked for more
  than an exact-match cut). A run refused before launch clears the last
  run's capture, so it can't report another run's answer. The `go test` process's environment holds the token, as the
  other opt-in live suites' does.
- **Two causes can't be forced through a fake CLI.**
  `process_not_confirmed_gone` has no fake that survives the group kill, so
  `TestProcessFailureOrdersItsCauses` pins it on the extracted
  `processFailure`. `cleanup_failed` is forced by a scratch directory the
  driver can't remove, skipped when the test runs as root.

## The Live Check Didn't Reproduce It

`TestProposeSiteLive` made five propose calls at `claude-opus-5-5`/`medium`
on #3208's public input, with `prod`'s pinned CLI (2.1.282) and judgment
token. All five answered `{"resolves":true}` in one turn, with no tool use.
The #3208 failure was likely transient or tied to that day's account state,
which nothing recorded. The owner chose to land the cause-naming as #4019's
fix: #4019 blocks Stage 2's proof (#3216), which runs the closure on `prod`
again, and a fallback there names its cause in `fallback_cause` for a new
issue.

Revisit when a driver other than Claude's joins: its refusals may need
causes this list doesn't hold, which is a contract change to the list.
