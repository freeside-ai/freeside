# A Cordoned Launch Gets Ward's Instruction Bundle as a File

A cordoned writer used to get only the operator's host instruction, as the
value of `--append-system-prompt`, capped at 256 KiB. It now gets the bundle
a warded writer gets, the repository's `CLAUDE.md` files and the host
instruction, in a file it can read and can't change. Issue #3588, tracker
#3462. The choices follow the plan comment on #3588 unless a line says
otherwise; departures are the agent's implementation decisions.

## Chose One Composer Over a Second One in the Cordon

`ward.ComposeClaudeInstructions` is the ward's own composer, exported over
the core `composeClaudeInstructions` already used. The cordon calls it, so
the two rooms can't drift: the same base and host instruction give the same
bytes, and a test compares them. A warded launch's bytes and goldens don't
change.

Rejected: a composer in `internal/cordon`. Two copies of the bundle's
format, limits, and import rules would have to be kept equal by a test
alone.

Departure: the exported function returns only the bytes. The plan had it
return the journal's digest record as well; nothing in the cordon records
bundle digests (a non-goal), so the record stays ward's.

## Chose to Compose on the Launching Host, From the Seeded Worktree

The daemon holds no base tree for a cordoned start. The cordon seeds its
own worktree, and a named host receives the base as a stream. `Launch`
composes from that worktree right after seeding and before the canary or
any other process of the run starts, so the tree holds exactly the base
and nothing the run wrote. A named host's launcher composes, from the host
instruction its launch frame now carries.

Rejected: composing in the daemon and sending the bundle. It needs a
second fetch of the base on the daemon's host, and a second place that has
to agree with the seed about what the base is.

The stage driver holds the provider's returned instruction to the durable
intent's, as it does the prompt and base. The cordon validates it again
(vendor, delivery, and body digest), because a frame from a daemon is a
deserialized value.

## Chose a Read-Only Directory Beside `run/` Over a File Under It

The file is `<RunsRoot>/<RunID>/given/CLAUDE.md`. Everything under `run/`
is writable by the run, so a file there could be replaced before the CLI
reads it or between turns. `RunsRoot` must sit in a protected root, whose
rule denies reads and writes; one new rule reopens `given/` for reading
only (`GIVEN_ROOT`). A test runs probes under a real launch's rules: the
read passes, and overwrite, creating a sibling, rename out, rename over,
renaming the directory, a hard link, a mode change, and removal are
refused. Widening the new rule to allow writes makes that test fail.

Rejected:

- **A read-only file mode under `run/`.** The run owns the directory and
  could rename a new file over it.
- **Keeping the text in an argument.** It caps the size, puts the text in
  the process list, and can't carry the repository's files past the
  argument limit.

Departure: the cordon refuses a request whose arguments set
`--system-prompt` or `--system-prompt-file`, as well as the two append
flags the contract names. Either would replace the instructions the cordon
vouches for. The provider emits none of them.

## Known Limits

- **A base the composer refuses ends the run lost, not refused.** The
  composer refuses a symbolic link at a `CLAUDE.md`, an import cycle, and
  a bundle over 1 MiB. In `Launch` that happens after the run directory is
  claimed, so the attempt ends lost with no reason on a card, as a seed
  failure does. A repository whose `CLAUDE.md` is a symbolic link (to
  `AGENTS.md`, say) could run cordoned before this change, without its
  instructions, and now can't. Ward already refuses a base with any
  symbolic link, so such a repository never ran warded. Follow-up: #4432.
- **The byte match holds for trees ward can seed.** Ward's snapshot
  refuses a symbolic link anywhere in the base and leaves out `.DS_Store`
  and `._*` files; the cordon's worktree keeps them. Only an `@` import of
  such a file could make the bundles differ, and ward would refuse or miss
  that file.
- **The rule change resets each host's class proof.** The rule bytes feed
  the configuration digest, so a recorded proof stops matching until the
  full conformance pass at the daemon's next start, which already runs at
  every start.

## Refute-First Record

Each claim below was tried against the change before it was committed.

- **The run can replace or add to its instructions.** Disproved: the
  probes above, under a real launch's rules on macOS 27.2.1. Mutating the
  rule to allow writes fails seven of the ten probes.
- **The new rule opens something it shouldn't.** Disproved by reading the
  rendered rules: `GIVEN_ROOT` is this launch's `given/` alone, another
  run's stays under the protected root's denial, and the rule grants no
  write operation. `ctl/` and `export/` are untouched.
- **An `@` import reads a file outside the worktree.** Disproved: the
  composer reads through `os.Root` on the worktree, as it does in the
  ward, and ward's import tests cover the escape cases.
- **Something writes the worktree between the seed and composition.**
  Disproved: no process of the run exists until after the file is
  written, and other runs' rules confine their writes to their own
  `run/`.
- **A launch reaches the CLI with no instruction file, or with the
  caller's.** Disproved: a failed composition returns before the
  supervisor starts (test: no process, no file), and `validate` refuses
  the four system-prompt flags in both spellings.
- **The Simulator section follows the request's class, which could
  differ from the backend's.** Disproved: `classRefusal` admits only the
  backend's own class.
- **A host instruction near the 1 MiB limit doesn't fit the launch
  frame.** Disproved: the frame limit is 12 MiB.
- **A daemon and a launcher of different builds disagree about the
  frame's new field.** Disproved: the hello refuses a launcher of another
  build before any launch frame is sent.
- **Recovery or release chokes on the new directory.** Disproved: nothing
  enumerates a launch directory's parts; release removes the whole
  directory.
- **A repository with a symbolic-link `CLAUDE.md` loses cordoned runs.**
  Confirmed, and allowed by the plan's decision to match the ward's
  composer exactly; recorded under Known Limits.

Revisit when #3593 adds operator input files: if it also needs a read-only
directory, the two should share `given/` and its one rule.
