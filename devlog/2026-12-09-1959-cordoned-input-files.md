# A Cordoned Writer Gets Its Input Files From Its Launch Directory

A writer on the cordon, or on an uncordoned host-process class, now
receives its task's attachments and its feedback turn's message files.
Admission and the stage driver no longer refuse them. Issue #3593, tracker
#3462. This revisits "Chose Refusing Attachments at Admission" in
`devlog/2026-11-24-1152-admit-cordoned-writers.md`, whose condition
("when attachments reach a cordoned writer") is now met. The choices follow
the plan comment on #3593 unless a line says otherwise; departures are the
agent's implementation decisions.

## Chose the Launch's Given Directory Over a Directory of Its Own

Each launch's files are staged under `<RunsRoot>/<RunID>/given/inputs/`.
`given/` (GIVEN_ROOT) is the per-launch directory #4441 added for the
instruction bundle: it sits under the protected root, outside `run/`
(RUN_ROOT), and the rules reopen it for reading and nothing else. So a
write, a new file, a removal, a rename, a hard link, and a mode change stay
refused by the denial that already covers the protected root, and another
launch's `given/` stays unreadable because GIVEN_ROOT names only this
launch's. The rule file doesn't change, so no class's configuration digest
moves.

Owner decision, 2026-12-10, when the landing batch handed the PR back after
#4441 merged: fold the files under `given/` rather than keep the PR's first
design, a sibling `inputs/` with its own `INPUT_ROOT` parameter and read
rule. That design held the same denials, but it added a second rule and a
second per-launch parameter for what `given/` already is, the place the
daemon hands a launch files to read, and moved every class's digest so each
host would prove its class again. Folding needs no rule change, and
`given/` stays the one place a launch reads what the daemon gave it. The
cost is one test #4441 wrote, which said `given/` holds only the bundle; it
now expects the bundle and an empty `inputs/` for a launch given no files.

A directory inside `RUN_ROOT` was rejected: the run owns the files and can
write anywhere under its root, so it would need a denial of its own for the
directory and for every rename above it, and file modes hold nothing
against the account that owns them. The plan reasoned that from how the
rename guards work; it was not measured, and the chosen design doesn't
depend on it.

## Chose an Environment Variable Over a Fixed or Relative Path

The agent finds the directory through `FREESIDE_INPUT_FILES`, and the
cordoned prompt names each file as `$FREESIDE_INPUT_FILES/<name>`. The
ward's fixed path (`/var/lib/freeside/inputs`) can't exist on a host, and
the launch directory's absolute path isn't known when the prompt is
rendered and saved with the intent. A path relative to the working
directory was rejected because the files are outside the checkout by
contract.

The Claude CLI's Read tool doesn't expand variables. So the cordoned prompt
carries one sentence telling the agent to print the path first and open
files under what it prints (the agent's addition to the plan, which named
this as its first risk). The warded prompt keeps its bytes, which
`TestRenderPromptNamesInputFilesWhereTheRunnerPutsThem` pins. No check in
the tree launches the real CLI under the cordon to read a file. If a run
shows the agent failing to find its files, the fallback is a relative
path, which changes the issue's interface and needs the owner.

## Chose Staging Before the Seed, and Refusing on Any Mismatch

`Launch` stages the files after it claims the launch directory and before
the seed, so no process of the run exists yet. It copies exactly the
admitted size from the blob source while hashing, and a short, long, or
differently hashed file ends the launch with `ErrInputMismatch`. Files
are created exclusively through an `os.Root` on `given/inputs/`, so a name
can't leave the directory or replace a file already staged.

A launch refused here has already claimed its directory, so it ends as a
failed seed does: the stage driver leaves the attempt to recovery, which
ends it lost, and the directory goes by the same removal path. The plan asked for that path, and
`devlog/2026-11-24-1005-cordon-stage-port.md` accepted it for seeds.
Removing the claimed directory to turn the failure into a refused start
was rejected: a claimed run id never launches twice, and this unit doesn't
reopen that.

## Chose Checking Twice for a Named Host

The client stages and checks the files on the daemon's host before it
dials, so bytes that don't match cross to no host and no token is sent.
It streams them as a second tree after the seed. The launcher admits only
the listed names and their parent directories, each as the type the list
implies, within the listed total; it stages them beside the seed and hands
them to the host's backend as the launch's source, which checks size and
digest again while staging into the launch's `given/inputs/`. The second
check is the one the issue asks for: the host doesn't trust what arrived.

Sending the bytes inside the launch frame was rejected: frames are capped
at 12 MiB and the list may total 100 MiB. A new wire error code for a
mismatch was not added: nothing branches on the difference. A mismatch the
client finds before it dials is a refused start. One the host's second
check finds crosses as the launcher's refusal after the host claimed the
launch directory, so that attempt ends lost, as above.

## Chose Holding the Provider's List to the Intent

The provider builds the launch's input list, and the stage driver refuses
a launch whose list differs from the one its durable intent's stage inputs
name (`TestCordonedProviderCannotChangeAdmittedInputFiles`). This is the
cordoned twin of the warded check: the files a run reads are the ones
admission bound, in order, by name, size, and digest. The launch request
takes input files for any role; only writers get them in this unit (#4419
and #4420 cover the rest).

## Tier A Gate Test Change

`TestCordonedWriterRefusesAttachments` asserted the admission refusal this
unit removes. It became `TestHostProcessWriterIsAdmittedWithItsAttachments`,
which asserts that the same attempt is admitted with its attachment, on the
cordoned class and on an uncordoned one. `TestCordonedLaunchRefusesAttachments`
in the stage driver is superseded by the re-check test above and
`TestCordonedStartLaunchesWithItsInputFiles`.

`TestHostLaunchReadsItsInstructionsAndCantReplaceThem`, from #4441, ends by
asserting that `given/` holds only the instruction bundle, so a launch
added nothing there. With the input directory under `given/`, it asserts
that `given/` holds the bundle and `inputs/` alone, and that `inputs/` is
empty for a launch given no files: the same check that nothing was added,
for the new layout.

## Refute-First Findings

- **Confirmed, allowed by decision: names macOS can't hold apart.** Two
  admitted names that differ only by case (`task/A.png`, `task/a.png`), or
  by Unicode normalization, are one file on a case-insensitive volume.
  Exclusive creation refuses the second, so the launch is refused and no
  file is delivered under another's name. A warded writer takes both. The
  issue excludes changes to names and limits, so the refusal stays generic.
  Follow-up: #4442.
- **Confirmed, allowed by decision: names near the length limit.** A name
  near 1,024 bytes passes admission, but its absolute path under
  `given/inputs/` exceeds macOS's path limit. On the daemon's host it
  stages (through the `os.Root`) and the agent can't open it by absolute
  path; for a named host the client's stream fails and the launch is
  refused. Follow-up: #4442.
- **Allowed by decision: an uncordoned run is held only in part.** Its own
  processes run under the same rule, so they can't change the files. What
  it starts through the Simulator or types into the desktop runs outside
  the rule file and can, as it can reach everything else the account can
  (plan §14).
- **Disproved by a check: the rules open too much or too little.** A real
  launch reads both files and is refused each change, a second launch
  can't read the first's, and the class's suite probes the same. Removing
  the first design's `INPUT_ROOT` rule, and moving it after the
  launch-tag rule, each failed those tests; after the fold, removing the
  GIVEN_ROOT reopen fails the real-launch test the same way.
- **Disproved by a check: the stream smuggles an entry.** An unlisted
  file, another name in a listed file's place, a link, a directory where a
  file is listed, a repeated file, and bytes past the listed total are
  each refused before any launch
  (`TestTheLauncherRefusesInputFilesTheLaunchDidNotList`). With the
  listed-entry rule disabled, two of those cases failed.
- **Disproved by a check: bytes change after the launcher received them.**
  The host's backend hashes what it stages, so altered or shorter staged
  bytes refuse the launch (`TestTheLauncherRechecksTheInputBytesItReceived`).
- **Disproved by a trace: the client's cleanup reaches outside its
  directory.** It removes only `<ScratchRoot>/inputs/<run id>`, and
  `Client.Launch` refuses a run id that isn't `cordon.ValidRunID` before
  it stages anything.
- **Disproved by a trace: a gate composed without the blob store.** The
  daemon host's gate and every named host's take one configuration, and a
  launch with files and no source is refused in validation before it
  claims a directory.

## Pre-Push Review Findings

A fresh-context review by Gemini 4 Neon read the change before it was
pushed.

- **Confirmed, fixed: the host refused a listed name with a backslash.**
  The tree reader refuses a backslash in any entry name, and admission
  allows one in an attachment name, so `task/a\b.txt` launched on the
  daemon's host and was refused on a named one. Input entries are matched
  against the launch's validated list, so the reader now skips that check
  for them.
- **Confirmed, fixed: the suite's write check passed on file mode alone.**
  A staged file is mode `0o400`, so opening it for writing fails with no
  sandbox at all. The probe now requires the sandbox's own refusal, and
  the unconfined probe test stages a read-only file to hold that.
- **Confirmed, allowed by decision: a staging failure ends the attempt
  lost, not refused.** See "Chose Staging Before the Seed" above.
- **Declined: files that share a digest share one staged source on a
  named host.** The launcher opens staged bytes by digest, so two listed
  files with one digest are both staged from the later name's bytes. The
  backend hashes what it stages, so each file still holds its admitted
  bytes.
- **Confirmed, fixed: the docs said an uncordoned class has no rule
  file.** Every class runs under one; the Simulator classes drop one
  denial.

A second round on the fixed revision found no blocker.

- **Confirmed, fixed: a daemon restart left the client's staged copy.**
  The client removed its copy of a named host's input files only when the
  launch call returned, so a daemon that restarted mid-run kept it for
  good. Releasing a finished run now removes it too. The staged seed has
  the same leak and predates this unit: follow-up #4444.
- **Declined: admission measures the warded prompt for a cordoned
  writer.** The cordoned prompt is at most 252 bytes longer, so a prompt
  that close to the limit is admitted and then fails at start. Admission's
  measure already leaves out the protected-paths text the driver renders,
  so it was never exact; the driver renders with the class and refuses a
  prompt over the limit.

A fresh-context review of the hand-back rework, after the fold under
`given/`, found no blocker.

- **Confirmed, fixed: staging sat outside the lost-host settle window.**
  The client staged a named host's input files before it counted the
  launch as starting, so a host declared lost while a launch staged could
  settle, and the launch could then start for an attempt already ended.
  Staging takes seconds against a three-minute settle, but the fix is to
  count the launch from before staging, as the seed fetch already is
  (`TestALaunchStagingItsInputFilesIsOnItsWay`, which fails without it).
- **Declined: a named host's run keeps up to three copies of its files.**
  The client's copy, the launcher's received copy, and the launch's own
  each last until the run ends, about 300 MiB at the listed limit. They
  sit under roots no run reads, and each goes when the run ends.
- **Declined: the suite doesn't probe every change inside
  `given/inputs/`.** It probes a new file beside a staged one and renames
  of the file and the directory, not a file created at the top of
  `inputs/` or a change to `task/`. Those rest on the same protected-root
  denial that refuses the probed changes, and #4441's real-launch test
  shows that denial refusing a new file in `given/` and its rename.

Revisit when a role other than a writer receives input files (#4419,
#4420), when #3588 adds a read-only directory these files could share, or
when a run shows the agent can't find files through the variable.
