# Keep The Codex Access Snapshot Outside The Run And Close The CLI's File Tools

Chose to keep the run's access-only snapshot off every path the run can
read while the CLI runs, with a supervisor-hosted relay that adds its
token to the CLI's model requests, plus a cordon-owned tool closure
proved against the pinned CLI before use. Rejected leaving the snapshot
readable to the run's commands (the limit #4394 measured and
`devlog/2026-12-10-1846-cordoned-codex-review.md` accepted), and
rejected the plan's per-launch process-path rule as the whole answer.
The owner wrote #407's contract and plan; the agent measured Codex
0.177.4 offline and departed from the plan's mechanism where the
measurements below required it.

## A Process-Path Rule Can't Keep A File To The CLI

The first design let only the pinned binary read the snapshot
(`given/auth.json`), let only `sandbox-exec` start that binary, and
closed the CLI's file tools. Commands, `cat` through a link, and aliases
of the CLI were refused, and the CLI still authenticated. The
refute-first pass then showed the CLI applies an `apply_patch` heredoc
carried by an `exec_command` call inside its own process, whatever the
model list says (`apply_patch_tool_type` null does not stop it), so an
`*** Update File:` hunk with `*** Move to:` copied the snapshot to a
readable path. Seatbelt sees only the CLI's path, so no rule can tell
that read from the CLI's sign-in read.

Measured alternatives: a one-shot FIFO fails because the CLI opens
`auth.json` about seven times before its first request;
`CODEX_ACCESS_TOKEN` alone does not authenticate the CLI. Chose the
relay instead. The daemon stages the snapshot in the given directory,
which the rule file denies to every process, the CLI included. The
supervisor, outside the sandbox, reads and removes it before it starts
the CLI, writes an inert `auth.json` (the account id and expiry under
unsigned tokens), and serves a loopback relay at a random path that the
CLI uses as its model provider. The relay accepts only `POST` to
`/responses` and `/responses/compact`, replaces the bearer and account
header, drops cookies, and forwards to
`https://chatgpt.com/backend-api/codex`; it refuses the CLI's token
refresh and every other path. It lives in the supervisor so a detached
run keeps it across a daemon restart. `/responses/compact` is allowed
for remote compaction on long runs; only `/responses` is exercised
offline.

Accepted limit: the relay's address is in the CLI's arguments, so the
run's commands, or another process of the run's user, can send model
requests through it while the run lasts. That spends the admitted
identity's quota but never exposes the token. Rejected a header secret,
since it would sit in the same arguments or environment, which `ps`
shows to the same user.

## The Cordon Owns The Closure, And Proves It Per Pin And Model

Chose to seal the CLI's own bundled model list
(`codex debug models --bundled`, run under the launch's rules) by
setting, for every model, `apply_patch_tool_type` null,
`experimental_supported_tools` empty, text-only input, and no search
tool, and to pass it as `model_catalog_json` with `--disable` for apps,
image generation, agents, goals, hooks, plugins, browser and computer
use, and `view_image`. Measured: that leaves exactly `exec_command`,
`write_stdin`, and `message_user`; without `--disable view_image`,
`view_image` stays offered even with text-only input. Rejected: a
hand-written catalog, which would drift from the pin's model metadata;
and trusting flags alone, since many features are on by default and a
new build can add tools.

The cordon appends the closure itself, accepts only the configuration
keys Freeside's launches set, and refuses caller arguments that would
reopen it (`--enable`, a profile, an image, an attached short flag) or
resume a session, so a caller bug can't widen it. Before the first launch of each model on a pin, the
daemon runs the pinned CLI under the launch's exact rules, through the
supervisor's relay, against an in-process stand-in provider with an
inert snapshot, and refuses the launch unless every request carried the
staged snapshot's token, offered only those three tools, and the
scripted command ran, and neither a request body nor any file in the
run's directory holds the token afterward. Mutations confirm it: a relay
that doesn't add the token, or a CLI sign-in that carries the real one,
fails the probe. Unknown `-c` keys are
hard errors in this CLI, so a renamed key fails the probe instead of
passing silently. The probe grants no capability: the adapter's
conformance row still comes only from the real start proof.

A second, cheaper probe runs before every launch, with a stand-in
program at the CLI's held path, and checks the rule file on this host:
reads of the snapshot, by that program too and through upper-case,
data-volume, and file-number aliases, commands, hard links, and renames
are refused. Weakened-rule tests show the probe catches a missing read
or write rule.

## No Companion Executables

Chose to retain and bind only the `codex` binary. Measured: the retained
single-file copy runs `exec` turns with neither `codex-code-mode-host`
nor `codex-exec-server` beside it, so the required helper set for our
flags is empty. No helper could read the snapshot anyway: nothing in
the run can. Revisit when a pin needs a helper
to run a turn: the retained set and the probe must then bind it.

## Credential Work Moved Out Of Ward

Chose to move the Codex subscription enrollment, refresh, renewal,
adoption, and store-lease logic into `internal/credential` with one
implementation, Ward delegating inward, over a parallel native copy.
The cordoned snapshot is now read by `credential.CodexAccessReader`,
which binds it to the admission: enabled OpenAI identity with an account
binding, the admitted enrollment and current unmarked generation, the
generation's store path, and the host store's account, rechecked after
rotation. Rotation appends no generation, so the manifest digest stays
the enrollment-time one and is not compared to the rotated bytes.

## The Writer Starts Fresh, And Nothing Composes It Yet

`Backend.CodexWrite` shares the review's staging and rules, runs in a
seeded worktree, and exports only after a proved, successful end. Every
launch is `--ephemeral` and resume is refused, because #401 left no
proof that a resumed rollout can't replace instructions. No stage wires
the writer (#408) and no writer conformance row exists, so a review
row never covers it.

## Refute-First Findings

- The `apply_patch` interception copies the snapshot: confirmed, fixed
  by the relay above.
- A spaced key (`-c 'model_provider ="x"'`) and attached short flags
  (`-pNAME`, `-iFILE`) passed the refusal list: confirmed, fixed by
  accepting only the four configuration keys Freeside's launches set and
  refusing any attached short flag.
- The closure probe's nonce check passed on the tool call's own
  arguments: confirmed, fixed by reading the nonce only from the
  command's output.
- `--output-schema` pointed at the snapshot would send it to the
  provider: disproved by the relay, since the snapshot is gone and denied
  before the CLI starts.
- A nested `sandbox-exec` could start the CLI with its reading right:
  moot, since no process holds a reading right now.
- The closure probe runs fixed arguments, not each launch's: allowed by
  decision, since launch arguments come only from the daemon's builders
  in `exec/codex`, pass a refusal list and a `-c` settings allowlist, and
  the closure flags are appended after them. A flag a later pin adds
  that opens a tool would pass the refusal list, so a pin update has to
  read the CLI's new flags.
- The snapshot read covers the review's context deadline, or now plus
  the floor without one: checked, unchanged from Ward.

Revisit when a Codex build changes its tool registry, catalog schema,
helper set, or provider endpoints; when writer resume gets a proof of
safe session state; or when #3477 narrows `host_open` egress.
