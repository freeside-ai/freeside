# Ready Records Lapse by Surface, Not by `freesided`

## Bottom Line

Chose to lapse an exit run's ready record one surface at a time (the image
and its recipe proof, the lineup probe, each `macos_host` command, and
`freesided macverify check`) over lapsing the whole record whenever the
`freesided` binary differs, because ordinary `daemon/` merges on `main`
lapsed the record before the owner could start the run (#3986). The owner
signs off on this relaxed gate in the PR's review; until then it is the
agent's proposal.

## The Old Rule and Its Cost

Until this change a ready record was current only while the run's build was
the record's or `scripts/runtime-diff.sh <record sha> <run sha>` exited 0,
which requires a byte-identical `freesided`. Almost every `daemon/` merge
changes that binary, so on an active `main` the record lapsed within hours,
and each lapse meant a full rehearsal: a project-image build of about 27
minutes plus every `macos_host` recipe command, most of which read nothing
the change touched.

## The Rule

`scripts/runtime-diff.sh --surfaces <sha> <run sha>` reads the diff and
says which surfaces it reaches; the exit-run skill (Prepare Without The
Owner, When it lapses) holds the rules:

- **Image and recipe proof:** lapses when the diff touches a curated list of
  builder, proof, provenance, and room-contract sources, the recipe, or a
  dependency manifest, or when the image inputs the template and machine
  file give the builder change.
- **Lineup probe:** lapses with the image, or when the lineup, the template,
  or the machine file changes. A probe-only lapse carries the `macos_host`
  results forward.
- **`macos_host` commands:** each lapses only when its own `paths` selector,
  or the recipe's `run_all_on`, matches a changed path, with the daemon's
  rule grammar. A `daemon/`-only change reruns `convergence run` and none
  of the `app` commands.
- **`macverify check`:** reruns on any build move; it is read-only and takes
  seconds.

Each surface's row names the SHA it was proven on, so a later check diffs
from that SHA and a rerun of one surface carries the others forward.

## Why It Is Safe

- **The fixture pass is unchanged.** It still carries to a newer build only
  when `runtime-diff.sh`'s default mode finds the same `freesided`, and it
  runs the whole pipeline on the run's build. The ready record screens the
  real project's configuration; it never stood in for that pass.
- **Onboarding proves the run's image again.** Preflight's onboarding builds
  and proves the image at the run's tip, so an image change the list misses
  costs an owner turn, never a wrong run.

## Boundaries

- **The image list is curated, not complete.** The builder links packages
  outside it (`domain`, `ward`, `gitrun`, `buildproxy`, `publish`), and a
  change there can change the image without lapsing the record. The list
  matches #3985's.
- **Selectors apply to this repository only.** A `macos_host` command of
  another project runs that project's tree, which a Freeside build move
  doesn't change, so a build move lapses none of them.
- **The grammar is copied, not shared.** The script reads the recipe at the
  run's SHA, so a selector change applies at once, but a change to the
  matching rules in `daemon/internal/verify/applicability.go` must be copied
  by hand. The script lowercases ASCII as a stand-in for the daemon's case
  folding, which only adds reruns.

## Rejected

- **Comparing `freeside-project-image` builds** the way the default mode
  compares `freesided`. The builder links the store, whose embedded
  migrations change on most daemon commits, so it would lapse nearly as
  often as the old rule.
- **Keeping the whole-record lapse and only speeding up the rebuild.** That
  is #3985's image reuse, which this rule complements: with it, a probe-only
  rerun needs no rebuild.

Revisit when the image surface misses a change that onboarding then
refuses, when `Skips` or `parsePathRules` in
`daemon/internal/verify/applicability.go` changes meaning, or when
`builder_flags` in `scripts/exit-root.sh` reads another machine-file key.
