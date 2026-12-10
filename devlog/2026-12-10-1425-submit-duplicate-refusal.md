# Refuse an Unfinished Duplicate Submission on Request

#4497 lets a `submit_task` command set `refuse_unfinished_duplicate`, so a
caller such as #4498's submission skill learns from the answer alone that
an issue is already active in `prod`. Plan revision 154 (§5.12) asked for
the refusal and left three things open: the flag, when two sources are the
same, and the shape of the refusal. The issue contract settled them; this
note records each choice and what it rejected. Context for the wider
design is in `devlog/2026-12-10-1149-external-harness-submission.md`.

## Decisions

- **An opt-in flag, over a new default.** A fresh `command_id` still means
  new work unless the command asks. The app and every saved command keep
  their behavior, and the flag is tagged `omitempty` in the request the
  daemon fingerprints, so a command without it keeps the digest it had
  before. Setting the flag is part of the fingerprint: a saved
  `command_id` reused with the flag changed is refused as a changed
  request, and a pre-digest record refuses a retry that sets it.
- **Byte identity, over matching the GitHub issue a source names.** Two
  sources are the same when their text is byte-for-byte identical, which
  is the rule `freesided submit` already applies by comparing the source
  artifact, whose id derives from the source's digest. Matching on the
  issue URL would need the daemon to parse sources, and two texts that
  name the same issue can still ask for different work. The cost is that
  a trailing newline makes two sources different, so #4498's client must
  send one canonical text per issue.
- **A new `CommandRejection` arm, with the level raised and the floor
  kept.** The refusal is `UnfinishedDuplicateRejection` (`reason`,
  `task_id`, `message`) on HTTP 409, over reusing a 400 `Error` body that
  a client would have to parse for the task id. A new arm in a response
  union is a breaking change by `api/README.md`, so `x-compatibility-level`
  rose from 2 to 3. The floor stays at 0, because only a command that sets
  the new flag can get the new arm, and an older app never sets it. The arm
  sits before `RoutingPolicyRejection`, which decodes on `message` alone
  and would otherwise swallow the new body.
- **The check runs inside the accepting transaction, after replay.** A
  `command_id` the daemon already accepted returns its original result
  before the check runs, even while its own task is unfinished. The store
  runs one write transaction at a time, so of two concurrent flagged
  commands, one is accepted and the other is refused naming the first
  one's task (Sync Test 17).
- **A second copy of the rule, over sharing the CLI's.** The engine has its
  own small helper instead of reusing `refuseUnfinishedDuplicate` in
  `daemon/cmd/freesided/submit.go`, which also decides whether a duplicate
  is replaceable for `--replace`, and a `cmd/` package can't be imported.
  Both read "unfinished" from `Task.DisplayLifecycle(nil)` and "same
  source" from the source artifact id, so the two paths agree while those
  stay their only inputs.

## Refute-First Findings

Recorded per `docs/agent-workflow.md` §refute-first.

- **Replay ahead of the check:** confirmed by the engine test that replays
  an accepted flagged command while its task is unfinished.
- **Concurrency:** confirmed by the engine test that runs two flagged
  commands at once and gets one task and one refusal naming it.
- **A refusal leaves no record:** confirmed by the engine test that finds
  no task, submission, or extra task after the refusal; the source blob,
  written before the transaction as for any other refusal, stays.
- **Removing the check fails the tests:** confirmed by disabling it and
  watching both new engine tests fail.
- **Finished and stopped tasks are not exercised:** allowed. The engine
  test reaches abandoned only; the other two ends come from the same
  `DisplayLifecycle` call, which the domain tests cover.
- **The check runs before the project's policy lookup:** allowed. A
  flagged duplicate in a project whose policy was removed gets 409 rather
  than 404; reaching it needs an unfinished task in an unconfigured
  project, and either answer writes nothing.

## Revisit When

- A task count makes `ListTasks` inside the write transaction slow; a
  project-and-source lookup in the store would replace the scan.
- Either intake path changes what counts as unfinished or as the same
  source; the other copy has to change with it.
