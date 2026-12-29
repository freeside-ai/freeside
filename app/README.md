# app

The SwiftUI multiplatform client: the macOS + iOS attention inbox, decision detail, and run timeline. Client databases are disposable read caches; the daemon is sole authority, and both platforms use the same sync API (see `docs/plan.md` §5.14).

**Bootstrap exemption** (plan §5.7): SwiftUI work in this directory does not flow through the Freeside pipeline until a macOS execution class exists (deferred, possibly forever). Go work joins the pipeline only once Freeside manages its own repo, the bootstrap test that follows the deliberately boring first repository (plan §11); this component may never join it.

- **Toolchain:** Xcode / Swift Package Manager.
- **Scope boundary:** client-side code only. The daemon/client contract is defined in `api/`; client code consuming it lives here, never in `api/`. No JS toolchain enters this component.
- **Status:** the installed client runs against the local daemon over the §5.14 sync API; the in-process mock backs previews, tests, and screenshot launches. The inbox and per-type decision cards are exercised against that stateful mock of the contract (idempotent commands, conflict-with-replacement, sync envelope, device pairing and revocation, digest-addressed attachment reads), rendering image attachments inline on the card by digest (plan §4; a missing or failed attachment shows a placeholder with the digest still visible, and bytes stay memory-only, never in the disk cache). Text discussions and specification change requests execute on both platforms: conversation snapshots bootstrap and persist with the disposable cache, the client refetches the thread after submit, and the awaiting-agent state converges on heartbeat. The §5.14 client cache keeps separate full-snapshot and observed cursors, bootstraps on revision gaps, discards on epoch changes, and carries the pending-command ledger so unresolved retry affordances survive relaunch. The app also includes coalesced manual/foreground/reachability refresh, Keychain-held device credentials, pairing, visible last-updated state, and durable post-decision receipts with delayed advance. The Mac app owns the local daemon's registered lifecycle, reports its health, version, observed restarts, and any client/daemon API contract mismatch from a menu-bar presence, and exposes the keyboard command set below. The client halves of §5.14 sync tests 1, 2, 8, 11–16, discuss, and request changes also converge against a real daemon process (`FreesideConvergenceTests`, env-gated): `bash scripts/run-convergence.sh` at the repo root builds and launches the `freeside-signet-dev` harness and runs the suite against it (#72, #693).

## Running

Launch arguments select the composition (`AppSession.fromEnvironment`):

- macOS default: the app's environment tier decides (`FREESIDE_ENV`, then the installed bundle's `FreesideEnvironment` key, then the build configuration: a Debug build is `ephemeral`, Release is `prod`; an unknown value fails at launch). `prod` and `dev` use their own supervised daemon (`http://127.0.0.1:7331` or `:7332`); that tier's readiness file selects the same deployment and prefills its pairing code, unless only the persisted deployment holds a device credential. A missing file leaves manual pairing entry available. `ephemeral` has no daemon of its own: it asks for an address, never reuses or records the persisted one, keeps its cache in memory, and never registers or controls a LaunchAgent. Each supervised tier keeps its cache under its own state root. The Mac window's title-bar subtitle names the instance: none for `prod` on port `7331` or for `dev`; "Real-work run on :N" for a `prod` app connected to any other port; and for `ephemeral`, "Ephemeral · <worktree>" when launched by `scripts/dev-instance.sh`, otherwise the connected port (":N"), or "Ephemeral" before it connects.
- `-FreesideReadinessDir <absolute-path>` (`ephemeral` only; refused at launch in `prod` and `dev`, and when it resolves inside either supervised state root): follow the `readiness.json` that an `ephemeral` daemon run publishes in that `-state-dir`, for its URL and pairing code. The code is offered only until the file's `expires_at` (or, for a file without one, ten minutes after it was written); after that the app still follows the URL, with no code. The device credential lives in `ephemeral-app-credential.json` (`0600`) in that directory, never the Keychain, and names the deployment it was minted for: a relaunch on the same root opens paired, a new or deleted root pairs afresh, and a credential the daemon refuses (401) leads back to pairing, whose re-pair deletes the file. `scripts/dev-instance.sh --attach <root>` launches this way.
- Readiness stamp check (#1504): `freesided` stamps its `environment` and a per-start `run_id` into `readiness.json`. Every tier refuses a file stamped for another environment, and a file with no stamp (a daemon older than the stamp), however old the file is. A refusal stops at the connect screen, which names both environments or asks the operator to upgrade `freesided` (re-run the installer with `--daemon-path`); it never falls back to the persisted URL or the tier's fixed port, and the Mac menu never prefills a pairing code from it. An explicit launch argument or a typed address still connects without consulting the file. Upgrade the app and daemon together: an app-only install refuses the older daemon's file.
- iOS default: reconnect to the saved daemon, or ask for its address on a fresh installation. Continue to device pairing before the inbox opens. Missing or invalid configuration never selects sample data.
- `-FreesideMock YES`: the permissive in-process mock, used by unsigned development and screenshot launches.
- `-FreesidePairingDemo YES`: the full pairing flow against an enforcing mock; the code is `483911`.
- `-FreesideServerURL <url>`: a real daemon; the device credential lives in the Keychain and the cache on disk.

Mock and pairing-demo modes require explicit launch arguments. The installed
Mac daemon also defaults to execution disabled: it serves pairing, state, and
backups, with a setup notice on Settings' System Health pane until a driver
is configured.

`FreesideServerURL` is read from `UserDefaults`, so an installed app that is launched from the Dock (where nothing forwards launch arguments) takes it from its persisted preferences instead; `install-mac-app.sh --server-url` writes that preference. A launch argument still wins, because the argument domain outranks the persistent one.

The daemon you point it at need not come from the same commit as the client. They can talk while the daemon's compatibility floor is at or below the app's level and the daemon's level is at or above it ([api/README.md](../api/README.md#compatibility-level)); otherwise the app replaces its inbox with one screen naming which side to update. A same-commit build is still the simplest: `scripts/run-convergence.sh` rebuilds the harness from source on every run, while a hand-rolled daemon launch does not.

Launch arguments also pin the presentation per launch (`LaunchInputs`), so screenshot and testing workflows drive the app without UI automation. These are launch arguments rather than environment variables because `open --args` forwards only arguments, and `xcrun simctl launch` forwards them too:

- `-FreesideColorScheme light|dark`: force an appearance without touching the system setting; unset follows the system.
- `-FreesideContrast standard|increased`: force accessibility contrast without touching the system setting; unset follows the system.
- `-FreesideDynamicType x-small|small|medium|large|x-large|xx-large|xxx-large|ax1|ax2|ax3|ax4|ax5`: force a Dynamic Type size without touching the system setting; unset follows the system.
- `-FreesideSelect <id>`: select the given attention item, task, or run at launch. `AttentionFixtures.defaultInboxItemIDs()` is the source of truth for the item values, today the default mock inbox's ids: `item-spec_approval`, `item-execution_failure`, `item-agent_question`, `item-review_diminishing_returns`, `item-review_dispute`, `item-review_contradiction`, `item-review_configuration`, `item-finding_adjudication`, `item-ready_for_final_review`, `item-publish_blocked`, `item-task_proposal`, `item-effect_proposal`, `item-system_health`, `item-system_health-blocking`, and the closed items, one per conclusion cause: `production-review-run-review_dispute-1`, `item-publish_blocked-expired`, `item-effect_proposal-superseded`, `item-system_health-resolved`. `TaskFixtures.defaultTaskIDs()` and `RunFixtures.defaultRunIDs()` are also accepted: a task id opens the task's page with no card seated, even when the task has open items, and a run id (for example `run-freeside-657`) opens the run's task with the run timeline pushed. An unknown id is ignored with a note on stderr.
- `-FreesideProject <project-id>`: select the list's project filter for a screenshot or automation launch.
- `-FreesideDetailsExpanded YES`: open the selected decision card's Identifiers at launch: its own Identifiers fold, or, for a card seated on a task page, the page's Identifiers footer.
- `-FreesideDevices YES`: open Settings on the Devices pane at launch: the Settings window on the Mac, the pushed list and pane on iPhone. The mock lists three devices (this one, another active one, and a revoked one), so one capture shows every state.
- `-FreesideRouting YES`: open Settings on the Agents pane, which holds the routing policy, at launch. The mock serves a policy set from its other paired device and an agent catalog whose agents sit on two of its usage pools, so the Writer, Reviewer, and Drain first popups and `Change order…` work against both the orders and the drain-first account; `-FreesideDevices` wins when both are set.
- `-FreesideUsage YES`: open the Usage window on the Mac and push Usage on iPhone at launch. The mock serves a pool with readings and two enrollments, one whose collector can't read usage, and one with no reading, so Refresh and Make Collector work against it; `-FreesideDevices` and `-FreesideRouting` win when set.
- `-FreesideSystemHealth YES`: open Settings on the System Health pane at launch. The mock holds an open blocking finding (`item-system_health-blocking`, which stops unattended admission), an open advisory one, and a resolved one in History; a row opens the finding's card in the pane on the Mac and pushed over it on iPhone. `-FreesideDevices`, `-FreesideRouting`, and `-FreesideUsage` win when set.
- `-FreesideAlternates YES`: with `-FreesideMock YES`, seed the mock so both places that offer another agent after a quota failure are reachable. `item-execution_failure` becomes a quota failure whose Retry With Another Agent opens the Choose Another Agent dialog, and the retry campaign's task (`-FreesideSelect task-campaign-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef`) is parked on a refused quota window with a Move to Another Agent menu. Both offer every enrollment but the refused implementer's, one of them (`enrollment-claude-b-mac`) added to the catalog for this, and their usage readings read current (stamped at launch), stale, and unsupported (`MockServer.alternates`). The quota failure's card shows the same readings in its Other Agents row, before the dialog opens.
- `-FreesideComposer discuss|request_changes|return_to_agent|answer_and_retry|answer_without_retry`: present that action's message composer on the item `-FreesideSelect` names, once per launch. The values are the API's action names. In the default mock inbox, `discuss` opens on `item-spec_approval`, `item-execution_failure`, `item-review_dispute`, `item-review_configuration`, and `item-finding_adjudication`; `request_changes` on `item-spec_approval`; `return_to_agent` on `item-ready_for_final_review`; and both answer composers on `item-agent_question`. The composer opens as soon as the action's button is enabled, the way one click on it would, so it follows the card's validation. A value that names no composer, a launch with no inbox item selected, and an item that doesn't offer the action are each ignored with a note on stderr. Combined with `-FreesideDevices`, `-FreesideRouting`, `-FreesideUsage`, or `-FreesideSystemHealth`, the Mac opens the Settings window, or the Usage window, beside the composer's window, and on iPhone the pane or Usage pushes over the item whose card holds the composer, so capture the two one at a time.

## Supervise Automations

Open Work Status, then Automations on Mac or iPhone. All Projects lists
each project's roles separately. Select a project to narrow the list.
Needs You opens an exception at the affected role. A dismissal removes
the interruption while leaving the hold visible. A task can finish or a
tracker update can succeed while an offline host still owes cleanup.
Expand an effect to inspect attempts and the event to check its original
guidance. A manual merge can appear here without a task.

The paired operator reads the daemon's status separately from inbox sync.
The observation time matters even at the same server revision. The daemon
may lack progress, skip counts, subscription usage, or a pending version.
Missing evidence leaves completion unknown. Older evidence stays read-only
during an outage. Loss of access or a change of epoch clears the view.

Check verified authority separately from the recorded holder and grants.
Pause stops new dispatch. Review calls in flight before revocation.
Resume requires revalidation. Reconcile asks the daemon to check eligible
attempts. The client cannot supply a target. After refusal, refresh and
review the role's current authority and guidance. An unresolved request
can be retried explicitly with its original identity. Once the control
revision advances, checking that receipt sends the same old binding,
which cannot apply to the new revision.

For setup see [Delegating an Automation](../daemon/README.md#delegating-an-automation).
For incompatible or held guidance, pause if offered and follow
[Enroll and Recover Automation Guidance](../daemon/README.md#enroll-and-recover-automation-guidance)
on the trusted host. The app cannot enroll, enable, or roll back a role.

## Usage Refresh

Opening Usage on Mac or iPhone makes one pass over the designated Codex
collectors after sync validates the operator session. The due rule is shared
with the daemon’s startup and minute scan (#4801). An empty pool is due.
Otherwise any window qualifies at the earliest of 15 minutes after observation,
its reset time, or its stale time. Missing deadlines and attempt times don’t
count. Only the supplied stale time dims a reading.

Within a session, reopening the page suppresses duplicate requests for the
same data for 15 minutes from dispatch, including a manual refresh. A newly
crossed reset or stale time can qualify sooner. Manual Refresh remains
available for unsupported collectors and bypasses this interval. The daemon
controls provider backoff. Claude usage comes from the designated writer’s
capture, which can be reused without changing its observation time.

Acceptance confirms the command only. Usage compares synced observations
per window with those visible before sending. Another client or the daemon
can also cause an update. The comparison is unavailable after relaunch.
Mock commands and SwiftUI renders exercise these states with synthetic data.
They establish neither live reader availability nor provider behavior.

## Running a Dev Daemon

Agents and scripts use the `ephemeral` tier only (see the [environment rules](../docs/plan.md#environments-prod-dev-and-ephemeral)), apart from the `prod` commands an owner's delegation covers in one proof run: its lifecycle commands and the commands that set up, submit, and watch the run.

- **Screenshots: use `-FreesideMock YES`.** It needs no daemon and no pairing, and the `-FreesideSelect` ids come from the mock's own fixtures, so the same launch gives the same capture every time. See [Capturing screenshots](#capturing-screenshots).
- **A live daemon: run `scripts/dev-instance.sh` from the repo root.** It starts a seeded `ephemeral` daemon in a throwaway root inside the worktree, launches the Debug app against it, and removes the root when you stop it. To attach a Debug app to an `ephemeral` daemon started some other way, pass `-FreesideReadinessDir` with that daemon's `-state-dir`.
- **The Debug app has its own bundle ID.** The `FreesideMac` scheme's Debug build, which `scripts/dev-instance.sh` and the screenshot recipe use, is `ai.freeside.app.macos.ephemeral`, so its preferences, LaunchServices registration, and Keychain access group are its own, not the installed app's. It also has the dev look, the yellow icon and menu bar tile described under [Structure](#structure), because it is dev work, and is named "Freeside Ephemeral" in the app menu, Dock, and Cmd-Tab.
- **Never run `scripts/install-mac-app.sh` from an agent or script.** Omitting the tier installs `prod`, and its `--prod` flag is for the operator's explicit instruction only. The one exception is a proof session the owner delegated `prod`'s lifecycle commands to, which may run the `prod` install from a default-branch build for that run ([plan §10](../docs/plan.md#environments-prod-dev-and-ephemeral), Rules). The `dev` install is the operator's own too; its tiers are under [Installing the Operator Client](#installing-the-operator-client).
- **Attaching to production is an operator act.** The `FreesideMacProd` scheme runs a Debug build with `FREESIDE_ENV=prod`, so it connects to the `prod` daemon on port `7331`, and it keeps the prod icon and menu bar mark. It is not a passive attachment: the build uses the `DebugProd` configuration, which keeps prod's bundle ID and defaults, and its daemon menu is live. Launching it can re-register the `prod` LaunchAgent against the Debug bundle whenever prod's registration marker is unset, as after an install before the installed app relaunches, and Stop and Start there act on the `prod` LaunchAgent.

The daemon README lists [the production identifiers and persistent stores](../daemon/README.md#running-a-dev-daemon).

## macOS Keyboard Commands

- ⌘R refreshes; ⌘N opens the New Task composer (File > New Task), enabled only while the sync is fresh.
- With the list focused, J selects the next Needs you row and K the previous one; the arrow keys keep their native list behavior.
- Return takes only a validated authoritative recommendation, and only while its button holds the card's fill: a held finding pick moves the fill, and Return leaves the acceptance alone. Esc dismisses pending action UI without resolving the item. Space is unbound.

## Installing the Operator Client

`scripts/install-mac-app.sh` makes FreesideMac the operator's actually-installed client rather than an Xcode-run artifact (plan §10). It builds Release, signs with a stable identity, and installs or replaces the tier's app. The first argument is the tier, `prod` (the default) or `dev`, and each tier derives its own identity, so the two installs coexist:

| Tier | App | Bundle ID | LaunchAgent label | Port | State root |
| --- | --- | --- | --- | --- | --- |
| `prod` | `~/Applications/Freeside.app` | `ai.freeside.app.macos` | `ai.freeside.daemon` | `7331` | `~/Library/Application Support/Freeside` |
| `dev` | `~/Applications/Freeside Dev.app` | `ai.freeside.app.macos.dev` | `ai.freeside.daemon.dev` | `7332` | `~/Library/Application Support/Freeside Dev` |

```sh
./scripts/install-mac-app.sh dev --launch

./scripts/install-mac-app.sh prod --prod \
  --server-url http://127.0.0.1:7331 \
  --launch
```

The `prod` target replaces the operator's real client and daemon, so without a terminal on stdin (a script or an agent) it refuses unless `--prod` confirms it. The installed LaunchAgent passes `-environment <tier>` to `freesided`, which requires a daemon built with the `-environment` flag.

The LaunchAgent runs the daemon at launchd's `Standard` scheduling class (`ProcessType`), because at `Background` heavy foreground load starved it until it answered no request and acted on no signal (#3336). Both the source and release LaunchAgent plists set `AbandonProcessGroup` to `true`, so launchd leaves processes in the daemon's process group alone when the agent stops or restarts (defense in depth beside the local cordon supervisor's `setsid()`). Its exit timeout is 60 seconds (`ExitTimeOut` 60), the longest launchd allows: macOS 27.2 cuts a higher value to 60, and treats 0 as an immediate `SIGKILL`, not as no limit. A stop that needs longer is still killed. A LaunchAgent plist change counts as a changed daemon (see the byte-identical rule below), so re-running the installer for a tier re-registers its agent with the new keys. Because launchd stops the running daemon before the new bundle is registered, the upgrade that first delivers `AbandonProcessGroup` still stops the old daemon under its previous job definition; `AbandonProcessGroup` takes effect once the new app re-registers the LaunchAgent and governs subsequent stops and updates.

Re-run it after a source change and it updates the installed app in place. The installer builds `freesided` from its own checkout with `go build -trimpath -buildvcs=false -ldflags "-X main.version=<name> -X main.launcherBuild=<hash>"` (computing `<hash>` with `go run ./cmd/freeside-launcher-build`), so the same sources give the same bytes from any checkout path, and needs Go for it; `--daemon-path /absolute/path/to/freesided` supplies a binary instead. The stamped build name (`main.version`) stays the name the daemon reports: the last commit that changed `daemon/`, with `-dirty` for uncommitted changes under `daemon/`, so it changes exactly when the daemon's sources do. The stamped launcher build (`main.launcherBuild`) is what an execution host's launcher compares (`other_build`). It records the checkout's commit (`FreesideBuildCommit`, with `-dirty` for any uncommitted change), the build name (`FreesideDaemonBuild`, only when the installer built the daemon), the launcher build hash (`FreesideLauncherBuild`, only when the installer built the daemon), and the sha256 of the unsigned daemon (`FreesideDaemonDigest`) in the app's `Info.plist`. The daemon is copied into `Contents/Resources` before the bundle is sealed; the app re-registers that bundled helper once after each install. Xcode automatically provisions the private Keychain access group, and the installer preserves those entitlements while sealing the modified outer bundle. Before replacement it verifies the signature, the exact signing certificate against the embedded profile, native macOS `com.apple.application-identifier`, Team ID, and access group; profile values may authorize the exact identifier through a trailing wildcard, while the signed values must remain exact. The stable credential identity is the profile's application-identifier prefix plus the tier's bundle ID (the Keychain access group is `$(AppIdentifierPrefix)$(PRODUCT_BUNDLE_IDENTIFIER)`, so a `dev` install pairs as its own client); that prefix normally equals the Team ID, but older accounts can retain a distinct bundle-seed prefix, which the installer verifies separately from the signing team. Rebuilds and updates under the same prefix and bundle ID retain the pairing. A build under another application-identifier prefix or bundle ID has a different Keychain identity and appears unpaired; pair it as a new client and revoke the old device if that identity change was intentional.

Before it quits the running app or touches the installed one, the installer runs the new bundle's `freesided check-database` against a copy of the tier's database (daemon/README.md, Check A New Build Against The Live Database). A build that fails to migrate or decode that data stops the install with nothing replaced and names the failing migration, kinds of stored row, or startup step. A tier with no database yet skips the check and says so. There is no flag to skip it.

When a changed `prod` daemon replaces one that executes (`freesided execution status`), the installer passes `-require-review-approval` to that check, with or without `--force` (#4946). The new build then also resolves the reviewer it would compose from the copy's settings, enrollments, and pinned agent tree, and requires every active trust profile to approve that review configuration, as the daemon does at start. A mismatch, such as an update that moves the Codex reviewer from its image to the cordon, stops the install before the drain, the checkpoint, and the swap, so the running daemon keeps executing; the message names the owner review needed and no stored value. A check that can't resolve the reviewer stops the install the same way and says the check could not complete. Prepare the approval first (daemon/README.md, Prepare A Reviewer Change Before An Update). The status is read before the check; a daemon that didn't report executing then is read again before the drain, and the reviewer check runs then if it does. An unchanged daemon, a stopped daemon, a daemon that serves without executing, and an old daemon with no execution status get the ordinary check. A release update (Updating a Release Install) runs the same check through the same update steps.

An update that leaves the daemon unchanged leaves it running. The daemon is unchanged when the installed app recorded the same `FreesideDaemonDigest`, its LaunchAgent plist is byte-identical to the new one, its helper has the same designated requirement as the newly signed one, and the `FreesideLaunchAgentRegistrationCurrent` marker is set; an install from before the digest key counts as changed. Without the marker the next app launch restarts the daemon anyway, and an install killed after a drained swap leaves exactly that state, so a re-run drains and opens the app. Then the installer ships the installed helper's signed bytes in the new bundle, because the daemon identifies its build by the sha256 of its executable and a re-signed copy would read as a new build, and it keeps the `FreesideLaunchAgentRegistrationCurrent` marker, so the new app leaves the LaunchAgent alone and only the app is replaced.

A changed daemon drains first, so the restart cancels no work. After the database check, the installer prints the installed and new commits and runs the new bundle's `freesided drain -db <tier database>`, which asks the running daemon to start no new work and let what runs finish. It checks `freesided drain -status -update-target` immediately, polls every 0.5 seconds for the first five seconds, and then backs off to five-second intervals, printing the blocker kinds and counts, and under them each blocker's kind and ID (daemon/README.md, Drain For An Update), whenever they change, and only once the daemon reports `"ready": true` does it delete the marker, quit the app, and swap. The reopen wait, post-swap update watch, and release-update confirmation and drain-cancel waits (`confirm_target_serves` and `cancel_drain_with`) use the same 0.5-second initial polling with five-second backoff, bounded by each wait's configured timeout or one-minute budget. When the new bundle's `freesided` has the running daemon's launcher build (`FreesideLauncherBuild`) and stage intent format (a stamp inside `freesided`), readiness leaves out running cordoned launches, on the daemon's host or an execution host, because the new build collects them after the restart; the installer prints how many keep running across the update. If either stamp differs or is missing, or either daemon is too old to compare both, the swap waits for them. It then opens the new app even without `--launch`: the drained daemon holds all work until the new app re-registers the LaunchAgent and the new build starts and lifts the drain. `--force` sends `freesided drain -force`, which cancels running root implementations and re-runs them after the lift; the swap still waits for ready. There is no timeout; interrupt the installer to give up.

- **A drain that looks stuck:** when every blocker the drain shows has blocked for 600 seconds without a break, the installer warns once and lists what still blocks. Order and timestamps don't count as a change, a blocker replaced by another at the same count starts the interval again, and work that comes and goes beside a blocker, such as a publication pass, doesn't restart that blocker's interval. A daemon that reports counts only can't name its blockers, so its unchanged counts still warn and the warning says the identities are unavailable. The installer keeps polling, and only `"ready": true` ends the wait. To recover, interrupt the installer, which cancels the drain; check with `freesided inspect -db <tier database>` that no real work would be cut short; and if the daemon cannot drain, stop it from the Freeside menu and re-run the installer. With no daemon running, the installer skips the drain and takes no update checkpoint (below). `--force` doesn't help here: it cancels only running root implementations (#4786).
- **No daemon running:** `drain` reports that there is nothing to drain, and the install goes on; the marker is deleted after the old app quits, and after the swap the installer starts the new daemon (`FreesideMac daemon start`) and waits for it to serve.
- **A daemon that can't drain** (one older than the drain command, or any other failure) stops the install before the app quits, with nothing replaced. Stop the daemon from the Freeside menu and re-run. A daemon still running its start checks refuses the drain request too; the installer then says to leave it running and re-run once they finish.
- **A failure or interrupt** after the drain request and before the new app verifies, including a swap rollback, cancels the drain and restores the marker, so the old install keeps serving without a restart at the next app launch.
- **A killed install** can leave the drain in force, with the old daemon holding all work. If the new app is already in place, open it, and its new daemon lifts the drain. Otherwise re-run the installer, or lift the drain with the installed binary: `"$HOME/Applications/<app>/Contents/Resources/freesided" drain -cancel -db "<state root>/daemon/freeside.db"`.

A changed daemon that drained is checkpointed before the swap, so an update whose new daemon fails to start or fails execution readiness is undone (#3108, #5017). Just before the app quits, the running daemon writes a `freesided snapshot` of the tier's database into `<state root>/daemon/update-checkpoint/`, an owner-only directory, with the new `freesided`, the snapshot's sha256, `CHECKPOINT_VERSION=2`, `NEW_DAEMON_BUILD`, `REQUIRE_EXECUTION`, `DATABASE_PATH`, and the time; the replaced app is kept beside the new one at `<app>.install-superseded`. Before opening or migrating the live database under the daemon lock, the new build seals one final pre-migration copy (`final.db` and `final.env`) so late writes made after the snapshot survive rollback. While the checkpoint is active, the new build holds the update drain and keeps HTTP, the control socket, background loops, and kept-run collection closed until its host checks, driver composition, and cordoned conformance checks pass; when `REQUIRE_EXECUTION=true`, it refuses driverless fallback instead of lifting the drain. After opening the new app, the installer waits up to `FREESIDE_MAC_REOPEN_TIMEOUT` seconds (default 300) for the new daemon to lift the drain and finish its start checks. A daemon still checking or migrating at the limit counts as failed, so raise the limit when a slow migration or conformance pass is expected.

- **The new daemon lifts the drain and finishes its start checks:** the checkpoint and the replaced app are deleted, and the install succeeds. When the replaced daemon reported that it executes (`freesided execution status`, read before the drain request, recorded as `REQUIRE_EXECUTION=true`), the new build proves execution readiness before lifting the drain and must report `"executes": true` with `"checking": false`.
- **It doesn't lift the drain (including failed host checks, driver composition, or conformance on an executing update):** the installer stops the daemon (`FreesideMac daemon stop`), puts back the pre-migration database with `freesided undo-update` (daemon/README.md, Undo A Failed Update) while preserving any unresolved installation mint holds recorded by the failed candidate, puts the previous app back, starts its daemon, cancels the drain, and exits nonzero, naming the step that failed. Under a v2 checkpoint, late writes made between the snapshot and the old daemon's exit survive rollback (via `final.db`, or by preserving the live database in place if the candidate never sealed or migrated it). The failed candidate's database is deleted once the restore finishes; an undo that stops midway leaves it at `freeside.db.update-failed` or `freeside.db.update-restore`, which the next run finishes, and an update refuses to start while either is present unclaimed.
- **It lifts the drain and then fails** (or lifts it just as the undo begins): nothing is restored, because the new build may have recorded work and published, and the old build would discard what it recorded. The installer stops the daemon, `undo-update` refuses (exit 3), and the installer starts the new daemon again, deletes the checkpoint and the replaced app, and exits nonzero; install a fix.
- **It lifts the drain without executing** (only possible on a legacy build or one that bypassed the v2 gate): `undo-update` refuses (exit 3), the checkpoint and the replaced app are deleted, the new build stays, and the installer exits nonzero; the daemon's blocking attention item names the cause, and `freesided execution status -db <tier database>` shows `"executes": false`. An old daemon that gave no execution status (a tier other than `prod`, or a build without the route) is not compared.
- **A killed or interrupted run** after the swap leaves the checkpoint, and the next run resolves it before building anything: it deletes the checkpoint if the new daemon has lifted the drain and finished its start checks (and executes when `REQUIRE_EXECUTION=true`), and otherwise invokes `undo-update` under the daemon lock, which either restores the pre-migration database or refuses with exit 3 if the drain actually lifted (keeping the new build). Corrupt or incomplete v2 checkpoint metadata fails closed without undoing. Legacy v1 checkpoints (from older installers without `CHECKPOINT_VERSION=2`) retain their `still_checking` resume path and log-based lift check for upgrade compatibility. On that path, a daemon still checking counts as running once one process has held `freeside.db.daemon.lock` continuously for at least 60 elapsed seconds (never inferred from poll count alone), with at most one process replaced; the installer checks for up to 120 seconds to see them. A checkpoint left before the swap is simply deleted.
- **No checkpoint** is taken for a first install, an unchanged daemon, or a tier with no running daemon, and the installer says which. On a first install or a no-daemon update, the installer starts the new daemon with `FreesideMac daemon start` even without `--launch` (which clears a previous menu stop) and waits up to `FREESIDE_MAC_REOPEN_TIMEOUT` seconds for it to serve. If macOS requires Login Items approval, it exits nonzero with instructions to approve Freeside; if the daemon does not serve in time, it exits nonzero naming the last `freesided:` error written to `freesided.log` during the run, and no previous app is kept, so a fix means installing again. If a first install drained a daemon already running elsewhere, any failure in this step leaves the drain in force and names the `drain -cancel` command to lift it. If that daemon executed, the new one must execute too once it serves, or the installer exits nonzero as an update does.

The installer reads readiness with `jq`, which ships with macOS 15 and later.

On the first launch after this change, an existing valid credential under the exact current deployment service is copied from the legacy file-based Keychain into the Data Protection Keychain, read back in full, and only then removed from the legacy store. That one-time legacy read or cleanup may present one final Keychain ACL password prompt. Once migration completes, ordinary launches and same-identity updates use the provisioned Data Protection Keychain silently. A separate `codesign wants to sign using key` prompt concerns access to the Apple Development private key during installation; it is not a Freeside credential prompt and this installer does not alter that key's ACL.

Signing needs an `Apple Development` identity, which Xcode mints from the free personal team once an Apple ID is added under Settings > Accounts. The free team is enough; [Choosing a Signing Identity](#choosing-a-signing-identity) covers several identities and the optional paid team. Ad-hoc signing (`-`) is rejected because it cannot carry the profile-authorized private Keychain access group. `FREESIDE_MAC_INSTALL_DIR` and `FREESIDE_MAC_BUILD_DIR` move the install root and derived-data path (default `DerivedData/mac-install-<tier>`). The daemon state directory is `<state root>/daemon`, matching the app's readiness reader; launchd captures its structured stderr at `freesided.log` in that protected directory. `FREESIDE_MAC_STATE_ROOT` replaces the derived state root with another absolute path; the app still reads the derived one, so the override is for the installer's tests, not for a daemon the app should find. The first `dev` install registers a new App ID on the personal team, which counts against its weekly App ID quota.

### Updating a Release Install

A release install is a `prod` app that its publisher signed with Developer ID and had notarized. It needs no checkout, build tools, or Apple account. Nobody needs one to run Freeside: the source installer above stays the primary path, and a source install shows no release controls.

**Install the first release** from the downloaded, unzipped app. Check first that Gatekeeper accepts it (`spctl --assess --type execute --verbose Freeside.app`), then run its own installer:

```sh
./Freeside.app/Contents/Resources/freeside-update install
```

It installs to `~/Applications/Freeside.app`, or over `/Applications/Freeside.app` when only that one exists. Replacing an app another team signed, including your own source build, needs `--confirm-re-pair`: this Mac pairs once more, and its database, tasks, and settings stay ([Switching Signing Teams](#switching-signing-teams)). `--force` cancels running implementations as it does for the source installer. If it stops partway, run it again: it first confirms or undoes the earlier run, then installs.

**Update from the Freeside menu.** The Release section shows the installed version, build number, channel, and commit. Nothing is checked, downloaded, or installed until you choose it.

1. **Choose a channel.** Stable is the default; Main follows selected `main` commits. Build numbers rise across both, so moving from Main to Stable offers nothing until a Stable release is newer than the installed one. No release installs over a newer one.
2. **Check for Updates** reads the signed feed. A feed that fails verification offers nothing.
3. **Update** reads the feed again, downloads the release, verifies it, and tests its daemon on a copy of the database. Then it drains, checkpoints, swaps, and reopens the app as the source installer does, with the same outcomes as above. An unchanged daemon keeps running.
4. **While it waits for work,** the menu names what it waits for and which cordoned runs keep going. **Update Now…** asks again, then cancels running implementations, which run again after the update. **Cancel Update** works until the swap and lifts the drain.

**Finish Checking** appears when an update stopped partway or its result isn't known. It settles the update: it confirms the new release, or puts back the previous app and database when the new daemon never lifted the drain. A new update can't start before it.

**Finish Checking and Check for Updates appear together** when the daemon stopped before a canceled or failed update could lift its drain. That daemon starts no new work until the drain lifts. Start the daemon, then choose Finish Checking, or install a release with a newer daemon. Checking for updates doesn't remove Finish Checking.

The helper runs from its own copy in `<state root>/daemon/release-update/`, because the app it came from is replaced. Read `operation.log` there when a message isn't enough. `status.json` holds the result; its `ready` is true only when the chosen release is installed and its daemon answered as that build.

macOS may ask to let Freeside manage apps the first time, because the helper replaces an app in an Applications folder. Allow it, then choose Update again.

### Publishing a Release

**Only the publisher does this, by hand, in the signing account.** The Developer ID keys, the Sparkle signing key, and the notarization credentials stay together in a separate macOS account that runs no agents, on a Mac where agents can't get admin rights without a password. Log in to that account directly, and build from its own clone with a Go toolchain that no other account can change. Keep an encrypted offline backup of the Sparkle key: without it, every installed copy needs a manual install. Pass the tools a certificate fingerprint, a notarytool profile name, or a Sparkle account name, never a secret. Run both from the repository root. They write files only: neither installs or publishes anything.

1. **Build** from a clean checkout, at the tag `v<version>` for `stable` or a commit on `origin/main` for `main`. The sequence must be higher than any release on either channel. Pass the last published app as `--previous-app` so an unchanged daemon keeps its exact signed bytes:

   ```sh
   bash app/scripts/install-mac-app.sh --release-build \
     --channel stable --version 0.3.0 --sequence 8 --team TEAMID \
     --identity '<Developer ID Application SHA-1>' --profile /path/to/profile \
     --feed-url https://example.com/freeside/appcast.xml \
     --public-key '<base64 public key>' \
     --previous-app /path/to/published/Freeside.app --output /path/to/build
   ```

2. **Seal** it: notarize and staple the app and the host package, check both, then sign the archive and feed with the `sign_update` tool from the pinned Sparkle version. `--site` is the local copy of everything published. Add `--first-release` only when there has never been a feed:

   ```sh
   python3 scripts/mac-release.py seal --build /path/to/build --site /path/to/site \
     --asset-url https://example.com/freeside/ \
     --installer-identity '<Developer ID Installer SHA-1>' \
     --notary-profile PROFILE --sign-update /path/to/sign_update
   ```

3. **Upload the new assets first,** then download each one from its final URL and compare its digest. Replace `appcast.xml` last. Never replace or delete a published asset: an installed copy may hold a feed that names it. On GitHub Releases, put every asset and the feed on one long-lived release, so the asset URL doesn't change.

A step that fails leaves the last good `appcast.xml` in `--site`. `mac-release.py validate` checks a site against a public key and team at any time.

- **Repair a bad feed:** put back the last good `appcast.xml`. To withdraw a bad release, publish a fixed one with a higher sequence, because installed copies never move back.
- **Rotate the Sparkle key in two releases.** Build the first with the new `--public-key`, but sign it with the old key by passing `--feed-public-key <old>`. Build the next with the new key and pass `--previous-feed-public-key <old>`. Each channel's copies learn the new key only from a release signed with the old one, so publish that first release on both channels before the second. A copy that skipped it can't verify later feeds and needs a manual install.
- **Change the signing team** only on purpose. Installed copies refuse another team's release, so each needs a manual install with `--confirm-re-pair`.

**The host package** carries one file, the execution-host launcher, installed at `/Library/Application Support/Freeside/host-launcher/freesided`, and no scripts. It is a separate build of the same sources from the app's daemon. Its signature seals its release sequence and launcher build in an `Info.plist` section inside the binary, which a host can read without running it:

```sh
launchctl plist __TEXT,__info_plist ./freesided
```

The keys are listed in `scripts/mac-release-build.sh`. The feed gives a host no authority to install it; a host checks the launcher's own signature, notarization, and sequence (#4635).

### Switching Signing Teams

**Read this before you sign an installed client with a different team.** A switch that changes the app's Keychain access group costs one re-pairing on each client. The group is the App ID prefix plus the bundle ID, so a build under another prefix can't read the old credential and appears unpaired. Pair it once with a new code, then revoke the old device in Settings → Devices.

The prefix [usually matches the Team ID but can differ](https://developer.apple.com/library/archive/technotes/tn2311/_index.html), so the prefix and the bundle ID decide whether a build is a switch or an update. An update that keeps both keeps the pairing.

A switch can fail while Xcode provisions the build, or when the device refuses to replace the installed app; iOS in particular can refuse an update whose App ID prefix changed. Stop there and report the failure, leaving out account names and identifiers. Don't delete the app, its data, or its Keychain items to get past it.

### Choosing a Signing Identity

If a client is already installed, read [Switching Signing Teams](#switching-signing-teams) before you select a different team.

With one valid `Apple Development` identity, the Mac installer uses it, whether it belongs to a personal or a paid team. With several, it stops and lists each one's SHA-1 fingerprint and name. `FREESIDE_MAC_SIGNING_IDENTITY` selects one:

```sh
FREESIDE_MAC_SIGNING_IDENTITY='<SHA-1 fingerprint>' \
  ./scripts/install-mac-app.sh dev --launch
```

A certificate name works too when it matches exactly one certificate. Prefer the fingerprint: one Apple ID signed into several teams can give each certificate the same name. The installer prints `signing team: <Team ID>` before it builds, so interrupt it if that is the wrong team. Keep using the same team for later updates.

**Optional paid team.** If you already belong to a paid Apple Developer Program team, you can sign either client with it, mainly to avoid the iPhone app's weekly reinstall. In Xcode > Settings > Accounts, select that team and create an `Apple Development` certificate under Manage Certificates. Then run the same install and update commands, selecting the identity as above when you have several. The bundle IDs don't change: each Mac tier keeps the one in the table above, and the iPhone app keeps `ai.freeside.app.ios`.

Local installs always use `Apple Development` signing. Developer ID signing and notarization belong to whoever publishes a release ([Publishing a Release](#publishing-a-release)). Neither building from source nor running a published release requires membership.

**Profile expiry.** Every provisioning profile expires, including a paid team's. Read the date from the installed app instead of assuming a fixed term:

```sh
security cms -D -i "$HOME/Applications/Freeside Dev.app/Contents/embedded.provisionprofile" |
  plutil -extract ExpirationDate raw -
```

For `prod`, read `Freeside.app` instead. Re-run the installer before that date, then check that the date moved, because Xcode can reuse a profile that is still valid.

For the iPhone app, see [Paid-team expiry](#installing-on-an-ios-device).

## Installing on an iOS Device

`scripts/install-ios-app.sh` builds, signs, and installs FreesideIOS on the operator's physical iPhone, by default under free provisioning (plan §10). It can use the same free personal team as the Mac client, so no paid Apple Developer Program membership is required; APNs and push delivery stay deferred to Phase 2, and client correctness never depends on them. Before you sign an installed app with a different team, read [Switching Signing Teams](#switching-signing-teams).

```sh
./scripts/install-ios-app.sh \
  --device 'My iPhone' \
  --server-url http://100.64.0.1:7331 \
  --launch
```

`--device` accepts a device name, UDID, ECID, or serial; list the connected devices with `xcrun devicectl list devices`. The script resolves that selector to the connected device's UDID and builds for that concrete destination (`platform=iOS,id=<udid>`), reusing the one UDID for the build, install, and launch. (`devicectl` also takes a DNS name, but this script resolves only the four forms above, so pass one of them rather than a hostname.) The build uses automatic signing with `-allowProvisioningUpdates` and `-allowProvisioningDeviceRegistration` so Xcode mints or renews the provisioning profile and registers this device, with no paid program needed; because registration targets the concrete build destination rather than a generic one, that a first-seen phone is actually added to the profile is confirmed on the operator's on-device run, not by this repo's command stand-in tests. `FREESIDE_IOS_BUILD_DIR` moves the derived-data path.

**Choosing a team.** The Team ID is read from the sole `Apple Development` certificate's organizational unit (`OU`), whether that team is personal or paid. `FREESIDE_IOS_TEAM_ID` overrides it for a multi-team login, such as a personal team beside an optional [paid one](#choosing-a-signing-identity):

```sh
FREESIDE_IOS_TEAM_ID='<TEAM_ID>' \
  ./scripts/install-ios-app.sh --device 'My iPhone'
```

The script prints `signing team: <Team ID>` before it builds, so interrupt it if that is the wrong team. A non-empty `FREESIDE_IOS_TEAM_ID` is checked to be 10 capital letters and digits, and a malformed value fails before device discovery and the build. With more than one signing identity the override is required, and its value is the certificate's `OU`, not the 10-character tag `security find-identity` prints in the identity name (that parenthetical looks like a Team ID but is a different identifier, and building against it fails with `No Account for Team`). The installer's multi-identity error lists each identity's real Team ID, resolved by each certificate's SHA-1 fingerprint so identities that share a name still show their own team; copy the value from there. With a single identity you can also read it directly: `security find-certificate -c '<identity-name>' -p | openssl x509 -noout -subject` (the `OU=`). That `-c` form shows only the first matching certificate, so it misreads the team when several identities share a name (one Apple ID signed into different teams prints the same name); in that case use the installer's list or read it from a minted profile, which is unambiguous per profile: `security cms -D -i <profile>.mobileprovision | plutil -extract TeamIdentifier.0 raw -`.

**Free-provisioning cadence.** A personal-team provisioning profile expires seven days after it is minted, so the installed app stops launching after a week until you re-run the script to re-sign and reinstall. A personal team is also capped at a small number of distinct app IDs registered per week; reinstalling the same `ai.freeside.app.ios` bundle does not consume that quota, but experimenting with new bundle IDs can exhaust it. The bundle identifier and team stay fixed across runs, so the on-device Keychain credential still names the same application and a reinstall (or a weekly re-sign) does not force a re-pair, the same stability the Mac installer holds.

**Paid-team expiry.** A paid team's profile isn't on the weekly cadence, but it still expires and the app then stops launching. After each build, read the expiry from the profile embedded in the app, and re-run the script before that date. Then check that the date moved, because Xcode can reuse a profile that is still valid:

```sh
security cms -D -i DerivedData/ios-install/Build/Products/Release-iphoneos/FreesideIOS.app/embedded.mobileprovision |
  plutil -extract ExpirationDate raw -
```

`CreationDate` and `TeamIdentifier.0` in place of `ExpirationDate` print when the profile was minted and which team it belongs to.

**Device preconditions.** The iPhone must run iOS 18 or later with Developer Mode enabled (Settings > Privacy & Security > Developer Mode), be connected and unlocked, and trust this Mac. On the first install of a personal-team build you must also trust the developer certificate on the device (Settings > General > VPN & Device Management), which is a manual step Apple does not let the host script automate.

**Daemon reachability.** The daemon listens only on loopback or a Tailscale-owned address, so the phone reaches it over the operator's tailnet: install the Tailscale app on the iPhone, join the same tailnet, and point `--server-url` at the Mac's Tailscale IP (the `100.64.0.0/10` range) and the daemon's port. The installed `prod` daemon listens on loopback until `install-mac-app.sh --listen <Mac's Tailscale IPv4>:7331` moves it to that address (`tailscale ip -4` prints it); later updates keep the address, and `--listen 127.0.0.1:7331` moves it back. To check that Tailscale reports the address, the daemon asks `tailscaled` over its local API socket (`/var/run/tailscaled.socket`) and accepts the answer only from a server running as root, which is how Homebrew's `tailscaled` runs once installed with `sudo tailscaled install-system-daemon`. Without that socket, as with the Tailscale app, it runs the app's CLI (`/Applications/Tailscale.app/Contents/MacOS/Tailscale`), or a root-owned `/usr/local/bin/tailscale`, by path. It never runs a `tailscale` from `PATH` or Homebrew's `tailscale` binary, because a cordoned run on this Mac could replace either. With no root `tailscaled` socket and no root-owned CLI, it falls back to loopback as below, and the card's reason says how to fix it. The LaunchAgent's `PATH` holds only system directories. When it starts before Tailscale connects, as at login, it waits up to a minute, then serves on loopback alone with a card saying the phone cannot reach it; once Tailscale is connected, `launchctl kickstart -k gui/$(id -u)/ai.freeside.daemon` restarts it on the Tailscale address. The iOS target permits cleartext HTTP only for that tailnet CIDR through its committed Info.plist; App Transport Security continues to protect every other destination. Prefer HTTPS once the daemon has a first-class HTTPS endpoint, but do not substitute a MagicDNS hostname today: the scoped exception deliberately covers only the numeric tailnet range. The Mac app running on the daemon's own host is a special case: when its paired address is a Tailscale IP assigned to this Mac, it sends requests to `127.0.0.1` at the same port, because the daemon also serves the API there and a host VPN can drop the machine's traffic to its own Tailscale address; the paired URL stays the app's identity, so this does not re-pair.

**Pairing.** `--server-url` cannot be written to an iOS app's preferences from the host, so it is passed after `devicectl`'s `--` application-argument separator as `-FreesideServerURL` on the first launch; that is why it requires `--launch` or `--launch-only`. If a first personal-team launch is rejected before the certificate trust step, trust the certificate, then retry only the launch, without another build, as `./scripts/install-ios-app.sh --device '<name>' --server-url '<url>' --launch-only`. The launch enters live mode and shows the pairing screen: enter the code from **Pair a Device…** on the Mac (below), or run the pairing command on the daemon host and enter the code it displays. The app persists the deployment URL on-device when pairing succeeds, so later launches from the home screen (which forward no arguments) reach the same daemon with no `--server-url`. Routine updates are therefore just `./scripts/install-ios-app.sh --device '<name>'`. Because the app reads `-FreesideServerURL` only at process start, a `--server-url` launch terminates any running instance before launching, so the new URL takes effect; switching an already-paired phone to a new daemon is therefore one `./scripts/install-ios-app.sh --device '<name>' --server-url '<url>' --launch-only` run.

**Pair a Device.** On the Mac, **Pair a Device…** in the menu-bar panel, or in Settings → Devices, opens a window with a one-time code, its expiry, and the address the phone enters. The panel row shows only when the app supervises a daemon (`prod` or `dev`) and is enabled only while that daemon runs. The app gets the code by running its bundled `freesided pairing-code` against the tier's state directory, so an Xcode build, which bundles no `freesided`, shows a failure instead. The address is the daemon's own when it listens on a Tailscale address. A loopback daemon shows `http://<this Mac's Tailscale IPv4>:<port>`, which assumes Tailscale forwards that port to the daemon; with no Tailscale address the window shows the loopback URL and says only this Mac can reach it. Under **Full operator** that notice comes first, under the scope picker and in place of the phone instructions, and tells the operator to connect this Mac to Tailscale and choose **New Code**, which resolves the address again. **New Code** gets another code, and an expired one shows as expired. The Mac's own pairing screen has **Get Code**, which fills the code field the same way; it appears only when the screen points at this Mac's supervised daemon. A scope picker above the code chooses **Full operator** (the default, for the Freeside app) or **Submit only** (for `freeside-submit`, which can only submit tasks), and the line under it states what the chosen code grants before any code is shared; **Submit only** runs `freesided pairing-code` with `-scope submit_only`, and changing the scope gets a fresh code for it. With **Submit only** and an address another machine can reach, the window also shows the command to run there, `python3 -I freeside_submit.py pair --url <address>`, without the code in it; the operator types the code at that command's prompt. **Pair This Mac** pairs `freeside-submit` on this Mac with no terminal: the app gets a separate `submit_only` code, redeems it with `POST /pairing` at the daemon's `api_url`, refuses a grant that isn't `submit_only` or whose token or device id doesn't match `freeside_submit.py`'s patterns, and stores the token where the script reads it, through `/usr/bin/security -i` on stdin as the login keychain item `freeside-submit`/`default`, then writes `config.json` under `$XDG_CONFIG_HOME/freeside-submit` (when that is absolute in the app's environment) or `~/.config/freeside-submit`. The result names the device and the config path, and the earlier device when the config named another one; that device stays paired until revoked in Settings → Devices. A failure after the daemon enrolled the device names it for revocation. A code is held only in memory and dropped when its window closes: it never goes to logs, error text, preferences, the cache, or a file, and **Pair This Mac** never shows or copies its code or the token. The pairing command on the daemon host stays the way to pair with any other daemon.

**Sync-contract churn.** An additive API change needs no reinstall. When a breaking one raises the daemon's floor above the installed app's level, the app shows the update screen and must be reinstalled. On a personal team the weekly re-sign cadence makes that reinstall routine rather than a special step; on a paid team, reinstall when the update screen appears, whatever the profile's expiry.

## New Task Prompt History

On Mac, press **Up** in New Task's text area on the first visual line with no
selection to recall the selected project's most recent confirmed prompt.
Further Up/Down presses browse older/newer prompts; Down past the newest
restores your exact draft. Editing a recalled prompt makes it the current
draft. Switching projects restores the pre-browse draft. Modified arrows,
selections, and input-method composition keep their native behavior.

The live app retains up to 50 prompt entries locally across restarts, scoped
to the deployment and paired device. Consecutive identical prompts for a
project are coalesced; the oldest entries are evicted first. Mock and ephemeral
sessions keep history only in memory. Recall changes neither the project nor
the agent choices and sends nothing. Only a confirmed submission (including
a successful recovery) enters history. A history-save failure reports a
notice without changing task success.

## New Task Draft

Closing New Task without submitting keeps the draft: its text, project,
agent choices, whether the agents are open, and attachments. Escape,
Cancel, a swipe-down, and quitting all keep it, and every route into New Task
restores it. While a draft exists, a `Draft` row above Needs You shows its
project and first line in a dashed, unfilled frame, set apart by a gap so it
doesn't read as an item waiting on you; selecting it reopens the composer. A draft is
non-blank text, an attachment, or an agent choice; a project alone isn't one.

The live app keeps one draft per paired device and deployment in the same
cache directory as the prompt history (`new-task-draft-*.json`), written on
each edit and removed when the draft clears. Attachments stay in
memory only: after a relaunch the draft comes back without them, and the
composer says so until you attach something, submit, or discard. Mock and
ephemeral sessions keep the draft in memory only. The draft never reaches
the daemon.

Submit takes the draft out while the request is in flight, so a composer
reopened meanwhile can't send it twice. A created task leaves it out, and so
does a lost response, because its request may have committed and waits in
Unconfirmed submissions; a restored draft would offer to send it again. A
rejection puts the draft back, unless a new one was started meanwhile.
**Discard Draft** in the composer asks first, showing what it would clear;
**Discard** on the Draft row's menu clears it at once.
A draft-save failure shows a notice in the composer and blocks neither
composing nor submitting.

## New Task Recovery

Each Submit creates separate work, even with identical
text. Mac and iPhone save the exact command before sending. After dismissal or
restart, open **Unconfirmed submissions** from the Tasks toolbar to review
saved requests and choose **Retry**. Recovery is a separate read-only screen;
New task always opens a fresh form. Opening or reconnecting never sends a
saved request automatically. Entries belong to the paired device and daemon;
switching either does not replay another connection's commands. A failed local
save prevents sending. A request's attachments are saved with it, so Retry
uploads them again; their bytes are deleted once the request is confirmed or
rejected.

## Devices

The **Devices** toolbar button opens the list of devices paired with the
daemon: this device first, other active devices next, revoked ones apart, each
with its paired and last-seen times. Last-seen is coarse: the daemon refreshes
it at most every few minutes, and "Never" means it has recorded no request
from that device. **Revoke Access…** asks for confirmation that names the
device and says what revoking it does. Revoking this device (**Revoke and Sign
Out**) signs the app out: once the daemon confirms, the stored credential is
deleted and the app returns to pairing, which takes a new code from the
daemon's host (on the Mac, **Get Code**). On the Mac, **Pair a Device…** beside **Refresh**
opens the Pair a Device window (see Pair a Device under
[Installing on an iOS Device](#installing-on-an-ios-device)).
Each active device has a **Notifications** switch on its own line, and any
paired device can turn any active device's notifications on or off (see
[Phone Notifications](#phone-notifications)).

## Phone Notifications

Freeside notifies the iPhone through [ntfy](https://ntfy.sh). The daemon
publishes to a topic that belongs to one paired device, the ntfy app shows the
notification, and tapping it opens Freeside. Freeside has no Apple push channel
of its own in Phase 1, so the ntfy app is what listens while Freeside is
closed.

**What notifies.** Notifications are off for every device until someone turns
them on: in Settings, under **Notifications** for this device or **Devices**
for any device. The daemon then notifies the device once for each item opened
after its switch went on, within a few seconds of the item appearing. It sends
nothing for an item created before the device paired or before its switch went
on, nothing for a snoozed proposal until its snooze ends, and no reminder for
an item that stays open. A send that fails is retried up to six times over
about half an hour, unless the device is turned off meanwhile; the inbox shows
the item either way.

Set a phone up once. Turn its notifications on in Settings under
**Notifications**; these steps appear there, below the switch:

1. Install the ntfy app on the iPhone and allow its notifications. The steps
   link its App Store page.
2. In the ntfy app, add a subscription and paste the topic that **Copy Topic**
   copies. When the daemon publishes to a server other than ntfy's own
   `https://ntfy.sh`, the steps show that server: turn on **Use another
   server** in the ntfy app and enter it.
3. Tap **Send Test Notification** to ask the daemon to send one test
   notification to this phone (limited to once every 30 seconds per device).
   Against an older daemon that doesn't advertise `device_test_notification`,
   or from the daemon's host without the phone in hand, run
   `freesided notify-test -state-dir /path/to/daemon-state` instead.
4. Tap the notification on the phone. Freeside opens on the inbox, and the
   steps' **Notification opened** row changes from "Never" to the time
   (ntfy accepting the test notification doesn't change it).

- **Notification opened is an observation.** The phone records when it opens
  a notification's link, per pairing, in its own preferences. Any app on the
  phone can open such a link, and so can a notification sent before the phone
  paired again, so the row says one was opened here, not that ntfy delivered
  it under this pairing.
- **ntfy cannot be subscribed for you.** The ntfy iPhone app takes no link
  that would add a subscription, so the topic is pasted by hand.
- **The topic is a secret.** Whoever has it can read this phone's
  notifications. The paired phone copies it and never draws it, and the
  daemon never logs or prints it. A notification carries no task content: a
  generic title, the item's type, and a link that names the item.
- **Server.** The daemon publishes to `https://ntfy.sh` unless it is started
  with `-ntfy-url`. A self-hosted ntfy server must set
  `upstream-base-url: "https://ntfy.sh"` before it can reach an iPhone: iOS
  delivers instant notifications only through ntfy.sh's Apple push connection.
  ntfy documents that the upstream receives a poll request with the message ID
  and a hash of the topic, not the notification.
- **A link only shows something.** `freeside://inbox` opens the inbox, and
  `freeside://attention/items/<id>?channel=ntfy&attempt=<n>` opens one item's
  card after reporting that its notification was opened. Any app on the phone
  can open such a link, so a link never carries a decision, and the app
  ignores every other form. A link to an item that is already resolved opens
  its card in its current state, with no enabled action.
- **iPhone only.** The Mac app registers no link scheme and shows no topic.

## Capturing screenshots

The launch inputs above make a capture run deterministic end to end: no System Settings mutation, no accessibility scripting, no clicking. The only host permission involved is Screen Recording for the invoking terminal (a one-time grant `screencapture` prompts for). `-ApplePersistenceIgnoreState YES` skips AppKit saved-state restoration so the window opens at the scene default (960×640) regardless of how it was last resized.

```sh
# Build once; any derived-data path works.
xcodebuild -project Freeside.xcodeproj -scheme FreesideMac \
  -destination 'platform=macOS' -skipPackagePluginValidation \
  CODE_SIGNING_ALLOWED=NO -derivedDataPath /tmp/freeside-dd build
APP=/tmp/freeside-dd/Build/Products/Debug/FreesideMac.app

# One pass per appearance: launch pinned, find the window by owner
# name (the Debug app's name is "Freeside Ephemeral"), capture it by id, quit.
open -n "$APP" --args -ApplePersistenceIgnoreState YES \
  -FreesideMock YES -FreesideColorScheme light -FreesideContrast standard \
  -FreesideSelect item-system_health
sleep 3
WID=$(swift -e 'import CoreGraphics
let windows = CGWindowListCopyWindowInfo(
    [.optionOnScreenOnly, .excludeDesktopElements], kCGNullWindowID
) as? [[String: Any]] ?? []
for w in windows where w[kCGWindowOwnerName as String] as? String == "Freeside Ephemeral" {
    if let id = w[kCGWindowNumber as String] as? Int { print(id) }
}')
screencapture -l "$WID" -o light.png
sips -g pixelWidth -g pixelHeight light.png
pkill -x FreesideMac
```

Repeat for `light|dark` crossed with `standard|increased` to capture all four cuts, then compare the `sips` outputs: the set must be dimension-identical, and a mismatch means a launch picked up stray window state — re-capture rather than shipping it.

A composer sheet takes one more argument and one change to the lookup. On the Mac a sheet is a second window the app owns, so the lookup prints two ids. Either id captures the main window with the sheet over it, so take the first:

```sh
open -n "$APP" --args -ApplePersistenceIgnoreState YES \
  -FreesideMock YES -FreesideColorScheme light -FreesideContrast standard \
  -FreesideSelect item-agent_question -FreesideComposer answer_and_retry
sleep 3
WID=$(swift -e 'import CoreGraphics
let windows = CGWindowListCopyWindowInfo(
    [.optionOnScreenOnly, .excludeDesktopElements], kCGNullWindowID
) as? [[String: Any]] ?? []
for w in windows where w[kCGWindowOwnerName as String] as? String == "Freeside Ephemeral" {
    if let id = w[kCGWindowNumber as String] as? Int { print(id) }
}' | head -1)
screencapture -l "$WID" -o composer-light.png
pkill -x FreesideMac
```

### Iterating on a Visible Change

Look at a change through selected renders, check and record only the surface
family it touches, and run the full app test suite once before push. The
`surfacesMatchRecordedPixels` pass compares the 36-key smoke set
(`ScreenshotRegressionTests.smokeKeys`, spanning all 17 named families across
light and dark surfaces, contrast, and `large`, `xxxlarge`, `ax1`, and `ax5`),
while `makeSurfaces(at:)` still builds every primary surface across all 17
families for selected renders and the accessibility insertion pass. Each
family's digests live in its own flat resource file,
`Tests/FreesideCoreTests/Resources/ScreenshotDigests-<family>.json` (mapped by
longest dash-delimited prefix in `Tests/FreesideCoreTests/ScreenshotFamilies.swift`):

| Family | Covers |
| --- | --- |
| `decision-spec-approval` | Specification approval cards and image-attachment specimen |
| `decision-review-dispute` | Review dispute cards |
| `decision-final-review` | Ready-for-final-review cards and 4b survey frames |
| `decision-review-findings` | Finding adjudication, diminishing returns, configuration, and contradiction cards |
| `decision-proposals` | Agent question, effect proposal, and task proposal cards and revision sheets |
| `decision-status` | Execution failure, system health, publish blocked, stall, feedback, banner, and newer-type cards |
| `task-page` | Task detail pages |
| `task-holds-stops` | Task hold callouts, hold rails, and stop states |
| `task-stages` | Task stage rows, history, progress, approval, published, external/legacy review, and style specimens |
| `run-review` | Run review sections, review evidence, and review output |
| `run-timeline` | Run timelines and agent transcript sheets |
| `inbox-list` | Unified list, unattended-stopped notices, task rows, inbox states, freshness banners, and project filter |
| `composers` | New Task sheet, message and discuss composers, conversations, answer-and-retry, and consequence sheets |
| `readers-controls` | Prompt and specification readers, attachment reader/states, card style, choice list, and segmented control |
| `settings-routing` | Agents/routing pane, workflow policy pane, and role picker |
| `settings-usage` | Usage window and its iPhone page, work-hours status, and system health pane |
| `settings-general` | Settings shell, devices, notifications, daemon, pairing, Pair a Device, menu panel, compatibility refusal, and revoked pane |

1. **While iterating, render only the surfaces the step touches,** and look
   at those images:

   ```sh
   # From the repository root. Prints the path of each PNG it wrote.
   bash app/scripts/render-surfaces.sh /tmp/renders decision-system_health
   FREESIDE_RENDER_SIZES=large,ax5 \
     bash app/scripts/render-surfaces.sh /tmp/renders decision-system_health message-composer
   ```

   A surface is any primary-surface name built by
   `ScreenshotRegressionTests.makeSurfaces(at:)` (including surfaces outside
   the 36-key smoke manifest), or a dark name with no builder of its own. Such
   a name is drawn from its light surface in dark: the requested name with
   `-dark` removed, or with `-dark` replaced by `-light`. So
   `message-composer-dark` draws `message-composer`, and `card-style-dark`
   draws `card-style-light`. A name that matches neither fails. Add a dark
   builder only when the smoke set names the dark surface, when its content or
   framing differs from the light one, or when it has no light surface.
   `FREESIDE_RENDER_SIZES` defaults to `large` and takes all six suite sizes
   (`xsmall`, `large`, `xxxlarge`, `ax1`, `ax3`, `ax5`). The script wraps the
   probe described under
   [Screenshot Regression Determinism](#screenshot-regression-determinism),
   which rejects the manifest's supplemental fixtures. It names each key the
   probe rejected and fails when any image is missing, refuses
   `FREESIDE_RECORD_SCREENSHOTS=1`, and never compares or records a digest.
   Run only the affected test suites next to it, from `app/`:
   `swift test --only-use-versions-from-resolved-file --filter '<SuiteA>|<SuiteB>'`.
   An agent in a cordoned run adds the settings in
   [Building as a Cordoned Writer](#building-as-a-cordoned-writer).

2. **Check one or more families directly** with `FREESIDE_SCREENSHOT_FAMILY`
   (comma-separated family names). From `app/`:

   ```sh
   FREESIDE_SCREENSHOT_FAMILY=settings-general \
     swift test --only-use-versions-from-resolved-file \
     --filter ScreenshotRegressionTests/surfacesMatchRecordedPixels
   ```

   An empty or unknown family selection fails, and combining
   `FREESIDE_SCREENSHOT_FAMILY` with `FREESIDE_SCREENSHOT_SHARD` fails. Any
   family file that fails to decode (including one with merge-conflict markers)
   fails a comparison run loudly. Unset, the full matrix runs every family.

3. **Record only the families you changed, once per render-changing commit.**
   Every commit stays green, so each commit that changes pixels carries its own
   family digest update. Review the changed images first, then use
   `app/scripts/record-screenshots.sh` from the repository root:

   ```sh
   # Record and verify one or more families in the current tree:
   bash app/scripts/record-screenshots.sh settings-general
   bash app/scripts/record-screenshots.sh settings-general composers

   # Replay recording across every commit since origin/main, amending only
   # the selected family digest files:
   bash app/scripts/record-screenshots.sh --each-commit origin/main settings-general
   ```

   Recording writes only the selected families' files and only when a file's
   encoded bytes change (a no-op recording leaves every tracked resource
   byte-identical, and a failed render leaves every file untouched). It never
   decodes the selected families' own files as expected baselines, so a family
   file with merge-conflict markers can be re-recorded cleanly while unselected
   family files still validate. The script stops on the first failure, never
   force-pushes, stashes, or resets, and preserves unrelated work.

4. **Resolve digest-only rebase conflicts with `--resolve`.** When rebasing two
   branches that touched the same family stops with conflicts only in
   `ScreenshotDigests-<family>.json` files, re-record and stage just the
   conflicted families from the repository root, then continue the rebase:

   ```sh
   bash app/scripts/record-screenshots.sh --resolve
   git rebase --continue
   ```

   `--resolve` refuses and touches nothing when any non-digest path (such as a
   source file) is unmerged; resolve source conflicts by hand first. It never
   continues the rebase automatically.

5. **Then run the full suite once, before push.**
   `bash scripts/check.sh app test` compares every family's digests and runs
   the rest of the app tests (including the mounted countdown pairs and the
   full accessibility insertion pass). It comes after recording because a
   change that moves pixels fails the comparison until its digests are
   recorded.

CI renders the matrix as two slices beside the other suites (see the
Swift build cache under [Build and test](#build-and-test)).
`FREESIDE_SCREENSHOT_SHARD=<index>/<count>`, with a zero-based index,
selects one slice: every `count`th key of the sorted manifest. A slice
compares only its own keys, and slice 0 also renders any smoke key the
manifest lacks and runs the whole-matrix checks against the manifest.
Recording refuses a slice. The same selector splits the accessibility
insertion pass (`insertingASurfaceUnderAnAssistiveClientDoesNotRecurse`)
by sorted light surface name, so a slice inserts only its own surfaces;
CI runs each slice's share of both, and slice 0 alone runs the suite's
other tests. To run one slice of either locally, from `app/`:

```sh
FREESIDE_SCREENSHOT_SHARD=0/2 swift test --only-use-versions-from-resolved-file --filter ScreenshotRegressionTests/surfacesMatchRecordedPixels
FREESIDE_SCREENSHOT_SHARD=1/2 swift test --only-use-versions-from-resolved-file --filter ScreenshotRegressionTests/insertingASurfaceUnderAnAssistiveClientDoesNotRecurse
```

### Screenshot Regression Determinism

The macOS package tests compare exact dimensions-plus-RGBA digests for the
36-key smoke set spanning all 17 families across light and dark surfaces,
desktop and phone widths, standard and increased contrast, and Dynamic Type
sizes `large`, `xxxlarge`, `ax1`, and `ax5` (the rule is
`ScreenshotRegressionTests.smokeKeys`). Capture draws through
`ImageRenderer.render` into an explicit sRGB bitmap; comparison and recording use that same path. Explicit
contrast is scoped in memory, and screenshot disclosure preferences use
separate temporary suites. Ordinary launch inputs and host contrast behavior
remain unchanged.

To reproduce order and process-isolation checks without changing a baseline:

```sh
# From the repository root; OUTPUT must be a new directory.
bash app/scripts/check-screenshot-determinism.sh --probes-only /tmp/screenshot-probes
```

For the fixed-commit stress experiment, commit the implementation first and
provide another checkout for concurrent builds:

```sh
bash app/scripts/check-screenshot-determinism.sh /tmp/screenshot-stress /path/to/load-checkout
```

Use the same implementation for every simultaneous screenshot process.
Older versions write shared `FreesideContrast` preferences and can change the
fallback input while this version draws a surface with no explicit override.
Keep those legacy screenshot runs stopped during the experiment. Ordinary
builds are the intended concurrent load.

The script keeps commands, environment metadata, timestamps, every exit status,
and complete logs. It checks selected keys individually, in reversed order,
after extra fixture construction, and after extra rendering. It runs opposite
contrast captures simultaneously with separate scratch builds and output paths.
The full experiment also runs `bash scripts/check.sh app test` five times
without background builds and five times alongside recorded release builds.
The script checks for external builds before each quiet run and samples the
process tree once per second during it, excluding that test command's own
build children. An observed external build invalidates the quiet run. Keep
that checkout and the host free of other builds for the entire quiet phase.
Opposite-contrast rendering intervals must overlap. During each loaded run,
at least one capture must overlap an observed compiler from its load build;
the script samples those build processes every 100 ms. Command startup alone
does not establish either overlap. Any failure makes the experiment fail. It never
retries failures or records baselines. `FREESIDE_DETERMINISM_RUNS=1` is useful
for a smoke check but does not satisfy the five-plus-five requirement.

For a narrow diagnostic, set `FREESIDE_SCREENSHOT_PROBE_KEYS` to comma-separated
primary-surface manifest keys (supplemental fixtures are not supported by the
probe), set `FREESIDE_SCREENSHOT_OUTPUT` to a separate directory,
and run `swift test --package-path app --filter
ScreenshotRegressionTests/probeScreenshotDeterminism`. The optional
`FREESIDE_SCREENSHOT_PROBE_MODE` is `selected` (the default), `reverse`,
`construct`, `render`, `prefix`, or `contrast`. Every mode constructs the
ordinary fixture set and builds the view of each surface it renders;
`construct` adds another set and builds its views unrendered, while `render`
also draws that extra set before the selected keys. `prefix` renders the ordinary fixtures preceding
the first selected key. `FREESIDE_SCREENSHOT_PROBE_REPETITIONS` repeats selected
captures and checks that their digests agree. Sample diagnostics include the key, dimensions,
and digest. A diagnostic subset refuses `FREESIDE_RECORD_SCREENSHOTS=1` and
cannot replace the full manifest. `FREESIDE_SCREENSHOT_TRACE=1` adds the same
sample diagnostics to a complete matrix run. `scripts/render-surfaces.sh`
wraps the `selected` mode for everyday use
([Iterating on a Visible Change](#iterating-on-a-visible-change)).

`FREESIDE_PAIRING_PROBE_REPETITIONS` repeats the four mounted countdown pairs
after the complete matrix in the same process. Its default is one; a diagnostic
value such as `500` stops at the first mismatch and retains both images in
`FREESIDE_SCREENSHOT_OUTPUT`, along with clock bounds and pixel digests.
It does not retry a failed pair or reduce the ordinary matrix.

The `contrast` mode precedes each selected capture with an Increased Contrast
capture of the same surface. `FREESIDE_SCREENSHOT_PROBE_CONTRAST` can force
`standard` or `increased` for selected diagnostic captures. Trace output also
records capture start/end timestamps, the explicit contrast, current launch/defaults fallback, and host
contrast at each sample boundary; it does not establish their values during
an earlier capture.

Baseline recording requires the designated host and reviewed images. The host
is the development Mac on macOS 27.2 with Xcode 27.2, named by
`baselineOperatingSystemKey` (`macOS-27.2`) in `ScreenshotRegressionTests.swift`.
The key holds the major and minor version, so a patch update still records.
Recording refuses any other minor version, a hosted runner, and a sharded run
(`FREESIDE_SCREENSHOT_SHARD`), while accepting `FREESIDE_SCREENSHOT_FAMILY` to
record selected families or unset to record all families.
CI compares on the `xcode-27` image with Xcode 27.2
(`.github/workflows/convergence-ci.yml`), whose build was 27B48 when the Mac's
27B52 recorded this baseline.

**Override tier and stale-override check.** `ScreenshotDigestOverrides.json`
stays a single file (currently `{}`) holding optional hosted-runner overrides
layered on top of the per-family universal baselines. Recording writes only the
universal baselines in `ScreenshotDigests-<family>.json`; local pixels never
establish or update a hosted-runner override. When a recording changes a key
(or re-records an unreadable conflicted family file containing a key) that has
an entry under any OS key in `ScreenshotDigestOverrides.json`, the recording
run fails after writing and names every such key. To update or remove a stale
override, push the updated universal baseline, inspect the hosted runner's
`screenshot-mismatches` artifact from the CI run to verify the rendered pixels,
and copy any still-needed runner digests from the CI job report (or remove the
entry when the runner matches the universal baseline).

After the host's next minor OS update, recording refuses until someone re-pins
it. Change the key and the guard test beside it, then record every family:

```sh
bash app/scripts/record-screenshots.sh --all
```

A recording with no diff needs nothing else. A recording with a diff is a full
re-baseline: CI has to agree with it, so review the new renders against the
runner's `screenshot-mismatches` artifact, move CI to a matching image and
Xcode in `convergence-ci.yml`, `app-ci.yml`, and `swift-build-cache.yml`,
and confirm both screenshot slices pass with `ScreenshotDigestOverrides.json`
still `{}`.

A mismatch writes its render under `freeside-screenshot-regressions/<run-id>/`
in the temporary directory unless `FREESIDE_SCREENSHOT_OUTPUT` is set, and the
failure message names that exact file. CI uploads the parent directory as the
`screenshot-mismatches` artifact, which holds one `<run-id>` folder per slice.

## Measuring Performance

Freeside measures client performance with Apple's built-in tools and no extra
SwiftPM dependencies: `OSSignposter` intervals in `FreesideModel` and
`FreesideCore`, an opt-in `XCTMetric` suite for headless model work, and a
macOS `xctrace` wrapper that turns a trace into bounded JSON. Neither the
`XCTMetric` suite nor the `xctrace` wrapper runs in `scripts/check.sh` or CI.
See [`docs/performance.md`](../docs/performance.md) for the integrity guards
and noise discipline.

### Signposts

`FreesideSignposts` in `Sources/FreesideModel/Signposts.swift` emits intervals
under subsystem `ai.freeside.app` when `os` is available, and compiles to a
no-op on Linux. View signposts run only from `.task` and `.onChange` helpers,
never inside a `var body` getter or `@ViewBuilder` function.

| Category | Interval | Source |
| --- | --- | --- |
| `sync` | `bootstrap.fetch` | `SyncCoordinator.bootstrap()` (`getSyncBootstrap()`) |
| `sync` | `bootstrap.validate` | `SyncCoordinator.bootstrap()` (`ConversationContractValidation.validate`) |
| `sync` | `bootstrap.adopt` | `SyncCoordinator.bootstrap()` (`adopt(_:)`) |
| `sync` | `heartbeat` | `SyncCoordinator.performHeartbeat(announced:)` |
| `cache` | `cache.load` | `CoalescingCacheStore.load()` (wraps `queue.sync`, so it includes waiting behind an in-flight coalesced write) |
| `cache` | `cache.write` | `CoalescingCacheStore.drainPendingSnapshots()` |
| `transcript` | `transcript.parse` | `LiveTranscriptBuffer.presentation(format:)` |
| `view` | `list.loadTimeline` | `UnifiedListView` row `.task(id:)` timeline load |
| `view` | `list.repairSelection` | `UnifiedListView.repairSelection(previouslyOpen:)` |
| `view` | `taskPage.restorePlace` | `TaskPageView.restorePlace()` |
| `view` | `runTimeline.refresh` | `RunTimelineView` run-timeline `.task(id:)` refresh |
| `view` | `runTimeline.refreshTask` | `RunTimelineView` task-timeline `.task(id:)` refresh |

### Headless Model Benchmarks

`Tests/FreesidePerformanceTests/` measures seeded, offline 200-task, 200-run
workloads: full `SyncCoordinator.bootstrap()` through `MockServer`, standalone
bootstrap JSON decoding, `UnifiedList` construction, coalesced
`CoalescingCacheStore` disk writes, and incremental `LiveTranscriptBuffer`
parsing. The target uses `XCTestCase` rather than Swift Testing because
`XCTMetric` and `measure(metrics:)` exist only on XCTest.

Every test skips unless `FREESIDE_APP_PERF_TESTS=1` is set, so default
`scripts/check.sh app test` and convergence runs stay unaffected. Run the suite
on macOS from `app/`:

```sh
FREESIDE_APP_PERF_TESTS=1 swift test --filter FreesidePerformanceTests
```

Each case reports `XCTClockMetric`, `XCTCPUMetric`, and `XCTMemoryMetric`
measurements and asserts only that the fixture completed its work, with no
timing thresholds. `XCTOSSignpostMetric` is omitted: on a non-admin macOS
account without log-store read access (where `log show` is refused), it
printed nothing under either `swift test` or `xcodebuild test`. Use `xctrace`
below to collect `OSSignposter` intervals.

### macOS `xctrace` Wrapper

`app/scripts/perf-xctrace.sh` runs the selected `FreesideMac.app` with
`-FreesideMock YES`, exports the signpost and hitch tables, and runs
`python3 -I app/scripts/perf-xctrace-summary.py` to write `<out>/summary.json`.
Use a logged-in macOS desktop with Xcode, Developer Mode, and unified log
access. Build under Xcode's DerivedData directory so Launch Services can
register the app. On the live test Mac, the app under `/tmp` failed to
register. Run from the repository root:

```sh
dd_path=$(mktemp -d "$HOME/Library/Developer/Xcode/DerivedData/FreesideTrace.XXXXXXXX")
xcodebuild -project app/Freeside.xcodeproj -scheme FreesideMac \
  -destination 'platform=macOS' -skipPackagePluginValidation \
  CODE_SIGNING_ALLOWED=NO -derivedDataPath "$dd_path" build
bash app/scripts/perf-xctrace.sh \
  --app "$dd_path/Build/Products/Debug/FreesideMac.app" \
  --scenario list \
  --out /tmp/perf-list \
  --duration 5 \
  --top 20
```

- **Process selection:** Xcode 27.2 can resolve `xctrace record --launch`
  to a different installed copy even with an absolute path. The wrapper
  starts the supplied executable suspended, attaches by PID, and resumes it
  on the recorder's start notification so startup is captured. It stops
  and reaps its own mock process when recording finishes.
- **Scenarios:** `list` (`-FreesideMock YES`), `task-page`
  (`-FreesideMock YES -FreesideSelect task-campaign-freeside-ready`), and
  `run-timeline` (`-FreesideMock YES -FreesideSelect run-freeside-657`). Every
  launch also passes `-ApplePersistenceIgnoreState YES`.
- **Output directory:** `--out` must be a new path; the wrapper writes
  `trace.trace`, `record.log`, `toc.xml`, exported XML tables, and
  `summary.json` inside it, and writes nothing outside it.
- **Template and recording errors:** When `Animation Hitches` is available, the
  wrapper records with `--template 'Animation Hitches' --instrument os_signpost`
  (falling back to `--instrument os_signpost` otherwise). If `record.log`
  reports `* [Error]` lines or `Recording failed with errors`, the wrapper
  prints the issue lines to stderr, writes no `summary.json`, and exits
  non-zero. On a non-admin macOS account without log-store read access (where
  `log show` is refused), `xctrace record` with `os_signpost` was observed to
  fail with `Fatal logging system error: The log archive is corrupt or
  incomplete and cannot be read`.
- **JSON schema (`freeside-perf-xctrace/v1`):** `summary.json` carries
  `schema`, `subsystem` (`ai.freeside.app`), `top_limit` (default 20, capped at
  100), `environment` (`git_sha`, `os_version`, `hardware_model`,
  `build_config`, `scenario`; `git_sha` is `HEAD` of the checkout the wrapper
  runs from, not read from the `--app` bundle), `intervals` (top-N groups
  sorted by total duration with `category`, `name`, `count`, `total_ms`,
  `mean_ms`, `p50_ms`, `p95_ms`, and `max_ms`), and `hitches`. A sentinel
  in the end-process column marks an unfinished interval. The parser excludes
  it even when the trace reports a duration up to the cutoff. When the trace
  exposes a `hitches` table, `hitches` reports `available: true`, `count`,
  `total_ms`, `max_ms`, and `top`; when no hitch table is available on macOS,
  `hitches` reports `{"available": false, "reason": "..."}` instead of failing.
- **Parser regression suite:** `scripts/test-perf-xctrace.sh` exercises
  `perf-xctrace-summary.py` against embedded XML fixtures on both macOS and
  Linux and runs under `bash scripts/check.sh scripts suites`.

## Structure

- `Freeside.xcodeproj` contains the two application targets. Both consume the local `FreesideCore` Swift package product.
- `Sources/FreesideAPI` owns the generated client surface, the stateful mock server and its transport, and the per-type attention fixtures. Apple Swift OpenAPI Generator produces tracked client and type source in `GeneratedSources/` from the schema mirror in that target.
- `Sources/FreesideModel` holds the code that needs no Apple UI framework, so it builds and tests on Linux: the app session, the inbox and cache stores, the sync coordinator, device identity and the credential-store protocol, the decision, devices, pairing, task-submission, task-stop, and navigation models, the preferences, the launch inputs, and the display and presentation types the views read.
- `Sources/FreesideCore` contains the SwiftUI views and the platform glue, and builds on Apple platforms only. It depends on `FreesideModel` and re-exports it, so the app targets and the views import `FreesideCore` alone. `DesignLanguage.swift` holds the §15 tokens, faces, and shared chip, banner, and button styles; `Fonts/` carries the bundled OFL faces (see its README; `scripts/instance-serif-font.sh` regenerates the serif instance). The Apple-only adapters the models take as parameters (the Keychain store, network reachability, URL opening, accessibility announcements) live here as extensions that supply the models' defaults. The claim-text Markdown reader (`SpecificationMarkdown`) and the decision-summary and finding presentations built on it stay here too, because `AttributedString`'s Markdown parser exists only in Apple's Foundation.
- `Apps/macOS/FreesideMenuMark.png` is the menu-bar template source, rendered from the one-color A1 Taper mark `Apps/macOS/FreesideTaperMono.svg` by `scripts/generate-menu-mark.sh` with every shape kept, the satellite included. The prod look tints it with the label color, and the dev look (`FreesideEnvironment.look`, which maps `dev` and `ephemeral` to dev) draws it black on a safety-yellow tile. The mark stays one size in every state. While the status dot shows, it takes the satellite's place: both looks cut a clear ring around it, so it never touches the mark or the tile and stays visible over a translucent menu bar. The status item's VoiceOver label names the tier: "Freeside", "Freeside Dev", or "Freeside Ephemeral".
- `SURFACES.md` tracks what the app has to show and how far along each piece is: screens, cards, the rules every card follows, behind-the-scenes state, and the open placement questions. When a PR adds or changes something the app shows, update its line there in the same PR. It holds no design decisions.
- `Tests/FreesideAPITests` exercises the generated client through the mock server, with no network or daemon. `Tests/FreesideModelTests` holds the suites whose subjects and fixtures all live in `FreesideModel` (navigation, task submission and its recovery, notification links, the preferences, and the display and presentation types) and runs on Linux. `Tests/FreesideCoreTests` holds the suites that also reach a view or a platform default, among them the inbox, decision, decision-summary, finding, sync, session, devices, and daemon-menu model suites and the cache and credential stores, plus the screenshot suite. `Tests/FreesideTestSupport` holds the mocks and helpers both test targets share.
- `Apps/macOS/AppIcon.icon` is the single app-icon source for both application targets: the §15 A1 Taper mark with explicit default and dark appearance artwork. `Apps/macOS/Info.plist` names that adaptive resource without a static icon-file fallback. FreesideIOS references the same document from its own Resources phase (no copy), names `AppIcon` in `Apps/iOS/Info.plist`, and sets `ASSETCATALOG_COMPILER_APPICON_NAME = AppIcon` on its configurations because iOS shows the home-screen placeholder until `actool` runs with `--app-icon` and emits the `CFBundleIcons` entry SpringBoard reads.

The Icon Composer document lets the system select the appearance and own the platform mask. Both layers come from the one-color mark `Apps/macOS/FreesideTaperMono.svg`, its square centered at 74% of the icon: the default artwork in `#EEEEEB` on the neutral ink `#212120`, and the dark artwork in tawny (`#C2912E`) on the §15 Dead Channel ground (`#131416`). The generator renders the mark at 16× (12,128 px), downsamples it to 758 px with a Mitchell filter, then composites it onto the ground, because a single render left the orbit's left tip a broken hairline at Dock size. This supersampling applies to the production icon only; the development icon and the menu mark render once. Re-render both with

```sh
./scripts/generate-mac-icon.sh
```

The appearance change is palette-only. Xcode compiles the one document into each installed bundle's platform and appearance renditions. On macOS, keep the document a normal resource with `CFBundleIconName` authoritative and leave `ASSETCATALOG_COMPILER_APPICON_NAME` unset: asking the asset compiler to emit a standalone primary icon adds `CFBundleIconFile`, and Finder then prefers that static fallback over the appearance-aware catalog. That caution is macOS-only; FreesideIOS sets the setting deliberately (above), because SpringBoard needs the `actool`-generated icon.

Dev work gets its own icon, so it can't pass for prod in the Dock, Cmd-Tab, or Finder. `Apps/macOS/AppIconDev.icon` is built the same way as `AppIcon.icon`, with light and dark layers: the black mark on a safety-yellow plate inside a hazard-stripe frame. Both documents compile into the Mac app as normal resources, and `Info.plist` names the one to use through the `FREESIDE_MAC_APP_ICON_NAME` build setting: the `FreesideMac` target's `Debug` configuration (the ephemeral app) sets `AppIconDev`, and `DebugProd` and `Release` set `AppIcon`. `scripts/install-mac-app.sh dev` overrides it to `AppIconDev` and names the bundle "Freeside Dev"; the prod install keeps `AppIcon`. The `FREESIDE_MAC_DISPLAY_NAME` build setting names the build the same way, binding both `CFBundleDisplayName` and `CFBundleName`: `Debug` sets "Freeside Ephemeral", and `DebugProd` and `Release` set "Freeside", the name the prod install keeps. Re-render the dev layers from `Apps/macOS/FreesideTaperMono.svg` with

```sh
./scripts/generate-dev-icon.sh
```

`Sources/FreesideAPI/openapi.yaml` is a mechanical mirror of the repository contract at `../api/openapi.yaml`. Refreshing it and regenerating the tracked client through the pinned command plugin is one reproducible command:

```sh
./scripts/generate-api-client.sh
```

The command leaves the checkout clean when the mirror and generated client agree with the schema. Otherwise it refreshes them and exits with an error until their changes are committed. In a tree without `.git`, such as a verification room, it compares the outputs with a copy taken before regenerating instead, and fails when regeneration changed any of them. Schema changes commit the mirror and regenerated client in the same PR. Do not edit the mirror or generated output to work around a schema gap; file a `kind:contract` issue instead. With `git config core.hooksPath .githooks` set, the `pre-commit` hook runs this regeneration for any commit that stages the schema, `openapi-generator-config.yaml`, or `Package.resolved`, and refuses the commit until the regenerated output is staged.

## Build and test

Package dependencies are pinned in `Package.resolved`.

From `app/`:

```sh
./scripts/generate-api-client.sh
swift test
xcodebuild -project Freeside.xcodeproj -scheme FreesideMac \
  -destination 'platform=macOS' -skipPackagePluginValidation \
  CODE_SIGNING_ALLOWED=NO build
xcodebuild -project Freeside.xcodeproj -scheme FreesideIOS \
  -destination 'generic/platform=iOS Simulator' -skipPackagePluginValidation \
  CODE_SIGNING_ALLOWED=NO build
```

The installers build Release, which compiles each module whole, so the
compiler replaces every `some View` with its real type across files. When
one view's type grows too large, a Release build aborts with "Possible
non-terminating type substitution detected" under a `While silgen
emitFunction` line naming the view, while Debug builds and tests still
pass. `swift build -c release --target FreesideCore` reproduces it. To
measure how many substitution steps a tree needs, add
`-Xswiftc -Xfrontend -Xswiftc -max-substitution-count=<n>` and lower `<n>`
until it aborts; the dump names the largest function. Cut the type with
`AnyView` rather than raising the limit: `DecisionDetailView.card` wraps
each of its three layouts in its own `AnyView` for this reason.

`bash scripts/check.sh app build-mac`, and so app CI's `apps-mac` job
and Freeside's macOS verification, builds `FreesideMac` in the Release
configuration for `arm64` only, with the Swift optimizer off and
whole-module compilation forced on. The installers still build optimized.
`build-ios`, in app CI's `apps` job, stays on Debug and makes no debug
symbols, so the shared targets compile in both configurations. The two
run as parallel jobs because a cold Release build takes minutes on a
hosted runner. A Debug-only CI let #4882's Release crash reach `main`,
where only a later install found it. The `arm64` pin keeps the build to
one architecture, since the crash doesn't depend on it.

The Mac build's two Swift settings go together.
`SWIFT_OPTIMIZATION_LEVEL=-Onone` makes the build faster, but alone it
drops the package targets to per-file compilation, and the "non-terminating
type substitution" crash then goes unnoticed.
`SWIFT_WHOLE_MODULE_OPTIMIZATION=YES` keeps them whole, so the crash still
fails the build.

Five gaps remain in what CI's app builds catch:

- **Debug-only Mac code:** CI doesn't compile the `#if DEBUG` blocks in
  `Apps/macOS/FreesideMacApp.swift`.
- **Intel:** An `x86_64`-only failure waits for an install, which builds
  universal.
- **iOS-only code:** `build-ios` stays on Debug, so a Release-only failure
  in an `#if os(iOS)` block waits for a device install.
- **Optimized code:** An optimizer crash, or an error that only optimized
  code generation raises, first shows in an installer or release build.
- **iOS debug symbols:** A failure in `dsymutil` or in emitting debug info
  first shows in a developer or installer build.

On Linux, `Package.swift` declares only `FreesideAPI`, `FreesideModel`, and
their tests. `bash scripts/check.sh app linux` from the repository root
builds and tests those targets, as CI's `linux` job does inside the
`swift:6.3` image. To run it locally in that image with Apple's
`container` (`docker run` takes the same arguments), give the VM more than
its default 1 GB of memory, which the test build needs:

```sh
container run --rm -m 8G -v "$PWD":/work -w /work docker.io/library/swift:6.3 \
  bash scripts/check.sh app linux
```

CI's SwiftPM mirror cache holds only the bare git clones SwiftPM checks
the pinned dependencies out from (the `repositories/` directory of its
shared cache), never `app/.build` or DerivedData: compiled output keyed on
`Package.resolved` alone could let a stale artifact register as a pass,
while a clone cannot, because
`Package.resolved` still decides the checkout and everything is compiled in
the job. Its key is `swiftpm-mirror-v1-<hash of app/Package.resolved>`,
with no OS or toolchain in it, because bare clones are the same on every
platform. App CI's `generate` job, on the Ubuntu host, writes it on a push
to `main` that touches app CI's paths. On hosted macOS, `convergence`,
app CI's `apps` and `apps-mac`, and the scheduled Swift writer only
restore it.
`generate` also only restores it on PRs, since a PR's save would be visible
to that PR alone. Each job caches the workspace-relative `.swiftpm-mirror`
and links it into the platform's SwiftPM cache directory, because
`actions/cache` shares an entry only between jobs that pass the same
`path` and compression (#2273). To retire it, remove the restore, link,
and save steps from these five jobs, then delete each `swiftpm-mirror-` key that
`gh cache list --repo freeside-ai/freeside` lists with
`gh cache delete --repo freeside-ai/freeside <key>`.

CI caches `app/.build`, including the test bundle. On an exact hit,
`convergence` skips compilation for PRs without app tests (#2291).
The key is
`swift-build-v3-<os>-<arch>-<image OS>-<Xcode build>-<toolchain>-<app/ tree>`.
Both writers and the reader use `$ImageOS`. When it is empty, a self-hosted
runner uses `self-hosted-macos-<productVersion>` from `sw_vers`. A hosted
runner with no image fails the job. The key omits `$ImageVersion` because
weekly image updates often keep the same Xcode. It includes the pinned
Xcode's `xcodebuild -version` build number, the `swiftlang-` token from
`swift --version`, and `git rev-parse HEAD:app` for names, modes, and
contents. Keep each writer's Xcode aligned with the reader on its runner.
The pin also keeps screenshot rendering and swift-format consistent.

App CI warms `fleet-mini` on app-path pushes to `main` with
`/Applications/Xcode.app`. Independently, `swift-build-cache.yml` warms
`xcode-27` every four hours from the default branch with
`/Applications/Xcode_27.2.app`. Both look up the exact key without
downloading it. On a miss, the hosted writer restores and links the SwiftPM
mirror, which only app CI's `generate` job saves. Both writers build with
tests through `scripts/swift-fixed-env.sh` on a miss and then run
`scripts/swift-build-warm.sh save app`. The hook writes
`app/.build/source-times.tsv`, each tracked `app/` file's modification time
and SHA-256 as the build saw them (`scripts/swift-build-times.py record`),
copies SwiftPM's manifest cache into the entry, and prunes what SwiftPM
regenerates. The `convergence` job restores the entry, falling back to the
newest entry for the same image, Xcode, and toolchain when the tree's own is
absent; the key's `v3` prefix keeps that fallback from matching an entry
without the record. After a fallback restore, and after an exact hit when
the app tests run, `scripts/swift-build-warm.sh restore` gives each file
whose content matches the record its recorded time back and restores the
manifest cache, so SwiftPM recompiles only what changed; a changed or new
file keeps its checkout time and is rebuilt. On an exact hit every file
matches, so nothing recompiles. When the entry has no usable record, the job
deletes the restored build and builds cold. Every `swift build` the job runs,
with or without the app tests, goes through the same fixed environment
(`CONVERGENCE_FIXED_SWIFT_ENV`, `scripts/run-convergence.sh
--fixed-swift-env`), because SwiftPM keys its manifest cache on the whole
environment. The `swift test` runs keep the job's environment, so they
re-evaluate the manifests: each run carries its own variables, such as the
convergence URLs and the screenshot slice. On an exact hit for a PR without
the app component the job runs `swift test --skip-build` with no build
(`CONVERGENCE_SKIP_BUILD`, `scripts/run-convergence.sh --skip-build`); an
app PR always builds. Without an exact hit, a PR without the app component
builds only `FreesideConvergenceTests`
(`swift build --target FreesideConvergenceTests`), the target that holds both
suites that job runs, and leaves every other test target uncompiled (#5053).
Both suites run with `swift test --skip-build --test-product
FreesideConvergenceTests`, because SwiftPM otherwise fails on the test
bundles that weren't built. The cache writers still build every test target,
since an app PR restores the same entry.

After a merge, hosted PRs may wait until the next successful scheduled
save for an exact hit. A canceled mini build waits for the next qualifying
push. PRs rebuild incrementally if a compatible entry exists and build cold
otherwise, including after an image, Xcode, or toolchain change. By default,
pruning keeps the two newest `main` builds per OS, architecture, and pool
(`self-hosted-` images versus all others), across versions within a pool.
Restore still requires the same image, Xcode build, and toolchain.

CI builds the bundle without debug info (`-debug-info-format none` in both
writers and the `convergence` job's `CONVERGENCE_NO_DEBUG_INFO`,
`scripts/run-convergence.sh
--no-debug-info`), which saves build time (#3292): assertion failures keep
their source locations, which Swift Testing records through macros, but a
crash backtrace in CI loses its line numbers. Local runs keep debug info.
Change build flags in both writers and the reader together and bump
`swift-build-v3` so an old bundle cannot run with different flags. Update
`app-ci.yml`, `swift-build-cache.yml`, and `convergence-ci.yml` under
`.github/workflows/`, plus `scripts/prune-actions-caches.py` and
`scripts/test-prune-actions-caches.sh`.

CI's Linux Swift build caches hold `app/.build` for app CI's `linux` job
(`FreesideModel`) and `app/CommentTools/.build` for its parallel
`comment-tools` job inside `container: swift:6.3` (#4450). Their keys are
`swift-linux-build-v1-<os>-<arch>-<platform>-<toolchain>-<app/ tree>` and
`swift-comment-tools-build-v1-<os>-<arch>-<platform>-<toolchain>-<app/CommentTools/ tree>`,
where `platform` is `$ID$VERSION_ID` from `/etc/os-release`, `toolchain` is
the parenthesized release token from `swift --version`, and the tree is
`git rev-parse HEAD:app` or `HEAD:app/CommentTools`. Both jobs separate
the `main` cold-writer path from the PR restore path: on a push to `main`,
each job runs an exact-key `lookup-only: true` check, never restores a
fallback `.build`, compiles cold, and runs `scripts/swift-build-warm.sh
save` plus `actions/cache/save@v4` only after its tests pass on a miss
(alongside its push-only `Package.resolved`-keyed SwiftPM dependency cache).
On a PR, each job restores its exact key or newest prefix fallback from
`main` and runs `scripts/swift-build-warm.sh restore` before `scripts/check.sh`,
wiping `.build` and falling back to a clean build if the hook exits `3`
(missing or unusable `source-times.tsv`). Because `swift:6.3` ships
`libpython3.12-stdlib` without the `python3` binary, the restore and save
steps install `python3-minimal` when `python3` is absent
(`devlog/2026-12-10-0001-linux-swift-warm-python-minimal.md`). To retire
either cache prefix, bump `swift-linux-build-v1` or
`swift-comment-tools-build-v1` in `.github/workflows/app-ci.yml`, its rule in
`scripts/prune-actions-caches.py`, and its cases in
`scripts/test-prune-actions-caches.sh`, then delete old entries with
`gh cache list --repo freeside-ai/freeside` and
`gh cache delete --repo freeside-ai/freeside <id>`.

CI's convergence harness cache holds the `freeside-signet-dev` and `freesided`
binaries the `convergence` job launches, so a PR that leaves `daemon/` alone
skips Go entirely there: `setup-go`, both Go caches, and both daemon builds
(#3293). Its key is `convergence-harness-v2-<os>-<arch>-<daemon/ tree>`, where
the tree is `git rev-parse HEAD:daemon`. Nothing outside `daemon/` and the
runner's macOS toolchain decides the binaries: `daemon/go.mod` pins the Go
toolchain, no package in `freeside-signet-dev`'s graph has cgo files, and no
workflow sets a Go build variable. Daemon CI's `macos-main` job writes it on a
push to `main` when the key is absent, right after its build step, so a later
test failure still saves it. The `convergence` job restores it and on an exact
hit passes `freeside-signet-dev` as `CONVERGENCE_HARNESS`
(`scripts/run-convergence.sh --harness`) and `freesided` as
`EPHEMERAL_FREESIDED` (`scripts/run-ephemeral-client.sh --freesided`); its logs
print `using prebuilt freeside-signet-dev` or `building freeside-signet-dev`
and `using prebuilt freesided` or `building freesided`. A PR that changes
`daemon/` misses by construction and builds both as before. There is no
fallback key: a stale binary would test the client against old daemon behavior
and pass. Every build uses `go build -trimpath`, the flag every compiled
package in the restored Go build cache carries, so a miss links from that cache
instead of recompiling; the workflow guard pins each writer and script build's
flags equal, and a changed flag needs a prefix bump. If `macos-main` and
`convergence` ever run on different architectures, every run misses quietly,
since the key names the architecture. To retire every entry, bump the
`convergence-harness-v2` prefix in both workflows, its rule in
`scripts/prune-actions-caches.py`, and its cases in
`scripts/test-prune-actions-caches.sh`, or delete each `convergence-harness-`
key that `gh cache list --repo freeside-ai/freeside` lists with
`gh cache delete --repo freeside-ai/freeside <key>`.

On an app PR the `convergence` job builds once and then runs the screenshot
matrix as concurrent slices beside the other suites
(`scripts/run-convergence.sh --all-tests`, #2292). Each slice runs its share
of the matrix and of the accessibility insertion pass (#3291), and the job
fails when a slice log lacks the insertion pass's own pass line. Each slice
is a `swift test --skip-build --scratch-path` run on its own scratch path,
because SwiftPM holds the scratch path's lock for the whole of a `swift test`
run: concurrent `swift test` runs on one scratch path wait for each other and
save nothing. That scratch path holds a copy of
`app/.build/workspace-state.json` and symlinks to `app/.build`'s `artifacts`,
`checkouts`, and `out`, which a `--skip-build` run only reads.

To measure where that job's time goes, run
`python3 -I scripts/convergence-phases.py [--jobs N] [--scan M] [--created RANGE] [--daemon-only] [--pool POOL]`
from the repository root (#3290). It reads the newest N (default 20) successful
`convergence` jobs of one kind, prints each job's phases, then their medians
and ranges. It looks through the newest M pull request runs (default 200).
`--pool fleet-mini` or `--pool xcode-27` keeps one runner pool's jobs.

- **App PRs, the default:** the job's total, setup before the pass, harness
  build and start, package loading, `swift build`, the `app/.build` setup, and
  the test phase. The main process and slice rows are the sum of each
  process's `swift test` run summaries, so they are test time, not wall time,
  and don't add up to the test phase.
- **Daemon-only PRs, with `--daemon-only`:** first-attempt jobs that ran the
  daemon's darwin shard without the app suites, a much shorter job. It prints
  the total, setup, daemon build, harness, loading, `swift build`, the
  convergence tests, the ephemeral client suite, and the darwin shard. The
  daemon build and the darwin shard run beside the Swift steps while the
  workflow's `OVERLAP` is set, so the phases don't add up to the total. A job
  that restored an exact Swift build has empty loading and build cells.

One CI run proves nothing, because runner speed alone moved the same build
between 154 and 373 s. The script's header defines each phase's boundaries.

`swift test` compares the smoke screenshot set and runs the full accessibility
insertion pass across every light surface. While iterating on a visible
change, follow
[Iterating on a Visible Change](#iterating-on-a-visible-change) instead of
re-running it after every step.

### Building as a Cordoned Writer

A cordoned writer works in `run/worktree`. The daemon's import counts every
file the run added or changed there, ignored files included, toward a 1 GiB
limit. One app build is larger, so build products there fail the import
however small the change is. Put them in the run's own `tmp`, beside the
worktree:

- **The scripts choose the place.** `scripts/check.sh app`,
  `scripts/check.sh convergence`, `render-surfaces.sh`,
  `record-screenshots.sh`, and `generate-api-client.sh` build the app in
  `run/tmp/swift-app`, and `check.sh app comment-tools` builds in
  `run/tmp/swift-comment-tools`. They stop before Swift runs when that place
  isn't a real writable directory. An ordinary checkout keeps `app/.build`.
- **Set `APP_MACVERIFY=1` yourself.** SwiftPM's own sandbox can't start inside
  the cordon's, and the scripts never turn it off because of where they run.

```sh
# From the repository root.
export APP_MACVERIFY=1
bash app/scripts/render-surfaces.sh "$TMPDIR/renders" decision-system_health
bash app/scripts/record-screenshots.sh decision-status
bash scripts/check.sh app test
```

A `swift` command you type yourself needs both arguments, and shares the
scripts' build when it names the same scratch path:

```sh
# From app/.
swift test --only-use-versions-from-resolved-file --disable-sandbox \
  --scratch-path ../../tmp/swift-app --filter '<SuiteA>|<SuiteB>'
# From app/CommentTools/.
swift test --only-use-versions-from-resolved-file --disable-sandbox \
  --scratch-path ../../../tmp/swift-comment-tools
```

`check-screenshot-determinism.sh` and any other command that builds in the
checkout still count toward the limit. `check.sh app ephemeral` can't pass in
a cordoned run: the cordon denies the pairing socket directory its daemon
creates in `/tmp`. CI runs it.

## Testing Conventions

New app tests must catch a realistic client failure that no existing test
covers. Three shapes do not grow:

- **Screenshot digest total.** Do not grow the total number of keys across
  `Tests/FreesideCoreTests/Resources/ScreenshotDigests*.json`.
  `scripts/check.sh scripts test-guards` enforces the baseline total on every
  pull request (`daemon/README.md`, Test-growth guards).
- **Static layout and copy mirrors.** Do not write tests that restate static
  SwiftUI layout structure, labels, or copy. Inspect visual changes with
  selected renders (`app/scripts/render-surfaces.sh`).
- **Mock server and `MockContractValidation` tests.** Do not add tests of the
  in-process mock server or `MockContractValidation` beyond what
  `RealDaemonConvergenceTests` checks against a real daemon.

## Control The Supervised Daemon From A Command

The installed Mac app accepts lifecycle commands without opening a window or
adding a menu-bar item. These use the same SMAppService registration and
operator-disabled and registration-current preferences as the menu:

```sh
"$HOME/Applications/Freeside.app/Contents/MacOS/FreesideMac" daemon status
"$HOME/Applications/Freeside.app/Contents/MacOS/FreesideMac" daemon stop
"$HOME/Applications/Freeside.app/Contents/MacOS/FreesideMac" daemon start --timeout 90
```

These commands are the operator's. Since #2080 a real-work run leaves `prod`
running, so no procedure names them for a script: tests, scripts, and agents
must not touch the production label (plan §10). The one exception is a
proof session the owner delegated `prod`'s lifecycle commands to, which may
run `daemon status`, `stop`, and `start` on `prod` for that run
([plan §10](../docs/plan.md#environments-prod-dev-and-ephemeral), Rules).

Each command prints one line of space-separated `key=value` fields. For example:

```text
action=status registration=enabled health=reachable
action=stop registration=not_registered health=unreachable
action=start registration=requires_approval health=unknown error=login_items_approval_required
```

`registration` is `enabled`, `not_registered`, `requires_approval`, `not_found`,
or `unknown`; `health` is `reachable`, `unreachable`, or `unknown` if no probe
finished. A failed command also has an `error` token. Usage and configuration
errors print only `error` and diagnostic fields. Exit codes are:

| Code | Meaning |
| --- | --- |
| 0 | Start or stop reached the requested state; status found both running or both stopped. |
| 1 | Service operation failed, or status found registration and health disagreeing. |
| 3 | Login Items approval is required. A person must approve Freeside in System Settings. |
| 4 | The deadline expired. The line reports the last observed registration and health. |
| 64 | Invalid arguments. Use `daemon start`, `stop`, or `status`, optionally followed by `--timeout SECONDS`. |
| 78 | Invalid environment configuration, or an ephemeral app refusing lifecycle control. |

The default deadline is 90 seconds for each command, including status, which
outlasts the 60 seconds launchd gives a stop; the timeout accepts integers
from 1 through 3600. Start waits for registration and
health; stop waits for unregistration and failed health. A timed-out operation
may still have changed registration: read status before retrying.

The command resolves its tier exactly as the app does: `FREESIDE_ENV`, then the
bundle's tier, then the build configuration. Leave `FREESIDE_ENV` unset when
using the installed prod app. Overriding it to `dev` asks that bundle for the
dev LaunchAgent plist, which it does not contain. An ephemeral tier refuses
before constructing a service. `Freeside Dev.app` supports the same command for
its own supervised tier. A source Debug build forced to `prod` can register
its own bundle as production, just as the existing `FreesideMacProd` scheme
can; use the installed app path for these procedures.

## Style

Swift formatting and style analysis both come from the toolchain's
`swift-format` (swift-format 6.4.4, shipped with Xcode 27.2; CI pins the
matching Xcode and fails if the tool version drifts). The configuration is
`.swift-format` in this directory; the decision record is
`devlog/2026-07-20-1140-swift-style-tooling.md`. In CI the gate runs in the
convergence job (`.github/workflows/convergence-ci.yml`), the PR's one macOS
Swift job, which also runs FreesideCoreTests and the screenshot regressions
beside the convergence suite (#2248). It starts in the background after the
`swift-format` version check, so it overlaps the job's setup and build, and
a step after the convergence pass prints its result and fails the job on a
finding, even when the pass failed too (#3292). CI's drift check formats a
copy of the files under `$RUNNER_TEMP` and diffs it against the sources, so
it never writes under `app/` while the build reads it.

From `app/`:

```sh
# Check formatting and style (what CI runs):
bash ../scripts/check.sh app format
# Rewrite in place:
find Sources Tests Apps -name '*.swift' \
  -not -path 'Sources/FreesideAPI/GeneratedSources/*' -print0 \
  | xargs -0 xcrun swift-format format --in-place
xcrun swift-format format --in-place Package.swift
```

Generated OpenAPI client sources are tracked under `Sources/FreesideAPI/GeneratedSources/`.
The lint and formatting commands explicitly exclude that directory; the
generation check verifies its exact output instead of reformatting it.
Deliberate constant-input force unwraps on mock and fixture surfaces carry
`// swift-format-ignore: NeverForceUnwrap` annotations; the rule stays on
everywhere else.

### Strip and Prove Swift Comments

`CommentTools/` holds the Swift comment strip and proof, the twins of the
daemon's Go tools (AGENTS.md, Code Comments). From the repository root:

```sh
swift run --package-path app/CommentTools freeside-swift-comment-strip <file.swift>...
swift run --package-path app/CommentTools freeside-swift-comment-proof <base> <head> <path>...
```

The strip doesn't format: run the rewrite commands above on the stripped
files, commit, then run the proof between the base and that commit. What
survives, how strip removes, and how the proof decides are in
`CommentTools/README.md`. `bash scripts/check.sh app comment-tools` runs the
package's tests.

### Copyable Text

Displayed text is copyable by default (#1917): drag or double-click and ⌘C
on the Mac, long press and Copy on iOS. The default is set once per scene
root: `FreesideRootView` for every window surface and its sheets,
`DaemonMenuPanel` for the menu-bar scene, and `SettingsWindow` and
`UsageWindow` for the Mac's Settings and Usage scenes. A new view needs no modifier of its own; a new
scene sets the default at its root. Button labels, segments, and other
controls stay unselectable, as the system draws them.

A view opts out only for a reason the list below names (a new reason joins
the list), and its text stays copyable another way:

- **Rows.** `SidebarRow` turns selection off, because a selectable title
  takes the click that selects a Mac list row and the long press that opens
  the row's menu. A list item row's menu offers Copy summary, and a task
  row's offers Copy task name; the card or timeline the row opens shows the
  same text selectable.
- **Context menus.** Selectable text claims the long press on iOS for its
  own Copy, hiding a context menu over it. A view with a menu uses
  `copyMenu`, which turns selection off under the menu. The menu offers
  Copy for the text it covers, or that text is selectable elsewhere: the
  task and run timeline headers keep their ID menus, and the task name they
  cover is selectable on the task timeline. The task timeline's campaign
  headers and run-card headers carry menus that copy their exact ids; the
  same values are selectable in the page's Identifiers footer. A timeline
  row that folds its explanation is a button, so its menu copies the
  event and its reason.
- **Menu labels.** The task's menu and the card's More Actions menu turn
  selection off, because a selectable label becomes the view that answers
  for the menu button's spoken label (#2993). Their labels name a control
  and carry nothing to copy.

On iOS, selectable text also takes taps a little outside its own bounds, so a
link just above it never answers. Usage's slot link is drawn above its sentence
(`takesTapsAheadOfSelectableText`), which keeps the sentence copyable.

A spoken label on displayed text needs its own accessibility element.
Selectable text is backed by an AppKit text view. An `.accessibilityLabel`
that reaches a `Text` through a wrapper (a layout or style modifier such as
`.padding` or `.lineLimit`, a `Group`, a `Label`) makes that text view
answer for the label. When such a view is inserted while an assistive
client is reading, SwiftUI's label lookup calls itself until the stack
overflows, and the app crashes (#2993). So a text view that takes a spoken
label writes `.accessibilityElement(children: .ignore)` and
`.accessibilityAddTraits(.isStaticText)` before its `.accessibilityLabel`;
the trait keeps it a static text to assistive clients. A labelled control
(a button, a menu, a text field) does not recurse and needs neither.
`AccessibilityLabelRecursionTests` and the screenshot suite's insertion
pass catch a view that skips the element on the decision cards and on the
light screenshot surfaces; most of those surfaces draw their controls as
static stand-ins, so a new view outside them needs its own case.

## Task Cancellation Contract

`stop_task` on `/commands` accepts a paired device's task ID, project ID,
expected sync epoch, and observed task snapshot version. It persists an
immutable receipt and task fence. The task's `cancellation` field is null or
carries `requested`, `failed_to_stop`, or `confirmed` independently of lifecycle
and WIP. Exact command replay returns the original receipt and revision.
A new command is accepted when its version is between 1 and the current
revision, so unrelated revision movement no longer rejects it; a stale epoch
or a greater version returns the current task snapshot and epoch.

Open a task from Tasks on Mac or iPhone, open **Task Actions** (in the
row under the page's head on Mac, in the navigation bar on iPhone), and choose
**Stop Task…**. Confirm the task and project to stop any remaining owned work
and prevent further work.
History and existing PRs remain available. Finished or administratively
abandoned tasks can still have owned work, so their labels alone do not hide
Stop. A task with a cancellation fence shows its daemon status instead.

The client saves the exact command before sending. If delivery is uncertain,
**Pending Stops** in the Tasks toolbar keeps recovery available across navigation,
relaunch, and read-cache eviction. **Retry** on an unconfirmed Stop replays that saved
command; it never refreshes its version or epoch. Opening, syncing, or
reconnecting never sends it automatically. A stale rejection requires fresh
confirmation. A failed disk save sends nothing. Requests belong to the paired
device and daemon, independently of the existing submission and decision ledgers.

An accepted Stop awaits the runtime's bound quiescence evidence. A
`failed_to_stop` state shows the notice keyword **Unconfirmed** and the status
**Stop Unconfirmed · No New Work**: Freeside starts no new work for the task,
but hasn't confirmed that work already running has ended. A task with a run
saved before its root's first daemon or deputy start always ends there, since
the daemon can't prove what ran for it (`daemon/README.md`, Task Cancellation
Contract).
**Refresh Task Status** only reads state.
Repeating Stop does not restart provider cancellation. A late receipt cannot
replace newer synced failure or confirmation. New Stop requests require fresh,
authenticated task state; offline and unvalidated views explain the restriction.

A bound confirmed acknowledgement atomically releases
any held episode and projects `stopped`; an already completed episode stays
`finished`. Explicit abandonment projects `abandoned` without claiming that
execution stopped. Stopped and abandoned tasks leave Active filters and remain
in Finished/All history. A confirmed queued task needs no run or position.
Ordinary submission cannot reopen a terminal episode; an uncancelled explicit
retry needs atomic cap-checked admission, and cancellation forbids it. No client may set
cancellation state. The mock also stays pending unless a test explicitly seeds
acknowledgement evidence. See [the plan](../docs/plan.md#59-durability-effectively-once)
for admission/publication ordering, late results, and restart reconciliation.
