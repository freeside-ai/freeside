// Package engine owns the durable workflow state machine. It composes the
// store, signet, and StageDriver boundaries; none of those packages needs to
// know the workflow that uses it.
//
// The Phase 1A walking skeleton is deliberately concrete: a fake run creates
// an approval item, an accepted approval opens a conversation-feedback item,
// and a fake invocation records one attempt before it starts, then completes
// the conversation from that durable recovery index. Reconcile derives every
// step from durable state, so retry and restart use the same path as first
// execution.
//
// Layout, by concept:
//
//   - engine.go       Engine, its options, and the Reconcile and Run loops
//   - off_pass.go     the network calls a pass starts and does not wait for,
//     and what they hand the next pass (#3215)
//   - fake_workflow.go the 1A.0 walking skeleton
//   - invocation.go   dispatch of committed outbox requests into durable
//     invocations
//   - hold_classification.go the one table that classifies a dispatch error
//     as a hold or refusal, with its reason and admission check
//   - durable_transition.go the production crash-matrix registry
//   - observation.go, workflow_observation.go
//     paced observation writes, run-hold details and recording, and closed
//     runs' publication observation
//   - admission.go, agent_admission.go
//     the per-stage admission environment and runner capability floor, and
//     the agent admission refusal
//   - project_authority.go what a task's project's current settings grant
//     it, which the admission, publication, and hand-back gates read per
//     task (#3209)
//   - project_readiness_gate.go the gate that refuses new work for a project
//     that is not ready, applied where submissions and re-entries write it
//     (#3205)
//   - review_admission.go review roles and the snapshot a review is admitted
//     under
//   - host_verification_admission.go the gate that admits a run's
//     verification job onto the credential-free macOS executor (§5.7)
//   - host_verification_slots.go the notice on a run whose macOS executor
//     has every slot quarantined, and its retirement
//   - lost_host.go    the dispatch of attempts recorded on a host the operator
//     declared lost, which the driver ends without a launch (#2167)
//   - cordoned_check_admission.go the port that runs a verification's
//     commands as cordoned check launches on the daemon's host or a named
//     one, and the admission that holds their place in its cordoned count
//     (#3627, #3863)
//   - uncordoned_check_admission.go the host an uncordoned candidate's checks
//     are admitted on, and the notice when its settings are off (#3628)
//   - candidate_writers.go which room verifies a candidate's commands,
//     chosen from the runs that wrote it (#3627)
//   - cordoned_check_room.go the room that runs each command as a check,
//     and the release that frees a place only on a proven end (#3627)
//   - router.go, routing_policy.go, task_line_change.go
//     agent routing, routing policy revisions, and an operator's task line
//     change (§5.4)
//   - workflow_policy.go the Workflow pane's setter and the layers a new
//     task resolves (§3.2)
//   - specifier_triage.go the triager's one call per task, before the
//     specifier's first admission, and the line an escalation writes (§5.13)
//   - machine_capacity.go launch bounds under the instance's memory budget
//   - daemon_memory.go, daemon_memory_held.go
//     the daemon's own work's reservations, which wait ahead of task launches
//     and release only on proof (#3206), and the daemon_memory_held alert for
//     kept reservations (#3227)
//   - quota_park.go   the refused window's hold on a parked attempt
//   - readmission.go  the fresh admission of a never-started attempt after
//     the backend configuration changed, and the answer to a refused replay
//     of a started one (#3433, #3893)
//   - uncordoned_admission.go the host an uncordoned writer is admitted on,
//     and the hold when no host can take it (#3629)
//   - daemon_rerun.go the next attempt of a root implementation invocation
//     the daemon's own restart, shutdown, or forced drain ended (#3105)
//   - update_drain.go, running_work.go
//     the update drain's request, cancel, lift, and force, and the count of
//     in-process work a restart would cut short
//   - capability_manifest.go, capability_retry.go
//     the capability choices a failed writer card offers and their retries
//   - alternate_agent.go, alternate_agent_retry.go
//     the other agents a provider failure card offers, and the operator's
//     retry or parked-task move that runs one (§5.4)
//   - held_work_notice.go the advisory notice for a long refusal hold
//   - vendor_instruction.go, review_instruction.go
//     snapshots of the operator-host instruction files a writer or review
//     admits
//   - task_submission.go, submission.go
//     client task submission and its declared-path boundary
//   - source_issue.go the managed-repository issue a submitted task's text
//     names, which submission records and triage reads
//   - proposal_admission.go admitting one proposal occurrence and its task
//   - task_namer.go, display_names.go
//     task names and the display names cards carry
//   - task_execution.go, task_cancellation.go
//     task-fenced invocation resume and recovery, and task cancellation
//   - task_completion.go, task_abandonment.go, closure_settlement.go,
//     task_stop_items.go
//     retiring a task's items on completion, closure, settled closure, or
//     confirmed Stop
//   - attention_discussion.go conversation intents on attention items
//   - specification.go, specification_discussion.go, specification_retry.go
//     the specification workflow, its discussion, and its retry
//   - specification_plan.go recognizing a bound issue's current plan comment
//   - specification_previous_answer.go the owner's earlier answers a re-asked
//     specification question carries
//   - production_workflow.go the production lane's dispatch intents
//   - production_attempt.go a deliberate new implementation attempt
//   - production_question.go a blocked implementation's agent question
//   - production_scope_conflict.go parking a candidate whose work exceeds its paths
//   - execution_failure.go the facts and claims a failed invocation's card carries
//   - failure_retry.go the accepted Retry on a failure card, started as one
//     command-bound specification iteration or implementation attempt
//   - usage.go, claude_usage.go
//     usage observations, the card's spend figure, and the Claude usage sink
//   - summary_claims.go the renderable summary claim of an invocation
//   - commit_message.go the daemon-authored fallback commit message
//   - diff_stats.go   diff stats from a stored patch
//   - review_guide.go the ready item's review guide, resolved from the
//     producing agent's claim at the verified head and base
//   - production_review_gate.go whether a reviewed candidate may reach
//     publication
//   - review_workspace_staging.go the ownership record that lets a review
//     invocation reclaim the staging directories a crash left behind
//   - shadow_review.go the observation-only shadow review arm
//   - remediation.go  remediation dispatch and its review outcome
//   - review_round_metrics.go, review_yield.go
//     per-round diff metrics and the yield history derived from them (§7)
//   - review_diminishing.go, drift_audit.go
//     the diminishing-returns park and the round's drift audit (§7)
//   - review_dispute.go, per_finding_acceptance.go
//     review dispute decisions and per-finding routes awaiting a person
//   - finding_adjudication.go, finding_adjudication_inference.go,
//     adjudication_park_cause.go
//     the adjudication seam, its production adapter, and the park causes it
//     reports
//   - follow_up_filing.go follow-up issue filings from an adjudication
//   - follow_up_duplicate_search.go the open-issue duplicate search a filing
//     waits on
//   - follow_up_filing_author.go the model draft a filing renders in the
//     work-unit form's shape
//   - issue_comment_proposal.go the comment a duplicate proposes in place of
//     a filing
//   - external_finding_quote.go, external_review_cycle.go, external_review_reentry.go
//     admitted external findings as model input, and the re-entry cycle they
//     start
//   - hand_back_reentry.go the hand-back cycle a lander's comment starts on
//     the head it pushed
//   - hand_back_wait.go why a handed-back head waits for an admitted
//     comment, read for the reconciler's notice
//   - check_failure_reentry.go the cycle a failed required check starts on
//     Freeside's own published head
//   - operator_feedback.go, operator_feedback_retry.go
//     operator feedback invocations and their retries
//   - production_publication.go the production publication workflow: the
//     reconcile loop, the binding re-gate, readiness, completion, and PR
//     bindings
//   - production_publication_runs.go the lane's per-run goroutines: which
//     runs are busy, and no start after shutdown
//   - production_publication_task.go publication task keys and the restart
//     reconstruction of a stored task row
//   - production_publication_progress.go how far a forward-route task got
//     before this pass, read from its checkpoint, ready item, and intent
//   - production_publication_completion.go authenticating a publication's
//     terminal and ready records
//   - production_export_record.go committing the trusted export and the
//     task that replays it
//   - production_publication_outcome.go recovering and authorizing a
//     committed publication outcome
//   - production_verification.go running verification under an approved
//     recipe and checkpointing its verdict
//   - verification_memory_held.go the end-of-task proof of a held
//     verification reservation, its alert, and the operator's release
//   - production_remediation_source.go authenticating a remediation's source
//     tree
//   - production_publication_holds.go a publication task's run holds and
//     retry pacing
//   - publication_core.go the git publication transport, the publication
//     lock, and candidate identity
//   - publication_authoring.go, publication_render_v2.go, publication_metadata.go,
//     publication_source_issue.go
//     authored publication prose, its screening, public metadata, and the
//     source-issue text
//   - publication_closure.go, publication_closure_wait.go
//     the source-issue closure gate and the wait for a published task's closure
//   - publication_watch.go the published PR's checks and review watches
//   - publish_block_facts.go the facts a publish-block card carries
//   - publication_continuation.go, publication_successor.go
//     publication re-evaluation and successor candidates
//   - production_handoff.go the handoff check: sealing the target's tip,
//     verifying the head's merge into a moved tip, and retiring queued
//     pre-publication re-entries
//   - production_reentry.go, production_reentry_rebase.go, readiness_reentry.go
//     re-earning readiness against a new base: cycles, rebase proofs, and
//     ready-item re-entry
//   - verification_report.go reading the verifier's immutable report bytes
//   - image_selection.go, image_upkeep.go, image_upkeep_adoption.go, image_repair_task.go
//     project image selection, upkeep at the tip, policy adoption cards, and
//     repair runs (§5.7)
//   - agent_base_upkeep.go keeping the Claude agent base current at the
//     tip, inside the image upkeep pass (§5.7)
//   - production_rebuild.go, project_image_build_gate.go
//     candidate image rebuilds and the project-image build gate
//   - build_cache_choice.go which stored build cache a verification starts from
//   - build_cache_upkeep.go building a cache from a served default-branch tip
//   - backup_payloads.go the outbox blob extractors the backup checkpoint reads
//
// See docs/plan.md §5.3 (execution), §5.12 (workflow definition), §5.14
// (conversations and effectively-once acceptance), and §11 (the 1A.0 exit).
//
// # Forge Facts
//
// GitHub-Flavored Markdown treats a trailing run of # in an ATX heading as a
// closing sequence, not heading text.
//
// # Loops and Passes
//
// Reconcile never waits on a network call. The production publication lane
// runs on its own loop because one of its tasks can block for minutes at a
// clone, a container, or GitHub, and task cancellation runs on its own loop
// so a provider call or a slow publication never delays finding a committed
// task fence. Reconcile sweeps held-work notices and stopped-task items after
// dispatch and the collectors, so the sweeps see the pass's own writes.
//
// The daemon closes the dispatch hold once startup model discovery settles,
// so a discovery probe never runs beside a task's first launch. The
// unattended health refresh before dispatch only keeps a repaired blocker
// from waiting for the doctor's cadence; the admitting transaction stays the
// race-free authority.
//
// The fake workflow lane skips an invocation another workflow owns without
// consuming its outbox row; malformed state for its own run stays a loud
// error. A malformed or foreign conversation intent stays pending and logged
// and never stops the other intents in a pass. An off-pass discussion worker
// reloads its intent and skips the model call when a reply already exists,
// so one reply never costs two calls.
//
// Stage-driver seed and export boundaries and attention-item resolution keep
// crash registries of their own, in their own test suites, beside
// AllDurableTransitions.
//
// The off-pass caches (research fetches and start checks) live in memory
// only, so a restart forgets them and the next pass runs them again. The pass
// that takes a research result re-checks the state the fetch was made
// against before it writes. A start check is keyed by the admission it
// checked, so a superseded admission's answer never serves its replacement,
// and a passed check grants nothing: Start checks again. Each cache holds its
// lock across the lookup and the start, so a finished run never starts again,
// and a run whose context ended keeps no result.
//
// # Retries and Re-runs
//
// A daemon re-run is safe because the stage driver records a loss only after
// ward proves every runtime object absent and releases the auth-store lease,
// so no second writer starts beside a live first one. Cancellations never
// count toward the re-run limit, or routine updates would exhaust it and
// raise cards for healthy work. A remediation round or operator-feedback
// invocation never re-runs: a fresh attempt starts from the run's base and
// would discard the reviewed work.
//
// A capability retry inherits the failed run's policy keys, so a choice its
// admission would refuse could only allocate a run that holds forever; the
// card never offers one.
//
// # Records and Evidence
//
// The daemon and the real-run verifier share one backup payload registry,
// because a verifier missing a kind the daemon writes reads the checkpoint
// as unhealthy.
//
// A Claude usage capture reaches the sink at terminal collection or, for an
// unattended production export that is never collected, when the export is
// recorded. Reporting runs outside any store transaction because the sink
// reads the store.
//
// Closure-card settlement keys on the recorded pull request and issue facts,
// not on task completion, so it reaches a unit whose completion is
// foreclosed. The sweep settles every candidate in one read and writes only
// for a settled unit; a unit whose records fail their gates is logged and
// the sweep goes on.
//
// A daemon-memory alert row that fails to decode counts as an existing
// alert, so repeated keeps never pile up items.
//
// The drift-audit failure fact stores a coarse reason only, because an
// inference error can quote model output. A canceled audit call returns the
// context error and records no failure, so the round keeps its one call. A
// store refusal of a returned audit is a contradiction between stored rows,
// not a failed audit, and propagates. The audit's undo text is advisory: a
// reversal's path comes from the cited finding's location.
//
// Only stored fields feed an external finding's quote, so a reader holding
// the finding rebuilds the same bytes and can compare them with an input it
// did not write.
//
// # External Review Cycles and Adjudication
//
// A cycle reads its admitted findings live, so a reviewer can leave one more
// between the cycle's ready item and the end of its task. The round's open set
// is the one its stored adjudication or dispute binding fixes; the newcomer was
// never judged, and the trigger starts the next cycle for it. A disposition
// the cycle's own first round writes does not move a finding to answered, so
// the split reads the same before and after the round records its outcomes.
// When adjudication refuses, the first round's card stays pending so a later
// pass, including one after a restart, consumes the person's routes.
//
// A trigger pass whose coordinates the lane could not decode again starts
// nothing: a task row the lane would quarantine on every pass is worse than no
// cycle.
//
// A Discuss revision keeps the compatibility the first adjudication gave a
// hand-back comment, read from the round's authority. The adjudicator never
// receives the implementer's reasoning.
//
// Deferred findings are searched for duplicates, and new ones drafted, before
// the write that proposes their filings, because both call a model and the
// search calls GitHub. The drift audit runs after the dispatched check, so a
// round whose remediation is already queued, or was dispatched before the
// audit existed, never parks under it. An external review cycle's first round
// runs no audit: the item an audit park raises answers only the record's
// findings.
//
// # Held-Work and Hand-Back Notices
//
// The held-work resolver skips a notice whose task workflow is closed:
// closure retirement owns that card, and the hold ending never rewrites it as
// resolved. An unreadable hold row leaves its notice open with a logged
// warning, since the next hold write overwrites the row. The resolver
// recomputes the stale set inside its write, so each resolve advances the
// item's current version.
//
// The commenter logins a hand-back wait names are untrusted forge text, fit
// only for display.
//
// # Hold Classification
//
// A hold scoped to one invocation (an update drain, an execution pause, a
// project that is not ready, an unproved image, a cordon or writer class, a
// start host, an egress profile, an unserved base, or agent admission) holds
// only that launch, because its verdict says nothing about the other work in
// the pass. A drain or pause still starts an intent admitted before it, or
// its held slot would keep the restart from ever being ready. The pause's and
// readiness's cards are advisory, so the hold is what shows a launch waits.
//
// Rows that share a reason are ordered only for the check a joined error
// names, so a more specific cause precedes agent admission. An unserved base
// and refused project settings name no check: the vocabulary has none, and
// the agent check would blame an agent that was never asked. Fenced work, a
// triage call, a base fetch, and a start-authority check record no reason,
// because nothing waits on an operator; they come last so a reasoned cause
// joined with one keeps its reason.
//
// A run whose recorded base left its branch stops on its lane's pre-start
// path before classification; the base-left-branch row holds only a run with
// no recorded base, and the generic discuss lane, which has no such path. A
// marked generation reaches classification from the admitting write without
// the agent refusal, because the mark landed after role resolution read the
// store. An egress refusal for a run's own policy stays held until the
// operator stops the run, since a run's policy never changes; a profile the
// composition does not enforce clears once it does. Immutable-record
// corruption, identity inconsistencies, and binding errors are never mutable
// policy refusals: they stay fatal. A stored identity_parallelism hold, which
// nothing produces any more, clears on start with the pool hold that replaced
// it.
//
// # Host Verification Slots
//
// The macOS executor leases no quarantined slot again until freesided
// restarts, so a job that meets every slot quarantined raises a notice, while
// a busy executor retries quietly. The host room can't tell a served command
// from one that failed a check before leasing, so both count as served: the
// notice retires, and returns on the next pass that meets every slot
// quarantined. Retirement runs at the verification site, on the host room's
// record, because a pass that ends before the executor is asked says nothing
// about the slots.
//
// # Project Images
//
// A maintenance task runs at the refused tip on the image the refusal was
// measured from: the one bounded exception to the image-admissibility checks
// (plan §5.7). Whether a run qualifies is re-read from the store, never
// taken from the run, and the caller still checks the run's base and image.
//
// Selection prefers a proved image, so a new pointer or a run at an older base
// needs no conformance pass while a proved image still serves. Record order
// keeps the choice stable across passes and lets an earlier write-once record
// serve an older base. A selection error is a failure to read the base, never
// a verdict on an image.
//
// The daemon runs one image upkeep per repository, each on its own worker.
// They share one rebuild, so builds take one gate and the host's one builder
// VM, and one repository's passes take turns on its pointer, so the second
// re-checks the pointer the first advanced instead of building it again. The
// start pass measures the tip again because a new binary can change a verdict;
// the scheduled pass reuses a settled refusal so a failing build is not
// repeated every fire, which is why maintenance submission must converge when
// called again. A host fault never settles: the next trigger retries it, and
// an attempt keeps waiting on a rebuild. A checkout that can't be measured,
// most often because the image's build commit is off the default branch, is a
// host fault, not a verdict on the tip.
//
// An image is current only when it was also prepared with this binary's
// preparation sources, because admissibility alone takes an image at its own
// build commit, so after an upgrade an image built at the tip would never be
// rebuilt. Upkeep reuses only a recorded image built at a commit the checkout
// holds, because the next pass measures the next change from the pointed-to
// image's build commit. A rebuild reads the recipe out of the image: a rebuild
// changes dependencies, never what verification runs. Only an image-policy
// adoption answers a changed recipe, and a refusal an adoption answers is not
// settled, so the tip is measured again.
//
// A rebuild takes the pointer turn first, holding nothing a build slot or a
// release needs; recovers left builds under a slot, so their memory is not
// counted twice; then reserves memory holding no gate, because the proof that
// releases a lane build's reservation takes the gate. The drain check runs
// once the slot is held, so a drain requested while the pass waited still
// holds the build, and the pass settles nothing. A cancelled pass and a
// registry refused for memory are no verdict on the tip. The builder's return
// is not the record: the pass gates the record the store holds, and a record
// that disagrees with the build is a host fault that leaves the pointer.
// A recipe read cancelled with the pass keeps an unproven container cleanup's
// mark, so the build's reservation stays held. The served-tip callback runs
// from passes that may overlap, so it must not block and must be safe for
// concurrent calls.
//
// # Dispatch and Admission
//
// An attempt number is the restart index, and its admission is recorded in
// the same transaction as the attempt, so a replay starts under the stored
// admission. With no stored record, an engine that admits nothing starts the
// attempt as before and a configured one fails closed. Two offers for one
// attempt differ only by host. The review-configuration gate runs only under an
// unattended composition; an attended or unconfigured replay follows its
// record. An attended production intent stays pending until an unattended
// composition runs it. Conversation naming is queued after every start in a
// pass, so a later hold or error never skips naming a task whose dispatch is
// already durable.
//
// An unknown invocation is ambiguous while its intent is pending or a Stop
// retired it, so the pass waits; a dispatched intent whose invocation the
// driver doesn't know is lost. Acceptance re-reads the admission inside
// Signet's committing transaction, so its verdict can't go stale before the
// completion commits.
//
// A launch-wait keepalive failure is logged, not returned: it costs a wait at
// most its place in the order. The ticker runs on a context detached from
// the first holder's, since that holder may end before later ones.
//
// # Observations
//
// Observations are a projection only; nothing gates on them. The pacer's
// stamps live in memory, so the first pass after a restart observes
// everything again. A failed hold write drops its stamp so the next pass
// retries it. The publication workflow records its holds directly, because
// its retry window already paces them.
//
// # Operator Feedback
//
// An accepted answer that can't be delivered records one notice per command
// instead of failing the pass, so the reconcile converges. Two cases take this
// route besides an oversize feedback input: a revision request that would
// exceed the specification size limit, which a near-limit contract can reach
// once the revision fields are added, and a run whose admitted trust profile no
// longer decodes, so its patch can't be rebuilt. Both are about one command,
// not an engine fault. The notice is an advisory that impairs nothing, because
// the run it names is already superseded or concluded. The recorder trusts its
// caller to have authenticated the accepted command.
//
// A revision of a revision campaign revises again from the campaign's
// iteration-2 root. A re-entered ready item never offers return_to_agent, so
// such an answer is refused as a mismatch. The feedback input takes the
// candidate patch as stored rather than rebuilding it: the patch is
// daemon-authored and sealed by its digest in the same store as the command,
// and rebuilding it would put forge I/O on the dispatch path. A queued feedback
// intent references a store artifact, not a backup blob, so it adds nothing to
// the backup digest closure. A feedback card whose retry parent is missing or
// damaged is offered nothing; the command and task reconciliation diagnoses
// it.
//
// # Publication Lane Holds and Runs
//
// The hold-only composition records attended_mode_active for the tasks it
// pauses but nothing for a malformed task key: handling an unquarantined row
// belongs to the active composition. A run's goroutine clears its busy mark
// just before the run is freed, so a busy snapshot can miss a run only after
// its work is done, and the lane still refuses to start it twice. A
// scope-conflict candidate parks before any verification, review, or forge
// effect, and a replacement candidate reads only the scope decision bound to
// its own head.
//
// # Publication Authoring
//
// The publication author runs once per reviewed candidate, keyed by run, head,
// and base, after the final clean review. Its checkpoint stops a rerun from
// calling the author again, and the role never blocks publication: an author
// error, an artifact the screen refuses, or a title that isn't one trimmed line
// records a v1 fallback instead. The artifact and its checkpoint are stored in
// one transaction, and the checkpoint row must converge byte for byte.
//
// Every render re-screens the stored artifact and re-checks its title, since
// policy can tighten between authoring and a replay. The sensitivity class, not
// the screen, controls content sensitivity. When the repository is now more
// open than the stored class allows, the render falls back to v1. When the
// visibility read fails, normal-class content keeps its class and replays
// unchanged; any other class falls back to v1.
//
// The pull-request template is read from the trusted base commit's objects,
// because the checkout has no working tree. The verification and review
// outcomes fed to the author are cut to a bounded valid-UTF-8 prefix, since
// neither is digest-bound. An input-building failure records its step name,
// never the underlying error text. A run's successor lookup requires every
// sealed successor of the run to authenticate, not only the one in hand. A
// handoff conflict's remediation in a run that never published is still the
// run's first publication.
//
// # Publication Metadata and Continuations
//
// An immutable imported account can't be repaired by re-reading its task; the
// task-level cancellation command is the recovery boundary for a held metadata
// task. A source issue URL is descriptive only and never grants issue-closing
// authority, and the source-issue checkpoint the two author sites share binds
// advisory prose without granting closure. A v1 record names its source issue
// in prose; an authored record leaves that to the publisher's source-reference
// section.
//
// A continuation offer whose retained evidence is missing or damaged grants
// nothing; reconciliation owns the diagnosis. A pending continuation payload is
// authenticated and quarantined by the task scan rather than replayed as a
// lane-fatal command. A separate-work route was proposed when its decision
// landed, so a continuation proposes only its deferred rows.
//
// # Quota Parks and Routing
//
// A quota park's resume gate reads only durable facts: the attempt reason,
// the parent's stored terminal, and the pool's record. The hold row is the
// operator's view of the park, never the gate, because a milestone or another
// hold replaces that row. The refused window's mark is written whenever a
// reset and an enrollment exist, since it is a fact about the pool whatever
// happens to the task. A park first checks that the next attempt can be
// allocated, because the allocation writes before it checks the task's stop
// and refuses a parent that is not the campaign's latest attempt; either
// refusal would otherwise fail the refused terminal's whole transaction.
//
// An attempt whose card chose the role's agent neither routes nor holds: the
// card overrides the task's lines for that attempt, so their pool is not the
// one it runs on. Routing reads stored admission records without re-gating
// them against current policy, because it asks what history holds and a later
// trust-profile change must not hide it. A pick on the drain-first account
// passes over nothing, even a marked candidate on that account. Task lines
// come from the store ordered by role, then version, so a role's last line is
// its head.
//
// # Re-admission
//
// Re-admission reads the authenticated admission record, not the
// current-policy read: whether to supersede is a question about the record as
// it stands, and the replay that follows re-gates whichever admission it
// finds. When a refused replay's notice can't be written, the pass returns
// that error without the refusal, whose hold would hide the failure.
//
// # Readiness Re-entry
//
// A readiness re-entry starts in the transaction that wrote the supersession,
// so a restart never finds the item superseded with no cycle behind it. A
// head change is reviewed against the base the last review used; a review
// record from before reviews carried a base has none to reuse, so it starts
// no cycle. Coordinates the lane could not decode again also start nothing: a
// task row it would quarantine on every pass is worse than no cycle.
//
// # Review Admission, Guides, and Rounds
//
// Review admission skips launch coverage: the review launch forbids auxiliary
// inference and no review adapter declares that control yet, so the launch
// shape waives it. A store the review source refreshes under its lease has no
// expiry to hold the check to. Every review launch passes a model and an
// effort, and the approved review configuration digest covers both, so a
// selection naming the native-default model or the harness-default effort is
// refused rather than run on the harness's defaults. The selection gate is
// not consulted: it holds new writer work until no retired identity owns open
// work, and that work finishes through its reviews.
//
// A review guide grants nothing: it is display text from untrusted pointers,
// so an excerpt the daemon can't read resolves with a reason rather than
// blocking the item. The importer records the guide's trims, and resolution
// decodes the same bytes to the same trimmed guide.
//
// A review instruction refused for its content or delivery budget holds the
// publication durably; a filesystem or artifact-store failure keeps its own
// error, and the pass retries it. Review-round diff metrics are never
// backfilled, so a gap is permanent and only a deterministic refusal records
// one.
//
// # Shadow Review
//
// A persisted shadow review record crossed the source and configuration trust
// boundary before it committed, so a later pass re-gates its routed bindings
// but never requires the process to compose the same optional source. Store
// and trust-boundary failures fail loudly, because silently losing a
// completed shadow result would invalidate the classifier ceiling. Releasing
// an abandoned shadow review's slot does not outrank the ward: a launched
// review keeps its slot until the ward proves it gone.
//
// # Running Work and Source Issues
//
// A daemon shares one RunningWork. BeginUnlessDraining counts the work before
// it checks for a drain, so a readiness read that lands between the check and
// the launch still sees it.
//
// Submission and triage both resolve a task's managed source issue before the
// specifier's admission, so both rely on daemon start binding the configured
// project; a daemon composed from flags binds none until its first admission.
// A task submitted before any start bound its project records no issue, yet
// triage after a later start reads the issue it names.
//
// # Specification Runs
//
// SubmitSpecificationRun's spec-artifact arm applies no readiness gate
// because no production code calls it: operator and client submissions use
// SubmitSpecificationRunTx with the daemon's gate, and label intake gates an
// occurrence before it admits one.
//
// Label intake reads a reserved run's iteration-1 dispatch marker as its
// start. A run whose marker exists is already launched, so intake never
// decides its start again, and a caller that holds a write transaction checks
// the marker by key inside it, so a start in the same instant is not
// stranded.
//
// AuthenticateSpecificationInvocationMarker checks only a marker's run and
// stage and grants no execution authority, because it has no store snapshot
// to rebuild the transitions before it. An executor authenticates with
// AuthenticateSpecificationInvocationTransition.
//
// A run counts its iteration budget from its own first iteration, so a
// revision campaign's run, which starts at iteration 2, gets the same number
// of iterations as an ordinary run.
//
// An accepted specification or discussion reply records no terminal milestone
// that would clear a refusal hold, so the hold is cleared before the
// acceptance write: a clear that failed after the write would leave an
// accepted attempt behind a reconcile error.
//
// # Task Submission, Triage, and Naming
//
// The submission primitives the operator CLI and the client command surface
// share (the run-id derivation, input-artifact registration, and the
// declared-path boundary) live in the engine because signet cannot import the
// engine and the client surface cannot reach the CLI.
//
// SubmittedPathBoundary refuses, at submission, a policy that names no
// enforceable declared paths. The runner's start-time path gate compares a
// policy with one daemon's configuration, so it holds rather than fails, and
// such a policy would otherwise sit held forever.
//
// The off-pass triage call checks again that the task still needs triage
// before it calls, because a run that finished meanwhile may have recorded it.
//
// The issue-title name and the agent namer read a task's issue under one
// invocation, ordinal, and research purpose, because the fetcher recovers a
// stored read only when its purpose matches. maxTaskNameRunes is the bound the
// API's task-name description and the app's mock validator also state.
//
// # Summary Claims
//
// Clients route only a reserved inline claim into the summary layer, so a
// reserved claim without summary authority keeps its artifact reference as an
// ordinary claim and loses only its inline prose.
//
// # Workflow Closure and Task Stop
//
// One closure's failed cleanup is logged and leaves its card visible for
// repair, while the other closures continue. An intent whose loader cannot
// authenticate its run is skipped and never gains closure authority from
// guessed fields. The open-workflow check reads before the retirement write,
// because the driver's inspection reads the store too; a closure that read
// misses is the next pass's to retire. A closed workflow's late discussion
// reply is kept only when one is present and free of secrets; anything else
// stays in the observation inbox.
//
// TaskCancellationRuntime's StopRun proves every stage, review,
// verification, and advisory child of a run absent; a display state or a
// missing process-local entry is no proof. An unprovable reason must hold as
// long as the state root does, and a failed read is always an error, never a
// reason. A fenced or closed workflow stops advancing but keeps its
// observations, and only the cancellation coordinator asks a provider to stop.
//
// Every open Stop, settled ones included, cancels the task's in-process
// execution on each pass, so a restarted process launches nothing for a
// fenced task. An attempt a confirmed Stop proved never launched (admitted,
// undispatched, and unknown to the driver) is retired inside the engine's
// pass before dispatch reads intents, because the coordinator runs beside the
// pass and its writes could land between a dispatch's reads. Only the
// driver's unknown-invocation answer retires one; any other answer leaves the
// invocation to its ordinary path. The canceled outcome it records frees the
// attempt's usage-pool slot and memory and unblocks restart readiness. An
// unknown retired invocation under any Stop state reads as stopped, not lost,
// because a restore lets the operator stop the task again.
//
// The stopped-task card sweep runs on every pass, because a stopped task may
// keep a genuine failure card open indefinitely, so its selection stays cheap:
// column lookups find the confirmed-stopped tasks first, so a pass with none
// reads no card, and the task-scoped read that decodes every stored card runs
// only in the write for a task with a card to retire.
//
// # Task Completion
//
// A superseded dispute's unrouted findings go nowhere, because filing one
// needs an adjudication entry it does not have; the closed card and the task
// record keep them visible. Completion leaves the ready-for-final-review item
// to its owner, the merge observer, and leaves task and effect proposals
// decidable, since they ask for effects completion does not perform.
//
// # Task Lines
//
// A task-line change binds attempts admitted after it commits. It serializes
// with other writes but not with an admission's earlier read, so an admission
// that read the old line first may still run on it. With no tree, a router or
// move head that selects cannot be held to its policy, so asking for its
// selection again records a change that backs it; a v2 move record's line for
// its own role, under a revision that orders enrollments, reads nothing from
// the tree and keeps its head.
//
// # Update Drain
//
// The update drain log holds work and grants nothing, so its rows carry no
// command binding; the control socket's peer check is what limits who
// requests a drain.
//
// # Verification Memory
//
// A verification reservation is released only on ward's strict proof that
// every container the job started is absent and every command joined. A
// command a daemon crash interrupted can never prove it joined, and the
// runtime can refuse to delete an owned container, so without the end-of-task
// proof and its alert the budget would lose the job's share for good with
// nothing telling the operator. A room with no ownership records has no later
// proof to run. Filing an alert reads attention rows, not decoded items,
// because a row that fails to decode still carries its id, which is enough to
// say an alert was filed. The operator release re-reads the reservations and
// pending tasks after it holds the task's runs, so a reservation a lane proof
// released before the hold is not released again.
//
// # Closed Run Observation
//
// The closed-run sweep is independent of publication tasks, because a ready
// task can leave the queue while its shadow review or an external
// acknowledgement is still outstanding. A closed run's unsettled publication
// is held on the run's existing hold projection, not an attention item,
// because closure retirement expires a closed episode's items on every pass.
// Only a run that failed in this process clears its hold when its intent
// settles, so a settled pass writes nothing for every other closed run.
//
// # Workflow Policy
//
// SetWorkflowPolicyTx trusts its caller to have checked that the daemon
// serves a project scope's project.
package engine
