# Register `wc` and `tr` as Observer Tools

## Bottom Line

Chose to add `wc` and `tr` to ward's `requiredObserverTools` (#4155) over
rewriting the observer scripts that run them. Preflight probes the exporter
image only for the tools in that registry, so before this change an exporter
image without `wc` or `tr` passed preflight and then failed at the first
instruction observation or setup-token check. A new test in
`daemon/internal/ward/observer_tools_test.go` now reads every exporter
observer script and fails when one runs a tool the registry doesn't list,
or when the registry lists a tool no script runs.

## Why Register Instead of Rewrite

- **The scripts' checks stay as they are.** The instruction observer counts
  entries with `wc -l | tr -d ' '`, and the integrity observer measures the
  token with `wc -c | tr -d ' '`. Rewriting either would change what an
  observer checks and outputs, which #4155 rules out, and
  `instruction_claims_test.go` and the credential-integrity tests pin those
  scripts' behavior.
- **The supported image already has both tools.** `images/exporter/Containerfile`
  builds on `alpine:3.22`, whose BusyBox ships `wc` and `tr`, so registering
  them changes only what preflight probes. A custom exporter image missing
  either one now fails preflight, before any handoff.

## Why a Test-Only Shell Scanner

- **Chose a scanner in the test over a list kept by hand.** A list next to the
  registry would drift the same way the registry did. The scanner reads the
  generated commands, so a new tool in any observer script fails the test.
- **Rejected running the scripts against stub tools.** Execution follows only
  the branches a fixture takes, and the scripts need container paths and
  BusyBox `stat -c`. A static read covers every branch.
- **Rejected a shell-parser dependency.** `daemon/go.mod` has none, and #4155
  rules out adding one. The scanner handles only the constructs the observer
  scripts use (quotes, `$(...)`, parameter and arithmetic expansion,
  pipelines, lists, subshells, groups, `if`, `for`, `case`, and redirections)
  and follows the wrappers `env`, `xargs`, `find -exec`, and `sh -c`. It
  refuses anything it can't follow (`eval`, `exec`, `command`, `.`, `trap`,
  other command runners such as `timeout`, `nice`, and `busybox`,
  backquotes, here-documents, substitutions inside arithmetic or parameter
  expansion, a command name that isn't literal, `sh` without a literal `-c`
  script, and unknown `env` or `xargs` options) instead of skipping it. A
  shell builtin name counts as a tool when `find -exec`, `xargs`, or `env`
  runs it, because there it is an executable.
- **Accepted: a registered tool's option that runs a program goes unseen.**
  `git -c core.pager=...` or `sort --compress-program=...` would run a child
  the scanner doesn't read. No observer script does this, and following
  every tool's options would turn the scanner into a model of each tool.
- **Chose a file of its own for the scanner.** `scripts/check-test-guards.py`
  counts every `strings.Contains(` in a test file that defines a
  `Test*Instruction*` or `Test*Prompt*` function as a prose assertion.
  `spec_test.go` defines one, so the scanner's string checks there read as
  prose growth. Its own file has no such function, so the guard keeps
  counting only prose.

## Verification (Tier A)

- **Before the fix, the test failed** naming `wc` and `tr` in the
  instruction, credential-integrity, and token-read observers, and no
  registered tool was reported unused.
- **Refute-first by mutation:** dropping each of the 19 registered tools in
  turn was caught by at least one observer every time. `readlink` and `ls`
  are reached only inside `find -exec sh -c`, and `env` only through `xargs`,
  so the nested paths are exercised by real scripts, not just the synthetic
  cases.
- **Fresh-context review:** one reviewer with the standard pre-push brief
  found no blocker and confirmed every exporter-image observer is covered.
  It found three silent misses in the scanner (builtin names run by
  `find -exec` or `xargs`, unfollowed command runners, and substitutions in
  arithmetic expansion); all three now fail loudly, each with a test case.

## Revisit When

An observer script needs a construct the scanner refuses. Extend the scanner
in the same change, or move to a real shell parser if the scripts grow past
what a small scanner can read reliably.
