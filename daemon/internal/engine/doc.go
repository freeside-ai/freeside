// Package engine owns the durable workflow state machine. It composes the
// store, signet, and StageDriver boundaries; none of those packages needs to
// know the workflow that uses it.
//
// Engine runs three independent loops: Run (calling Reconcile) advances
// durable workflow state and dispatches invocations, RunProductionPublications
// drives slow clones, verification, review, and GitHub work, and
// RunTaskCancellations enforces committed task fences. Each loop wakes on a
// store revision or a finished off-pass worker, stays on the busy interval
// while it makes progress or an attempt is running, and otherwise falls back
// to the idle tick that drives wall-clock work. Reconcile delegates slow
// network and model calls to off-pass workers so no pass waits on a network or
// model call, and every step derives from durable state so retry and restart
// share the first-execution path.
//
// Layout, by concept:
//
//   - engine.go Engine, its options, and the Reconcile and Run loops
//   - reconcile_loop.go reconcile loop cadence, wake signal, and backoff wait
//   - off_pass.go off-pass network and model workers and the results they hand
//     the next pass
//   - fake_workflow.go the walking-skeleton fake workflow
//   - invocation.go dispatch of committed outbox requests into durable
//     invocations
//   - hold_classification.go table classifying dispatch errors as holds or
//     refusals, with their reasons and admission checks
//   - durable_transition.go production crash-matrix registry
//   - observation.go, workflow_observation.go
//     paced observation writes, run-hold recording, and closed-run publication
//     observation
//   - admission.go, agent_admission.go
//     per-stage admission environment, runner capability floor, and agent
//     admission refusals
//   - codex_writer_admission.go join a Codex writer must meet: the
//     implementer role, the pinned adapter, a ChatGPT subscription login, and
//     the cordon
//   - project_authority.go per-task view of a project's current settings for
//     admission, publication, and hand-back gates
//   - project_readiness_gate.go gate refusing new work when a project is not
//     ready, applied at submissions and re-entries
//   - review_admission.go review roles and the admission snapshot a review
//     runs under
//   - host_verification_admission.go gate admitting verification jobs onto the
//     credential-free macOS executor (§5.7)
//   - host_verification_slots.go notice and retirement when every macOS
//     executor slot is quarantined
//   - lost_host.go dispatch of attempts recorded on a host declared lost,
//     which the driver ends without launching
//   - cordoned_check_admission.go port running verification commands as
//     cordoned check launches and holding their cordoned-count places
//   - uncordoned_check_admission.go host admission for an uncordoned
//     candidate's checks and the notice when its settings are off
//   - candidate_writers.go room selection for verifying a candidate's
//     commands, derived from the runs that wrote it and, in a project moved
//     to cordoned mode, the task's mode
//   - cordoned_check_room.go room running each command as a check under its
//     own ordinal, up to two at once, its one run on the base after it
//     fails, and releasing the verification's places only on proven ends
//   - base_comparison.go the stored comparison of a failed check with its
//     base, kept beside the verification checkpoint and added to the card
//   - host_check.go operator-started run of a recipe on one host as cordoned
//     checks, under an admission with no run
//   - cordoned_review_admission.go a review's class from the project and
//     the task, and the daemon host's cordon checked against the class's
//     floor before a cordoned review is admitted
//   - router.go, routing_policy.go, task_line_change.go
//     agent routing, routing policy revisions, and operator task-line changes
//     (§5.4)
//   - workflow_policy.go Workflow pane setter and policy layers resolved for a
//     new task (§3.2)
//   - specifier_triage.go one-per-task triage call before the specifier's
//     first admission and the escalated line it writes (§5.13)
//   - machine_capacity.go launch bounds under the instance memory budget
//   - daemon_memory.go, daemon_memory_held.go
//     memory reservations for daemon-owned work (queued ahead of task launches
//     and released only on proof) and the daemon_memory_held alert
//   - quota_park.go hold on a parked attempt after a quota-window refusal
//   - ward_retirement.go refusal of launches, new or recorded, that resolve to
//     a retired runner class
//   - readmission.go fresh admission of an unstarted attempt after backend
//     configuration changes, and handling of a refused replay on a started one
//   - uncordoned_admission.go host admission for an uncordoned writer and the
//     hold when no host can take it
//   - crash_loop.go recording process starts and holding launches after crashes
//   - daemon_rerun.go automatic re-run of a root implementation invocation
//     ended by daemon restart, shutdown, or forced drain
//   - update_drain.go, running_work.go
//     update drain lifecycle (request, cancel, lift, force) and counts of
//     in-process work a restart would interrupt
//   - capability_manifest.go, capability_retry.go
//     capability choices offered on a failed writer card and their retries
//   - alternate_agent.go, alternate_agent_retry.go
//     alternate agents offered on a provider failure card and operator retries
//     or parked-task moves that run one (§5.4)
//   - held_work_notice.go advisory notice for a long refusal hold
//   - vendor_instruction.go, review_instruction.go
//     snapshots of operator-host instruction files admitted for writers and
//     reviews
//   - task_submission.go, submission.go
//     client task submission and its declared-path boundary
//   - source_issue.go managed-repository issue named in submitted task text,
//     recorded at submission and read by triage
//   - proposal_admission.go admitting one proposal occurrence and its task
//   - task_namer.go, display_names.go
//     task naming and display names carried by cards
//   - task_execution.go, task_cancellation.go
//     task-fenced invocation resume and recovery, and task cancellation
//   - task_completion.go, task_abandonment.go, closure_settlement.go,
//     task_stop_items.go
//     retiring a task's items on completion, closure, settled closure, or
//     confirmed Stop
//   - closed_workflow_launch.go ending a closed workflow's attempt that never
//     launched, on any host
//   - attention_discussion.go conversation intents on attention items
//   - specification.go, specification_discussion.go, specification_retry.go
//     specification workflow, discussion, and retry
//   - specification_egress.go the egress a recorded specification or
//     discussion admission may start under, for its runner class
//   - specification_plan.go recognizing a bound issue's current plan comment
//   - specification_previous_answer.go earlier owner answers carried by a
//     re-asked specification question
//   - production_workflow.go dispatch intents for the production lane
//   - production_attempt.go deliberate new implementation attempt
//   - production_question.go agent question for a blocked implementation
//   - production_scope_conflict.go parking a candidate whose changes exceed
//     its declared paths
//   - execution_failure.go facts and claims carried on a failed invocation card
//   - failure_retry.go accepted Retry on a failure card, started as one
//     command-bound specification iteration or implementation attempt
//   - usage.go, claude_usage.go
//     usage observations, card spend figures, and the Claude usage sink
//   - summary_claims.go renderable summary claim of an invocation
//   - commit_message.go daemon-authored fallback commit message
//   - diff_stats.go diff statistics from a stored patch
//   - review_guide.go ready-item review guide resolved from the producing
//     agent's claim at the verified head and base
//   - production_review_gate.go gate deciding whether a reviewed candidate may
//     reach publication
//   - review_workspace_staging.go ownership record allowing a review
//     invocation to reclaim staging directories left by a crash
//   - shadow_review.go observation-only shadow review arm
//   - remediation.go remediation dispatch and its review outcome
//   - review_round_metrics.go, review_yield.go
//     per-round diff metrics and derived yield history (§7)
//   - review_diminishing.go, drift_audit.go
//     diminishing-returns park and per-round drift audit (§7)
//   - review_dispute.go, per_finding_acceptance.go
//     review dispute decisions and per-finding routes awaiting an operator
//   - finding_adjudication.go, finding_adjudication_inference.go,
//     adjudication_park_cause.go
//     adjudication seam, production adapter, and reported park causes
//   - follow_up_filing.go follow-up issue filings from an adjudication
//   - follow_up_duplicate_search.go open-issue duplicate search a filing waits
//     on
//   - follow_up_filing_author.go model draft rendering a filing in work-unit
//     form
//   - issue_comment_proposal.go comment proposed on a duplicate issue instead
//     of a new filing
//   - external_finding_quote.go, external_review_cycle.go, external_review_reentry.go
//     admitted external findings as model input and the re-entry cycle they
//     start
//   - hand_back_reentry.go hand-back cycle started by a lander's comment on
//     the pushed head
//   - hand_back_wait.go wait diagnostics when a handed-back head awaits an
//     admitted comment
//   - check_failure_reentry.go cycle started by a failed required check on
//     Freeside's own published head
//   - operator_feedback.go, operator_feedback_retry.go
//     operator feedback invocations and their retries
//   - production_publication.go production publication reconcile loop, binding
//     re-gate, readiness, completion, and PR bindings
//   - production_publication_runs.go per-run publication goroutines, busy
//     tracking, and shutdown guard
//   - production_publication_task.go publication task keys and restart
//     reconstruction of stored task rows
//   - production_publication_progress.go forward-route progress read from
//     checkpoints, ready items, and intents
//   - production_publication_completion.go authentication of publication
//     terminal and ready records
//   - production_export_record.go committing trusted exports and the task that
//     replays them
//   - production_publication_outcome.go recovering and authorizing committed
//     publication outcomes
//   - production_verification.go running verification under an approved recipe
//     and checkpointing its verdict. Earlier reports can carry build-cache
//     evidence, which does not affect reuse
//   - verification_progress.go the step a running verification started most
//     recently, kept in memory for display
//   - verification_memory_held.go end-of-task proof for held verification
//     reservations, its alert, and operator release
//   - production_remediation_source.go authenticating a remediation source tree
//   - production_publication_holds.go publication task run holds and retry
//     pacing
//   - publication_core.go git publication transport, publication lock, and
//     candidate identity
//   - publication_authoring.go, publication_render_v2.go, publication_metadata.go,
//     publication_source_issue.go
//     authored publication prose, screening, public metadata, and source-issue
//     text
//   - publication_closure.go, publication_closure_wait.go
//     source-issue closure gate and wait for a published task's closure
//   - publication_watch.go checks and review watches on published PRs
//   - publish_block_facts.go facts carried on a publish-block card
//   - publication_continuation.go, publication_successor.go
//     publication re-evaluation and successor candidates
//   - production_handoff.go handoff check: sealing the target tip, verifying a
//     head merge into a moved tip, and retiring queued pre-publication
//     re-entries
//   - production_reentry.go, production_reentry_rebase.go, readiness_reentry.go
//     re-earning readiness against a new base: cycles, rebase proofs, and
//     ready-item re-entry
//   - verification_report.go reading immutable verifier report bytes
//   - image_selection.go, image_upkeep.go, image_upkeep_adoption.go, image_repair_task.go
//     project image selection, tip upkeep, policy adoption cards, and repair
//     runs (§5.7)
//   - agent_base_upkeep.go keeping the Claude agent base current at the tip
//     inside image upkeep (§5.7)
//   - production_rebuild.go, project_image_build_gate.go
//     image build reservations and the project-image build gate
//   - production_rebuild_record.go the stored record that names a checkpoint's
//     rebuilt image
//   - backup_payloads.go outbox blob extractors read by the backup checkpoint
//
// See docs/plan.md §3.2 (interruption budget), §5.3 (execution), §5.4
// (credentials, egress, and concurrency), §5.7 (the ward), §5.12 (workflow
// definition), §5.13 (judgment calls), §5.14 (conversations and
// effectively-once acceptance), and §7 (review policy). See
// devlog/2026-11-07-1119-keep-signet-hooks.md for the engine-signet hook
// layering.
//
// # Loops and Off-Pass Work
//
// Reconcile never waits on a network call. Production publication runs on its
// own loop because clones, containers, and GitHub requests can block for
// minutes, and task cancellation runs on its own loop so a provider call or
// slow publication never delays enforcing a committed task fence. In each
// Reconcile pass, the engine sweeps held-work notices and stopped-task items
// after dispatch and collectors so both sweeps observe the pass's own writes.
//
// Startup keeps a dispatch hold open until model discovery settles, preventing
// discovery probes from competing with a task's first launch. Before dispatch,
// an unattended health refresh keeps a repaired blocker from waiting on the
// doctor cadence, while the admitting transaction stays the race-free
// authority.
//
// The fake workflow skips invocations owned by other workflows without
// consuming their outbox rows, while malformed state on its own runs fails
// loudly. Malformed or foreign conversation intents remain pending and logged
// without blocking other intents in the pass. Off-pass discussion workers
// reload their intent and skip the model call if a reply already exists, so
// one reply never triggers two calls.
//
// Off-pass caches (research fetches and start checks) live in memory only, so
// a restart drops them and the next pass reruns them:
//
//   - A pass that consumes a research result re-checks the state the fetch
//     depended on before writing.
//   - Start checks key on (invocation, admission), so a superseded
//     admission's result never serves its replacement, and a passed check
//     grants nothing because Start checks again.
//   - Each cache holds its lock across lookup and start so a finished run
//     never restarts, and a run whose context ended stores no result.
//
// A daemon shares one RunningWork counter. BeginUnlessDraining increments the
// count before checking for a drain so a readiness read between the check and
// launch still sees the work.
//
// A host check's admission names no run, so no stored state says it is still
// running. The engine keeps the running ones in memory, and the sweep that
// releases ended checks passes over them. A restart empties that record, so
// the sweep then releases what the last daemon left, on proven ends only.
//
// Observations are projections only and gate nothing. The pacer keeps stamps
// in memory, so restart re-observes everything; a failed hold write drops its
// stamp to retry on the next pass. Publication records its holds directly
// because its retry window already paces them.
//
// Claude usage captures reach the sink at terminal collection or, for
// unattended production exports that are never collected, when the export is
// recorded. Reporting runs outside any store transaction because the sink
// reads the store.
//
// Stage-driver seed and export boundaries and attention-item resolution keep
// crash registries in their own test suites beside AllDurableTransitions.
//
// # Dispatch, Admission, and Holds
//
// An attempt number is the restart index, and admission commits in the same
// transaction as the attempt so replays run under the stored admission. With
// no stored record, an unconfigured engine starts as before while a configured
// one fails closed. Two offers for one attempt differ only by host. The
// review-configuration gate runs only under an unattended composition;
// attended or unconfigured replays follow their stored record, and attended
// production intents stay pending until an unattended composition runs them.
// Task naming queues after every start in a pass so a later hold or error
// never skips naming a durable dispatch. Each project's tasks are named one
// at a time on that project's own lane, so a stalled naming call delays only
// its own project's names.
//
// Unknown-invocation handling depends on intent and Stop state: an unknown
// invocation is ambiguous while its intent is pending (the pass waits), lost
// once its intent was dispatched and the driver does not recognize it, and
// read as stopped rather than lost when a Stop retired it under any Stop
// state (because a restore lets the operator stop the task again). Acceptance
// re-reads admission inside signet's committing transaction so the verdict
// cannot go stale before completion commits.
//
// The engine logs launch-wait keepalive failures instead of returning them,
// costing a waiter at most its queue position; the ticker uses a context
// detached from the first holder so it survives if that holder finishes first.
//
// Automatic daemon re-runs stay safe because the stage driver records a loss
// only after ward proves every runtime object absent and releases the
// auth-store lease, preventing a second writer alongside a live first one.
// Cancellations do not count toward the re-run limit so routine updates never
// exhaust it for healthy work. Remediation rounds and operator-feedback
// invocations never re-run, because restarting from the run's base would
// discard reviewed work.
//
// Hold classification and notices follow four rules:
//
//   - Invocation-scoped holds block only that launch because they say nothing
//     about other work in the pass. A drain or pause still starts intents
//     admitted beforehand so held slots cannot block restart readiness, and
//     because pause and readiness cards are advisory, the hold is what shows a
//     launch is waiting.
//   - Rows sharing a reason are ordered so more specific checks precede agent
//     admission on joined errors. Unserved bases and refused project settings
//     name no check because the vocabulary has none and blaming agent
//     admission would be false. Operator-free waits (fenced work, triage, base
//     fetch, and start-authority checks) record no reason and sit last so a
//     joined reasoned cause keeps its reason.
//   - Runs whose recorded base left its branch stop on their lane's pre-start
//     path before classification, leaving the base-left-branch row for runs
//     with no recorded base and the generic discuss lane. A marked generation
//     reaches classification from the admitting write without an agent refusal
//     if the mark landed after role resolution. A run's own egress policy
//     refusal stays held until Stop (run policy never changes), while an
//     unenforced composition profile clears once enforced. Corruption,
//     identity inconsistency, and binding errors stay fatal. Legacy
//     identity_parallelism holds clear on start with the pool hold that
//     replaced them.
//   - The held-work resolver skips notices on closed task workflows (closure
//     retirement owns them and ending a hold never rewrites them as resolved),
//     leaves a notice open with a warning if its hold row is unreadable (the
//     next hold write overwrites the row), and recomputes the stale set inside
//     its write so each resolve advances the item's version.
//
// Quota-park resume gates read only durable facts (attempt reason, parent
// terminal, and pool record), never the hold row, which a milestone or another
// hold can replace. The refused-window mark writes whenever a reset and
// enrollment exist because it describes the pool regardless of task outcome.
// Parking checks that the next attempt is allocatable before allocating,
// because allocation writes before checking Stop and rejects a non-latest
// parent, which would otherwise abort the terminal's whole transaction.
//
// An attempt whose card chose the role's agent bypasses routing and pool holds
// because the card overrides the task's lines for that attempt. Routing reads
// stored admissions without re-gating against current policy so later
// trust-profile changes never hide history. A pick on the drain-first account
// passes over nothing, even marked candidates on that account.
//
// Re-admission reads the authenticated admission record rather than re-gating
// against current policy: deciding whether to supersede asks about the stored
// record, and the following replay re-gates whichever admission it finds. If
// writing a refused replay's notice fails, the pass returns that error without
// the refusal so a hold cannot hide the write failure.
//
// A task-line change binds attempts admitted after it commits; it serializes
// with other writes, not with an admission's earlier read, so an in-flight
// admission may still run on the old line. Without an agent tree, a router or
// move head cannot be held to its policy, so re-requesting its selection
// records a backing change; a v2 move record's line for its own role under an
// enrollment-ordering revision reads nothing from the tree and keeps its head.
// SetWorkflowPolicyTx trusts its caller to have verified that the daemon
// serves the project named in a project-scoped request.
//
// # Submission, Specification, and Feedback
//
// Shared submission primitives (run-ID derivation, input-artifact
// registration, and the declared-path boundary) live in engine because signet
// cannot import engine and the client surface cannot reach the CLI.
// SubmittedPathBoundary rejects policies with no enforceable declared paths at
// submission so they fail immediately instead of sitting held forever at the
// runner's start-time path gate.
//
// Submission and triage resolve a task's managed source issue before specifier
// admission, relying on daemon start to bind the configured project. A
// flag-composed daemon binds no project until its first admission, so a task
// submitted beforehand records no issue while triage after a later start reads
// the issue it names. Off-pass triage re-checks whether the task still needs
// triage before calling the model in case a run finished meanwhile. The
// issue-title namer and agent namer read a task's issue under one invocation,
// ordinal, and research purpose because the fetcher recovers a stored read
// only when its purpose matches.
//
// Specification runs follow five non-obvious boundaries:
//
//   - SubmitSpecificationRun's spec-artifact arm skips the readiness gate
//     because production callers either use SubmitSpecificationRunTx with the
//     daemon's gate or gate label-intake occurrences before admitting them.
//   - Label intake treats a reserved run's iteration-1 dispatch marker as its
//     start and never re-decides launch once it exists; callers holding a
//     write transaction check the marker by key inside it so a concurrent
//     start is not stranded.
//   - AuthenticateSpecificationInvocationMarker checks only run and stage and
//     grants no execution authority because it has no store snapshot to
//     rebuild prior transitions; executors authenticate with
//     AuthenticateSpecificationInvocationTransition.
//   - A run counts its iteration budget from its own FirstIteration, so a
//     revision campaign starting at iteration 2 receives the same number of
//     iterations as an ordinary run.
//   - Accepted specification and discussion replies record no terminal
//     milestone to clear a refusal hold, so the hold clears before the
//     acceptance write; clearing afterward could leave an accepted attempt
//     behind a reconcile error.
//
// Undeliverable accepted operator answers (oversize feedback, a revision that
// would exceed the specification size limit, or a run whose admitted trust
// profile no longer decodes) record one advisory notice per command instead of
// failing the pass, so reconciliation converges. The named run is already
// superseded or concluded, and the recorder trusts its caller to have
// authenticated the accepted command.
//
// Revising a revision campaign starts from the campaign's iteration-2 root.
// Re-entered ready items never offer return_to_agent, so such an answer fails
// as a mismatch. Feedback reuses the stored candidate patch (daemon-authored
// and digest-sealed in the same store) instead of rebuilding it, keeping forge
// I/O off the dispatch path. Queued feedback intents reference a store
// artifact rather than a backup blob and add nothing to the backup digest
// closure. Feedback cards with missing or damaged retry parents offer nothing;
// command and task reconciliation diagnoses them.
//
// # Review, Adjudication, and Drift
//
// Review admission skips expiry checks for a store the review source refreshes
// under its lease, since it has no expiry to enforce. Every review launch
// passes an explicit model and effort covered by the approved review
// configuration digest, refusing native-default model and harness-default
// effort selections. Review admission never consults the selection gate so
// open work owned by retired identities can finish through review.
//
// A review guide grants nothing: it is display text from untrusted pointers,
// so an excerpt the daemon cannot read resolves with a reason instead of
// blocking the item. Resolution decodes the same stored bytes through the
// shared decoder to produce the same trimmed guide. Review instructions
// refused for content or delivery budget hold publication durably, whereas
// filesystem or artifact-store errors keep their error and retry. Review-round
// diff metrics are never backfilled, so gaps are permanent and only a
// deterministic refusal records one.
//
// A persisted shadow review record crossed its source and configuration trust
// boundaries before committing, so later passes re-gate its routed bindings
// without requiring the optional source to be composed. Store and
// trust-boundary failures fail loudly because losing a completed shadow result
// would invalidate the classifier ceiling. Releasing an abandoned shadow
// review's slot never outranks ward: a launched review keeps its slot until
// ward proves it gone.
//
// External review cycles, readiness re-entry, and adjudication enforce these
// invariants:
//
//   - External finding quotes read only stored fields so another reader can
//     rebuild identical bytes for comparison. Commenter logins named in a
//     hand-back wait are untrusted forge text, fit only for display.
//   - Cycles read admitted external findings live so a late reviewer comment
//     still arrives before task completion. The round's open set is fixed by
//     its stored adjudication or dispute binding, so an unjudged newcomer
//     starts the next cycle. Dispositions written by the cycle's first round
//     do not move findings to answered, keeping the split identical before and
//     after recording. On adjudication refusal, the first round's card stays
//     pending so a later pass or restart consumes the operator's routes.
//   - Readiness re-entry starts inside the transaction that writes the
//     supersession so a restart never finds a superseded item without a cycle.
//     A head change is reviewed against the last review's base; older review
//     records lacking a base start no cycle.
//   - Neither an external-review cycle trigger nor a readiness re-entry starts
//     a cycle when the lane cannot decode its coordinates again, avoiding a
//     task row quarantined on every pass.
//   - A Discuss revision preserves the compatibility the first adjudication
//     gave a hand-back comment, read from the round's authority. The
//     adjudicator never receives the implementer's reasoning. Duplicate
//     searches and filing drafts run before the write that proposes filings
//     because both call a model and the search calls GitHub.
//   - Drift audits run after the dispatched check so an already-queued or
//     pre-audit remediation never parks, and never on an external cycle's
//     first round because an audit-park item answers only the record's
//     findings.
//   - Drift-audit failure facts record a coarse reason only so inference
//     errors cannot quote model output. Canceled calls return the context
//     error without recording failure so the round keeps its one call, store
//     refusals of a returned audit propagate as contradictions, and undo text
//     is advisory because reversal paths come from the cited finding's
//     location.
//
// # Publication and Project Images
//
// The hold-only publication composition records attended_mode_active for
// paused tasks and skips malformed task keys, leaving unquarantined rows to
// the active composition. A publication run's goroutine clears its busy mark
// just before freeing the run, so a busy snapshot can miss a run only after
// its work finishes while the lane still refuses to start it twice.
// Scope-conflict candidates park before any verification, review, or forge
// effect, and a replacement candidate reads only the scope decision bound to
// its own head.
//
// When macOS host verification meets every slot quarantined, it raises a
// notice, whereas a busy executor retries quietly. The host room cannot
// distinguish a served command from a pre-lease check failure, so both count
// as served and retire the notice (which returns if the next pass meets every
// slot quarantined again). Retirement runs at the verification site on the
// host room's record because a pass that exits before asking the executor says
// nothing about slots.
//
// Publication authoring and metadata follow these boundaries:
//
//   - The author runs once per reviewed candidate (keyed by run, head, and
//     base) after the final clean review. Its checkpoint stops reruns from
//     re-calling the author, and errors, failed screens, or titles that are
//     not a single trimmed line fall back to v1 rather than blocking
//     publication. The artifact and checkpoint commit in one transaction, and
//     the checkpoint row must converge byte for byte.
//   - Every render re-screens the stored artifact and re-checks its title
//     because policy can tighten before replay. The sensitivity class, not the
//     screen, controls content sensitivity: if the repository is now more open
//     than the stored class allows, render falls back to v1; if reading
//     visibility fails, normal-class content replays unchanged and any other
//     class falls back to v1.
//   - Authoring reads pull-request templates from the trusted base commit's
//     git objects because the checkout has no working tree. Verification and
//     review outcomes passed to the author are truncated to bounded
//     valid-UTF-8 prefixes because neither is digest-bound, and input-building
//     failures record only the step name, never raw error text.
//   - Successor lookup authenticates every sealed successor of a run, not only
//     the one in hand. Remediating a handoff conflict in a run that never
//     published is still that run's first publication.
//   - Immutable imported accounts cannot be repaired by re-reading the task;
//     task-level cancellation is the recovery boundary for a held metadata
//     task. Source issue URLs and the shared source-issue checkpoint are
//     descriptive only and grant no closing authority; v1 records name the
//     source issue in prose, while authored records leave that to the
//     publisher's source-reference section.
//   - Continuation offers with missing or damaged retained evidence grant
//     nothing (reconciliation diagnoses them). The task scan authenticates and
//     quarantines pending continuation payloads instead of replaying them as
//     lane-fatal commands. Separate-work routes are proposed when their
//     decision lands, so continuations propose only deferred rows.
//
// Project-image selection, upkeep, and rebuilds maintain these invariants:
//
//   - Maintenance tasks run at the refused tip on the image the refusal was
//     measured from (the one bounded exception to image-admissibility checks,
//     docs/plan.md §5.7); qualification is re-read from the store, and the
//     caller still checks base and image.
//   - Selection prefers a proved image so new pointers and older bases need no
//     conformance pass while a proved image serves. Record order keeps the
//     choice stable and lets earlier write-once records serve older bases. A
//     selection error means a base-read failure, never a verdict on an image.
//   - One repository's upkeep passes take turns on its pointer so a second
//     pass re-checks the pointer the first advanced instead of rebuilding.
//     Startup passes re-measure the tip because a new binary can change a
//     verdict, while scheduled passes reuse settled refusals so failing builds
//     do not repeat (requiring maintenance submission to converge on repeat
//     calls). A checkout that can't be measured (most often because the
//     image's build commit is off the default branch) is a host fault, not a
//     verdict on the tip: it never settles, the next trigger retries it, and
//     an attempt keeps waiting on a rebuild.
//   - An image is current only when prepared with this binary's preparation
//     sources, or an upgraded binary would keep an old image built at the tip.
//     Upkeep reuses only recorded images built at a commit the checkout holds
//     because the next pass measures changes from that commit. Rebuilds read
//     the recipe from the image (changing dependencies, never verification
//     commands); only an image-policy adoption answers a changed recipe or
//     Swift manifest, and an adopted refusal is unsettled so the tip is
//     measured again.
//   - Rebuilds take three steps in a fixed order: take the pointer turn first
//     (holding nothing a build slot or release needs), recover leftover builds
//     under a slot (so memory is not double-counted), and then reserve memory
//     holding no gate (because releasing a lane build's reservation takes the
//     gate). Drain checks run after acquiring the slot so a drain requested
//     while waiting still holds the build without settling.
//   - Canceled passes and memory refusals are not tip verdicts. The builder's
//     return is not authoritative: the pass gates the stored record and treats
//     disagreement as a host fault leaving the pointer unchanged. A recipe
//     read canceled with the pass keeps an unproven container cleanup's mark
//     so memory stays held. The served-tip callback runs from overlapping
//     passes, so it must be concurrency-safe and never block.
//
// # Closure, Cancellation, and Memory Proof
//
// Closure-card settlement keys on recorded PR and issue facts rather than task
// completion so it still settles units whose completion is foreclosed. The
// sweep inspects candidates in one read, writes only for settled units, and
// logs gate failures without stopping. On workflow closure, a failed cleanup
// logs and leaves its card visible for repair while other closures continue;
// the engine skips intents whose loader cannot authenticate their run so
// guessed fields never grant closure authority. The open-workflow check runs
// before the retirement write because driver inspection reads the store too,
// leaving any missed closure to the next pass. Late discussion replies on
// closed workflows are kept only when present and secret-free; everything else
// stays in the observation inbox.
//
// On task completion, unrouted findings on a superseded dispute cannot be
// filed (they lack an adjudication entry) and stay visible on the closed card
// and task record. Completion leaves ready-for-final-review items to their
// owner (the merge observer) and leaves task and effect proposals decidable
// because they ask for effects completion does not perform.
//
// TaskCancellationRuntime.StopRun must prove every stage, review,
// verification, and advisory child absent; display states and missing
// process-local entries are not proofs. Unprovable reasons must hold as long
// as the state root does, and read failures are always errors, never reasons.
// Fenced or closed workflows stop advancing while keeping observations, and
// only the cancellation coordinator asks providers to stop.
//
// Every open Stop, settled ones included, cancels in-process execution on each
// pass so a restart never launches fenced work. Confirmed Stops retire
// admitted, undispatched attempts inside the pass before dispatch reads
// intents, because the coordinator runs beside the pass and its writes could
// land between a dispatch's reads. Only the driver's unknown-invocation answer
// (exec.ErrUnknownInvocation) retires an attempt; any other answer leaves the
// invocation to its ordinary path. Retirement records a canceled outcome,
// which frees the usage-pool slot and memory and unblocks restart readiness.
//
// The stopped-task card sweep runs on every pass because stopped tasks may
// hold genuine failure cards indefinitely. Column lookups find
// confirmed-stopped tasks first so passes with none read no cards, and full
// card decoding runs only inside the write for a task with a card to retire.
//
// Closed-run publication observation runs independently of publication tasks
// because a ready task can leave the queue while a shadow review or external
// acknowledgement remains open. Unsettled publications hold on the run's hold
// projection instead of an attention item because closure retirement expires a
// closed episode's items on every pass. Only runs that failed in this process
// clear their hold when their intent settles, so settled passes write nothing
// for other closed runs.
//
// Verification memory reservations release only on ward's strict proof that
// every container the job started is absent and every command joined. Because
// a crash-interrupted command can never prove it joined and runtimes can
// refuse container deletion, end-of-task proof and its alert keep the budget
// from leaking silently; rooms with no ownership records need no later proof.
// Operator release re-reads reservations and pending tasks after holding the
// task's runs so a reservation already released by a lane proof is not
// released twice.
//
// Both the daemon-memory (daemon_memory_held) and verification-memory
// (verification_memory_held) alert paths read raw attention rows rather than
// decoded items so an undecodable row still counts as an existing alert and
// prevents duplicates.
//
// # External and Cross-Component Contracts
//
//   - GitHub-Flavored Markdown treats a trailing run of # in an ATX heading as
//     a closing sequence rather than heading text.
//   - maxTaskNameRunes matches the task-name length bound in api/openapi.yaml
//     and the app's mock validator.
//   - The daemon and real-run verifier share BackupPayloadExtractors because a
//     verifier missing any kind the daemon writes reads the checkpoint as
//     unhealthy.
//   - Clients route only a reserved inline claim into the summary layer, so a
//     reserved claim without summary authority keeps its artifact reference as
//     an ordinary claim and drops only its inline prose.
package engine
