# Cut Agent Turns and Per-Turn Context, Not Instructions

Work unit: #4818. Tier A: it changes the arguments and environment of every
cordoned Claude writer and specifier launch (`internal/exec/claude/spec.go`,
`internal/cordon/launch.go`).

## Decision

Freeside lowers a task's raw tokens by cutting the turns each stage takes and
the part of each turn's context that Freeside owns. It leaves the project's
and operator's instructions alone.

Every provider turn replays the whole context. On the baseline, a Claude turn
replayed 66,000 to 87,000 tokens, and a stage's total was close to its turn
count times that context. Most of the context is the project's instruction
bundle, which the owner froze for this unit: it belongs to each project, and
a saving made by shortening or moving it is not Freeside's to credit. That
leaves two things to change, and four changes that make them:

- **The daemon reads a bound issue before the first specifier call.** The
  specifier's first call did nothing but ask for the issue and its comments.
  The daemon now fetches both through the same research fetcher and records
  that first iteration as complete without a model call, outside the
  policy's limit on specifier calls.
- **A cordoned Claude launch names its tools.** A default launch offered 24
  built-in tools and sent each one's definition on every turn. `--tools`
  keeps seven for a writer and three for a specifier. The first turn's
  context fell from 67,057 to 57,410 tokens on the specifier and from 70,673
  to 63,162 on the writer.
- **A full check fits in one foreground command.** The CLI moved a shell
  command to the background at ten minutes, and the writer then polled a
  20-minute check one turn at a time. The launch environment raises the
  default foreground limit to ten minutes and the ceiling to sixty, for
  every cordoned Claude launch but a review.
- **The prompts name turns as the cost.** The specifier locates and reads
  code in one command, verifies what it can, and cites paths, lines, and
  check commands. The writer starts from those, batches reads and edits,
  runs each check in the foreground, and writes its reserved files in one
  turn.

## Evidence

One tuning case (a three-line classifier mapping with a regression test, on
the benchmark fixture), Opus 5.5 at high effort for the specifier and writer,
GPT-6.1 Sol at high effort for review, the instruction bundle byte-for-byte
equal on both sides:

| Run | Specifier | Writer | Review | Total |
| --- | --- | --- | --- | --- |
| Baseline, median of three | 10 turns, 725,272 | 16 turns, 1,244,255 | 8 turns, 478,616 | 2,451,067 |
| Prefetch and first prompt guidance | 9 turns, 659,167 | 17 turns, 1,315,466 | 7 turns, 399,857 | 2,378,348 |
| All four changes before review, run 1 | 5 turns, 360,307 | 6 turns, 397,949 | 7 turns, 419,854 | 1,181,689 |
| All four changes before review, run 2 | 6 turns, 448,278 | 6 turns, 405,435 | 7 turns, 398,750 | 1,255,617 |
| Final tree, one run | 6 turns, 448,240 | 9 turns, 605,199 | 6 turns, 317,493 | 1,374,198 |

The baseline's three totals ran from 2,425,979 to 2,934,230; its stage
columns are the median run's. A fourth baseline submission halted after its
first specifier call on unreconciled CLI usage, at 66,797 tokens, and counts
as a failure. A total adds the run's judgment output, 1,200 to 3,900 tokens,
to its stages. Every candidate run reached a ready pull
request on its first pass with the reference change's three mappings, a
passing full daemon check, and the same review finding as the baseline,
declined the same way. `scripts/token-report.py --paired` scores the
baseline's median run against the final tree's run as a 43.9% reduction,
and against the two earlier runs as 51.8% and 48.8%.

What the runs do and don't show:

- **The final tree's number is the one that counts, and it is one run.**
  The two earlier runs used an implementer prompt that told the writer not
  to recheck what the specification cited. Review replaced that with
  "check what is marked unverified or looks stale", and the final tree's
  writer spent two turns checking a replan trigger and one confirming its
  reserved files: nine turns where the earlier prompt took six. One run
  can't separate that prompt change from the writer's run-to-run variation.
- **The review column is noise, and the 43.9% leans on it.** Nothing
  changed the review launch. The three baseline reviews took 333,065 to
  478,616 tokens and the final run's took 317,493, which supplies 161,123
  of the 1,076,869 tokens saved. With the review held at the baseline
  median run's 478,616, the final tree scores 37.4%. The specifier and
  writer, the two stages this change touches, fell 46.5% together.
- **The prefetch and the first prompt guidance alone moved the total
  3.0%**, to just under the baseline's lowest run: the writer still lost
  four turns polling a backgrounded check.
- **The other three changes were measured together.** The tool list alone
  shows in the adapter proofs, where a writer proof fell from about 53,000
  tokens to 28,000 over three turns. The foreground limit and the turn
  budget were never run apart, so their separate gains are unknown.
- **This is one tuning case**, the case the prompts were tuned on. The
  issue's five held-out pairs and its 1,300,000 cap case were not run,
  because the measurement budget ran out first. The final tree's one run
  passes 40% on this case only with its low review stage, so the target is
  unproved here and beyond.

## Rejected Options

- **Shortening, moving, or suppressing project instructions.** They are the
  largest part of every turn, and the owner ruled them out: an instruction a
  project wrote is that project's, and dropping one changes what the agent
  is told to do.
- **Dropping `Task` from either list, or `WebFetch` and `WebSearch` from
  the writer's.** The default launch offered them, and removing them
  changes what a stage can do, not only its context. The lists drop the
  scheduling, worktree, notebook, messaging, tool-search, workflow, and
  built-in skill tools, which no stage prompt names. Across the measured
  transcripts, stages called the shell, the structured answer, one tool
  search, and the wake-up timer that polled a backgrounded check.
- **Naming web tools for the specifier.** The plan requires the
  specification launch to withhold them (`docs/plan.md` §5.4, #1657), and
  the default launch offered them anyway. A list that named them would
  have written that gap into the launch, so the specifier's list has none.
  No measured specifier called one.
- **Changing the warded launch too.** The benchmark measured cordoned
  launches only, and the warded path builds its arguments separately.
  Changing it unmeasured would be a guess.
- **Turning background shell commands off.** The CLI has a switch for it,
  but a raised limit fixes the measured loss without removing a tool
  behavior an agent may need for a server it tests against.
- **Counting the prefetch as a specifier call.** The prefetch is recorded
  as the first iteration, and `max_iterations` bounds iterations. Counted,
  it would cost a specification one call whenever it needs research beyond
  the issue, which the specifier could once ask for in the same request. A
  floor on `max_iterations` doesn't repair that at any value. The request
  the prefetch produces carries a mark, and the limit counts calls without
  it.
- **Giving the prefetched research the model's ordinals.** A prefetch that
  fails partway falls back to the model's own request, which would then
  collide with stored fetches at ordinals 1 and 2. The prefetch uses the two
  ordinals above the model's request limit.
- **Skipping a stage for a small task.** Specification, approval,
  verification, and independent review all still run; the issue rules out
  buying tokens with a weaker check.

## What Stays True

- **The prefetch is the same read.** It goes through the repository-scoped
  research fetcher, under the same allowlist, token rule, and evidence
  record as a fetch the specifier asks for, and only for a task bound to an
  issue of the project's own repository. A request the fetcher refuses, or
  an allowlist it can't read, leaves the first call to the model, and the
  daemon doesn't try that prefetch again until it restarts. A fetch that
  fails at GitHub is stored as failure evidence, as it is when the
  specifier asks, and the specifier reads that.
- **The specifier keeps every call.** The prefetch is outside
  `max_iterations`.
- **The tool list only narrows.** It adds no tool and changes no sandbox
  rule, and the specifier has no `Edit`, `Write`, or web tool. The adapter
  proofs launch through the same function, so each start proves the
  arguments a run uses.
- **Review is untouched.** The review launches, their environment, their
  prompts, and the finding rules are unchanged.
- **A stale proof can't cover the new launch.** A host's standing proof is
  bound to the daemon binary's digest, so a daemon on this build proves the
  new arguments before it runs them.

## Rollout

The operator's lineup pins each stage prompt by digest, so the changed
specifier, implementer, and remediator prompts reach no run until the lineup
names their new digests. The daemon changes take effect at the next start.

A specification request written after a prefetch carries a new field, and a
build from before this change refuses to decode it. The update undo
restores the database from before the update, and it runs only while the
new build hasn't lifted the drain. This change adds no migration, so an
older build installed after the new one ran work opens the database and
fails on a specification pass that followed a prefetch: finish or stop
those passes before going back. An older `freesided inspect` pointed at a
newer database reports the run's retries as unreadable. The benchmark's frozen inspect did, so the
final tree's record was read with its own build's inspect and scored with
the frozen report.

## Refute-First Record

A fresh-context Opus 5.5 reviewer tried to break the change over four
passes, each at the commit before that pass's fixes, with the lead's own
checks beside it. The last pass found nothing that blocks.

Confirmed and fixed:

- **A failed prefetch was fetched again on every pass** while the first
  call waited for a place, because the failure was forgotten once read. The
  daemon now remembers it, with a regression test.
- **Cordoned Claude reviews inherited the new shell limits** through the
  shared environment helper. The limits moved to the writer and specifier
  launch's own environment.
- **The writer prompts stated a sixty-minute limit and a parameter name**
  that hold only for a cordoned Claude launch. They now ask for a long
  enough timeout, up to what the shell tool accepts.
- **The implementer prompt told the writer not to re-verify** what the
  specification cited, and the specifier prompt dropped "where the
  implementer stops" from replan triggers. Citations are now hints the
  writer starts from and checks when marked unverified or stale, and the
  stop wording is back.
- **The prefetch spent one of the specifier's calls.** The first fix, a
  floor of three iterations, still cost a call whenever a specification
  needed research beyond the issue. The prefetch is now outside the limit
  (Rejected Options), with a test under a one-call policy. The answer and
  retry paths counted it in three more places, fixed with a test under a
  two-call policy.
- **The specifier's tool list named web tools** the plan withholds
  (Rejected Options).
- **A malformed allowlist entry beside a valid one stopped every
  specification pass**, because the prefetch returned the fetcher's parse
  error. The prefetch now asks the fetcher's own rule first and stays out
  of the way when the list is unreadable.
- **The check guidance couldn't be followed on a launch that still
  backgrounds a command at ten minutes**, named a duration only this
  project has, and read as forbidding a rerun after a fix. It now says
  what to do when the shell tool backgrounds a check itself.
- **This note overclaimed** a per-turn saving, causes the runs didn't
  separate, and what a failed prefetch does (Evidence, What Stays True).

Disproved by a check:

- **The supervisor's stall limit ends a long foreground check.** The CLI
  writes a `tool_progress` heartbeat every 30 seconds while a command runs;
  the measured writer held a 16-minute check with 33 of them.
- **`--tools` drops delegated search if the CLI renamed `Task`.** The
  launch's `init` event lists `Task` among the seven.
- **The variadic `--tools` swallows a later argument.** Nothing follows it:
  the prompt arrives on stdin, and the proof path rewrites only the session
  id.
- **A specifier gets `Edit` or a writer loses it.** Remediation carries its
  own stage id and gets the writer's list; specifier and proof launches set
  the specification stage id.
- **An old proof covers the new launch** (What Stays True).
- **The writer loses `Grep` and `Glob`.** The pinned CLI's default launch
  lists neither; search runs through the shell.
- **A crash between the prefetch and its commit strands or repeats the
  first iteration.** The terminal, the dispatch mark, and the next request
  commit in one transaction, and stored fetches are reused.

Allowed:

- **A hung foreground command can hold a run for sixty minutes** before
  the CLI ends it, where it moved to the background at ten. The agent could
  already wait on a backgrounded command without limit, so the bound is no
  looser.
- **The paired report drops a pair whose candidate failed** from the
  reduction and enforces no minimum count. The issue defines the score over
  successful pairs; the report lists every failure and the matched count
  beside it.

- **The prefetch runs ahead of the dispatch holds** that stop a new agent
  launch (quota park, update drain, execution pause, project readiness).
  It starts no process and spends no provider quota, and it stays behind
  the closed-task check. A fetch made before the project's token works is
  stored as failure evidence, and the specifier asks again, as it did
  before this change.
- **The prefetch mark isn't checked against how the first iteration
  ended.** Only the daemon writes it, into its own database (Tier B).

## Revisit When

- A pinned CLI release adds, renames, or removes a built-in tool, or changes
  how `--tools` treats the structured-output tool.
- A stage prompt starts to rely on a tool outside the list.
- A project's full check outgrows sixty minutes.
- Held-out pairs show a smaller reduction than the tuning case did.
