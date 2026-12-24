# Versioned Cordoned Writer Handover

Mandatory Tier A decision note for #5028 (`kind:contract`). Local cordoned
writer launches now hand over across routine daemon updates by default using
explicit record version ranges, durable launch-time prompt bindings, and
`/update-drain/status/v3` capability negotiation rather than exact
`launcher_build` and `stage.IntentFormat` hashes.

## Decisions

### Copy `freesided` Into Every Cordoned Run for `freeside-commit-plan`

Chose always staging a digest-checked copy of `freesided` into each cordoned
run's `run/tools/` directory (deleting the held-approvals-only branch in
`writeCommitPlanTool`) over versioning the `freeside-commit-plan` CLI
contract across bundle swaps. Planning (2026-12-24) chose the copy because
`stageProbe` already runs for held-approval launches and isolates surviving
runs from both binary replacement and flag/output drift without adding a
second cross-build CLI contract.

Measured on a real `go build ./cmd/freesided` binary (5 runs on macOS):
52.81 MiB (55,380,434 bytes), 217.4 ms median copy + SHA-256 verification
(98.4 ms min, 283.4 ms max). Each run directory is removed by
`ReleaseFinished` once terminal. Also fixed `Backend.prepare` to remove a
freshly created run directory when staging fails before launch starts.

Revisit when launch startup latency or concurrent run-directory disk usage
matters at scale (for example, if many short-lived cordoned checks make a
~220 ms / 53 MiB per-run copy noticeable); then either skip copying for
non-writer kinds that never invoke `freeside-commit-plan` or version the
`commit-plan` CLI contract.

### Bind Launch-Time Rendered Prompts in `execution_launch_prompts`

Chose recording the SHA-256 digest of the launch-time rendered prompt in a
plain-column table (`0180_execution_launch_prompts.sql`, `LaunchPromptRecorder`
port on `stage.Config`) before advancing to `phaseRunning`, and authenticating
every post-seeding read (`running`, `exported`, `import_pending`, `committed`,
`lost`) against that binding rather than re-rendering `provider.RenderPrompt`.
Intents without a binding (ward runs, pre-#5028 runs, and start-time prompt
render refusals) retain the existing re-render check.

Replacing an existing differing binding is refused unless `port.Started`
confirms no run directory exists on the cordon. That keeps a started writer's
prompt immutable while allowing an unstarted crash-before-launch intent to
re-admit cleanly under a new template.

### Re-Admit Unstarted Launches Without Quarantining or Holding Swaps

Chose keeping `phaseSeeding` launches across updates and letting unstarted
launches (`phaseSeeding`, or `phaseRunning` with `port.Started == false`)
re-render under the new build's template rather than holding the update swap
for seeding launches (planning 2026-12-24). Load paths (`loadIntentRegatedForRunID`,
`listIntent`, and `Reconcile`) return the current render in memory without
rewriting the intent file on disk, preserving #5017's pre-lift no-mutation
rollback boundary.

### Negotiate Handover Over `/update-drain/status/v3` With Host Scoping

Chose adding `/update-drain/status/v3` decoded with unknown fields allowed
and ignoring unknown format names, leaving `/update-drain/status/v2` and its
strict `updateStamps` payload untouched for older daemons (404/405 fallback).
Compatibility is checked per format:

- `run_to_daemon` formats (`cordon` records and `freeside.stage.intent`):
  target `read_min <= running.read_min` and `target.read_max >= running.read_max`.
  Keeping the full readable range `[running.read_min, running.read_max]` as a
  subset of `[target.read_min, target.read_max]` stays transitive across
  N -> N+1 -> N+2 upgrades and prevents a read-ahead rollback from handing a
  newer-version run to an older build that cannot read it.
- `daemon_to_supervisor` formats (`cancel.json` and inbox messages):
  target `write == running.write`, so surviving supervisors from older builds
  accept every control marker the replacement daemon writes.

Replaced `keepRunningCordoned bool` on `RestartReadinessReport` with
`domain.KeepCordonedLaunches` (`none`, `daemon_host`, `all_hosts`). Compatible
versions with a differing `target_launcher_build` keep only `domain.DaemonHostID`
cordoned launches, preserving exact `launcher_build` matching for remote
execution hosts (`#4806`).

## Refute-First Verification

1. **Unstarted `phaseRunning` returning to `phaseSeeding` then canceling
   before relaunch (confirmed and fixed):** If a build-N launch recorded a
   binding, crashed before `port.Launch`, returned to `phaseSeeding` under
   build N+1 with a new rendered prompt, and then hit `ErrTaskCancelled`
   before reaching `cordonHandoff`, `commitPreJournalCancellation` would save
   `phaseCommitted` with build N+1's prompt while the database still held
   build N's binding, quarantining the committed intent on the next restart.
   Fixed by calling `rebindUnstartedPrompt` after `advance(&in, phaseSeeding, nil)`
   once `!port.started` is proven.
2. **Seeding prompt authority claim (disproved as a bypass):** A `phaseSeeding`
   intent's stored `Prompt` has never reached an agent, and `regateWithCurrentPolicy`
   re-authenticates every admission-backed input (`Specification`,
   `PromptPackage`, `Policy`, `PriorArtifacts`, `VendorInstructions`,
   `Attachments`) before replacing `i.Prompt` in memory with a fresh
   `provider.RenderPrompt` output. A tampered prompt on disk never reaches
   `cordonLaunch` or `port.Launch`.
3. **JSON `"format_version": null` on stage intent decode (confirmed and fixed):**
   Decoding JSON `null` into a pre-initialized `int` is a no-op in Go's
   `encoding/json`, which initially let `"format_version": null` pass as
   version 1. Fixed by decoding into `*int` and rejecting `nil`.
4. **Cordon v2 `end.json` with empty `kind` (confirmed and fixed):**
   `endLost` can write an end record when a daemon crashed before writing
   `request.json`, leaving `Kind` empty. `validateEndRecord` rejects empty
   `kind` on v2 for every ending except `EndedByLost`, and rejects any v2
   fields (`kind`, `configuration`) on v1 end records.
5. **Failed `prepare` leaving unclaimed probe directories (confirmed and fixed):**
   Moving `stageProbe` into unconditional `writeCommitPlanTool` exposed that a
   failed `prepare` after `os.Mkdir(l.dir)` left `l.dir` behind before
   `inProbeLaunch` registered `dropEndedLaunch`. Fixed by removing `l.dir` on
   error inside `prepare` only after `os.Mkdir(l.dir)` succeeds.

## Fresh-Context Review Findings

1. **`endLost` promoting v1 `held.json` without `kind` (blocking, confirmed
   and fixed):** When a v1 simulator run left `ctl/held.json` (no `kind`),
   `endLost` replaced `end` with `*held` and wrote a v2 `ended.json` with an
   empty `kind` for `EndedByExited`, permanently failing `validateEndRecord`.
   Fixed in `recover.go` by filling `end.Kind` and `end.Configuration` from
   the request header when `*held` carries none, with a regression test in
   `handover_test.go`.
2. **Stale `execution_launch_prompts` binding on `phaseSeeding` pre-launch
   terminal transitions (blocking, confirmed and fixed):** A crash or DB error
   leaving disk in `phaseSeeding` with an older build's binding, followed by a
   pre-launch cancellation or refusal on a new template, saved `phaseCommitted`
   or `phaseLost` with the new prompt while the old binding stayed in the DB,
   quarantining the intent on the next read. Fixed by calling
   `bindUnstartedTerminalPrompt` before saving terminal transitions from
   unstarted states (`commitResultLocked`, `commitLostLocked`,
   `commitPreJournalCancellationLocked`, `StartWithInputs`), with a regression
   test in `prompt_binding_test.go`.
3. **Post-#5028 cordoned intents terminating before `bindLaunchPrompt`
   quarantined after a template change (blocking, confirmed and fixed):**
   Historical pre-launch canceled or refused cordoned intents had no binding
   and were quarantined on `Reconcile` after a prompt template edit. Fixed by
   the same `bindUnstartedTerminalPrompt` write on unstarted cordoned terminal
   transitions, keeping `promptErr != nil` refusals unbound as before.
4. **`keepCordonedFor` upper bound against read-ahead rollbacks (non-blocking,
   confirmed and fixed):** Tightened `tf.ReadMax < rf.Write` to
   `tf.ReadMax < rf.ReadMax` so `[rf.ReadMin, rf.ReadMax] ⊆ [tf.ReadMin, tf.ReadMax]`
   holds transitively across rollbacks too, with a test in `drain_test.go`.
5. **`decodeIntent` range check when `format_version` is omitted (non-blocking,
   confirmed and fixed):** Moved the `[IntentFormatReadMin, IntentFormatReadMax]`
   check outside `if len(header.FormatVersion) > 0` so a future build that
   drops v1 reports the unsupported version before strict decoding.
6. **Crash-order window during pre-launch terminal transitions (Round 2
   blocking, confirmed and fixed):** Writing `recordOutcome`/`recordLost`
   before persisting the refreshed `phaseSeeding` prompt and binding left a
   crash window where `restoreDurableOutcome` promoted disk's old `Prompt` to
   `phaseCommitted` against a mismatched or absent binding. Fixed by saving
   the refreshed `phaseSeeding` prompt and recording the binding before
   `recordOutcome`/`recordLost`, with a `holdIntentAfterOutcome` crash test in
   `prompt_binding_test.go`.
7. **`renderCurrentPrompt` failure wedging unstarted `phaseRunning` (Round 2
   blocking, confirmed and fixed):** Wrapped `renderCurrentPrompt` errors in
   `errRelaunchRefused` so `Inspect` surfaces the refusal instead of looping
   on `phaseRunning`.
8. **`bindLaunchPrompt` started-run conflict routing to `commitResultLocked`
   (Round 2 blocking, confirmed and fixed):** Returned `ErrRecoveryRetryable`
   wrapping `ErrUnsupportedStart` when `port.Started == true` so `runPipeline`
   never commits `StatusFailed` or overwrites the binding, and guarded
   `bindUnstartedTerminalPrompt` with a `handoffStarted` check on conflict.
9. **`endLost` promoting v1 `held.json` with missing/malformed `request.json`
   (Round 2 non-blocking, confirmed and fixed):** Refused before calling
   `writeEndRecord` so `endLost` never writes a self-invalidating v2
   `ended.json` with an empty `kind`.
