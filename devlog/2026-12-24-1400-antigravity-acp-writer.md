# Antigravity Writer Over ACP

This unit (#3959) adds the launch, policy, admission, and proof behind the
contracts in `2026-12-19-2032-antigravity-writer-contracts.md`. It consumes the
`writer` approval, the ACP prompt delivery, `runnerio.ACPWriterLaunch`, and
`CheckACPWriterEnd` as merged. No live call was made.

## Containment

**Chose to move repository configuration out of the checkout and export through
a view over deleting it, or putting it back after the run.** An export is the
whole tree, so a deleted `AGENTS.md` would import as a deletion. Putting files
back writes into a tree the agent controlled, where it may have left a link or a
directory at that name, and a crash halfway leaves neither state. The view reads
withheld entries from their own directory and never writes, so a retry starts
from the same two trees.

**Chose to refuse an export with configuration in the worktree over dropping
it.** Dropping it would hide that a run tried to steer a later one.

**Chose the relay's policy and the export's check as the guards against
configuration made during a turn, with the kernel rules as a third.** The policy
refuses the edit and allows no command, and an export refuses a tree that holds
configuration. The rules deny writing the configuration names, but they match
paths: a process can fill a directory elsewhere and move it in. They also don't
cover a path that only a registry or a link names, because they are fixed before
the checkout is read.

**Chose to withhold what configuration links to over refusing links.**
`AGENTS.md` is often a link to another file, and an edit of that file edits the
instructions. Links are followed inside the checkout, and a named path that
doesn't exist is recorded, so the run can't create it. A link to the whole
checkout, to `.git`, or in a loop refuses the launch.

**Chose to keep live use closed until one measurement is recorded.** Hermetic
tests can't show whether the real CLI rereads configuration during a turn, or
whether it writes files without asking. `MidRunMeasurement` holds the build, the
time, and the result. The list is empty, so the start proof doesn't run and
admission finds no passing row. An opt-in test takes the measurement; it needs
the owner's approval for that run and **has not been run**.

## Permission Policy

**Chose an edit whose diff must reproduce the file over trusting its path.** The
relay reads the file on disk, applies the one diff, and compares the result with
the whole text the call carries. An edit that names one file and changes another,
or shows one change and makes another, is refused. A completed edit must be one
the relay allowed, with the same file and text.

**Chose to allow only reads and whole-file edits over commands with a list.** No
command's effect can be judged from its text. The cost is real: this writer
can't list a directory, search, or run a test. Verification runs after import as
for any candidate.

**Chose to fail the run on one refused call over letting it continue.** The CLI
ends its turn normally after a refusal, so a later success would hide it.

**Chose to pass the protected paths to the launch.** The importer refuses them
anyway. Refusing the edit when it is asked ends the run with the reason, and the
prompt names the paths so a run can avoid them.

## Evidence and Usage

**Chose to carry the evidence on a refusal over returning the error alone.** A
signed-out or refused run still spent tokens and still says something about the
sign-in. Readers accept it only when it names the exact launch they expected.

**Chose one usage source per path.** An accepted export reads the kept
transcript; every other end reads the evidence's turns. Reading both would count
a prompt twice.

**Chose to list the writer's scope and result as handover formats over bumping
the request's version.** #5028 merged first and keeps a running writer across an
update when the new build reads every listed record. A build from before this
unit lists neither, so a rollback to one waits for running launches instead of
handing it a run it can't export. The export reads its launch from the result,
not from `request.json`, which a later build may write differently.

**Accepted: the credential screens match raw bytes, as for every transcript.** A
token split across reads or scan chunks is caught. One the CLI streams in two
messages isn't, since JSON sits between the halves. The rules keep the sign-in
from everything the CLI starts, and the transcript is never published.

## Rejected

- **A continuation or steering inbox for the writer.** The unit adds no
  steering, and a superseded turn makes the result harder to prove.
- **Counting the review's passing row for the writer.** It proves a launch that
  can't edit.
- **Running the writer's proof on `proof_launch` alone.** It edits a checkout on
  the owner's plan, so it needs `writer` too.

## Refute-First Findings

- **Confirmed and fixed: a launch still preparing on an extra host read as never
  started.** The host answered "no" between receiving a launch and claiming it,
  so a cancel could end the attempt and release the sign-in's home, and the
  launch could then start. The host now refuses to answer in that window, for
  every kind of launch, and a cancel that lands there is retried until it
  reaches the run.
- **Confirmed and fixed: an export refused after a proven run lost its usage.**
  The refusal now keeps the launch's evidence, on the first attempt and in
  recovery.
- **Confirmed and fixed: a run could write configuration under another name.** A
  registered path missing from the checkout could be created, and the target of
  a linked `.agents` or `AGENTS.md` could be edited.
- **Confirmed and fixed: a completed edit could name another file.** The relay
  compared its text with the approved edit's and not its path.
- **Confirmed and fixed: an attached `AGENTS.md` broke every export.** It was
  staged under its own name, so the CLI could have loaded it too. Input files
  with an instruction file's name now get a `.txt` suffix, and two inputs never
  share a staged name.
- **Confirmed and fixed: a recovered writer kept its home held.** Only a live
  pipeline's end and the daemon's start released finished runs, so a run
  recovered by its attempt held the sign-in's home until the next restart, and a
  signed-out one blocked the sign-in it needed. Recovery and cancellation now
  release what they end, for every cordoned run, and a release that fails is
  retried with the next one.
- **Confirmed and fixed: a completed edit's own diff was never read.** An update
  whose diff showed another file or text still passed.
- **Confirmed and fixed: an empty measurement counted as containment.** The
  result is now a named value, and an unset one proves nothing.
- **Allowed: a request refused outside any turn marks no turn.** It gets no
  permission, and a call reported completed outside a turn fails the relay.
- **Allowed: a checkout the launch can't prepare ends the attempt lost.** Every
  cordoned writer's failure after its claim does; the reason is in the log.
- **Allowed: a supervisor that dies between writing its result and its end
  record.** The run ends lost, so its usage and a signed-out answer are dropped.
  Nothing is released, and the next run finds the sign-out again.
- **Allowed: a prompt answered signed-out now ends a read-only session as signed
  out.** It read as a failed turn before. Nothing routes to that session yet.
- **Allowed: a process can move a prepared directory over the kernel rules.** It
  needs a command, which the relay refuses, and the export refuses the result.

Revisit when `agy acp` gives commands an effect the relay can check, when the
pinned build changes (each build needs its own measurement), or when a repository
needs a writer that can search.
