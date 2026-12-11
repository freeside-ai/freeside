# Run A Moved Cordoned Task's Codex Review Under The Cordon

Chose to run a Codex reviewer of a task whose mode resolves to cordoned as
a fifth cordon launch kind, `codex_review`, on the daemon host's cordon,
with Codex's own sandbox off and an access-only credential in a per-run
`CODEX_HOME`, over keeping Codex reviews refused and held
(`devlog/2026-12-10-1900-cordoned-claude-review.md`, #4420). The owner
wrote the issue's contract and plan and accepted the credential placement
and its two open limits; the agent measured the CLI and made the choices
below where the plan left the mechanism open.

## Codex's Sandbox Is Off; The Cordon's Profile Contains The Run

The launch runs `codex exec` with `-s danger-full-access`, as the Claude
launch runs with its sandbox off. Codex's own sandbox applies a Seatbelt
profile, and a process already under the cordon's profile can't apply
another: measured, `codex sandbox` under the cordon's rule file fails with
`sandbox_apply`. The cordon's rule file is the containment either way: the
checkout and `given/` stay read-only, the protected roots and the owner's
`~/.codex` stay denied, and the run-end proof kills every process in the
launch's sandbox. Rejected: Codex's read-only or workspace-write mode,
each of which applies its own Seatbelt profile inside the cordon's.

## Where The Credential Sits, And What That Leaves Open

`CODEX_HOME` is a directory of the run's own holding two symlinks:
`auth.json`, to an access-only file at `given/auth.json` whose refresh token
is empty, and `AGENTS.md`, to the review's trusted instructions. The daemon
refreshes the review identity's token under its lease, as a warded review
does, and refuses a token that won't last an hour from now. The supervisor
removes the file when the program exits or the run is ended lost, not at
release, to keep its life short.

Two limits stand, each owned by an open issue:

- **The run's commands can read the file (#4394).** A reviewer steered by
  the candidate's text could print or send the access token. It can't
  mint a new one, because there's no refresh token.
- **Egress is `host_open` (#3477).** A run can reach any host, OpenAI's
  refresh, update, and telemetry hosts among them. The store contract's
  egress clause doesn't hold for this launch until #3477 lands.

## What The Pinned CLI Was Measured To Do

Measured on `codex-cli 0.172.0` (Homebrew cask, darwin-arm64) under a
scratch copy of the cordon's rule file, before any launch code was written:

- **Prompt on stdin:** `codex exec ... -` reads the prompt from stdin.
- **A turn under the cordon:** with `-s danger-full-access` and the warded
  launch's other arguments, a turn completes under `/usr/bin/sandbox-exec`
  with the rule file.
- **Access-only credential through a symlink:** a turn completes from an
  access-only `auth.json` reached through a symlink in a per-run
  `CODEX_HOME`.
- **The `--json` stream:** the whole final message is one `agent_message`
  item. The stream shows one `thread.started` and one `turn.started` per
  turn and names no MCP server or project doc; with
  `project_doc_max_bytes=0`, a decoy `AGENTS.md` in the checkout isn't
  read, so instructions come only through `CODEX_HOME`.
- **Skills:** the launch's `HOME` is the owner's, so Codex lists the
  owner's `~/.agents/skills` and the checkout's `.agents/skills` in the
  prompt, and `--ignore-user-config` doesn't stop it. With
  `-c skills.include_instructions=false`, neither list reaches the prompt
  (`codex debug prompt-input`). The fresh-context review found this; the
  proof's fixture now carries a decoy skill in the checkout, which reaches
  the prompt without the switch, so severance is judged on it too.
- **A child with no model call:** `codex sandbox -c
  sandbox_mode="danger-full-access" -- <program>` starts the program as
  the CLI's own child, with no model call and no login, so the cordon asks
  the pinned Codex CLI the same approval question it asks the agent CLI,
  and refuses a launch if the CLI holds screen recording or accessibility.

The account's ChatGPT plan doesn't serve `gpt-5.5`; the live runs used a
model it serves. The host pin (0.172.0) differs from the warded image's
harness build (0.162.1), so the conformance row's adapter names the warded
build while the pin is proved separately by the cordon's suite at each
start.

## The Owner's Home Stays The Launch's Home

Rejected: a per-run `HOME` for the Codex launch, which would also hide
the owner's skills. The tools a cordoned run starts find the owner's
installs and caches through `HOME` (mise keeps its installs under
`~/.local/share/mise` by default), so a Codex reviewer with another home
could fail to run the project's tools where a Claude reviewer can. The
skills switch closes both skill lists without that cost.

## The Proof Keeps Its Own Row And Recovery

The start proof runs the Codex review launch beside the Claude launches,
judges it from the `--json` stream against a fixture whose `AGENTS.md`
holds a decoy token, and writes the Codex review adapter's row for the
`review` launch. Its recovery record names its vendor, so an interrupted or
failed Codex proof fails only the Codex row and never costs the Claude
review or writer rows. Without a pinned Codex CLI the proof doesn't run,
and a cordoned Codex review holds under the existing launch-coverage gate,
which this unit leaves unchanged.

The proof refreshes the credential under a constant run id,
`cordon-adapter-conformance`, that has no run row, so the re-enrollment
attention item, which names a run, can't be recorded for it, and the store
error reads as transient. The proof treats a re-enrollment refusal as
final and fails the Codex row, rather than retrying against a dead
refresh token. The operator sees the failed row and the coverage hold; a
warded review of that identity records the re-enrollment.

Resolving the proof's role now waives auxiliary inference control for a
review launch, as review admission already does, so a reviewer line whose
adapter can't control auxiliary inference still resolves for its proof.

## The Unit Is A Contract Unit

The cordon section of the instance settings gains `codex_cli` and
`codex_cli_sha256`, set both or neither, which changes a shared domain
type. The owner relabeled the issue `kind:contract` for that reason on
2026-12-10, and the unit carries the fields with their first consumer. The
fields are optional, so a stored section without them still decodes and
needs no migration.

## Refute-First Findings

A fresh-context reviewer tried to prove the change wrong before push:

- **The owner's and the checkout's skills reached the prompt:** confirmed
  by `codex debug prompt-input`, and fixed by the skills switch and the
  decoy skill above.
- **A re-enrollment refusal retried forever:** confirmed by the trace
  through `MarkCodexAuthNeedsReenrollment`'s `GetRun` on the proof's run
  id, and fixed by failing the Codex row on that refusal.
- **The launch doesn't re-check the snapshot just before it starts:**
  allowed. The warded launch re-checks re-enrollment and lifetime right
  before start; the cordoned launch checks them once, when it reads the
  snapshot, a few seconds before the program starts. The token it holds
  stays valid for at least the hour floor, and a re-enrollment mark set
  in that window concerns the refresh token the run never gets.

A second round at the fixed revision found no blocker:

- **The judge could credit instruction delivery from a command that read
  the instructions:** `CODEX_HOME` names the linked `AGENTS.md`, so a
  Codex build that stopped loading it could still quote the token after
  a `cat`. Fixed: a `command_execution` item that carries the
  instruction token withholds `instruction_delivery`, and with it
  `context_severance`.
- **An interrupted proof leaves the access-only file when the daemon
  restarts with no cordon backend:** allowed. The file sits under the
  daemon's own state root, which the threat model trusts, and its token
  expires within hours; recovery with the cordon back on ends the run
  lost and removes it.
- **A review provider switched across a restart reads a cordoned
  review's transcript with the other vendor's parser:** allowed. The
  review fails closed as a contradiction.
- **The pinned CLIs can be replaced between proofs by a cordoned
  writer:** not new. The agent CLI's pin has the same gap; the Codex
  pin adds a second binary of the kind.
