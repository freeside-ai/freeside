# Optional Signed Distribution Before APNs

Scope: #4859, plan revision 173. The owner set the policy in that issue and in
the 2026-12-10 decisions on tracker #3113. The owner accepts the plan wording by
merging its pull request.

## What Changed

Revision 26 deferred the paid Apple Developer Program to Phase 2's APNs
(`2026-08-01-1643-1b-wave-plan.md`). Its premise was that nothing earlier needed
membership: client correctness doesn't depend on push, and a free personal team
signs a local build well enough. That still holds for an operator who builds
from source.

The owner now wants a one-click update, and an update someone else built needs
Developer ID signing and notarization. Only the publisher needs membership for
that. The old rule treated the publisher and the operator as one person, so it
would have held signed releases back for a push feature they don't depend on.

## Decisions

**Chose separate requirements for publisher and operator over one enrollment
date.** The publisher needs membership and keys. The operator needs neither,
whether they build from source or download a release. The source installer stays
primary, so Freeside never depends on a distributor existing.

**Chose to let the app replace the bundle over letting the daemon update
itself.** The daemon would have to outlive or supervise its own replacement,
which plan §5.2 rules out. The app already registers the LaunchAgent, so it
re-registers it after the swap and launchd starts the new daemon. No proof
delegation covers this path, because the delegation's closed list was written
for builds of a default-branch commit, and the owner hasn't widened it.

**Chose to check the launcher on the host over trusting the feed.** Sparkle's
signature covers the app update. It says nothing to a host, and whatever
delivers a launcher to a host could deliver the wrong one. The applier therefore
checks Apple's signature, the pinned team and identifier, and notarization
itself. A second, Freeside-specific signature was rejected: it adds a key to
protect and proves nothing the Apple identity doesn't.

**Chose a signed sequence for order and `launcher_build` for compatibility.**
`launcher_build` is a hash of the launcher's sources. It shows whether a host
matches the daemon, but it can't show which of two releases is newer. Without
the sequence, an old, validly signed launcher would pass every other check.
One high-water mark covers both channels, so moving from `main` to `stable`
has to wait for a `stable` release that has caught up. The app applies the same
order to the control plane. Otherwise an older `stable` daemon could install,
and every host's mark would then refuse the launcher that matches it.

**Chose control plane first over hosts first.** If the new control plane fails
to reopen, its old version comes back and still matches every host. Hosts
updated first would be stranded on a launcher the restored daemon refuses.

## Why the Two Recovery Limits Differ

**The control plane's limit is the drain lift, because of data.** Until then the
new build has launched and published nothing, so the checkpoint loses no work it
did. Afterward, restoring would discard what it recorded. The new build lifts
the drain when it starts serving, before its start checks end
(`app/README.md`, Installing the Operator Client), so a failed start check comes
too late to restore.

**The host's limit is the first local hello, because of trust.** A launcher
holds no daemon data, so going back loses nothing. The danger is a way to bring
back an old launcher on request. Tying the restore to one check, one prior
launcher, and one attempt leaves nothing to request. The failed release can't be
applied again either, because the mark was raised before the swap. A failed proof or probe
doesn't qualify: the launcher answers, so it can be diagnosed, and the host is
closed either way.

A restored host doesn't match the new daemon. It stays closed, and the daemon
isn't rolled back to suit it.

## Known Costs

- Changing the signing team makes an installed Mac client pair again once. Its
  Keychain access group starts with the App ID prefix, which is usually the Team
  ID.
- A host's first launcher under a new signing identity needs its macOS privacy
  approvals once more (plan §5.7, Host states).

## The Owner Still Decides

- Who distributes releases, personally or as an entity.
- Who holds the Developer ID and EdDSA keys, and whether signing runs on a
  controlled Mac or in CI.

#2939 stays fenced until both are recorded. It also settles how notarization is
proved for a launcher, which depends on the delivery format.

## Revisit When

- The owner wants delegated proof sessions to run the in-app update.
- `launcher_build` stops covering everything a host must share with the daemon.
- macOS changes how it ties privacy approvals to a signing identity.
