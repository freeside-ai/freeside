# A Cordoned Writer Asks the CLI for Its Usage

A cordoned implementation or remediation writer now ends its turn with the
CLI's own usage answer, as a ward writer does, so a cordoned-mode daemon's
Usage window gets Claude readings again (#4788). Tier A by path:
`internal/cordon/`, `internal/cordonhost/`, `internal/exec/claude/spec.go`,
`internal/daemoncompose/cordon_gate.go`,
`internal/daemoncompose/cordon_adapter_proof.go`, and
`internal/credential/claude_usage_collector.go`.

## The Supervisor Asks, Not a Driver

Chose to have the cordon's supervisor write the request over porting the
ward's `usage_driver.cjs`, because the supervisor already owns the CLI's
stdin as a stream of JSON messages (the steering inbox) and decides when to
close it. A driver in front of the CLI would be a second program in the
sandbox between the operator's messages and the CLI, and a second owner of
stdin.

- **Prompt first, no `initialize`.** The ward driver sends `initialize`
  before the prompt. The cordon already sends the prompt as the first
  message, and the pinned host CLI needs nothing before it.
- **One fixed request, once, after the last result.** When a turn ends with
  no message waiting, the supervisor marks the input closed (so a late
  operator message is refused exactly as before), writes one
  `get_usage` control request with the fixed id `usage-read`, and closes
  stdin when a control response with that id arrives, the CLI exits, or 15
  seconds pass. The request is a constant; nothing the CLI prints chooses
  what is written to it.
- **The answer is read only to stop waiting.** The supervisor matches lines
  of at most 64 KiB, only while the request is outstanding, and never parses the
  answer's content. The answer reaches the daemon in the transcript,
  unchanged, and the stage pipeline's existing extractor decides whether it
  is a capture. The CLI's exit status still ends the run, so a missing,
  refused, malformed, or late answer costs at most 15 seconds and changes no
  outcome.
- **Scopes only where usage is read.** Only a usage-reading writer runs with
  `CLAUDE_CODE_OAUTH_SCOPES=user:inference user:profile`, the hint the ward
  writer already runs with. Nonessential traffic stays disabled and the
  token stays on fd 3.

## Who Reads Usage

Chose an explicit `AskUsage` flag carried from the Claude provider through
`stage.CordonLaunch`, the cordon gate, the host protocol, and the supervisor
request, over deriving it inside the cordon, because the cordon doesn't know
a run's stage. The provider sets it for implementation and remediation
writers and their conformance proof, never for a specification (as in the
ward) or a review (which has its own launch). Every hop uses `omitempty`
and defaults to off, so a supervisor record or launch frame from an older
build reads as off, and a restart's recovery never starts asking.

## Codex Readings Come From #1718

The issue also asked that a Codex pool with no allowance source save an
`unsupported` attempt with a clear reason. This unit first added a fixed
`unsupported` Codex collector for that, but #1718's reader (#4823) landed
first and already answers `unsupported` with a reason when the host has no
pinned Codex CLI, credential input root, or sandbox support, so the
fallback was dropped rather than let it override that reader.

## What the Host CLI Does

Measured against the host CLI 2.1.348 with synthetic credentials, the
cordon's exact arguments, the token on fd 3, nonessential traffic disabled,
and a loopback mock API sending rate-limit headers, network outside loopback
denied:

- **The request is answered at once.** `get_usage` written after the turn's
  `result` was answered within milliseconds, and the CLI exited 0 once stdin
  closed. It made one `POST /v1/messages` and no other request.
- **The mock gets no windows.** Under the scope hint the answer said
  `rate_limits_available: true` with `rate_limits: null`; without it,
  `rate_limits_available: false`. Sending `initialize` first changed
  nothing, and neither did allowing nonessential traffic or adding the
  top-level reset header. On 2.1.282 the same kind of mock got windows
  seeded from the headers (`devlog/2026-11-04-0929-claude-writer-usage-capture.md`),
  so 2.1.348 seeds them from something the mock doesn't send.

An answer with no windows is not kept, so the pool keeps its last readings
and its attempt explains why. Whether the real provider's answer carries
windows on 2.1.348 is unverified: the opt-in `TestLiveClaudeWriterUsage`
runs the ward image's CLI, not the host's, and a live cordoned turn spends
real subscription usage, so it needs the owner's consent.

## Refute-First Review

A fresh-context reviewer tried to refute the change before commit, and ran
the cordon's inbox and usage tests three times under the race detector. It
could not refute these: the feed's concurrency (the answer matcher, its
deadline, and the CLI's exit each release the wait, with no double close or
leaked goroutine), message order and the late-message refusal, an unchanged
transcript and exit status, an unchanged launch when the flag is off,
version skew (the launcher build hash refuses a mismatched host launcher,
and old records read as off), the flag reaching only implementation,
remediation, and their proof.

Its findings and what became of them:

- **A record check refused the flag on a non-writer launch.** No code path
  writes that record, and supervisor records are trusted, so the check was
  removed.
- **A deadline could fire while the request write is blocked.** Reachable
  only when steering frames fill the stdin pipe; closing the pipe releases
  the blocked write, so the wait still ends within 15 seconds. Disproved by
  reading `io.Pipe`; no test added.
- **A CLI that never answers adds up to 15 seconds to every writer and
  proof.** Allowed: the run's outcome doesn't change, and only a stall limit
  set under 15 seconds would turn that wait into a stall.

Revisit when the host CLI pin moves, or when a live cordoned turn's answer
has no windows: then the request needs whatever the CLI now seeds from.
