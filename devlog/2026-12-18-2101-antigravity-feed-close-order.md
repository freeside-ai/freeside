# Order the Antigravity Feed's Closes, Not the Relay's Rule

Work unit: #4927. Tier A: it changes production code in
`internal/cordon/` (`antigravity_acp.go`), which decides which turns an
Antigravity session's result reports as lost or failed.

## Decision

Chose to order `acpFeed`'s own pipe closes over changing `internal/acp` or
wrapping the CLI's input, because only the feed's closes make the relay's
writes fail once the CLI has ended.

`TestAntigravitySessionEndsACLIThatStopsReadingItsInput` failed about half
its runs with the race detector on. The relay was still answering
permission requests the ended CLI had sent when the feed closed the CLI's
input. The relay's next write failed with `io: read/write on closed pipe`,
`Relay.read` recorded a failure, and `Relay.Result` reported the turn
`failed` instead of `lost`. Two closes did this:

- **`acpFeed.run`** closed the input as soon as `converse` returned on the
  CLI's exit. Every observed failure came from this close.
- **`acpFeed.stop`** closed the output and then the input without waiting
  for the relay to finish the requests it had already read.

The fix:

- **`run` closes the input only while the CLI is alive.** A live CLI still
  gets end of input, as a finished session and the signed-out case need.
  After exit, the discard `agentEnded` starts keeps taking the relay's
  writes.
- **`stop` closes the input last.** It ends the CLI's output, waits for
  `run` and the relay, then closes the input. `agentEnded` now holds both
  the exit signal and the discard under one `sync.Once`, and `stop` calls
  it, so the relay never waits on a write nobody reads.

The relay's rule stays as its package doc states: a turn is `lost` when the
agent's output ended first and `failed` when the relay failed first.

## Rejected Options

- **Teach the relay to treat a failed write as the agent ending.** That
  changes `internal/acp`'s rule and `TestRelayFailsWhenItsAgentOrTranscriptCannotBeWritten`,
  and in production only the feed's closes make that write fail.
- **A writer that drops whatever the relay sends after the feed closes the
  input.** It would also keep a late request from a live CLI from failing
  the relay, which this unit doesn't mean to change.

## Refute-First Findings

- **`stop` could hang on a relay write nobody reads.** Disproved by trace:
  `stop` calls `agentEnded` before any wait, which starts the discard if the
  supervisor hadn't. The neighbouring tests in `./internal/cordon/...` and
  `./internal/acp/...` pass with the race detector, with no timeout.
- **The CLI's stdin copier (`process.go`) could block on the open input.**
  Disproved by trace: `cmd.Stdin` is an `*os.File`, so `Wait` doesn't wait
  on that copier, and `stop` closes the input reader, which ends it.
- **The discard goroutine could outlive the session.** Allowed: it ends when
  `stop` closes the input, and `supervise` defers `stop` on every path after
  `newACPFeed`. A new caller that skips `stop` would leak it.

## Left Out

`run` still closes the input of a CLI it hasn't seen exit, so a late answer
can fail the relay in two cases. A live CLI may keep reading but ignore
`session/cancel` past the end grace. A canceled session's CLI may also stop
reading and send a request in the window between `run` closing its input
and `watch` ending it. Both are read from the code, not reproduced. They
behave as before this change, and the contract leaves them out.

## Revisit When

`AntigravitySession` gets a caller (`doc.go` says nothing routes to it
yet), or the relay gains a reason to write to the agent after its output
ends.
