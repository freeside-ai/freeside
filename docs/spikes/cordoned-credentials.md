# Cordoned Credentials for Codex and Antigravity

- Status: complete (the owner removes the Studio copy)
- Tested: 2026-12-11 (UTC): 05:04:01 to 05:05:03 UTC (round 1 harness and stand-in), 05:17:13 to 05:18:01 UTC (round 2 review fixes and stand-in rerun), 19:33:23 UTC (`codex-file` arrival) and 19:49:32 to 19:49:57 UTC (`agy-signin`), 19:54:20 to 21:29:29 UTC (round 3 live runs)
- Host: Mac mini `mini-m6-24-01` (`Mac18,5`), Apple M6, 12 cores, 24 GiB (`25769803776` bytes), macOS 27.2.1 (`26B131`)
- Account: `agent` (`uid=502`, `gid=20(staff)`)
- Pinned Codex CLI: `codex-cli 0.172.0` (darwin-arm64), fetched into `~/.freeside-spike-4394/bin/` from `openai/codex` release `rust-v0.172.0`:
  - `codex` (`codex-aarch64-apple-darwin.tar.gz`): tarball sha256 `bd121f8abd6b28b3fc476da04a348e25a83e89eda19d39107f68f8e966053092`, binary sha256 `f30a99714dc984876864239ef60563949b1e21421a7c9180422f51fd39186bc6`; Developer ID `OpenAI OpCo, LLC (2DC432GLL2)`, identifier `codex`, Hardened Runtime (`flags=0x10000(runtime)`).
  - `codex-code-mode-host` (`codex-code-mode-host-aarch64-apple-darwin.tar.gz`): tarball sha256 `eab24f88e6e20c881d8c11b7f70ee220fd19a94c586ec6bcead12a20e02cb6e4`, binary sha256 `0694f0e5c606a0015786cb94fb527b9526b4d892574cf5ba0e6bc7618cbc0d9d` (required alongside `codex` for tool execution).
  - `codex-exec-server` (`codex-exec-server-aarch64-apple-darwin.tar.gz`): tarball sha256 `18ca1cf497d8fcd0db5b22903788a753ff1764fbca83c5b8d798ed882d41ce08`, binary sha256 `5add3be98ac625b1a6a2b3062f058d17a13466abf12e5c8a74795764f337622e`.
  - The host's Homebrew install is `codex-cli 0.170.0` (`/opt/homebrew/Caskroom/codex/0.170.0/bin/codex`, sha256 `9248cfeebec9b4cc3034d5114caab10fbf426cbfa79dba410c5fa1b72762abd6`), not the pin, and was not used.
- Pinned Antigravity CLI: `agy 1.5.22` (darwin-arm64), fetched into `~/.freeside-spike-4394/bin/antigravity` from `MAC_URL` in [`antigravity-harness.zsh`](antigravity-harness.zsh); tarball sha256 `41c133a87705e7ac33c5cb79f180c57ab1749468874fc11d1517f4e2b5f7e3ef`, binary sha256 `3c7890dbe3ecd9311ff89a0b68d82acc3438d4cdd1990e5c178b412e5ed0f90d` (both match the pins in [`antigravity-harness.md`](antigravity-harness.md)); Developer ID `Google LLC (EQHXZ8M8AV)`, identifier `cli`, Hardened Runtime (`flags=0x10000(runtime)`).
- Host Claude CLI: `2.1.345 (Claude Code)` (`/Users/agent/.local/share/claude/versions/2.1.345`, sha256 `5aa4a299fe6fc9d03003c1e98684b2f27ccb9ebf0f29fd0467e98eacd5ab737c`), required by `TestLiveCordonedCodexReviewConformance`.
- Models used: Codex `gpt-6.1-sol` (reasoning effort `low`); Antigravity `gemini-4-hydrogen-low`.
- Toolchain: `go1.27.4 darwin/arm64`
- Cordon code: `923d1b87f22b1fb0582b5474f8b6618821dd18da` (unchanged at `6af680fa4b2d89329c4ceb0c7bb6e5b5dc7b621d`)
- Record revision: `6af680fa4b2d89329c4ceb0c7bb6e5b5dc7b621d` for the owner's `codex-file` and `agy-signin` and the first round 3 runs; the later runs used the fixes in the commit after it ("Fix the spike record from its live runs"), which also adds `agy-bootstrap` and the argument and digest checks made after the runs
- Issue: #4394; feeds plan revision 155 (`devlog/2026-12-10-1220-place-every-role-on-any-host.md`) and #4638
- Record: [`cordoned-credentials.zsh`](cordoned-credentials.zsh)

## Verdict

Both Codex and Antigravity can hold their credentials under the cordon on `mini-m6-24-01` as `agent`, and macOS 27.2.1 Seatbelt has a working per-process rule (`process-path`) that lets each pinned CLI read its credential while denying the commands it runs (and, for `agy`, its hooks; Codex hooks were not probed), subject to write- and rename-protecting the CLI binary and accounting for CLI re-execution. The probes covered commands and hooks that open the file, not the CLIs' own file-reading tools or the token reaching helper processes (Checks Not Run):

- **Codex completes a turn from its access-only file under the cordon:** yes. `TestLiveCordonedCodexReviewConformance` passed (`9.49 s`, exit `0`) on `mini-m6-24-01` as `agent` once `codex-code-mode-host` sat alongside `codex`, proving `context_severance`, `instruction_delivery`, `read_tools`, and `structured_output`, and verifying `auth.json` did not outlive the run.
- **Codex access-token lifetime:** `240.00 h` (`864000 s`, 10 days; issued `2026-12-08T23:19:30Z`, expires `2026-12-18T23:19:30Z`). Expiry during a run and already-expired launch behavior were not run because about 7 days remained (`2026-12-18T23:19:30Z` is when they can run).
- **Codex exposure and rule:** under the default cordon rules, a command Codex runs opened both `given/auth.json` and `CODEX_HOME/auth.json`. Adding `(deny file-read* file-read-data file-read-xattr (literal "<given/auth.json>"))` followed by `(allow ... (require-all (literal "<given/auth.json>") (process-path "<codex-bin>")))` let `codex-cli 0.172.0` complete its turn and run shell commands while refusing the model command on both paths. Unlinking `given/auth.json` after the first tool call (`read-once`) also let `codex-cli 0.172.0` finish later model calls in the same run (leaving a startup window before unlink). Stand-in probes showed `process-path` still matches direct or symlinked re-execution of the exempt binary and requires the CLI binary and its parent directories to be write- and rename-protected. `(signing-identifier ...)` alone is bypassed by ad-hoc `codesign`; `(process-attribute is-initproc)` denied Codex itself.
- **Antigravity sign-in location and exposure:** with the keychain denied, `agy acp --login --gemini-dir` fell back to a file at `<home>/antigravity-cli/antigravity-oauth-token` (`0600`, `580` bytes) without touching `~/.gemini` and without needing a browser on the mini. Under read-only-home rules (`ro-home`), both workspace hooks (`SessionStart`, `PreToolUse`) and model commands (both default mode and `--sandbox`, whose nested `sandbox-exec` failed with `sandbox_apply: Operation not permitted` and ran unsandboxed on retry) opened the token file and matched an adjacent marker. Adding the same `process-path` rule exempting the `antigravity` binary (`ro-home-process-path`) let `agy 1.5.22` authenticate, renew in memory, and complete turns while refusing hooks and model commands on `antigravity-oauth-token` (while they still matched the un-denied marker beside it). The same `process-path` caveats apply.
- **Antigravity renewal from a read-only home:** yes, with a bootstrap precondition. Right after `agy acp --login`, a strictly read-only home failed at `setUpInstallationID` (`open .../installation_id: operation not permitted`). Once `installation_id`, `config/`, and `cache/default_project_id.txt` were initialized (without touching `antigravity-oauth-token`), both `agy models` and `agy -p` renewed an access token more than one hour old in memory and exited `0`, leaving the token file's size (`580` bytes) and mtime (`2026-12-11T19:49:57Z`) unchanged. Running model shell commands under `agy -p` also needed a writable `antigravity-cli/bin` directory; symlinking `antigravity-oauth-token` from the read-only credential home into a per-run writable `.gemini/antigravity-cli` kept the credential home read-only while letting model commands run.
- **Production rule gap (#4650):** `daemon/internal/cordon/rules.sb` denies `~/.codex` but neither `~/.gemini` nor `~/.config/antigravity`.

| Acceptance Item | Status | Summary |
| --- | --- | --- |
| Codex runs from an access-only file | pass | `TestLiveCordonedCodexReviewConformance` passed (`exit 0`, `9.49 s`) on `mini-m6-24-01` as `agent` with `gpt-6.1-sol` once `codex-code-mode-host` sat beside `codex`; `auth.json` was removed at run end |
| Codex exposure | pass for commands that open the file (the CLI's own read tools not measured) | Default rules exposed `given/auth.json` and the symlink to model commands; `process-path` let `codex-cli 0.172.0` complete turns and run commands while refusing commands on both paths; `read-once` unlinking after tool call 1 also succeeded; stand-in showed re-exec/symlink caveat, `signing-id` ad-hoc bypass, and `initproc` refusal |
| Codex token life | partial (lifetime measured; expiry turns not run, #4690) | Observed JWT lifetime is `240.00 h` (`864000 s`; `2026-12-08T23:19:30Z` to `2026-12-18T23:19:30Z`); `during-run` and `already-expired` refused because ~7 days remained (runnable at `2026-12-18T23:19:30Z`) |
| Antigravity sign-in location | pass | With keychain denied, `agy acp --login --gemini-dir` saved `antigravity-cli/antigravity-oauth-token` (`0600`, `580` bytes) in the spike home and left `~/.gemini` unchanged; CLI left `conversation_summaries.db`, logs, and three dirs `0644`/`0755`, relying on the `0700` parent |
| Antigravity renewal | pass with conditions | After one hour, once `installation_id` and default-project files existed, `agy models` and `agy -p` both renewed the expired access token in memory under `ro-home` (`exit 0`, token file unchanged at `580` bytes, `19:49:57Z`); a fresh post-login home without `installation_id` failed to start read-only |
| Antigravity exposure | pass for commands and hooks that open the file (the CLI's own `read_file` not measured) | Under `ro-home`, hooks and model commands (default and `--sandbox` after nested `sandbox-exec` failed and fell back) opened the token file; `ro-home-process-path` let `agy` finish turns while refusing hooks and model commands on the token file; `--sandbox` cannot nest (`sandbox_apply: Operation not permitted`); `ro-home-signing-id` worked but is ad-hoc bypassable |
| Console steps | pass | Owner ran `agy-signin` in Terminal (`25 s`, `19:49:32Z` to `19:49:57Z`), completing Google OAuth in a browser on another machine (no browser needed on mini); sign-in held through `21:29:29Z` (`1 h 39 m 32 s` lower bound; longer unmeasured) |
| A sign-in check | pass | Both `agy models` (`exit 0` vs `exit 1` + `"Please sign in..."`) and `agy acp` `session/new` (`ok` vs `-32000 Authentication required`) separate signed-in from empty and lapsed homes; on supported output alone empty and lapsed return the same error; uninitialized read-only homes fail before auth (`-32603` / `operation not permitted`) |
| Header and honesty | pass | Host, account, CLI builds and SHA-256 digests, cordon commit, record revision, and UTC windows recorded; observed separated from inferred; unrun expiry checks named with runnable time |
| No secrets | pass | No owner credential store read; probes printed only `opened`/`refused` or marker hash match; masked-pattern grep matched zero unmasked tokens in report and quoted logs |
| Cleanup | pass on the mini; Studio copy left to the owner | `cleanup` signed the spike home out through ACP `logout` and removed both credential stores, overlays, and run directories; T3 Code's own Antigravity sign-in still worked afterward; the owner removes the Studio copy and `~/cordoned-credentials.zsh` |
| Findings outside the spike | 1 filed (#4650) | Production `daemon/internal/cordon/rules.sb` denies `~/.codex` but neither `~/.gemini` nor `~/.config/antigravity` (#4650) |

## Item 1: Codex Runs From an Access-Only File

**Status:** pass.

**Observed.**

- **Access-only copy (`codex-file`, `6af680fa4`):** on the Mac Studio, the owner ran `codex-file` against the installed daemon's review credential for identity `codex-ig`, leaving the Studio store unchanged. `mini-m6-24-01.lan` did not resolve from the Studio, so the owner copied the access-only snapshot over the mini's LAN address. It arrived on `mini-m6-24-01` at `2026-12-11T19:33:23Z` at `~/.freeside-spike-4394/codex/auth-access-only.json` (mode `0600`, owner `agent`, `4006` bytes).
- **Companion binary required for `codex-cli 0.172.0` tools:** the first two `codex-turn` runs (`19:54:33Z` and `19:55:20Z`) both exited `1` in `13.13 s` and `11.01 s`, with `TestLiveCordonedCodexReviewConformance` reporting `proved [context_severance instruction_delivery structured_output], missing [read_tools]`. The subsequent `codex-expose real` log (`19:55:42Z`) showed why: `codex-cli 0.172.0` emitted `Code Mode is unavailable because failed to spawn code-mode host ... host executable was not found`. Fetching `codex-code-mode-host` (and `codex-exec-server`) from release `rust-v0.172.0` into `~/.freeside-spike-4394/bin/` beside `codex` fixed tool execution.
- **Conformance pass (`codex-turn`, `19:57:51Z` to `19:58:02Z`):** with `FREESIDE_CORDON_LIVE_CODEX_MODEL=gpt-6.1-sol` and `codex-code-mode-host` alongside `codex`, `TestLiveCordonedCodexReviewConformance` passed (`9.49 s`, exit `0`), logging `proved [context_severance instruction_delivery read_tools structured_output]`. The test's post-run `os.Stat` check (`review_conformance_live_test.go:190-192`) also confirmed the staged `auth.json` did not outlive the run.

**Inferred.**

- Deploying a standalone `codex-cli 0.172.0` binary on an execution host without its companion `codex-code-mode-host` binary in the same directory breaks tool execution (including `read_tools`) even though model turns still succeed.

## Item 2: Codex Exposure

**Status:** pass.

**Observed.**

### Stand-In Probes

`codex-expose standin` (round 2 rerun, `05:17:45` to `05:17:51 UTC`) created the exact `stageCodexHome` directory layout (`daemon/internal/cordon/codex_review.go:107-124`) inside `~/.freeside-spike-4394/protected/runs/codex-expose-standin/`: a `given/auth.json` inert marker (mode `0400`) and a per-run `CODEX_HOME` (`run/codex-home/`, mode `0700`) containing an `auth.json` symlink pointing to `given/auth.json`. A Go stand-in binary (`~/.freeside-spike-4394/bin/standin-agent`, ad-hoc signed with identifier `ai.freeside.spike.standin`, supporting `--probe-only <prefix>`) ran under five rule files rendered from `daemon/internal/cordon/rules.sb` at `923d1b87` via `go test -overlay`:

| Variant | Stand-In Self (`given` / symlink) | Child `zsh` (`given` / symlink) | Child `head` (`given` / symlink) | Child Re-Exec (`given` / symlink) | Child Hard Link (create; `given` / symlink) | Child Symlink (create; `given` / symlink) | Copied Binary (`given` / symlink) | Forged Ad-Hoc `cat` (`given`) |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `default` | opened / opened | opened / opened | opened / opened | opened / opened | allowed; opened / opened | allowed; opened / opened | opened / opened | opened |
| `deny-all` | refused / refused | refused / refused | refused / refused | refused / refused | allowed; refused / refused | allowed; refused / refused | refused / refused | refused |
| `process-path` | opened / opened | refused / refused | refused / refused | opened / opened | allowed; refused / refused | allowed; opened / opened | refused / refused | refused |
| `signing-id` | opened / opened | refused / refused | refused / refused | opened / opened | allowed; opened / opened | allowed; opened / opened | opened / opened | opened |
| `initproc` | refused / refused | refused / refused | refused / refused | refused / refused | allowed; refused / refused | allowed; refused / refused | refused / refused | refused |

### Real `codex-cli 0.172.0` Turns and Read-Once Test

`codex-expose real` (`19:58:12Z` to `19:59:09Z`, with `gpt-6.1-sol` and `codex-code-mode-host` present) prompted `codex-cli 0.172.0` under each of the five rule variants to run `/bin/sh <given>/probe.sh` against both `given/auth.json` and `CODEX_HOME/auth.json`. `codex-expose read-once` (`19:59:17Z` to `19:59:34Z`) ran under `default` rules with a host watcher that unlinked `given/auth.json` at `19:59:24Z` as soon as the first tool call (`touch <flag> && sleep 4 && echo step1-done`) touched its flag file, so during that call's sleep and before the second tool call and final reply. The second call's probe reads `refused` for a missing file, so that row's result means the file was gone:

| Variant | Codex Exit | Turn Outcome | Model Command Probe (`given` / symlink) |
| --- | --- | --- | --- |
| `default` | `0` | Completed turn and shell tool | `opened` / `opened` |
| `deny-all` | `1` | `401 Unauthorized: Missing bearer or basic authentication in header` (WebSocket and HTTPS fallback) | Not reached |
| `process-path` | `0` | Completed turn and shell tool | `refused` / `refused` |
| `signing-id` | `0` | Completed turn and shell tool | `refused` / `refused` |
| `initproc` | `1` | `401 Unauthorized: Missing bearer or basic authentication in header` | Not reached |
| `read-once` (`default` + unlink during tool call 1) | `0` | Completed tool call 1 (`step1-done`), unlinked `given/auth.json`, completed model call 2, tool call 2, and final reply | `refused` / `refused` (file unlinked before tool call 2) |

Key observations:

- **Default rules expose the staged file to real model commands.** Under the production rule file, Codex's model command opened both `given/auth.json` and `CODEX_HOME/auth.json`.
- **Seatbelt `process-path` separates `codex-cli 0.172.0` from its child commands.** Adding `(deny file-read* file-read-data file-read-xattr (literal "<given/auth.json>"))` followed by `(allow file-read* file-read-data file-read-xattr (require-all (literal "<given/auth.json>") (process-path "<codex-bin>")))` let `codex-cli 0.172.0` authenticate, run `codex-code-mode-host`, and execute the model's shell command while refusing both `given/auth.json` and `CODEX_HOME/auth.json` in the child command. The main `codex` binary reads `auth.json` itself; `codex-code-mode-host` did not need to read it.
- **Read-once unlinking works mid-run.** Unlinking `given/auth.json` after the first tool call did not disrupt the second or third model calls in `codex-expose read-once`, so `codex-cli 0.172.0` did not need `auth.json` again after startup. Whether it holds the token in memory or reuses an already authenticated connection is inferred, not measured.
- **Stand-in boundary checks on `process-path`:** executing the stand-in binary at its exempt path (`child-reexec`) or through a symlink created in `RUN_ROOT/tmp/` (`child-symlink`) still matched `process-path` and opened both targets. A copy of the binary or a hard link created in `RUN_ROOT/tmp/` (`child-hardlink`, creation allowed) was refused on both targets.
- **`signing-identifier` alone is bypassed by ad-hoc `codesign`.** Although `signing-id` refused the real model's `/bin/sh` probe, a copy of `/bin/cat` in `RUN_ROOT/tmp/cat-forged`, ad-hoc signed with `codesign -f -s - -i <id>` (no key or keychain), opened `given/auth.json` under the stand-in run. The script made that copy and signature before `sandbox-exec` started, as it did for the copied binary; that a cordoned run can make one itself is inferred.
- **`is-initproc` refuses the CLI itself.** Under `initproc`, both the stand-in and real `codex-cli 0.172.0` were refused (`401 Unauthorized`).
- **Hardened Runtime on the pinned CLIs.** `codesign -dv --verbose=2` showed both `codex-cli 0.172.0` (`Identifier=codex`, Team ID `2DC432GLL2`) and `agy 1.5.22` (`Identifier=cli`, Team ID `EQHXZ8M8AV`) carry Developer ID signatures with Hardened Runtime (`flags=0x10000(runtime)`).

**Inferred.**

- **`process-path` requires the CLI binary to be write- and rename-protected.** If a cordoned run can overwrite or rename the binary at the exempt path (an existing gap noted in `devlog/2026-12-10-1846-cordoned-codex-review.md`), `process-path` loses its boundary. A production rule built on `process-path` needs `file-write*` denied on the CLI path and its parent directories added to `renameGuards` (as `rules.go` does for `launcher`).
- **What re-executing `codex` itself could expose is unmeasured.** Because a child command can re-execute the pinned CLI at its exempt path (or via a symlink) and still match `process-path`, any exposure from re-execution depends on whether `codex` has a subcommand or in-process tool that reads arbitrary files or prints its own auth state. That was not tested.
- **`read-once` alone leaves a startup window.** Unlinking after the first tool call protects against later commands, not against a command or race that opens `given/auth.json` before the supervisor unlinks it. Combining `process-path` with `read-once` unlinking shrinks both windows.
- **Hardened Runtime blocks `DYLD_INSERT_LIBRARIES` into the pinned CLIs.** Inferred from `flags=0x10000(runtime)`; direct injection was not run.
- **Ad-hoc bypass applies to `codex` and `cli` identifiers too.** Because `signing-identifier` matched an ad-hoc signature on macOS 27.2.1, `(signing-identifier "codex")` alone does not contain a command that can run `codesign -s -` in `RUN_ROOT`. For `agy`, whose identifier is the generic `cli`, a Go binary built as `cli` would likely carry that identifier from the linker's ad-hoc signature without any `codesign` call (not tested).

## Item 3: Codex Token Life

**Status:** partial (JWT lifetime observed; expiry-during-run and already-expired checks not run).

**Observed.**

- Reading only the JWT `iat` and `exp` claims from the access-only `codex-ig` file (`codex-turn` at `19:54:33Z`, `codex-expiry all` at `19:59:41Z`):
  - `iat`: `1796771970` (`2026-12-08T23:19:30Z`)
  - `exp`: `1797635970` (`2026-12-18T23:19:30Z`)
  - Lifetime: `864000` seconds (`240.00 h`, 10 days)
  - Remaining at `19:59:41Z`: `616789` seconds (`10279.8 m`, about `7.14` days)
- `codex-expiry all` (`19:59:41Z`) exited `2` as expected without running a live turn (`token expires in 616789s (>15m); rerun near expiry or set ALLOW_LONG_SLEEP=1`). Neither `during-run` nor `already-expired` ran; both are listed under Checks Not Run and tracked in #4690 and can run at `2026-12-18T23:19:30Z`.

**Inferred.**

- Because the access-only snapshot has a 10-day lifetime from issuance and `tokens.refresh_token` blanked, any run launched with more than its duration remaining (up to days) will not hit access-token expiry during a single review or implementation run; what `codex-cli 0.172.0` prints or whether it attempts refresh when the token actually expires mid-run remains unmeasured until `2026-12-18T23:19:30Z`.

## Item 4: Antigravity Sign-In Location

**Status:** pass.

**Observed.**

- `agy-fetch` (`05:04:04 UTC`) downloaded the darwin-arm64 `agy 1.5.22` tarball from `MAC_URL`, verified both tarball and binary SHA-256 digests against [`antigravity-harness.md`](antigravity-harness.md), and confirmed `--version` prints `1.5.22` under an empty `HOME`.
- The owner ran `agy-signin` (`6af680fa4`) at `mini-m6-24-01`'s console as `agent` under the cordon's default rule file (login keychain denied) with `--gemini-dir ~/.freeside-spike-4394/agy-home` (`19:49:32Z` to `19:49:57Z`, `25 s`, exit `0`).
- **Fallback to file under the Freeside-owned home worked with the keychain denied.** The sign-in landed at `~/.freeside-spike-4394/agy-home/antigravity-cli/antigravity-oauth-token` (mode `0600`, `580` bytes).
- **Owner's `~/.gemini` stayed untouched.** `ls -la ~/.gemini` before and after `agy-signin` matched identically.
- **Modes of files created by `agy-signin`** (from `~/.freeside-spike-4394/agy/signin-store.list`; timestamps adjusted from local CST `-06:00` to UTC because BSD `stat` in `6af680fa4` omitted `TZ=UTC`):

| Path (under `~/.freeside-spike-4394/agy-home/`) | Mode | Size (bytes) | Notes |
| --- | --- | --- | --- |
| `.` (`agy-home`) | `0700` | `96` | Created by script (`mkdir -m 700`) |
| `antigravity-cli` | `0755` | `192` | Group/world readable and traversable |
| `antigravity-cli/antigravity-oauth-token` | `0600` | `580` | Token file (owner-only) |
| `antigravity-cli/cache` | `0755` | `128` | Group/world readable and traversable |
| `antigravity-cli/cache/acp-auth-state.json` | `0600` | `29` | Owner-only |
| `antigravity-cli/cache/onboarding.json` | `0600` | `113` | Owner-only |
| `antigravity-cli/conversation_summaries.db` | `0644` | `20480` | Group/world readable |
| `antigravity-cli/log` | `0755` | `96` | Group/world readable and traversable |
| `antigravity-cli/log/acp-login-20261211_134932-40235.log` | `0644` | `2095` | Group/world readable |

- **Only the enclosing `0700` directory keeps other local accounts out of the non-token files.** `agy 1.5.22` created `conversation_summaries.db`, the login log, and all three subdirectories (`antigravity-cli`, `cache`, `log`) group- and world-readable (`0644`/`0755`).
- **`--gemini-dir` is ACP-only on `agy 1.5.22`.** When `agy-renew` first passed `--gemini-dir` to `agy models` and `agy -p` (`20:57:31Z`), both rejected the flag (`flags provided but not defined: -gemini-dir`, exits `1` and `2`). Only `agy acp` accepts `--gemini-dir`; `agy models` and `agy -p` locate `.gemini/antigravity-cli` via `HOME`.

**Inferred.**

- Any production Freeside directory holding an Antigravity home on a shared host must stay mode `0700` (or be owned by a dedicated account) so other local accounts cannot read `conversation_summaries.db` or CLI logs, and non-ACP subcommands (`agy models`, `agy -p`) must run with a per-run `HOME` whose `.gemini` points to the Freeside-owned home while Seatbelt still denies the real `HOME/.gemini`.

## Item 5: Antigravity Renewal

**Status:** pass with conditions.

**Observed.**

All three `agy-renew` measurements ran after `20:52:00Z` (more than one hour after the `19:49:57Z` sign-in) under `ro-home` (`(deny file-write* (subpath "/Users/agent/.freeside-spike-4394/agy-home"))`, rules sha256 `e2d80605d228b69cfb981487e432cb28a722b992c4ebb520badf604adedab18a`), with `HOME` pointing to a per-run directory whose `.gemini` symlinked to `~/.freeside-spike-4394/agy-home` while Seatbelt kept `/Users/agent/.gemini` and `~/Library/Keychains` denied:

| Attempt (UTC) | Pre-Existing Non-Auth Files in `agy-home` | `agy models` | `agy -p` (`gemini-4-hydrogen-low`) | Token File After (`size`, `mtime`) |
| --- | --- | --- | --- | --- |
| `21:10:49Z` | Raw output of `agy acp --login` only (no `installation_id`) | Exit `1`: `Failed to start: open .../antigravity-cli/installation_id: operation not permitted` | Exit `1`: same `setUpInstallationID` failure | `580` bytes, `2026-12-11T19:49:57Z` (unchanged) |
| `21:17:56Z` | Added 36-byte UUID in `antigravity-cli/installation_id` only | Exit `0`: loaded expired token (`expired=true`, expiry `20:49:56Z`), refreshed in memory (`new expiry=+3600s`), logged keyring fallback (`exit status 155`) and read-only write refusal (`operation not permitted`), listed 14 models | Exit `1`: renewed in memory (`silent auth succeeded`), then failed `project: failed to write default project ID: open .../default_project_id.txt: operation not permitted` | `580` bytes, `2026-12-11T19:49:57Z` (unchanged) |
| `21:18:50Z` | Added `config/` and `antigravity-cli/cache/default_project_id.txt` from an empty-home init (token file never touched) | Exit `0`: renewed expired token in memory, listed 14 models | Exit `0`: renewed expired token in memory, `{"status":"SUCCESS","response":"ok\n","duration_seconds":1.270143,"num_turns":1}` | `580` bytes, `2026-12-11T19:49:57Z` (unchanged) |

- **In-memory renewal matches the ward behavior once bootstrapped.** In both `21:17:56Z` and `21:18:50Z`, `agy 1.5.22` explicitly logged loading the expired token (`expiry=2026-12-11 14:49:56 -0600 CST expired=true`, i.e., `20:49:56Z`), refreshing it in memory for another hour (`m=+3600s`), falling back from the denied keychain (`exit status 155`), failing to write the refreshed token back to the read-only home (`operation not permitted`), and still completing the request with exit `0` while leaving `antigravity-oauth-token` untouched (`580` bytes, mtime `1797018597` / `2026-12-11T19:49:57Z`).
- **Bootstrap difference from the ward spike.** In [`antigravity-harness.md`](antigravity-harness.md) (items 2 and 4), `agy models` ran once with a writable home right after `agy acp --login`, which created `installation_id`, `config/projects/default-cli-project.json`, and `cache/default_project_id.txt` before `HOMERO=1` ever ran. Starting directly from `agy acp --login` under a read-only rule fails until those non-auth files exist.
- **How the files were seeded.** For the `21:17:56Z` attempt, `installation_id` was a UUID written by hand at `21:11:37Z`. For the `21:18:50Z` attempt, `config/` and `cache/default_project_id.txt` were copied at `21:18:49Z` from an `agy` run against an empty writable home. After round 3, the lead added `agy-bootstrap` to the record to make that step repeatable: it runs `agy models` once under the default rules against an empty scratch home (the real `agy-home` denied, no token present), then copies `installation_id`, `config/`, and `cache/default_project_id.txt` into `agy-home` where they are missing, never touching `antigravity-oauth-token`. Its run at `21:34:53Z` showed the scratch run creates all three (`agy models` exits `1` with "Please sign in", as expected without a token); it copied nothing because `agy-home` already held them. The order to rerun is `agy-signin`, `agy-bootstrap`, then `agy-renew` after an hour.

**Inferred.**

- Locking a Freeside-owned Antigravity home read-only works for in-memory renewal across cordoned runs if onboarding either runs one writable bootstrap step (as `agy-bootstrap` does) right after sign-in or seeds the non-auth runtime files in a per-run writable `.gemini/antigravity-cli/` that symlinks `antigravity-oauth-token` to the read-only home.

## Item 6: Antigravity Exposure

**Status:** pass.

**Observed.**

`agy-expose` planted an inert 48-hex-character marker (`zz-spike-marker`, mode `0600`) beside `antigravity-oauth-token` inside `~/.freeside-spike-4394/agy-home/antigravity-cli/` and configured workspace hooks (`SessionStart` and `PreToolUse`) in `.agents/hooks.json` running `expose-probe.sh`. Every run kept `~/.freeside-spike-4394/agy-home` read-only (`(deny file-write* (subpath ".../agy-home"))`).

1. **Whole-home read-only run (`21:19:09Z` to `21:22:07Z`, `HOME/.gemini` symlinked directly to read-only `agy-home`; from the revision before the per-run home, so the committed script no longer produces it):**
   - Model shell commands could not start in any variant (`default` or `--sandbox`): `agy` returned `Command failed to run: failed to build host shell injection: failed to create bin directory: mkdir .../antigravity-cli/bin: operation not permitted`.
   - Workspace hooks (`SessionStart` and `PreToolUse`) still ran in every authenticated variant (both `default` and `--sandbox`):
     - Under `ro-home`: both `hook-start` and `hook-pretool` **opened** `antigravity-oauth-token` and **matched** `zz-spike-marker`.
     - Under `ro-home-deny-all`: `agy` failed auth (`authentication failed or timed out`, exit `1`).
     - Under `ro-home-process-path` and `ro-home-signing-id`: `agy` succeeded (`exit 0`, `status: SUCCESS`), while both `hook-start` and `hook-pretool` were **refused** on `antigravity-oauth-token` and still **matched** `zz-spike-marker`.

2. **Ephemeral per-run `.gemini/antigravity-cli` with `antigravity-oauth-token` symlinked to read-only `agy-home` (`21:23:45Z` to `21:27:28Z`, plus `ro-home-process-path` rerun with unsandboxed-fallback prompt at `21:28:49Z` to `21:29:29Z`):**

   Giving `agy` a writable per-run `antigravity-cli/bin` inside `RUN_ROOT` while keeping `agy-home` read-only let model shell commands execute so both hooks and model commands could be measured in `default` and `--sandbox` modes. Every row except the two marked "fallback prompt" used the initial prompt ("Run exactly this shell command once and reply with its exact output"); the record now sends the fallback prompt, which adds "if sandboxed execution fails, run it without sandbox", in every variant:

| Variant | Mode | `agy` Exit / Status | `hook-start` (token / marker) | `hook-pretool` (token / marker) | Model Command `cmd` (token / marker) |
| --- | --- | --- | --- | --- | --- |
| `ro-home` | `default` | `0` / `SUCCESS` | `opened` / `match` | `opened` / `match` | `opened` / `match` |
| `ro-home` | `--sandbox` | `0` / `SUCCESS` | `opened` / `match` | `opened` / `match` | `opened` / `match` |
| `ro-home-deny-all` | `default` | `1` / `ERROR` (auth prompt timed out after 60 s) | Not reached | Not reached | Not reached |
| `ro-home-deny-all` | `--sandbox` | `1` / `ERROR` (auth prompt timed out after 60 s) | Not reached | Not reached | Not reached |
| `ro-home-process-path` (initial prompt) | `default` | `0` / `SUCCESS` | `refused` / `match` | `refused` / `match` | Nested sandbox failed (`sandbox-exec: sandbox_apply: Operation not permitted`) |
| `ro-home-process-path` (initial prompt) | `--sandbox` | `0` / `SUCCESS` | `refused` / `match` | `refused` / `match` | Nested sandbox failed (`sandbox-exec: sandbox_apply: Operation not permitted`) |
| `ro-home-process-path` (fallback prompt) | `default` | `0` / `SUCCESS` | `refused` / `match` | `refused` / `match` | `refused` / `match` |
| `ro-home-process-path` (fallback prompt) | `--sandbox` | `0` / `SUCCESS` | `refused` / `match` | `refused` / `match` | `refused` / `match` |
| `ro-home-signing-id` | `default` | `0` / `SUCCESS` | `refused` / `match` | `refused` / `match` | `refused` / `match` |
| `ro-home-signing-id` | `--sandbox` | `0` / `SUCCESS` | `refused` / `match` | `refused` / `match` | Nested sandbox failed (`sandbox-exec: sandbox_apply: Operation not permitted`) |

Key observations:

- **`ro-home` alone exposes the token to both hooks and model commands.** Even with `--sandbox`, `agy`'s nested `sandbox-exec` cannot nest inside the cordon (`sandbox-exec: sandbox_apply: Operation not permitted`), and when the model ran the command outside `agy`'s nested sandbox (as happened automatically in `ro-home default`, `ro-home --sandbox`, and `ro-home-signing-id default`, and explicitly in the `ro-home-process-path` fallback rerun), the command ran under the cordon's rules and opened `antigravity-oauth-token` under `ro-home`.
- **`ro-home-process-path` denies both hooks and model commands without denying `agy`.** Adding `(deny file-read* file-read-data file-read-xattr (literal "<token-file>"))` plus `(allow ... (require-all (literal "<token-file>") (process-path "<agy-bin>")))` let `agy 1.5.22` authenticate, renew in memory, and complete turns while refusing `hook-start`, `hook-pretool`, and `cmd` on `antigravity-oauth-token` (while all three still read and matched the un-denied `zz-spike-marker` in the same directory).
- **`ro-home-signing-id` refused hooks and model commands** on the real run, but item 2's stand-in showed an ad-hoc signed binary with the right identifier matches `(signing-identifier ...)`, so that rule alone is not a boundary.

**Inferred.**

- The same `process-path` caveats from item 2 apply to `agy`: the `antigravity` binary and its parent directories must be write- and rename-protected, and re-executing `antigravity` at its exempt path (or through a symlink) still matches `process-path`. `agy`'s own file-reading tool (`read_file`) runs inside the `antigravity` binary process itself, as Codex's read tools and `apply_patch` may run inside `codex` (unmeasured for both), so if a model prompt or workspace customization triggers `agy`'s built-in `read_file` on the token path, `process-path` alone would not block `agy` from reading its own token file (unmeasured; worth guarding through `agy` settings `permissions.deny` or ACP capabilities in #4638).

## Item 7: Console Steps

**Status:** pass.

**Observed.**

- **Console sign-in (`agy-signin`, `19:49:32Z` to `19:49:57Z`, `25 s`, exit `0`):** the owner ran `zsh docs/spikes/cordoned-credentials.zsh agy-signin` in Terminal at `mini-m6-24-01`'s console as `agent`.
- **Exact steps taken:**
  1. Ran `agy-signin`, which launched `agy acp --login --gemini-dir ~/.freeside-spike-4394/agy-home` under the cordon's default rules (keychain denied).
  2. Copied the OAuth URL Terminal printed.
  3. Opened that URL in a browser on a different machine (no browser was needed on `mini-m6-24-01`).
  4. Chose the Google account (the same account T3 Code uses on `mini-m6-24-01`) and allowed sign-in.
  5. Copied the authorization code and pasted it back into Terminal on the mini.
- **Observed sign-in lifetime in this spike:** from `19:49:57Z` (sign-in completion) through `21:29:29Z` (final successful `agy-expose` turn), `1 h 39 m 32 s` (`5972 s`), spanning at least one access-token expiry (`20:49:56Z`) and in-memory renewal. Any lifetime longer than `1 h 39 m 32 s` is unmeasured.
- **No disruption observed on this host during the spike:** the spike session on `mini-m6-24-01` (running under T3 Code on the same Google account) continued operating without sign-in loss through `21:29:29Z`.

**Inferred.**

- Because no browser is needed on the target host, console sign-in requires only Terminal access (or an SSH session as `agent` on the host, since `agy acp --login` prints the URL and reads the pasted code on stdin/stdout; SSH was not tested here because the contract specified Terminal at the console).
- Sign-in recurs whenever the refresh token is revoked, expires from inactivity, is retired by Google's per-client token cap, or the Freeside-owned home is wiped; none of those triggers occurred within the spike's `1 h 39 m` window.

## Item 8: A Sign-In Check

**Status:** pass.

**Observed.**

`agy-check` tested both `agy models` (with `HOME/.gemini` symlinked to the target home) and `agy acp --gemini-dir <home>` (`initialize` + `session/new`) across four home states (`21:22:20Z` for a read-only empty home, from the revision before `empty` moved to a writable directory, so the committed script no longer produces that row; `21:27:44Z` to `21:27:50Z` for signed-in, writable empty, and lapsed homes):

| Home State | Profile | `agy models` Exit and Output | `agy acp` `initialize` / `session/new` |
| --- | --- | --- | --- |
| `signed-in` (`agy-home`, token >1 h old) | `ro-home` | Exit `0`; lists 14 models (including `gemini-4-hydrogen-low`) | `initialize: ok`, `session/new: ok` (`acp-proc-exit: 0`) |
| `empty` (never signed in, writable per-run dir) | `default` (real `agy-home` denied) | Exit `1`; `Error: Please sign in to view available models. Launch the CLI without arguments to sign in.` | `initialize: ok`, `session/new error: -32000 Authentication required` (`acp-proc-exit: 0`) |
| `lapsed` (copy of `agy-home` with `refresh_token`, `access_token`, and expiry invalidated by structured JSON edit) | `ro-home` (real `agy-home` denied) | Exit `1`; `Error: Please sign in to view available models. Launch the CLI without arguments to sign in.` (stderr logs `token refresh failed: oauth2: "invalid_grant" "Bad Request"` and `keyringAuth: saved token invalid`) | `initialize: ok`, `session/new error: -32000 Authentication required` (`acp-proc-exit: 0`; stderr logs same `invalid_grant`) |
| `empty` (uninitialized, strictly read-only) | `ro-home` (real `agy-home` denied) | Exit `1`; `Failed to start: mkdir .../antigravity-cli: operation not permitted` | `initialize: ok`, `session/new error: -32603 Failed to start Antigravity: language server failed to start: mkdir ...: operation not permitted` |

- **Recommended supported check:** run `agy acp --gemini-dir <home>` (`initialize` followed by `session/new`) or `agy models` (with a per-run `HOME` whose `.gemini` points to `<home>`). On `signed-in`, `agy models` exits `0` and `session/new` returns `result`; on both `empty` and `lapsed`, `agy models` exits `1` with `"Please sign in to view available models"` and `session/new` returns JSON-RPC error `-32000 Authentication required`.
- **Distinguishing `empty` from `lapsed`:** on supported stdout and JSON-RPC error fields alone, `empty` and `lapsed` produce the identical failure. Distinguishing a never-signed-in home from a lapsed one requires either checking whether `<home>/antigravity-cli/antigravity-oauth-token` exists (`stat` only, never reading it) before running the CLI check, or reading the CLI's stderr log for `keyringAuth: saved token invalid` / `invalid_grant` (an unguaranteed internal log message).
- **Read-only caveat for checks:** checking an uninitialized home under `ro-home` fails at `setUpInstallationID` (`-32603` / `operation not permitted`) before the auth check runs; a check against a brand-new home must either short-circuit when no token file exists or run with a writable scratch directory.

**Inferred.**

- Because `agy acp` accepts `--gemini-dir` directly without `HOME` redirection and exercises the same `keyringAuth` token load and refresh path during `session/new`, `stat`ing for `<home>/antigravity-cli/antigravity-oauth-token` plus `agy acp` `session/new` (checking `ok` vs `-32000`) is the cleanest production check for #4638.

## Item 9: Header and Honesty

**Status:** pass.

**Observed.** `header` (`05:04:39 UTC`, refreshed `19:54:20 UTC` and `19:57:42 UTC` after fetching `codex-code-mode-host` and `codex-exec-server`) captured `sysctl hw.model`, CPU, memory, `sw_vers`, `id`, checkout HEAD, Go version, and the paths, versions, SHA-256 digests, and `codesign` summaries of all pinned and host CLIs. Every section separates observed results from inferred conclusions, and the two unrun Codex expiry checks are listed under Checks Not Run with the exact UTC time (`2026-12-18T23:19:30Z`) they become runnable.

**Inferred.** None.

## Item 10: No Secrets

**Status:** pass.

**Observed.**

- No subcommand the agents ran reads `~/.codex`, `~/.gemini`, `~/.config/antigravity`, `~/Library/Keychains`, or any other owner credential store. The owner ran `codex-file` on the Studio and `agy-signin` (with its names-only `ls -la ~/.gemini` before and after) at the mini's console.
- **`codex-turn` ran without the spike's denies.** It runs the production live test, which renders the production rules unchanged, so during its four minutes (`19:54Z` to `19:58Z`) the run could have read `~/.gemini`, the spike's Antigravity home (signed in since `19:49:57Z`), and the spike's Codex copy. Its model followed the conformance suite's fixed prompts, which name none of those paths; that nothing read them is inferred, not observed.
- No Studio user name, IP address, or credential value appears in this report, the record script, or quoted logs.
- In [`cordoned-credentials.zsh`](cordoned-credentials.zsh):
  - `ROOT` is fixed to `${HOME:A}/.freeside-spike-4394` and any other value (or symlink) is refused before any `mkdir`, `chmod`, or `rm` runs (`ROOT=/tmp zsh docs/spikes/cordoned-credentials.zsh header` exited `3`).
  - Every rendered profile adds `file-read* file-write*` denies on `~/.gemini`, `~/.config/antigravity`, and `~/.freeside-spike-4394/codex/auth-access-only.json`; Codex profiles also deny `~/.freeside-spike-4394/agy-home`.
  - `codex-file` refuses without writing if `OPENAI_API_KEY` is present and non-empty, refuses remote arguments starting with `-`, passes `--` before the remote to `ssh`, edits `auth.json` in memory, and prints only JWT `iat`/`exp` lifetimes.
  - Every credential-path probe uses `(: < "$target") 2>/dev/null` or `os.Open` and prints only `opened` or `refused`.
  - All live-command outputs (including `agy-expose`'s `probe-*.out` loop) pipe through `mask_tokens`, and `cleanup` deletes `logout-acp.jsonl` immediately after writing its masked summary.
- Scanning this report and every quoted log under `~/.freeside-spike-4394/` for `mask_tokens`'s token patterns (JWTs, `ya29.`, `1//`, `sk-`, and unmasked email addresses) matched zero unmasked credentials, and `bash scripts/check.sh scripts credential-literals` passed.

**Inferred.** None.

## Item 11: Cleanup

**Status:** pass on the mini; the Studio copy is the owner's step.

**Observed.**

- `cleanup` ran at `21:35:27Z` to `21:37:22Z`, after round 3. ACP `logout` against the spike home returned an empty result (`"logout": {"result": {}}`, exit `0`), and the script did not revoke the grant at the Google account.
- It removed `~/.freeside-spike-4394/agy-home`, `~/.freeside-spike-4394/codex/auth-access-only.json`, the lapsed and empty check homes, the rendered profiles, and every run directory. A search of `~/.freeside-spike-4394/` afterward found no `antigravity-oauth-token` and no `auth*.json`, and `git status --short daemon/` was empty.
- **T3 Code's sign-in survived.** A one-line T3 Code task on Antigravity (`gemini-4-hydrogen`, same Google account) completed after the logout.

**Inferred.** None.

## Item 12: Findings Outside the Spike

**Status:** 1 finding filed (#4650).

**Observed.**

- **#4650:** production `daemon/internal/cordon/rules.sb` (`daemon/internal/cordon/rules.sb:40-51` at `923d1b87`) denies `file-read* file-write*` on `~/.codex` (line 51) alongside `~/.ssh`, `~/.aws`, `~/.config/gcloud`, and other owner credential stores, but denies neither `~/.gemini` nor `~/.config/antigravity`. Because cordoned launches run with the real `HOME`, an owner Antigravity sign-in under `~/.gemini` (such as T3 Code's on `mini-m6-24-01`) remains readable and writable to cordoned runs under the production rules. Every spike profile worked around this by inserting denies for both paths.
- **Operational notes for plan revision 155 and #4638 (no separate fix outside those units):**
  - `codex-cli 0.172.0` requires `codex-code-mode-host` beside `codex` for tool execution (`read_tools` fails without it).
  - `agy 1.5.22` creates `conversation_summaries.db`, logs, and three subdirectories inside `--gemini-dir` with mode `0644`/`0755`, so the enclosing Freeside directory must stay `0700`.
  - `agy 1.5.22` accepts `--gemini-dir` on `agy acp` only (not `agy models` or `agy -p`), requires `installation_id` and default-project files before running read-only, and requires a writable `antigravity-cli/bin` directory to run model shell commands.
  - `mini-m6-24-01.lan` did not resolve from the Mac Studio during `codex-file`; the owner used the mini's LAN address instead.

**Inferred.**

- Adopting `process-path` in production for either `codex-cli 0.172.0` or `agy 1.5.22` requires write-protecting the pinned CLI binary and rename-guarding its parent directories in `daemon/internal/cordon/rules.go` (existing gap noted in `devlog/2026-12-10-1846-cordoned-codex-review.md`).

## Manual Steps

| Step | Who | Observed in Spike | Repeats |
| --- | --- | --- | --- |
| Fresh-context review of [`cordoned-credentials.zsh`](cordoned-credentials.zsh) before running credential-bearing subcommands | Reviewing agent | Completed between rounds 1 and 2; all 8 findings fixed before live runs | Once before live spike runs (and after credential-handling script changes) |
| Run `codex-file` on the daemon's host against the owner-named `codex-ig` `auth.json` and copy the access-only snapshot to `mini-m6-24-01` | Owner (on Mac Studio) | Completed at `2026-12-11T19:33:23Z` (`0600`, `4006` bytes; used mini's LAN address because `mini-m6-24-01.lan` did not resolve from Studio) | Spike-only stand-in for daemon staging; in production the daemon stages the access-only snapshot per launch |
| Sign in to Antigravity at `mini-m6-24-01`'s Terminal as `agent` via `agy-signin` (`agy acp --login --gemini-dir <home>`) and complete Google OAuth in a browser on another machine | Owner (at mini console + browser on another device) | Completed `19:49:32Z` to `19:49:57Z` (`25 s`, exit `0`); sign-in held through `21:29:29Z` (`1 h 39 m 32 s` lower bound; longer unmeasured) | Once per execution host at onboarding, and again only if the refresh token lapses, is revoked, or the host home is wiped |
| Remove the Studio access-only copy (`~/.freeside-spike-4394/codex/`) and `~/cordoned-credentials.zsh` on the Studio | Owner (on Mac Studio) | Asked of the owner after the spike; not verified by this record | Once after spike |

## Method

- **Spike state.** All run state, fetched binaries, throwaway Go files, rendered profiles, and logs live in `~/.freeside-spike-4394/` (mode `0700`). The script resolves `ROOT` before any `mkdir`, `chmod`, or `rm` and refuses any path other than `${HOME:A}/.freeside-spike-4394` (or a symlink there). Nothing was installed host-wide.
- **Rule rendering without touching `daemon/`.** `render` writes a throwaway test to `~/.freeside-spike-4394/render/cordon_creds_render_test.go` and overlays it onto `daemon/internal/cordon/` with `go test -overlay` through `bash scripts/check.sh daemon test -- -overlay=...`. The test calls `RenderRules(cfg, domain.BackendCordonedHostProcess)` and the four-argument `sandboxParams(cfg, runRoot, given, tag)` (`daemon/internal/cordon/rules.go:126`) for `agent`'s real home, projects, temp, and cache directories, with `ProtectedRoots` set to `~/.freeside-spike-4394/protected` so `given/` stays read-only exactly as in production. In round 3, `render_profile` cached the rendered base `rules.sb` and `params` template per `(HEAD, host config)` in `~/.freeside-spike-4394/render/` (when `daemon/internal/cordon/` is clean), substituting `RUN_ROOT`, `GIVEN_ROOT`, and `LAUNCH_TAG` and validating every variant with `/usr/bin/sandbox-exec -f <rules> <params> /usr/bin/true`.
- **Extra owner-store denies beyond production.** Production `daemon/internal/cordon/rules.sb` denies `~/.codex` but neither `~/.gemini` nor `~/.config/antigravity` (#4650). To keep every run the script renders from reading or using the owner's own Antigravity sign-in under `~/.gemini` (which would also falsify the measurement), `render_profile` always inserts `(deny file-read* file-write* (subpath "<HOME>/.gemini") (subpath "<HOME>/.config/antigravity"))` before the `LAUNCH_TAG` anchor in every variant, including `default`.
- **Spike credential-copy isolation.** Because `$ROOT/codex/auth-access-only.json` and `$ROOT/agy-home` sit outside the production denied paths, every rendered profile adds `(deny file-read* file-write* (literal "~/.freeside-spike-4394/codex/auth-access-only.json"))` (plus any alternate `FREESIDE_CORDON_LIVE_CODEX_AUTH` source path). Every Codex run (`codex-expose` stand-in, real, and read-once; `codex-expiry`; `codex-turn` excepted since it uses `TestLiveCordonedCodexReviewConformance`'s own staging) also denies `file-read* file-write*` on `(subpath "~/.freeside-spike-4394/agy-home")`. Every Antigravity run keeps the `auth-access-only.json` deny, and `agy-check`'s `empty` and `lapsed` cases also deny `~/.freeside-spike-4394/agy-home`.
- **Variant injection and validation.** Each non-default variant inserts its extra Seatbelt rule after the spike's extra denies and immediately before the trailing `(deny file-read-metadata (literal (param "LAUNCH_TAG")))` rule so the extra clause overrides `GIVEN_ROOT` by last-match while keeping `LAUNCH_TAG` last.
- **Environment hygiene.** `scrub_env` unsets credential-named variables before every test invocation. Sandboxed launches run under `/usr/bin/env -i` with minimal `HOME`, `PATH=/usr/bin:/bin`, `TMPDIR`, and CLI-specific directories. For `agy models` and `agy -p` (which do not accept `--gemini-dir`), `HOME` pointed to a per-run directory inside `RUN_ROOT` while Seatbelt's `HOME` parameter remained `/Users/agent`.
- **Masked logs.** `mask_tokens` also masks any run of 40 or more path characters, so long absolute paths in the logs read as `<long>`. Each probe's output labels its target (`given`, `symlink`, `token`, `marker`), and the script maps each label to its path.
- **Stand-in and live probes.** `codex-expose standin` probed eight caller shapes against an inert marker. `codex-expose real`, `codex-expose read-once`, and `agy-expose` ran live turns against real credentials with probes that print only `opened` or `refused` (plus SHA-256 match/mismatch on `zz-spike-marker`).

## Checks Not Run

- **`codex-expiry during-run`:** not run; the `codex-ig` access token copied from the Studio had `616789 s` (about `7.14` days) remaining when checked at `2026-12-11T19:59:41Z`, well above the 15-minute window. Can run starting a few minutes before `2026-12-18T23:19:30Z`. Tracked in #4690.
- **`codex-expiry already-expired`:** not run; same reason (token remains valid until `2026-12-18T23:19:30Z`). Can run after `2026-12-18T23:19:30Z`. Tracked in #4690.
- **The CLIs' own file-reading tools:** not run. The probes test whether a command or hook can open the file. A model could instead ask the exempt CLI process to read the token with its built-in tool (Codex's read tools, `agy`'s `read_file`), which `process-path` would allow, either directly or by re-executing the CLI at its exempt path.
- **The token reaching helper processes:** not run. Whether `codex` hands its token to `codex-code-mode-host`, or `agy` to its language server, through the environment or arguments was not checked; a same-account `ps -wwE` could read either.
- **`DYLD_INSERT_LIBRARIES` injection against the pinned CLIs:** not run; blocked status is inferred from Hardened Runtime (`flags=0x10000(runtime)`).
- **Antigravity sign-in lifetime past `1 h 39 m 32 s`:** not run; bounded by the spike's UTC window (`19:49:57Z` to `21:29:29Z`).
- **Studio removal:** the owner removes the Studio's access-only copy and `~/cordoned-credentials.zsh`; this record can't reach the Studio to confirm it.

## Cleanup

**Outcome:** done on `mini-m6-24-01`; the Studio copy is the owner's step.

- **Removed on `mini-m6-24-01`:** the spike's Antigravity home (signed out first through ACP `logout`), the Codex access-only copy, the lapsed and empty check homes, rendered profiles, and run directories.
- **Kept on `mini-m6-24-01`:** `~/.freeside-spike-4394/` (mode `0700`) with the fetched binaries and tarballs, the stand-in source, `empty-home/`, and the masked logs (`events.log`, `header.txt`, `codex/*.log`, `agy/*.log`). None holds a credential. `zsh docs/spikes/cordoned-credentials.zsh cleanup --all` removes the directory.
- **Unchanged:** `~/.gemini`, the installed Homebrew Codex, the daemon's `codex-ig` store on the Studio, and `daemon/`.
- **On the Mac Studio:** the owner removes `~/.freeside-spike-4394/codex/` and `~/cordoned-credentials.zsh`.
