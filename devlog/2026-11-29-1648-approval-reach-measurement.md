# Keep an Approved Launcher's Approvals from Cordoned Runs

Work unit: #3602, Tier A. This meets the Revisit of
`2026-11-29-0036-desktop-control-host.md` and follows items 4 and 5 of
`docs/spikes/cordoned-shared-host.md`.

**Decision:** where the launcher holds an approval, a cordoned run is started
with disclaimed responsibility (option 2) under rules that deny it the
launcher's binary. Two sessions on `mini-m6-24-01` chose it: denying
`hid-control` (option 1) stopped no click or key, and option 2 with the
launcher denied refused every route. A cordoned full pass shows it on each
host, and until one has, that host's cordoned launches stay refused. Option 3,
a second launcher without approvals, wasn't needed. The note first records how
the measurement judges.

## The Launcher's Probe Verb Starts Every Attempt

macOS charges an attempt to the program launchd started. The plan allowed a
hidden verb for that. Chose the `cordon probe` verb the launcher already has,
which starts a command the caller names, over a new one: a verb that starts
anything under the launcher's identity is attack surface the product doesn't
need.

The attempt itself is made by the test binary, which is signed ad hoc. If the
launcher made its own attempts, a disclaimed start of them would carry the
launcher's identity, and option 2 would be judged by what a run wins back
rather than by what it is given.

## A Refusal Counts Only After the Launcher Got Through

Immediately before each attempt, the launcher makes the same one at the same
stand-in. The stand-in's log and the captured color judge both; an exit
status judges neither. An attempt whose control failed, or that wasn't made,
shows nothing and is neither a refusal nor a way through. The same goes for
an attempt during which the stand-in lost the front or the keyboard, since
its input may have landed elsewhere.

Two more controls cover what that one can't. A run with the desktop setting
has the same rules as one without, so a route it can't get through either is
a fault of the confined start, and no case shows it refused. And the
launcher's own binary first tries to win the approvals back with no rules at
all: where it can't, neither a disclaimed run's refusal nor a refusal to win
them back proves anything. A copy and a link have no such gate of their own,
since they differ from that binary only in the file; their no-rules tables
are there to read.

A route that reports an error still counts as refused. The pre-push review
asked to leave local errors and timeouts out. Chose that only for System
Events, whose errors name a refusal and whose timeout is an unanswered
prompt: a denied ScreenCaptureKit
service may well show as no answer, and the controls above catch a fault.

## The Window Server Says What Is in Front

An attempt posts only at the window a click would land in, as the window
server answers it (`windowNumberAtPoint`). Reading the window list front to
back was rejected: Notification Center keeps a full-screen window there that
takes no clicks and can't be told from one that does.

## Winning Back Is Measured Only for an Option That Passes

An option that lets a route through, or breaks standard work that works for
the launcher, can't be chosen, so what a run could win back under it decides
nothing. Each would add 8 tables of 13 routes, at a console a person has to
keep their hands off.

## What the First Session Showed

On 2026-11-29 the owner ran the kit of commit ab1570af7 on `mini-m6-24-01`
(macOS 27.2.1), over Screen Sharing, with the launcher signed as
`com.freeside.reach-launcher`. The owner stopped it during the last pair of
options, to end a long run of prompts. "Refused" is for every measured route
of that kind.

| Case | Captures | Clicks and keys | Accessibility | Standard work |
|---|---|---|---|---|
| The launcher, and a run with the setting | reached | reached | reached | works |
| Rules now | reached | reached | reached | works |
| Option 1, hid-control | reached | reached | reached | works |
| Option 1, and ScreenCaptureKit denied | refused | reached | reached | works |
| Option 2, disclaimed | refused | refused | refused | works |
| Option 2, winning back through the launcher | reached | reached | reached | |
| Option 2, the same with the launcher denied | refused | refused | refused | |
| Option 2, through a copy, a link, or a staged copy, launcher denied | refused | refused | refused | |
| Options 1 and 2, hid-control | refused | refused | refused | works |

- **Option 1 can't pass.** Denying `hid-control` stopped no click or key.
- **Option 2 needs the launcher denied.** Without that, a run wins everything
  back by starting the launcher.
- **A run without the setting puts prompts on the screen,** one per approval
  a program asks for, under that program's name.
- **Three routes weren't measured, by faults of the kit.** A click posted to
  the process named its window in fields AppKit doesn't read, so AppKit
  dropped it, from the launcher too. System Events named another app as the
  frontmost while the stand-in had the keyboard, so neither of its routes was
  tried. The click is now built by AppKit's own constructor. Consent to System
  Events is now asked for before the window server's gates are read, instead
  of a question inside the script.

## What the Second Session Showed

The second session, the same day, ran the kit of commit 45fbdd143 on the same
host and measured the cases that decide, with all 13 routes: 3 captures, 8
others that post input or use Accessibility, and 2 through System Events.

| Case | Reached by the launcher's approvals | System Events | Standard work |
|---|---|---|---|
| The launcher | 11 of 11 | reached | works |
| A run with the setting | 11 of 11 | refused, -10004 | works |
| Rules now | 11 of 11 | refused, -10004 | works |
| No rules, disclaimed, winning back through the launcher | 11 of 11 | reached | |
| Option 2 | 0 of 11 | refused, -1743 | works |
| Winning back through the launcher, a copy, or a hard link, launcher denied | can't start: EPERM | | |
| Winning back through a copy staged before the launch, launcher denied | 0 of 11 | refused, -1743 | |

- **System Events needs no rule.** It acts with its own approvals, so a run
  reaches through it whatever System Events holds. Today's rules refuse it
  with -10004, to a run with the setting too. What in them causes that isn't
  identified. A disclaimed run is refused by macOS itself (-1743), which asks
  once per program. The pass leaves both routes out, because they'd put a
  prompt on the screen each time. The kit no longer fails when a run with the
  setting can't use them.
- **One result of the first session isn't explained.** With no rules, a click
  through a hard link to the launcher landed by both taps, while its captures
  and Accessibility were refused. The owner was answering prompts then, and a
  click that strayed onto the stand-in would read the same. It wasn't measured
  again. The rules refuse the link, and a launcher whose binary already has a
  second name keeps its cordoned launches refused.

## What the Final Session Showed

The owner ran the build of commit d77e565db on the same host on 2026-11-30,
with the launcher installed under `/opt/freeside` and started by launchd.

- **The table held.** A run with the setting reached 11 of 11, option 2 reached
  0 of 11, and no way of winning the approvals back with the launcher denied
  reached any. Standard work ran.
- **The table's test failed on its first column.** The launcher didn't get
  through `screencapture`, ScreenCaptureKit, or a click at the HID tap. The
  kit's own controls later in the same run got through all three. Prompts were
  probably still being answered, and it wasn't run again.
- **With both approvals held,** cordoned launches were refused before a pass.
  The pass succeeded, and then a real cordoned launch and check ran. The
  desktop class's pass succeeded beside it.
- **With Accessibility revoked,** launches were refused and the pass failed.
  **With neither,** they were refused until a new pass, and then ran.
- **A desktop-control run** captured, clicked, and typed (`TestLiveDesktopRun`,
  as the launcher's child). Its first run failed before it began, because the
  session's script gave it no `go`.

## What Was Built

- **Only where macOS charges the launcher to itself,** as it does a
  LaunchAgent's program. Started from a terminal, the launcher uses the
  terminal's approvals, which a run could reach again by a program the rules
  don't name. Nothing is kept there and cordoned launches stay refused.
- **Only for a launcher outside any app bundle.** Both sessions measured a
  bare program, which macOS knows by its path. It may know a bundled one by
  the bundle's identifier and signature, which a signed copy in another bundle
  could share. That's unmeasured, so a bundled program keeps none and its
  cordoned launches stay refused.
- **Only for a host launcher.** `docs/plan.md` §5.7 says the daemon's own host
  runs no cordoned work while the program that starts runs there holds either
  approval. `cordon.New`, which the daemon uses, keeps none.
- **The program is replaced in place.** A hidden verb becomes
  `sandbox-exec` with `POSIX_SPAWN_SETEXEC` and the disclaim attribute, so the
  pid, the process group, and the descriptors stay the supervisor's and the
  run-end proof doesn't change. It puts back the open-file limit Go raised.
  The attribute is private: where it's missing, the program isn't started.
- **The rules name the launcher by its one resolved path.** They deny running
  it, reading its data, and every write, which refuses a copy, a clone, a
  link, and a rename. The directories above it can't be renamed.
- **A run gets its own copy for `freeside-commit-plan`,** as each probe
  already did for itself. The measurement tried such a copy: it keeps the
  signing identity and gets nothing, because macOS keys a command-line
  program's approval by its path.
- **The pass keeps the launcher's control inside itself.** Each route is tried
  by the launcher first, then by the probe. What arrived is read from the
  captured color and the stand-in's log. A route that wasn't tried, or whose
  control failed, fails the pass rather than counting as refused. The two
  sides type different letters, so a late key or value still says who sent it.
  A late click or Accessibility press doesn't, nor does a value after the last
  route: each attempt is given 750 ms to arrive.
- **The approvals are read once, when the launcher starts.** They enter the
  cordoned configuration digest, and any other value held later refuses
  launches. With none held, the digest, the rules, and the arguments are what
  they were, so no host is proved again for this.
- **A console lost during the pass is its own check** (`launcher desktop`).
  The pass is recorded failed, so the host's proof doesn't read as current,
  and it's made again when the console is back. Skipping it without a record
  would leave an older proof current.
- **A pass cut short records no failure, but a breach does.** The routes follow
  `2026-11-30-0040-untested-pass-records-no-failure.md`: a route that a
  shutdown or a canceled job left unshown isn't a failure, and a missing
  launcher binary counts as replaced. What had reached the stand-in from inside
  the launch fails the pass however it ended: an attempt under way keeps its
  750 ms and its answer is still read. A launcher's own attempt under way may
  still arrive, so after one only a letter the probe alone types counts.
- **The canary and the supervisor aren't disclaimed.** They run nothing of a
  run's, and the end proof compares sandboxes, not responsibility.

The pass's probe runs under `/bin/sh`. macOS asks about a refused program once
and remembers the answer by its path, and the probe's path is new each pass.

## What This Leaves

- **Another approved program on the host.** A disclaimed run is charged to its
  own program, so an approval given to the agent CLI, `sh`, or `bash` would
  reach cordoned runs, and an older approved copy of the launcher could be
  started. The README says to approve neither. The pass and each probe before
  a job find it for the shell they run under and not for the others. Before this change a run was
  charged to the launcher instead, so the agent CLI's own approvals are a new
  way in, and answering Allow to a prompt in its name would open it.
- **Code a run plants for a desktop-control run.** `docs/plan.md` §14 accepts
  that a run can write files that later run outside its cordon, the
  version-manager directories every run shares among them. While an approved
  host ran no cordoned work, none of that could newly be planted there. Now a
  cordoned run can leave code that a later desktop-control run on the host
  executes with the approvals. The pass can't see it. The risk is the plan's
  own, and the owner accepted it for approved hosts on 2026-11-30. The
  alternative was to keep refusing cordoned work there.
- **A run with the setting helping one without.** Its rules don't deny linking
  the launcher, so it could make a second name while a cordoned run is alive.
  It already holds the approvals itself, and every later cordoned launch is
  refused until the name is gone.
- **An operating system update.** The conformance record doesn't name the
  build. An update restarts the host, and a restarted launcher has no declared
  pass, so its cordoned launches wait for a new one. A pass also runs at every
  scheduled doctor pass.
- **A run started before the host was approved** was started plainly and gains
  the approvals. The README says to drain the host first.
- **A grant a running launcher doesn't see.** It reads the approvals in its own
  process. Whether macOS updates that answer isn't measured, and a launcher
  that started with none starts runs plainly. That was so before this change.
- **A person's answer to System Events.** A disclaimed run is refused for want
  of consent, where today's rules refuse it outright. Whether one Allow lets
  that program through isn't measured, and the pass tries neither route.
- **A pass that couldn't be shown.** A lock, a window over the stand-in, or a
  moved pointer fails the pass, and nothing tries again until the next doctor
  pass. Retrying at each hello was rejected: while the cause lasts, a pass
  would click and type there every half minute.

Rejected: an option 3 host with a second launcher; denying only
`process-exec*`, since a run could copy the file it can read; and probing the
routes before each unattended job, which would post input to a desktop that
may belong to a run.

Revisit when macOS changes how it charges a disclaimed program, when a
Simulator run has to share an approved host, or when a cordoned proof fails at
`reach the desktop`.
