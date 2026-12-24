# Seal Code Mode And Agent Tools, And Read Every Nested Tool Offer

Chose to turn off code mode and the model list's own agent tools in the
sealed Codex model list, and to make the closure proof read every place a
request can declare a tool. Rejected approving the tools the models
actually offered, and rejected moving the reviewer to a model that
already passed. This extends
`devlog/2026-12-17-1954-codex-snapshot-closure.md`; its claim that
sealing leaves exactly three tools held for `gpt-5.5` but not for the
approved reviewer. The agent chose the mechanism; #5015 set the limits.

## What Failed

The approved launch is Codex 0.177.4 (SHA-256
`6d04966587a2a8e4673cb93d1e2ea42c750b272b30abfa03c69e70a32012dd53`),
`gpt-6.1-sol`, native effort `high`. Its first failing check is the tool
closure, before any review checkout is staged: "model request 0 offered
no command tool". The file challenge after it was never reached.

The bundled model list sets three fields the seal left alone:

- `tool_mode: code_mode_only` replaces `exec_command` with a code-running
  `exec` tool and `wait`.
- `multi_agent_version` offers agent tools even with
  `--disable multi_agent`.
- `use_responses_lite` moves tool declarations out of the request's
  `tools` and into an `additional_tools` input item.

So the hold was right: the launch offered tools nobody approved. The
reason it gave was incomplete, because the check read only `tools`. The
same gap was unsafe in the other direction: an unapproved nested tool
beside a valid top-level command would have passed.

## Choices

- **Seal both fields to null.** All 15 models bundled with the pin then
  offer exactly `exec_command`, `write_stdin`, and
  `message_user.request_user_input`. Feature flags alone don't do this.
- **Leave `use_responses_lite` as the CLI ships it.** It is how the
  provider expects these models to be called, so turning it off would
  trade a tool question for a protocol one. The check reads the nested
  form instead.
- **Refuse what the check doesn't know.** An unknown request field, input
  kind, or tool kind, a duplicate name, or an empty declaration fails the
  proof. A new CLI build that declares tools somewhere else then holds
  the review instead of passing unread.

The approval digest covers the launch's arguments with the model list as
a placeholder, so this change moves no approval. It only narrows what an
approved launch can call.

## Refutation Results

- Confirmed and fixed: a nested agent tool beside three approved tools
  passed the old check.
- Confirmed and fixed: an independent reviewer showed that a first
  version refused unknown fields only at the request's top level. Tools
  declared in a message part, beside a nested declaration, in the
  request's metadata, or in its tool choice passed. The check now decodes
  each of these strictly.
- Disproved by a check: a model could still call a sealed tool without
  being offered it. Under the sealed list the pinned CLI answered
  "unsupported call" to `exec`, `spawn_agent`, `list_agent_models`,
  `apply_patch`, and `view_image`, for both `gpt-6.1-sol` and `gpt-5.5`.
- Disproved by a check: the review proof could pass on a value that only
  the command saw. With the finding's value left out, the same run
  proved everything but `read_tools`.
- Allowed: the closure proof sees two turns. A tool the CLI would first
  offer later in a long run, or after it compacts one, isn't observed.
- Allowed: the model's built-in instructions still mention code mode's
  `exec`. Whether the real model uses `exec_command` well without it is
  known only from a live proof.

## What This Doesn't Show

The recorded missing-nonce failures from 16 to 18 December came from a
later stage under older builds. Replaying a missing nonce reproduces the
hold, not the reason the model left the value out, so their cause stays
unknown. No live review ran for this change. Recovery needs #4906's
preparation and the owner-attended run in #4907.

Revisit when the Codex pin changes, or when a bundled model needs code
mode to review usefully.
