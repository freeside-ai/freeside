# Sources

Facts about the app's Swift modules that no name or test carries: why code is shaped as it is, rules its callers follow, and facts about the daemon, its API, and Apple's frameworks. The app writes no code comments (AGENTS.md, Code Comments), so these live here, grouped by module and source file. The layout of the modules is in `app/README.md` (Structure).

## FreesideModel

### `FreesideModel/AccountUsageModel.swift`

- UsageDisplay computes no value the daemon didn't record: a share is the reading's own number, staleness and exhaustion compare the record's own instants with `now`, and nothing adds across pools.
- `seven_day_overage_included` is the Claude CLI's name for the Fable weekly bucket.
- The daemon sets `hold_usage_pool` only beside `usage_pool_exhausted`, which says the pool is at its limit of parallel runs, and only while the hold is live, so the field alone says a run waits for a slot now. A run waiting for a window to reset holds `quota_window_exhausted`, whose pool sync doesn't carry, so the count says nothing about the pool's windows.
- The daemon records nothing when a pool is reassigned to the collector it already has, so the snapshot's revision, not a command record's, settles that reassignment.

### `FreesideModel/AgentChoiceDisplay.swift`

- A role the operator leaves unchosen gets no task line, so the daemon picks its agent at first admission; an enrollment the daemon has not discovered offers only the selections the lineup runs on it.
- harnessDefault is the effort that sends no effort option so the harness uses its own default; every discovered model accepts it.
- A newer catalog can drop a chosen selection's enrollment, model, or effort; the form keeps the choice and blocks Submit instead of swapping it silently.
- Picking an enrollment selects the role's lineup model when offered, otherwise the enrollment's first model (discovery names no default), at harnessDefault or the model's first effort; it records the catalog entry's id even when the lineup names an alias, so one model never reaches a line under two spellings.

### `FreesideModel/AgentClaimLabels.swift`

- AgentClaimLabels mirrors export.SummaryEvidenceLabel and export.ReviewGuideEvidenceLabel in daemon/internal/export/evidence_source.go, and agentTranscript mirrors the transcript label in daemon/internal/exec/claude/spec.go, daemon/internal/exec/stage/failure_evidence.go, and daemon/internal/signet/invocation_transcript.go; change them together.

### `FreesideModel/AgentQuestionPresentation.swift`

- An option's recommended flag is the agent's claim, never a verified fact.
- A choice names an option by its exact label, which is unique within its decision and kept when a re-asked question reorders its options; an answer written in the note is the other choice.
- The answer sheet's note starts with the earlier typed text of each decision still answered as the other choice, once each, in decision order, or nil when there is none.

### `FreesideModel/AgentTranscriptFoldPreferences.swift`

- Open folds are kept per transcript digest on this device, in the same UserDefaults shape as FindingReasonPreferences; a fold you opened is open when you come back, every fold starts closed, so only a transcript with something open keeps an entry.
- Passing nil defaults keeps fold state in memory, starting from the given open folds, so a screenshot neither reads this device's folds nor leaves any behind.

### `FreesideModel/AgentTranscriptPresentation.swift`

- The presentation is a reading aid for a writer's retained transcript (the Claude CLI's stream JSON); it grants nothing, the contents are the agent's own account, and the raw bytes stay the evidence of record, one link from the sheet. A run launched with a JSON Schema answers through the CLI's StructuredOutput tool, and the result record carries the answer in structured_output.
- The writer's workspace is mounted at workspaceDir in daemon/internal/exec/claude/spec.go; the presentation strips that prefix so paths read relative to the repository.
- The stream carries records for the CLI's own bookkeeping (system, rate_limit_event) and control lines that usage_driver.cjs adds; none are conversation, so none count as unreadable.

### `FreesideModel/AppSession.swift`

- AppSession is the app's composition root: which stores back this launch, and whether the device still needs pairing. A session is ready exactly when a device credential exists; everything downstream (the sync coordinator, the command device identity, the bearer middleware's provider) derives from that credential.
- cacheRoot is where a live connection keeps its disk cache: the tier's state root, so a non-prod app never writes under the prod root, or nil for an in-memory cache (ephemeral derives no path). connect(serverURL:) reuses it with persistServerURL, so a typed server follows the same rules as the launch.
- An unreadable device credential is treated the same as an absent one: pairing mints a new device, and a lost token is recovered by revoke-and-repair.
- localCodeSource returns the pairing code source only when the deployment is this tier's own supervised daemon, the one daemon the source mints for.
- rePair deletes this deployment's stored credential and returns to pairing for the same daemon, only while ready; delete() can throw after removing the authoritative credential (the macOS store deletes the Data Protection item before the legacy one), so a thrown error returns to pairing only on a confirmed absence, and a credential that still loads, or a reload that throws, keeps the phase unchanged. The cache, saved deployment URL, and changeServer() are left untouched: the next sync discards a stale cache when the daemon's epoch changed.
- open(link) treats a notification link as untrusted input: it only navigates and marks this device's own delivery opened, and an unpaired session ignores it. An item link opens a system_health finding's card over the System Health pane and any other item's card in the inbox, by the type in the synced store, never the link (an item not yet held opens as an inbox card). The receipt goes first and navigation waits for it up to receiptBound, because the receipt raises the item's version and a card loaded before it would have its first decision refused as stale; a failed or late receipt is dropped. Links are ordered by arrival: one overtaken by a newer link or the operator's navigation is dropped.
- A supervised tier reads its own derived readiness file and falls back to its own fixed port. ephemeral has no local daemon: it follows the run named by -FreesideReadinessDir or asks for a connection, never takes the persisted URL, and never probes the Keychain (a Debug build shares prod's Keychain identity, so a probe could prompt or migrate a prod item). Once the file's one-time code expires the run's URL is still followed with no code to prefill. The readiness directory is refused in a supervised tier and under any supervised state root so an ephemeral run never consumes a supervised daemon's one-time pairing code.
- Explicit launch inputs stay the development override. Otherwise a daemon-host readiness file selects and prefills the local deployment, unless only the persisted deployment holds a device credential. Sample data requires an explicit mock or pairing-demo launch argument.
- An ephemeral app shares the production bundle ID, and so its preferences domain, so it records no server URL: recording a throwaway run there would send the installed app to a dead daemon on its next launch.
- persistServerURLToDefaults writes the live deployment URL into the app's persistent domain under the same FreesideServerURL key that the Mac installer seeds externally (install-mac-app.sh) and fromEnvironment() reads, keyed on Bundle.main.bundleIdentifier and storing url.absoluteString, so an unadorned relaunch resolves back to this deployment. It is nonisolated so it satisfies the plain closure default without a main-actor hop.
- deploymentKey is one stable key per daemon deployment: scheme and host are case-insensitive and normalize, an explicit port and a non-root path distinguish deployments, and a bare trailing slash does not. It does not fall back to the former decoded-path key for encoded paths, which cannot prove which of two colliding deployments owns a credential.
- defaultCacheRoot is the cache root from before tiers existed: the prod state root on the Mac (so existing prod caches stay put) and the iOS container's.

### `FreesideModel/AttentionDisplay.swift`

- A disputed finding's route the model favored is marked Favored, not recommended: a recommendation is what accept-all applies, and a favored route fell below the dispatch threshold, so nothing preselects it; adjudication.lean keeps its schema name.
- The adjudicator's lean is a model proposal and may name a route the dispute cannot send, so an unoffered favorite is shown apart from the route options.
- Only a retry outlook that withholds Retry gets a row, so the card says why the action is missing; a retry that may succeed shows as the action itself.
- The daemon screens each rejected-export path and sends at most five findings; the card prints them and counts the rest.
- cardFacts draws only daemon-produced typed fact fields, never prose, logs, or event names; the Other Agents row is the one exception, printing each offer's usage reading from the usage pools.
- The Task row falls back to the task's id, never a run's, because the row is labeled Task.
- Effect proposal rows hold only daemon facts from the snapshot and follow effect_kind, never which arm is present; agent-written text draws in its own unverified sections (proposedIssueText), and a kind with no effect card or a missing arm yields no rows.
- The superseded proposal's digest prints in full, as the Prior proposal binding row does: shortRevision abbreviates only a bare hex object name, so it would be a no-op on an algorithm-prefixed digest.
- The ruleset label is the daemon's own versioned name and is not reworded, because the operator compares it with the daemon's records.
- Agent-written text stays out of effectProposalRows so it never shares a row or section with a daemon fact; proposedIssueText follows effect_kind and is nil for any other kind, even one carrying a stray filing or comment arm.
- The effect kind label is named neutrally and never asserts closing the issue: the On merge row carries whether approving closes it, and a resolve-false proposal (every daemon_fallback, and any resolve-false inference-site one) would contradict a closing label.
- The daemon's review guide trim notice indexes stops and excerpts from 0; the card numbers them from 1.
- Diagnostic codes are free-form and some are built at runtime, so the label is derived by rule from the code's _, ., and - parts rather than from a table of names.
- The daemon records the checks deadline only while the required check is still pending and reads no review state, so the elapsed-deadline row says the wait ran out; only the two publication deadline kinds reach an item.
- These route labels must match the daemon's AdjudicationRouteLabel in daemon/internal/domain/finding_adjudication.go, which writes the same labels into the card's reason; change both together.
- findingLocation renders a location as the daemon's canonical location string does: path for a whole file, path:line for one line, path:start-end for a range.
- A producer this build does not know is never presented as the daemon or a human; it reads as an unverified claim.
- The host-loss rows cover the host, every attempt that ends with the sign-in it runs under, and each sign-in to rotate once; the card and confirmation sheet draw the same rows, a concluded card keeps them, and a notice that closed another way ended no attempt so its sign-ins are named without asking to rotate them.

### `FreesideModel/CacheStore.swift`

- Only a bootstrap moves lastFullSnapshotRevision; a partial fetch never advances the whole cache, while any observed server revision may move highestObservedServerRevision. A gap between the two means the cache is not current, and a different epoch means it is dead (plan §5.14, sync tests 11 and 8).
- The pending-command ledger persists alongside the rows but outlives them: cursors are absent after an epoch discard while an unsettled command still needs its verbatim resend. Attachment bytes are never cached, so nothing high-sensitivity reaches disk through it; when attachment rendering lands, bytes whose sensitivity_class is high_sensitivity stay memory-only by default (plan §5.14). The device credential lives in the Keychain alone, and a ClientCommand carries no token.
- Fields added later are additive: a cache without one loads it as nil.
- The daemon is the sole authority; client databases are caches a client can always rebuild by bootstrapping (plan §5.14). A failed save of the read cache or cursors costs one bootstrap, never correctness; registering a pending command treats a failed save as a hard precondition, because an unpersisted command_id cannot be replayed after a relaunch.
- The cache is one atomic JSON file in the app's protected container. SwiftData and SQLite were rejected: the whole cache is a small Codable payload rebuilt wholesale on every bootstrap, and epoch discard is a file removal.
- Bump the format when persisted snapshots change incompatibly: a bump forces a bootstrap, because an unchanged-revision cursor would otherwise skip the bootstrap that supplies the new data. The file also records the contract digest it was written under, so a contract change needs no bump of its own: a file from another contract keeps only its epoch-independent state.
- An alternate_agents offer list sits on attention items and on quota-window holds, which runs, timelines, and task positions carry at different depths.
- createDirectory(withIntermediateDirectories:) is a no-op when the directory already exists, so the steady state never throws.
- Cached metadata is part of the threat model (plan §5.14): the file is encrypted at rest and readable after first unlock, so a background refresh can still persist.

### `FreesideModel/ClientCapability.swift`

- The capability contract is the set of actions this app build can present and submit; the daemon intersects it with each item's requested decisions to derive the action surface (plan §8).
- The fingerprint is a stable local stand-in for the daemon's content-address digest, so session start can skip re-registering an unchanged contract; the build's set is static, so it changes only when a release adds or removes an action.

### `FreesideModel/CommandRefusal.swift`

- A 400 on POST /commands means the daemon applied and recorded nothing and a retry meets the same refusal, so every caller drops the command instead of keeping it for retry.

### `FreesideModel/ConclusionDisplay.swift`

- ConclusionDisplay reads a closed item's daemon-stamped conclusion; an item closed before the field existed carries none, keeps its status sentence, and draws no outcome facts.
- A decision routes the findings it names and applies the proposed route to the rest; accepting the recommendation applies it to all, adjudicating keeps a dispute row's settled route, and a daemon close or a stop or discuss decision applies none.

### `FreesideModel/DaemonIncompatibility.swift`

- The daemon never refuses a client on version; the app refuses itself, deciding from the compatibility level and floor the daemon reports on /health against its compiled-in APIContract.compatibilityLevel. A different contract digest alone is never a reason (api/README.md, Compatibility Level).

### `FreesideModel/DaemonReadiness.swift`

- DaemonReadiness is the daemon's same-user startup handoff (plan 5.2). Parsing is strict so a malformed or stale file never redirects credentials to an unintended endpoint, and the reader turns every file-system or parse failure into absence because a daemon that hasn't started yet is ordinary. The one exception is the environment stamp (#1504): a file stamped for another tier, or with no stamp, is a refusal reported apart from absence, so an app never silently follows another tier's daemon.
- DaemonReadiness.runID names one daemon process start, not a workflow run. The app requires it but compares nothing against it; pairing with this start's one-time code already ties the app to the run that wrote the file.
- The daemon's Go encoder writes the fractional seconds of an RFC 3339 time only when they are non-zero, so the readiness file's expires_at is parsed with or without a fraction.
- An expired readiness file for this environment still names the daemon, which an ephemeral app that already holds a credential for it follows (AppSession.launchMode); every other reader treats it as absent.
- pairingCodeLifetime must stay aligned with daemon/internal/signet/pairing.go. It dates a file with no expires_at: the daemon mints immediately before atomic publication, so the file timestamp is the app-visible start of the one-shot code's lifetime.
- The daemon publishes the readiness file in its -state-dir: the supervised tier's derived directory, or an ephemeral run's -FreesideReadinessDir.

### `FreesideModel/DaemonStartFailure.swift`

- Launchd captures freesided's stderr to `<state root>/daemon/freesided.log`, and a later successful start writes structured log lines after a fatal error, so only a file whose last non-empty line carries the `freesided: ` prefix reports a failure.

### `FreesideModel/DecisionFeedbackModel.swift`

- A conclusion's resultingStatus is the canonical lifecycle status when the item remains queryable; snoozing a proposal proves queue exit through an authoritative 404, so it has no visible status until it wakes again.

### `FreesideModel/DecisionModel.swift`

- DecisionModel revalidates an item's current state on open, exposes exactly the actions the item requests, and submits a ClientCommand bound to the rendered snapshot's versions and digests. Consequential actions stay disabled until the current state validates, and "applied" renders only from a received CommandResult. A submission whose outcome is unknown lives in the store's per-item pending-command ledger: it survives this model's recreation, blocks every new command for the item, and resolves only through a verbatim resend (plan §5.14 sync test 4). A spec approval's Discuss may carry attachments: their bytes are saved with the pending command, then uploaded by digest before the command is sent, on the first send and on Retry alike, since the command names only digests.
- submissionClaimGeneration advances only after the model durably claims the item's pending-command slot, so message composers can tell a submission that started from one rejected locally before any command could leave the device.
- validatedCacheGeneration is the store's cache generation when this card last certified current state. An epoch eviction bumps that generation (InboxStore.discardSnapshots), so a validation that predates the eviction cannot certify the rows a later bootstrap repopulates, and actionsEnabled fails closed until a fresh validation.
- actionSurface is the daemon-derived action surface for this device and item (plan §8), fetched when the card opens. It drives the action ranking's available set and is referenced by the submitted command and the action-bearing telemetry events. It is nil until fetched, or when the fetch failed (an older build, or a device with no registered contract); the local filter and a digest-free command then stand.
- pullRequestFilesURL builds the pull request's files view at one line of one file on the head side. GitHub anchors a file's diff at diff- plus the SHA-256 hex of its path, and a head-side line at R<line> after it. The anchor is GitHub's page convention, not an API: if it changes, the link still opens the files view, just not at the file.
- isSubmittable is false for blocked and unknown item types and for pending actions whose accepted effects belong to later units (signet policy pins blocked read-only, so the blocked guard is a backstop for a stray offered action); the boundary rejects those, so the card offers them disabled instead of as buttons that can only fail. An item type this build does not know is read-only too, since the app cannot show what deciding it means.
- DecisionModel.validate() refetches the item's canonical state and swaps it into the store, so the card never exposes an action against a state it has not seen (plan §5.14 sync test 9: no stale action on a resolved item). The comment sat above itemDecisionSurfaceDigest by mistake; it describes validate().
- validate() certifies only a snapshot that is actually current, using a bounded re-fetch. A snapshot outranked by a cached higher entity_version is an out-of-order read within the epoch, which the daemon's next response supersedes; a restore's reset stays below the dead pre-restore row and never certifies. A response that straddles an epoch eviction (the fetch awaits on the main actor while heartbeat() runs) is dropped and re-fetched against the current epoch rather than applied or certified.
- SwiftUI cancels the view-owned validation task when a resolved item leaves the open inbox, and URLSessionTransport wraps that cancellation in ClientError, so validation recognizes the task flag as well as a bare CancellationError. Cancellation is lifecycle, not evidence the daemon failed: validation stays pending and actions disabled until a later task certifies state.
- The revision submit methods (task proposal, effect proposal, snooze) return true when the model claimed the item's pending-command slot for the submission, and false when the guard or the pending-command ledger refused it.
- submitAnswer requires answerRoute exactly for answer_and_retry on an implementation-stage question (AgentQuestionPresentation.answerRoute) and the daemon refuses it anywhere else; questionAnswers are the options chosen on the card, sent only to a daemon that serves question_option_answers, and with them the message is the owner's note, optional unless an answer is left to it, and held to the note's limit.
- A decision command's authoritative bindings are the payload's item_version, pr_head_sha, and artifact_digests; the contract keeps the expected_bindings named map empty.
- Opening a URL suspends on iOS, so every model coordinates through a shared, process-local navigation reservation, but the command is not made replayable until UIKit confirms navigation: a crash or failed open must not later record engagement that never happened.
- If the pending-command ledger write fails, the command is not sent: sending an unpersisted command_id risks losing the lost-response retry across a relaunch, so the model fails closed and surfaces the failure instead of treating it as disposable-cache loss.
- When an epoch eviction (daemon restore) lands while a command is in flight or its result is being confirmed, a committed result may have been rolled back, so the model keeps the pending-command ledger slot (its retry affordance is what discardSnapshots preserves) and settles the outcome as ambiguous instead of showing applied.
- A conversation read may legitimately outlive the item version it began with, so validation bounds the returned thread by the post-object server frontier before it can reach cache; an active coordinator also rejects a response from a different sync epoch.
- canRetryLostResponse is true when the pending ledger holds this item's command in the unresolved state (an in-flight first attempt may still succeed, so it offers no retry) and no local record settles that same command; an older record from a different decision must not hide the newer pending command's affordance. Resending the identical command is always safe: it replays, applies at most once, or is rejected authoritatively.
- Retry uploads every saved attachment again whether or not the first send got that far, since a stored digest's upload is a no-op on the daemon; the cache generation is captured before the uploads so an eviction during them gates the replay as one during the resend would.
- sendsAfterUploadingAttachments uploads the saved bytes of every attachment the command names, in order, and says whether the command may be sent. A 422 (bytes no longer hash to the digest) or another non-authentication 4xx is final and the command is cleared as not sent; a transport failure, a 5xx, or authentication leaves it unresolved and known unsent, for Retry. A digest with no saved bytes is skipped, because the daemon answers the command with a 400 if it does not hold the digest, which already clears it as not recorded.
- A lost-response replay is the first confirmation of an accepted command, so it emits that command's action telemetry (idempotent by id), but only from a surface whose digest matches the command's stamped evidence; after a relaunch the surface is gone, so the surface-referenced events are an accepted best-effort loss rather than an emit the daemon rejects as unbacked.

### `FreesideModel/DecisionRecommendation.swift`

- On a finding_adjudication item the recommendation's reason, which lists each finding and its route by id, moves from the card's face to the first Provenance row, because the finding items and the Accepting line already say it.

### `FreesideModel/DecisionStageRailPresentation.swift`

- reachedNewestFirst omits stages the run never reached because above a failure they would read as the latest event; the summary still counts every stage.

### `FreesideModel/DeviceCredentialStore.swift`

- usesHostedServer is true for ntfy's own hosted server, which the ntfy app subscribes to unless told otherwise, so setup then needs only the topic.
- ipv6Bytes parses an IPv6 literal with POSIX inet_pton, which keeps the parse free of the Apple-only Network framework; callers must strip any zone first because Darwin's inet_pton accepts %zone and folds it into the address bytes.
- DeviceCredential is the paired device's private grant material, minted once by the pairing exchange. The bearer token and ntfy subscription appear only there, so custody moves into one Keychain record before the app presents as paired.
- DeviceCredentialStore holds custody of the private pairing grant and nothing else. The bearer token and ntfy capability stay together in Keychain and never enter the disposable disk cache. Unlike that cache, credential operations fail loudly: a save that silently lost either value would strand the device.

### `FreesideModel/DeviceIdentity.swift`

- The permissive mock seeds a device under this id, so the mock app's device list contains the device reading it.

### `FreesideModel/DevicesModel.swift`

- The device list is a partial read outside bootstrap, so the model owns it and never caches it: a last-seen instant changes without moving the server revision, and a stale list would misreport who can still act.
- A test notification's accepted outcome is ntfy's acceptance, never delivery to the phone.
- The ntfy topic is a secret: whoever holds it reads this device's notifications. It is nil on a platform that takes no notification link (the Mac).
- A notification change releases its changing marker early on success, after which another change may start, so the change's exit cleanup must not clear the newer change's marker.

### `FreesideModel/ExecutionHostDisplay.swift`

- The daemon's own host has the fixed id `daemon`, and the daemon always lists it.

### `FreesideModel/ExecutionHostsModel.swift`

- ExecutionHostsModel is owned once by the coordinator so Settings and every surface naming a host share one read of GET /execution-hosts. The list is a partial read outside bootstrap and is never cached; a newer observed server revision makes the rows stale.

### `FreesideModel/FindingReasonPreferences.swift`

- FindingReasonPreferences stores which findings' clamped reasons are expanded, per attention item id, on this device (UserDefaults-backed like TaskTimelineDisclosurePreferences), so a reason you opened is open when you come back (#2608). Finding ids such as finding-1 repeat across items, so the item id is part of the key; only an item with something open keeps an entry, so the store does not grow with the inbox.
- FindingReasonPreferences with nil defaults keeps its state in memory only: a screenshot render must neither read this device's expanded reasons nor leave any behind.

### `FreesideModel/FreesideEnvironment.swift`

- FreesideEnvironment is the only Swift owner of the strings the supervised tiers derive from the tier (plan, Environments: Prod, Dev, and Ephemeral); install-mac-app.sh and the Xcode project's build configurations are the only other writers. Ephemeral has a bundle ID but derives no daemon identifiers (label, port, or state root): its daemon is whatever run the launch names explicitly. The tier drives behavior; look drives visual identity, which follows what the work affects rather than the tier.
- FreesideEnvironment.current takes the build configuration from its caller, because DEBUG is a property of the app target, not of this package.
- Each tier's app is built with its own bundle ID; ephemeral's is the FreesideMac scheme's Debug build, so a throwaway run shares no preferences, LaunchServices registration, or Keychain access group with an installed app.
- Supervised daemon ports are fixed because the Keychain device credential is keyed by the daemon URL.

### `FreesideModel/FreesideFormat.swift`

- shortDate takes shortTime's grammar without the time: abbreviated month and day, with the year only when it differs from now's.
- weekdayTime is for an instant within the coming week; a later instant takes shortTime, whose date can't be mistaken for this week's day.

### `FreesideModel/InboxStore.swift`

- InboxStore is the one client-side table of attention item snapshots: the inbox list and every decision card read it, so a replacement swap or revalidation refetch cannot leave them rendering different states. SyncCoordinator drives cache persistence and the plan section 5.14 cursor semantics over it.
- Freshness.unvalidated means no sync round-trip has settled freshness yet (launching from cache, or no coordinator in play); per-item validation decides.
- Freshness.syncFailing is a daemon that answered a sync read with a non-401 error status or an undecodable 200 (schema skew); it is reachable but its reads fail, kept distinct from unreachable so the operator sees a live-but-erroring daemon.
- Freshness.incompatible means the daemon's /health says this app and it can't talk: its compatibility floor is above this app's level, or its level is below it (#3109). The round stops at the health read, with no other sync read or command until a later round's health read clears it; only that read sets or clears this state, and the app shows one refusal screen in place of the inbox.
- InboxStore.publish refuses to overwrite an .incompatible verdict (#3109): only a refresh round's health read sets or clears it, so an answer already in flight when the verdict landed, a 401 included, can't reopen the inbox behind the refusal; every freshness write outside that health read goes through publish.
- revisionObserver reports every canonical as_of_revision the store ingests so the coordinator can advance its observed cursor; a partial read must never advance the full-snapshot cursor (plan section 5.14 sync test 11).
- syncCursorsProvider gives returned-object correlation the active sync epoch without decision cards owning the coordinator; a nil cursor means no bootstrap has established an epoch yet.
- snapshotObserver reports every canonical resource mutation separately from a bare revision observation: several rows may share one transaction's revision, but each accepted row must reach the disk cache.
- pendingCommandsObserver persists the pending-command ledger on every mutation so the retry affordance survives relaunch; its Bool result (whether the write reached disk) gates the first send on durability (#163), while post-send state moves and releases ignore it because their loss only offers a harmless idempotent verbatim resend on relaunch.
- PendingCommandAttachments keeps the bytes of the attachments a pending discuss command names so Retry can upload them again after a failed upload, a lost response, or a relaunch; the coordinator wires it to the store that keeps a task submission's bytes.
- comprehensionObserver fires on every comprehension-telemetry mutation so the coordinator persists the queue and the registered-capability fingerprint (plan section 8); the queue is best-effort because a lost persist only re-sends idempotent events.
- InboxStore.narrowing holds a work status count or a pool's slot waiters in one slot so either replaces the other; nothing persists it, so a relaunch starts with the whole list.
- PendingCommandEntry persists in the disk cache so an unresolved command's retry affordance survives relaunch (#115); a ClientCommand carries no credential (the token lives in the Keychain and is attached per request by the auth middleware), so persisting it adds nothing secret to disk.
- pendingCommandsByItemID holds each item's single in-flight or unresolved command, store-owned so it survives card navigation and re-created models: the slot is claimed before a submission's first request leaves the model, and while an entry exists no new command may be minted for the item, since an in-flight command can still commit after any refetch. A definitive outcome (200, 409, authoritative 4xx) releases the slot; a transport loss or 5xx marks it unresolved until a verbatim resend returns the recorded result or an authoritative rejection (plan section 5.14 sync test 4).
- QueuedComprehensionEvent persists like the pending-command ledger (plan section 8, delivery-receipt discipline) so a telemetry event survives relaunch and drains on the next round; it carries identifiers, digests, and instants, never prose.
- The listed ids lead, but ids only this store knows stay: overlapping refreshes can return out of order, and an older list must never hide a newer snapshot from the rows.
- discardSnapshots drops every cached row on an epoch change (plan section 5.14 sync test 8) but keeps the pending-command ledger: commitment is epoch-independent, and only a verbatim resend can settle an ambiguous command against the restored daemon.
- registerPendingCommand claims the item's slot and durably records the command before the caller sends: an in-memory-only claim whose disk write is lost would let a committed command's reusable command_id vanish on relaunch and defeat lost-response replay (plan section 5.14 sync test 4, #163). A failed write rolls the claim back and returns notPersisted; with no observer wired (a bare store in tests) the in-memory claim stands. Attachment bytes are saved before the claim in one synchronous step so a release from another command's settling can't delete bytes this command is about to name, and bytes with no attachment store wired fail the claim closed.
- clearPendingCommand clears the slot only while it still holds the command that settled, so a late completion from an older replay never releases a newer command's slot; the command's attachment bytes go too unless another pending command or a saved task submission names them.
- restorePendingCommands fills only empty slots (a live entry is newer truth) and lands every restored entry unresolved, since no task awaits its response and only a verbatim resend settles it (plan section 5.14 sync test 4 across a restart); entries whose item is absent from the restored rows stay, as replaceAll keeps them, and the observer is not fired because the ledger came from disk.
- restorePendingCommands re-gates decoded entries at the reconstruction boundary: an entry minted by another device (a re-pair after a lost credential on the same deployment cache) would have its verbatim resend die at the daemon's device gate as an authoritative rejection and clear a possibly committed outcome as not recorded, and a key naming a different item than its command would block one item with another's command.
- drainComprehensionEvents sends each event through the typed client and removes it on success; a definitive 4xx (a malformed or unbacked event, a missing item or device) drops the poison entry so the queue stops looping on it, while a transient 5xx and a transport outage keep it for the next round.

### `FreesideModel/LaunchInputs.swift`

- LaunchInputs reads presentation state from launch arguments, not environment variables, because open --args forwards only arguments and simctl launch forwards them too; AppSession.fromEnvironment's composition arguments follow the same convention. Unset means the ordinary launch: system appearance, nothing selected (#109).
- `-FreesideSelect` <id> opens the item, task, or run at launch, a run opening through its task with the run timeline pushed; AttentionFixtures.defaultInboxItemIDs(), TaskFixtures.defaultTaskIDs(), and RunFixtures.defaultRunIDs() are the canonical value lists. An unknown id is ignored with a stderr note, never a crash: the capture recipe's content check catches the typo, and a stray persisted default must not take the app down.
- `-FreesideComposer` <action> presents the selected inbox item's composer for that action at launch so a capture of the sheet needs no click; it is nil unless the value names a composer, -FreesideSelect names an inbox item, and that item's fixture offers the action, and anything else is ignored with a stderr note as an unknown selection is. The card still waits until the action's button is enabled before it opens the composer.

### `FreesideModel/LiveTranscriptBuffer.swift`

- The buffer is display-only and unverified: nothing here is stored, and the sheet drops it on any answer that isn't live, before it shows anything else.
- byteLimit matches the daemon's window, so a sheet that keeps up never trims what the daemon serves.
- The withheld answer means the daemon stopped serving the records because they matched a credential rule.

### `FreesideModel/NavigationModel.swift`

- settingsWindowRequested records a launch argument asking for the Mac's Settings window; the root opens the window once and consumes the flag, so a rebuilt root never opens it again.
- The -FreesideComposer launch argument is held in NavigationModel until the card acts on it, not in the card, because the Mac detail view is rebuilt on every selection and view state would reopen the composer each time the item is reselected.
- slotWaitersRequest is held in NavigationModel because the narrowing lives in the coordinator's store and Working's fold in the root's preferences, neither of which Settings holds; the root narrows the list and consumes it.
- route(to:) always counts as operator navigation, even when it targets the currently rendered item (for example, Reveal in Identifiers).
- NavigationModel.step moves the selection `offset` rows and holds at either end; with no row of the given rows selected, a step forward lands on the first and a step back on the last.

### `FreesideModel/NewTaskDraftStore.swift`

- The draft is device-local convenience data: it never reaches the daemon, and the composer re-checks a restored project and agent choice against what sync currently holds. Each change writes the file at once, since the record is a few kilobytes and nothing is left pending for a quit to lose.

### `FreesideModel/NotificationLink.swift`

- The daemon puts a freeside:// link on every notification (notificationFor in daemon/internal/signet/ntfy.go) and the two must agree on the form. Any app or web page can open such a link, so it only names a place to show and the delivery attempt to mark opened; it never carries an action, and every other URL parses to nothing.
- Attempt numbers are plain decimal digits with no leading zero, as the daemon writes them; Int("+1") and Int("１") both parse, so the digits are checked before conversion.

### `FreesideModel/NotificationOpenLog.swift`

- An entry records that a freeside:// link was opened on this device, not that ntfy delivered a notification, since any app can open such a link; a test notice writes no delivery row. Entries are keyed by device ID because pairing again mints a new device and topic.
- Passing nil defaults keeps the log in memory only, for a test or screenshot that must neither read this device's log nor add to it.

### `FreesideModel/PairDeviceModel.swift`

- PairDeviceModel bumps a generation counter on every mint() and clear(), so a code that arrives after a newer request or after the window closed is discarded.

### `FreesideModel/PairingCodeSource.swift`

- MintedPairingCode is a one-time pairing code the daemon minted for a caller on its own host (plan section 5.14 devices); it is shown to the operator and never stored, the app keeping it in memory until the screen showing it closes or a newer code replaces it. Its description leaves the code out so interpolating one into a log line or an error leaks nothing.
- MintedPairingCode.apiURL is the daemon's own listen address as it reported it, loopback on a supervised tier; PhoneAddress says what a phone should enter.
- parse reads the one line freesided pairing-code prints on success (pairingCodeResult in daemon/cmd/freesided/pairing_control.go): exactly api_url, pairing_code, and expires_at. Parsing is strict, as DaemonReadiness.parse is, so a changed CLI shows up as unreadable output rather than a code with a wrong address or expiry.
- parseInstant accepts RFC 3339 as Go's time.Time encodes it (fractional seconds only when the instant has any); Go's zero time, and anything at or before the Unix epoch, is not an expiry the daemon would mint.
- parseAPIURL accepts an http origin with an explicit port, the shape the daemon's listen address always has.

### `FreesideModel/PairingModel.swift`

- The pairing exchange (plan section 5.14) trades a short-lived code read off the daemon host for this device's private grant. The token and ntfy subscription appear only there, so custody moves to the credential store inside the same operation, and a grant whose values cannot be validated or stored is surfaced as exactly that because only revoke-and-repair fixes it.
- The daemon answers 403 for an invalid, expired, or used pairing code and never says which (test 13), so neither does the app.
- PairingFacts are display facts only; nothing in them is a credential.
- OpenAPIRuntime wraps any transport error in ClientError, so a cancellation is recognized through its underlying error as well.

### `FreesideModel/ParkedTaskMoveModel.swift`

- A saved parked-task move is local delivery evidence: the exact command an explicit Retry resends and its receipt once accepted; it is never an authority for the task's lines.
- A receipt from another sync epoch can't be compared with the task sync shows, so sync settles such a move.
- ParkedTaskMoveModel persists the command before sending; an unanswered send is retried only by an explicit Retry that resends it unchanged; the move reads as recorded only once sync shows its revision. The daemon re-derives that the enrollment still qualifies, so the hold's offers are a snapshot, never an authority.
- A daemon serves the move only if its /health lists parked_task_move (#1266); an older daemon refuses the command, so the page offers no move.
- If retainParkedTaskMove fails after an accepted answer, the unanswered command stays pending and retryable.
- A 400 on a parked-task move means the task is no longer parked, the enrollment no longer qualifies or serves the choice, or the daemon build doesn't serve the move; the daemon recorded nothing, so the saved command is finished.

### `FreesideModel/PhoneAddress.swift`

- PhoneAddress is the address a phone enters to reach the daemon a code was minted on. Supervised daemons listen on loopback, which a phone cannot use, so the Mac app derives the phone's address from this Mac's Tailscale one (PhoneAddress.resolve in FreesideCore).
- The forwarded case (this Mac's Tailscale IPv4 address at the daemon's port) is right only when Tailscale forwards that port to the daemon, as prod's does.

### `FreesideModel/ReadinessDirectoryCredentialStore.swift`

- ReadinessDirectoryCredentialStore is not the Keychain because a Debug build shares prod's Keychain identity, so a probe could prompt for or migrate a prod item; the file sits in the daemon's own state directory under the same same-user trust as the readiness file's pairing code (plan section 5.2).
- delete() is called only by a session that loaded this deployment's credential from the file, so the file it removes is that credential's.

### `FreesideModel/ReviewEvidencePresentation.swift`

- ReviewEvidencePresentation is a reading aid for retained reviewer claims; it supplies no review verdict or evidence authority.
- A result that doesn't match the findings schema, including its closed object shapes, stays unreadable and is never shown as a clean review.

### `FreesideModel/RolePicker.swift`

- RolePicker's pick only stages: nothing reaches the draft or the daemon until the caller takes the confirmation's ready selection. The picker remembers the order in which it first showed each enrollment, model, and effort, so a newer catalog rewrites text in place, keeps a dropped part in its slot as not offered, and appends new parts, and a tap meant for one row never lands on another.
- The caller refreshes a running task's line in RolePicker.mode while the picker is open, so the footer and the confirm read the live line.
- Call RolePicker.absorb(catalog:) whenever the catalog changes while the picker is open; a part the catalog lacks keeps its slot.

### `FreesideModel/RoutingPolicyModel.swift`

- `roles` lists roles with an enrollment in TaskLineRole order, the order the policy records them in. A role a newer daemon added decodes as `unknown` and stays in the command, so the daemon refuses the save rather than the app silently dropping an order it can't show.
- `policyRoles` carries `agents: nil`, so a stored role in the agents form never matches the draft and counts as a change.
- The view owns the model, so only the draft ends with the sheet: the saved command, whether it is being sent, and its refusal live in the coordinator, where a reopened sheet finds them.
- Mirrors the daemon's rule (`checkDrainFirstAccount` in daemon/internal/engine/routing_policy.go): a pool is drainable first only when an ordered enrollment sits on it, because the daemon resolves each ordered enrollment to its identity's pool and sync lists every pool's enrollments.
- Roles compare by selection because a lineup line names no agent.

### `FreesideModel/RunDisplay.swift`

- Runs sort by last activity, falling back to submission time, with undated runs last and the id as tie-breaker; a late observation can lift a finished run above later-started ones, so the row shows the instant that decided its place.
- Production runs append implementation passes without recording review or verification stages: a verification milestone or publication progress supplies that position (#3446), Review is completed by position, and only openReviewRound shows a live review round. The holds that place a run in Verification are the publication cycle's (daemon/internal/domain/observation.go).
- stageHeading is shared by the row title and the timeline header so they agree on phase and round; only the run page, which holds the timeline, passes openReviewRound, so only it reads Review - Round N.
- The row's meta line: project, work unit when named, and when the run was last active. The activity instant is the one `sortedRuns` orders by, so the list's order can be read off the cards. Under a day it reads as the inbox's coarse relative time; from a day on it carries the date, so two runs at the same clock time on different days never read alike. The submission instant stays on the run timeline.
- The daemon builds a specification run with a single specification stage, and an implementation run never records one.
- An unobserved run marks nothing current: the daemon recorded no milestone, so the rail must not claim a stage is under way. A stopped or abandoned run marks nothing current either: its stage neither finished nor failed. A handed-off specification run finished its stage.
- The daemon constructs a single specification stage and permits retry parents only on implementation runs, so a handoff is classified from the run's own source facts and a partially loaded list can't turn it into retry wording.
- The Admission Details fold keeps every row the summary line doesn't fully state: a fact the admission did not record stays as unavailable, a clamped effort keeps its row because the line shows only the requested effort, and the host keeps its row because the fold is where an attempt's placement is read with its isolation.
- The admitting backend in words. Each known class leads with warded or cordoned, because a cordoned run is never shown as warded (`docs/plan.md` §5.7, Cordoned Runs). The backend is an open string on the wire; a class this client does not know shows its daemon name, which is what `freesided doctor` prints. A cordoned run on another host names that host's run account, which need not be the owner's, and no account when this client doesn't know the host.
- MiB are shown as GiB with one decimal via String(format:), which ignores the device locale, so the figure and its screenshots read the same everywhere.

### `FreesideModel/RunTimeStrip.swift`

- RunTimeStrip draws the run's elapsed time in four kinds. Where kinds overlap the first in Kind order wins (agent working, waiting on you, held, other): a hold doesn't stop an invocation that already started (devlog/2026-11-16-1845-run-clock-definition.md), and a hold that waits on a decision usually has a card the reader can act on. Where two holds overlap the one observed later wins. A timeline with no clocks or hold history draws from the milestones alone, with no held time.
- strip(run:) expects milestones in daemon record order (ORDER BY id), which pairs each start with its own later ending; served clocks otherwise set the bar and agent working time, and a finished run's totals round down to the served elapsed_seconds and active_seconds.

### `FreesideModel/ShortIdentifier.swift`

- A run or campaign id is its kind prefix plus 64 hex characters, a task id its prefix plus 26 characters (daemon/internal/store/production_attempt.go, task.go), and a digest `sha256:` plus 64 hex characters; the exact value stays in the technical details section, so a short form never has to round-trip.

### `FreesideModel/StateChipCut.swift`

- StateChipCut is which of the three task-status tones a chip takes. A caller picks the cut from what the operator can do, never from the status word.
- attention: a bound Inbox item waits on the operator.
- ink: the daemon is working or has spoken; there is nothing to do here.
- faint: historical, never current readiness.

### `FreesideModel/SubmissionAttachmentStore.swift`

- SubmissionAttachmentStore holds the bytes of attachments that a saved, unconfirmed task submission or a pending discuss command names, by digest, so Retry can upload them again after a failed upload, a lost response, or a relaunch. The coordinator deletes bytes as soon as no saved submission or pending command names them, so attachments are not cached long-term (plan §5.14).
- DiskSubmissionAttachmentStore keeps one file per digest under submission-attachments/ in a deployment's cache directory, beside cache.json, written atomically, protected on iOS like the cache and excluded from backup.

### `FreesideModel/SyncCoordinator.swift`

- A refetch moves a timeline's load state back to loading, so the state alone can't tell a routine refresh of history the daemon already served from history read off disk. The answered-id sets are not persisted: a relaunch reads from disk, and nothing is answered yet.
- Only fetched task membership authorizes these reads. The request key is marked before awaiting so overlapping views share the work, and a failed or cancelled read can be retried.
- A coordinator torn down mid-registration reports false from the persist observer, so the first send fails closed.
- Push and WebSocket delivery are latency-only (plan §5.14); the heartbeat is what catches a missed invalidation.
- The daemon answers the revision read with 400 only for a malformed `after`, which this read never sends, so a 400 is a failed read like any other status.
- An unanswered health read keeps the last compatibility verdict: a daemon that refused this app is read again only once it answers compatibly. Any other state runs the round, whose reads diagnose the outage.
- A 400 from the daemon on `after` means it can no longer serve from that offset, as when the writer's handoff restarted; the reader drops what it holds and reads again from 0.
- `binds` rejects an answer for the wrong entity: the daemon responded, so that is a reachable-but-failing read, not silence.
- The health read uses a short timeout so a daemon that stops mid-round, or a network that black-holes traffic, can't hold the shared refresh task until the transport gives up.
- The read-cache and cursor callers discard the result, since a lost save costs one bootstrap; the ledger-registration observer gates the first send on it.
- A failed cache write leaves the cache naming this submission, so a relaunch restores it, and its bytes stay for that resend.

### `FreesideModel/SystemHealthFindings.swift`

- SystemHealthFindings takes InboxStore.openSnapshots and closedSnapshots unfiltered: a finding concerns the daemon, so no project filter applies.
- A closed finding's closing instant is its conclusion's concluded_at, which a daemon resolution carries with no decided_at; else the decision's, else its creation, for an item recorded before conclusions existed.

### `FreesideModel/TaskAttachmentDraft.swift`

- The draft's check only saves a wasted upload; the daemon still enforces every rule. A folder attaches whole or not at all, because a tree missing a file the operator chose would mislead the agent.
- oversizedFileRefusal is decided by size alone, so the composer can refuse an oversized file before reading it.
- uniqueName compares names by UTF-8 bytes, as the daemon compares them.

### `FreesideModel/TaskDisplay.swift`

- Position.holdFacts keeps the current run's recorded hold from the loaded task timeline only when it names that run and the position's holdReason: a stale observation for a reason the run has left would name the wrong cause. Nil while the timeline isn't loaded.
- Position.attentionItemID is set by the same lookups that produce guidance, so the accent chip, the Needs You sentence, and the place the sentence leads can never disagree.
- Position.statusIsHistorical is true only when the status names history rather than a state (a superseded run, an abandoned task); it is narrower than historical, which also covers a stopped or finished task whose status the daemon spoke.
- Specification approval belongs to the displayed run's campaign, not the task's newest event or the stage order; a retry shares the initial attempt's approval.
- The New Task composer offers exactly the daemon's configured projects when the bootstrap carried the list (an empty list offers nothing), and falls back to the synced tasks' project ids against an older daemon that omits it.
- projectRepositories maps each project to its repository (owner/repo), taking a configured project's display name when its source is name and falling back to the synced tasks' project display names for any project not named there; a project with neither is absent. The composer uses it to tell a folder inside the project's repository (#2591).
- A task is a look-alike (#1922) when its displayed name text equals another visible task's, or its issue (repository and issue number) is another's, whatever the names. Rows, the task page, and compact Finished rows draw the look-alike marker or short id only for these. An identifier-fallback name is the unique task id, so those rows never collide by name.
- Issue-backed tasks are keyed by the daemon's repository id, which survives a rename, and the issue number.
- The look-alike marker is the task's creation time in the task surfaces' short format, then its short id; the time is something the operator can relate to what they did, and the id matches the one the Identifiers footer and the Stop sheet print.
- TaskDisplay.position derives the stage line from the named current run when the list holds it, so the row and that run's timeline agree on phase and round; when the run isn't listed, the daemon's own position supplies stage, round, and hold, the rail marks that stage current and others pending. Recorded campaign approval independently completes Specification in either path. A task with no position has no stage line. A stage passed from the task's timeline replaces the line's stage and round so the row and the task detail header agree (#2350).
- A pool wait names its pool once the timeline supplies it, and a stored identity_parallelism hold never names one. A machine memory wait is either a launch that doesn't fit or one behind older launches, so its sentence fits both; so does the cordoned launch wait.
- A cordoned_launch_cap hold recorded before it named hosts can't say whether the limit is full or was never set, and an unset limit waits for the operator, so the guidance covers both.
- A wait for a free execution slot, for machine memory, or for a cordoned launch place is queued work, not a held run; a stored identity_parallelism hold reads the same as the pool hold that replaced it.
- The daemon's active projection means a historical cancellation confirmation must not hide attention bound to the current run; the check grants no execution.
- Task lifecycle remains the daemon's projection; a run's terminal outcome and a cancellation request are separate facts, not success.
- statusAndTone decides the status words and whether they name history in one chain, so the chip's faint cut cannot drift from the branch that chose the words: an abandoned task and a superseded run are historical; every other status is the daemon working or having spoken, a stopped or finished task included.
- RowLines: the row draws status as its keyword line and guidance only when it says something the row itself does not; phases and the hold among facts are VoiceOver's and the task timeline's, and the round rides the context line. VoiceOver reads all of them in order.
- The default guidance sentence is for VoiceOver only; the visible row draws nothing for it because the row itself is the affordance.
- progressLines are the row's combined accessibility content, in order; an unknown approval is never rendered as pending.
- HoldCallout is the one source of the task's current hold for VoiceOver's row and the task timeline's callout, so the two cannot drift apart.
- A current daemon handoff overrides the live phase without changing lifecycle or stage history. Cached snapshots use the same projection under the existing freshness banner; this never certifies their age.
- metaLine with labelsActivity true is the sentence VoiceOver keeps for the row's context line; false ends the line with the bare time the row trails (rowTime).
- A Working row reads running work as the stage's gerund and held work as Parked with the hold reason in its context, since the daemon sends no resume time. Any other live status keeps its own word, so a failure or a stop never reads as progress.
- A null Task source is legacy or demo work without a recoverable intake reference (the Task contract), so the timeline header's source line has nothing to name.
- A task line records its choice either as a legacy agent name or as a selection (enrollment, model, effort); lineLabel reads whichever is present and is nil when the line carries neither, as a cleared version does.

### `FreesideModel/TaskLineChangeModel.swift`

- A pending task line change is the exact command an explicit Retry resends, plus its receipt once accepted; it is local delivery evidence and never an authority for the task's lines.
- A receipt from another sync epoch can't be compared with the task sync shows, so a retry runs only in the epoch the change was made in.
- Modeled on ParkedTaskMoveModel: the command persists before it is sent, an unanswered send is retried only by an explicit Retry that resends it unchanged, and the change reads as recorded only once sync shows its revision; one change at a time per device. The daemon refuses a change while the role runs (409 carrying the task); the client never predicts that and refreshes through sync rather than installing the 409's rows, as TaskStopModel does. The saved command, its sending state, and its refusal live in the coordinator, where a reopened task page finds them.
- A 409 refusal naming another task answers some other request, so the saved command stays unresolved.

### `FreesideModel/TaskPromptHistory.swift`

- Prompt history is convenience data only: decoded text can populate a draft, never a command. The submission ledger remains the sole source of retry identity.

### `FreesideModel/TaskStopModel.swift`

- A PendingTaskStop is local delivery evidence only and never an authority for current runtime state.
- Stop is offered from an unvalidated cache because confirm validates current state before sending (devlog/2026-10-10-1726-validate-stop-on-confirm.md).
- Confirm sends the prepared command unchanged only after a sync round whose first read follows the call ended fresh and the command's epoch, task, and project still match; otherwise nothing is sent or saved.
- Retry resends the saved command only on explicit request; its epoch, version, and target are never rewritten.
- On a conflict the app refreshes through canonical sync and never installs the conflict's rows.
- Only these daemon statuses reject the Stop before acceptance; any other status may leave an earlier attempt's outcome unknown, so the saved command stays.
- A missing or malformed daemon answer leaves the saved Stop command unresolved.

### `FreesideModel/TaskSubmissionModel.swift`

- TaskSubmissionModel submits a task from source text after one validating sync round that must end fresh; a lost response keeps the built command so retry resends the same command id and the daemon converges on one task; attachments are saved and uploaded by digest before send on submit and retry alike, a re-upload being a daemon no-op.
- SubmissionState.lost covers a request that threw, an ambiguous daemon answer (a 5xx or an unreadable 200), or authentication preventing replay: the command may have committed with its response lost, so it stays retryable and retrying reuses the command id so the daemon converges on one task.
- submit mints a fresh command id on each call and retry reuses the last one, its task lines and attachments included; a submit_task command carries no decision envelope, and taskLines is nil for no choice because the daemon rejects an empty list.
- retry resends the last built command with its original command id so a lost response resolves to the one task the daemon already converged on; it is a no-op with nothing yet submitted.
- uploadAttachments uploads each named attachment's saved bytes in order; a 422 or other non-authentication 4xx finishes the submission as rejected, authentication or a 5xx leaves it saved and lost, and a throw is a transport loss. A digest with no saved bytes is skipped because the daemon answers the command with a 400 when it lacks the digest.

### `FreesideModel/TaskTimeStrip.swift`

- Run.finished: the run's strip ends at its newest milestone rather than at now, as RunTimeStrip decides when the run serves no clocks.
- Run.milestones arrive as the task timeline serves them, newest first with ties in record order; oldestFirst restores record order.
- TaskTimeStrip.Part runs are oldest first and touching, the first at start and the last at end, and no two touching parts are both between runs or both one run's; a run that another run interrupts has a part before and after it.
- runSpans reports each run's own stretch by run id, whole however other runs cut its part of the task strip, so the length and start a run's line reports agree with the bar; a run with no strip of its own has none.

### `FreesideModel/TaskTimelineDisclosurePreferences.swift`

- TaskTimelineDisclosurePreferences keeps which timeline folds are open per task id in UserDefaults, the same shape as DecisionSectionPreferences; everything starts collapsed and only a task with something open keeps an entry. A stored id for the retired Task fold (task) is kept as written and never read, and a stored id for the current campaign is not read while it stays current; once a newer campaign replaces it, it opens as it was left.
- Section.campaign is keyed by campaign id, never position, because a new campaign is prepended and shifts every index, which would reopen a different campaign; nil is the one legacy section outside any campaign.
- Section.explanation is keyed by TaskTimelinePresentation.explanationKey, which leaves the explanation's words out so the stored id stays short and holds across refetches.
- The one shared instance exists because the task timeline and the run timeline both fold a run's review rounds, so they share state rather than each caching its own copy of the stored dictionary.
- Passing nil defaults keeps fold state in memory only, so a screenshot neither reads this device's folds nor leaves any behind.

### `FreesideModel/UnifiedList.swift`

- UnifiedList is a pure projection of the items and tasks the client holds, joined by task id; each task has exactly one row, and a task with an open item is in Needs you whatever its lifecycle.
- waitingForSlot names a usage pool, not a task set, so each build reads the synced runs again and a task leaves once its last hold on that pool clears.
- The list takes open items newest first and unfiltered inputs, so a filtered-out task keeps its items from reading as scoped rows; system health findings never reach the list (they have the System Health pane); a narrowing keeps one task row per task with no scoped item or Finished row except keptTaskID's, and only a slot narrowing reads runs.
- keptTaskID is the selected task the narrowing showed; its row stays while it is selected even after the task moves position or its hold clears, so a stage change or new card never drops the filter or closes the page being read.
- When selection moves to a row the filters hide, the narrowing alone is dropped if that shows the row, else both; a row no filter shows yet (a link ahead of its row) leaves them be.
- A concluded item stays listed until the next full rebuild (the captured-status rule), so next-open lookups use each item's live status.

### `FreesideModel/WindowSubtitle.swift`

- The window subtitle names the instance the window shows (the app icon and menu bar mark show the tier); a dev-instance subtitle names the tier too, because a bare worktree name such as freeside reads as the product name; nil means a plain title bar.
- A prod app on any port but its own is taken to be on an attended real-work run, because the ephemeral guard keeps every such run off 7331 (plan section 10 Rules); no field can say so instead, since a typed or persisted address has no readiness stamp and the API reports no tier.
- scripts/dev-instance.sh passes <worktree>/.dev-instance.XXXXXX/daemon as the readiness directory, so the worktree is the directory above the .dev-instance.* one; any other shape names no worktree.

### `FreesideModel/WorkHoursChart.swift`

- A calendar date as `GET /work-hours` names one, `YYYY-MM-DD`. It is a label, not an instant: adding days steps the label in a UTC Gregorian calendar, so a clock change in the reader's zone never shifts a date. Only `init(containing:in:)` reads a zone.
- WorkHoursChart keeps each day's seconds as the daemon rounded them, so a day's classes can sum to a little less than its elapsed time.

### `FreesideModel/WorkHoursModel.swift`

- WorkHoursModel reads GET /work-hours, which is computed on request and moves no server revision, so the model owns the read and never caches it. It loads when the tab shows, when the period or filter changes, and on Retry; the sync heartbeat doesn't reload it.
- WorkHoursModel.display names a loaded answer's tasks from the tasks the client holds at read time, so a task that syncs later gains its name.

### `FreesideModel/WorkStatus.swift`

- WorkStatus counts tasks per position from the same unified list the position filter opens, so a count and its list hold the same tasks; Finished rows and scoped items are not counted.
- A stored identity_parallelism hold reads as usage_pool_exhausted; the app names both Waiting for agent capacity, so they are one group.

### `FreesideModel/WorkflowPolicyModel.swift`

- A saved workflow policy change is local delivery evidence only, never an authority for the current layers.
- followingGeneralCount counts an unknown key too, though overridable can't offer it.
- overridable leaves out an unknown key, which this app can neither set nor clear.
- expected_revision is omitted while the daemon's revision is 0: the schema's minimum is 1, and a daemon that never recorded a change expects none.

### `FreesideModel/WriterMessageModel.swift`

- WriterMessageModel sends the operator's message to a running cordoned writer (send_writer_message) from its running transcript sheet and joins the messages this device sent with the ones the transcript read returns. Unlike ParkedTaskMoveModel, nothing is saved on the device: the daemon's record is idempotent and the transcript read returns it in operator_messages, so a message sent before a crash shows again from there, and a message is only worth resending while the run runs. An unanswered send stays in memory for an explicit Retry, which resends it unchanged.
- maxTextBytes mirrors the daemon's domain.MaxOperatorMessageBytes, the most bytes a message's text may take.

## FreesideCore

### `FreesideCore/AccountUsageView.swift`

- AccountUsageView draws only what the usage record holds: a window the collector didn't report is absent, never drawn as unsupported, and nothing is computed or added across pools.
- A stale reading is stated once, on the pool band in wax, and never on an individual window.
- Refresh stays per pool because the refresh_usage command names one pool; the collector is one of the pool's enrollments, so a pool with none has neither the Collectors fold nor Refresh.

### `FreesideCore/AgentTranscriptSheet.swift`

- The transcript sheet is the agent's own account, so its head says Unverified and it adds no daemon facts. Both views hold the whole transcript and open at its end, and both are lazy because a failed writer's transcript runs to megabytes. The operator's messages show after the agent's records because the stream carries no times to place them.
- The writer's prompt is not carried by the transcript stream, so the sheet takes it separately; nil starts the conversation at the agent's first message.
- running is set only with the running outcome.
- The message composer is offered only on a running cordoned writer's sheet.
- The screenshot composition lays the content out in place of the scroll view because ImageRenderer cannot settle a scroll view's height, and clips it to screenshotHeight: the conversation from its end, the raw stream from its head.
- A cordoned writer's sheet shows the operator's messages under the notice while it serves no records; a withheld transcript withholds none of them.
- defaultScrollAnchor for .initialOffset anchors only the first offset, so a fold opened higher up grows downward and each view opens at its own anchor.
- A Mac sheet takes its content's ideal size and a scroll view has none, so MacSheetSize gives it the width and height of the card's other long sheets.
- TranscriptStack is lazy in the live sheet so a transcript of megabytes lays out only the rows on screen, and plain in a screenshot because a lazy stack's ideal height is an estimate whose overflow draws over the head.
- Each unreadable line is its own row, so a stream the parser can't read at all stays lazy.
- The prompt is daemon-rendered text, so PromptBubble draws it verbatim with no Markdown read into it.

### `FreesideCore/AppSessionPlatform.swift`

- AppSessionPlatform.swift holds the launch entry points composed with the Keychain, kept apart from AppSession.swift so the session model names no Apple-only store.

### `FreesideCore/AttachmentLoader.swift`

- AttachmentReference holds the daemon-validated facts a card needs to decide an attachment's state before any fetch (plan 5.15): the loader reads media type and size from it rather than inferring them from bytes, and honors the daemon's recomputed availability. A small FreesideCore value type keeps the generated wire shape out of the loader's decision logic.
- AttachmentLoader is memory-only by design: bytes never touch the disk cache, so the no-high-sensitivity-at-rest default documented on CacheStore holds by construction (plan 5.14). A digest names immutable content, so settled facts are served from memory while retained; eviction makes a later visit refetch non-image bytes, and an image denied by the active budget retries when capacity is released or on the next card visit.
- A non-image media type (a verify log, say) is decided from metadata before any fetch; bytes stay nil until the user opens the attachment, and eviction drops only the optional bytes while the explicit state and size stay rendered.
- The unavailable phase means the daemon reported bytes_absent: the digest is held but its bytes are not. It is decided before any fetch, is distinct from fetchFailed, and is not settled: the next card visit re-reads the metadata so a digest whose bytes arrive in a later sync recovers.
- The fetchFailed phase is a transient failure (transport error, 404, or timeout) of a reference the metadata said was fetchable; it is distinct from unavailable and not settled, so the next card visit retries.
- The platform image wrapper is constructed only after the Sendable decoded CGImage returns to the MainActor.
- The image media types are the daemon's closed set (plan 5.15 rule 3); membership decides whether an attachment is an image without a fetch.
- classify decides from metadata alone and its order matters: bytes_absent first, then the device byte cap for any available reference, then the image/non-image split. The cap precedes the split because opening a non-image uses the same capped downloader, so an over-cap non-image offered as openable would fail on open and flip to tooLarge.
- load is idempotent per digest while retained: settled content is served from memory, retryable states (unavailable, fetchFailed) re-read the metadata, and concurrent loads coalesce onto one request.
- Availability is mutable between reads, so a settled notImage or tooLarge phase must downgrade to unavailable when its reference now reports bytes_absent; otherwise it would keep offering content the daemon no longer serves.
- A load that coalesces onto an in-flight request must reconcile with its own reference afterwards: the result reflects the reference the running request captured, so an absent-to-available flip racing a failed request would stay fetchFailed, and an available-to-absent flip would show a transient error instead of the no-bytes state.
- After a coalesced load, a flip to bytes_absent downgrades a phase holding no bytes to unavailable; a flip back to available re-runs classification for a phase that yielded no content; a retained image keeps its bytes; a result already consistent with the reference, including a concurrent loading owned by a newer task, is left alone.
- load(_:) serves a conversation message attachment, which is a bare digest with no typed metadata on the wire, so it fetches and inspects the bytes; a failed fetch resolves to fetchFailed so the next visit retries.
- loadReplacingRetainedImages gives an operator-selected budget-denied image priority over retained decoded images; evicted rows remain explicit budget denials so each can be selected again without exceeding the loader-wide pixel bound.
- nonImageBytes returns the coalesced task's value directly so a concurrent cache insertion cannot evict the bytes between load completion and handoff.
- The in-flight entry is cleared inside the download task's own completion, so it is gone before any awaiter resumes; clearing it in the initiator after awaiting the task would leave a completed task visible to a coalescer that resumes first and would wrongly coalesce a re-fetch onto the finished request.
- Image inspection and decoding run outside the MainActor; the actor reserves the accepted dimensions between these steps so concurrent rows cannot overrun the loader-wide budget while only the first frame is decoded.
- A budget denial is transient while another visible row owns the capacity: releasing retained pixels restarts as many still-visible denied rows as the newly available budget can admit, and download slots continue to bound encoded buffers and decoding pipelines.
- firstResult returns as soon as either the download or the timeout task produces a result. The tasks are deliberately unstructured so a transport that ignores cancellation cannot keep the card spinning after the timeout wins; the loser can no longer mutate state and is cancelled before return.
- Progress records its generation before enqueueing the progress event, so the actor's generation check invalidates an old timeout even when the main actor sees the queued timeout before it drains the corresponding progress event.
- Download slots bound how many request bodies and post-download buffers accumulate independently; each admitted pipeline is still bounded by maxBytes, so unbounded card row counts cannot multiply the encoded-byte budget while inspection and decoding run.
- The size cutoff runs before the chunk is appended, so the cap bounds accumulation even when one chunk would cross it; oversize is a settled fact of immutable content, not a transient failure.

### `FreesideCore/BundledPairingCodeSource.swift`

- The pairing code is minted by running the bundled freesided CLI, which finds the daemon's pairing socket, checks the server's peer UID, and validates the answer, so the app reimplements none of that and cannot drift from the daemon. The CLI's stdout holds the code: it is parsed and dropped, never logged, kept, or put in an error, and stderr is discarded unread.
- The mint timeout is longer than the CLI's own five-second request timeout, so the CLI's refusal normally arrives first; the timeout only bounds a CLI that hangs.
- Process exit, output, and the deadline race on one event stream using unstructured tasks, because a blocked read cannot be cancelled and a task group would wait for it.

### `FreesideCore/ClampedText.swift`

- ProbeBoundedLayout offers its content the height of its probe, so a ViewThatFits inside can ask from the layout pass itself, at the real width and text size, whether the whole text fits the collapsed line limit, with no measured state arriving a frame late. The control therefore never reveals nothing.
- ClampedText's clamp is only visual: VoiceOver reads the whole text in both states and gets More or Less as a named action, and the control is a real button reachable by Tab and Full Keyboard Access. With Larger Text the line count holds and the text never shrinks. More sits at the column's trailing edge on the last drawn line's baseline because SwiftUI has no inline truncation control; the caller owns isExpanded.
- spokenName says whose text the control opens, so several clamps on one surface are not each heard as a bare More.
- Vertical padding of 8 then -8 gives the More control a touch target taller than its line without spreading the line.

### `FreesideCore/CompatibilityRefusalView.swift`

- CompatibilityWords is the one wording shared by the refusal screen, the freshness banner, and the Mac menu-bar panel so the three read alike; its update instruction names only today's installers.
- CompatibilityRefusalView replaces the whole inbox while the daemon and app can't talk; the cache stays on disk but isn't shown, and the inbox returns on the first round whose health read finds them compatible, with no relaunch.

### `FreesideCore/ComposerAttachmentChip.swift`

- The folder chip's name uses layout priority rather than ViewThatFits, which never settled inside the chip flow at some text sizes.

### `FreesideCore/ComposerAttachmentIntake.swift`

- ComposerAttachmentIntake turns what the operator drops, pastes, or picks into named bytes the draft can check. An image with no name gets one from its kind and format; image bytes the daemon wouldn't call an image (HEIC, TIFF) are re-encoded first. On the Mac a folder goes to ComposerFolderIntake and on iPhone it is refused; a package is refused on both; a composer that takes no folders refuses one on both, before reading it.
- A folder inside the project's repository is attached as its repository path with a trailing slash: the agent already has it, so nothing uploads.
- Reads a file or folder the operator dropped, pasted, or picked. A file over the larger (file) limit is refused before its bytes are read. `repository` (the project's `owner/repo`) and `held` (what the composer and the batch so far take) decide a folder; a file ignores them.
- Names image bytes with no name of their own, re-encoding a format the daemon doesn't sniff as an image: pasted images as PNG, which keeps a screenshot's pixels exact, photos as JPEG.
- Re-encoding carries over the source image's metadata so a portrait photo keeps its orientation, except its location, and encodes JPEG at 0.9 quality.
- Dropped or pasted item providers are read in order: a file URL as a file, otherwise image data as an unnamed image. A file URL this app can't read (another app's file pasted on iPhone) falls back to the provider's image when it offers one.

### `FreesideCore/ComposerFolderIntake.swift`

- ComposerFolderIntake uploads a dropped folder's files and has the daemon recreate the tree, because the agent runs in a container that cannot see host paths; a folder inside the project's own repository is inserted by path instead, since the agent already has it. The Mac app is not sandboxed, so it can read a folder's ancestors to find the enclosing checkout; a sandboxed app would need another way.
- enclosingCheckout trims path components rather than calling `deletingLastPathComponent`, which turns "/" into "/.." and never reaches a fixed point.

### `FreesideCore/ConsequenceSheet.swift`

- ConsequenceSheet is the one place wax is allowed. It names the action, states its consequence in the daemon's words, and binds the submission to the reviewed item by id and version, so the operator confirms exactly what will be sent.
- The consequence and binding line read from the item that will be submitted, never from a later refresh.

### `FreesideCore/ConversationView.swift`

- The thread prints neither an author nor a time, so each message's VoiceOver label leads with both and the body follows.
- Expanded long messages are tracked by message id, so a reorder or an appended message never moves the state to another message; the state lasts while the conversation stays on screen and is never saved.
- A message body's line limit bounds what is drawn, never the text, so selection and copy are not handed a shortened string.
- On the Mac the exact instant of a message is hover help. On iOS one long-press menu carries it beside Copy Message, because a selectable body would claim the long press for its own menu and leave the time reachable only from the message's padding.
- On iOS a selectable Text offers only its own whole-body Copy, so the message's long-press menu carries copy instead and selection applies only where a pointer can drag.
- Before iOS 18 and macOS 15 the bottom scroll anchor also pins content shorter than the view to its bottom, so those systems keep opening on the start.
- routeOptions lists the answer routes a composer offers in display order; it is empty for a composer that carries no route, and the first is the default selection.
- attachments is non-nil only for a spec approval's Discuss, the one discussion that hands files to an agent; the presenter owns the draft and sends it with the message.
- Send needs text in the field unless the answer's options all came from the card, in which case it may go without a note.
- A read that finishes after a Cancel or a send must not add to the presenter's next draft, so the sheet's Presentation is marked closed when the sheet goes away.
- The submit button lives in the sheet body rather than a toolbar so it carries the design language's primary recipe; the action row keeps the Return and Escape bindings the placements supplied.
- The answer routes are typed by the daemon, so they render as plain items: no agent proposed the default, and the source states no consequence for either.
- A TextEditor has no prompt of its own, so the placeholder is drawn over the empty editor, never written into message, and leaves clicks and VoiceOver to the editor beneath it.
- The byte counter uses a fixed font face because the platform caption draws under the 11.5pt size floor on macOS.
- On the Mac the attaching field is the New Task composer's text view, which takes a pasted or dropped file or image as an attachment where SwiftUI's editor would insert its path. The iPhone's editor never pastes a file, so it keeps the SwiftUI one and offers Paste in the Attach menu.
- attach reads items off the main actor where it reads files, adds each in order, and each batch's refusals replace the previous batch's.
- Presentation is a class, not a struct, so a read that outlives the sheet sees the change to isOpen.
- The file importer's .data content type leaves out folders and packages.
- A TextEditor insets a line by 5pt on both platforms and UITextView adds 8pt above and below the text; the padding makes up the rest of the field's 12pt by 10pt.

### `FreesideCore/CurrentRunTranscriptChip.swift`

- The chip's tap asks the task page to open the running sheet; the page holds the sheet, not the chip, because the chip leaves when the writer ends and the sheet must stay to become the finished or failed one. The chip draws no unverified: the sheet's head says so.
- The running sheet reads the run as it moves on: once the writer ends it passes the ended outcome and working time, so the sheet becomes the finished or failed one with what the run page would show.

### `FreesideCore/DaemonLifecycleCommand.swift`

- DaemonLifecycleCommand is the installed app's non-UI lifecycle front end; its result is one line of stable key=value fields for shell callers, and diagnostics use tokens.
- run refuses an unsupervised tier before constructing a registration boundary; the makeService factories let tests prove that refusal is inert.
- Do not join a task group around the registration call: SMAppService.unregister can stay suspended after cancellation, and the CLI must still return on time.

### `FreesideCore/DaemonMenuModel.swift`

- The daemon's compatibility level and floor come from GET /health; a daemon that omits either reports 0 for it.
- incompatibility is the same verdict the sync round reaches from the same fields; a different contract digest alone is never an incompatibility.
- The unsupervised state is for an app with no LaunchAgent of its own (the ephemeral tier): the menu neither reports nor controls a daemon lifecycle. DaemonMenuModel never produces it; the app shows it in place of a model.

### `FreesideCore/DaemonMenuPanel.swift`

- DaemonMenuPanel takes plain state so the screenshot suite renders every daemon state; click-outside dismissal comes from the MenuBarExtra window style, while Escape and each row action dismiss through the environment.
- NeedsYouCount is nil until the list has loaded, because a zero would read as nothing needing you; nil also disables the Show Needs You row.
- unattendedStopped is the daemon's operating state, not its process state: a running daemon can have unattended operation stopped.
- The panel body holds keyboard focus for its whole life and arrow keys move a highlight over the rows, because a macOS button takes programmatic focus only under Full Keyboard Access; the focusable edit-style interaction makes the keys work for every operator.
- The menu-bar scene sits outside FreesideRootView, so the window root's copyable-text default doesn't reach the panel and it enables text selection itself.
- The menu-bar mark's status dot uses the day cut for both appearances because the bar draws on the system's own ground; a healthy running daemon, a check in progress, and an app with no supervised daemon show no dot.
- The daemon's own lifecycle dot wins over the stopped-unattended dot, because a daemon that is down or unreachable makes the synced operating state old news.

### `FreesideCore/DaemonPane.swift`

- The Daemon pane shows the paired daemon and sync state; on the Mac it is the menu-bar panel's Daemon section, and the iPhone has no version or start time (they come from the Mac's menu-bar model), so its host row names the host alone.
- sync is nil before pairing; the Mac still draws its supervised daemon so Start stays reachable as in the menu-bar panel.

### `FreesideCore/DaemonService.swift`

- DaemonServiceControlling is the app's launchd boundary: menu state depends only on this protocol, production registration stays inside ServiceManagement, and tests use a fake without touching the user's launchd domain.
- A registration can be current but awaiting the user's Login Items approval; the registration generation is remembered so an ordinary app relaunch does not unregister the pending request.

### `FreesideCore/DecisionCardComposition.swift`

- foldedFacts is a module separate from facts so a composition can place the folded routine facts under its actions while .facts stays ahead of them.
- A card that leads with its claim draws its leading claims module in the card on every platform, and leads with its claims even when none carries inline text, so the lead is never empty while a claim exists. Elsewhere a claim without text stays supporting context.
- A card whose frame places readable claims inside its own order (frame 5.3: the diagnostic between the failure's facts and its stages) draws the claims an operator can read in the card on every platform, without making them its lead; a claim without text stays supporting context below the actions.
- With no caller-chosen prominent claim, the claim the operator can read leads and an attachment claim stays supporting context (plan section 9); this is the split the macOS action region already applies, where text claims sit above the actions and attachment claims move to the card's foot.
- The claims a card that leads with its claim draws in the card itself are left out of every other place a platform lists claims, so the claim renders once; the set is empty for a card that does not lead with one.
- The Evidence fold lists the foot's attachment claims and, on iPhone, the text claims a supporting claims module would otherwise draw below the actions; the Mac lists those text claims in its action region instead, so the card draws each once (#2607).
- A specification approval's reason is the agent's summary, and its freeside.summary claim is built from the same bytes, so drawing the reason too would repeat the labeled claim stripped of its unverified register (#1098). The rule is per type, never a comparison of the two strings.
- A specification approval's reason is the agent's summary and an agent question's reason is the asking invocation's statement of why it stopped; plan section 9's Summary Provenance has agent prose labeled wherever it draws, so the shell quotes such a reason under its producer label.
- A type this build does not know cannot vouch that the daemon composed its reason, so the shell quotes it as unverified prose.
- Recorded Context carries an item's reason in full on every type (plan section 9 revision 82), including one the card draws nowhere else; it is nil only when the daemon recorded no reason.
- proseMeasure (596pt, a 640pt card's line inside its 22pt padding) bounds the ask, the statement or reason, claims prose, finding messages, and the conversation thread, leading in the column; fact rows, specification and diff blocks, attachment rows, checklists, the stage rail, comparisons, control rows, and folds take the full column.
- On a spec approval the conversation draws inside the card's modules under the specification, because the thread is about the specification and ends in the reply link (frame 5.1); every other card keeps it directly under its ask.
- The keyword over a card's leading claims names what the agent is claiming rather than that it is a claim (R5); the unverified register is drawn beside the keyword, never spelled in it.
- The card shell draws an item's reason, not a module, so the reason's place is a rule of the type rather than a position in modules.
- The line under the ask is the stored text with its first letter capitalized when its first word, less one trailing comma, semicolon, colon, or period, is only lowercase letters with optional inner hyphens or apostrophes; any other first word (with a digit, underscore, dot, slash, backtick, or capital) may be an identifier and is left as written. It is a presentation rule only: reason(for:) and Recorded Context keep the stored text.
- Plan section 9 (revision 82) places the reason by a per-item test: it folds only where the card's lead already states it. The question, final review, and finding cards lead with their own module and keep the recorded sentence one disclosure away; a proposal's reason restates its ask at the planned gate and folds there; a blocked card leads with the wait its typed facts name. Every other type draws the reason under the ask, and no type folds it without a test that says its lead covers it.
- Where the shell draws the reason of this `item`. A question that carries no typed decision draws no lead and keeps the generic ask (`rendersAsk(for:)`), so its reason stays under that ask rather than folding away from a card with nothing else to read first.  A finding adjudication's reason says what accepting does (`findingAdjudicationReason` in daemon/internal/engine/finding_adjudication.go). The recommendation states the same outcome finding by finding beside the batch action, so the reason may fold while that is on the card. An item whose recommendation did not revalidate has no other statement of it, and an action's consequence never folds (plan §9), so its reason stays under the ask.  A blocked item's reason says what the run waits on and since when (`ensureSpecificationBlockedItem` in daemon/internal/engine/specification.go, the one writer). The card's lead names that wait and its Waiting fact gives the duration, with the exact start in Identifiers, so the reason leaves the face. That holds only for the wait the daemon writes today: an item with no typed wait keeps the generic ask and its reason under the ask. A wait on PR checks or an external review is not a blocked item's wait: its one writer (`deadlineRegistration` in daemon/cmd/freesided/scheduler.go, #2752) records only that the deadline elapsed, on the ready item, which draws it as a Checks or Review Facts row with the exact instant in Identifiers.  A proposal opened at its planned gate carries a reason that only restates the ask: "Start the daemon-enumerated work subject" (daemon/internal/engine/proposal_admission.go), "Decide the proposed effect on the source issue" and "Decide whether to file the follow-up issue" (daemon/internal/signet/effect_proposal.go), and their revised forms (daemon/internal/signet/proposal.go), whose revision the card's own rows state. The one proposal reason that says more is the closure notice, that the source issue could not be closed automatically and that the notice does not hold the pull request; the daemon opens that item as exceptional, and only that one. So a proposal's reason folds at the planned gate and stays ahead of the actions on any other class.
- A claims module draws in the card only what the foot leaves out. macOS lists text claims in the action region, so a claims module draws there only where the claim is the card's own lead (D08).
- A routed dispute heads its findings with one Findings (unverified) keyword, because the reviewer's messages and the model's routes are unchecked.
- The final review draws its summary section even with no inline summary text, to say the summary is unavailable.
- The drift audit's explanation and fixes are the audit model's words, so they draw under an unverified keyword (frame 5.2).
- Claim lists draw from the item's claims less the review guide's claim while the Review Guide module draws it, so the guide renders once and its digest stays in Identifiers. The foot, Evidence fold, and a claims module read from this; the Mac action region reads the item's claims directly because it draws only inline claim text and the guide's claim carries none.
- A final review's verdict is stale only when the daemon superseded its binding (readiness_invalidation); that is a daemon fact and the client compares nothing.
- Only a recommendation earns the card's one fill (R6), because a fill reads as advice. The recommendation block holds the fill in its own block so the row fills nothing, unless the operator holds a pick: then on a finding adjudication the control that sends the picks (Choose Another Route) is filled, because the acceptance sends the proposed routes and drops the pick. A card with no recommendation fills nothing, nor does a stale final review, whose proof no longer covers the head View PR would open; requested_decision may repeat an action, so only the first is filled.
- Spec approval moves Discuss under More Actions because the conversation under the specification is where a reply starts (frame 5.1).
- Every composition places .facts ahead of actionInsertionIndex, because the daemon's typed facts inform the decision and so never render below the actions; where each type puts them among its own modules is that type's judgement, and each card leads with the module its plan section 9 row leads with, keeping identifier-shaped facts last.
- The card foot places folds by the task page density rule: what you would copy is in Identifiers, and what you would read is in the body (#2607).
- A card on a task page hands its identifier rows to the page's Identifiers footer instead of drawing them itself.
- A claim source disclosure is keyed by label and digest together: neither is unique alone, and two claims that share both are the same bytes under the same name, so opening them together loses nothing.
- DecisionFactPlacement splits a card's facts between beside the decision and the closed Run and Binding Details disclosure. cardFacts carries coordinates only, so on a type that folds them every row folds; a notice is not a coordinate (the commit-plan notice says something about the candidate being decided on), so it stays visible on every type. The execution failure keeps only what failed visible and folds the run's other facts and other agents into folds (#3358). pools, locale, and timeZone take no defaults so a card names the pools it reads rather than dropping readings by omission.
- The Other Agents summary counts offers and those with quota left but never weighs them: no offer is reordered, hidden, or disabled (#1722).
- A finding card is identified by the daemon's finding id: its open disclosure and alternative selection are held under it, so neither follows a card's position when the proposals reorder.
- The daemon normalizes a finding message's whitespace, so the body after the title is at most the rest of one paragraph.
- When a model wrote a proposal, its rationale, evidence, cited rules, assumptions, and questions are the model's words and draw as quotes under unverified keywords; the daemon's fast path wrote them otherwise, and they draw as the daemon's own text.
- A route this app does not know is never offered as an alternative, because picking it would send unknown back to the daemon (api/README.md, Response Tolerance).
- A finding's reason draws two lines on a card with one finding and one line once the card binds two or more, so two realistic findings hold their recorded budget to the actions (DecisionLayoutBudgetTests; the first viewport is 520pt, #1141).
- A held alternative is said on the card's face, because the route list sits inside the closed disclosure and without it a card would hide a choice that Choose Another Route still sends, while accepting sends no choice at all.
- Checklist Result cases are declared in render order, most severe first, so allCases is both the grouping key and the order the verdict line counts in.
- Only note is a noun and pluralizes in a verdict count token; failed, waived, advisory, and passed are states that read the same at any count.
- The handoff tip row shows the tip the handoff check resolved (plan section 7); a later advance of the target marks nothing stale, so this row never does, and a detail recorded before the field existed shows no row.
- A terminal review outcome this build does not know is shown as Unrecognized outcome with the note result, never read as a pass.
- In a run row the stage rail's compact label style draws the dots alone because there is no room for headline labels under four dots; the names are left to the accessibility summary and, on the desktop, the hover tooltip.
- The stage rail marks the current entry with a filled ink marker and a prior one with a hollow ring, without the accent: accent means an Inbox item waits on the operator, which a milestone never says.

### `FreesideCore/DecisionDetailView.swift`

- DecisionDetailView is one item's self-contained decision card: header, reason, evidence, labeled agent claims, the bindings the decision will commit against, and exactly the item's requested actions; actions stay disabled until the model's revalidation of current state succeeds.
- PageSeat is the card's seat in the task page, which owns the scroll view: the card draws none of its own and on iOS hands its sticky recommended action up to the page (TaskPageFooterKey); its identifier rows join the page's Identifiers footer. Only the card can build them, from facts its model fetches, and the page draws the footer.
- RunTimelines carries the synced run timelines a ready card reads its run's outcome list from, and what keys its reload; the card is built from an InboxStore, not the sync coordinator, so these come in as values with the coordinator's load call, and the default holds no timeline and loads nothing.
- requestKey keys the card's timeline load as the run timeline page keys its own, so the card refetches on every canonical replacement; it is nil, so nothing loads, unless the card is a final review or carries an agent transcript and its run is listed, because the coordinator prunes the timeline of a run it doesn't list.
- A card carries an agent transcript only for a failed invocation (failureTranscriptClaims in daemon/internal/engine/execution_failure.go), so the transcript sheet opens failed with the run's stage, attempt, and working time from the run's clock so it agrees with the run's strip.
- discussAttachments holds the files the open Discuss sheet will send on a specification approval; it is emptied whenever a message sheet closes, sent or not.
- questionChoices holds the option picked for each decision of an agent_question by decision index, empty until the operator picks; a decision the owner answered before shows that answer, read from the item each time rather than copied here, so a new item never keeps an old one.
- findingReasons holds the reply reason the operator typed for each external finding by finding id; it is kept when the route changes, so picking Decline again brings the draft back, and only a route that replies sends it.
- usagePools carries the synced usage pools the Choose Another Agent dialog reads each offer's reading from; the card is built from an InboxStore, not the sync coordinator, so the pools come in as a value.
- servesQuestionOptionAnswers is whether the daemon accepts the options an answer chooses (/health lists question_option_answers); without it an answer is typed in the composer, as an older daemon requires. It comes in as a value because the card is built from an InboxStore, not the sync coordinator.
- A nil findingReasonPreferences keeps the reasons in memory so a screenshot or test neither reads this device's state nor leaves any behind; the app passes .shared.
- The card re-validates on open and whenever the cache is evicted for a new sync epoch (revalidationID carries the store's cache generation), so a card left open across a restore recertifies the re-bootstrapped snapshot instead of sitting on a stale validation.
- card_opened is recorded the moment the card is on screen, before validation and the action-surface fetch (which follows separately), so open-to-decision includes their latency and a fast resolve-and-leave still records the open (plan §8, §9).
- The launch composer is presented only once the card can present it, not from init: otherwise the sheet would open before validation, a state a click can't reach.
- A new item version can carry a different recommendation, so recommendationVisible resets; otherwise the sticky action would stay reachable from the last version's scroll position, offering a replacement action whose reason and provenance were never on screen.
- Return takes a validated recommendation and otherwise yields the responder chain: with nothing to take there is nothing to announce, and swallowing the key to post an unavailability banner made every card without a recommendation answer Return with a notice. On a task page the handler sits on the card alone so Return on a one-line row or a task control cannot decide this card.
- The sticky recommended action uses the same ranking gate as the card's own recommendation block: the served action surface decides what this client may submit, so a stored recommendation the surface no longer ranks must not reappear as a footer button once the block itself has stopped rendering.
- onPage says whether the card sits on a task page, whose Identifiers footer takes the card's identifier rows; it is explicit rather than read from the seat because a screenshot draws the page's card with none.
- recordedContext reads only which fact rows fold, which no reading's wording changes, so the process locale and time zone serve.
- A follow-up filing's title and body, and an issue comment's body, are the agent's words: they stay in this module ahead of the actions so the operator reads all that would be posted before deciding, and each draws in its own unverified section so none shares one with a daemon fact.
- proposedIssueTextSection shows one field of the follow-up issue or comment in full and as plain text: the operator approves the exact text that would be sent, so nothing is truncated and Markdown is not interpreted.
- The decisions the agent stopped on lead the card, each with its own question in the serif, so the shell draws no generic ask above them. The daemon types the decision structure, but the question, blocking explanation, option labels, and tradeoffs are prose from the asking invocation's Question claim (plan §9), so each decision carries the unverified register label directly above its question; the per-option marker stays on the recommendation it qualifies. Who stopped and what blocks the run render once as fact rows below.
- A Mac sheet takes its content's ideal size and the reader's scroll view has none, so the reader sets an explicit frame at the width the card's other long sheets take, which fits the reader's own 72-character measure.
- Claims are identified by position because two claims may bind the same artifact under different labels and neither field is unique.
- The screenshot card helpers draw the project-owned card content without the navigation and presentation containers that ImageRenderer cannot draw off-screen on macOS.
- Each finding is one item showing its exact message, the route under its keyword with who proposed it, and the clamped reason; the rest, the route list included, sits in the item's disclosure. Nothing drawn from a proposal renders outside its item, so a route list belongs to the finding it sits under and no content spans the action region; a held alternative shows on the face so closing an item never hides a choice the operator can still send. The daemon's message and coordinates are plain text and fact rows; a model's route, rationale, and supporting statements are quotes under unverified keywords.
- A finding's coordinates are daemon-authenticated, so they keep their own register inside the disclosure and are never mixed into the producer's content around them.
- routeSelection returns the proposed route until the operator picks another and again once they pick it back, so a held pick is always one the daemon accepts as an alternative.
- selections returns the held picks after the operator picks a route for a finding: a route other than the proposed one is held, and the proposed route clears the pick, so the card's fill returns to the acceptance (R6).
- holdsPick is true when the operator holds a route pick on the item's findings, which moves the card's fill to Choose Another Route; it counts only picks on findings the binding lists, as the command sends them.
- The daemon refuses a Decline and Reply or Defer and Reply route without a reason, so Apply waits for the reply's reason (findingRoutesReady).
- disputedFindingReason shows the adjudicator's view of one disputed finding in the model's unverified register, with the review identifiers: what the model favored and why, so the operator does not decide blind. It never selects a route.
- findingRouteOptions lists the offered routes this app knows plus the settled route when it is not among them, so the operator can return to it after picking another.
- The daemon binds this expected cost count to the durable declaration, so it is carried through unchanged and must not become operator input.
- The card's identifier rows keep the full head, base ref and SHA, and publication identity for audit and copy: the "Bound to" row abbreviates the head and base to eight characters, but the approval authorizes this exact prospective merge, and two bases sharing an eight-character prefix are otherwise indistinguishable.
- The uncertain receipt outranks a failure: when a preserved command may hold a recorded result, resending it is the actionable step, whatever else failed.
- A closed card draws no control group but keeps the Retry under the uncertain receipt: resending is how this device learns whether the command landed before the item closed, and what clears the entry.
- UnverifiedRegister is a section's unverified register, set when an agent wrote the section's content: the "(unverified)" label and whether the label carries the card's one explanation control both follow from this one value rather than from the title's text, so a section cannot claim one and draw another.
- infoSlot is nil when every unverified keyword on the card is a disclosure's own label, which has no room for a second control.
- A disclosure's own label draws the keyword without the explanation control: the label is what opens the section, so a second button inside it would hand touch and VoiceOver the disclosure rather than the explanation.
- Each offer block reads aloud as one static-text element under an explicit label: the words a combined element would speak, but one an assistive client can read back in a test host, where a combined element answers nothing. One block per offer keeps a reading that wraps on the phone with its own offer.
- AttachmentRow shows content in the evidence layer with its binding digest as a subordinate, copyable caption in every state. A text claim renders its daemon-verified inline content directly; otherwise the fetched bytes render in an explicit attachment state. Attachment bytes remain memory-only.
- AttachmentRow.reference carries the daemon-validated media type, size, and availability (an evidence reference's section 5.15 metadata, or a task attachment's record). It is nil only for a conversation message attachment, which the wire carries as a bare digest with no metadata; that row falls back to fetch-and-inspect and shows no typed media or size caption.
- The attachment load is keyed on availability as well as the digest: the contract lets a refresh flip availability for the same digest without an item-version change, and SwiftUI reuses the row, so a digest-only id would never re-run the load and the loader's downgrade and recovery logic would never see the new reference.
- Actions are keyed by position because requested_decision does not enforce uniqueness, and duplicate identities may not drop a button.
- The More decision actions menu disables text selection, as the task's menu (TaskActionsMenu) does: a selectable label would answer for the menu button's spoken label.
- presentLaunchComposerIfReady opens the launch's composer through the path its button takes, then consumes the request so reselecting the item doesn't reopen it.
- macOS ImageRenderer does not apply its injected Dynamic Type environment to ScaledMetric, so screenshotMetricBase mirrors the screenshot-only font bridge's iOS scale so the matrix still exercises the production metric behavior.
- The revision sheets put Submit in the body as a control in the primary recipe, not as a toolbar item; Return and Escape still reach it.
- EffectProposalRevisionSheet is the single-control edit sheet for a source-issue-closure proposal: one toggle for whether the PR closes the issue. The daemon owns the target, provenance, and origin, so nothing else is editable.
- The closure sheet's Approve stays disabled until resolves differs, because the daemon rejects an unchanged revision.
- The snooze sheet checks a chosen moment against the current time, not the sheet's opening one, because a moment that has since passed is no longer a snooze; the screenshot composition uses the injected now instead so its golden stays deterministic.
- timelinePage is one modifier chain for both widths, with the width choosing its values: a branch would rebuild an open timeline when its size class changes (a resized iPad window, a rotated phone) and drop its folds and loaded evidence.
- PullRequestLinkCopyButton writes the exact pull request URL View PR opens and announces the copy, without sending any client command or depending on DecisionModel.actionsEnabled.
- TimeFormatEnvironment hands its content the locale and time zone installed where it draws. Read on the card itself from its module builders, both come back as SwiftUI's defaults (the process zone and the root locale), so the closed card printed its time in the wrong zone under a pinned screenshot or a device set to another zone; read in a body of its own they are the installed values.

### `FreesideCore/DecisionOutcomesPresentation.swift`

- The outcome list is read from the run timeline's outcomes, which decides nothing; it carries no verdict on the merge, so it folds under the actions. A finding's message and reason are the reviewer's and the agent's words, kept apart in Finding so the view labels them as claims.
- Nil when there is nothing to draw: no list, as from a daemon that serves none or a timeline not yet loaded, or an empty, complete one. An empty list the daemon could not read in full still draws, as its notice alone, so it never reads as a run that posted nothing.

### `FreesideCore/DecisionReviewGuideView.swift`

- The Review Guide's stops, summaries, captions, questions, and notes are the agent's claim, quoted under the unverified register; each excerpt's path, lines, and text are daemon facts. Every string draws verbatim, so agent prose carries no live link and excerpt text is never reformatted.
- excerptText never wraps lines: the block scrolls sideways, and an offscreen render, which cannot draw a scroll view, clips it instead. Each number shares a grid row with its line, so a taller line (an emoji, a tall script) keeps its number beside it.
- DecisionReviewGuideOmissionView shows a ready card's guide omission (review_guide_notice.omission) as a daemon fact, with no unverified register, and says why the card shows no guide.

### `FreesideCore/DecisionStopCausePresentation.swift`

- Every sentence is chosen from the item's typed review_diminishing facts and action list, never parsed from `reason`; the audit model's own words stay in Audit so the view can label them as its judgment rather than daemon-computed facts.

### `FreesideCore/DecisionSummaryPresentation.swift`

- DecisionSummaryPresentation yields source slices of a card's agent summary, never a new claim or factual summary. It recognizes two heading conventions: `## Change` with `## Remaining concerns`, and the handoff-report `## Result` with its parts. Ambiguous input stays an explicitly incomplete excerpt with unknown omitted concerns.
- DecisionSummaryPresentation.concerns is nil when the report's parts were not extracted and empty when the report lists none.
- DecisionSummaryPresentation compares drawn text as arrays of Characters rather than a joined string, because joining what is left after the filter would merge a virama with the consonant across a removed space.
- A lead prefix that ends at a paragraph break parses on its own; one ending inside a block is cut in the parsed source after as many drawn characters as the prefix holds, because a half-open list marker or emphasis span prints literally. Inline markers are not drawn, so the cut can fall later than the prefix, and a source whose drawn text fits the bound is no excerpt. Each block after the first also spends blockBreakCost.
- DecisionSummaryPresentation.concernCount counts only when every drawn part is a flat Markdown list; prose is never counted, since a number the source does not state would be a new claim.
- The first heading picks the heading set. `## Details` is supporting text, allowed in both sets and drawn in neither the lead nor the concerns. The presentation sees only the claim text, not the stage that wrote it, so the aligned set takes every stage's parts together.
- Section extraction keeps line endings and body bytes intact; a fenced block, an unknown heading, or a repeated heading makes section boundaries ambiguous, so extraction yields nothing.
- An empty lead or part is refused rather than drawn, since it would read as nothing to report, which the source does not say.
- SpecificationBlock.prefix cuts at a word boundary and returns nil when nothing would be left to draw, including a limit that ends inside the block's first word unless splitsWords allows it (a lead that is one long word).
- Every Markdown marker is whitespace or ASCII punctuation, so any other character (a letter, digit, emoji, dash) counts as text the report holds.

### `FreesideCore/DecisionSummaryText.swift`

- DecisionSummaryText draws an agent summary's blocks in the card's body face at one size, so a paragraph reflows to the card width, a list hangs under its markers, and a heading is heavier, never larger. A card is not a reader: nothing scrolls sideways and no block outgrows the text beside it. Links carry no action and images no URL, since the blocks arrive inert from SpecificationMarkdown.
- The bundled Plex faces have no italic, so emphasis takes the system italic at the drawn size, and a sized system font does not follow Dynamic Type by itself, so the size is a ScaledMetric.
- DecisionSummaryText.inline is shared with a finding's title, which runs in with its keyword as one Text.

### `FreesideCore/DesignLanguage.swift`

- The outline of quiet chrome (the faint chip, the segmented control, the menu panel): promoted to ruleStrong under Increased Contrast the way every other structural hairline is. An outlined action takes ruleStrong itself (R6), since its outline is what makes it a button.
- A bordered item's hairline. Structural, so Increased Contrast promotes it to ruleStrong as it does `rule`. Dusk takes its own cut: the card edge on graphite needs a step between the hairlines.
- Modern AppKit normalizes the high-contrast appearance names to base Aqua, so the workspace's increased-contrast setting is the live trait; the launch argument pins it for captures.
- FreesideLadder holds each platform's point sizes, control heights, and card gaps as values, so a test can pin either platform's steps from one host; current is the one a build draws.
- The mono value step is set under the design handoff's 12 and 13.5 so a Plex Mono letter is about as wide as an average Plex Sans letter at the label size, and a value no longer reads larger than its label.
- screenshotDynamicTypeSize is a screenshot-only bridge for exercising iOS Dynamic Type metrics in macOS ImageRenderer; production never sets it and uses the platform's native text sizing.
- Registering the bundled faces is idempotent: a repeat registration of the same file reports an error CoreText already tolerates, so the result is deliberately not asserted on.
- size(of:) gives the platform's own point size for a text style (17pt body on iOS, 13pt on macOS), never under the ladder's floor because macOS sets caption and footnote at 10pt. On iOS it is read at the default content size, since relativeTo: applies the user's Dynamic Type scaling afterwards.
- SwiftUI rounds a relativeTo: size to whole points, so a half step such as the Mac's 11.5 mono value would draw at 12. macOS never scales relativeTo: with the environment's Dynamic Type size, so it takes a fixed size and loses nothing; iOS keeps the scaled size because a fixed one would stop following Dynamic Type. screenshotMetricBase applies the iOS ratio inside the screenshot bridge, where relativeTo: scales nothing.
- The disclosure chevron is a 10pt glyph on both platforms, a mark and not text, so the ladder's floor does not bind it.
- A dashed StateChip marks the not-observed idle state. A cut chip is the task surfaces' status chip: free to wrap (a task status is the daemon's full phrase), with border and text toned separately. A fill washes the chip, but at an accessibility text size the chip is plain colored text and no fill draws.
- The "(unverified)" register stays in the label so agent prose never reads as a fact; only the sentence explaining it moves behind the info button. The button opens a popover and does nothing else, so it can sit beside a decision without triggering one, and it is a real Button so keyboard and VoiceOver reach it without hover. rendersInteractiveControls false draws the same glyph without the button, for a surface rendered offscreen.
- A card has one explanation control, on its first unverified keyword in reading order (R25); every other unverified label is the keyword and its register alone.
- SentenceDisclosure's caller owns isExpanded, which is how a surface persists the state. The summary sits beside the label while both fit one line and stacks under it otherwise, never truncating either (R22). menuItems puts a context menu on the toggle alone, so the open content keeps its own menus and text selection; nil puts none.
- SystemCallout sets apart the daemon's own statement inside a card; it is never drawn around agent prose, which takes QuoteBlock.
- A Notice states and never carries a text action. Where it has an act, the act is a real button on its own line under the sentence, outlined, and wax-outlined when the notice is wax. A card puts the act in its control group instead and passes no action here.
- Under a wax notice the button takes the wax outline to mark the notice's tint and not a destructive act; otherwise the plain outline. Never the text cut.
- drawn is the sentence as styled text where a span takes another face, such as a digest in mono; sentence must hold the same line as plain text.
- CompactMark never carries a glyph or the explanation control (R25); the card's one control sits on a full label.
- Picking an option only moves the selection; a ChoiceList never submits, so the surface that composes it owns the submit. The list is one focus stop, as a radio group is: Tab lands on it, arrows move the pick, and the ring sits on the picked option. VoiceOver reads each option as a button with the selected trait, inside a group named by accessibilityLabel. An inert list records a choice already made: no mark column, no focus stop, no buttons. An option's accessibilityValue is read after its label; a caller that sets both detail and accessibilityValue hides the drawn detail from VoiceOver so the value is read once.
- A ChoiceList's accessibilityLabel names what the list chooses and is spoken, never drawn; a caller that wants a visible head draws its own keyword.
- ChronologyMarker is the one marker for every newest-first list: entry 0 is a filled ink dot and later entries a hollow ring; the task timeline adds a diff-green stage start and a wax failure, neither the only signal since the entry's words say the same. The Finished list does not draw these markers (its rows draw lifecycle glyphs). An entry that folds an explanation draws a disclosure triangle of the same size, color, and fill, pointing right while closed and down while open.
- FreesideLink is navigation text that wraps a Button or NavigationLink label; an action that submits keeps a plain Button. VoiceOver reads the title alone, since the trailing chevron is decoration.
- A fact value longer than stackThreshold (40, the design token fs-fact-row-stack-threshold) stacks at every type size, because a digest or invocation id has nowhere to wrap and a trailing value would break mid-token or squeeze the label out. It counts grapheme clusters, which equals the character count for the ASCII labels, ids, and digests these rows carry.
- When a FactRow draws a chip or styled text (drawn) in the value slot, value must hold the same line as plain text so the stacking rule reads one string.
- FactRow lays out an explicit trailing column on both platforms because macOS's LabeledContent sets the value inline after the label, so a summary's values never lined up.
- FactLinkRow lays out as FactRow so linked and plain rows share one trailing column; the whole row is the button, so the target is not only the value's width.
- FactGroup stripes every other row from frames each fact form reports through a preference, so no caller counts rows: hand-listed, conditional, and ForEach rows stripe alike, and a non-fact view takes no stripe and does not shift the count. The first row is unstriped and a one-row group draws none. The group draws only a background, hides its rows from an enclosing group so the count restarts at each group, and uses a preference because ForEach(subviews:) needs macOS 15 / iOS 18.
- A stripe band spans the group's width plus the outset, so it also covers a technical row's copy control, and reaches half the row gap above and below its row so a striped row and its unstriped neighbor split each gap evenly.
- A disabled control is its own rule-bordered, faint-text shape, never the enabled look faded out, because opacity dims the border and the label together and leaves neither reliably legible. Weight means state (R6): fill is the recommended action, outline any other command, wax outline destructive, text the overflow.
- A tertiary button always hugs its label: a full-width control with no fill and no border reads as a row of dead space rather than as a button.
- FreesideActionButtonBody is a view so it can hold the hover state and read the keyboard focus that a ButtonStyle is not handed.
- A disabled tertiary draws no border: it is text-only when enabled, and gaining chrome as it loses function would mislead, so its faint label carries the state instead.
- Hover and press are one cut each on every tone with no fill of its own (R19); the filled primary keeps its fill, since it is already the heaviest thing in its region and neither wash is legible under its ground-2 label.
- The sheet header's ask is limited to two lines by default: an attachment sheet's ask is the agent's claim label, which the contract admits at any length, and the header never compresses vertically, so an unbounded ask would push the sheet body and its Done footer off-screen. A sheet that scrolls its header passes nil.
- The row's submit fills only while enabled, which each form sheet ties to its form being ready to send, and otherwise takes the disabled recipe. A consequential confirmation's submit is the wax outline and never fills. The row carries the Return and Escape bindings the system toolbar placements used to supply; a reader's footer (done) has the one secondary button and no Cancel.
- submitsOnReturn is false where Return must not take the submit: the task Stop confirmation never bound Return to its destructive control, and taking this row's shape does not change that.
- A nil cancel is a reader's single dismiss: no Cancel is drawn and Escape routes to submit, so both keys close the sheet.
- Escape reaches the dismiss through a hidden button that exists for its shortcut alone, because one SwiftUI button cannot carry both key equivalents (default and cancel).
- CapacityMeter is a Gauge under the custom CapacityGaugeStyle, never a ProgressView: ImageRenderer, which draws every screenshot, renders the built-in .linearCapacity style as the system's unsupported placeholder and draws a custom style's track, fill, and rim (planner's probe, 4 Nov 2026).
- MeterTrack is a plain view, not a Gauge or ProgressView, so ImageRenderer draws it; the caller supplies any accessibility.
- The caller formats CapacityBlock's resetLine, since the locale, time zone, and pinned clock are its environment's; nil draws no line. The block reads to VoiceOver as one element: name, value, reset.
- ComposerChip is a label, not a control: the New Task composer puts it inside the menu or button that opens it.
- RoleChip is a label, not a control: the New Task composer puts each chip inside the button that opens its role's picker. Its keyword draws at the ladder's keyword size, since nothing draws under the floor (R10).
- Screen titles take the serif only where the platform lets a navigationTitle be styled (the iOS navigation bar); the macOS window title stays system chrome.

### `FreesideCore/DevicesView.swift`

- onPairDevice opens the Pair a Device window; only the Mac, which mints codes for its own daemon, passes one.
- lastSeenAt is nil, and the line reads 'never', for a device that has made no authenticated request since the daemon began recording activity.
- The confirmation copy. Revoking this device also deletes its stored credential, so the copy says the app signs out and, as the re-pair confirmation does, that unresolved actions will not be retried.

### `FreesideCore/ExactInstant.swift`

- A row that shortens a recorded time and shows it nowhere else uses exactInstant, so the shortening loses nothing: the exact instant stays one gesture away (hover help on macOS, long-press Copy on iOS).
- pinnedNow is the instant FreesideFormat.shortTime compares years against, read beside locale and timeZone by views that format times; nil reads the clock and a screenshot pins all three.

### `FreesideCore/ExecutionHostsView.swift`

- executionHostNames maps host ids to names for runs, holds, and cards. Each window root sets it; elsewhere it is empty, so a host shows its id.
- Conditions are keyed by position in the list because two conditions this app does not know read as the same value.

### `FreesideCore/FindingPresentation.swift`

- A finding's title is the first sentence of the message's first paragraph when it is at most titleLimit characters, else the whole first paragraph; a message whose first line opens a Markdown block has no title, and an empty message has neither. The sentence split is a heuristic: an abbreviation such as "e.g." ends the title early, and the rest is drawn as the body.
- The title keeps its inline Markdown with links neutralized as the body's are, and falls back to raw text when it does not parse as one paragraph.
- A line opens a Markdown block with up to three leading spaces (CommonMark); four or more make an indented code line, which cannot interrupt a paragraph.

### `FreesideCore/FinishedRowView.swift`

- The Finished row's time marker reads the view's locale and time zone, as the task page's header does, so the two print the same string.

### `FreesideCore/FlowLayout.swift`

- WrappingHStack moves whole children to the next line instead of compressing them; a child wider than a whole line is measured at the line's width so a title in an accessibility size wraps instead of running past the edge.

### `FreesideCore/FreesideModelExport.swift`

- The app targets and views import FreesideCore alone; the models they read live in FreesideModel so they build on Linux.

### `FreesideCore/FreesideRootView.swift`

- FreesideRootView's `environment` defaults to `.prod`, which shows no window subtitle until a session selects a port other than 7331.
- The root enables text selection once so every surface inherits it and the operator can paste a diagnostic instead of retyping it; a view that opts out says why (app/README.md).
- On macOS the root hides the window toolbar background: the default titlebar renders a bright system material that reads as a hard white, square-cornered band, so hiding it lets each screen's ground rise into the titlebar. Applied above the phase switch so it also covers the pairing screen.
- When the app and daemon are incompatible the root shows one refusal screen in place of the inbox, but the modifiers below stay, so the heartbeat keeps reading /health and the inbox returns on its own once the two are compatible.
- The slot-waiters request handler runs with initial: true because on the Mac the request can open a closed main window, whose root is built with the request already set.
- The re-pair confirmation is dismissed when freshness leaves revoked: if a transient failure clears while the dialog is open, the banner's action goes away, and the destructive button must not delete a credential that just re-authenticated.
- Pair Again confirms first because deleting the credential cannot be undone; a 401 can be the wrong daemon answering, so the operator, not the app, decides.
- performRePair revalidates revocation at commit time against the same predicate that offered the action, because deleting the credential is irreversible and a freshness recovery may have raced an open dialog. A failed delete leaves the synced view in place and surfaces the failure, so the app never shows pairing over a credential it could not confirm removing.
- rePair() throws both when the credential definitely remains and when removal is indeterminate (the reload also failed), so the failure copy says removal could not be confirmed rather than asserting the device is still paired.
- Pending actions under the old pairing are counted as unresolved: the inbox and submission ledgers release an entry once its outcome is definitive, so remaining entries may already have committed on the daemon (a lost response), not confirmed unsent. A Stop keeps its entry with a non-nil receipt after the daemon accepts it and is excluded.
- Settings shows the ntfy subscription on the iPhone only: a notification's link opens the iPhone app and the Mac app registers no link scheme, so a topic shown there would invite a subscription whose notifications open nothing.
- The iPhone bottom bar's gear draws its badge by hand because the package targets iOS 17, before the toolbar's own `.badge`.
- On iOS the toolbar and sheets attach to the NavigationStack's root content, not the stack, so the bottom bar stays off the pushed detail; iOS drops a toolbar attached to the NavigationStack.
- The list's load ends when a pane covers it, and a launch pushes the pane before the list ever appears, so the Devices and Agents panes load their own rows with loadIfStale.
- The decision card over the System Health pane has no conclusion advance, because that would route to the next item and pop Settings under it; its Task link routes to the task page, which leaves Settings.
- When the session returns to needsPairing the Settings path leaves with the synced surface, but the route outlives it, so it is closed explicitly; left set, Settings would push again by itself once the operator pairs.
- The navigation stack keeps a destination's identity when a route replaces it in place, so the task page is given an explicit id: another task's page starts fresh, and so does an earlier card's layer that another Timeline open replaces.
- On the Mac the Back to Task row over an earlier card exists because the detail column has no stack to pop; the iPhone's back button pops the layer to the page under it, still mounted at its own place, so it draws no row.
- After a submit the model confirms the task is synced, but a failed post-submit refresh can still leave it absent from the cache, so routing falls back to the list so a successful submission never lands on a 'Not available' detail.
- SettingsModelCache is built once per coordinator so the list's summaries and the pane it pushes read the same state, and a new pairing starts afresh. It is a plain reference held in @State: filling it while the body draws changes nothing the view observes.
- On macOS 26 the Mac toolbar's Refresh leaves the shared glass for a glass circle of its own: alone in the toolbar the shared glass draws it as large as the sidebar toggle, and it is a secondary control (Cmd-R and the heartbeat refresh too). The window's accent tint would fill the glass and make it read as primary, so the tint is cleared and the glyph gets its own ink, which the glass style reads only from the label.

### `FreesideCore/FreesideSegmentedControl.swift`

- FreesideSegmentedControl replaces the system segmented Picker in the sidebar (devlog 2026-09-12-0945-chrome-under-design-language). The former Picker label is the control's accessibility name; VoiceOver reads each segment as a button with its count as the value and the selected trait. At xxxLarge and above the segments stack, the same threshold at which the inbox's scope bar stacks.
- The control is one focusable element: Tab lands on it, the arrow keys move the selection, and the focus ring sits on the selected segment.
- Each segment is one text run so the word and its count scale together a step at the sidebar's minimum width instead of truncating.
- Segment buttons are not focusable themselves: under Full Keyboard Access a button is focusable, and the control must be the single stop.
- Three segments with counts share a 280pt sidebar with the urgent chip, so the horizontal inset stays small.

### `FreesideCore/FreshnessBanner.swift`

- The freshness banner appears while the daemon is unreachable, its sync reads are failing, or the credential is rejected; the cached view stays readable and the banner never blocks the content it qualifies. Fresh and unvalidated states show nothing.
- The banner's TimelineView uses a periodic schedule anchored at lastUpdatedAt, whose entries at lastUpdatedAt + k x stalenessThreshold are the instants the staleness comparison can flip. An explicit single-entry schedule fails because SwiftUI dates the first render at the schedule's own entry, which pinned the banner on at mount.
- LastUpdatedLabel's timeline is periodic at 60 seconds anchored at lastUpdatedAt, so the N min ago count and the stale accent flip exactly on the minute; during healthy operation each heartbeat's update drives the re-render itself.

### `FreesideCore/HostDaemonStatus.swift`

- HostDaemonStatus reaches the shared list view through the environment so the view doesn't couple to DaemonMenuModel; it is nil on iPhone, on ephemeral Mac runs that supervise no LaunchAgent, and when connected to another deployment.

### `FreesideCore/InboxStoreAttachments.swift`

- The attachment loader decodes images with ImageIO, so it lives in this view-side extension while InboxStore builds on Linux; the store still owns the one loader by attaching it to the store object.
- The attachment loader is shared by every card: digests are content-addressed, so one memory-only table serves them all, and attachment bytes stay out of the disk cache (plan 5.14).

### `FreesideCore/InvocationTranscriptLink.swift`

- An ended writer invocation's Open Transcript link reads the invocation's transcript reference and prompt and fetches the bytes through the shared attachment loader, so the card's size and availability gates apply. A read with no transcript, one over the device's size cap, and a failed fetch each say so under the link and open nothing. A running writer's link opens the running sheet straight away, which becomes the finished or failed sheet once the transcript is kept.
- The running-transcript sheet has its own anchor because two sheets on one view present unreliably.

### `FreesideCore/KeychainCredentialStore.swift`

- KeychainCredentialStore keeps one generic-password item per service name, with the device id as account and a versioned encoding of the private grant as data, in the Data Protection Keychain readable after first unlock so background work can authenticate and subscribe. On macOS a valid legacy file-based item is copied and verified before removal; a legacy token-only payload fails loud and requires re-pairing because its one-time subscription cannot be reconstructed.
- save is delete-then-add because a new pairing is a new device identity, not an update of token bytes under an old account; on macOS legacy material is removed first so a legacy ACL failure cannot delete the usable authoritative item.
- Always set kSecUseDataProtectionKeychain explicitly: on macOS a query that omits it targets both keychains (SecItemCategorizeQuery), so a legacy delete also removed the Data Protection item; false scopes the legacy backend to the file-based Keychain, and other platforms ignore the key.

### `FreesideCore/LaunchAppearance.swift`

- LaunchInputs keeps the raw launch arguments so the struct builds without SwiftUI; LaunchAppearance reads the inputs that name SwiftUI values from them.

### `FreesideCore/NewTaskSheet.swift`

- NewTaskSheet keeps its draft in the coordinator's NewTaskDraftStore, so closing the sheet by any route keeps it. Submit takes the draft out while the request is in flight; a created task or a lost response (saved in Unconfirmed submissions) leaves it out, a daemon rejection puts it back with the reason shown, and Discard clears it. The composer asks for no name because the daemon's task namer names the task. Attachments the daemon's limits or name rules would refuse are refused before upload; on the Mac a folder outside the project's repository attaches as one chip, and one inside it adds its repository path to the text.
- The submission model is @State because the presenter builds it inside the .sheet content closure, which re-runs on every observed coordinator change; plain state would swap in a fresh model and discard lastCommand and the .lost state, so @State keeps the first model for the presentation's lifetime.
- A chosen agent that a newer catalog drops stays chosen and blocks Submit until changed; a role left out goes to the daemon.
- Picks in an open role picker stay in the picker until Done writes them to the draft.
- Dismissing the sheet cancels the in-flight submit and suppresses its navigation; the submission itself may still land server-side, which the idempotency key reconciles.
- The Mac text area caps at 60% of a 600pt sheet because a macOS sheet sizes to its content and has no height of its own to take a share of.
- On the Mac, Return reaches the text view, which submits, so nothing in the sheet may bind the default action; Escape cancels through a button that exists for its shortcut alone.
- A SwiftUI Text gives a trailing newline's empty line no height, so the hidden sizing copy of the draft appends a space after a trailing newline.
- The missing-agent notice draws whether or not the role chips show, so Submit is never blocked without a reason on screen.
- The file picker's .data type excludes folders and packages, so the Mac adds .folder to take folders; iPhone refuses a dropped or pasted folder by name.
- A daemon with no agent tree serves a catalog with no lineup revision, so there is nothing to choose; an open chip stays enabled so it can close.
- The unconfirmed sentence applies whether the response or an attachment's upload was lost; either way the request is saved for Retry.
- Submit settles the draft before checking for cancellation, so a sheet closed mid-submit still puts back a draft the daemon didn't take.

### `FreesideCore/NotificationsPane.swift`

- The daemon notifies a device only while its notifications switch is on, and only of items opened after it was turned on; every device starts off. Delivery is ntfy's and only an iPhone holds a subscription (its own credential), so the iPhone shows setup steps once its switch is on and the Mac says nothing listens there yet.

### `FreesideCore/PairDeviceView.swift`

- The Pair a Device window is a window rather than the menu-bar panel, which closes on any click outside it. It needs no device credential, mints a code when it appears, and drops it when it closes; the code lives only in PairDeviceModel's memory.

### `FreesideCore/PairingView.swift`

- ImageRenderer cannot draw an AppKit-backed text field off-screen, so screenshot renders pass rendersInteractiveControls false to draw each field as static text, with `now` fixing the clock the expiry row reads.
- The timeline schedule only triggers redraws and its entry date can lead the wall clock, which would expire the code early, so the expiry row reads Date() directly.

### `FreesideCore/ParkedTaskMoveView.swift`

- The daemon re-derives that the chosen agent still qualifies, so the move menu lists the hold's snapshot without judging it. The saved move and its refusal outlive the hold: the daemon clears the hold when it records the move, and an unanswered move's Retry is how the operator learns that.
- A device sends one move at a time, so a move waiting on another task names it: only that task's page offers its Retry, and only while the move is unanswered.

### `FreesideCore/PhoneNotificationSetup.swift`

- PhoneNotificationSetup: the ntfy iPhone app takes no link that would subscribe it, so the operator pastes the topic by hand. The topic is a secret (whoever holds it reads this phone's notifications) and nobody needs to read it, so it is copied and never drawn. A server other than ntfy's own has to be entered in the ntfy app too, so only then is it shown. The opened-link line is an observation, not proof: any app can open such a link, and so can a notification sent before the phone paired again.

### `FreesideCore/PlatformServices.swift`

- The Apple platform services the portable models take as parameters are supplied here as their defaults, so call sites compile unchanged.

### `FreesideCore/RolePickerView.swift`

- A pick only stages. RolePickerView reports through onConfirm, with the selection to write, and onCancel, and through nothing else, so nothing reaches a draft or the daemon until the operator confirms. Its rows keep the order they opened in while a sync changes the catalog.
- liveMode is a running task's live line for the role, read on every draw so the footer's Now and the confirm follow a line that changes while the picker is open; it is nil in New Task.
- The staged picker is absorbed against the live catalog at each draw: absorb also runs on a catalog change, which keeps a dropped part's slot across later syncs, and the draw-time call covers the draw before that change lands.
- The Binding setter is a closure rather than the method itself because Swift 6.3's IR generation crashes on the thunk that converts the isolated method to the binding's setter.
- The iPhone gets a sheet outright rather than a popover that adapts, since a wide iPhone in landscape would keep the popover. A dismissal (Escape, a click outside, a swipe down) only sets isPresented false; the picker's own confirm is the one thing that writes.
- The item-bound presentation keeps the item's value while the picker closes, so a picker whose content reads the value that opened it doesn't draw empty on its way out.

### `FreesideCore/RoutingPolicyView.swift`

- RoutingPolicyView.rendersInteractiveControls is false in the screenshot suite, which cannot draw a `Menu` or a sheet; each popup then draws its label alone.
- The editor sheet is open while a draft exists; closing it without Save drops the draft, and Save clears the draft itself so the setter's cancelEditing finds nothing to drop.
- The drain-first options are None followed by each pool the daemon would accept; a current account it would not accept stays listed so the selection and the save blocker that explains it stay visible.

### `FreesideCore/RunReviewSection.swift`

- availabilityMessage treats details the daemon has answered this session as current while freshness holds, so a routine refetch shows no notice; only a failed one does.
- The review section's clock sits around the rounds alone, so a tick redraws them without resetting the folds or the reviewer-output sheet held above it.
- The 'No review requested yet' line is not tied to the loaded state: answered details stay quiet through a refetch, and dropping the line while one is in flight moved everything under it on every sync round.
- CurrentRunReview draws the newest round and the one before it, one line each, and nothing older, which run history holds. It draws no availability notice and no retry, since the Timeline's notice says when history is saved, and nothing before a round exists.
- longRunningAfter (30 minutes) is a presentation number chosen in the client, not daemon policy: nothing the daemon sends bounds a round's duration, and passing it raises no alert and no Inbox item.
- priorSummary formats its round list in en_US whatever the device locale, because the app's copy is English: 'Rounds 3, 2, and 1', never 'Rounds 3, 2 und 1'.
- A Current Run review line links its reviewer output only for the round before the newest, and only when the daemon kept the output; with none it says nothing about it, which run history explains.

### `FreesideCore/RunTimeStripView.swift`

- The selected segment is held by its start time, which stays fixed while a live run's strip grows at its end.
- The kinds the legend names: each whose total shows as more than `0m`, judged on the text the legend draws, so a kind under half a minute is left out too. With none, `Other` stays, so the legend is never empty. The spoken summary still names every kind.

### `FreesideCore/RunTimelineView.swift`

- The run timeline's three body branches keep their order so cached content wins over a loading spinner between rounds; the request key changes on every canonical replacement so the view refetches while cached content stays on screen.
- The run page's review folds persist with the task's other folds, so a round opened here is open on the task timeline too; a screenshot leaves them view-local.
- An invocation's observed time is the daemon's last look, not the attempt's place in history, so it is labelled Observed and never used for ordering.
- attemptContext reads the timeline being rendered, not the coordinator's copy, so a screenshot's supplied timeline labels its own milestones.
- The daemon records milestones oldest first and review rounds in ascending round order, so the run history reverses record order rather than sorting by timestamp: the latest entry leads, equal timestamps stay tie-stable, and .current stays on the last-recorded milestone.
- Rail markers follow the task's event rail: a stage start is the run's submission and the start of a remediator a review round's findings named, and a failure is a failed work result or a blocked publication. One Findings Adjudicated row joins for each round whose findings started a remediation, just before the remediator's first milestone, or at the newest end while the remediator has none.
- The daemon runs a remediation in an implement stage, so a remediator invocation starts the Implementation stage.
- A writer's transcript opens once the writer has ended; a status from a newer daemon decodes as unknown and shows no link rather than a guess. A running writer's transcript also opens while the daemon observes it live and it is an attempt of an implementation stage (a remediation is one), the only invocations the daemon reads live. No link shows before the first observation. The one rule serves both the run page's Open Transcript and Current Run's Transcript chip.
- The daemon runs one writer at a time per run; should two qualify as live, the newer by attempt position wins, the order RunTimelineGrouping sorts by.
- The API Stage carries no field recording why a stage was added, so a repeated canonical stage name is labelled with its Pass in stage creation order rather than named remediation or operator feedback; the daemon's per-stage Attempt.number restarts at 1 for each stage.
- Invocation groups order by facts the daemon never rewrites: a stage attempt's position is its stage's index in run.stages paired with the attempt number, and its start is its invocation_started milestone (falling back to invocation_admitted); a review round's are its round and requested_at. Observation time stays out of the ordering, so a late re-observation updates only that row's freshness.

### `FreesideCore/RunningTranscriptSheet.swift`

- RunningTranscriptSheet reads the daemon's live answer about every three seconds from the offset it holds; any answer that isn't live drops the held records, and once the writer's transcript is kept the sheet becomes the finished or failed sheet. Operator messages show whatever each answer's availability, and a running cordoned writer's sheet offers a composer.
- An answer with no transcript isn't yet an error: a running writer may not be read yet, and an ended writer's kept transcript may not be recorded yet, because the run page can see the writer end before the daemon records it. The sheet says none was kept only after endedMissLimit misses.
- The kept transcript loads through the shared attachment loader so the card's size and availability gates apply, as the ended link does.

### `FreesideCore/SettingsList.swift`

- SettingsList is presented only on iOS but compiles on the Mac so the screenshot suite can render it.
- The device list loads from the Settings list, not the Devices pane, because the Devices row summarizes it; it loads on appear and again when the heartbeat observes a newer revision.

### `FreesideCore/SettingsPane.swift`

- The models SettingsSync holds are built once per coordinator by the window or root view, so the iPhone list's summaries and the pane it pushes read the same state.
- The Agents summary names the enrollments the policy orders, including agent names an older revision recorded, each once and in role order.
- The Daemon summary uses the same words as the freshness banner's keyword.
- SettingsPopupLabel is a label, not a control: a pane puts it inside its Menu, which ImageRenderer can't draw, so the screenshot goldens show the label. The value wraps past 280 points so a long one never takes the whole row.
- CappedWidth proposes at most maxWidth to its one subview and takes the subview's own size, so long text wraps at the cap while short text keeps its width; frame(maxWidth:) would take the whole cap whenever offered it.
- SettingsToggleStandIn is a drawn switch for the screenshot suite because ImageRenderer doesn't draw Toggle.
- SettingsPaneView is shared by the Mac window and the iPhone's pushed page. Its sync is nil before the device pairs; panes that read the daemon then say so, and General still works.
- Unpaired, the Mac still draws its supervised daemon pane with Start or Stop, as the menu-bar panel does; with no daemon to draw it says to pair, as the other panes do.

### `FreesideCore/SettingsWindow.swift`

- The Mac Settings window's selection is NavigationModel.settingsPane, so the sidebar's gear and a launch argument open the window on a given pane.
- The Settings window has no page of its own to show a task or a pool's slot waiters, so openTask and openSlotWaiters act on the main window, and pairDevice opens the Pair a Device window.
- The synced Settings window is keyed to the coordinator, so a new pairing builds its models afresh.
- The Settings scene sits outside FreesideRootView, so the main window root's defaults don't reach it: the launch appearance and text size are applied here too, and displayed text stays copyable.
- The Mac takes no notification link, so its DevicesModel holds no subscription; revoking this device signs out to pairing.
- The Settings scene sits outside FreesideRootView, so it takes the same compatibility refusal: its panes read devices, resend routing and usage commands, and open System Health cards, none of which may reach a daemon this app can't talk to. The window returns once a round finds the two compatible.

### `FreesideCore/SpecApprovalReaders.swift`

- A task document request names the bytes the daemon keeps under the digest in the blob store that GET /attachments/{digest} serves, and says which document they are.
- A specification document request carries a version only when a held approval names its digest.
- An agent-written specification is a claim, so it carries the (unverified) keyword and the dashed claim frame. An operator-typed prompt is not a claim and draws in the plain card, because no path makes agent-written text a task source (signet.TaskSubmissionInput is built only from a device's submit_task).
- The reader sheet takes the same explicit frame as the card's reader sheet because the reader's scroll view has no ideal size.
- The daemon accepts a specification only as Markdown, and a prompt is read through the same inert Markdown rendering.
- The bundled IBM Plex faces have no italic variant, so emphasis uses the system italic face to stay visible on both macOS and iOS.
- The hunk block's zero minimum width keeps it at the reader's width when a static render has no scroll view to hold a long line.
- A horizontal scroll view sizes its content to the widest line, so the block's own width is the minimum that carries a short line's wash to the border.
- Diff lines are drawn in chunks of 64 to bound the number of native text views even when line kinds alternate; each chunk keeps native width and height measurement.
- A diff line's text is exactly the line as the diff wrote it, so copying it stays exact; only its cut (color) varies.

### `FreesideCore/SpecificationMarkdown.swift`

- A table is one source fallback; other blocks key on their leaf identity because sibling list items share the outer list's identity.
- SourceRanges converts a run's source position to a source range in a copy padded with room past the end, because Foundation's own conversion traps on a position past the end of the text and shifts a lazy continuation line's columns by its container's prefix.

### `FreesideCore/StandingNotices.swift`

- Each standing notice carries its own inset because notices come and go independently and a container's padding would outlive them.
- StandingDetailColumn's content closure receives the top margin its first surface takes under a notice; nil keeps the pane's own margin.
- StandingDetailColumn keeps the selected content in one place in the view tree whether or not the column holds the notices, so collapsing the sidebar under an open card moves the notices to the window's slot without rebuilding the card; its periodic schedule holds the instants a notice can appear without any input changing.

### `FreesideCore/SystemHealthPane.swift`

- UnattendedGatePresentation reads the same bootstrap snapshot and freshness as UnattendedStoppedPresentation so the two never disagree, and reports a non-current snapshot as the last known state. It is the pane's one statement of admission and points at the finding rows below rather than restating them.
- The System Health pane lists findings about this daemon, which the Unified List leaves out: the admission gate, the open findings, and the closed ones behind a fold. A row opens the finding's card, where its actions stay; the pane offers none.
- The wax rule is a background so it takes the row's full height without moving its content, and only the rule clips to the group's corner; the group's border, drawn over the rows, covers the rest. Clipping the whole group would cut the rows' focus rings.
- SystemHealthCardSeat shows a finding's card in place of the pane's content under a back control, as the iPhone does with a push. It is not a sheet because a card's actions can take time and a sheet reads as modal.

### `FreesideCore/TaskLineChangeView.swift`

- The Change Agent menu only opens a role's picker, whose confirm sends one change_task_line; the daemon decides whether a role can change, so the client predicts nothing about whether a role runs.
- The task page, not the menu, presents the line-change picker, because the menu closes as an item is chosen.
- A device sends one task-line change at a time, so a change waiting on another task names that task; only that task's page offers its Retry.
- A menu cannot show a disabled item's help, so the blocked reason is drawn as a menu item of its own.
- The picker's confirm (TaskLineChangePicker.send) is the only place a task line change is sent.

### `FreesideCore/TaskNameLabel.swift`

- An agent-proposed name is followed by the Agent keyword so agent prose stays a labeled claim (plan section 9) wherever the name appears; the keyword is part of the same text run so a wrapped name carries its mark after its last word.

### `FreesideCore/TaskPageMemory.swift`

- TaskPageMemory holds the task page's place above the views that draw it, for a page that mounts again for the same task; it holds one entry, for the task the route holds, and none for a task the route has left. The mounted page keeps the reader's place itself; a route change replaces it, and on the Mac a run or earlier card opened from the page makes Back to Task mount a fresh page that returns here.
- openedCardLead names the card the last opening named when only the page leading it moves (an iPhone page left under an earlier card keeps its place); nil moves whichever page is mounted.

### `FreesideCore/TaskPageView.swift`

- TaskPageView is one page per task in every state: header, document row, leading card and other open items, then the body split by tense (Stop states and Current Run; then Elapsed, Timeline, Earlier Conversations). The body's history is as the daemon computes it (GET /tasks/{id}/timeline); every list keeps the daemon's newest-first order and nothing is reversed or sorted by timestamp. TaskPageHost gives the view its one scroll view.
- TimelineRequestKey includes the task revision, epoch, full-snapshot revision, and cache generation so every canonical replacement refetches while cached content stays on screen, including a bootstrap that dropped a read in flight without moving any revision.
- identifiersOpenAtLaunch is held apart from the persisted fold so a launch input does not write the operator's choice.
- The Stop confirmation, What Happened fold, line-change request, and document request are held in the page, not their views, because the lazy stack can drop views and their state while a card leaving shrinks the document; sheets are presented outside the lazy stack for the same reason.
- PlaceTracker holds the reader's place and jump targets' latest tops outside the view's observed state so scrolling does not redraw the page every frame.
- The page records nothing until the mount has returned to the place the memory held, so the position it mounts at does not overwrite the place it is returning to; a page that reappears from under a run keeps its own offset and restores once.
- While an operator's move waits for a change to lay out, the page records nothing and holds nothing, so the layout the change first draws is not taken for the reader's place.
- place.lead is the lead as onChange last reported it, which happens only after the layout of the update that changed it.
- Hold point tops are in the page's own coordinate space, which layout moves and scrolling never does; a point that stops drawing leaves, and the marker that last reported a point owns it.
- settledTops records each point's top once the layout pass that last moved the held point has reported every top, so a held point that goes hands its hold to the point above it with the top it had then.
- correctedPageTops lists where the page's top goes as each correction sent is applied. The scroll a correction makes keeps the held point, so arriving there picks none anew; picking during the layout that caused it would read tops the pass has not finished reporting.
- The Identifiers footer is where a card's reveal lands but is not a TaskPageAnchor: it is no section the page keeps a place by.
- The page body uses a plain stack, not a lazy one: a lazy stack would cost the page its body whenever a shrinking document leaves the offset past its end for a moment, and the tops it estimates meanwhile would move the reader (#1460). The document row scrolls with the header, so nothing draws over the content; the scroll view's space starts below its top content inset, so the row's top, held at zero once it scrolls away, is where the reader's place is read.
- The transcript sheet has its own always-present anchor because two sheets on one view present unreliably and the chip that opens it leaves when the writer ends.
- The page's coordinate space is named outside the column's margin, which a standing notice in the detail column changes, so a new margin moves the hold points as any other layout above the reader does.
- place.lead is seeded in onAppear, not from the restoring task, which starts later and would hold the view of the update that started it.
- Back to Task sits inside the Decisions jump target so a move to the card shows the way back too.
- Current Run sits outside the Timeline's block so the Timeline's place starts at Elapsed.
- The Identifiers footer sits outside the timeline so a seated card's identifiers, which have no other place on the page, stay reachable while the history loads or is unavailable.
- screenshotContent supplies fixture data directly because ImageRenderer never executes the loading task.
- A rail row arriving above moves each marker key to the next marker down; a marker that takes a new key is a new view, so the key reports from where it now draws.
- An operator's animated move holds nothing until it lands, so a refresh's correction meanwhile cannot stop it partway; where it lands is the new baseline, and corrections still on their way built on the place it left.
- moveAwaited also covers a card the operator chose that onChange has not started the move to: the host seats it in the update that changes the lead and its tops report during that layout, before onChange runs. Holding the reader there scrolled the page past the card and recorded Decisions before the move began (#3317).
- A lead change is the operator choosing a card unless it moves off a closed card: repairSelection moves the lead only off a card that closed and never seats one.
- Layout changes above the reader's held point scroll the page by the same distance so what the reader sees stays still; changes inside the viewport are below the held point and never scroll the page, nor does an operator's move, which takes a fresh baseline (#1460). A marker that leaves after another took its point leaves the newer report in place.
- A held point that goes, as a rail row does when its label changes in the refresh that adds a row above it, hands its hold on once the layout pass has reported every top.
- Reselecting the held point waits for the layout pass to end, so a scroll the pass caused, as a shrinking document clamps the offset, is not read against tops it has not reported yet; it picks the lowest point at or above the row's top, as TaskPageAnchor.reading does.
- A held point that went is followed by the nearest point above it that still draws, which moved as far as the reader's content.
- moveToOpenedCard runs when the operator opens a card by any route (one-line row, Decisions popup, timeline row link, header guidance, notification link), including the card that already leads or a lead moving off a card still open. The route seats a card it changes in a later transaction, so the move waits the same beat.
- revealIdentifiers opens the footer and moves to it when the leading card reveals its identifiers (Reveal in Identifiers, an inspection, or a launch input). The route seats a card in a later transaction, so the move waits the beat an opened card's does and wins over that move, which the same route starts.
- A quota-window park may offer agents on other pools; moving to one is the operator's choice, never a fallback. A saved move or its refusal stays after the hold clears so its Retry is never out of reach.
- When the card the guidance names is on the page the guidance draws no link; link styling promises navigation, so it is drawn only where tapping opens that item.
- The look-alike marker is not the eyebrow because CardEyebrow uppercases its text, so the id would no longer match the row's; it reads the list's rows, the same input the list's own marker reads, so the page marks exactly the tasks whose rows do.
- A document with somewhere to go is a Link (GitHub) or a link-trait button (reader); without one it is the same words in dim plain text with no outline, since an outline promises somewhere to go.
- The Transcript chip overhangs the Current Run keyword's line so the section is as tall with it as without; at accessibility sizes, where it cannot sit beside the keyword, it wraps under it. Only the keyword is the header, so the chip is a button of its own.
- The daemon never deletes task attachment bytes, so every task attachment reference is available. A folder's files fold under one row with its count and total size, so a large folder loads nothing until opened.
- TaskPageAnchor.reading takes each jump target's top measured from the document row's top, which holds at the scroll view's top once the row scrolls away; the lowest target at or above it is the one being read, and none is while the header is in view.
- A hold point's reports are signed by the marker that sends them, so a marker leaving after another took its point does not clear that point.
- reaches compares to within one point because a fractional move lands rounded to the display's pixels.
- The seated card's sticky recommended action is drawn in an overlay over room the scroll view leaves for it, as the card alone draws its own in a safe-area inset.
- scroll(by:) moves the offset with animation off. The next move can come before the scroll view reaches this one, and the scroll view can report the offset it had meanwhile, so a move builds on the offset last asked for until the scroll view reaches it.
- A move back to where the scroll view already is draws no change for it to report, so no asked offset is kept.
- Current timeline projections retain daemon ordering; older saved (cached) projections put only creation at task level, and their nested events are recovered newest-first without changing the current daemon projection.
- A cached timeline partition remains useful after a failed refresh, but neither its contents nor an empty array establish current, complete history. History the daemon has answered this session is current while freshness holds, so a routine refetch shows no notice; only a failed one does.
- A new campaign is a new stage position even when its first stage repeats the last one, so a revised specification gets its own start point.
- The rail's rows are newest first in the order events(_:) gives; nothing sorts, so same-instant events keep the daemon's order. The daemon records no stage starts, so they are read off events (devlog/2026-10-11-1140-task-stage-timeline.md): walking oldest to newest, a run's submission enters its role's stage, a review request enters Review, and a verification start, result, or publication milestone enters Verification; when that changes the task's stage, the event's own row is the start point. A run recording verification_started starts Verification at that instant; on an older run it carries the time of the first later event that moved the task there (devlog/2026-10-23-0856-verification-start-point.md). No other event moves the stage: an attempt's result can be recorded after its review was requested and must not read as a return to implementation. A writer's export reads as its work finishing and import passing, a verification result as its own row; neither counts as a pass of the attempt. A remediation returns to Implementation; the decision that sent findings there sits directly under the remediator's start. Campaign allocation, any other invocation's start, and a review round's own invocation result are machinery and leave the rail. A decision row links to its item by the id the event names, otherwise by a join the wire does not promise, so an unmatched row stays plain.
- A decision whose remediator has not started sits where its time falls among the events: the head of the rail at first, and under whatever happens after it, such as a stop that means the remediator never starts; one with no recorded time leads the rail.
- A run with no role has no stage to enter and leaves the one before it: what follows is not known to continue it.
- An external review re-entry opens the round its request later names, so the withdrawn ready card has its cause on the rail.
- A review round that names no item is matched to the adjudication or review dispute decided at the same recorded instant; the daemon copies that instant from the item (findingAdjudicationDecidedAt).
- linkedItemID: a verification and an external review name their item; a specification approval names none, so it joins to the decided approval on the run that specified it; a request for changes supersedes its item on the same run, so only the resolved one approved it.
- An external round's elapsed time is measured to max(now, latest recorded instant), so it never ends before what was recorded, whatever the device clock says.
- Current Run shows an external round while the run's newest round-opening event is an external review re-entry and no publication milestone of the run is newer; a review request for the re-entry's own round is that round's review, not a new round. The step is the newest unfinished one since the re-entry: Verifying (verification started without result), Reviewing (round pending or running), Remediating (remediator started without terminal), Publishing (verification passed with no publication milestone after it).
- Current Run's mono line is the harness, model, effort, and host of the run's latest execution admission for its own role (specifier for a specification run, implementer otherwise), then that role's pool, then the operating mode, skipping any fact not recorded; with no admission to read it falls back to the role's task line, agent and pool.
- The daemon serves campaigns newest first and each campaign's runs newest first, so flattened runs are newest first; a run listed twice keeps its first place.
- A timeline row's explanation fold keeps its state by the row's words and recorded instant, which name the event without the explanation's own words.
- The Pull Request document is the current run's (its completion, else the history's newest pr_opened). Its link comes from the first pr_reference with its number: the completion's, else that event's, else one on an item held under the task. With none it is plain text, never a link guessed from the issue's repository. Before the history loads, a part the history decides is left out rather than guessed.
- No resume time reaches the client, so a parked task's status line says what parked it and not until when. The run's agent and pool are Current Run's and are not repeated in the status line.
- A conversation belongs to the newest item that names it, and is left out when that item is open (its card draws it), when the leading item names it too, when the store does not hold it, or when it holds no message.
- The fetched timeline carries the task's current name at a newer revision than the bootstrap snapshot (a rename can land between the two), so it wins once loaded; the snapshot's name stands in while the timeline loads or is unavailable.
- A run is titled by its phase because a campaign's specification run and its first implementation run both carry attempt 1 (#1462); the specification needs no number since a campaign holds one, an implementation run adds its attempt, and a run with no role is titled by attempt or, missing that, its short id.
- The run card's accessibility label names the campaign when another run shares its title and role (attempt numbers restart per campaign), because the label stands in for the button's content and two controls must not read alike.
- runReference names another run by its role and attempt when it sits in this timeline, else by its short id; the role is kept because a campaign's specification run and first implementation run both carry attempt 1.
- The daemon emits one verification event per ready item, so a remediated run has more than one; they are deduplicated by Inbox item id in event order.
- A daemon run-scoped event (milestone, review, verification, PR) carries only a run id, so its campaign is recovered from the section holding the run rather than read off the event.
- A run's owner name in the Identifiers footer and copied text uses its role (as runLinkTitle names it) since a campaign's specification and first implementation run both carry attempt 1, and adds the campaign when attempts restart in another one, so no two owners read alike; a run with no role keeps its card title.
- The run the task stands on repeats the task's own status chip; every other run is history, faint, showing its synced outcome (marked superseded when the timeline says so) and no chip when neither is known. A specification run a successor superseded reads Handed Off. A run that never reached a final outcome (pending or unobserved) shows no chip once a successor or the task leaving its active lifecycle ended it, because the daemon leaves such runs unconcluded and In Progress would claim they still run.
- A run is finished by its served clock's end when present; from an older daemon, by the synced run's lifecycle when the client holds it; otherwise by the run chip's rule (a successor, or the task leaving its active lifecycle), since a task timeline run carries no lifecycle.
- A triage answer names the tier the triager chose; a failure or skip names what stood in for an answer, after the escalation it always causes, so the row never reads as the triager's choice. The task proceeds either way, so the row is an event, not a failure.
- The arrow is reserved for an agent that held the role and was replaced; an agent the router passed over never ran, and falling back is routine, so that row names it without a reason or warning. The operator stays implied, as on the other rows it causes. Each choice reads in the encoding its version recorded (lineLabel).

### `FreesideCore/TaskPromptEditor.swift`

- TaskPromptEditor.isFocused reports keyboard focus for a field that draws its own focus ring, because SwiftUI's focus state does not reach an AppKit view.
- The text height is reported asynchronously after the update, never during it, because SwiftUI warns on state changed while it draws.
- When a project switch restores an external draft the undo stack is cleared, since old undo ranges belong to the previous text and cannot be reused.
- The editor's submit closure reads the live draft and says whether it sent; the view keeps no copy of whether the draft can send, which would lag a keystroke behind SwiftUI's next update.
- reportContentHeight reports only when the laid-out height changes, so the sheet's frame cannot loop on it.
- Return or keypad Enter submits; Shift-Return falls through and inserts a line. Marked text stays native, since Return commits an input-method composition. While the draft cannot send, Return does nothing, as a disabled default button would.
- History recall goes through NSTextView's edit machinery (insertText) so Undo always addresses the matching text, even when recall replaces a much longer draft.
- An insertion point after a trailing newline belongs to the extra empty line, so it is not on the first or last line of the text for history browsing.
- PasteboardContents mirrors NSPasteboard's reads so a test can check the paste policy against an in-memory pasteboard: an NSPasteboard needs a window-server session, which the macOS verification room withholds.

### `FreesideCore/TaskRowView.swift`

- The row's keyword speaks the status; a single accessibility element after the row's lines speaks every other progress string, including the closing line when drawn.
- A row that draws no closing line still adds a 1pt clear element carrying the spoken progress strings, because an accessibility element needs a frame; negative padding keeps the row as tall as an inbox row.

### `FreesideCore/TaskStopView.swift`

- Synced cancellation always outranks a Stop receipt. Stop itself starts from TaskActionsMenu, so TaskStopView only states Stop states.
- A page's own menu items need no daemon, so TaskActionsMenu stays and is enabled while Stop is unavailable, in flight, or done.
- TaskActionsMenu hands the Stop confirmation and the Change Agent picker to bindings the page presents outside its lazy stack, which can drop the row the menu sits in.
- The menu is disabled, never hidden, while it would hold only an unavailable Stop; Change Agent keeps it enabled so its reason, an item in the menu, can be read.
- Stop is the task page's one consequential action, so it sits behind the Task Actions menu, never as a standing button. Only the offer folds away: every Stop state stays on the page.
- Opening the Stop recovery list never sends a saved request; each entry carries its own state and its own Retry.

### `FreesideCore/TaskSubmissionRecoverySheet.swift`

- The recovery sheet reviews immutable saved requests without composition fields. Presentation never sends; only a request's Retry button sends its original command.
- A request an older build saved may carry a name; the composer no longer asks for one, so the recovery item deliberately doesn't show it.

### `FreesideCore/TaskTimeStripView.swift`

- The between-runs line is thinner than any run's part so it reads as a gap by its shape in every contrast setting, not only by its shade.
- The legend repeats the strip's words, so the accessibility heading alone is read.
- A clear gap opens each later part of the time strip, wider than the hairline between a run's own segments; a part too thin to spare it keeps its fill. The stage strip and the bar cut by the same rule so their edges meet.
- The stage strip adds no color (the bar's colors keep meaning kind of time), a block too narrow for its name keeps its width and drops the name, and the strip is hidden from VoiceOver because each bar part already speaks its run's title.

### `FreesideCore/TechnicalDetails.swift`

- TechnicalDetailRow's copy control writes the exact, full value. rendersInteractiveControls is false only where a non-interactive copy of a card draws the row; every live surface and every screenshot of these sections shows the button, because a touch platform has no hover to reveal it.
- TechnicalDetailsSection is the one disclosure: collapsed by default, labeled Identifiers on every surface, holding a surface's exact identifiers, digests, and producer coordinates unchanged from the daemon, each with a copy control.

### `FreesideCore/TimelineRail.swift`

- TimelineRail serves the task's events, a run's milestones, and the task page's run card with one grammar. Rows touch, each carrying its own gap, so the connector runs through the gap unbroken.
- A stage start names its stage when the rail knows which; a run's rail marks the run's submission without naming the stage it enters, since only the task's events track where it stands.
- A row's context is a dim sub line that is never folded: on a run's rail the attempt the entry belongs to, and on the task's events the reason a triage got no answer.
- isNewest marks the rail's head. On the task's events a stage start merges into the event it is read from, so the newest entry can be a stage start.
- A nil onOpenItem (a run's page, a screenshot) draws every row as plain text, never as a link that goes nowhere.
- identifiesRows gives each row its holdKeys key as its view id so a scroll reader (the run page's time strip) can bring a row into view; it is off by default, which leaves row identity unchanged.
- holdKeys derives a key from a row's content plus, for rows alike in every field, which of them it is counted from the oldest. An index would move with every new row, since the rail runs newest first.
- A button's label can't be selected, so a folding row's context menu copies what the row draws (app/README.md, Copyable Text).
- The connector's two halves are drawn from the marker's edge out past the row, because the marker sits on the label's baseline and its place in the row is not known; the row's bounds end each half. Clipping hides the overflow without removing it from hit testing, so the connector takes no hits to avoid covering controls above and below the rail.

### `FreesideCore/UnattendedStoppedIndicator.swift`

- The daemon lists an operator stop first, so the stopped indicator names it whenever one is in force.
- Views that compare staleness use a periodic TimelineView on SyncCoordinator.stalenessThreshold, whose entries are the instants the comparison can flip.
- The open System Health finding count is nil until the inbox has loaded, so a zero never reads as nothing open, and counts open findings rather than unseen ones because no acknowledgement reaches the wire.

### `FreesideCore/UnavailableStateView.swift`

- The detailColumn seat holds the state over the place the detail pane's cards draw (at the card column's x, no wider than its cap); a pane no wider than the column and its margins centers it across its own width, as a phone does.
- The glyph is decoration and the lines read to VoiceOver as one element, as the system's unavailable view reads its label and description.

### `FreesideCore/UnifiedListView.swift`

- The unified list is a projection of what the client already holds; the unsent New Task draft sits above Needs You outside the projection and its selection. An empty Needs You draws nothing and a section with no rows draws no head. On the Mac, Working and Finished rest at the sidebar's foot while everything fits and follow Needs You down once it doesn't; on iPhone they follow Needs You in one scrolling list.
- Before the first sync bootstrap lands the list column draws a first-load state, which keeps it named and full-height so the Mac sidebar footer stays pinned at the bottom.
- cacheGeneration is the coordinator's cache generation, so a row's timeline read that a same-revision bootstrap dropped is reissued (TaskPageView.TimelineRequestKey).
- The list hides its navigation bar, so the inline title display mode set here is for the pages the list pushes, which inherit the mode.
- The operator's project filter beats a selection it hides, even a linked item's; a route does the opposite (revealSelection).
- The gap above Working and Finished is at least the sidebar's height, so while everything fits it takes the slack and holds them at the foot, and past that Needs You pushes them down. This is exact in one layout pass, where a spacer row in a List would be measured after the fact and jump for a frame.
- The list column's own focus effect is disabled, so a control inside it that draws no ring of its own re-enables the system's.
- Arrow key presses arrive flagged as function keys, so only a held modifier the operator chose makes the list decline them.
- On the Mac, list rows select on a tap rather than a Button, because a Button would merge the row's VoiceOver elements into one label; the container says which row is selected, as a list's cells do, and takes VoiceOver's activate. On iPhone rows are list rows that push what they open. A compact row loads no timeline because it draws no stage.
- A row's stage and round are the same ones the task detail header reads (TaskDisplay.currentStage), so the two agree; a row carries no attention items because Needs You already says what it asks.
- The screenshot content draws the list without List, because List's AppKit-backed control cannot be drawn off-screen by ImageRenderer.
- SidebarRowSurface makes selection add geometry (a 4pt accent bar and a dropped border) as well as color, so it reads the same with Differentiate Without Color; the unsent draft row uses a dashed border rather than color alone.
- Both sidebar lists draw SidebarRow and differ only in what they put in each slot; the layout, its stacking at large text sizes, and the surface belong to that one view, so the two lists cannot drift apart.
- Row text selection is disabled because the row's click and long press belong to the row: on the Mac a selectable title takes the click that selects a task row, and on iOS it takes the long press from the row's menu. Each row's menu offers Copy for its text instead (app/README.md, Copyable Text).
- The keyword is sized to its own height so a long one wraps at large text sizes instead of truncating. Its marks (Agent, +N) sit beside it where they fit and under it otherwise, so a long status wraps at its words; the effect follows the marks the same way. VoiceOver reads the effect right after the keyword and its marks.
- The unviewed dot is drawn at the row's top right so it neither indents the row nor costs the title width; its color is the accent for every item, never the item's posture (devlog 2026-11-09-0820). VoiceOver reads it as Unviewed after the type and any chips.

### `FreesideCore/WorkHoursView.swift`

- The Over Time tab only reads and links; it never acts on a task. Each day's bar is drawn to the scale of the period's largest day.
- The totals heading says in one sentence what the chart shows, so the chart itself is hidden from accessibility.
- A task the client holds opens its page; any other task shows its id and opens nothing.
- A task the client does not hold has no row surface, because the card and its hover would offer a press that opens nothing; an inset keeps its id under the names.
- dayName formats the calendar date in GMT at its noon so the reader's time zone cannot move it to another date, and adds the year only when it is not the reader's current year.

### `FreesideCore/WorkStatusView.swift`

- WorkStatusView has two tabs: Now counts tasks at each position under the project filter, each count a button that narrows the unified list; Over Time draws a period's hours by class. It reads and links and never acts on a task.
- screenshotContent omits the scroll view because ImageRenderer cannot draw one off-screen.
- HoursRequest is keyed on the period itself, not the steps back, so a redraw after midnight fetches the period that now ends today.
- WorkStatusRow is its own view so it reads the text size from the environment when screenshotContent draws the tab outside WorkStatusView's body. VoiceOver reads the label and count; the bar only repeats the count.
- NameTrackCountLayout gives every row the same width so every track starts and ends at the same x; the name takes half the row up to 190pt and wraps, the count takes its ideal width at the trailing edge, and a width rather than the platform sets the column. shift is how much further right the selected row's content starts; the name column narrows by as much.

### `FreesideCore/WorkflowPolicyView.swift`

- rendersInteractiveControls is false in the screenshot suite, which cannot draw a `Toggle` or `Menu`; each control then draws its stand-in.
- An off gate's title alone misstates what happens: the daemon still opens a follow-up filing's card while gates.follow_up_filing is off, because filing without one waits on the trust profile accepting the repository's audited issues workflows (daemon/internal/engine/follow_up_filing.go), and it approves an eligible comment by policy while gates.issue_comment is off (daemon/internal/engine/issue_comment_proposal.go). An on gate, the closure gate, and a cap do what the row says.

### `FreesideCore/WriterMessageComposer.swift`

- WriterMessageComposer takes plain values so a screenshot can draw it without a daemon; WriterMessageModel decides each one, including why it can't send or why the last send didn't take.
- TextEditor insets a line by 5pt on both platforms and UITextView adds 8pt above and below the text; editorPadding makes up the rest of the field's 12pt by 10pt, as the message composer's does.

## FreesideAPI

### `FreesideAPI/APIClientFactory.swift`

- The live transport uses an ephemeral URLSession with no URLCache because the daemon is sole authority and the app's disposable cache is the only sanctioned client cache (plan §5.14); the shared URLCache would write cacheable bodies, such as memory-only attachment bytes, to disk.
- APIClientFactory.live consults the token provider per request so one client spans pairing, and on macOS redirects a request to a Tailscale address assigned to this Mac to 127.0.0.1 at the same port so a host VPN cannot drop the app's path to a daemon on its own machine.
- SameHostLoopbackMiddleware stays outermost so it redirects the base URL before the bearer middleware and transport see it; the bearer credential still rides every request to the loopback twin, which serves the identical handler.

### `FreesideAPI/ActionOutcome.swift`

- What accepting an action does beyond recording the command itself, mirroring the signet boundary's actionOutcome table (daemon/internal/signet/service.go) for every action. Concluding actions flip the item's status in the accepting transaction; record-only actions leave the item untouched (viewing a PR and inspect_trust_failure navigate, acknowledge and mark_seen mean seen, run_doctor leaves a system_health item blocking); the unattended stop/resume transactions conclude the decided item and durably move the daemon's operating state (#319: stop also raises the resume-offering notice, resume resolves it); recover_review concludes its exact contradiction carrier and authorizes the daemon's append-only recovery transition; discuss appends to a conversation without concluding the item; pending actions are rejected until the unit that owns their transaction lands: convert_to_policy. The daemon has more outcome kinds than this enum has cases; the ActionOutcomeTests mapping says which collapse and why, and checks this table against daemon/internal/signet/testdata/action-outcomes.golden. No `default`, so a new Action member must declare its outcome here.
- An action this build doesn't know grants nothing: it is never offered to the daemon as presentable, and a card never submits it (DecisionModel.isSubmittable).

### `FreesideAPI/AttentionFixtures.swift`

- Attention fixtures are built in Swift from the generated schema types, so a schema change breaks them at compile time; requested_decision follows the plan section 4 per-type action table.
- approvedRecipeDigest is the one digest MockServer's default approved-recipe set contains, so every fixture's evidence passes the evidence gate.
- phase1ActionSets must match signet's allowedActionsByType policy; the retired blocked type keeps an empty entry for closed items stored before its retirement; open_pr is accepted only beside a pull request reference and declare_host_lost only on an item carrying host_loss_binding.
- phase1Actions is the hand-authored Swift analogue of Go's domain.AllActions.
- The review-guide fixtures (readyWithReviewGuide, readyWithTrimmedReviewGuide, readyWithOmittedReviewGuide) mirror the daemon's attention_item_ready_review_guide, _trimmed, and _omitted goldens; the default ready fixture keeps review_guide null.
- The recommended, follow-up filing, image policy adoption, and issue comment effect-proposal fixtures stay out of defaultInbox(), whose one-open-item-per-type list the inbox screenshots pin; tests and screenshot surfaces opt into them.
- effectProposalFacts returns nil for any non-effect_proposal item; the opaque subject handle and policy identity stay server-side, as for task_proposal.
- defaultAttachments serves the mock's digest-addressed reads: every log- evidence digest resolves to text and every img- claim digest to the fixture PNG; the closed blocked fixture's digests are never seeded, so that item exercises the missing-attachment placeholder.
- fixtureImagePNG is embedded as base64 so the platform-portable FreesideAPI target needs no bundle resources or image frameworks.
- defaultInboxItemIDs is the canonical value list for the -FreesideSelect launch argument; the Running section of app/README.md mirrors it and must be kept in sync.
- fixture(type:) sets artifact_digests to the sorted, deduplicated union of evidence and claim digests, as the daemon derives it; the retired blocked type's fixture is superseded, the only state the daemon still stores one in.
- A task_proposal or effect_proposal item carries no agent claims and its single artifact digest equals the proposal digest, which the daemon's GetTaskProposalFacts and GetEffectProposalFacts require.
- claimMetadata gives a text claim a media type that agrees with its inline text, since the daemon rejects a mismatch; the stored availability is arbitrary because the mock recomputes it from its byte store on every read.
- agentQuestionClaimLabel must match the daemon's domain.AgentQuestionClaimLabel.
- The spec_approval fixture's summary claim text and its reason are the same sentence because the daemon's acceptSpecification writes both from the agent's summary.

### `FreesideAPI/BearerAuthMiddleware.swift`

- BearerAuthMiddleware injects the paired-device bearer credential (plan §5.14). The token provider is consulted per request, so one client spans pairing: it sends no Authorization header while the provider has nothing, which the unauthenticated pairing exchange needs, and carries the credential on every request after pairing mints it. The middleware holds no token itself; custody stays with the provider's backing store (Keychain in the apps).

### `FreesideAPI/CommandResultTrust.swift`

- CommandResultTrust accepts a returned command result only when it is the exact durable record for the submitted command; generated decoding checks field types but not the OpenAPI revision minimum or request correlation.

### `FreesideAPI/ConversationContractValidation.swift`

- ConversationContractValidation re-runs the daemon's conversation invariants at client trust boundaries; OpenAPI decoding proves field types and closed enums but not scalar constraints or relationships between decoded fields.

### `FreesideAPI/DeviceFixtures.swift`

- The permissive mock lists seeded devices because the mock app's session identity (currentDeviceID) never pairs; three rows cover every Devices screen state: current device with notifications off, another active device with them on, and a revoked device never seen.
- The contract requires revoked_at on an active device as an explicit null; an empty OpenAPIValueContainer encodes as JSON null.

### `FreesideAPI/ExecutionHostFixtures.swift`

- ExecutionHostFixtures model a daemon that places work on several execution hosts (plan 5.7); they stay out of the default fixtures because the default daemon has only its own host and its screens name no host.

### `FreesideAPI/MockContractValidation.swift`

- MockContractValidation is the pure, state-free mirror of the daemon's contract validation over the generated wire shapes (domain.AttentionItem.Validate, TimingSummary.Validate, AttentionDelivery.Validate, signet's per-type action policy, and the command structure checks); each function is an input-to-verdict predicate and nothing reads actor state.
- Inline claim text is barred from the high-sensitivity tier because CachedState persists item metadata to disk; memory-only prose travels the referenced attachment path (plan section 5.14).
- carriesUnknownMember exists because generated enums decode an undeclared value as unknown, while the daemon refuses any value it does not register and no request enum gives unknown a meaning.
- The operator task name bound counts unicodeScalars, not String.count, because Swift counts grapheme clusters while the daemon counts runes; the mock has no secret scanner, so a secret-shaped name is refused only by the daemon.
- snapshotBreach takes the approved-recipe set as a parameter so seed-time derivation, which runs before approvedRecipes is stored, uses the same gate the serve paths run; the read path re-runs the evidence gate against current approved recipes, never trusting the row's publish_eligible bit.
- capabilityManifestDigest must keep the field order exact because the digest addresses those encoded bytes, not an unordered JSON object.
- goJSONString escapes per Unicode scalar, not per Character: a character-wise replace would leave a raw less-than sign that a combining mark follows, where Go escapes it.
- wireDate rounds down to whole seconds because the generated runtime's RFC 3339 decoder and the mock's .iso8601 encoder use whole seconds; timing derived from these instants always agrees with what the client decodes.
- durationNanoseconds saturates at the int64 range like Go's time.Time.Sub, so long but valid RFC 3339 fixture dates stay servable.

### `FreesideAPI/MockServer.swift`

- MockServer implements the contract's semantics over in-memory tables rather than replaying canned bodies: command_id idempotency, stale-submission rejection with the current snapshot, the sync epoch/revision cursor, and device pairing, revocation, and bearer authentication (plan 5.14 sync tests).
- ForcedStatus thrown from a beforeRespond hook makes the mock answer with that HTTP status and an error-shaped body, modeling a reachable daemon whose read failed; a non-2xx code surfaces as that status (undocumented when the operation does not declare it) and a 2xx code pairs success with the error body so the schema decode throws, a stand-in for an incompatible 200 body. An arbitrary thrown error instead propagates as a transport outage.
- NormalizedCommand is the body the daemon persists and replays against: payload and device fields only, with the digest set canonicalized; expected_entity_version and expected_bindings are acceptance-time inputs never recorded, so a retry with refreshed expectations still converges.

### `FreesideAPI/MockServerTransport.swift`

- MockServerTransport authorizes every operation except pairDevice, previewPairing, and getHealth before any handler runs, failing closed as the daemon does (plan section 5.2).
- The mock answers daemon rejections as authoritative HTTP statuses, so the generated client surfaces each as its status, distinguishable from a lost response; request-error refusals (reused command id, action not offered, unsupported action, surface mismatch, operator setting unavailable) are 400, never 422 or 500.
- Swift's synthesized Encodable omits nil optionals even where OpenAPI declares them required and nullable, so requiredNullableMembersPresent patches the affected mock responses to keep their raw JSON on the production wire contract.

### `FreesideAPI/MockTaskAttachments.swift`

- TaskAttachmentLimits mirrors the daemon's task-attachment rules (domain task_attachment.go, owner decision 2026-11-04); the New Task composer reuses the public members only to avoid a wasted upload, and the daemon stays the enforcer of every rule.
- validName works on UTF-8 bytes, as the daemon does, because a Swift Character can join a slash to a combining mark and hide the separator; control characters follow Go's unicode.IsControl (category Cc).

### `FreesideAPI/MockWorkHours.swift`

- MockWorkHours serves the fixture days a test sets per project and a zero day for a date with none, as the daemon does; its request checks and messages are the daemon's (parseWorkHoursRequest in daemon/internal/signet).
- Foundation accepts offsets such as GMT+0500 that the daemon's Go zone database refuses, renames UTC to GMT, and returns nil for Local (the daemon host's zone), so the mock checks the identifier round-trips and rejects GMT+ and GMT- prefixes.
- Foundation's start of day matches the daemon's: local midnight, or the clock change where one skips it.

### `FreesideAPI/QuestionAnswers.swift`

- QuestionAnswer's helpers mirror the daemon's question_answers rules (daemon/internal/domain/question_answer.go), shared by the mock server, the client's result-trust check, and the card, so all three render and refuse an answer exactly as the daemon does.
- The durable message the daemon renders from the answers and the note (domain.RenderQuestionAnswers), or nil where it refuses them: a malformed set, a note over `maxNoteBytes`, or a decision answered in a blank note. One `Decision N: <label>` line per answer in decision order, then a blank line and the note when there is one.

### `FreesideAPI/RFC3339DateTranscoder.swift`

- RFC3339DateTranscoder decodes any RFC 3339 date-time because the runtime's stock transcoders each accept one shape (.iso8601 rejects fractional seconds, the fractional variant requires them) while the daemon emits sub-second timestamps and the mock whole seconds; encoding stays canonical whole-second UTC so request bodies are deterministic.

### `FreesideAPI/RunFixtures.swift`

- Fixtures for focused screens (refreshed history, time strip, task strip, specification history) stay out of RunFixtures.defaultRuns() and defaultTimelines() so the runs-list screenshot digests do not churn.

### `FreesideAPI/RunWorkSpan.swift`

- RunWorkSpan defines which milestones open and end a run's working spans, as the daemon's domain.RunClocksOf does (devlog/2026-11-16-1845-run-clock-definition.md, extended for verification by #3446); the run time strip and the mock's clocks both read it. Milestones come in daemon record order (ORDER BY id), which pairs each start with its own later ending.

### `FreesideAPI/SameHostLoopbackMiddleware.swift`

- A daemon bound to a Tailscale address also serves the same API on 127.0.0.1 at the same port, and a host VPN (Mullvad) can drop this Mac's traffic to its own Tailscale address, so the app dials loopback when the paired address is local; the paired URL stays the app's identity (Keychain item, cache, deployment key) because only the destination changes. macOS only: the phone is never on the daemon's host and FreesideAPI also builds on Linux.

### `FreesideAPI/SettingsFixtures.swift`

- Instance section names follow the daemon's domain.AllInstanceSettingsSections order.
- Project section names follow the daemon's domain.AllProjectSettingsSections order.

### `FreesideAPI/TaskFixtures.swift`

- confirmedStopped is a synthetic daemon acknowledgement: MockServer's stop acceptance stays pending, so tests must supply this confirmed history explicitly.
- timeline(for:) takes the task's task_line_set events from the caller because the wire Task holds only each role's newest line.
- artifactSourced tasks are rejected by the mock unless its attachments hold bytes under the digest, as the daemon's blob store holds every submitted source.

### `FreesideAPI/UnknownTolerantEnum.swift`

- UnknownTolerantEnum makes a generated response enum decode an undeclared string as `unknown` (api/README.md, Response Tolerance), because the generated decoding throws; conformances are generated into TolerantEnums.swift by app/scripts/write-tolerant-enums.sh. `unknown` never grants anything: wherever a value enables a control, marks something verified, or hides a warning, `unknown` takes the most cautious branch, and the app never sends it back.

### `FreesideAPI/UsageFixtures.swift`

- UsageFixtures mirrors the cases the daemon's bootstrap golden pins (daemon/internal/signet/golden_internal_test.go): a pool with readings, a pool whose collector cannot read usage, a pool with no record, and a catalog whose lineup selects those pools' enrollments.

### `FreesideAPI/WorkflowPolicyFixtures.swift`

- The mock daemon's workflow policy layers render a pane projection: each key resolves the project's value over the general value over the built-in default, as the daemon's bootstrap (signet renderWorkflowPolicy) does.

## App Targets and the Package Manifest

### `Apps/iOS/FreesideIOSApp.swift`

- A notification tap link can fire on a cold start while the inbox is still loading; the route it sets waits in the navigation model until the list arrives.

### `Apps/macOS/FreesideMacApp.swift`

- The Pair a Device window is declared in every tier because a scene builder can't bind an optional; without a supervised daemon nothing opens it.
- The Pair a Device window disables state restoration so it is not reopened at launch and does not mint a code nobody asked for.
- Only the panel row and the Devices button open the Pair a Device window, and both exist only with a supervised daemon, so its Window-menu item is removed; it would open an empty window in an ephemeral app.
- An ephemeral app has no LaunchAgent of its own and every supervised one belongs to an installed app, so it builds no daemon menu model and the menu says so rather than claiming a stopped daemon; this check runs before the mock check, so ephemeral mock and pairing-demo launches take it too.
- Mock launches must not mutate the installed LaunchAgent, so they use the demo menu model, which keeps the menu inert without touching SMAppService.
- MainWindow records the main window because each screen's .navigationTitle renames it, so a title lookup can't find it (a task page's window isn't titled Freeside).
- showSystemHealth activates the app before opening Settings: from the menu bar panel the app is not active, so Settings would otherwise open behind the frontmost app.
- The status dot's gap is a real cutout (clear compositing), not a painted ring, because the menu bar behind the icon is translucent and the brass stopped dot would vanish against the yellow without the gap.

### `Package.swift`

- FreesideAPI depends on swift-crypto (CryptoKit's portable twin) for the text-claim digest check on Linux, where FreesideAPI's tests run in CI.
- FreesideModel is the Linux-clean half of the app (session, stores, sync, models, presentation data) with no Apple UI framework, so it builds and tests on Linux beside FreesideAPI; FreesideCore keeps the views and platform glue and re-exports it.
- FreesideModel depends on OpenAPIRuntime directly because the sync coordinator inspects its ClientError to tell a decode failure (the daemon answered) from a transport outage (it did not).
- The digest resources are processed, not copied: .copy keeps the folder and the two build systems then disagree on whether it is the bundle's own resource directory, while processing places the digest files at the resource root under both.
- FreesideConvergenceTests is the §5.14 real-daemon convergence pass: every suite is env-gated on a running freeside-signet-dev harness and skips otherwise, so plain swift test never needs a daemon; run it through scripts/run-convergence.sh at the repository root.
- swift-openapi-generator stays pinned for the manual command plugin that generate-api-client.sh uses.
