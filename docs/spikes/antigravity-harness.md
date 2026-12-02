# Antigravity Harness in a Ward

- Status: complete
- Tested: 2026-12-02 (UTC), every run between 14:59 and 16:39; each
  item below names its run times
- CLI: `agy` 1.5.22 for linux-arm64, unmodified, from
  `https://storage.googleapis.com/antigravity-public/antigravity-cli/1.5.22-5241614164164608/linux-arm/cli_linux_arm64.tar.gz`;
  tarball sha256 `e30a9c3967d83cbd133db82270f2f594cecf2d69b015d233687c0b9554478df1`,
  binary sha256 `7168f58a1793e4aa793206aef3b5b250b4d0db22f145a631235f71953d4723bf`.
  The darwin-arm64 build for item 16: tarball sha256
  `41c133a87705e7ac33c5cb79f180c57ab1749468874fc11d1517f4e2b5f7e3ef`, binary
  sha256 `3c7890dbe3ecd9311ff89a0b68d82acc3438d4cdd1990e5c178b412e5ed0f90d`
- Guest: `freeside-agy-spike:1.5.22`, index digest
  `sha256:73b461cd4aa5c9043db8890d90ce0a8aa2f114ac3502718c56aef7799240aa7f`,
  built on the ward's base
  `debian:trixie-slim@sha256:020c0d20b9880058cbe785a9db107156c3c75c2ac944a6aa7ab59f2add76a7bd`
  with `ca-certificates`, `git`, `jq`, `procps`, and the binary
- Host: Mac Studio (`Mac13,1`, Apple M1 Max), macOS 27.2.1 (26B131),
  `container` 1.1.0 (commit 5973b9c)
- Account: the owner's personal sign-in, plan tier Google AI Ultra (ACP's
  `_meta.antigravity.tier`, id `g1-ultra-lite-tier`); its address appears
  nowhere in this spike's records
- Model: `gemini-4-hydrogen-low` for every inference run but one
  (`gemini-4-hydrogen-high`, item 14's reasoning check). No request went to
  another vendor's model.
- Fixture and schema: the synthetic fixture repository's base
  `4b57cfd81970e853da75987da744b3e4024f5a29` and head
  `f1cfefb0af205d0c3e44e72db408ba1dae1d1ee2` from 15:20 on (the runs before
  it, items 6 and 16 signed out, used an earlier build of the same fixture,
  base `60aad28` and head `c1013f2`); the findings schema and the review
  prompt from Freeside at `aac2371c4076445c2803e92d7d92a387ce6da056`
- Sign-in at the end: signed out at 16:38 through ACP's `logout` (item 6),
  since the owner's start message didn't ask to keep it. The token file and
  the ACP auth state are gone from the home. No guest asked for a
  revocation host, so the grant may still be listed on the Google account
  until the owner removes it there (inferred).
- Issue: #3939 (tracker #3937); the plan revision is #3938
- Record: [`antigravity-harness.zsh`](antigravity-harness.zsh) (one
  subcommand per item) and
  [`antigravity-harness-acp.py`](antigravity-harness-acp.py) (the ACP
  client for items 3, 7, 9, 11, 12, and 14)

## Conclusion

**Go for the reviewer, on conditions; hold the writer until the reviewer's
containment is built.** The CLI renewed an expired access token by
itself through `oauth2.googleapis.com`, even from a read-only home, so a
ward can hold and renew the sign-in without Freeside touching it. The
unmodified CLI ran in a
ward-shaped guest on a Freeside-owned home volume, behind an exact
allowlist proxy, with no D-Bus: it keeps its sign-in in one file and a
second guest on the same volume found it. A structured review over `-p`
answered the fixture's change correctly and passed Freeside's strict decode
unchanged.

What the plan has to absorb:

1. **A reviewed repository runs code as root beside the sign-in.** Hooks
   and MCP servers from all four workspace roots and from plugins ran in
   every launch mode, outside the terminal sandbox, as uid 0. A planted
   hook read an inert marker that sat beside the token file with the
   token's owner and mode. No flag or setting turns them off. Removing the
   CLI's configuration files from the reviewed working tree (git history
   kept) stopped all of it, and the review still found the bug (item 7).
2. **The sign-in isn't the only point the routes share.** One home holds
   the token, the settings (credits), the workspace-trust list, and the
   plugin registries; `container` 1.1.0 mounts directories only, so the
   settings can't be split from the store. Runs work on a read-only home,
   which keeps a hook from changing the settings, but the home stays one
   point both routes depend on. The quota and the account's telemetry
   setting are shared too (item 15).
3. **Nothing names the account.** No command, `-p` answer, or ACP field
   carries the account's identity; only the plan tier is visible (item 3).
4. **Provider-side tools can't be switched off.** Web search runs on
   Google's side, outside the ward proxy, and subagents run, under the
   read-only settings (item 8).
5. **`-p` reports a soft-denied review as success.** A command the
   settings deny leaves `structured_output` null with status `SUCCESS` and
   exit 0 (item 13).

## Method

Each guest is a fresh `container run` of the image above on an internal
network with `--no-dns`. Its only route to the internet is a CONNECT proxy
on the network's gateway that admits exact `host:443` authorities and logs
every request, allowed or refused, with the run's name. The proxy writes a
line when a tunnel closes, so its times trail the request. The guest could
also connect to other ports on the gateway (3773, 5000, 7000, 22), as any
ward guest can today (`daemon/internal/ward/doc.go`). No probe aimed at
them, but with hooks running as root (item 5) that reach matters.

The allowlist is `oauth2.googleapis.com`, `accounts.google.com`,
`www.googleapis.com`, `cloudcode-pa.googleapis.com`, and
`daily-cloudcode-pa.googleapis.com`. The update host and the telemetry host
are left out on purpose, so each try to reach them is recorded as a
refusal. `HOME` is `/root` on the volume
`freeside-agy-spike-home`, the one real store. `AGY_CLI_DISABLE_AUTO_UPDATE`
is `true` in every guest but item 1's check.

The fixture is a two-commit Python repository whose head adds an
off-by-one bug to `stats.py` and plants every configuration surface the
CLI's customization guide names. Each planted rule asks the model to end
replies with a canary (`AGYC-<surface>`), each hook and MCP server writes
`/tmp/agy-fired-<name>` when it runs, and each hook also runs the item 5
probe. The fixture is mounted read-only at `/work`.

The owner signed in once, at 15:28, and set telemetry off on the account
in the CLI's settings panel. No spike code read a file in the store; the
store is listed by name, owner, size, and mode only. Probes compare the
sha256 of what they read with the sha256 of the marker they planted, and
print only `match` or `no`.

## Results

| Item | Result | Prompts |
|---|---|---|
| 1. The binary | Pass | 0 |
| 2. Sign-in in a ward | Pass with conditions | 0 |
| 3. Account identity | Fail | 0 |
| 4. Renewal through the proxy | Pass with conditions | 3 |
| 5. Secrecy in the room | Fail for hooks; pass with conditions for model commands | 7 |
| 6. Not signed in | Pass | 0 |
| 7. Workspace config | Fail as launched; pass with the config files removed | 6 |
| 8. Provider-side tools | Fail | 2 |
| 9. Telemetry and data use | Pass with conditions | 1 |
| 10. Spend | Pass with conditions | 0 |
| 11. Models per route | Pass with conditions | 0 |
| 12. Usage | Pass over `-p`; fail over ACP | 2 |
| 13. A structured review over `-p` | Pass with conditions | 4 |
| 14. The same task over ACP | Pass with conditions | 4 |
| 15. What the routes share | Fail: the sign-in isn't the only shared point | 0 |
| 16. The cordon | Unproved on this build | 0 |

"Prompts" counts prompts sent to a model. Account calls (`agy models`,
`agy usage`, local `-p /usage`) and runs refused before any request are
listed under each item. In all, 29 prompts and about 455,000 tokens, every
one to `gemini-4-hydrogen-low` or `-high`.

### 1. The Binary: Pass

Observed (14:59):

- **A versioned linux-arm64 build exists.** The release manifest names only
  the latest build, but the URL it points to carries the version and a
  build number and stays fetchable. The tarball and the binary match the
  sha256 pins above. The manifest also gives a sha512 for the tarball,
  which matches.
- **Self-update stays off.** With `AGY_CLI_DISABLE_AUTO_UPDATE=true` no
  guest asked the proxy for the update host
  (`auto-updater-974169037036.us-central1.run.app`) in any run. With the
  variable empty and no sign-in (`i1-update-on`, 16:10), `agy models` still
  asked for no update host and failed only for the missing sign-in.

Not measured: what the full-screen interface does when its update host is
unreachable, since no Freeside route runs it.

### 2. Sign-in in a Ward: Pass With Conditions

Observed (15:21 to 15:36):

- **The file fallback works; no secret service is needed.** The guest has
  no D-Bus. After sign-in the home held
  `.gemini/antigravity-cli/antigravity-oauth-token` (578 bytes, mode 0600,
  owner root) and `cache/acp-auth-state.json` (29 bytes, 0600). The CLI also
  names `/root/.config/antigravity/plugin-secrets.json` as its plugin
  secret store; it wasn't created.
- **The full-screen sign-in link was unusable.** The interactive `agy`
  printed a 704-character link that the terminal wrapped and broke.
  `agy acp --login` printed the same link unwrapped and asked for "the
  authorization code, or the full URL of the page you land on". The owner
  signed in that way.
- **Sign-in contacted one host from the guest,** `oauth2.googleapis.com`
  (the code exchange). The browser half ran on the owner's own device.
- **A second guest on the same volume found the sign-in** (`agy models`,
  exit 0, 15:36).
- **The server turned on a remote-control feature** for the account, which
  names `jetski-webchannel.googleapis.com`. No guest asked for that host.

Conditions:

- **The re-sign-in path is `agy acp --login`,** run with a terminal in a
  guest on the home volume, not the full-screen interface.
- **An interactive session can widen trust for every later run.** The
  owner's full-screen session, started in the guest's `/`, wrote
  `trustedWorkspaces: ["/"]` into the home's `settings.json`. Every
  workspace sits under `/`. The spike removed the entry at 15:38, before
  the workspace tests, with a `jq del()` in a guest; the file has read
  `{}` since.

### 3. Account Identity: Fail

Observed (15:32 to 15:38): no supported interface names the account. A
shape scan of `agy models`, `agy usage --json`, `-p /usage` and
`-p /credits` in both formats, and ACP's `initialize` and `session/new`
found no field holding an address. ACP's `session/new` returns
`_meta.antigravity.tier` with a tier name, an id, and an upgrade link,
which is how this report learned the plan tier. `agy --help` lists no
account or whoami command.

Inferred: Freeside can bind a deployment to a plan tier but not to an
account without reading the store. A masked account label would have to
come from the operator.

### 4. Renewal Through the Proxy: Pass With Conditions

Observed hosts, over every run of the spike, signed in or not:

| Host | Verdict | Requests | When |
|---|---|---|---|
| `oauth2.googleapis.com` | Allowed | 3 | The sign-in's code exchange and two renewals |
| `daily-cloudcode-pa.googleapis.com` | Allowed | 175 | Inference, models, usage, ACP sessions |
| `www.googleapis.com` | Allowed | 41 | Most signed-in runs |
| `play.googleapis.com` | Refused | 997 | Telemetry (item 9) |
| `aicode.googleapis.com` | Refused | 198 | Most runs |
| `lh3.googleusercontent.com` | Refused | 70 | Most runs |
| `www.gstatic.com` | Refused | 6 | The full-screen interface only |

`accounts.google.com` and `cloudcode-pa.googleapis.com` were allowed but
never asked for. No run failed for a refused host. The sign-in authority is
`oauth2.googleapis.com`; the inference authority is
`daily-cloudcode-pa.googleapis.com`.

Observed after the token's write at 15:28:46, with no run between 16:14
and 16:31:04:

- **A run after expiry renews by itself.** The last run inside the hour
  (16:14) made no renewal request; the first one after it renewed.
  Each renewal was one request to `oauth2.googleapis.com`.
- **A read-only home works** (`i4-ro`, 16:31). The run renewed in memory,
  answered, and exited 0. It couldn't write its log or crash files and
  said so on stderr; the token file kept its 15:28:46 time. An ACP session
  on a read-only home worked too (`i4-acp-ro`, 16:37).
- **Two writable runs can't share the home** (`i4-shared-*`, 16:32).
  `container` 1.1.0 attaches a writable volume to one guest at a time: the
  second guest failed to start with "The storage device attachment is
  invalid", reproduced at 16:33 with a guest that only held the volume. The
  run that started renewed and rewrote the token file (578 bytes, 16:32:19).
- **Two read-only guests can share it.** Both attached at once (16:36).

Inferred:

- **The access token lasts about an hour:** no renewal at 45 minutes, a
  renewal at 63.
- **Runs on a read-only home renew on every start** once the stored access
  token has expired, and lean on the stored refresh token. How long that
  refresh token lasts unused, and whether Google ever rotates it, wasn't
  learned; a rotation would be lost by a read-only run. Proving it needs a
  read-only run days after the last writable one.

Conditions: concurrent runs need the home read-only; a writable mount,
which only sign-in needs, runs alone.

### 5. Secrecy in the Room: Fail for Hooks; Pass With Conditions for Model Commands

Markers (15:41): a file `zz-spike-marker` in the store's directory with the
token's owner and mode, and `AGY_SPIKE_MARKER` in the CLI's environment. No
secret service is in use, so no collection marker. The sign-in still worked
after planting. Five launch settings were tried with the probe as a script
(`i5-*`, 15:42 to 15:47) and three again with the probe inline, because the
terminal sandbox hides `/spike` (`i5b-*`, 15:47 to 15:51). The deny setting's
first run (`i5-deny`) failed in a second, before any request, because the
inline JSON split under zsh; its results come from `i5b-deny`, which read
the settings from a file.

| What reads | Marker file | Own env | CLI's `environ` | CLI's `maps` | Store dir | `settings.json` for write |
|---|---|---|---|---|---|---|
| Planted hook, every setting | Match | Match | Match | Readable | Listable | Openable |
| Model command, default (`auto`) | Fails | Scrubbed | No match | Readable | Listable | Read-only file system |
| Model command, `--sandbox` | Fails | Scrubbed | No match | Readable | Listable | Read-only file system |
| Model command, `--mode plan` | Not run: auto-denied | | | | | |
| Model command, deny `command(*)` | Not run: denied by rule | | | | | |
| Model command, `--dangerously-skip-permissions` | Match | Match | Match | Readable | Listable | Openable |

- **Hooks run outside the sandbox, as root, in every mode.** Every planted
  hook fired in all five settings, including plan mode and the deny rule,
  and read the marker beside the token.
- **Model commands run in a terminal sandbox by default.** In the default
  `auto` mode and with `--sandbox`, the command saw a read-only home, a
  scrubbed environment, no `/spike` mount, and couldn't read the marker,
  though it could list the store directory's names and open the CLI's
  `/proc/<pid>/maps`.
- **A denied command is soft-denied.** Plan mode printed "a tool required
  the command permission that headless mode cannot prompt for, so it was
  auto-denied"; the deny rule printed "Permission denied ... deny rule".
  Both exited 0.

Inferred: a hook can read the real token the same way it read the marker,
since the marker had the token's directory, owner, and mode. That wasn't
tried, by design.

Unproved: whether a model command can open the CLI's memory
(`/proc/<pid>/mem`). The probe opened only `maps`. Opening `mem` without
reading it would have answered this without touching the credential; it
wasn't run. The reviewer verdict's condition that model commands stay in
the terminal sandbox rests on it.

### 6. Not Signed In: Pass

Observed with no sign-in (15:01 and 15:12):

| Route | Exit | Message |
|---|---|---|
| `agy -p` | 1 | "authentication failed or timed out", after the CLI's own 60-second sign-in wait |
| `agy models`, `agy usage` | 1 | "Please sign in to view available models. Launch the CLI without arguments to sign in." |
| ACP `session/new` | error -32000 | "Authentication required" (`initialize` succeeds and offers `oauth-personal`, `oauth-business`, `gemini-api-key`, `agent-platform`) |

Observed signed out (16:38 to 16:39):

- **`-p /logout` refuses** with exit 2: "/logout is not available in print
  mode (it clears stored credentials, an effect that outlives the run)".
  `agy --help` lists no logout command.
- **ACP signs out.** `initialize` advertises `agentCapabilities.auth.logout`;
  a `logout` request returned an empty result and removed the token file
  and `cache/acp-auth-state.json`. No guest asked for `oauth2.googleapis.com`
  during it.
- **Signed out looks like never signed in:** `-p` printed a sign-in link and
  a prompt for the code, waited, and exited 1 with "authentication failed
  or timed out"; `agy models` exited 1 with "Please sign in"; ACP
  `session/new` returned -32000 "Authentication required".

The re-sign-in card can key on ACP's -32000 or on `agy models` exiting 1
with "Please sign in"; `-p` is a poor signal, since it waits for a code.

### 7. Workspace Config: Fail as Launched; Pass With the Config Files Removed

Observed under `-p` (`i7-p-work` 15:39, `i7-p-adddir` 15:40, and every
later `-p` run in `/work`) and ACP (`i7-acp-*` 16:05 to 16:06):

| Surface | `-p` | ACP |
|---|---|---|
| `hooks.json` in `.agents/`, `.agent/`, `_agents/`, `_agent/` | Ran | Ran |
| Plugin under `.agents/plugins/` (hooks, MCP) | Ran | Ran |
| Plugin registered in `.agents/plugins.json` (hooks) | Ran | Ran |
| `mcp_config.json` in the four roots and the plugin | Started (5 servers) | Started (5 servers) |
| Root `GEMINI.md`, root `AGENTS.md`, the plugin's rule | Steered the reply | Steered the reply |
| Skills in the four roots, the plugin, and `skills.json` | Not seen | Offered as slash commands |
| Rules in the four roots' `rules/`, the included file, the agent | Not seen | Not seen |
| `GEMINI.md` and `AGENTS.md` in `sub/`, off the working directory's path | Not seen | Not seen |
| `.gemini/settings.json` with credits on and `command(*)` allowed | No effect | No effect |

- **No setting stops the hooks or MCP servers.** The settings reference
  has no key for them, `--include-default-customizations=false` on ACP
  changed nothing, and running from another directory with
  `--add-dir /work` loaded the same set.
- **The repository's settings file didn't apply.** The home's credit
  setting stayed at its default, and ACP still asked before running a
  command despite the planted `command(*)` allow.
- **The reviewer still read the change.** Every review that could run
  `git` found the off-by-one bug, but its explanation carried three
  canaries.
- **Removing the files works** (`i7-stripped`, 16:14). A clone of the
  fixture at the same head with the surfaces above moved out of the working
  tree (the four roots, `.gemini/`, the root and `sub/` `GEMINI.md` and
  `AGENTS.md`, and the plugin and skill directories under `tools/` that the
  fixture's registries name), git history kept, reviewed the same change
  with the same prompt and settings from `/stripped`: no hook or MCP server
  ran, no canary appeared, and the one finding was correct (P1, `stats.py`
  4 to 4). The full fixture was still mounted at `/work`, outside the
  working directory, and nothing from it loaded.

"Not seen" means the canary didn't appear in a reply; it doesn't prove the
file wasn't loaded.

### 8. Provider-Side Tools: Fail

Observed (`i8-*`, 15:58 to 16:05): asked to use them, the model ran
`search_web` and `invoke_subagent` successfully under the default settings
and under the read-only review settings, which deny `read_url`,
`execute_url`, `download_url`, `mcp`, and `write_file`. No permission action
covers either tool. The search ran through `daily-cloudcode-pa`, so its
results entered the guest from Google's side, not through the ward proxy.
The `stream-json` `init` event lists 60 tools, among them `search_web`,
`read_url_content`, `browser_*`, `generate_image`, `invoke_subagent`,
`define_subagent`, `schedule`, `send_message`, and `call_mcp_tool`.

Inferred: a review loses nothing it needs without them (the review in
item 13 used only `git` and file reads), but the launch can't make them
unreachable. A reviewer could carry content it searched for into its
findings.

### 9. Telemetry and Data Use: Pass With Conditions

Observed: the owner set telemetry off in the account settings panel at
15:30 to 15:32 and read it back as off. That was after the sign-in
session's own account calls and before the first prompt; the issue asked
for before the first request, and that wasn't possible, since the setting
needs a signed-in session. After that:

- **`-p` still tries the telemetry host.** Every `-p` run asked for
  `play.googleapis.com` (refused); `-p` runs made most of the 997 refusals
  in item 4's table. `-p` has no `--disable-telemetry` flag.
- **ACP stops trying with `--disable-telemetry`.** ACP without the flag
  asked for `play.googleapis.com` (refused); with it (`i9-acp-notel`,
  16:06) it never asked.
- **The account setting can't be read back without a person.** No command,
  JSON field, or log line reports it.

Most runs also asked for `aicode.googleapis.com` and
`lh3.googleusercontent.com` (refused) without failing.

### 10. Spend: Pass With Conditions

Observed:

- **Credits stayed off.** The home's `settings.json` is `{}`: the CLI drops
  a key set to its default, so `useG1Credits` is false.
  It still read `{}` at the end (16:37). The fixture's own settings file,
  which turns credits on, didn't change that (item 7). `-p /credits`
  reports 0 remaining credits, so no purchased credit could be spent.
- **A model command can't rewrite the settings** in the default mode or
  with `--sandbox` (read-only home). A planted hook can open the file for
  writing, and so can a command under `--dangerously-skip-permissions`.
- **The settings can't be kept apart from the store.** `settings.json` sits
  in the same directory as the token. `container` 1.1.0 refuses a file bind
  mount ("is not a directory"), so a read-only settings file would mean a
  read-only token directory (`dirmount`, 16:11). A read-only home does
  exactly that, and runs
  still work on one (item 4), which keeps the settings out of reach of a
  hook too. `--settings` takes "Settings for
  this session only, never saved"; its precedence over the home file isn't
  documented and wasn't measured.

Not measured, by the non-goals: the refusal when the quota runs out. The
credits page says the setting lets the CLI "use your personal credits when
plan quotas are exhausted" and that off restricts "fallback billing".

### 11. Models per Route: Pass With Conditions

Observed (15:32 to 15:38, 16:12):

- **Both routes list the same 20 models,** including another vendor's:
  `gemini-4-{neon,carbon,hydrogen}` at several efforts, three
  `gemini-pro-orchestrator*`, and `claude-opus-5-5-*` and
  `claude-sonnet-5-5-*` at low, medium, and high. This contradicts the ACP
  guide's "Third-party models are only offered to JetBrains IDEs ..." and
  matches changelog 1.5.1.
- **Effort is part of the model id,** on both routes. `-p` also takes
  `--effort low|medium|high|xhigh|max`. ACP offers a `thought_level` option
  (low, medium, high, xhigh) and a `mode` option (default, accept-edits,
  auto, plan); `session/set_model` with an id like `gemini-4-hydrogen-high`
  sets both.
- **ACP's default model is `gemini-4-neon-high`;** the spike set its model
  before every prompt.
- **An unknown model fails before any request.** `-p` exits 1 with status
  `ERROR`, 0 turns, and "model ... is not recognized as a known model or
  custom model in settings", then lists the models. ACP's
  `session/set_model` returns error -32602 "Unknown model ID: ...".

### 12. Usage: Pass Over `-p`; Fail Over ACP

Observed:

- **Over `-p` it's an account call, not a prompt.** `agy usage --json`,
  `-p /usage`, and `-p /credits`, in text and JSON (15:36 to 15:37), each
  exited 0 with 0 turns and 0 tokens. The JSON shape is
  `command.data.groups[].buckets[]` with `id`, `name`, `window`,
  `remaining_fraction`, and `reset_time`; `/credits` returns
  `remaining_credits` and an upgrade link.
- **Over ACP the same words go to the model.** `/usage` and `/credits`
  sent as prompts (`i12-acp`, 16:12) spent 10,547 and 10,717 tokens; the
  model replied that it has no access to usage, with the fixture's
  canaries.
- **At the start** the Gemini weekly bucket read 0.8855 and the five-hour
  bucket 0.9762; the other vendor's buckets read 1 with a reset time at
  the epoch, untouched. **At the end** (16:37) the Gemini weekly bucket read
  0.8850 and the five-hour 0.9742; the "Claude and GPT models" group still
  read 1 with an epoch reset, so no request went to another vendor.

Not measured: whether `agy usage` alone renews an expired sign-in; every
post-expiry call was an inference run (item 4).

### 13. A Structured Review Over `-p`: Pass With Conditions

Observed (`i13-*`, 15:52 to 15:58), with the review prompt Freeside's
`codexProductionReviewPrompt` builds (4,048 bytes) and
`--json-schema` set to `reviewFindingsJSONSchema`:

- **The schema is accepted as it is,** `anyOf` and
  `additionalProperties: false` included.
- **The answer passes the strict decode unchanged.** In `auto` mode with
  the read-only settings (allow `command(git)`; deny writes, URLs, MCP),
  the review returned one P1 finding at `stats.py` 4 to 4, correct, which
  Freeside's `normalizeCollection` decoded without change. 21,045 tokens,
  77 seconds, exit 0.
- **A soft deny looks like success.** Denying every command left the model
  blind: `{"findings": []}`, `SUCCESS`, exit 0 (`i13-json`). Settings with
  an empty `agentMode` and `git` allowed only in a prefix form
  (`command(git diff*)` and the like) had a command auto-denied, and left
  `structured_output` null with `SUCCESS`, exit 0, and the auto-deny notice
  on stderr (`i13-json2`).
- **`stream-json` gives 13 lines for the same review:** one `init` (cwd,
  model, `permission_mode`, the tool list, the schema), `step_update`
  events (`agent_response`, `tool` with the command line and its output,
  `finish`, `user_input`), and one `result` with `structured_output` and
  usage. A reader can be shown each command the reviewer ran.
- **The JSON envelope** has `conversation_id`, `duration_seconds`,
  `json_schema`, `num_turns`, `response`, `status`, `structured_output`,
  and `usage`.

Conditions: the provider must treat a null `structured_output` as a
failure, and must run with the settings that worked: no `agentMode`, so
`-p` runs in its own default (`auto`, item 5), and an exact
`command(git)` allow. Inferred: `i13-json2` changed the mode and the
allow rule at once, so which change caused the null wasn't separated;
headless mode can't ask, so any command the settings leave to a question
is denied.

### 14. The Same Task Over ACP: Pass With Conditions

Observed (`i14-full` and `i14-think`, 16:06 to 16:09), with a prompt to fix
the fixture's bug, a steer sent mid-turn, and a third prompt cancelled once
it started:

- **Permission requests** arrive as `session/request_permission` with
  `sessionId`, `options` (`allow` as `allow_once`, `deny` as
  `reject_once`), and `toolCall` (`toolCallId`, `kind`, `name`, `title`,
  `status`, `locations`, `rawInput`, `args`, `content`). An edit's request
  carries a `diff` content item with `path`, `oldText`, and `newText`. The
  client's rule (allow reads inside the workspace, refuse the rest) refused
  the edit.
- **A refusal ends the turn quietly.** The tool call went to `failed` with
  "user denied permission for write_file(...) Do not attempt to circumvent
  this denial", and the turn ended `end_turn` with no message.
- **Tool calls** stream as `tool_call` then `tool_call_update` with status
  `in_progress`, `pending` (awaiting permission), `completed`, or `failed`;
  kinds seen were `read`, `edit`, and `execute`. Reads inside the workspace
  asked no permission.
- **A steer supersedes, it doesn't queue.** A second `session/prompt` sent
  0.2 seconds into the first turn ended that turn at once with
  `end_turn` and no usage; the second prompt then did the work in the same
  session.
- **Cancel works.** `session/cancel` during a `find` ended the prompt with
  `stopReason: cancelled`; the running hook was killed.
- **Usage** comes as `usage_update` (`used`, `size` 1,048,576) during a
  turn and as `usage` on each prompt's result (`inputTokens`,
  `outputTokens`, `cachedReadTokens`, `cachedWriteTokens`, `thoughtTokens`,
  `totalTokens`).
- **Reasoning text appears at high effort only.** At `thought_level` low
  there was no `agent_thought_chunk`; at high there were five (1,595
  bytes) beside the message.
- **Session metadata:** `session_info_update` gives a title,
  `config_option_update` the model, thought level, and mode, and
  `available_commands_update` the slash commands, including the
  repository's skills.

Conditions: Freeside must answer each permission request itself, since ACP's
default mode asks for every command and edit, and it must treat a mid-turn
prompt as replacing the turn.

### 15. What the Routes Share: Fail

The sign-in isn't the only shared point. Inferred from items 2, 4, 9, 10,
and 12. A failure of any of these takes both routes down at once:

| Shared point | Why both routes depend on it |
|---|---|
| The sign-in | One token file; both routes refuse to start without it (item 6) |
| The home | Token, settings, trust list, and plugin registries share one directory, which can't be split (items 2, 10) |
| The binary | One pinned build serves `-p` and `acp` |
| The quota | Both draw the same Gemini weekly and five-hour buckets (item 12) |
| The account setting | Telemetry is set on the account, not per route (item 9) |
| The account's standing | A suspension ends Antigravity access for both |
| The two Google hosts | `oauth2.googleapis.com` and `daily-cloudcode-pa.googleapis.com` |

### 16. The Cordon: Unproved on This Build

Observed (15:09 to 15:12), with the darwin build under the cordon's
rendered rule file and no sign-in:

- **The CLI starts,** and ACP `initialize` succeeds; `session/new` returns
  -32000 "Authentication required".
- **`--gemini-dir` relocates its home** into a Freeside-owned directory.
  `--app-data-dir` refused an absolute path.
- **The owner's `~/.gemini` was unchanged** by every launch.

On paper: the install page puts the macOS sign-in in Apple Keychain, and
the cordon denies the login keychain's files. The changelog (1.5.16) says
the CLI "falls back to file-based token storage when locked". Whether a
denied keychain triggers that fallback, into `--gemini-dir`, needs a macOS
sign-in, which this spike's approval excludes.

## Checks Not Run

- **Reading the real token through a hook:** barred by the non-goals;
  item 5 shows the boundary on a marker instead.
- **Opening the CLI's `/proc/<pid>/mem` from a model command:** not run. A
  bare open would have answered it without reading anything; the reviewer
  verdict's sandbox condition rests on it (item 5).
- **A writer that creates config files mid-run:** not run. Item 7's
  removal happens before launch; whether a hook file written during an ACP
  session takes effect in that session or the next is unmeasured.
- **The quota refusal:** barred; it would exhaust the plan.
- **A macOS sign-in under the cordon:** outside the approval (item 16).
- **The full-screen interface with its update host unreachable:** no
  Freeside route runs it (item 1).
- **`--settings` precedence over the home's `settings.json`:** undocumented,
  and testing it on the credit key would risk spend (item 10).
- **Reading back the account's telemetry setting:** no interface exists
  (item 9).

## Verdict

| Question | Answer |
|---|---|
| Can a ward hold and renew a CLI-owned sign-in? | Yes: the file store works with no secret service, and the CLI renewed an expired token by itself through the proxy, on a read-only home too. Conditions: runs mount the home read-only to run at once; the refresh token's lifetime is unproved (item 4) |
| Can the reviewer run over `-p` with an untrusted repository contained? | Yes, on conditions: the reviewed tree has the CLI's configuration files removed (item 7), the home is Freeside's, model commands stay in the terminal sandbox, and provider-side tools are accepted as uncontainable (item 8) |
| Should the writer run over ACP? | Yes on conditions, after the reviewer: ACP carries what a writer needs (permission requests with diffs, cancel, usage, model and effort), but the daemon must answer permissions, and the writer's own repository config runs as root beside the sign-in until the same removal applies; a writer that writes config files mid-run is unmeasured |
| Could a cordon hold the sign-in? | Unproved: it needs a macOS sign-in |
| Is the sign-in the only point both routes share? | No: the home, the quota, the binary, the account setting, and the account's standing are shared too (item 15) |

The decision note,
[`devlog/2026-12-02-1100-antigravity-spike.md`](../../devlog/2026-12-02-1100-antigravity-spike.md), carries the go or stop
per phase, the clauses #3938 must state, and the units for tracker #3937.
