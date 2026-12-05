# The Antigravity Reviewer: Strip the CLI's Files, Prove the Tree, Fail a Null Answer

Decision scope: #3952 on tracker #3937. Evidence: the
[spike note](2026-12-02-1100-antigravity-spike.md) and its report
([`docs/spikes/antigravity-harness.md`](../docs/spikes/antigravity-harness.md),
items 5, 7, 8, 9, and 13), and the
[CLI-held launch note](2026-12-04-1008-cli-held-review-launch.md). The
agent chose the mechanisms below while implementing the owner-approved
plan on #3952; the owner can veto any of them before the PR lands.

A reviewed repository's hooks and MCP servers ran as root, outside the
CLI's terminal sandbox, in every launch mode, and only removing the CLI's
configuration files from the working tree stopped them (spike item 7).
This unit makes that removal part of every Antigravity review and proves
it before launch.

## The Removal List

The set is a pure function of the reviewed commit, read from git objects
by the daemon:

- The roots `.agents`, `.agent`, `_agents`, `_agent`, and `.gemini`.
- Every `GEMINI.md` and `AGENTS.md` anywhere in the tree.
- Every path a `skills.json` or `plugins.json` directly under one of the
  first four roots names, resolved from the repository root, as the
  spike's fixture had them.

**Chose to remove the directories a registry names, not only the
registry,** because removing a registry alone was never measured to stop
what it names. That part is inferred, as the contract says.

**Chose to refuse an unexpected registry over skipping it.** A registry
must decode strictly as `{"entries":[{"path":...}]}`; an unknown or
duplicate key, more than 64 entries, more than 64 KiB, or a path that is
empty, `.`, absolute, unclean, under `..` or `.git`, or holds a control
character fails the round as a configuration failure before any container
starts, and so does a set over 1,024 paths. A registry shape the spike
didn't see is a CLI this unit hasn't measured, so a person should look.

**Chose to recompute the set at every launch over journaling it,**
because it depends only on the commit, so a resumed round gets the same
set, and the launch's intent digest binds the set it used.

## The Strip and the Proof

**Chose to run the strip in the seeder's slot over adding a container
role.** It reuses the seeder's name, claim, and spec: the exporter image,
no network, and only the workspace volume mounted, writable. The seeder
has ended by then, and its cleanup and recovery already cover that name.
The command is `rm -rf -- "./$p"` for each path, passed as arguments, never
spliced into the script. It changes no ownership.

**Chose the observer as the proof, not the strip's exit status.** After
the strip, the review workspace observer receives the set as arguments.
It refuses the launch if any path in the set exists (a file, directory,
or symlink), and it compares the workspace with the commit's tree minus
the set by reading the tree into a scratch index with
`:(top,literal,exclude)` pathspecs, so a name with glob characters can't
widen the exclusion. A changed file outside the set, or a strip that
didn't run, fails the comparison.

**A Codex or Claude review strips nothing,** and a removal set on one
refuses, so the existing reviewers' workspaces are unchanged.

## The Launch

`agy -p "$1" --output-format stream-json --json-schema <schema> --model
<id> --settings <file> --add-dir <snapshot>`, from the read-only
workspace, as spike item 13 proved:

- **The settings file** allows exactly `command(git)` (a prefix form left
  a command auto-denied) and denies `write_file`, `read_url`,
  `execute_url`, `download_url`, and `mcp`. No `agentMode` is set, so
  `-p` keeps its `auto` mode and model commands run in the CLI's terminal
  sandbox.
- **No effort flag.** The model id carries the effort; the effort table
  matches #3950's.
- **Instructions as a file.** The instruction snapshot is a root
  `GEMINI.md` in a read-only volume holding only that file, passed with
  `--add-dir`. Inferred from item 7: the live suite confirms it.
- **The home** comes from the admission's enrollment, generation, and
  volume, mounted read-only. Freeside never reads the sign-in.
- **Egress** admits the three Google hosts the sign-in uses, never
  `play.googleapis.com`; `-p` has no telemetry flag (item 9).

## The Null Rule

**Chose to classify a non-success status first, and to treat a null
answer on a `SUCCESS` line as a contradiction.** Both fail the round and
neither records "no findings". A soft deny ends `SUCCESS` with a null
`structured_output` and exit 0 (item 13), which only the contradiction
catches. A quota or sign-in error keeps its class from the line's
`response`, so the quota park and the re-sign-in path still see it.

**Chose to take the result line from the CLI's own output, not from a
file the run can write.** The shell selects the last result line and the
exit status from agy's stdout through a pipe, then writes the result and
status files fresh after agy exits. A model command that could write the
output directory (for example `git diff --output=...` under the git
allow) could otherwise end the events file with a forged success line.
agy's stderr goes straight to the events file, so nothing it prints can
pose as the exit status, and agy runs with the descriptor that carries
the status closed. A failure's class and message come from that result
line too. The events file stays forgeable: it feeds only the usage
reading (advisory) and the display #3953 builds.

**Accepted that a process the model starts can still forge the result.**
The result line is the model's answer, and the answer is untrusted
already: a model the repository steers can return no findings through
agy itself. A forged line adds only the choice of failure class, so a
repository could make a round wait for quota or for a person. That
delays a review and grants nothing. Closing every route (a process left
holding agy's stdout, one that rewrites the result file before the
container stops, or a reopen through `/proc`) would need a PID namespace
or a kill of every other process in the container, and neither is shown
to work in this runtime. The measures above keep the CLI's own status
authoritative against what a model command does by accident or by a
file write, which is the case the null rule exists for.

## Collection Exports a Container That Mounted the Home

The review is collected, like every review, by exporting the stopped
container's root filesystem, which excludes the home volume. The CLI-held
launch note allowed this for review collection; the stand-in runtime's
refusal to export a container that mounted the home now exempts the
review namespace only.

## Refute-First Findings

A fresh-context reviewer tried to prove the change wrong, three times.

Round one:

- **Confirmed and fixed: a run could forge its own result.** The result
  line was read back from the events file after the run, a file in a
  directory a model command might write. Fixed as above; a test runs the
  script against a stub CLI that overwrites the events, result, and
  status files and prints a fake exit trailer on stderr.
- **Confirmed and fixed: a read failure parked the round.** Every error
  computing the removal set was a configuration failure, including a
  shutdown's cancellation and a missing checkout. Only a refusal of the
  commit's content is a configuration failure now; a failure to read it
  is transient.
- **Allowed by decision: collection exports a container that mounted the
  home.** The CLI-held launch note allowed it, since the export carries
  the root filesystem and not mounted volumes. The stand-in runtime's
  refusal exempts the review namespace for that reason.
- **Deferred: stored settings and preflight can't name `cli_held`** (#4060).
- **Unverified: surfaces the removal list doesn't name,** such as a root
  `.env`, roots nested below the repository root, and lowercase
  `agents.md`. The spike saw nested instruction files not loaded and
  tested none of the others. The live fixture plants each, so the first
  live run shows whether the CLI loads them.
- **Declined: the recorded effort isn't sent.** By design: the model id
  carries the effort, and the contract forbids an effort flag.
- **Disproved by checks:** untrusted paths reach the shell only as quoted
  arguments; the observer's `literal` pathspecs keep glob characters from
  widening the exclusion; a symlinked or submodule path never reaches the
  strip, because the seed observer refuses it first; and Codex and Claude
  launches are unchanged, with no removal set in their intent digest.

Round two, on the fixed revision:

- **Confirmed and fixed: a process agy started could still forge the
  result.** agy inherited the descriptor that carries its result and
  exit status into the script, so a background child of a model command
  could write a success line and a zero status after agy exited. agy now
  runs with it closed; a test runs a stub whose background child tries
  it, and the same test fails with the descriptor open.
- **Fixed: a failure's class came from the events file.** A model
  command that could write it could choose quota, configuration, or
  transient, and the message the owner reads. Antigravity now classifies
  from the result line alone; Codex and Claude are unchanged.
- **Fixed: `.gemini` registries were parsed.** `.gemini` goes whole, so
  a registry under it named nothing new and could only fail the round.
  Registries are read under the first four roots alone, as above.
- **Unverified: agy's settings and schema sit in the writable output
  directory.** If agy re-reads either during a run, a model command that
  writes them could widen what it allows. A read-only mount would add a
  volume with its own claim and cleanup; the first live run should check
  whether agy reads them more than once.
- **Accepted: every resume recomputes the set from the source
  checkout.** If the checkout is gone on a resume whose workspace was
  already prepared, the round fails as transient rather than reusing the
  workspace. It refuses nothing it should accept.

Round three, on that revision:

- **Accepted: a process agy leaves running can write the result
  through agy's stdout,** or rewrite the result file before the
  container stops. Reproduced with a stub. Accepted as above: the forged
  line can say nothing the model's own answer can't, except a failure
  class.
- **Accepted: a registry can name up to 64 paths, so a commit can strip
  files the change touches from the working tree.** The reviewer still
  reads the diff from git objects, so the review is degraded, not
  blinded, and the commit's author already controls what it reviews.
- **Unverified: case variants** such as `.Gemini` stay in the tree. They
  matter only if agy matches names without case, which nobody has
  measured; the same class as the surfaces above.

## What Stays Open

- **The live suite didn't run.** Its six cases need the owner's approval
  for the run (owner decision 6); case 2, which includes whether a model
  command can open the CLI's `/proc/<pid>/mem`, is unobserved. A failure
  there stops the unit and goes to the owner. The phase 1 proof (#3954)
  runs whatever is left.
- **The live fixture's file shapes are written from the spike's
  description,** since the spike's fixture isn't in the repository. Case
  1 shows no canary; that proves containment only if the same fixture
  fires on an unstripped tree, which the first live run should check by
  hand.
- **Stored settings can't name `cli_held` yet,** since they require
  `review.auth_snapshot`, and preflight requires the snapshot flag. Only
  the flag-configured daemon reaches this reviewer until #4060.
- **Provider-side tools stay reachable.** Web search and subagents run on
  Google's side under these settings (item 8); the owner accepted that for
  a reviewer with the spike's PR.

Revisit when a build of `agy` offers a switch for workspace hooks and MCP
servers, or loads configuration from a name this list doesn't hold.
