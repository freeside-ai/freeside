# Build Swift Outside a Cordoned Run's Worktree

Issue #4885. The owner decided that the import limit and its checks stay as
they are and that the app's build workflow moves instead.

## Decision

Chose to have the app's checked-out scripts pass SwiftPM a scratch path in
the cordoned run's own `run/tmp` over changing what the importer counts,
because ignored files keep counting toward an import's total size on purpose.
`2026-11-17-1015-ignored-hydration-output.md` set the general rule: an ignored
addition never reaches the candidate, but its bytes still count, since the
total bounds what the daemon handles and not what it commits. The importer
applies that limit before it filters ignored additions
(`daemon/internal/importer/importer.go`). The rule works for hydration
output, which is small. It doesn't cover Swift builds: four selected renders
on a clean checkout left 1,626,643,733 bytes in `app/.build` against a limit
of 1,073,741,824, with no tracked change, and validation refused the handoff.

So Swift needs a second rule: in a cordoned run, its build products go beside
the worktree, where the export never looks. Each package gets its own scratch
(`swift-app` and `swift-comment-tools`), and each run has its own `tmp`, so
concurrent runs never share one.

## Placement Comes From the Path, the Sandbox Switch Doesn't

`app/scripts/swift-scratch.sh` recognizes a cordoned run by its layout,
`cordon-runs/<run id>/run/worktree`. A wrong match only moves build products,
so a path is enough evidence for that. SwiftPM's own sandbox also can't start
inside the cordon's (`sandbox_apply: Operation not permitted`), but turning a
sandbox off because of a directory name would let a checkout in a
similarly named directory lose it. That stays with `APP_MACVERIFY`, which the
render, recording, ephemeral, and CommentTools commands now honor as the
other steps already did.

## Rejected

- Raising the limit, or not counting ignored files: either weakens the bound
  on what the daemon reads from an agent's tree.
- Having the daemon pass the path to the launch: it needs a launch-contract
  change, and the layout already tells a script where its `tmp` is.
- Deleting `app/.build` before handoff: it destroys a build the next command
  reuses, and the script can't know the directory is its own.
- Falling back to `app/.build` or a shared directory when `run/tmp` isn't
  usable: the first fails hours later at import, and the second lets runs
  overwrite each other. The scripts stop before Swift runs instead.

## Limits

`check-screenshot-determinism.sh` and any `swift` command typed without
`--scratch-path` still build in the checkout and still count. The ephemeral
client suite builds in the scratch but can't pass in a cordoned run, whose
rules deny its daemon's pairing socket directory (#3832).

Revisit when the cordon's run layout changes, when a launch tells its agent
where build output belongs, or when another toolchain's routine output nears
the limit.
