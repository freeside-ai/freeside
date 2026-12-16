# The Cordon Runs A Retained Copy Of The Approved Claude Build

Work unit: #4830. Tier A: the change decides which Claude binary a
cordoned launch executes, adds a sandbox grant, and deletes the staging
and damaged copies its repair makes.

## Decision

The installed daemon (`cordon.NewDaemonConfig`) no longer runs the
pinned Claude CLI from its vendor's path. Every pin check verifies a copy
of the approved bytes under the daemon's state directory, at
`cordon-tools/<SHA-256>/claude`, and launches, approval probes, reviews,
and checks run that copy. A missing or damaged copy is repaired only
from bytes that hash to the pin, first from the configured `agent_cli`
and then from `~/.local/bin/claude`. This is #4813's Codex design
applied to Claude, and the two now share one repair path. A vendor
update that removes the approved build no longer withdraws the cordon's
proof; with no approved bytes anywhere, #4731's failed proof still holds
the work and the driver keeps running.

Chose a retained copy over re-resolving the vendor link at each check
because a link that moved to a new build points at bytes nobody approved,
and over keeping the vendor's file alive (a hard link or an open
descriptor) because the vendor's updater owns that tree and a launch
needs a path, not a descriptor.

The configured `agent_cli` stays the source in settings and in the
running pins `refresh-cordon` compares, so no settings or status shape
changed. The configuration digest covers the retained path, so the first
start on this build proves the cordon again, and a new digest gets its
own copy and its own proof. Losing the source leaves the digest, and the
recorded proof, unchanged. The host launcher keeps the strict
`cordon.NewConfig` and runs the vendor path.

## Bundled Builds Keep Three Files

Native Claude 2.1.347 and later ship as a signed app bundle
(`.../claude.app/Contents/MacOS/claude`). A lone copy of that executable
fails `codesign` with "invalid Info.plist", and macOS kills it at exec
(exit 137), which the live approval probe showed. The copy therefore
keeps the bundle's shape, `cordon-tools/<SHA-256>/claude.app/`, with
three files: `Contents/MacOS/claude` (the pinned digest),
`Contents/Info.plist`, and `Contents/_CodeSignature/CodeResources`. The
code directory's special slots bind those two companions to the
executable; the bundle's other file, `Contents/CodeResources`, is not
bound and is left out. Every check of a bundled copy, and every repair
before it publishes, runs the vendor signature check (`codesign
--verify --strict` against Anthropic's Developer ID requirement) on the
executable, which verifies the bundle around it in about a quarter
second. A repair stages the bundle in a private directory beside the
target, verifies it, and renames it into place.

A copy already retained for the digest decides the layout, so a link
repointed later, by the owner or by a run that can write `~/.local`, can't
abandon a healthy copy. Without one, the configured source, resolved
through links, decides, so `agent_cli` set to `~/.local/bin/claude`
retains a bundle when the link leads to one. A repair refuses a source
whose layout differs from the retained one.

Rejected options:

- **Copying the whole vendor bundle.** It works but keeps an unbound
  file and widens what the copy carries for no gain; three files verify
  and run.
- **Granting the launch the bundle directory.** The live probe answered
  its SessionStart hook under a grant of the executable alone, so the
  sandbox grants that literal (read, data, and metadata, which lookup by
  name needs under a `.freeside` state directory) and nothing beside it.

## Refutation

- **A linked `agent_cli` to a bundle.** The fresh-context review found
  that deciding the layout from the unresolved path retained a lone copy
  for the documented `~/.local/bin/claude` setting, which a bundle can't
  satisfy, so the proof would always fail. Confirmed and fixed: the layout
  follows the resolved source. The second round found that a source
  resolved at start could still override a healthy retained bundle;
  confirmed and fixed by letting the retained copy decide first. A test
  covers the link, the link dangling, and the link moved to a lone build.
- **A transient `codesign` failure.** Allowed: a failed signature check
  at a launch withdraws the proof, as a failed hash did. The check is
  local, and failing closed is the gate's purpose.
- **Unapproved bytes published by a repair.** Disproved by checks: the
  digest is computed over the bytes written, the signature is checked on
  the staged bundle before the rename, and tests refuse a damaged copy
  whose sources hold other bytes or another bundle, leaving the damaged
  copy and no staging behind.
- **Deletion reach.** Repair deletes only its own `MkdirTemp` staging
  directory, after it checked that every directory from the target up to
  `cordon-tools` is a real directory; the damaged bundle it replaces is
  moved into that staging directory first. A run can't write the state
  directory, which is a protected root.
- **Concurrent checks.** Repairs take one lock and check again under it,
  and a run keeps executing the copy it started even when a repair moves
  that copy aside.
- **Sandbox reach.** A Seatbelt test runs the copy by name under the
  rendered rules for both state layouts and the bundle, and shows the
  launch can't read a neighbor (the bundle's `Info.plist` included), list
  the directory, or write the copy.

Retained copies are never removed (about 310 MB a Claude
build), and a crash mid-repair leaves its staging directory behind.
Follow-up: #4838. Claude model discovery still runs the vendor path,
which the plan left unchanged: #4841.

Revisit when Anthropic changes the bundle's signed layout, or when a
launch needs more of the bundle than its executable.
