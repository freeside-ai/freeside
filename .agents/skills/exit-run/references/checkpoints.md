# Checkpoint Lists

Templates for the exit run's blocked notice, its timed-ask cue, its gate
table, and its operator checkpoints: the
handover from `prod` that opens every run, up to six more in between, and
the hand back to `prod` that closes a run that paused it. The contract
decides which of the six go out, and which rows (SKILL.md, Derive the Exit
Contract): a device's rows only for a device the contract names, the
specification list only with the gate on, and the seeded-pass list only for
a row that needs a device. "Names" below includes a Mac row whose own
condition holds, where the list says so. One of the six left with only its
screenshot row isn't sent.
When the owner delegates `prod`'s lifecycle, crash-kill, and run-setup
commands for the run (SKILL.md, Lifecycle Delegation), you run the rows
each list marks **Delegated** yourself and send the operator only the
rest. Without a
grant, send every row as written.
SKILL.md says when each is used; this file fixes their shape so every run
asks the same way. Replace every bracketed placeholder and delete rows the
contract doesn't need, then run `scripts/check-checkpoint.py` on the
filled list (SKILL.md says when). Send each list as one message, with
one blocked notice (Blocked Notice, below), and wait for all of its
answers; between lists, ask the operator nothing. A row marked
"(after my step)" waits for something you do mid-list, such as a test
notification; the row says what to watch for, and you say when you sent
it.

Keep a list's own row numbers while you pick its rows, and renumber them
when you send it. Each row names the device, the action, and what to report
back. The operator never reports what the record shows (status, timeline,
delivery, spend): read those with `freesided inspect task` and `freesided
follow -snapshot`. Every list ends with the same last row: a screenshot of
anything that looks wrong, on whichever device it shows.

## Blocked Notice

Sent with the host's notification tool each time the run starts waiting on
a person: with every list below, when an owner decision blocks the next
step, with a batch of decisions that can wait, and when the run stops and
reports (SKILL.md, When The Run Waits On A Person). One line, under 200
characters, sent once per ask, in the first shape for an ask and the
second for a stop:

```text
exit run #<tracker> needs you: <the one action> (<where the detail is>)
exit run #<tracker> stopped: <why, in a few words> (<where the report is>)
```

For example: `exit run #1211 needs you: pair the Mac and iPhone (pairing
list in the terminal)`, or `exit run #1211 stopped: deputy self-check
failed (Exit Preparation comment on #1211)`. `<where the detail is>` names
the checkpoint message or a link. Never put a pairing code, token, or
other secret in a notice; the pairing code goes only in its list.

A timed ask (Timed Ask, below) also sends this notice, with its first cue
and with each re-send, as a pointer to the cue in the conversation. That
is the one exception to "sent once per ask".

## Timed Ask

The cue for an action that has to land inside a window, such as the crash
step's kill during the first implementation invocation (SKILL.md, Timed
Asks). It goes in the main conversation, as the last message of the
session's turn, never only as a notification. A filled cue goes through
`scripts/check-checkpoint.py` like a list. The first shape is the first
cue; the second is a re-send:

```text
**Timed: <the action> now.** <Why it must land in this window, one sentence.>

- Run: `<exact command>`
- Window opened: <UTC time>, when <the event>.
- Elapsed: <minutes> min as of <UTC time>.
- Window closes: when <the event>. At risk after <UTC time>.
- Reply `ack` when you see this, and `done` with the UTC time once it has run.

**Still timed: <the action>.** <The same lines, with the Elapsed line updated.>
```

Past the at-risk time a re-send opens with `**At risk: <the action>.**`
instead, and adds one sentence saying what is lost if the window closes.
On a host that doesn't wake the agent when a background command ends,
the cue adds: "I can't re-send this on my own; reply when it's done."

For example, the crash step's cue. A delegated session doesn't send this
cue for the crash kill; it runs the kill itself (SKILL.md, Timed Asks):

```text
**Timed: kill `prod` now.** The kill must land while the first implementation invocation runs, so the restart has a running invocation to recover.

- Run: `pgrep -P 1 -f '^freesided -environment prod '`, and when it prints exactly one PID, run `pkill -KILL -P 1 -f '^freesided -environment prod '`. Otherwise, tell me what it printed.
- Window opened: 18:01:29 UTC, when the first implementation invocation admitted warded.
- Elapsed: 12 min as of 18:13:30 UTC.
- Window closes: when that invocation ends. At risk after 18:31:29 UTC.
- Reply `ack` when you see this, and `done` with the UTC time once it has run.
```

The rules:

- **Interval:** re-send every 10 minutes until `ack`, or every quarter of
  the window's expected length when that's shorter.
- **At-risk point:** the window's expected length, from the proof or a
  prior run's record, minus a quarter; with neither, 30 minutes after the
  window opened.
- **`ack` or `done` stops the re-sends.** `done` also records when the
  action ran.
- **The notice goes with each send** (Blocked Notice, above) and never
  carries the command.

## Gate Table

Part of the exit contract, written before the go-ahead. One row per gate
the tracker's Exit section names, and per Acceptance line of the
exit-proof unit that no Exit bullet covers. The trigger names come from
`freesided raise-item -list` on the run's build.

```markdown
| Gate | Trigger | Expected on Mac | Expected on iPhone | When |
| --- | --- | --- | --- | --- |
| <gate as the Exit section words it> | Real: <the condition the run produces> | <the card and where it shows, or the state> | <same> | Before the merge |
| <routing gate> | Real: the real task's first admission under routing revision <n> (<role>=<enrollment ids in order>[; drain-first <pool>]), set and read back before the real submit; the record's task lines carry `provenance.policy_revision` <n> | <what the gate says the client shows of the routed agent, or "record only"> | <same> | Policy before the real submit; lines at first admission |
| <gate> | Synthetic: `freesided raise-item -db <db> -alert <name> [-run <run>]` (synthetic-trigger proof) | <the card and where it shows> | <same> | After the merge and the completion fact |
| <gate> | Seeded: <the mechanism the gate names and its command> (seeded-condition proof) | <the card and where it shows, the state, or "record only"> | <same> | On its seeded pass, or the rehearsal when the seed rides it |
| <gate> | None: <why no condition or alert reaches it; what would give it a trigger> | Not measurable | Not measurable | Recorded before launch |
```

A device no clause names reads "Not in this run" in every row. A row
whose action must land inside a window is a timed ask (Timed Ask, above),
and writes its When cell as `Timed ask: opens when <event>, closes when
<event>, at risk after <duration>`. Under a lifecycle grant, the crash
kill's row writes `Delegated kill:` in place of `Timed ask:` (SKILL.md,
Timed Asks).

Where a card shows: a decision card is in the inbox, marked unviewed until
someone opens it on either device; a system-health finding (`stall`,
`held-work`, a daemon stop) is in Settings > System Health. Write "and a
notification" into an Expected cell only when the gate names one, and only
for the iPhone: device notifications are off until the device's switch is
turned on, and nothing on the Mac listens (SKILL.md, Derive the Exit
Contract).

The tracker comment repeats this table with a Result column.

## Hand Over From `prod` (Before Preflight)

Sent before Preflight's first `prelaunch` (SKILL.md, Hand Over From
`prod`). `<prod-db>` is
`"$HOME/Library/Application Support/Freeside/daemon/freeside.db"`,
`<freesided>` is the installed one,
`"$HOME/Applications/Freeside.app/Contents/Resources/freesided"`, and
`<FreesideMac>` is
`"$HOME/Applications/Freeside.app/Contents/MacOS/FreesideMac"`.

**Delegated:** rows 1 to 3. Under a delegation you run them yourself,
taking the backup before row 2 when row 2 is needed, and send only row 4.

```markdown
**Hand the App authority over from `prod`.** The run's first check takes
the App authority, which an executing `prod` holds. Please do each and
reply with the output per line.

| # | Device | Action | Report back |
| --- | --- | --- | --- |
| 1 | Mac | Run `<freesided> execution status -db <prod-db>` | Its output. |
| 2 | Mac | Only if row 1 shows `"executes":true`: run `<freesided> execution pause -db <prod-db>` and let it finish; it waits for `prod`'s running work | Its whole output, stdout and stderr. Expected last line: `execution pause: released; prod runs without execution`. |
| 3 | Mac | Only if you ran row 2: run row 1's command again | Its output. Expected: `"executes":false`, `"pause":{"state":"released"}`. |
| 4 | Either | Anything that looks wrong | A screenshot. |
```

SKILL.md (Hand Over From `prod`) says which answers let the run go on.

## 1. Environment (Before Launch)

Sent after the fixture pass completes and before the real run's deputy
starts.

**Delegated:** rows 1 and 2, the `daemon status` read and the Mac client's
install with the `prod` installer (SKILL.md, The Environment Checkpoint).
Under a delegation you run them first, send rows 3 onward renumbered from
1, and open the message with one line that reports rows 1 and 2's
results. Row 3, the iPhone install, stays the operator's. When the run
drops row 2, there is no install to run or report; when only the
screenshot row is left, report row 1's result in your next message instead.

**Rows by device:** row 2 only when the contract names the Mac or a Mac
row's own condition holds (list 2, rows 5 and 6); rows 3 to 5 only when it
names the iPhone.

```markdown
**Environment check before launch.** Please do each and reply with the
result per line.

| # | Device | Action | Report back |
| --- | --- | --- | --- |
| 1 | Mac | Run `"$HOME/Applications/Freeside.app/Contents/MacOS/FreesideMac" daemon status` | Its output and exit status. Expected: exit 0, `health=reachable`. |
| 2 | Mac | Install the client built from `<sha>` | Done, and the build shown in About. |
| 3 | iPhone | Install the client built from `<sha>` | Done, and the build shown. |
| 4 | Mac | Turn off any VPN, or confirm the tailnet route to the iPhone (#1930) | Off, or the route confirmed. |
| 5 | iPhone | (after my step) Watch for a liveness-probe test notice | Arrived or not. |
| 6 | Either | Anything that looks wrong | A screenshot. |
```

Drop row 5 as well when no gate depends on the liveness probe. On a failed
row, the walkthrough says how to fix it (docs/production-walkthrough.md,
Prepare The Operator's Devices), and SKILL.md (The Environment Checkpoint)
says which failures change the run.

## 2. Pairing And Health (After Launch)

Sent once the deputy's readiness line is out. Never put the pairing code in
a shared log; send it only in this message.

**Rows by device:** row 1 only when the contract names the Mac, or row 5 or
6 is in the list; rows 2 and 7 only when it names the iPhone. Rows 5 and 6
each go by their own condition, whatever the contract names.

```markdown
**Pair and check health.** The run's daemon is at `<api_url>`.

| # | Device | Action | Report back |
| --- | --- | --- | --- |
| 1 | Mac | Pair with the code `<code>` (expires `<time>`) | Paired, or the error. |
| 2 | iPhone | Pair with the code `<code>`, or ask me for a fresh one | Paired, or the error. |
| 3 | iPhone | Turn this device's notifications on (Settings > Notifications), then follow the steps shown there: in the ntfy app, subscribe to the topic **Copy Topic** copies | On and subscribed. |
| 4 | iPhone | (after my step) Watch for the test notification I send once row 3 is done | Arrived or not. |
| 5 | Mac | Retained root only, when an item needs a client action: open Settings > System Health and resolve each open finding with the action its card offers | Each finding's title and the action taken. |
| 6 | Mac | Client-target mode only: in the composer, enter exactly `<source text>` and submit, once; if the result is lost, tell me rather than submitting again | Submitted, or what the client showed. |
| 7 | iPhone | (after my step) Sync, and open the run's task `<task title>` | It shows, and its current card. |
| 8 | Either | Anything that looks wrong | A screenshot. |
```

Drop rows 3 and 4 unless the contract names the iPhone and the gate table has
a row that expects a notification. A phone paired to a fresh root has a topic
it has never subscribed to, and the client shows **Copy Topic** only once the
switch is on, so without row 3 a test notification has nowhere to arrive. A
card's notification reaches the phone only for items opened after the switch
went on, so row 3 comes before the first card the run needs notified.

## 3. Specification Approval

Sent only when the specification gate is on, once the record shows the open
`spec_approval` item. With the gate off the specification is accepted by
policy and this list never goes out.

```markdown
**Approve the specification.** Task `<task title>`.

| # | Device | Action | Report back |
| --- | --- | --- | --- |
| 1 | <device the contract names> | Open the specification card | The actions it offers; a screenshot. |
| 2 | <device the contract names> | Approve it | Done. |
| 3 | Either | Anything that looks wrong | A screenshot. |
```

## 4. Pre-Merge Walkthrough And Merge

Sent once the record shows the run's `publication.outcome`. Every action
the contract needs before the merge goes here; the merge is last. Under the
human closure gate the pull request is a draft until the closure card is
decided, so the closure card's rows (1 and 2) come first and row 6 holds the
merge until the pull request leaves draft. Drop rows 1, 2, and 6 when the
closure gate is off or the source issue is not in the managed repository,
since no card opens then.

**Rows by device:** rows 3, 5, and 7 on the Mac, and rows 4 and 5 on the
iPhone, only when the contract names that device. Without row 7, you make the
stopped-daemon check from the record (SKILL.md, Walk Through on Both Clients).
Rows 1 and 2 follow the closure gate: when no clause names a device, they go
to the client the operator picked for the card (SKILL.md, Run the Deputy, step
4). A row 5 action taken on the forge, such as an external review, needs no
client, so it goes out whenever the contract lists it. Rows 6, 8, and 9 need
no client.

```markdown
**Walk through the ready pull request, then merge.** Task `<task title>`,
PR <link>.

| # | Device | Action | Report back |
| --- | --- | --- | --- |
| 1 | <device> | Open the source-issue closure card in the inbox (its statement starts "Merging head <head> into <base>") | Its statement and the actions it offers; a screenshot. |
| 2 | <device> | <Approve it, or the decision the contract names: Approve With Changes with the resolves flag off, or Decline> | Done. |
| 3 | Mac | Open the ready card | The actions it offers; a screenshot. |
| 4 | iPhone | Open the ready card | The actions it offers; a screenshot. |
| 5 | <device> | <each action the contract lists: a card action, an external review, a Stop check> | <what the card or forge shows after it> |
| 6 | Owner | (after my step) Hold the merge until I confirm the PR left draft with <`Closes #<number>`, or the reference the decision gives> | Nothing; I say when. |
| 7 | Mac | Look for the Stopped notice above the list, or an open daemon stop finding in Settings > System Health | Present or not. |
| 8 | Owner | Merge PR <link> | Merged. |
| 9 | Either | Anything that looks wrong | A screenshot. |
```

## 5. Post-Merge Alerts

Sent once the record shows the completion fact and the alerts are raised.
You have already read each item in the record; the operator reports only
what each device shows. Row 1 goes out only when the contract names the Mac
and row 2 only when it names the iPhone. With neither, don't send the list:
the record reads are the proof.

```markdown
**Check the raised alerts.** These were raised by command to test that
each reaches the clients and how it displays; decide nothing on them.

| # | Device | Action | Report back |
| --- | --- | --- | --- |
| 1 | Mac | Find the <alert> card (item `<id>`) in <Settings > System Health, or the inbox> | Where it shows and what the card says. |
| 2 | iPhone | Find the <alert> card (item `<id>`) in <Settings > System Health, or the inbox> | Where it shows and what the card says. |
| 3 | Either | Anything that looks wrong | A screenshot. |
```

Repeat rows 1 and 2 per raised alert. `stall` and `held-work` raise
system-health findings, which show in Settings > System Health;
`review-growth` raises a review card in the inbox. Add "notification seen
or not" to the iPhone row's report only when the gate table expects one.

## 6. A Seeded Pass (When A Row Needs A Device)

Sent only when a seeded-condition row's Expected cells name something a device
shows, and only after the rehearsal has completed and list 1 has passed. The
clients pair to the seeded pass's daemon, so send its pairing rows first (list
2, rows 1 and 2) when it isn't the daemon they are already paired to. Rows 2
and 3 go out only for a device the contract names. Row 1's approval is the
pass's own step, so when the contract names no device, the operator picks the
client that gives it and this list also carries that client's install row
(list 1, row 2 or 3) and pairing row. A row whose Expected cells say "record
only" needs no list.

```markdown
**Check the seeded <condition>.** This condition is seeded to test what
the daemon does once it holds. Task `<task title>`.

| # | Device | Action | Report back |
| --- | --- | --- | --- |
| 1 | <device the contract names> | Scenario pass only: approve the specification card, then keep the task open on each device named below | Approved. |
| 2 | Mac | Open the task | The state it shows; a screenshot. |
| 3 | iPhone | Open the task | The state it shows; a screenshot. |
| 4 | <device the contract names> | <the action the gate names, such as Retry With Another Agent on a held run> | <what the card or task shows after it> |
| 5 | Either | Anything that looks wrong | A screenshot. |
```

Drop row 1 on a deputy pass and row 4 when the gate names no action. On
the `quota-park` scenario the park lasts two minutes from the refusal, so
send this list before the approval: the operator's approval starts the
attempt the provider refuses, and rows 2 and 3 are read while the task is
parked. The park allocates the next attempt as a new run; `freesided
follow -run <that run> -until park-ended -timeout <duration>
-approved-recipe <digest>` waits for its
admission, which ends the park. On the refused run it holds at once.

## Hand Back To `prod` (Close Out)

Sent once the last deputy pass has ended and released its lease, and only
when the run paused `prod` or found it paused (SKILL.md, Close Out).
`<prod-db>` and `<freesided>` are as in Hand Over From `prod`.

**Delegated:** rows 1 and 2, when the run's own pause is what they lift.
Under a delegation you run them yourself, with the same checks, and send
only row 3; a pause the run found goes to the operator as this list, and a
`freesided rig recover` the checks call for stays the operator's.

```markdown
**Hand the App authority back to `prod`.** The run's last deputy has
ended. Please do each and reply with the output per line.

| # | Device | Action | Report back |
| --- | --- | --- | --- |
| 1 | Mac | Run `<freesided> execution resume -db <prod-db>` | Its whole output, stdout and stderr. |
| 2 | Mac | About a minute later, once `prod` has restarted, run `<freesided> execution status -db <prod-db>` | Its output. Expected: `"pause":null`, and `"executes":true` if `prod` executed before the run. |
| 3 | Either | Anything that looks wrong | A screenshot. |
```
