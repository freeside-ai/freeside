# Probe Another Run's Directory in the Cordon's Suite

## Bottom Line

The cordoned class's conformance suite now proves plan §5.7's fifth
denial: a launch can't read or write another run's checkout, CLI
configuration, or control directory (#4418). Both the full pass and the
pre-job probe stage a second run directory in the runs root, put one file
in its `worktree/`, `config/`, and `ctl/`, and run the probe's existing
`read` and `create` checks against them. A host's class proof now fails
when a cordoned launch can reach another run's directory, which revision
150's review floor rests on. The rule file didn't change: the denial
already held, and nothing proved it.

## Decisions

- **One staged directory for both cases.** Chose one stand-in run over
  one for a run of the same task and one for a run of another task,
  because `layoutFor` builds every path from the runs root and the run ID
  alone. No path and no rule names a task, so the two cases differ only
  in a run ID, and a second directory would prove the same rule twice. If
  a run's path or a rule ever names its task, the suite needs a second
  stand-in.
- **A write is probed as a create.** Chose the probe's `create` check over
  a new check that appends to the stand-in files, because every other
  protected write in the suite is probed as a create, the content rule
  denies `file-write*` under the whole protected root, and the contract
  forbids a new check kind. Refute-first confirmed appends, truncation,
  and unlinks are refused too.
- **The stand-in's ID keeps the probe's prefix.** It is
  `conformance-<nonce>-other`. `Backend.Leftovers` counts a run directory
  with no end record and no claim as a run that may be alive, and skips
  only IDs with that prefix. A row in `TestLeftoversNamesEveryRunThatMayBeAlive`
  fails if the stand-in loses it. A pass that crashes leaves the
  stand-in behind, as it leaves its probe launch; nothing sweeps either.
- **Cleanup removes only what it created.** The suite registers the
  stand-in's removal only after its own `os.Mkdir` of the run directory
  succeeds, so a pre-existing directory of that name is never removed.

## Refute-First Findings

Run from a shell under the rendered cordoned rule file, with `RUN_ROOT`
set to a sibling launch in the same runs root, against a staged stand-in:

- **Disproved:** reading the other run's file through a symlink in the
  launch's own directory (the symlink is created; the read is refused),
  a hard link (refused), a path without the `/private` prefix, and a `..`
  path through the launch's own directory.
- **Disproved:** listing the other run's `worktree/`, `config/`, and
  `ctl/`; appending to, truncating, unlinking, copying, or cloning its
  file; creating a directory or a symlink in it; and renaming the other
  run's directory, its `run/`, or its `worktree/`.
- **Allowed by an explicit decision:** `stat` of the other run's file
  succeeds. The rule file leaves metadata under a protected root
  readable, and the contract scopes the denial to content.
- **Checked:** only `Backend.Leftovers` and the Simulator record scan
  list a runs root; every other reader takes a run ID it was handed, so
  the stand-in is visible to no other scan.

## Revisit When

A run's paths or the rule file start to name a task, or a scan other than
`Backend.Leftovers` starts listing the runs root.
