package domain

// This file holds the domain's enumerated vocabularies. Each is a named
// string type, not an iota constant: the JSON/golden token is the
// human-readable string ("spec_approval"), stable and legible on the wire for
// store and api; the zero value is the empty string, which is invalid by
// design and rejected by every Validate; and unknown values are caught by the
// per-type valid() check rather than silently accepted.
//
// Convention (Wave 0): a valid() membership check uses a switch with a
// default (it is a boolean predicate, not dispatch). A switch that *dispatches
// behaviour* on an enum omits default so the exhaustive linter forces a new
// member to be handled; see computePublishEligible and
// EligibleForEvidenceSnapshot in artifact.go for the pattern.

// AttentionType is the kind of decision an AttentionItem asks for. The Phase 1
// types include explicit review recovery and the retired blocked item.
type AttentionType string

const (
	AttentionSpecApproval        AttentionType = "spec_approval"
	AttentionExecutionFailure    AttentionType = "execution_failure"
	AttentionAgentQuestion       AttentionType = "agent_question"
	AttentionReviewDiminishing   AttentionType = "review_diminishing_returns"
	AttentionReviewDispute       AttentionType = "review_dispute"
	AttentionReviewContradiction AttentionType = "review_contradiction"
	AttentionReviewConfiguration AttentionType = "review_configuration"
	AttentionFindingAdjudication AttentionType = "finding_adjudication"
	AttentionReadyForFinalReview AttentionType = "ready_for_final_review"
	AttentionPublishBlocked      AttentionType = "publish_blocked"
	AttentionTaskProposal        AttentionType = "task_proposal"
	AttentionEffectProposal      AttentionType = "effect_proposal"
	AttentionSystemHealth        AttentionType = "system_health"
	// AttentionBlocked is retired (plan revision 84). The member stays so
	// closed items stored before the retirement still load; no item of this
	// type is ever open (AttentionItem.Validate).
	AttentionBlocked AttentionType = "blocked"
)

// AllAttentionTypes lists every valid AttentionType; it drives table-driven
// tests and is the single place a new type is registered.
var AllAttentionTypes = []AttentionType{
	AttentionSpecApproval,
	AttentionExecutionFailure,
	AttentionAgentQuestion,
	AttentionReviewDiminishing,
	AttentionReviewDispute,
	AttentionReviewContradiction,
	AttentionReviewConfiguration,
	AttentionFindingAdjudication,
	AttentionReadyForFinalReview,
	AttentionPublishBlocked,
	AttentionTaskProposal,
	AttentionEffectProposal,
	AttentionSystemHealth,
	AttentionBlocked,
}

func (t AttentionType) valid() bool {
	switch t {
	case AttentionSpecApproval, AttentionExecutionFailure, AttentionAgentQuestion,
		AttentionReviewDiminishing, AttentionReviewDispute, AttentionReviewContradiction,
		AttentionReviewConfiguration, AttentionFindingAdjudication, AttentionReadyForFinalReview,
		AttentionPublishBlocked, AttentionTaskProposal, AttentionEffectProposal,
		AttentionSystemHealth, AttentionBlocked:
		return true
	default:
		return false
	}
}

// EffectKind is the closed registry of agent-requestable real-world effects.
// A new member must add a fixed parameter type and gate in effect_proposal.go.
type EffectKind string

const (
	// EffectTaskProposal keeps the wire value "run_proposal": it is the
	// digest-bound effect-registry encoding hashed into the proposal content
	// digest that binds approvals and addresses the proposal artifact
	// (effect_proposal.go). Renaming the literal would need a new encoding
	// version and a digest re-binding migration, so the identifier renamed
	// to the task_proposal vocabulary while the encoding did not (#1210).
	EffectTaskProposal EffectKind = "run_proposal"
	// EffectSourceIssueClosure is the second registry member: an effect that
	// proposes closing the source issue a work unit's pull request resolves
	// (plan §5.13). Its parameter type and gate live in effect_proposal.go.
	EffectSourceIssueClosure EffectKind = "source_issue_closure"
	// EffectFollowUpFiling is the third registry member: an effect that
	// proposes filing a follow-up issue for a finding the review deferred or
	// routed to separate work (plan §5.17). Its parameter type and gate live
	// in follow_up_filing.go.
	EffectFollowUpFiling EffectKind = "follow_up_filing"
	// EffectImagePolicyAdoption is the fourth registry member: the adoption
	// card project-image upkeep raises when only trusted-policy clauses
	// refused a rebuild, proposing the recipe digest or registry authorities
	// to adopt (plan §5.7, Project-image upkeep). Approving it records the
	// adoption in the daemon's own policy (ImagePolicyAdoption). Its parameter
	// type and constructor live in effect_proposal.go and its gate in
	// image_policy_adoption.go.
	EffectImagePolicyAdoption EffectKind = "image_policy_adoption"
	// EffectIssueComment is the fifth registry member: an effect that
	// proposes one comment on an issue the task is not bound to, the open
	// issue a finding's duplicate search named (plan §5.13). Its parameter
	// type and gate live in issue_comment.go.
	EffectIssueComment EffectKind = "issue_comment"
)

// AllEffectKinds is the single registration point for effect kinds.
var AllEffectKinds = []EffectKind{
	EffectTaskProposal, EffectSourceIssueClosure, EffectFollowUpFiling, EffectImagePolicyAdoption,
	EffectIssueComment,
}

func (k EffectKind) valid() bool {
	switch k {
	case EffectTaskProposal, EffectSourceIssueClosure, EffectFollowUpFiling, EffectImagePolicyAdoption,
		EffectIssueComment:
		return true
	default:
		return false
	}
}

// BindsResolvedPolicy reports whether a proposal of the kind carries the
// resolved policy of the run that raised it. An adoption card does not: the
// upkeep job raises it with no run, and its authority is the refusal record
// it answers. The switch dispatches behaviour and so omits default; the
// trailing return covers the invalid zero value.
func (k EffectKind) BindsResolvedPolicy() bool {
	switch k {
	case EffectTaskProposal, EffectSourceIssueClosure, EffectFollowUpFiling, EffectIssueComment:
		return true
	case EffectImagePolicyAdoption:
		return false
	}
	return false
}

// ScreeningVerdict is the recorded outcome of screening one agent-controlled
// text field under a versioned ruleset (plan §5.17). passed is the only
// verdict a proposal may carry; rejected exists so a producer can record a
// refusal without inventing a value. The zero value is invalid.
type ScreeningVerdict string

const (
	ScreeningVerdictPassed   ScreeningVerdict = "passed"
	ScreeningVerdictRejected ScreeningVerdict = "rejected"
)

// AllScreeningVerdicts is the single registration point for screening verdicts.
var AllScreeningVerdicts = []ScreeningVerdict{ScreeningVerdictPassed, ScreeningVerdictRejected}

func (v ScreeningVerdict) valid() bool {
	switch v {
	case ScreeningVerdictPassed, ScreeningVerdictRejected:
		return true
	default:
		return false
	}
}

// FollowUpSourceKind names what a follow-up filing proposal came from (plan
// §7 routing table): a finding's reasoned deferred disposition, or a
// separate_work_required verdict, which parks the run and writes no
// disposition. The zero value is invalid.
type FollowUpSourceKind string

const (
	FollowUpSourceDeferredDisposition FollowUpSourceKind = "deferred_disposition"
	FollowUpSourceSeparateWorkVerdict FollowUpSourceKind = "separate_work_verdict"
)

// AllFollowUpSourceKinds is the single registration point for the source kind.
var AllFollowUpSourceKinds = []FollowUpSourceKind{
	FollowUpSourceDeferredDisposition, FollowUpSourceSeparateWorkVerdict,
}

func (k FollowUpSourceKind) valid() bool {
	switch k {
	case FollowUpSourceDeferredDisposition, FollowUpSourceSeparateWorkVerdict:
		return true
	default:
		return false
	}
}

// FollowUpFilingKind is the work kind an authored follow-up filing names
// (plan §5.17): the one label a filing carries that its policy does not
// name. The authoring site returns it from this closed set and Label maps it
// to a label by a fixed table, so no label text ever comes from a model.
// kind:contract is deliberately absent: a contract classification is the
// planner's call against the code. The zero value means no kind and is not a
// member.
type FollowUpFilingKind string

const (
	FollowUpFilingKindFeature FollowUpFilingKind = "feature"
	FollowUpFilingKindFix     FollowUpFilingKind = "fix"
	FollowUpFilingKindChore   FollowUpFilingKind = "chore"
)

// AllFollowUpFilingKinds is the single registration point for the kind.
var AllFollowUpFilingKinds = []FollowUpFilingKind{
	FollowUpFilingKindFeature, FollowUpFilingKindFix, FollowUpFilingKindChore,
}

func (k FollowUpFilingKind) valid() bool {
	switch k {
	case FollowUpFilingKindFeature, FollowUpFilingKindFix, FollowUpFilingKindChore:
		return true
	default:
		return false
	}
}

// Label is the kind's fixed issue label. The switch dispatches behaviour and
// so omits default; the trailing return gives the zero value, and any other
// non-member, no label.
func (k FollowUpFilingKind) Label() string {
	switch k {
	case FollowUpFilingKindFeature:
		return "kind:feature"
	case FollowUpFilingKindFix:
		return "kind:fix"
	case FollowUpFilingKindChore:
		return "kind:chore"
	}
	return ""
}

// FollowUpFilingOutcome is the one terminal outcome of a follow-up filing
// creation intent (plan §5.17): the issue is in the ledger, the filing was
// refused, or what the create did cannot be settled. Every outcome releases
// the repository for the next filing. The zero value is invalid; an intent
// with no outcome is outstanding and carries none.
type FollowUpFilingOutcome string

const (
	FollowUpFilingLedgered  FollowUpFilingOutcome = "ledgered"
	FollowUpFilingRefused   FollowUpFilingOutcome = "refused"
	FollowUpFilingAmbiguous FollowUpFilingOutcome = "ambiguous"
)

// AllFollowUpFilingOutcomes is the single registration point for the outcome.
var AllFollowUpFilingOutcomes = []FollowUpFilingOutcome{
	FollowUpFilingLedgered, FollowUpFilingRefused, FollowUpFilingAmbiguous,
}

func (o FollowUpFilingOutcome) valid() bool {
	switch o {
	case FollowUpFilingLedgered, FollowUpFilingRefused, FollowUpFilingAmbiguous:
		return true
	default:
		return false
	}
}

// FollowUpFilingResponseClass classifies the response one create attempt
// recorded (plan §5.17). The two rejections are responses in which the forge
// refused the request before creating anything; unproven is every other
// dispatched attempt, which may still have created the issue. The zero value
// is invalid; an attempt with no recorded response carries none and reads as
// unproven.
type FollowUpFilingResponseClass string

const (
	FollowUpFilingResponseSuccess            FollowUpFilingResponseClass = "success"
	FollowUpFilingResponseTransientRejection FollowUpFilingResponseClass = "transient_rejection"
	FollowUpFilingResponseDefiniteRejection  FollowUpFilingResponseClass = "definite_rejection"
	FollowUpFilingResponseUnproven           FollowUpFilingResponseClass = "unproven"
)

// AllFollowUpFilingResponseClasses is the single registration point for the
// response class.
var AllFollowUpFilingResponseClasses = []FollowUpFilingResponseClass{
	FollowUpFilingResponseSuccess, FollowUpFilingResponseTransientRejection,
	FollowUpFilingResponseDefiniteRejection, FollowUpFilingResponseUnproven,
}

func (c FollowUpFilingResponseClass) valid() bool {
	switch c {
	case FollowUpFilingResponseSuccess, FollowUpFilingResponseTransientRejection,
		FollowUpFilingResponseDefiniteRejection, FollowUpFilingResponseUnproven:
		return true
	default:
		return false
	}
}

// FollowUpFilingRefusalReason says why a creation intent ended refused (plan
// §5.17): the forge definitely rejected the create, a transient rejection's
// retry bound is spent, or a daemon check before a create stopped a filing
// whose intent was already open. The zero value is invalid.
type FollowUpFilingRefusalReason string

const (
	FollowUpFilingRefusalDefiniteRejection  FollowUpFilingRefusalReason = "definite_rejection"
	FollowUpFilingRefusalRetryBoundSpent    FollowUpFilingRefusalReason = "retry_bound_spent"
	FollowUpFilingRefusalPreconditionFailed FollowUpFilingRefusalReason = "precondition_failed"
)

// AllFollowUpFilingRefusalReasons is the single registration point for the
// refusal reason.
var AllFollowUpFilingRefusalReasons = []FollowUpFilingRefusalReason{
	FollowUpFilingRefusalDefiniteRejection, FollowUpFilingRefusalRetryBoundSpent,
	FollowUpFilingRefusalPreconditionFailed,
}

func (r FollowUpFilingRefusalReason) valid() bool {
	switch r {
	case FollowUpFilingRefusalDefiniteRejection, FollowUpFilingRefusalRetryBoundSpent,
		FollowUpFilingRefusalPreconditionFailed:
		return true
	default:
		return false
	}
}

// ClosureProvenance is the trust a source-issue-closure proposal's target
// earns, fixed by plan §5.13: verified when the daemon itself bound the issue
// subject, recommended when a same-repository target came from a client-supplied
// source the daemon cannot independently re-derive. The zero value is invalid.
type ClosureProvenance string

const (
	ClosureProvenanceVerified    ClosureProvenance = "verified"
	ClosureProvenanceRecommended ClosureProvenance = "recommended"
)

// AllClosureProvenances is the single registration point for closure provenance.
var AllClosureProvenances = []ClosureProvenance{ClosureProvenanceVerified, ClosureProvenanceRecommended}

func (p ClosureProvenance) valid() bool {
	switch p {
	case ClosureProvenanceVerified, ClosureProvenanceRecommended:
		return true
	default:
		return false
	}
}

// ClosureFlagOrigin records which mechanism produced a source-issue-closure
// proposal: propose_site when the inference site emitted the flag;
// daemon_fallback when the daemon minted a durable resolve-false proposal
// because the site or its admission failed (plan §5.13, #1419); or
// policy_default when the default policy (gates.source_issue_closure off) set
// the flag itself and the site was not asked, which always resolves (#3023).
// The zero value is invalid.
type ClosureFlagOrigin string

const (
	ClosureFlagOriginProposeSite    ClosureFlagOrigin = "propose_site"
	ClosureFlagOriginDaemonFallback ClosureFlagOrigin = "daemon_fallback"
	ClosureFlagOriginPolicyDefault  ClosureFlagOrigin = "policy_default"
)

// AllClosureFlagOrigins is the single registration point for the flag origin.
var AllClosureFlagOrigins = []ClosureFlagOrigin{
	ClosureFlagOriginProposeSite, ClosureFlagOriginDaemonFallback, ClosureFlagOriginPolicyDefault,
}

func (o ClosureFlagOrigin) valid() bool {
	switch o {
	case ClosureFlagOriginProposeSite, ClosureFlagOriginDaemonFallback, ClosureFlagOriginPolicyDefault:
		return true
	default:
		return false
	}
}

// ClosureApprovalActor records who recorded a source-issue-closure approval: a
// human deciding the effect_proposal attention item, or the project's policy
// actor approving at publication when the human gate is off (plan revision 68,
// #1487). It does not change what an approval authorizes (the five-field merge
// binding is unchanged); it names the recorder so the publisher can mark the
// Source issue line and so the store's second-actor rule can refuse a second
// recorder for one instance. The zero value is invalid.
type ClosureApprovalActor string

const (
	ClosureApprovalActorHuman  ClosureApprovalActor = "human"
	ClosureApprovalActorPolicy ClosureApprovalActor = "policy"
)

// AllClosureApprovalActors is the single registration point for the actor.
var AllClosureApprovalActors = []ClosureApprovalActor{ClosureApprovalActorHuman, ClosureApprovalActorPolicy}

func (a ClosureApprovalActor) valid() bool {
	switch a {
	case ClosureApprovalActorHuman, ClosureApprovalActorPolicy:
		return true
	default:
		return false
	}
}

// ProposalAdmissionSource identifies the durable occurrence identity supplied
// at proposal admission. Semantic proposal content is deliberately absent.
type ProposalAdmissionSource string

const (
	ProposalSourceUpstreamEvent ProposalAdmissionSource = "upstream_event"
	ProposalSourceClientCommand ProposalAdmissionSource = "client_command"
	ProposalSourceRunEmission   ProposalAdmissionSource = "run_emission"
	// ProposalSourceUpkeepRefusal keys an adoption card by the upkeep refusal
	// record it answers, so one refusal admits one card however often
	// upkeep reruns.
	ProposalSourceUpkeepRefusal ProposalAdmissionSource = "upkeep_refusal"
)

// AllProposalAdmissionSources is the single registration point for sources.
var AllProposalAdmissionSources = []ProposalAdmissionSource{
	ProposalSourceUpstreamEvent, ProposalSourceClientCommand, ProposalSourceRunEmission,
	ProposalSourceUpkeepRefusal,
}

func (s ProposalAdmissionSource) valid() bool {
	switch s {
	case ProposalSourceUpstreamEvent, ProposalSourceClientCommand, ProposalSourceRunEmission,
		ProposalSourceUpkeepRefusal:
		return true
	default:
		return false
	}
}

// TaskProposalIntent is the bounded action requested by task_proposal. The
// daemon resolves the opaque subject into display facts; arbitrary event text
// never enters the parameter object.
type TaskProposalIntent string

const TaskProposalIntentImplement TaskProposalIntent = "implement_subject"

var AllTaskProposalIntents = []TaskProposalIntent{TaskProposalIntentImplement}

func (i TaskProposalIntent) valid() bool {
	switch i {
	case TaskProposalIntentImplement:
		return true
	default:
		return false
	}
}

// HealthPosture declares whether an open system_health item blocks unrelated
// unattended admission or is an advisory observation (plan §4). The posture
// is explicit so omission never silently chooses either safety behavior.
type HealthPosture string

const (
	HealthPostureBlocking HealthPosture = "blocking"
	HealthPostureAdvisory HealthPosture = "advisory"
)

// AllHealthPostures lists every valid HealthPosture.
var AllHealthPostures = []HealthPosture{HealthPostureBlocking, HealthPostureAdvisory}

func (p HealthPosture) valid() bool {
	switch p {
	case HealthPostureBlocking, HealthPostureAdvisory:
		return true
	default:
		return false
	}
}

// DisplayNameSource records whether a human-readable label came from a
// daemon-known name or is an explicit identifier fallback.
type DisplayNameSource string

const (
	DisplayNameSourceName          DisplayNameSource = "name"
	DisplayNameSourceIdentifier    DisplayNameSource = "identifier"
	DisplayNameSourceOperator      DisplayNameSource = "operator"
	DisplayNameSourceAgent         DisplayNameSource = "agent"
	DisplayNameSourceSpecification DisplayNameSource = "specification"
	// DisplayNameSourceIssue is an issue-backed task's source issue title.
	DisplayNameSourceIssue DisplayNameSource = "issue"
)

// AllDisplayNameSources lists every valid DisplayNameSource.
var AllDisplayNameSources = []DisplayNameSource{
	DisplayNameSourceName,
	DisplayNameSourceIdentifier,
	DisplayNameSourceOperator,
	DisplayNameSourceAgent,
	DisplayNameSourceSpecification,
	DisplayNameSourceIssue,
}

func (s DisplayNameSource) valid() bool {
	switch s {
	case DisplayNameSourceName, DisplayNameSourceIdentifier, DisplayNameSourceOperator, DisplayNameSourceAgent, DisplayNameSourceSpecification,
		DisplayNameSourceIssue:
		return true
	default:
		return false
	}
}

// CommandKind discriminates a ClientCommand's payload (plan §5.14). A decision
// command decides an attention item (domain.Command); a submit_task command
// creates or fetches a task from source text (domain.TaskSubmission, plan
// §5.11). The four operator commands record a CommandReceipt. The wire
// contract keys a command_id uniquely across kinds.
type CommandKind string

const (
	CommandKindDecision          CommandKind = "decision"
	CommandKindSubmitTask        CommandKind = "submit_task"
	CommandKindStopTask          CommandKind = "stop_task"
	CommandKindRefreshUsage      CommandKind = "refresh_usage"
	CommandKindReassignCollector CommandKind = "reassign_collector"
	CommandKindChangeTaskLine    CommandKind = "change_task_line"
	CommandKindSetRoutingPolicy  CommandKind = "set_routing_policy"
	CommandKindMoveParkedTask    CommandKind = "move_parked_task"
	CommandKindSetWorkflowPolicy CommandKind = "set_workflow_policy"
	// CommandKindSendWriterMessage sends text to a running cordoned writer;
	// it records an OperatorMessage, not a CommandReceipt.
	CommandKindSendWriterMessage CommandKind = "send_writer_message"
)

// AllCommandKinds lists every valid CommandKind; it is the single registration
// point a new kind is added to.
var AllCommandKinds = []CommandKind{
	CommandKindDecision,
	CommandKindSubmitTask,
	CommandKindStopTask,
	CommandKindRefreshUsage,
	CommandKindReassignCollector,
	CommandKindChangeTaskLine,
	CommandKindSetRoutingPolicy,
	CommandKindMoveParkedTask,
	CommandKindSetWorkflowPolicy,
	CommandKindSendWriterMessage,
}

func (k CommandKind) valid() bool {
	switch k {
	case CommandKindDecision, CommandKindSubmitTask, CommandKindStopTask, CommandKindRefreshUsage,
		CommandKindReassignCollector, CommandKindChangeTaskLine, CommandKindSetRoutingPolicy,
		CommandKindMoveParkedTask, CommandKindSetWorkflowPolicy, CommandKindSendWriterMessage:
		return true
	default:
		return false
	}
}

// BlockedWaitKind identifies the authority a blocked card was waiting on.
// It is retired with AttentionBlocked and stays for closed items.
type BlockedWaitKind string

const (
	BlockedWaitSpecApproval   BlockedWaitKind = "spec_approval"
	BlockedWaitPRChecks       BlockedWaitKind = "pr_checks"
	BlockedWaitExternalReview BlockedWaitKind = "external_review"
)

// AllBlockedWaitKinds lists every valid BlockedWaitKind.
var AllBlockedWaitKinds = []BlockedWaitKind{
	BlockedWaitSpecApproval,
	BlockedWaitPRChecks,
	BlockedWaitExternalReview,
}

func (k BlockedWaitKind) valid() bool {
	switch k {
	case BlockedWaitSpecApproval, BlockedWaitPRChecks, BlockedWaitExternalReview:
		return true
	default:
		return false
	}
}

// AnswerRoute says where a human's answer to an implementation-stage
// agent_question goes: back to the implementer against the unchanged
// specification, or to the specifier as request-changes feedback.
type AnswerRoute string

const (
	AnswerRouteRetryImplementation AnswerRoute = "retry_implementation"
	AnswerRouteReviseSpecification AnswerRoute = "revise_specification"
)

// AllAnswerRoutes lists every valid AnswerRoute.
var AllAnswerRoutes = []AnswerRoute{
	AnswerRouteRetryImplementation,
	AnswerRouteReviseSpecification,
}

func (r AnswerRoute) valid() bool {
	switch r {
	case AnswerRouteRetryImplementation, AnswerRouteReviseSpecification:
		return true
	default:
		return false
	}
}

// BlockedKind classifies why the implementer stopped instead of producing a
// candidate. Each kind names what the answer has to change; the decisions
// carried beside it enumerate the choices.
type BlockedKind string

const (
	BlockedKindSpecificationContradiction BlockedKind = "specification_contradiction"
	BlockedKindOwnerDecision              BlockedKind = "owner_decision"
	BlockedKindScopeExpansion             BlockedKind = "scope_expansion"
	BlockedKindCapabilityUnavailable      BlockedKind = "capability_unavailable"
	BlockedKindCommitPlanCollision        BlockedKind = "commit_plan_collision"
)

// AllBlockedKinds lists every valid BlockedKind.
var AllBlockedKinds = []BlockedKind{
	BlockedKindSpecificationContradiction,
	BlockedKindOwnerDecision,
	BlockedKindScopeExpansion,
	BlockedKindCapabilityUnavailable,
	BlockedKindCommitPlanCollision,
}

func (k BlockedKind) valid() bool {
	switch k {
	case BlockedKindSpecificationContradiction, BlockedKindOwnerDecision, BlockedKindScopeExpansion,
		BlockedKindCapabilityUnavailable, BlockedKindCommitPlanCollision:
		return true
	default:
		return false
	}
}

// ImpairedCapability identifies the operator capability a health diagnostic
// degrades. None represents a diagnostic with no current capability impact.
type ImpairedCapability string

const (
	ImpairedCapabilityUnattendedAdmission ImpairedCapability = "unattended_admission"
	ImpairedCapabilityRunVisibility       ImpairedCapability = "run_visibility"
	// #nosec G101 -- this is a public capability enum value, not credential material.
	ImpairedCapabilityAgentCredential ImpairedCapability = "agent_credential"
	ImpairedCapabilityNone            ImpairedCapability = "none"
)

// AllImpairedCapabilities lists every valid ImpairedCapability.
var AllImpairedCapabilities = []ImpairedCapability{
	ImpairedCapabilityUnattendedAdmission,
	ImpairedCapabilityRunVisibility,
	ImpairedCapabilityAgentCredential,
	ImpairedCapabilityNone,
}

func (c ImpairedCapability) valid() bool {
	switch c {
	case ImpairedCapabilityUnattendedAdmission, ImpairedCapabilityRunVisibility,
		ImpairedCapabilityAgentCredential, ImpairedCapabilityNone:
		return true
	default:
		return false
	}
}

// TrustRule identifies a definitive publication rule that can produce a
// publish_blocked item without a RunHoldReason variant.
type TrustRule string

const (
	TrustRuleRecipeUnapproved   TrustRule = "recipe_unapproved"
	TrustRuleVerificationFailed TrustRule = "verification_failed"
	TrustRuleTrustProfileDrift  TrustRule = "trust_profile_drift"
	TrustRuleTargetBaseAdvanced TrustRule = "target_base_advanced"
)

// AllTrustRules lists every valid TrustRule.
var AllTrustRules = []TrustRule{
	TrustRuleRecipeUnapproved,
	TrustRuleVerificationFailed,
	TrustRuleTrustProfileDrift,
	TrustRuleTargetBaseAdvanced,
}

func (r TrustRule) valid() bool {
	switch r {
	case TrustRuleRecipeUnapproved, TrustRuleVerificationFailed,
		TrustRuleTrustProfileDrift, TrustRuleTargetBaseAdvanced:
		return true
	default:
		return false
	}
}

// SubjectType is what an AttentionItem is about (plan §4).
type SubjectType string

const (
	SubjectRun           SubjectType = "run"
	SubjectTask          SubjectType = "task"
	SubjectProposalBatch SubjectType = "proposal_batch"
	SubjectProject       SubjectType = "project"
	SubjectSystem        SubjectType = "system"
)

// AllSubjectTypes lists every valid SubjectType.
var AllSubjectTypes = []SubjectType{SubjectRun, SubjectTask, SubjectProposalBatch, SubjectProject, SubjectSystem}

func (t SubjectType) valid() bool {
	switch t {
	case SubjectRun, SubjectTask, SubjectProposalBatch, SubjectProject, SubjectSystem:
		return true
	default:
		return false
	}
}

// ProducerClass records who produced an artifact (plan §5.15 rule 2). Only
// verifier and daemon artifacts may enter evidence; agent artifacts are claims.
type ProducerClass string

const (
	ProducerVerifier ProducerClass = "verifier"
	ProducerAgent    ProducerClass = "agent"
	ProducerDaemon   ProducerClass = "daemon"
)

// AllProducerClasses lists every valid ProducerClass.
var AllProducerClasses = []ProducerClass{ProducerVerifier, ProducerAgent, ProducerDaemon}

func (c ProducerClass) valid() bool {
	switch c {
	case ProducerVerifier, ProducerAgent, ProducerDaemon:
		return true
	default:
		return false
	}
}

// StageName is the closed vocabulary of workflow-definition stages consumed
// by the specifier and later workflow dispatch (plan §5.4, §5.12). Persisted
// Stage.Name remains string-typed for compatibility with the Phase 1A engine's
// narrower and internal stage names.
type StageName string

const (
	StageNameSpecification  StageName = "specification"
	StageNameImplementation StageName = "implementation"
	StageNameReview         StageName = "review"
	StageNameVerification   StageName = "verification"
)

// AllStageNames lists every valid StageName.
var AllStageNames = []StageName{
	StageNameSpecification, StageNameImplementation, StageNameReview, StageNameVerification,
}

func (n StageName) valid() bool {
	switch n {
	case StageNameSpecification, StageNameImplementation, StageNameReview, StageNameVerification:
		return true
	default:
		return false
	}
}

// AttemptPurpose names why the daemon started one specification invocation
// (#3044). The engine decides it at dispatch from the transition
// verifySpecificationChain authenticated, so it reports an existing check and
// grants nothing. Attempts of other stages, and attempts recorded before the
// field existed, carry none.
type AttemptPurpose string

const (
	// AttemptPurposeFirstDraft is an ordinary specification run's first
	// iteration.
	AttemptPurposeFirstDraft AttemptPurpose = "first_draft"
	// AttemptPurposeResearchContinuation follows an invocation whose
	// research request the daemon fetched.
	AttemptPurposeResearchContinuation AttemptPurpose = "research_continuation"
	// AttemptPurposeQuestionAnswer follows the operator's answer to the
	// specifier's question.
	AttemptPurposeQuestionAnswer AttemptPurpose = "question_answer"
	// AttemptPurposeDiscussionReply answers a Discuss message on the
	// approval card.
	AttemptPurposeDiscussionReply AttemptPurpose = "discussion_reply"
	// AttemptPurposeRevision follows a request for changes on the approval
	// card, or opens a revision campaign that revises an approved
	// specification.
	AttemptPurposeRevision AttemptPurpose = "revision"
	// AttemptPurposeRetry follows the operator's retry of an invocation that
	// ended failed, canceled, or lost.
	AttemptPurposeRetry AttemptPurpose = "retry"
)

// AllAttemptPurposes lists every valid AttemptPurpose.
var AllAttemptPurposes = []AttemptPurpose{
	AttemptPurposeFirstDraft, AttemptPurposeResearchContinuation, AttemptPurposeQuestionAnswer,
	AttemptPurposeDiscussionReply, AttemptPurposeRevision, AttemptPurposeRetry,
}

func (p AttemptPurpose) valid() bool {
	switch p {
	case AttemptPurposeFirstDraft, AttemptPurposeResearchContinuation, AttemptPurposeQuestionAnswer,
		AttemptPurposeDiscussionReply, AttemptPurposeRevision, AttemptPurposeRetry:
		return true
	default:
		return false
	}
}

// RoleName is the closed role list of plan §5.13: one agent activity, finer
// than a stage, owning one lineup line and one prompt (§5.4, Roles and Launch
// Shapes). The list grows only by plan revision. Verification is an engine
// job and never a role, so it is not a member. The researcher (plan revision
// 76) joins through #1656; until then a researcher lineup key fails closed
// like any unknown role. The triager (plan revision 106) is a member with no
// site until the triage unit builds one.
type RoleName string

const (
	RoleSpecifier           RoleName = "specifier"
	RoleImplementer         RoleName = "implementer"
	RoleRemediator          RoleName = "remediator"
	RoleReviewer            RoleName = "reviewer"
	RoleShadowReviewer      RoleName = "shadow_reviewer"
	RoleDiagnostic          RoleName = "diagnostic"
	RoleTaskNamer           RoleName = "task_namer"
	RolePublicationAuthor   RoleName = "publication_author"
	RoleFindingClassifier   RoleName = "finding_classifier"
	RoleFindingAdjudicator  RoleName = "finding_adjudicator"
	RoleDriftAuditor        RoleName = "drift_auditor"
	RoleAttentionDiscussion RoleName = "attention_discussion"
	RoleBriefer             RoleName = "briefer"
	RoleTriager             RoleName = "triager"
)

// AllRoleNames lists every valid RoleName; it is the single registration
// point. A new role is one entry here plus the dispatch switches in role.go.
var AllRoleNames = []RoleName{
	RoleSpecifier, RoleImplementer, RoleRemediator, RoleReviewer, RoleShadowReviewer,
	RoleDiagnostic, RoleTaskNamer, RolePublicationAuthor, RoleFindingClassifier,
	RoleFindingAdjudicator, RoleDriftAuditor, RoleAttentionDiscussion, RoleBriefer,
	RoleTriager,
}

func (r RoleName) valid() bool {
	switch r {
	case RoleSpecifier, RoleImplementer, RoleRemediator, RoleReviewer, RoleShadowReviewer,
		RoleDiagnostic, RoleTaskNamer, RolePublicationAuthor, RoleFindingClassifier,
		RoleFindingAdjudicator, RoleDriftAuditor, RoleAttentionDiscussion, RoleBriefer, RoleTriager:
		return true
	default:
		return false
	}
}

// LaunchShape is which of the two §5.4 launch shapes a role's agent runs
// under: a ward role has tools or a workspace and runs the stage launch in
// the ward; a wardless role has neither and runs the call launch on the host.
type LaunchShape string

const (
	LaunchShapeWard     LaunchShape = "ward"
	LaunchShapeWardless LaunchShape = "wardless"
)

// AllLaunchShapes lists every valid LaunchShape.
var AllLaunchShapes = []LaunchShape{LaunchShapeWard, LaunchShapeWardless}

func (s LaunchShape) valid() bool {
	switch s {
	case LaunchShapeWard, LaunchShapeWardless:
		return true
	default:
		return false
	}
}

// ArtifactKind is the closed vocabulary of persisted artifact roles. It
// includes the Phase 1A production roles, existing persisted evidence roles,
// and the research/specification outputs needed by the 1B specifier.
type ArtifactKind string

const (
	ArtifactKindSpecification      ArtifactKind = "specification"
	ArtifactKindResearch           ArtifactKind = "research"
	ArtifactKindPolicy             ArtifactKind = "policy"
	ArtifactKindEvidence           ArtifactKind = "evidence"
	ArtifactKindImage              ArtifactKind = "image"
	ArtifactKindVerificationReport ArtifactKind = "verification_report"
	ArtifactKindCommandTranscript  ArtifactKind = "command_transcript"
	ArtifactKindVerifyLog          ArtifactKind = "verify_log"
	ArtifactKindLicenseScan        ArtifactKind = "license_scan"
)

// AllArtifactKinds lists every valid ArtifactKind.
var AllArtifactKinds = []ArtifactKind{
	ArtifactKindSpecification, ArtifactKindResearch, ArtifactKindPolicy,
	ArtifactKindEvidence, ArtifactKindImage, ArtifactKindVerificationReport,
	ArtifactKindCommandTranscript, ArtifactKindVerifyLog, ArtifactKindLicenseScan,
}

func (k ArtifactKind) valid() bool {
	switch k {
	case ArtifactKindSpecification, ArtifactKindResearch, ArtifactKindPolicy,
		ArtifactKindEvidence, ArtifactKindImage, ArtifactKindVerificationReport,
		ArtifactKindCommandTranscript, ArtifactKindVerifyLog, ArtifactKindLicenseScan:
		return true
	default:
		return false
	}
}

// InitiatorType identifies how a workflow definition admits a new unit. Scan
// remains Phase 2 and is deliberately absent until a concrete consumer lands.
type InitiatorType string

const (
	InitiatorTypeManual InitiatorType = "manual"
	InitiatorTypeLabel  InitiatorType = "label"
)

// AllInitiatorTypes lists every valid InitiatorType.
var AllInitiatorTypes = []InitiatorType{InitiatorTypeManual, InitiatorTypeLabel}

func (t InitiatorType) valid() bool {
	switch t {
	case InitiatorTypeManual, InitiatorTypeLabel:
		return true
	default:
		return false
	}
}

// InitiatorMode is the label-intake admission posture. Propose is the
// conservative default; auto_start is an explicit recorded preset override.
type InitiatorMode string

const (
	InitiatorModePropose   InitiatorMode = "propose"
	InitiatorModeAutoStart InitiatorMode = "auto_start"
)

// AllInitiatorModes lists every valid InitiatorMode.
var AllInitiatorModes = []InitiatorMode{InitiatorModePropose, InitiatorModeAutoStart}

func (m InitiatorMode) valid() bool {
	switch m {
	case InitiatorModePropose, InitiatorModeAutoStart:
		return true
	default:
		return false
	}
}

// AgentVendor names the vendor-native instruction mechanism one admitted
// stage uses. The vocabulary is intentionally independent of the execution
// driver set: adding a vendor also adds its exact delivery binding and
// conformance proof rather than silently treating vendors as equivalent.
type AgentVendor string

const (
	AgentVendorClaude      AgentVendor = "claude"
	AgentVendorCodex       AgentVendor = "codex"
	AgentVendorAntigravity AgentVendor = "antigravity"
)

// AllAgentVendors lists every valid AgentVendor.
var AllAgentVendors = []AgentVendor{AgentVendorClaude, AgentVendorCodex, AgentVendorAntigravity}

func (v AgentVendor) valid() bool {
	switch v {
	case AgentVendorClaude, AgentVendorCodex, AgentVendorAntigravity:
		return true
	default:
		return false
	}
}

// VendorInstructionDelivery names how a daemon-composed instruction bundle
// reaches a vendor-native instruction surface. AppendFile preserves the
// vendor's built-in authority and adds the digest-bound file alongside it;
// replace-authority configuration is deliberately not part of the vocabulary.
type VendorInstructionDelivery string

const (
	VendorInstructionDeliveryAppendFile VendorInstructionDelivery = "append_file"
)

// AllVendorInstructionDeliveries lists every valid VendorInstructionDelivery.
var AllVendorInstructionDeliveries = []VendorInstructionDelivery{
	VendorInstructionDeliveryAppendFile,
}

func (d VendorInstructionDelivery) valid() bool {
	switch d {
	case VendorInstructionDeliveryAppendFile:
		return true
	default:
		return false
	}
}

// ClaimMediaType names the renderable media type of a text claim's inline
// content (plan §9's summary carrier). The set is deliberately closed to
// seconds-readable prose: images and other binary artifacts stay on the
// referenced-attachment path, never inline.
type ClaimMediaType string

const (
	MediaTypeTextPlain    ClaimMediaType = "text/plain"
	MediaTypeTextMarkdown ClaimMediaType = "text/markdown"
)

// AllClaimMediaTypes lists every valid ClaimMediaType.
var AllClaimMediaTypes = []ClaimMediaType{MediaTypeTextPlain, MediaTypeTextMarkdown}

func (t ClaimMediaType) valid() bool {
	switch t {
	case MediaTypeTextPlain, MediaTypeTextMarkdown:
		return true
	default:
		return false
	}
}

// EvidenceMediaType is the daemon-validated media type carried on every synced
// evidence and claim reference (plan §5.15 rule 3). The daemon validates
// magic/type/size, so this is a fact clients read directly rather than infer
// from a fetch. The set is closed: it is the union of the run-evidence types
// the verifier and engine producers emit (application/json, text/plain,
// text/markdown) and the agent-claim types the importer admits (the opaque
// image set, application/jsonl, text/markdown). The zero value is invalid, and
// adding a member is a contract change (a closed client enum rejects an unknown
// value). It overlaps ClaimMediaType by string value but is a distinct type
// because it also names binary image types that never ride inline.
type EvidenceMediaType string

const (
	EvidenceMediaImagePNG         EvidenceMediaType = "image/png"
	EvidenceMediaImageJPEG        EvidenceMediaType = "image/jpeg"
	EvidenceMediaImageGIF         EvidenceMediaType = "image/gif"
	EvidenceMediaImageWEBP        EvidenceMediaType = "image/webp"
	EvidenceMediaTextPlain        EvidenceMediaType = "text/plain"
	EvidenceMediaTextMarkdown     EvidenceMediaType = "text/markdown"
	EvidenceMediaApplicationJSON  EvidenceMediaType = "application/json"
	EvidenceMediaApplicationJSONL EvidenceMediaType = "application/jsonl"
)

// AllEvidenceMediaTypes is the single registration point for evidence media
// types.
var AllEvidenceMediaTypes = []EvidenceMediaType{
	EvidenceMediaImagePNG, EvidenceMediaImageJPEG, EvidenceMediaImageGIF,
	EvidenceMediaImageWEBP, EvidenceMediaTextPlain, EvidenceMediaTextMarkdown,
	EvidenceMediaApplicationJSON, EvidenceMediaApplicationJSONL,
}

func (t EvidenceMediaType) valid() bool {
	switch t {
	case EvidenceMediaImagePNG, EvidenceMediaImageJPEG, EvidenceMediaImageGIF,
		EvidenceMediaImageWEBP, EvidenceMediaTextPlain, EvidenceMediaTextMarkdown,
		EvidenceMediaApplicationJSON, EvidenceMediaApplicationJSONL:
		return true
	default:
		return false
	}
}

// EvidenceSource names which sync-contract container an evidence reference
// rides in: run for every artifact in an item's evidence_snapshot, claim for
// every entry in agent_claims (plan §5.15 rule 2). Domain validation pins the
// value to its container, so a decoded reference cannot mislabel its channel.
// The zero value is invalid.
type EvidenceSource string

const (
	EvidenceSourceRun   EvidenceSource = "run"
	EvidenceSourceClaim EvidenceSource = "claim"
)

// AllEvidenceSources is the single registration point for evidence sources.
var AllEvidenceSources = []EvidenceSource{EvidenceSourceRun, EvidenceSourceClaim}

func (s EvidenceSource) valid() bool {
	switch s {
	case EvidenceSourceRun, EvidenceSourceClaim:
		return true
	default:
		return false
	}
}

// EvidenceAvailability is the daemon read-time fact of whether the bytes the
// digest names are in the blob store. available means present; bytes_absent
// means the digest is held but the bytes are not (so a fetch would 404). It is
// recomputed by the sync projection from the blob store immediately before
// serialization, on the same re-gate pattern as publish_eligible: a persisted
// value is never trusted for the wire. The zero value is invalid.
type EvidenceAvailability string

const (
	EvidenceAvailable   EvidenceAvailability = "available"
	EvidenceBytesAbsent EvidenceAvailability = "bytes_absent"
)

// AllEvidenceAvailabilities is the single registration point for evidence
// availabilities.
var AllEvidenceAvailabilities = []EvidenceAvailability{EvidenceAvailable, EvidenceBytesAbsent}

func (a EvidenceAvailability) valid() bool {
	switch a {
	case EvidenceAvailable, EvidenceBytesAbsent:
		return true
	default:
		return false
	}
}

// HeadBinding records how an artifact's provenance relates to repository head
// (plan §5.15 rule 2). Head-bound evidence is produced against a specific
// candidate head and is invalidated by a remediation head; head-independent
// evidence is intentionally decoupled from head and survives a remediation.
// There is no zero-value member: the empty string is invalid, so an omitted or
// unknown binding is never silently read as independence.
type HeadBinding string

const (
	HeadBound       HeadBinding = "head_bound"
	HeadIndependent HeadBinding = "head_independent"
)

// AllHeadBindings lists every valid HeadBinding.
var AllHeadBindings = []HeadBinding{HeadBound, HeadIndependent}

func (b HeadBinding) valid() bool {
	switch b {
	case HeadBound, HeadIndependent:
		return true
	default:
		return false
	}
}

// DeliveryStatus is the honest lifecycle of one notification attempt (plan §4,
// decision 11). A channel provider's acceptance is never called "delivered":
// this vocabulary deliberately has no such member, and nothing maps to it.
type DeliveryStatus string

const (
	DeliverySubmitted       DeliveryStatus = "submitted"
	DeliveryChannelAccepted DeliveryStatus = "channel_accepted"
	DeliveryOpened          DeliveryStatus = "opened"
)

// AllDeliveryStatuses lists every valid DeliveryStatus.
var AllDeliveryStatuses = []DeliveryStatus{DeliverySubmitted, DeliveryChannelAccepted, DeliveryOpened}

func (s DeliveryStatus) valid() bool {
	switch s {
	case DeliverySubmitted, DeliveryChannelAccepted, DeliveryOpened:
		return true
	default:
		return false
	}
}

// DeviceStatus is a paired device's access state (plan §5.14). Revocation
// stops future access only and is terminal: a revoked device never returns to
// active (deviceStatusSuccessors), so its recorded command results survive
// (§5.14 test 16); regaining access is a new pairing, hence a new device.
type DeviceStatus string

const (
	DeviceActive  DeviceStatus = "active"
	DeviceRevoked DeviceStatus = "revoked"
)

// AllDeviceStatuses lists every valid DeviceStatus.
var AllDeviceStatuses = []DeviceStatus{DeviceActive, DeviceRevoked}

func (s DeviceStatus) valid() bool {
	switch s {
	case DeviceActive, DeviceRevoked:
		return true
	default:
		return false
	}
}

// ConnectionMode is how a client reaches the daemon, as a pairing-time
// display fact (plan §5.14 pairing facts): loopback when the daemon's
// listener is bound to a loopback address, tailscale when it is bound to a
// Tailscale-owned address, the only two listeners freesided admits. The
// daemon derives it from its bound listener once at start; it is a fact
// about reachability, not a trust decision, and a relay mode arrives with
// the §5.19 relay rather than here. The zero value is invalid.
type ConnectionMode string

const (
	ConnectionLoopback  ConnectionMode = "loopback"
	ConnectionTailscale ConnectionMode = "tailscale"
)

// AllConnectionModes lists every valid ConnectionMode.
var AllConnectionModes = []ConnectionMode{ConnectionLoopback, ConnectionTailscale}

func (m ConnectionMode) valid() bool {
	switch m {
	case ConnectionLoopback, ConnectionTailscale:
		return true
	default:
		return false
	}
}

// DeviceScope is the authority a pairing grants the new device (plan §5.14).
// There is no device role model today, so the vocabulary has one member:
// operator, the operator's full authority over this daemon (every
// ClientCommand), revocable from the host. It is named so the pairing
// surface can state what is being granted, and so a narrower scope has a
// registered place to land. The zero value is invalid.
type DeviceScope string

// DeviceScopeOperator grants the operator's full authority over the daemon.
const DeviceScopeOperator DeviceScope = "operator"

// AllDeviceScopes lists every valid DeviceScope.
var AllDeviceScopes = []DeviceScope{DeviceScopeOperator}

func (s DeviceScope) valid() bool {
	switch s {
	case DeviceScopeOperator:
		return true
	default:
		return false
	}
}

// DeviceCredentialKind is the stored shape of a paired device's credential
// (plan §5.14): the digest of an issued bearer token, or the device's public
// key. The vocabulary deliberately has no plaintext member, so a reusable
// secret is unrepresentable in storage. Both plan-sanctioned shapes are
// registered; v1 pairing issues only hashed bearer tokens.
type DeviceCredentialKind string

const (
	CredentialHash      DeviceCredentialKind = "credential_hash" //nolint:gosec // enum token naming a storage shape, not a credential
	CredentialPublicKey DeviceCredentialKind = "device_public_key"
)

// AllDeviceCredentialKinds lists every valid DeviceCredentialKind.
var AllDeviceCredentialKinds = []DeviceCredentialKind{CredentialHash, CredentialPublicKey}

func (k DeviceCredentialKind) valid() bool {
	switch k {
	case CredentialHash, CredentialPublicKey:
		return true
	default:
		return false
	}
}

// InterruptionClass tags an AttentionItem for the interruption budget: a
// planned gate versus an exceptional interruption whose rate is a tracked
// health metric (plan §3.2).
type InterruptionClass string

const (
	InterruptionPlannedGate InterruptionClass = "planned_gate"
	InterruptionExceptional InterruptionClass = "exceptional"
)

// AllInterruptionClasses lists every valid InterruptionClass.
var AllInterruptionClasses = []InterruptionClass{InterruptionPlannedGate, InterruptionExceptional}

func (c InterruptionClass) valid() bool {
	switch c {
	case InterruptionPlannedGate, InterruptionExceptional:
		return true
	default:
		return false
	}
}

// Action is one decision a user can be offered on an item; an item's
// requested_decision is the set of actions offered (plan §4 Actions). The
// per-type default action set is signet policy, not domain vocabulary, so it
// lives with the attention service; this enum is only the union of tokens.
type Action string

const (
	ActionApprove                  Action = "approve"
	ActionRequestChanges           Action = "request_changes"
	ActionDiscuss                  Action = "discuss"
	ActionStop                     Action = "stop"
	ActionFinishNow                Action = "finish_now"
	ActionApplyThenFinish          Action = "apply_then_finish"
	ActionContinueUnderPolicy      Action = "continue_under_policy"
	ActionConvertToPolicy          Action = "convert_to_policy"
	ActionRetry                    Action = "retry"
	ActionRetryWithCapability      Action = "retry_with_capabilities"
	ActionAnswerAndRetry           Action = "answer_and_retry"
	ActionAnswerWithoutRetry       Action = "answer_without_retry"
	ActionRerunTrustEvaluation     Action = "rerun_trust_evaluation"
	ActionInspectTrustFailure      Action = "inspect_trust_failure"
	ActionOpenPR                   Action = "open_pr"
	ActionReturnToAgent            Action = "return_to_agent"
	ActionMarkSeen                 Action = "mark_seen"
	ActionDismiss                  Action = "dismiss"
	ActionStart                    Action = "start"
	ActionStartWithChanges         Action = "start_with_changes"
	ActionApproveWithChanges       Action = "approve_with_changes"
	ActionDecline                  Action = "decline"
	ActionSnooze                   Action = "snooze"
	ActionAcknowledge              Action = "acknowledge"
	ActionRunDoctor                Action = "run_doctor"
	ActionStopUnattended           Action = "stop_unattended"
	ActionResumeUnattended         Action = "resume_unattended"
	ActionRecoverReview            Action = "recover_review"
	ActionAdoptReviewConfiguration Action = "adopt_review_configuration"
	ActionResolveReenrollment      Action = "resolve_reenrollment"
	ActionAcceptRecommendedRoute   Action = "accept_recommended_route"
	ActionChooseAlternativeRoute   Action = "choose_alternative_route"
	ActionAdjudicateFindings       Action = "adjudicate_findings"
	ActionRetryWithAlternateAgent  Action = "retry_with_alternate_agent"
	ActionDeclareHostLost          Action = "declare_host_lost"
)

// AllActions lists every valid Action.
var AllActions = []Action{
	ActionApprove, ActionRequestChanges, ActionDiscuss, ActionStop,
	ActionFinishNow, ActionApplyThenFinish, ActionContinueUnderPolicy, ActionConvertToPolicy,
	ActionRetry, ActionRetryWithCapability,
	ActionAnswerAndRetry, ActionAnswerWithoutRetry,
	ActionRerunTrustEvaluation, ActionInspectTrustFailure,
	ActionOpenPR, ActionReturnToAgent, ActionMarkSeen, ActionDismiss,
	ActionStart, ActionStartWithChanges, ActionApproveWithChanges, ActionDecline, ActionSnooze,
	ActionAcknowledge, ActionRunDoctor, ActionStopUnattended,
	ActionResumeUnattended, ActionRecoverReview, ActionAdoptReviewConfiguration,
	ActionResolveReenrollment, ActionAcceptRecommendedRoute, ActionChooseAlternativeRoute, ActionAdjudicateFindings,
	ActionRetryWithAlternateAgent, ActionDeclareHostLost,
}

func (a Action) valid() bool {
	switch a {
	case ActionApprove, ActionRequestChanges, ActionDiscuss, ActionStop,
		ActionFinishNow, ActionApplyThenFinish, ActionContinueUnderPolicy, ActionConvertToPolicy,
		ActionRetry, ActionRetryWithCapability,
		ActionAnswerAndRetry, ActionAnswerWithoutRetry,
		ActionRerunTrustEvaluation, ActionInspectTrustFailure,
		ActionOpenPR, ActionReturnToAgent, ActionMarkSeen, ActionDismiss,
		ActionStart, ActionStartWithChanges, ActionApproveWithChanges, ActionDecline, ActionSnooze,
		ActionAcknowledge, ActionRunDoctor, ActionStopUnattended,
		ActionResumeUnattended, ActionRecoverReview, ActionAdoptReviewConfiguration,
		ActionResolveReenrollment, ActionAcceptRecommendedRoute, ActionChooseAlternativeRoute, ActionAdjudicateFindings,
		ActionRetryWithAlternateAgent, ActionDeclareHostLost:
		return true
	default:
		return false
	}
}

// RecommendationSource identifies the authority behind a recommendation.
// The zero value is invalid by design.
type RecommendationSource string

const (
	RecommendationDaemonPolicy  RecommendationSource = "daemon_policy"
	RecommendationAgentJudgment RecommendationSource = "agent_judgment"
	RecommendationProjectPolicy RecommendationSource = "project_policy"
)

// AllRecommendationSources is the single registration point for recommendation
// authority kinds.
var AllRecommendationSources = []RecommendationSource{
	RecommendationDaemonPolicy, RecommendationAgentJudgment, RecommendationProjectPolicy,
}

func (s RecommendationSource) valid() bool {
	switch s {
	case RecommendationDaemonPolicy, RecommendationAgentJudgment, RecommendationProjectPolicy:
		return true
	default:
		return false
	}
}

// JudgmentSite identifies a declared daemon-side judgment site (plan §5.13).
// Phase 1 registers only the finding adjudicator.
type JudgmentSite string

const (
	JudgmentSiteFindingAdjudicator JudgmentSite = "finding_adjudicator"
	JudgmentSiteTaskNamer          JudgmentSite = "task_namer"
)

// AllJudgmentSites is the single registration point for judgment sites.
var AllJudgmentSites = []JudgmentSite{JudgmentSiteFindingAdjudicator, JudgmentSiteTaskNamer}

func (s JudgmentSite) valid() bool {
	switch s {
	case JudgmentSiteFindingAdjudicator, JudgmentSiteTaskNamer:
		return true
	default:
		return false
	}
}

// ComprehensionEventKind is one typed decision-path event the clients emit
// (plan §8, §9). The six kinds are the only comprehension events collected;
// events are tied to §9's specific measures, never an unrestricted clickstream.
// The zero value is invalid by design.
type ComprehensionEventKind string

const (
	ComprehensionCardOpened                ComprehensionEventKind = "card_opened"
	ComprehensionDrillDownOpened           ComprehensionEventKind = "drill_down_opened"
	ComprehensionDetailsOpenedBeforeActing ComprehensionEventKind = "details_opened_before_acting"
	ComprehensionActionTaken               ComprehensionEventKind = "action_taken"
	ComprehensionRecommendationOverride    ComprehensionEventKind = "recommendation_override"
	ComprehensionNotDecidableHereShown     ComprehensionEventKind = "not_decidable_here_shown"
)

// AllComprehensionEventKinds is the single registration point for comprehension
// event kinds.
var AllComprehensionEventKinds = []ComprehensionEventKind{
	ComprehensionCardOpened, ComprehensionDrillDownOpened,
	ComprehensionDetailsOpenedBeforeActing, ComprehensionActionTaken,
	ComprehensionRecommendationOverride, ComprehensionNotDecidableHereShown,
}

func (k ComprehensionEventKind) valid() bool {
	switch k {
	case ComprehensionCardOpened, ComprehensionDrillDownOpened,
		ComprehensionDetailsOpenedBeforeActing, ComprehensionActionTaken,
		ComprehensionRecommendationOverride, ComprehensionNotDecidableHereShown:
		return true
	default:
		return false
	}
}

// Priority orders competing items. Provisional (plan §4 names the field but
// enumerates no members); flagged for spine review, tightened by a later
// kind:contract change.
type Priority string

const (
	PriorityLow    Priority = "low"
	PriorityNormal Priority = "normal"
	PriorityHigh   Priority = "high"
	PriorityUrgent Priority = "urgent"
)

// AllPriorities lists every valid Priority.
var AllPriorities = []Priority{PriorityLow, PriorityNormal, PriorityHigh, PriorityUrgent}

func (p Priority) valid() bool {
	switch p {
	case PriorityLow, PriorityNormal, PriorityHigh, PriorityUrgent:
		return true
	default:
		return false
	}
}

// ItemStatus is an AttentionItem's lifecycle state (plan §4 lifecycle:
// approvals supersede, resolutions transition). Every status except open is
// terminal: itemStatusSuccessors admits no move out of resolved, superseded,
// dismissed, or expired. Provisional member set; flagged for spine review.
type ItemStatus string

const (
	StatusOpen       ItemStatus = "open"
	StatusResolved   ItemStatus = "resolved"
	StatusSuperseded ItemStatus = "superseded"
	StatusDismissed  ItemStatus = "dismissed"
	StatusExpired    ItemStatus = "expired"
)

// AllItemStatuses lists every valid ItemStatus.
var AllItemStatuses = []ItemStatus{StatusOpen, StatusResolved, StatusSuperseded, StatusDismissed, StatusExpired}

func (s ItemStatus) valid() bool {
	switch s {
	case StatusOpen, StatusResolved, StatusSuperseded, StatusDismissed, StatusExpired:
		return true
	default:
		return false
	}
}

// ConclusionCause says why an attention item left open: an accepted client
// decision, or one of the daemon's own closes. It is recorded once, on the
// transition that closes the item (Conclusion).
type ConclusionCause string

const (
	ConcludedByDecision     ConclusionCause = "decision"
	ConcludedByExpiry       ConclusionCause = "expired"
	ConcludedBySupersession ConclusionCause = "superseded"
	ConcludedByDaemon       ConclusionCause = "resolved_by_daemon"
)

// AllConclusionCauses lists every valid ConclusionCause.
var AllConclusionCauses = []ConclusionCause{ConcludedByDecision, ConcludedByExpiry, ConcludedBySupersession, ConcludedByDaemon}

func (c ConclusionCause) valid() bool {
	switch c {
	case ConcludedByDecision, ConcludedByExpiry, ConcludedBySupersession, ConcludedByDaemon:
		return true
	default:
		return false
	}
}

// admits reports whether an item closed for this cause may carry status. A
// decision closes to whatever its action's outcome is (a request_changes
// supersedes, a dismiss dismisses); each daemon cause names exactly one status.
func (c ConclusionCause) admits(status ItemStatus) bool {
	switch c {
	case ConcludedByDecision:
		return status == StatusResolved || status == StatusDismissed || status == StatusSuperseded
	case ConcludedByExpiry:
		return status == StatusExpired
	case ConcludedBySupersession:
		return status == StatusSuperseded
	case ConcludedByDaemon:
		return status == StatusResolved
	}
	return false
}

// SensitivityClass is an artifact's confidentiality tier (plan §5.15 provenance,
// §5.10/§5.14 high-sensitivity handling). Provisional member set; flagged for
// spine review.
type SensitivityClass string

const (
	SensitivityNormal    SensitivityClass = "normal"
	SensitivitySensitive SensitivityClass = "sensitive"
	SensitivityHigh      SensitivityClass = "high_sensitivity"
)

// AllSensitivityClasses lists every valid SensitivityClass.
var AllSensitivityClasses = []SensitivityClass{SensitivityNormal, SensitivitySensitive, SensitivityHigh}

func (c SensitivityClass) valid() bool {
	switch c {
	case SensitivityNormal, SensitivitySensitive, SensitivityHigh:
		return true
	default:
		return false
	}
}

// sensitivityRank orders the classes from least to most restrictive: normal <
// sensitive < high_sensitivity. An invalid class ranks above every valid one so
// a comparison that reaches an unexpected value fails closed (treated as more
// restrictive than anything valid). The switch dispatches over the ordering and
// so omits default; the trailing return covers the invalid zero value.
func (c SensitivityClass) sensitivityRank() int {
	switch c {
	case SensitivityNormal:
		return 0
	case SensitivitySensitive:
		return 1
	case SensitivityHigh:
		return 2
	}
	return int(^uint(0) >> 1)
}

// MoreRestrictiveThan reports whether c is a strictly more restrictive
// sensitivity class than other, in the order normal < sensitive <
// high_sensitivity. An invalid class is treated as more restrictive than any
// valid one, so a gate written as "evidence class no more restrictive than the
// authoring class" (!evidence.MoreRestrictiveThan(authoring)) fails closed on a
// corrupt or unknown value. The store publication-authoring gate uses this, and
// #1418 reuses it for its input filter (it cannot edit domain).
func (c SensitivityClass) MoreRestrictiveThan(other SensitivityClass) bool {
	return c.sensitivityRank() > other.sensitivityRank()
}

// Author is who wrote a conversation Message (plan §5.14). Provisional member
// set; flagged for spine review.
type Author string

const (
	AuthorUser   Author = "user"
	AuthorAgent  Author = "agent"
	AuthorDaemon Author = "daemon"
)

// AllAuthors lists every valid Author.
var AllAuthors = []Author{AuthorUser, AuthorAgent, AuthorDaemon}

func (a Author) valid() bool {
	switch a {
	case AuthorUser, AuthorAgent, AuthorDaemon:
		return true
	default:
		return false
	}
}

// ConversationStatus is where a conversation sits in its request/response
// cycle: awaiting_agent between a committed discuss and the accepted agent
// completion, idle otherwise. It exists on the wire so a status change reaches
// clients whose message cursor is already past every stored sequence (plan
// §5.14 test 12) — status is not carried by message sequence. Provisional
// member set; flagged for spine review.
type ConversationStatus string

const (
	ConversationIdle          ConversationStatus = "idle"
	ConversationAwaitingAgent ConversationStatus = "awaiting_agent"
)

// AllConversationStatuses lists every valid ConversationStatus.
var AllConversationStatuses = []ConversationStatus{ConversationIdle, ConversationAwaitingAgent}

func (s ConversationStatus) valid() bool {
	switch s {
	case ConversationIdle, ConversationAwaitingAgent:
		return true
	default:
		return false
	}
}

// ProvenanceSource records where a resolved-policy key came from: a preset
// default, an explicit override, or a Workflow settings layer, general or
// project (plan §3.2, §5.12 per-key provenance).
type ProvenanceSource string

const (
	ProvenancePreset   ProvenanceSource = "preset"
	ProvenanceOverride ProvenanceSource = "override"
	// ProvenanceGeneral and ProvenanceProject mark a workflow policy key set
	// at that layer of the store (WorkflowPolicyLayers); the digest is the
	// setting revision's.
	ProvenanceGeneral ProvenanceSource = "general"
	ProvenanceProject ProvenanceSource = "project"
)

// AllProvenanceSources lists every valid ProvenanceSource.
var AllProvenanceSources = []ProvenanceSource{ProvenancePreset, ProvenanceOverride, ProvenanceGeneral, ProvenanceProject}

func (s ProvenanceSource) valid() bool {
	switch s {
	case ProvenancePreset, ProvenanceOverride, ProvenanceGeneral, ProvenanceProject:
		return true
	default:
		return false
	}
}

// PRExecutionMode is how repository automation may execute pull-request code
// under the automation trust profile (plan §5.5): audited same-repo CI,
// fork-style untrusted execution, or local-only (no hosted PR execution).
type PRExecutionMode string

const (
	PRExecutionAuditedSameRepo PRExecutionMode = "audited_same_repo"
	PRExecutionForkUntrusted   PRExecutionMode = "fork_untrusted"
	PRExecutionLocalOnly       PRExecutionMode = "local_only"
)

// AllPRExecutionModes lists every valid PRExecutionMode.
var AllPRExecutionModes = []PRExecutionMode{
	PRExecutionAuditedSameRepo, PRExecutionForkUntrusted, PRExecutionLocalOnly,
}

func (m PRExecutionMode) valid() bool {
	switch m {
	case PRExecutionAuditedSameRepo, PRExecutionForkUntrusted, PRExecutionLocalOnly:
		return true
	default:
		return false
	}
}

// AutomationChangePolicy is the trust profile's stance on candidate changes
// to automation-control paths (plan §5.5). block is the default: such a
// change is refused at import and routes through the control-plane change
// process. advisory is the opt-in only a profile review sets: the change
// publishes with an advisory finding the human sees before merging. The
// stance is read only from the digest-bound profile
// (ControlPlaneCategory.AdvisoryUnder), never from a stored finding.
type AutomationChangePolicy string

const (
	// AutomationChangesBlocked blocks candidate automation-control changes
	// in the ordinary workflow.
	AutomationChangesBlocked AutomationChangePolicy = "block"
	// AutomationChangesAdvisory publishes candidate automation-control
	// changes with an advisory finding instead of refusing them.
	AutomationChangesAdvisory AutomationChangePolicy = "advisory"
)

// AllAutomationChangePolicies lists every valid AutomationChangePolicy.
var AllAutomationChangePolicies = []AutomationChangePolicy{
	AutomationChangesBlocked, AutomationChangesAdvisory,
}

func (p AutomationChangePolicy) valid() bool {
	switch p {
	case AutomationChangesBlocked, AutomationChangesAdvisory:
		return true
	default:
		return false
	}
}

// TokenPermissionsMode is the effective GITHUB_TOKEN permission posture of
// PR-triggered jobs (plan §5.5): what the profile requires, and what a
// workflow audit observed. read_write exists so an audit can represent a
// drifted, more-permissive reality; a profile naming it is a deliberate,
// human-approved posture, never a default.
type TokenPermissionsMode string

const (
	TokenPermissionsReadOnly  TokenPermissionsMode = "read_only"
	TokenPermissionsReadWrite TokenPermissionsMode = "read_write"
)

// AllTokenPermissionsModes lists every valid TokenPermissionsMode.
var AllTokenPermissionsModes = []TokenPermissionsMode{
	TokenPermissionsReadOnly, TokenPermissionsReadWrite,
}

func (m TokenPermissionsMode) valid() bool {
	switch m {
	case TokenPermissionsReadOnly, TokenPermissionsReadWrite:
		return true
	default:
		return false
	}
}

// ReviewMode is the production review binding approved for the repository
// (plan §5.5, §7). GitHub-native review is observation-only evidence and is
// deliberately absent from this authority vocabulary.
type ReviewMode string

const (
	ReviewFreesideInvoked ReviewMode = "freeside_invoked"
)

// AllReviewModes lists every valid ReviewMode.
var AllReviewModes = []ReviewMode{ReviewFreesideInvoked}

func (m ReviewMode) valid() bool {
	switch m {
	case ReviewFreesideInvoked:
		return true
	default:
		return false
	}
}

// ExternalReviewForge names the code host an external reviewer's account
// lives on (plan §5.19). It scopes the account ID: an ID is unique only
// within one forge.
type ExternalReviewForge string

const (
	ExternalReviewForgeGitHub ExternalReviewForge = "github"
)

// AllExternalReviewForges lists every valid ExternalReviewForge.
var AllExternalReviewForges = []ExternalReviewForge{ExternalReviewForgeGitHub}

func (f ExternalReviewForge) valid() bool {
	switch f {
	case ExternalReviewForgeGitHub:
		return true
	default:
		return false
	}
}

// FindingProvenanceClass marks a finding that did not come from a
// Freeside-invoked review (plan §5.19). external_untrusted is the only
// member: the finding is quarantined from every review-requirement gate, and
// whether it may trigger anything is decided against the trust profile at
// read time, never recorded here.
type FindingProvenanceClass string

const (
	FindingProvenanceExternalUntrusted FindingProvenanceClass = "external_untrusted"
)

// AllFindingProvenanceClasses lists every valid FindingProvenanceClass.
var AllFindingProvenanceClasses = []FindingProvenanceClass{FindingProvenanceExternalUntrusted}

func (c FindingProvenanceClass) valid() bool {
	switch c {
	case FindingProvenanceExternalUntrusted:
		return true
	default:
		return false
	}
}

// ExternalReviewAuthority is what the owner lets an allowlisted external
// reviewer do (plan §5.19). drive_round is the only member: that reviewer's
// findings may start a review round. An unlisted identity drives nothing, so
// there is no weaker member for it.
type ExternalReviewAuthority string

const (
	ExternalReviewDriveRound ExternalReviewAuthority = "drive_round"
)

// AllExternalReviewAuthorities lists every valid ExternalReviewAuthority.
var AllExternalReviewAuthorities = []ExternalReviewAuthority{ExternalReviewDriveRound}

func (a ExternalReviewAuthority) valid() bool {
	switch a {
	case ExternalReviewDriveRound:
		return true
	default:
		return false
	}
}

// IssueCommentWorkflowChange names how an observed issue_comment workflow
// differs from the approved set. The zero value is invalid by design.
type IssueCommentWorkflowChange string

const (
	// IssueCommentWorkflowUnaccepted: the profile does not accept the
	// comment operation, whatever the audit observed.
	IssueCommentWorkflowUnaccepted IssueCommentWorkflowChange = "unaccepted"
	// IssueCommentWorkflowAdded: observed but not in the approved set.
	IssueCommentWorkflowAdded IssueCommentWorkflowChange = "added"
	// IssueCommentWorkflowRemoved: in the approved set but not observed.
	IssueCommentWorkflowRemoved IssueCommentWorkflowChange = "removed"
	// IssueCommentWorkflowChanged: in both, with a different closure digest.
	IssueCommentWorkflowChanged IssueCommentWorkflowChange = "changed"
)

// AllIssueCommentWorkflowChanges lists every valid IssueCommentWorkflowChange.
var AllIssueCommentWorkflowChanges = []IssueCommentWorkflowChange{
	IssueCommentWorkflowUnaccepted, IssueCommentWorkflowAdded,
	IssueCommentWorkflowRemoved, IssueCommentWorkflowChanged,
}

func (c IssueCommentWorkflowChange) valid() bool {
	switch c {
	case IssueCommentWorkflowUnaccepted, IssueCommentWorkflowAdded,
		IssueCommentWorkflowRemoved, IssueCommentWorkflowChanged:
		return true
	default:
		return false
	}
}

// ReviewOutcome is the result of one completed, exact-base/head review pass.
// The zero value is invalid by design.
type ReviewOutcome string

const (
	ReviewClean    ReviewOutcome = "clean"
	ReviewFindings ReviewOutcome = "findings"
)

// AllReviewOutcomes lists every valid ReviewOutcome.
var AllReviewOutcomes = []ReviewOutcome{ReviewClean, ReviewFindings}

func (o ReviewOutcome) valid() bool {
	switch o {
	case ReviewClean, ReviewFindings:
		return true
	default:
		return false
	}
}

// FindingSeverity is the priority domain of one raw review finding, ordered
// P0 (most severe) through P3. The zero value is invalid by design; a Finding
// may carry no severity (the native ingest observes third-party comments with
// no priority badge), but a non-empty severity must be a valid member.
type FindingSeverity string

const (
	FindingSeverityP0 FindingSeverity = "P0"
	FindingSeverityP1 FindingSeverity = "P1"
	FindingSeverityP2 FindingSeverity = "P2"
	FindingSeverityP3 FindingSeverity = "P3"
)

// AllFindingSeverities lists every valid FindingSeverity in severity order.
var AllFindingSeverities = []FindingSeverity{
	FindingSeverityP0, FindingSeverityP1, FindingSeverityP2, FindingSeverityP3,
}

func (s FindingSeverity) valid() bool {
	switch s {
	case FindingSeverityP0, FindingSeverityP1, FindingSeverityP2, FindingSeverityP3:
		return true
	default:
		return false
	}
}

// ReviewDisposition is the remediation result for one raw review finding in
// one review round. It is separate from FindingDisposition, which is the
// publication-gate stance over importer and verifier candidate findings.
type ReviewDisposition string

const (
	ReviewDispositionFixed    ReviewDisposition = "fixed"
	ReviewDispositionDeclined ReviewDisposition = "declined"
	ReviewDispositionDeferred ReviewDisposition = "deferred"
)

// AllReviewDispositions lists every valid ReviewDisposition.
var AllReviewDispositions = []ReviewDisposition{
	ReviewDispositionFixed, ReviewDispositionDeclined, ReviewDispositionDeferred,
}

func (d ReviewDisposition) valid() bool {
	switch d {
	case ReviewDispositionFixed, ReviewDispositionDeclined, ReviewDispositionDeferred:
		return true
	default:
		return false
	}
}

// ReviewFailureClass routes a review invocation that did not produce a
// result. Transient failures retry with backoff, configuration and quota
// failures become durable attention, and contradictions fail loudly.
type ReviewFailureClass string

const (
	ReviewFailureTransient     ReviewFailureClass = "transient"
	ReviewFailureConfiguration ReviewFailureClass = "configuration"
	ReviewFailureQuota         ReviewFailureClass = "quota"
	ReviewFailureContradiction ReviewFailureClass = "contradiction"
)

// AllReviewFailureClasses lists every valid ReviewFailureClass.
var AllReviewFailureClasses = []ReviewFailureClass{
	ReviewFailureTransient,
	ReviewFailureConfiguration,
	ReviewFailureQuota,
	ReviewFailureContradiction,
}

func (c ReviewFailureClass) valid() bool {
	switch c {
	case ReviewFailureTransient, ReviewFailureConfiguration,
		ReviewFailureQuota, ReviewFailureContradiction:
		return true
	default:
		return false
	}
}

// FailureCause maps the review-only class onto the shared cause axis. The
// class mixes axes (transient is a disposition, contradiction a trust
// outcome), so the mapping is lossy by design: transient positively
// identified operational I/O or the provider's default terminal, and
// provider_unavailable is the nearest cause. The engine's review routing
// still switches on the class itself.
func (c ReviewFailureClass) FailureCause() FailureCause {
	switch c {
	case ReviewFailureTransient:
		return FailureCauseProviderUnavailable
	case ReviewFailureConfiguration:
		return FailureCauseInvalidConfiguration
	case ReviewFailureQuota:
		return FailureCauseQuota
	case ReviewFailureContradiction:
		return FailureCauseContractContradiction
	}
	return FailureCauseUnknown
}

// CommitPlanMode gates commit-plan import per repository (plan §5.5, §5.6):
// under single_commit, the conservative default, a present plan is never
// decoded or honored and its presence surfaces as a notice; under
// plan_preferred a valid plan structures a non-empty import, with the
// enumerated agent-caused rejections falling back to one clean commit plus a
// notice. There is no zero-value member: the empty string is invalid, so a
// profile must record an explicit owner choice. The import behavior itself
// is #212's; this type is the digest-bound policy key.
type CommitPlanMode string

const (
	CommitPlanSingleCommit  CommitPlanMode = "single_commit"
	CommitPlanPlanPreferred CommitPlanMode = "plan_preferred"
)

// AllCommitPlanModes lists every valid CommitPlanMode.
var AllCommitPlanModes = []CommitPlanMode{CommitPlanSingleCommit, CommitPlanPlanPreferred}

func (m CommitPlanMode) valid() bool {
	switch m {
	case CommitPlanSingleCommit, CommitPlanPlanPreferred:
		return true
	default:
		return false
	}
}

// MessageRuleset names a built-in versioned commit-message screening ruleset
// (plan §5.5, §5.6): the automation-control corpus that publishing messages
// are screened against under plan_preferred. AllMessageRulesets is the
// built-in registry the profile's message_ruleset identifier validates
// against when the profile is reviewed; an unknown identifier fails closed
// there, and V1 deliberately has no extension surface and no import-time
// fallback. The ruleset content (the screening corpus) lives with the
// screening implementation (#212); this identifier is the digest-bound
// policy key that pins which corpus version the owner approved.
type MessageRuleset string

const (
	// MessageRulesetGitHub1 is the built-in GitHub ruleset, version 1:
	// forge close keywords, CI-skip directives, identity and attestation
	// trailers, and the daemon's reserved provenance trailer key.
	MessageRulesetGitHub1 MessageRuleset = "github/1"
)

// AllMessageRulesets is the built-in ruleset registry, the single place a
// new ruleset version is registered.
var AllMessageRulesets = []MessageRuleset{MessageRulesetGitHub1}

func (r MessageRuleset) valid() bool {
	switch r {
	case MessageRulesetGitHub1:
		return true
	default:
		return false
	}
}

// IssueTextRuleset names a built-in versioned ruleset for screening agent
// text that the daemon writes into a GitHub issue (plan §5.17), on the
// MessageRuleset pattern. A proposal records the ruleset each text field was
// screened under, and an identifier outside AllIssueTextRulesets fails closed.
// The ruleset content lives with the screening implementation
// (internal/publicationtext); this identifier is the digest-bound key that
// pins which version screened the text.
type IssueTextRuleset string

const (
	// IssueTextRulesetGitHubIssue1 is the built-in GitHub issue ruleset,
	// version 1: everything the publication prose screen rejects, plus every
	// @name token and every line that opens with a / command.
	IssueTextRulesetGitHubIssue1 IssueTextRuleset = "github-issue/1"
)

// AllIssueTextRulesets is the built-in issue-text ruleset registry, the
// single place a new ruleset version is registered.
var AllIssueTextRulesets = []IssueTextRuleset{IssueTextRulesetGitHubIssue1}

func (r IssueTextRuleset) valid() bool {
	switch r {
	case IssueTextRulesetGitHubIssue1:
		return true
	default:
		return false
	}
}

// CommitPlanNoticeReason classifies the daemon-derived commit-plan notice
// (plan §5.6): the fact, carried on an attention item, that the reserved
// plan channel was consumed without a plan structuring the import. It is
// informational surfacing, not a publication-gate finding (contrast
// CandidateFindingClass): the import it describes still produced a
// candidate. absent, structural, and screening name the plan_preferred
// fallback classes on a non-empty import; present_but_not_honored records a
// present plan consumed but not used, under single_commit or on a
// zero-change plan_preferred import. The reason is derived by the daemon,
// which observed absence or classified an enumerated rejection itself, and
// is never supplied by the workspace. Emission is #212's; this vocabulary
// is the contract surface it emits into.
type CommitPlanNoticeReason string

const (
	CommitPlanNoticeAbsent               CommitPlanNoticeReason = "absent"
	CommitPlanNoticeStructural           CommitPlanNoticeReason = "structural"
	CommitPlanNoticeScreening            CommitPlanNoticeReason = "screening"
	CommitPlanNoticePresentButNotHonored CommitPlanNoticeReason = "present_but_not_honored"
)

// AllCommitPlanNoticeReasons lists every valid CommitPlanNoticeReason.
var AllCommitPlanNoticeReasons = []CommitPlanNoticeReason{
	CommitPlanNoticeAbsent, CommitPlanNoticeStructural,
	CommitPlanNoticeScreening, CommitPlanNoticePresentButNotHonored,
}

func (r CommitPlanNoticeReason) valid() bool {
	switch r {
	case CommitPlanNoticeAbsent, CommitPlanNoticeStructural,
		CommitPlanNoticeScreening, CommitPlanNoticePresentButNotHonored:
		return true
	default:
		return false
	}
}

// CandidateFindingClass is the trust class of one candidate policy finding
// (plan §5.6, §5.8), the axis the publication gate dispatches on. It is
// deliberately coarser than the package-local finding kinds the importer and
// verifier emit: those map into a class via CandidateFinding.Kind without
// this package enumerating them.
type CandidateFindingClass string

const (
	// FindingClassControlPlane: the candidate touches §5.8 control-plane
	// content (see ControlPlaneCategory). Non-waivable (plan §3.1).
	FindingClassControlPlane CandidateFindingClass = "control_plane"
	// FindingClassImportIntegrity: the repo-change channel's content could
	// not be faithfully represented (non-regular entries, invalid paths,
	// omitted blobs and peers). §5.6 admits regular files only and §3.1
	// makes artifact-integrity failure non-waivable: malformed channel
	// content is never a risk a decision record can accept.
	FindingClassImportIntegrity CandidateFindingClass = "import_integrity"
	// FindingClassRepoChangePolicy: an ordinary repo-change policy finding
	// (allowlist, size, collision and peers). Waivable by a trusted
	// decision record.
	FindingClassRepoChangePolicy CandidateFindingClass = "repo_change_policy"
	// FindingClassSecret: a secret-scan finding (§5.4). Non-waivable
	// (plan §3.1).
	FindingClassSecret CandidateFindingClass = "secret"
)

// AllCandidateFindingClasses lists every valid CandidateFindingClass.
var AllCandidateFindingClasses = []CandidateFindingClass{
	FindingClassControlPlane, FindingClassImportIntegrity,
	FindingClassRepoChangePolicy, FindingClassSecret,
}

func (c CandidateFindingClass) valid() bool {
	switch c {
	case FindingClassControlPlane, FindingClassImportIntegrity,
		FindingClassRepoChangePolicy, FindingClassSecret:
		return true
	default:
		return false
	}
}

// ControlPlaneCategory is the complete §5.8 control-plane content class: the
// six categories of trusted configuration an ordinary candidate must never
// modify, enforced independently of ordinary path allowlists.
type ControlPlaneCategory string

const (
	ControlPlaneWorkflowConfiguration ControlPlaneCategory = "workflow_configuration"
	ControlPlanePromptsAndPolicy      ControlPlaneCategory = "prompts_and_policy"
	ControlPlaneEgressAndTrust        ControlPlaneCategory = "egress_and_trust_profiles"
	ControlPlaneVerificationRecipes   ControlPlaneCategory = "verification_recipes"
	ControlPlaneMaterialityRules      ControlPlaneCategory = "materiality_rules"
	ControlPlaneReviewerInstructions  ControlPlaneCategory = "reviewer_instructions"
)

// AllControlPlaneCategories lists every valid ControlPlaneCategory.
var AllControlPlaneCategories = []ControlPlaneCategory{
	ControlPlaneWorkflowConfiguration, ControlPlanePromptsAndPolicy,
	ControlPlaneEgressAndTrust, ControlPlaneVerificationRecipes,
	ControlPlaneMaterialityRules, ControlPlaneReviewerInstructions,
}

func (c ControlPlaneCategory) valid() bool {
	switch c {
	case ControlPlaneWorkflowConfiguration, ControlPlanePromptsAndPolicy,
		ControlPlaneEgressAndTrust, ControlPlaneVerificationRecipes,
		ControlPlaneMaterialityRules, ControlPlaneReviewerInstructions:
		return true
	default:
		return false
	}
}

// FindingDisposition is a finding's effective publication stance: blocking
// until a trusted decision record waives it, and waivable only for classes
// plan §3.1 does not name non-waivable. Advisory is the third stance: the
// finding is surfaced to the human and never blocks, carries no waiver, and
// is valid only for a control-plane category that some profile stance makes
// advisory (ControlPlaneCategory.AdvisoryUnder; plan §5.8, revision 42, and
// §5.5). It is policy the emitting gate assigns from the bound profile, never
// a decision record.
type FindingDisposition string

const (
	DispositionBlocking FindingDisposition = "blocking"
	DispositionWaived   FindingDisposition = "waived"
	DispositionAdvisory FindingDisposition = "advisory"
)

// AllFindingDispositions lists every valid FindingDisposition.
var AllFindingDispositions = []FindingDisposition{
	DispositionBlocking, DispositionWaived, DispositionAdvisory,
}

func (d FindingDisposition) valid() bool {
	switch d {
	case DispositionBlocking, DispositionWaived, DispositionAdvisory:
		return true
	default:
		return false
	}
}

// CandidateFindingOrigin is which trusted stage observed the finding: the
// hostile import of the candidate change set, or the clean verification run
// (plan §5.6).
type CandidateFindingOrigin string

const (
	FindingOriginImport       CandidateFindingOrigin = "import"
	FindingOriginVerification CandidateFindingOrigin = "verification"
)

// AllCandidateFindingOrigins lists every valid CandidateFindingOrigin.
var AllCandidateFindingOrigins = []CandidateFindingOrigin{
	FindingOriginImport, FindingOriginVerification,
}

func (o CandidateFindingOrigin) valid() bool {
	switch o {
	case FindingOriginImport, FindingOriginVerification:
		return true
	default:
		return false
	}
}

// VerificationOutcome is the overall result of the clean verification run a
// candidate authorization binds (plan §5.6). The tokens mirror the verifier's
// own outcome vocabulary so the mapping is the identity.
type VerificationOutcome string

const (
	VerificationPassed VerificationOutcome = "passed"
	VerificationFailed VerificationOutcome = "failed"
)

// AllVerificationOutcomes lists every valid VerificationOutcome.
var AllVerificationOutcomes = []VerificationOutcome{VerificationPassed, VerificationFailed}

func (o VerificationOutcome) valid() bool {
	switch o {
	case VerificationPassed, VerificationFailed:
		return true
	default:
		return false
	}
}

// OperatingMode is the posture a run executes under (plan §5.7).
// attended_dev allows a weaker runner class and disables auto-start,
// automatic publication, and unattended escalation; unattended requires full
// conformance, and a durable record of which mode admitted a run is what
// later audit reads.
type OperatingMode string

const (
	ModeAttendedDev OperatingMode = "attended_dev"
	ModeUnattended  OperatingMode = "unattended"
)

// AllOperatingModes lists every valid OperatingMode.
var AllOperatingModes = []OperatingMode{ModeAttendedDev, ModeUnattended}

func (m OperatingMode) valid() bool {
	switch m {
	case ModeAttendedDev, ModeUnattended:
		return true
	default:
		return false
	}
}

// CredentialMode is the provider-credential containment a run declares and
// records (plan §5.4). subscription_contained is the Phase 1 default;
// api_key_isolated lands in Phase 2; local_trusted is permitted only for
// explicitly trusted inputs.
type CredentialMode string

const (
	CredentialSubscriptionContained CredentialMode = "subscription_contained"
	CredentialAPIKeyIsolated        CredentialMode = "api_key_isolated"
	CredentialLocalTrusted          CredentialMode = "local_trusted"
)

// AllCredentialModes lists every valid CredentialMode.
var AllCredentialModes = []CredentialMode{
	CredentialSubscriptionContained, CredentialAPIKeyIsolated, CredentialLocalTrusted,
}

func (m CredentialMode) valid() bool {
	switch m {
	case CredentialSubscriptionContained, CredentialAPIKeyIsolated, CredentialLocalTrusted:
		return true
	default:
		return false
	}
}

// EgressProfile is the network exposure a stage runs under, assigned by
// control-plane policy above the credential-mode floor (plan §5.4).
// provider_only is the default; provider_registry is opt-in per project
// policy and adds only that policy's declared set of public package-registry
// authorities, consumed read-only (RegistrySet), so it is its own risk class
// rather than a narrower provider_web_read; provider_web_read is a materially
// wider credential-exfiltration exposure and requires an explicit record of
// it, which is why the profile is part of the durable admission record;
// clean_verification is the plan's no-network verification profile.
// host_open is a cordoned run's profile (§5.4, §5.7 Cordoned Runs): the
// writer runs as a host process with the host's network, so nothing narrows
// its egress until a cordon network rule does. The host_ profiles belong to
// the cordoned class only; the ward enforces none of them.
type EgressProfile string

const (
	EgressProviderOnly      EgressProfile = "provider_only"
	EgressProviderRegistry  EgressProfile = "provider_registry"
	EgressProviderWebRead   EgressProfile = "provider_web_read"
	EgressCleanVerification EgressProfile = "clean_verification"
	EgressHostOpen          EgressProfile = "host_open"
)

// AllEgressProfiles lists every valid EgressProfile.
var AllEgressProfiles = []EgressProfile{
	EgressProviderOnly, EgressProviderRegistry, EgressProviderWebRead, EgressCleanVerification,
	EgressHostOpen,
}

func (p EgressProfile) valid() bool {
	switch p {
	case EgressProviderOnly, EgressProviderRegistry, EgressProviderWebRead, EgressCleanVerification,
		EgressHostOpen:
		return true
	default:
		return false
	}
}

// hostNetwork reports whether p is a host_ profile: the run has the host's
// network rather than a ward-enforced one, so only a cordoned admission may
// record it.
func (p EgressProfile) hostNetwork() bool {
	switch p {
	case EgressHostOpen:
		return true
	default:
		return false
	}
}

// RefreshStrategy is how an AuthIdentity's provider credential is refreshed
// (plan §5.4). The plan names the field without enumerating its members;
// these are the two the Phase 1A surface distinguishes (the daemon drives a
// refresh itself, or something outside the daemon owns it). Widening the
// vocabulary is a kind:contract change.
type RefreshStrategy string

const (
	RefreshOnDemand RefreshStrategy = "refresh_on_demand"
	RefreshExternal RefreshStrategy = "refresh_external"
)

// AllRefreshStrategies lists every valid RefreshStrategy.
var AllRefreshStrategies = []RefreshStrategy{RefreshOnDemand, RefreshExternal}

func (s RefreshStrategy) valid() bool {
	switch s {
	case RefreshOnDemand, RefreshExternal:
		return true
	default:
		return false
	}
}

// AuthProvider is the provider an AuthIdentity, and the UsagePool it draws
// on, belongs to (plan §5.4). The string values are what the auth_identities
// and usage_pools rows store, in the provider column and the body, so a
// member's value never changes. Widening the vocabulary is a kind:contract
// change.
type AuthProvider string

const (
	AuthProviderClaude AuthProvider = "claude"
	AuthProviderOpenAI AuthProvider = "openai"
	AuthProviderGoogle AuthProvider = "google"
)

// AllAuthProviders lists every valid AuthProvider.
var AllAuthProviders = []AuthProvider{AuthProviderClaude, AuthProviderOpenAI, AuthProviderGoogle}

func (p AuthProvider) valid() bool {
	switch p {
	case AuthProviderClaude, AuthProviderOpenAI, AuthProviderGoogle:
		return true
	default:
		return false
	}
}

// IntakeOccurrenceState is the observed presence/lifecycle of one labeled-issue
// intake occurrence (plan §5.12 label intake). present and absent are the
// label's observed presence; closed is the issue's terminal close. The zero
// value "" is invalid by design. Transitions are constrained by
// CanTransitionTo: once absent (the label was observed gone) or closed the
// occurrence never returns to present — a reappearing label is a new
// occurrence, allocated under the next ordinal.
type IntakeOccurrenceState string

const (
	IntakeOccurrencePresent IntakeOccurrenceState = "present"
	IntakeOccurrenceAbsent  IntakeOccurrenceState = "absent"
	IntakeOccurrenceClosed  IntakeOccurrenceState = "closed"
)

// AllIntakeOccurrenceStates is the single registration point for the states.
var AllIntakeOccurrenceStates = []IntakeOccurrenceState{
	IntakeOccurrencePresent, IntakeOccurrenceAbsent, IntakeOccurrenceClosed,
}

func (s IntakeOccurrenceState) valid() bool {
	switch s {
	case IntakeOccurrencePresent, IntakeOccurrenceAbsent, IntakeOccurrenceClosed:
		return true
	default:
		return false
	}
}

// IntakeStartRefusalReason names why a start was refused for an occurrence and
// the item was left as an ordinary proposal (plan §5.12). Each is a durable,
// re-readable fact recorded on the occurrence row. The zero value "" is
// invalid by design.
type IntakeStartRefusalReason string

const (
	// IntakeRefusalWIPCapExhausted: the project is at or over its recorded
	// run-level WIP cap.
	IntakeRefusalWIPCapExhausted IntakeStartRefusalReason = "wip_cap_exhausted"
	// IntakeRefusalModeNotAuthorized: auto_start was requested without the
	// explicit override provenance the mode key requires.
	IntakeRefusalModeNotAuthorized IntakeStartRefusalReason = "mode_not_authorized"
	// IntakeRefusalSubjectInputMissing: a bound specification/start input is
	// absent (project, declaration, or policy artifact gone).
	IntakeRefusalSubjectInputMissing IntakeStartRefusalReason = "subject_input_missing"
	// IntakeRefusalSubjectInputStale: a bound input exists but no longer
	// matches the digest read at admission (policy artifact superseded).
	IntakeRefusalSubjectInputStale IntakeStartRefusalReason = "subject_input_stale"
)

// AllIntakeStartRefusalReasons is the single registration point for the reasons.
var AllIntakeStartRefusalReasons = []IntakeStartRefusalReason{
	IntakeRefusalWIPCapExhausted, IntakeRefusalModeNotAuthorized,
	IntakeRefusalSubjectInputMissing, IntakeRefusalSubjectInputStale,
}

func (r IntakeStartRefusalReason) valid() bool {
	switch r {
	case IntakeRefusalWIPCapExhausted, IntakeRefusalModeNotAuthorized,
		IntakeRefusalSubjectInputMissing, IntakeRefusalSubjectInputStale:
		return true
	default:
		return false
	}
}

// IntakeSupersessionReason names why the still-open proposal for an occurrence
// was superseded (plan §5.12): the label was removed, or the issue was closed.
// The zero value "" is invalid by design.
type IntakeSupersessionReason string

const (
	IntakeSupersededLabelRemoved IntakeSupersessionReason = "label_removed"
	IntakeSupersededIssueClosed  IntakeSupersessionReason = "issue_closed"
)

// AllIntakeSupersessionReasons is the single registration point for the reasons.
var AllIntakeSupersessionReasons = []IntakeSupersessionReason{
	IntakeSupersededLabelRemoved, IntakeSupersededIssueClosed,
}

func (r IntakeSupersessionReason) valid() bool {
	switch r {
	case IntakeSupersededLabelRemoved, IntakeSupersededIssueClosed:
		return true
	default:
		return false
	}
}

// SpecificationSourceKind is the arm of a SpecificationSource union in use: a
// pre-registered spec-source artifact (the freesided submit path), or an
// occurrence-bound issue subject authenticated from a durable IntakeOccurrence
// record (the label-intake path). The zero value "" is invalid by design.
type SpecificationSourceKind string

const (
	SpecificationSourceWorkItemArtifact SpecificationSourceKind = "work_item_artifact"
	SpecificationSourceIssueSubject     SpecificationSourceKind = "issue_subject"
)

// AllSpecificationSourceKinds is the single registration point for the kinds.
var AllSpecificationSourceKinds = []SpecificationSourceKind{
	SpecificationSourceWorkItemArtifact, SpecificationSourceIssueSubject,
}

func (k SpecificationSourceKind) valid() bool {
	switch k {
	case SpecificationSourceWorkItemArtifact, SpecificationSourceIssueSubject:
		return true
	default:
		return false
	}
}

// GoalRelationship is the first FindingAdjudication axis: what the approved
// work-unit outcome makes of one review finding (plan §7 Finding Adjudication).
// The route is the decision; the axes are its evidence. The zero value is
// invalid by design.
type GoalRelationship string

const (
	GoalRequired      GoalRelationship = "required"
	GoalAdjacent      GoalRelationship = "adjacent"
	GoalContradictory GoalRelationship = "contradictory"
	GoalUnclear       GoalRelationship = "unclear"
)

// AllGoalRelationships lists every valid GoalRelationship.
var AllGoalRelationships = []GoalRelationship{
	GoalRequired, GoalAdjacent, GoalContradictory, GoalUnclear,
}

func (g GoalRelationship) valid() bool {
	switch g {
	case GoalRequired, GoalAdjacent, GoalContradictory, GoalUnclear:
		return true
	default:
		return false
	}
}

// WorkUnitCompatibility is the second FindingAdjudication axis: whether the
// repository's own rules let the proposed remediation land in this work unit
// (plan §7). It is present exactly when the goal relationship is `required` —
// the only case where remediating here is on the table. `allowed` is
// representable only as an engine-derived declared-path containment verdict; a
// model-residue entry structurally cannot carry it (see ProposedCompatibility).
// The zero value is invalid by design.
type WorkUnitCompatibility string

const (
	CompatibilityAllowed          WorkUnitCompatibility = "allowed"
	CompatibilityWorkUnitRevision WorkUnitCompatibility = "work_unit_revision_required"
	CompatibilitySeparateWork     WorkUnitCompatibility = "separate_work_required"
	CompatibilityHumanDecision    WorkUnitCompatibility = "human_decision_required"
	CompatibilityUnknown          WorkUnitCompatibility = "unknown"
)

// AllWorkUnitCompatibilities lists every valid WorkUnitCompatibility.
var AllWorkUnitCompatibilities = []WorkUnitCompatibility{
	CompatibilityAllowed, CompatibilityWorkUnitRevision, CompatibilitySeparateWork,
	CompatibilityHumanDecision, CompatibilityUnknown,
}

func (c WorkUnitCompatibility) valid() bool {
	switch c {
	case CompatibilityAllowed, CompatibilityWorkUnitRevision, CompatibilitySeparateWork,
		CompatibilityHumanDecision, CompatibilityUnknown:
		return true
	default:
		return false
	}
}

// ProposedCompatibility is the model-emittable subset of WorkUnitCompatibility:
// every member except `allowed`. A model-residue adjudication entry carries this
// type, so `allowed` is unreachable through the model-entry constructor rather
// than merely rejected after the fact — `allowed` comes only from the engine:
// the deterministic declared-path containment check (EngineCompatibility),
// and for a hand-back comment, HandBackCommentCompatibility (plan §7). The
// zero value is invalid by design.
type ProposedCompatibility string

const (
	ProposedWorkUnitRevision ProposedCompatibility = "work_unit_revision_required"
	ProposedSeparateWork     ProposedCompatibility = "separate_work_required"
	ProposedHumanDecision    ProposedCompatibility = "human_decision_required"
	ProposedUnknown          ProposedCompatibility = "unknown"
)

// AllProposedCompatibilities lists every valid ProposedCompatibility.
var AllProposedCompatibilities = []ProposedCompatibility{
	ProposedWorkUnitRevision, ProposedSeparateWork, ProposedHumanDecision, ProposedUnknown,
}

func (c ProposedCompatibility) valid() bool {
	switch c {
	case ProposedWorkUnitRevision, ProposedSeparateWork, ProposedHumanDecision, ProposedUnknown:
		return true
	default:
		return false
	}
}

// compatibility widens a model-proposed compatibility to the full axis. It maps
// each proposed member to its WorkUnitCompatibility twin and, by construction,
// never yields `allowed`, which has no ProposedCompatibility source. The switch
// dispatches behaviour, so it omits default and the exhaustive linter forces a
// new member to be handled; the trailing return covers the invalid zero value.
func (c ProposedCompatibility) compatibility() WorkUnitCompatibility {
	switch c {
	case ProposedWorkUnitRevision:
		return CompatibilityWorkUnitRevision
	case ProposedSeparateWork:
		return CompatibilitySeparateWork
	case ProposedHumanDecision:
		return CompatibilityHumanDecision
	case ProposedUnknown:
		return CompatibilityUnknown
	}
	return ""
}

// AdjudicationRoute is the decision a FindingAdjudication entry records; the two
// axes are its evidence (plan §7). Exactly one route follows from each row of
// the §7 validity table, except `contradictory`, which admits `decline` or
// `dispute` under the ceiling rule (critical/high severity or below-threshold
// proposal confidence). The zero value is invalid by design.
type AdjudicationRoute string

const (
	RouteRemediate              AdjudicationRoute = "remediate"
	RouteParkRevision           AdjudicationRoute = "park_revision"
	RouteParkSeparateWork       AdjudicationRoute = "park_separate_work"
	RouteAttentionHumanDecision AdjudicationRoute = "attention_human_decision"
	RouteParkUnknown            AdjudicationRoute = "park_unknown"
	RouteDefer                  AdjudicationRoute = "defer"
	RouteDecline                AdjudicationRoute = "decline"
	RouteDispute                AdjudicationRoute = "dispute"
	RouteAttentionUnclear       AdjudicationRoute = "attention_unclear"
)

// AllAdjudicationRoutes lists every valid AdjudicationRoute.
var AllAdjudicationRoutes = []AdjudicationRoute{
	RouteRemediate, RouteParkRevision, RouteParkSeparateWork, RouteAttentionHumanDecision,
	RouteParkUnknown, RouteDefer, RouteDecline, RouteDispute, RouteAttentionUnclear,
}

func (r AdjudicationRoute) valid() bool {
	switch r {
	case RouteRemediate, RouteParkRevision, RouteParkSeparateWork, RouteAttentionHumanDecision,
		RouteParkUnknown, RouteDefer, RouteDecline, RouteDispute, RouteAttentionUnclear:
		return true
	default:
		return false
	}
}

// AdjudicationProducer names the provenance of a FindingAdjudication entry: an
// `engine` fast-path routing fact (no proposal, no confidence), a `model`
// residue proposal, or an `engine_model` composition whose goal judgment and
// confidence are model-produced while its allowed-remediation authority is
// engine-derived (plan §7). The zero value is invalid by design.
type AdjudicationProducer string

const (
	AdjudicationProducerEngine      AdjudicationProducer = "engine"
	AdjudicationProducerModel       AdjudicationProducer = "model"
	AdjudicationProducerEngineModel AdjudicationProducer = "engine_model"
	AdjudicationProducerHuman       AdjudicationProducer = "human"
)

// AllAdjudicationProducers lists every valid AdjudicationProducer.
var AllAdjudicationProducers = []AdjudicationProducer{
	AdjudicationProducerEngine, AdjudicationProducerModel, AdjudicationProducerEngineModel, AdjudicationProducerHuman,
}

func (p AdjudicationProducer) valid() bool {
	switch p {
	case AdjudicationProducerEngine, AdjudicationProducerModel, AdjudicationProducerEngineModel, AdjudicationProducerHuman:
		return true
	default:
		return false
	}
}

// AdjudicationConfidence is the ordinal self-assessed proposal confidence a
// model-residue adjudication entry records, ordered low < medium < high
// (plan §7). It mirrors the landed classification/inference ordinal but is
// declared in the domain package, which cannot import internal/inference; any
// later unification is the engine unit's work. The zero value is invalid by
// design.
type AdjudicationConfidence string

const (
	ConfidenceLow    AdjudicationConfidence = "low"
	ConfidenceMedium AdjudicationConfidence = "medium"
	ConfidenceHigh   AdjudicationConfidence = "high"
)

// AllAdjudicationConfidences lists every valid AdjudicationConfidence in
// ascending order.
var AllAdjudicationConfidences = []AdjudicationConfidence{
	ConfidenceLow, ConfidenceMedium, ConfidenceHigh,
}

func (c AdjudicationConfidence) valid() bool {
	switch c {
	case ConfidenceLow, ConfidenceMedium, ConfidenceHigh:
		return true
	default:
		return false
	}
}

// rank orders the confidence ordinal for threshold comparison; the invalid zero
// value ranks 0, below every bounded-below dispatch threshold. The switch
// dispatches behaviour, so it omits default with a trailing zero fallback.
func (c AdjudicationConfidence) rank() int {
	switch c {
	case ConfidenceLow:
		return 1
	case ConfidenceMedium:
		return 2
	case ConfidenceHigh:
		return 3
	}
	return 0
}

// meets reports whether this confidence reaches the dispatch threshold. An
// invalid confidence (rank 0) never meets a valid threshold; threshold validity
// is the caller's to check (see FindingAdjudicationEntry.Accepted).
func (c AdjudicationConfidence) meets(t DispatchThreshold) bool {
	return c.rank() >= t.rank()
}

// DriftVerdict is a drift audit's judgment of the change as a whole against
// the approved specification (plan §7 Review Drift). The verdict fixes the
// reversal list's cardinality: over_hardened names what to undo, converged and
// stuck name nothing (DriftAudit.Validate). The zero value is invalid by
// design.
type DriftVerdict string

const (
	DriftVerdictConverged    DriftVerdict = "converged"
	DriftVerdictOverHardened DriftVerdict = "over_hardened"
	DriftVerdictStuck        DriftVerdict = "stuck"
)

// AllDriftVerdicts lists every valid DriftVerdict.
var AllDriftVerdicts = []DriftVerdict{
	DriftVerdictConverged, DriftVerdictOverHardened, DriftVerdictStuck,
}

func (v DriftVerdict) valid() bool {
	switch v {
	case DriftVerdictConverged, DriftVerdictOverHardened, DriftVerdictStuck:
		return true
	default:
		return false
	}
}

// DriftAuditRoute is the resolved review.drift_audit_route policy value: how
// an over_hardened verdict routes (plan §7 Review Drift). auto allows the
// run's one automatic simplification round; park always opens the attention
// item. The zero value is invalid by design; an unset key resolves to auto.
type DriftAuditRoute string

const (
	DriftAuditRouteAuto DriftAuditRoute = "auto"
	DriftAuditRoutePark DriftAuditRoute = "park"
)

// DefaultDriftAuditRoute is the recorded default (plan §13, revision 45).
var DefaultDriftAuditRoute = DriftAuditRouteAuto

// AllDriftAuditRoutes lists every valid DriftAuditRoute.
var AllDriftAuditRoutes = []DriftAuditRoute{DriftAuditRouteAuto, DriftAuditRoutePark}

func (r DriftAuditRoute) valid() bool {
	switch r {
	case DriftAuditRouteAuto, DriftAuditRoutePark:
		return true
	default:
		return false
	}
}

// ReviewDiminishingCause is why a review loop stopped on a
// review_diminishing_returns item (plan §7 Review Drift). The first four are
// deterministic: convergence evaluation returns them. drift_audit is the
// audit's: a stuck verdict, or an over_hardened verdict that did not route to
// the automatic simplification round. The zero value is invalid by design.
type ReviewDiminishingCause string

const (
	ReviewDiminishingLowValue        ReviewDiminishingCause = "low_value_streak"
	ReviewDiminishingFixedRecurrence ReviewDiminishingCause = "fixed_recurrence"
	ReviewDiminishingFinalFindings   ReviewDiminishingCause = "final_review_findings"
	// ReviewDiminishingGrowthWithoutBlockers is the deterministic drift floor:
	// the cumulative diff kept growing while no round ingested a credible
	// critical or high finding.
	ReviewDiminishingGrowthWithoutBlockers ReviewDiminishingCause = "growth_without_blockers"
	ReviewDiminishingDriftAudit            ReviewDiminishingCause = "drift_audit"
)

// AllReviewDiminishingCauses lists every valid ReviewDiminishingCause.
var AllReviewDiminishingCauses = []ReviewDiminishingCause{
	ReviewDiminishingLowValue,
	ReviewDiminishingFixedRecurrence,
	ReviewDiminishingFinalFindings,
	ReviewDiminishingGrowthWithoutBlockers,
	ReviewDiminishingDriftAudit,
}

func (c ReviewDiminishingCause) valid() bool {
	switch c {
	case ReviewDiminishingLowValue,
		ReviewDiminishingFixedRecurrence,
		ReviewDiminishingFinalFindings,
		ReviewDiminishingGrowthWithoutBlockers,
		ReviewDiminishingDriftAudit:
		return true
	default:
		return false
	}
}

// DispositionSupersessionAuthorityKind names who ordered a drift reversal
// (plan §7 Review Drift): the automatic route for the run's one simplification
// round, or a human continue_under_policy command. It fixes whether the
// supersession record carries a command reference
// (FindingDispositionSupersession.Validate). The zero value is invalid by
// design.
type DispositionSupersessionAuthorityKind string

const (
	DispositionSupersessionAutoRoute    DispositionSupersessionAuthorityKind = "auto_route"
	DispositionSupersessionHumanCommand DispositionSupersessionAuthorityKind = "human_command"
)

// AllDispositionSupersessionAuthorityKinds lists every valid
// DispositionSupersessionAuthorityKind.
var AllDispositionSupersessionAuthorityKinds = []DispositionSupersessionAuthorityKind{
	DispositionSupersessionAutoRoute, DispositionSupersessionHumanCommand,
}

func (k DispositionSupersessionAuthorityKind) valid() bool {
	switch k {
	case DispositionSupersessionAutoRoute, DispositionSupersessionHumanCommand:
		return true
	default:
		return false
	}
}

// DispatchThreshold is the resolved-policy dispatch threshold the not-accepted
// predicate takes as a parameter, bounded below to `medium` or `high` (never
// `low`) and defaulting to `high` (plan §7). Resolving it from a policy key is
// the engine unit's work, not this contract's. The zero value is invalid by
// design.
type DispatchThreshold string

const (
	DispatchThresholdMedium DispatchThreshold = "medium"
	DispatchThresholdHigh   DispatchThreshold = "high"
)

// AllDispatchThresholds lists every valid DispatchThreshold in ascending order.
var AllDispatchThresholds = []DispatchThreshold{
	DispatchThresholdMedium, DispatchThresholdHigh,
}

// DefaultDispatchThreshold is the bounded-below default when no resolved-policy
// key selects one. It is a var, not a typed const, so it is not itself an
// enum member the registration ratchet would demand in AllDispatchThresholds.
var DefaultDispatchThreshold = DispatchThresholdHigh

// FindingConfidenceThresholdKey is the resolved-policy key whose threshold a
// model-backed adjudication's confidence must meet to be accepted.
const FindingConfidenceThresholdKey = "review.adjudication_confidence_threshold"

// ResolvedDispatchThreshold reads the threshold a resolved-policy key selects.
// An absent key or a value that is not a threshold falls back to the
// bounded-below default rather than loosening dispatch.
func ResolvedDispatchThreshold(policy ResolvedPolicy, keyName string) DispatchThreshold {
	for _, key := range policy.Keys {
		if key.Key != keyName {
			continue
		}
		switch DispatchThreshold(key.Value) {
		case DispatchThresholdMedium:
			return DispatchThresholdMedium
		case DispatchThresholdHigh:
			return DispatchThresholdHigh
		}
		return DefaultDispatchThreshold
	}
	return DefaultDispatchThreshold
}

func (t DispatchThreshold) valid() bool {
	switch t {
	case DispatchThresholdMedium, DispatchThresholdHigh:
		return true
	default:
		return false
	}
}

// rank orders the threshold ordinal against AdjudicationConfidence.rank; the
// invalid zero value ranks 0. The switch dispatches behaviour, so it omits
// default with a trailing zero fallback.
func (t DispatchThreshold) rank() int {
	switch t {
	case DispatchThresholdMedium:
		return 2
	case DispatchThresholdHigh:
		return 3
	}
	return 0
}

// TaskLifecycleFactKind is the kind of a recorded task lifecycle fact
// (issue #1318). WIP admission counting rests on these recorded facts, never
// on the newest run: started marks an admitted workflow start, completed a
// work-unit completion bound to a campaign, and abandoned an explicit
// task abandonment. The zero value is invalid.
type TaskLifecycleFactKind string

const (
	TaskLifecycleStarted   TaskLifecycleFactKind = "started"
	TaskLifecycleCompleted TaskLifecycleFactKind = "completed"
	TaskLifecycleAbandoned TaskLifecycleFactKind = "abandoned"
)

// AllTaskLifecycleFactKinds lists every valid kind; it is the single
// registration point and drives table-driven tests.
var AllTaskLifecycleFactKinds = []TaskLifecycleFactKind{
	TaskLifecycleStarted, TaskLifecycleCompleted, TaskLifecycleAbandoned,
}

func (k TaskLifecycleFactKind) valid() bool {
	switch k {
	case TaskLifecycleStarted, TaskLifecycleCompleted, TaskLifecycleAbandoned:
		return true
	default:
		return false
	}
}

// DaemonFeature names a feature this daemon build serves, advertised on
// GET /health so an app can turn off a surface an older daemon lacks
// instead of failing sync on a command the daemon would refuse. The unit
// that adds an app-visible surface registers its name here and in
// api/openapi.yaml's DaemonFeature. The zero value is invalid.
type DaemonFeature string

const (
	// DaemonFeatureParkedTaskMove is the move_parked_task command.
	DaemonFeatureParkedTaskMove DaemonFeature = "parked_task_move"
	// DaemonFeatureWorkHours is the GET /work-hours read.
	DaemonFeatureWorkHours DaemonFeature = "work_hours"
	// DaemonFeatureQuestionOptionAnswers is question_answers on an
	// agent_question answer.
	DaemonFeatureQuestionOptionAnswers DaemonFeature = "question_option_answers"
	// DaemonFeatureExecutionHosts is the GET /execution-hosts read.
	DaemonFeatureExecutionHosts DaemonFeature = "execution_hosts"
	// DaemonFeatureDeviceTestNotification is POST /devices/{device_id}/test-notification.
	DaemonFeatureDeviceTestNotification DaemonFeature = "device_test_notification"
	// DaemonFeatureSettings is the GET /settings read.
	DaemonFeatureSettings DaemonFeature = "settings"
)

// AllDaemonFeatures lists every feature this build serves; it is the single
// registration point and the list GET /health advertises.
var AllDaemonFeatures = []DaemonFeature{
	DaemonFeatureParkedTaskMove,
	DaemonFeatureWorkHours,
	DaemonFeatureQuestionOptionAnswers,
	DaemonFeatureExecutionHosts,
	DaemonFeatureDeviceTestNotification,
	DaemonFeatureSettings,
}

func (f DaemonFeature) valid() bool {
	switch f {
	case DaemonFeatureParkedTaskMove, DaemonFeatureWorkHours, DaemonFeatureQuestionOptionAnswers,
		DaemonFeatureExecutionHosts, DaemonFeatureDeviceTestNotification, DaemonFeatureSettings:
		return true
	default:
		return false
	}
}

// CommandRequestRejectionReason names why POST /commands refused a command
// when the client acts on the reason. A refusal without one carries only its
// message. The zero value is invalid.
type CommandRequestRejectionReason string

const (
	// CommandRequestRejectionUnknownCommandKind: this build serves no
	// command of the payload's kind, as when an app newer than the daemon
	// sends one. The client drops the command instead of keeping it for
	// retry.
	CommandRequestRejectionUnknownCommandKind CommandRequestRejectionReason = "unknown_command_kind"
)

// AllCommandRequestRejectionReasons lists every valid reason; it is the
// single registration point and drives table-driven tests.
var AllCommandRequestRejectionReasons = []CommandRequestRejectionReason{
	CommandRequestRejectionUnknownCommandKind,
}

func (r CommandRequestRejectionReason) valid() bool {
	switch r {
	case CommandRequestRejectionUnknownCommandKind:
		return true
	default:
		return false
	}
}
