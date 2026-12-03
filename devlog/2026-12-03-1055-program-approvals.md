# Refuse Cordoned Launches While a Program a Run Starts Holds an Approval

Work unit: #3912, Tier A. This follows "What This Leaves" in
`2026-11-29-1648-approval-reach-measurement.md` and corrects one sentence of
it.

**Decision:** before every cordoned launch, writer or check, attended or
unattended, on every host, the launcher asks the agent CLI, `/bin/sh`,
`/bin/bash`, and `/bin/zsh` whether each holds Screen Recording or
Accessibility. The question goes to a child that macOS charges to the
program. The launch is refused unless every program answers that it holds
neither. This assumes the worst case without measuring it: the owner chose to
skip the live measurement the issue asked for.

## The Owner Skipped the Measurement

The contract asked first for a session at a host's console. In it, a person
gives each program an approval, and a test records whether the approval
reaches a cordoned run. On 2026-12-03 the owner chose to skip it ("Go with
recommendation"). The host meant for it, `mini-m6-24-01`, had no launcher
installed. The session also needs long stretches at the console with hands
off, answering prompts, as the #3602 session did. So the refusal assumes what
the measurement would have had to rule out:

- **An approval of the CLI or a shell reaches a run.** This holds both when
  the launcher starts the program disclaimed and when a run starts it plainly
  and the program then disclaims for itself.
- **The refusal covers every cordoned host.** The contract allowed narrowing
  it to hosts whose launcher holds an approval only if a plainly started run
  couldn't win one by disclaiming. That isn't known, so it isn't narrowed.
- **An approval of another copy of Claude Code may count for the CLI.** The
  CLI is signed as `com.anthropic.claude-code`, and macOS may know it by that
  identifier rather than its path. If it does, the owner's own Claude Code
  holding an approval stops cordoned launches on that host until the approval
  is turned off.

The measurement test from this branch's first commit,
`TestLiveProgramApprovalReach`, stays. Running it on an approved host is how
the refusal would be narrowed later. Follow-up: #3988.

Rejected: keeping these approvals from a run with a rule. The run needs these
programs, and macOS charges a disclaimed program to itself whatever the rule
file says.

## How Each Program Is Asked

Each question starts the program from the staged probe with responsibility
disclaimed, as `programArgv` starts a run. The program runs in a new directory
under the probe launch's run root, with an environment that carries no token.
These attribution facts were read on macOS 27.2.1 from which process macOS
charges, with nothing approved:

- **A disclaimed shell passes its identity to Apple's programs, not to
  others.** So a shell is asked through its `osascript` child. That child
  calls the two preflight functions, `CGPreflightScreenCaptureAccess` and
  `AXIsProcessTrusted`, which put no prompt up. A trailing `exit $?` keeps the
  shell alive, so it doesn't become `osascript`.
- **The agent CLI passes its identity to every child.** So the CLI is asked
  through the probe that a SessionStart hook in `--settings` runs. The CLI's
  home and `CLAUDE_CONFIG_DIR` are the question's empty directory, and the
  rule file denies it the login keychain. So it finds no credential, prints
  "Not logged in", and exits 1 after its hook has run. It makes no model call.

Only the line the probe's own `hold no approval` check prints as a pass
counts. A held approval, no answer, a cut or unreadable answer, or an answer
directory that existed before the question all refuse. The exit status
decides nothing. No TCC database is read.

Chose to ask before an attended launch as well, in a probe launch of its own.
An attended launch has no probe before its job, and the approvals reach it
the same way. That refusal withdraws no declaration. A launch that requires
proof asks in its pre-job probe. That failure withdraws the declaration, as
any failed probe does, and so does a failure in the full pass. Rejected:
asking only in the pass and the pre-job probe. That leaves attended launches
open, and an approval given after the pass would go unseen until the next
one.

## What Was and Wasn't Checked

- **The real programs answer on Claude Code 2.1.335.** On `mini-m6-24-02`,
  with nothing approved, `TestLiveProgramQuestions` passed for all four, both
  outside a launch and in a probe launch under the rule file.
- **The pinned CLI, 2.1.319 (`images/agent-claude/`), wasn't run.** Whether
  its hook runs without a login is unchecked. If it doesn't, every cordoned
  launch is refused. That fails safe, but it stops cordoned work until the CLI
  changes. The README asks for `TestLiveProgramQuestions` on every CLI bump
  for this reason.
- **Whether any approval reaches a run is unmeasured.** That is the skipped
  session above.
- **No question has yet seen a held approval.** Every live answer so far was
  "holds neither". That the preflight in a shell's `osascript` child, or in
  the probe under the CLI's hook, reports the parent's approval rather than
  the child's own was read from which process macOS charges, not from a
  question that returned "held". If it reports the child's own, every
  question passes and nothing here would notice. Giving `/bin/zsh`
  Accessibility and seeing `TestLiveProgramQuestions` fail would show it in
  one short console step (#3988).
- **The questions take about half a second** inside a probe launch on
  `mini-m6-24-02`, well inside the named host's one-minute pre-job probe.

## What the Refute-First Review Found

A fresh-context reviewer found no blocking defect. The refusal fails closed
on every path it traced. Its non-blocking findings:

- **No question has seen a held approval:** confirmed, and allowed by the
  owner's choice to skip the console session. It's listed below, and #3988
  starts with that check.
- **An attended refusal fails the attempt and doesn't name the program:**
  confirmed. Deferred to #3994.
- **The named host's one-minute pre-job probe may be too short:** disproved.
  The questions take about half a second.
- **Other shells and `osascript` aren't asked:** confirmed. The contract
  fixes the list, so they're named as gaps here and in the README.
- **Attended launches now stage and hash the daemon binary, and refuse once
  it's replaced:** confirmed and allowed. It fails closed, as a launch that
  requires proof already does.

## Correcting the #3602 Note

`2026-11-29-1648-approval-reach-measurement.md` says that the pass and each
probe before a job find an approval "for the shell they run under". They
don't. The probe isn't Apple's, so under a disclaimed `/bin/sh` macOS charges
it to itself, not to the shell. Before this change nothing asked about any
shell's approvals. The `/bin/sh` wrapper the probe runs under stays. Its
effect on prompts, that macOS asks about a new path each pass, was never
measured, and this change doesn't depend on it.

## What This Leaves

- **Other programs.** The contract fixes the list. The other shells macOS
  ships (`ksh`, `tcsh`, `csh`, `dash`), `osascript`, interpreters such as
  `python3`, `perl`, and `node`, any app, and consent to control System
  Events aren't asked about. An approval of one would still reach every
  cordoned run. The README still says to approve none of them.
- **An attended refusal fails the attempt.** The cordon gate holds an attempt
  for what it can foresee the launcher refusing, but it can't foresee a
  program's approval, so the launcher's refusal fails the attempt, and the
  card doesn't name the program. Follow-up: #3994.
- **An approval given mid-run,** or between the question and the launch,
  isn't seen until the next launch asks.
- **Extra work per launch.** Each attended launch now adds a probe launch,
  which stages a hashed copy of the daemon's binary and refuses once that
  binary has been replaced on disk, as a launch that requires proof already
  did. Each probe adds four program starts, one of which starts the CLI. A
  question that hangs is refused after two minutes, or sooner when the probe
  around it is cut short.

Revisit when the measurement runs on an approved host, or when the pinned CLI
stops running a SessionStart hook without a login.
