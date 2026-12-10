# Name an Installed Daemon's Build by Its Last Daemon Commit

Chose to stamp an installed `freesided` with `-X main.version=<commit>`, where `<commit>` is the last commit that changed `daemon/` (`git log -1 --format=%H HEAD -- daemon`), plus `-dirty` when `daemon/` has uncommitted changes, over stamping the checkout's `HEAD`. The installer records the name in the app's `Info.plist` as `FreesideDaemonBuild` (#4488).

Before this, the installer built with `-trimpath -buildvcs=false` and no stamp, so every installed daemon reported the module version `(devel)`. A cordon host's hello compares the daemon's and the launcher's build names, so a launcher built from any other commit matched an installed `prod`, and the plan's rule that a host on another build takes no new launch (#3112, `docs/plan.md` §5.7 Execution Hosts) could not hold for installed builds.

## Why Not `HEAD`

The daemon module is all of `daemon/`: no `replace`, and every `go:embed` lies inside it. Two commits with the same `daemon/` tree therefore build the same bytes. A `HEAD` stamp would change the bytes on every commit, so:

- every app-only install would see a new `FreesideDaemonDigest`, drain and restart `prod`, and never take the installer's unchanged-daemon path;
- every launcher would turn `other_build` after each `prod` update, even when the daemon didn't change.

The last-daemon-commit name changes exactly when the daemon's sources change, so the digest and the name move together. A same-commit build stays reproducible: two builds with one name gave the same sha256, and a different name gave a different one.

## Accepted Costs

- **A revert renames identical sources.** Restoring an older `daemon/` tree under a newer commit gives the same bytes a new name, costing one drain and one launcher update.
- **A shallow checkout names the boundary.** `git log -1 -- daemon` in a shallow clone can return the shallow boundary commit. The name then differs from a full clone's, and the launcher refuses with `other_build`; it fails closed. The installer assumes a full checkout.
- **Two dirty builds share a name.** Builds with different uncommitted `daemon/` changes at one commit both say `<commit>-dirty`, so the hello can't tell them apart. Preflight's `daemon_build` check already treats `-dirty` as no immutable identity, so such a build isn't one to run on an unattended host.
- **Fleet must copy the command.** bennelsonweiss/fleet#125 builds launchers with the installer's command, so it reads `FreesideDaemonBuild` from `prod`'s `Info.plist` and passes it as `-X main.version`, or its digest check refuses every launcher install.

Revisit when the daemon module gains a source outside `daemon/`, such as a `replace` to `../api`: the last-daemon-commit name would then miss changes that alter the bytes.
