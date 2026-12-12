# Collapse Deputy Configuration Onto Stored Settings

**Date:** 2026-12-11
**Issue:** #4618 (unblocks #4630)
**Decider:** Owner (issue contract and plan revision 165)

## Decisions

### 1. App-Authority Writer Lock Replaces the Ward Rig Lease for the Deputy

Chose the App-authority single-writer lock (`app-authority-writer.lock` in `prod`'s App state directory) over the Ward rig lease as the deputy's exclusion bound on `prod`'s GitHub App directories, paired with `ephemeral`-tier enforcement, format compatibility against `-prod-daemon`, and a running `prod` reporting that it executes nothing.

- **Why:** The Ward rig lease previously did two jobs for `freesided deputy`: it bounded Ward container cleanup and served as the plan's condition for sharing `prod`'s App directories. Retiring Ward (plan revision 163) requires taking the deputy off the rig lease before `#4630` prunes `freesided rig` and `freesided prelaunch`. The single-writer lock already prevents two writers from opening `prod`'s App directories simultaneously, even across start-time races (`#3204`).
- **Pause watcher:** `prod`'s `executionPauseWaiter` now treats a held App-authority writer lock as a running deputy alongside any rig lease manifest, so a paused `prod` raises no `execution_pause_unused` card while a deputy runs. `prod` continues to check for rig lease manifests until `#4630` removes `prelaunch`.
- **Probe contention with `prod`'s watchers:** This replaces the lease-before-lock ordering argument in `devlog/2026-11-26-1007-retry-freed-authority-lock.md`, which reasoned that `prod`'s retry watcher could not race a deputy because the deputy published its rig lease before taking the writer lock. Without a deputy rig lease, both `prod`'s retry watcher and its pause watcher (`watchUnused`) probe availability through `prodAuthorityFree` by acquiring and immediately releasing `app-authority-writer.lock` every five seconds. A deputy whose `acquireAppAuthority` lands in that few-syscall window is refused. The refusal is safe (never two holders of `prod`'s App authority), and the operator simply restarts the deputy.
- **Rejected:** Keeping a rig-lease stub just for App-authority exclusion, or moving `-prod-app-authority` and `prelaunch` off the rig lease in the same change. Keeping a stub preserves Ward-era lock state with no consumer; moving `prelaunch` and `-prod-app-authority` belongs to `#4630`.

### 2. Deputy Composes From Stored Settings and Drops Start-Time Preflight and Composition Manifests

Chose `daemoncompose`'s stored-execution path (under a caller-held writer lock) over maintaining a second composition path driven by `<root>/daemon/settings.json` at every deputy start.

- **Why:** `prod` already composes from stored instance and project settings without a rig lease or composition manifest. Running `freesided deputy` through the same `storedDriverConfig` path eliminates schema drift between `prod` and deputy runs and lets an unreleased build exercise the same stored-settings startup path that `prod` uses.
- **What the removed start-time preflight no longer proves:**
  - `freesided deputy` no longer writes `composition-manifest.json`, publishes composition evidence at start, adopts the agent tree, records auth identities, or raises `deputy_preflight_failed` or `deputy_run_interrupted` cards.
  - `freesided submit` no longer takes `--require-composition` or `--composition-manifest`, and the deputy no longer gates submissions on a launch manifest digest. Admission and execution still validate allowed paths, repository binding, and publication identity against stored project settings, as `prod` does. A submission accepted with `--require-composition` before `#4618` cannot be retried (`--retry-submission-id`) or rerun (`--submission-id`) under its old submission id: both are refused with `store.ErrImmutableConflict` (its saved journal inputs include `"composition"` and the stored `ManualSubmission.RequestDigest` hashes the composition digest, while new submissions leave `CompositionDigest` empty), so the operator submits again under a new id.
  - A deputy whose stored settings are missing, refused by the settings gate, or switched off serves driverless with the execution-configuration card (`execution_not_configured`, `settings_refused`, `no_enabled_project`, `host_check_failed`, or `composition_failed`) instead of exiting at preflight, while continuing to hold the writer lock until it exits. Those cards reuse `prod`'s text telling the operator to run `freesided execution resume`; a deputy is not pausable, so on a deputy the operator fixes the stored settings and restarts the deputy instead (card text kept unchanged).
  - An interrupted deputy run relies on `daemoncompose`'s ordinary startup recovery (reservation, scratch, conformance, reconciliation, export, and review recovery) rather than `recoverStaleRig`; `ComposeClaudeWorkflow` runs that recovery unconditionally for `ephemeral` roots with no `RigTokenFile`.
  - Pre-spend live checks (lineup, target issue, image, and composition probes) stay in `freesided prelaunch` until `#4630` replaces or prunes it.
- **Rejected:** Keeping `--require-composition` as a soft-refusal shim. No caller outside this repository's scripts passes it, and `skills/freeside-submit` does not use it, so removing the flags keeps the CLI surface clean.

### 3. Move Adoption and Settings Sync Out of Deputy Start Into `auth prepare` and `settings import -update`

Chose explicit setup commands (`freesided auth prepare -create`, `freesided settings import` / `settings import -update`, and `freesided settings set` for switches) over starting a deputy process during root preparation in `scripts/exit-root.sh`.

- **Why:** `scripts/prod-onboard.sh` already prepares `prod` without starting a daemon. Adding `-create` to `freesided auth prepare` (default `false`, preserving the typo guard on missing databases) and `-update` to `freesided settings import` (appending revisions only for changed sections, through the settings gate, never clearing sections or touching `execution`, `enabled`, `execution_pause`, `cordoned_launches`, or `image_builds`) lets `scripts/exit-root.sh` converge a fresh or reused exit root deterministically without a setup deputy pass. `freeside-deputy-settings-v1` remains the input schema for `settings import`, `auth prepare`, `prelaunch`, `probe-lineup`, `check-submission`, and `scripts/prod-onboard.sh`.
- **Rejected:** Allowing `settings import` to overwrite existing revisions by default, or letting `auth prepare` silently create a missing database without an explicit flag. Both would weaken existing operator typo guards.

## Refute-First Verification of Destructive Paths

Removing the deputy from the rig lease means `freesided prelaunch` and `freesided deputy` no longer share a rig lease. Checking both destructive rig paths confirmed neither can delete a running deputy's containers, volumes, or networks:

1. **`freesided prelaunch` (with or without `-no-live`):** Acquires the App-authority writer lock (`daemon/cmd/freesided/prelaunch.go`) before taking the rig lease and releases in reverse order. While a deputy holds the lock, `prelaunch` fails `app_authority_lock` with no rig lease taken and no manifest written under the lease root, leaves `rig_lease` and everything after it `not_run`, cannot abandon a lease on the deputy's container CLI processes, and deletes nothing during teardown.
2. **`freesided rig recover`:** Acquires `daemonlock.Acquire(manifest.Resources.DatabasePath)` and probes `manifest.Resources.ListenAddress` before deleting anything (`daemon/cmd/freesided/rig.go`), so it refuses a running deputy on the same root. It deletes only names recorded in the stale manifest, and a post-#4618 deputy writes no rig manifest and binds no resources to one. A cross-root collision would require a pre-#4618 stale manifest on root A plus a concurrent deputy on root B explicitly reusing the exact same `--submission-id` and identical inputs, which `scripts/exit-root.sh` refuses while any production rig lease manifest exists, its own root's included. `rig recover` needed no behavior change ahead of `#4630`; `prelaunch` needed only the lock order in item 1, because it used to take the rig lease first and could abandon a stale one beside a running deputy.

## Revisit When

- `#4630` prunes `freesided rig`, `freesided prelaunch`, `-prod-app-authority`, and `prod`'s `ExecutionRigLeasePresent` check, removing the remaining rig-lease code paths and wording.
- Start-time deputy refusals from `prod`'s retry or pause watcher probing `app-authority-writer.lock` are seen in practice.
- Dedicated-user mode replaces the `ephemeral` path guard with an OS-account boundary around `prod`'s App directories.
