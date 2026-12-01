# Verification Cidfiles Live in Private Scratch

Work unit: #423. Tier A by path (`daemon/internal/ward/`), so this note is
mandatory.

**Decision:** chose a fresh `os.MkdirTemp` directory per call for an unbound
room's cidfile over threading a scratch directory through the engine's
`NewRoom`. The old helper created a temp file, closed it, and removed it, then
handed the freed name in the shared temporary directory to `container
--cidfile`, so another local user could plant a symlink there first. A
per-call 0700 directory closes that window inside `ward` alone. Threading a
directory through `NewRoom` would have changed `engine.ProductionVerificationRoom`
and its callers in `daemoncompose/startup.go` and `project_image_rebuild.go`
for no extra protection.

## What Holds Now

- **One path per call.** A bound room uses its run's ownership directory,
  which `NewVerificationOwnership` and `begin` hold to 0700; it no longer makes
  and discards a scratch path first. An unbound room uses its own scratch.
- **No reuse of an existing name.** Both sources refuse a cidfile path that
  `os.Lstat` finds, a dangling symlink included, before the record is written
  or a container starts.
- **No reading through a link.** The cidfile is opened with `O_NOFOLLOW` and
  `O_NONBLOCK`, must be a regular file, and is read to at most 4 KiB. A
  missing file still matches `os.ErrNotExist`, which `proveRecordsAbsent`
  reads as "no identity recorded"; any other failure, a symlink included,
  fails the proof closed.
- **Bounded cleanup.** An unbound call removes its cidfile and then its
  directory with `os.Remove`, which never follows a link and leaves a
  directory the CLI put more in. A bound call's `.cid` stays, because the
  ownership proof reads it.

## Refute-First Record

- **A real second call could hit the bound refusal.** Disproved by trace: each
  call makes a fresh random owner label (`runImageCommand`), and the `.cid`
  name derives from it, so a legitimate call never finds its name taken.
- **`O_NOFOLLOW` could break the missing-file case.** Disproved by check: a
  missing file still returns ENOENT wrapped with `%w`, and the existing
  `TestVerificationInvocation*` tests pass. A symlink returns ELOOP, which
  doesn't match `os.ErrNotExist`.
- **The scratch and run-directory checks can't fire.** Allowed: a fresh
  `MkdirTemp` directory is 0700, and the run directory sits under a root
  already checked private. The issue contract requires both refusals, and they
  cost one `Lstat` each.
- **A symlinked cidfile's identity error is dropped when the run also
  failed.** Allowed: the call still fails with the run's error, and cleanup
  falls back to the owner label, so no container leaks.

## Deferred

`daemon/internal/projectimage/apple.go`'s `newCIDPath` (builder, probe, and
agent-base containers) has the same create, close, and remove pattern. It
isn't a verification cidfile, so it was left to its own issue.
Follow-up: #3929.
