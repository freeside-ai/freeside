# Let External Harnesses Submit Through a Scoped Device

On 2026-12-10 the owner decided that agents in external harnesses (Claude
Code, Codex, Antigravity, and the like) submit tasks to `prod` through a
new `submit_only` Signet device and a skill kept in this repository's
top-level `skills/` directory. Plan revision 154 states the commitments;
tracker #4499 carries the work (#4496, #4497, then #4498). This note
records each choice and what it rejected. The reasons come from #4499's
Notes and the units' contracts; where neither gives one, this note says so.

## Decisions

- **A scoped Signet device, over SSH or a local-only CLI.** The owner's
  sessions move between the Mac Studio and the Mac mini, so a path that
  works only on the daemon host (#4494's `freesided submit -issue`) would
  fail whenever a session landed on the other machine. SSH from each
  machine would work everywhere but puts a full login key for the daemon
  host on an extra host, which the plan's execution-host trust rules avoid.
  A device scoped to submission works the same from every paired machine,
  over loopback on the daemon host and over Tailscale elsewhere, and needs
  no Go client: the skill carries a small Python HTTP client. #4494 closed
  as superseded.
- **`skills/` in this repository, over `free-skills`.** Keeping the skill
  here leaves `freeasinbird/free-skills` product-agnostic, while the skill
  still installs the way those do (`npx skills add` and
  `scripts/link-skills.sh`). `.claude/skills/` and `.agents/skills/` keep
  the skills used to develop Freeside; `skills/` holds only skills people
  install into another harness.
- **CC BY-SA 4.0 for `skills/`, over the repository's AGPL grant.**
  `LICENSING-PHILOSOPHY.md` classes agent skills as knowledge artifacts,
  and `free-skills` is CC BY-SA 4.0 throughout. The grant covers the whole
  directory, bundled scripts included, so a copied skill carries one
  license. ADR 0001 gains a dated amendment rather than a new ADR, because
  its Decision stands for everything else.
- **Opt-in duplicate refusal, over refusing by default.** A default
  refusal would change what the app's New Task flow and Sync Test 17 rely
  on: a fresh `command_id` always means new work. An opt-in flag lets the
  skill report "already active" with the existing task without changing
  any current client. `freesided submit` keeps its own default refusal.
- **Task lines on a `submit_only` submission, over refusing them.** #4498's
  client forwards `--task-line`. The device is the operator's own, minted
  on the daemon host, and a task line only picks among selections the
  operator already admitted, so admission refuses the same lines it would
  from any device. It does widen the residual: §5.4 keeps intake from
  issue or repository content from setting a line because a line chooses
  which credential runs, and a process holding the token may be steered by
  such content. Plan revision 154 names that in §5.4 and §14. The record
  gives no further reason for the choice.
- **The accepted residual.** Any process that can read a `submit_only`
  token can submit tasks as that device: the owner's own unconfined agent
  sessions on a paired machine, code a cordoned run plants for those
  sessions to run later (a shell startup file, for example), an uncordoned run on an extra host whose
  run account holds the token, and on Linux any process running as the
  user, since the token sits in a `0600` file there. The owner accepts it
  because the device can't decide a card, stop a task, read a transcript,
  revoke a device, or receive a notification, a submitted task still runs
  under the project's gates, and merging still needs a person. A refused
  duplicate names the unfinished task's id whichever device submitted it;
  that discloses an id and nothing in the task. On a Mac
  the token lives only in the login keychain, which the cordon already
  denies a cordoned run, so this revision adds no cordon rule.

## Rejected Options

- **SSH to the daemon host** from each machine, for the login-key reason
  above.
- **A local-only `freesided submit` path** (#4494), because it fails off
  the daemon host.
- **The skill in `free-skills`**, because it would tie that collection to
  Freeside.
- **`skills/` under AGPL**, because the philosophy puts skills under
  CC BY-SA 4.0.
- **Duplicate refusal by default**, because it changes existing clients and
  test 17.
- **No task lines from a `submit_only` device**, which would narrow the
  residual but drop #4498's `--task-line`.

## Choices Left to the Units

- The enum's other members, the compatibility level, and the migration that
  gives existing devices `operator` (#4496).
- When two sources count as the same for duplicate refusal (#4497).
- A `submit_task` from a `submit_only` device that names an attachment is
  refused (revision 154); #4496 builds that refusal with the scope.
- The scope recheck covers replay. At `f404c9b73`, a `submit_task` replay
  returns before the active-device gate (`signet/task_submission.go`), so
  #4496 places its scope check ahead of that lookup and refuses an empty
  command kind, which today dispatches as a decision.
- The plan forbids the token in an argument. A stdlib client that writes
  the keychain with `security add-generic-password -w <token>` would break
  that, so #4498 uses the form that reads the token from input.
- The daemon's warning that an open card has no paired device to reach
  counts any active device today. A `submit_only` device can't see a card,
  so #4496 counts only operator devices there.
- A login keychain is often locked in a headless or SSH-only session, such
  as `agent` on the Mac mini. The plan allows no file fallback on a Mac, so
  #4498 reports a locked keychain rather than writing the token elsewhere.
  This is unverified.

Revisit when a `submit_only` token is found in a place the storage rule
forbids, or when a second kind of scoped device is proposed.
