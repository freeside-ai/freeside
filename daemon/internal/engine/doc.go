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
package engine
