package domain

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
	AttentionBlocked             AttentionType = "blocked"
)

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

type EffectKind string

const (
	EffectTaskProposal        EffectKind = "run_proposal"
	EffectSourceIssueClosure  EffectKind = "source_issue_closure"
	EffectFollowUpFiling      EffectKind = "follow_up_filing"
	EffectImagePolicyAdoption EffectKind = "image_policy_adoption"
	EffectIssueComment        EffectKind = "issue_comment"
)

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

func (k EffectKind) BindsResolvedPolicy() bool {
	switch k {
	case EffectTaskProposal, EffectSourceIssueClosure, EffectFollowUpFiling, EffectIssueComment:
		return true
	case EffectImagePolicyAdoption:
		return false
	}
	return false
}

type ScreeningVerdict string

const (
	ScreeningVerdictPassed   ScreeningVerdict = "passed"
	ScreeningVerdictRejected ScreeningVerdict = "rejected"
)

var AllScreeningVerdicts = []ScreeningVerdict{ScreeningVerdictPassed, ScreeningVerdictRejected}

func (v ScreeningVerdict) valid() bool {
	switch v {
	case ScreeningVerdictPassed, ScreeningVerdictRejected:
		return true
	default:
		return false
	}
}

type FollowUpSourceKind string

const (
	FollowUpSourceDeferredDisposition FollowUpSourceKind = "deferred_disposition"
	FollowUpSourceSeparateWorkVerdict FollowUpSourceKind = "separate_work_verdict"
)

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

type FollowUpFilingKind string

const (
	FollowUpFilingKindFeature FollowUpFilingKind = "feature"
	FollowUpFilingKindFix     FollowUpFilingKind = "fix"
	FollowUpFilingKindChore   FollowUpFilingKind = "chore"
)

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

type FollowUpFilingOutcome string

const (
	FollowUpFilingLedgered  FollowUpFilingOutcome = "ledgered"
	FollowUpFilingRefused   FollowUpFilingOutcome = "refused"
	FollowUpFilingAmbiguous FollowUpFilingOutcome = "ambiguous"
)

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

type FollowUpFilingResponseClass string

const (
	FollowUpFilingResponseSuccess            FollowUpFilingResponseClass = "success"
	FollowUpFilingResponseTransientRejection FollowUpFilingResponseClass = "transient_rejection"
	FollowUpFilingResponseDefiniteRejection  FollowUpFilingResponseClass = "definite_rejection"
	FollowUpFilingResponseUnproven           FollowUpFilingResponseClass = "unproven"
)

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

type FollowUpFilingRefusalReason string

const (
	FollowUpFilingRefusalDefiniteRejection  FollowUpFilingRefusalReason = "definite_rejection"
	FollowUpFilingRefusalRetryBoundSpent    FollowUpFilingRefusalReason = "retry_bound_spent"
	FollowUpFilingRefusalPreconditionFailed FollowUpFilingRefusalReason = "precondition_failed"
)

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

type ClosureProvenance string

const (
	ClosureProvenanceVerified    ClosureProvenance = "verified"
	ClosureProvenanceRecommended ClosureProvenance = "recommended"
)

var AllClosureProvenances = []ClosureProvenance{ClosureProvenanceVerified, ClosureProvenanceRecommended}

func (p ClosureProvenance) valid() bool {
	switch p {
	case ClosureProvenanceVerified, ClosureProvenanceRecommended:
		return true
	default:
		return false
	}
}

type ClosureFlagOrigin string

const (
	ClosureFlagOriginProposeSite    ClosureFlagOrigin = "propose_site"
	ClosureFlagOriginDaemonFallback ClosureFlagOrigin = "daemon_fallback"
	ClosureFlagOriginPolicyDefault  ClosureFlagOrigin = "policy_default"
)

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

type ClosureApprovalActor string

const (
	ClosureApprovalActorHuman  ClosureApprovalActor = "human"
	ClosureApprovalActorPolicy ClosureApprovalActor = "policy"
)

var AllClosureApprovalActors = []ClosureApprovalActor{ClosureApprovalActorHuman, ClosureApprovalActorPolicy}

func (a ClosureApprovalActor) valid() bool {
	switch a {
	case ClosureApprovalActorHuman, ClosureApprovalActorPolicy:
		return true
	default:
		return false
	}
}

type ProposalAdmissionSource string

const (
	ProposalSourceUpstreamEvent ProposalAdmissionSource = "upstream_event"
	ProposalSourceClientCommand ProposalAdmissionSource = "client_command"
	ProposalSourceRunEmission   ProposalAdmissionSource = "run_emission"
	ProposalSourceUpkeepRefusal ProposalAdmissionSource = "upkeep_refusal"
)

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

type HealthPosture string

const (
	HealthPostureBlocking HealthPosture = "blocking"
	HealthPostureAdvisory HealthPosture = "advisory"
)

var AllHealthPostures = []HealthPosture{HealthPostureBlocking, HealthPostureAdvisory}

func (p HealthPosture) valid() bool {
	switch p {
	case HealthPostureBlocking, HealthPostureAdvisory:
		return true
	default:
		return false
	}
}

type DisplayNameSource string

const (
	DisplayNameSourceName          DisplayNameSource = "name"
	DisplayNameSourceIdentifier    DisplayNameSource = "identifier"
	DisplayNameSourceOperator      DisplayNameSource = "operator"
	DisplayNameSourceAgent         DisplayNameSource = "agent"
	DisplayNameSourceSpecification DisplayNameSource = "specification"
	DisplayNameSourceIssue         DisplayNameSource = "issue"
)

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

type CommandKind string

const (
	CommandKindDecision          CommandKind = "decision"
	CommandKindSubmitTask        CommandKind = "submit_task"
	CommandKindStopTask          CommandKind = "stop_task"
	CommandKindCompleteTask      CommandKind = "complete_task"
	CommandKindDeleteTask        CommandKind = "delete_task"
	CommandKindRefreshUsage      CommandKind = "refresh_usage"
	CommandKindReassignCollector CommandKind = "reassign_collector"
	CommandKindSetPoolLimit      CommandKind = "set_pool_limit"
	CommandKindChangeTaskLine    CommandKind = "change_task_line"
	CommandKindSetRoutingPolicy  CommandKind = "set_routing_policy"
	CommandKindMoveParkedTask    CommandKind = "move_parked_task"
	CommandKindSetWorkflowPolicy CommandKind = "set_workflow_policy"
	CommandKindSendWriterMessage CommandKind = "send_writer_message"
)

var AllCommandKinds = []CommandKind{
	CommandKindDecision,
	CommandKindSubmitTask,
	CommandKindStopTask,
	CommandKindCompleteTask,
	CommandKindDeleteTask,
	CommandKindRefreshUsage,
	CommandKindReassignCollector,
	CommandKindSetPoolLimit,
	CommandKindChangeTaskLine,
	CommandKindSetRoutingPolicy,
	CommandKindMoveParkedTask,
	CommandKindSetWorkflowPolicy,
	CommandKindSendWriterMessage,
}

func (k CommandKind) valid() bool {
	switch k {
	case CommandKindDecision, CommandKindSubmitTask, CommandKindStopTask, CommandKindCompleteTask, CommandKindDeleteTask,
		CommandKindRefreshUsage, CommandKindSetPoolLimit, CommandKindReassignCollector, CommandKindChangeTaskLine,
		CommandKindSetRoutingPolicy,
		CommandKindMoveParkedTask, CommandKindSetWorkflowPolicy, CommandKindSendWriterMessage:
		return true
	default:
		return false
	}
}

type BlockedWaitKind string

const (
	BlockedWaitSpecApproval   BlockedWaitKind = "spec_approval"
	BlockedWaitPRChecks       BlockedWaitKind = "pr_checks"
	BlockedWaitExternalReview BlockedWaitKind = "external_review"
)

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

type AnswerRoute string

const (
	AnswerRouteRetryImplementation AnswerRoute = "retry_implementation"
	AnswerRouteReviseSpecification AnswerRoute = "revise_specification"
)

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

type BlockedKind string

const (
	BlockedKindSpecificationContradiction BlockedKind = "specification_contradiction"
	BlockedKindOwnerDecision              BlockedKind = "owner_decision"
	BlockedKindScopeExpansion             BlockedKind = "scope_expansion"
	BlockedKindCapabilityUnavailable      BlockedKind = "capability_unavailable"
	BlockedKindCommitPlanCollision        BlockedKind = "commit_plan_collision"
)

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

type ImpairedCapability string

const (
	ImpairedCapabilityUnattendedAdmission ImpairedCapability = "unattended_admission"
	ImpairedCapabilityRunVisibility       ImpairedCapability = "run_visibility"
	// #nosec G101 -- this is a public capability enum value, not credential material.
	ImpairedCapabilityAgentCredential ImpairedCapability = "agent_credential"
	ImpairedCapabilityNone            ImpairedCapability = "none"
)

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

type TrustRule string

const (
	TrustRuleRecipeUnapproved   TrustRule = "recipe_unapproved"
	TrustRuleVerificationFailed TrustRule = "verification_failed"
	TrustRuleTrustProfileDrift  TrustRule = "trust_profile_drift"
	TrustRuleTargetBaseAdvanced TrustRule = "target_base_advanced"
)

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

type SubjectType string

const (
	SubjectRun           SubjectType = "run"
	SubjectTask          SubjectType = "task"
	SubjectProposalBatch SubjectType = "proposal_batch"
	SubjectProject       SubjectType = "project"
	SubjectSystem        SubjectType = "system"
)

var AllSubjectTypes = []SubjectType{SubjectRun, SubjectTask, SubjectProposalBatch, SubjectProject, SubjectSystem}

func (t SubjectType) valid() bool {
	switch t {
	case SubjectRun, SubjectTask, SubjectProposalBatch, SubjectProject, SubjectSystem:
		return true
	default:
		return false
	}
}

type ProducerClass string

const (
	ProducerVerifier ProducerClass = "verifier"
	ProducerAgent    ProducerClass = "agent"
	ProducerDaemon   ProducerClass = "daemon"
)

var AllProducerClasses = []ProducerClass{ProducerVerifier, ProducerAgent, ProducerDaemon}

func (c ProducerClass) valid() bool {
	switch c {
	case ProducerVerifier, ProducerAgent, ProducerDaemon:
		return true
	default:
		return false
	}
}

type StageName string

const (
	StageNameSpecification  StageName = "specification"
	StageNameImplementation StageName = "implementation"
	StageNameReview         StageName = "review"
	StageNameVerification   StageName = "verification"
)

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

type AttemptPurpose string

const (
	AttemptPurposeFirstDraft           AttemptPurpose = "first_draft"
	AttemptPurposeResearchContinuation AttemptPurpose = "research_continuation"
	AttemptPurposeQuestionAnswer       AttemptPurpose = "question_answer"
	AttemptPurposeDiscussionReply      AttemptPurpose = "discussion_reply"
	AttemptPurposeRevision             AttemptPurpose = "revision"
	AttemptPurposeRetry                AttemptPurpose = "retry"
)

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

type LaunchShape string

const (
	LaunchShapeWard     LaunchShape = "ward"
	LaunchShapeWardless LaunchShape = "wardless"
)

var AllLaunchShapes = []LaunchShape{LaunchShapeWard, LaunchShapeWardless}

func (s LaunchShape) valid() bool {
	switch s {
	case LaunchShapeWard, LaunchShapeWardless:
		return true
	default:
		return false
	}
}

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

type InitiatorType string

const (
	InitiatorTypeManual InitiatorType = "manual"
	InitiatorTypeLabel  InitiatorType = "label"
)

var AllInitiatorTypes = []InitiatorType{InitiatorTypeManual, InitiatorTypeLabel}

func (t InitiatorType) valid() bool {
	switch t {
	case InitiatorTypeManual, InitiatorTypeLabel:
		return true
	default:
		return false
	}
}

type InitiatorMode string

const (
	InitiatorModePropose   InitiatorMode = "propose"
	InitiatorModeAutoStart InitiatorMode = "auto_start"
)

var AllInitiatorModes = []InitiatorMode{InitiatorModePropose, InitiatorModeAutoStart}

func (m InitiatorMode) valid() bool {
	switch m {
	case InitiatorModePropose, InitiatorModeAutoStart:
		return true
	default:
		return false
	}
}

type AgentVendor string

const (
	AgentVendorClaude      AgentVendor = "claude"
	AgentVendorCodex       AgentVendor = "codex"
	AgentVendorAntigravity AgentVendor = "antigravity"
)

var AllAgentVendors = []AgentVendor{AgentVendorClaude, AgentVendorCodex, AgentVendorAntigravity}

func (v AgentVendor) valid() bool {
	switch v {
	case AgentVendorClaude, AgentVendorCodex, AgentVendorAntigravity:
		return true
	default:
		return false
	}
}

type VendorInstructionDelivery string

const (
	VendorInstructionDeliveryAppendFile VendorInstructionDelivery = "append_file"
	VendorInstructionDeliveryACPPrompt  VendorInstructionDelivery = "acp_prompt"
)

var AllVendorInstructionDeliveries = []VendorInstructionDelivery{
	VendorInstructionDeliveryAppendFile, VendorInstructionDeliveryACPPrompt,
}

func (d VendorInstructionDelivery) valid() bool {
	switch d {
	case VendorInstructionDeliveryAppendFile, VendorInstructionDeliveryACPPrompt:
		return true
	default:
		return false
	}
}

type ClaimMediaType string

const (
	MediaTypeTextPlain    ClaimMediaType = "text/plain"
	MediaTypeTextMarkdown ClaimMediaType = "text/markdown"
)

var AllClaimMediaTypes = []ClaimMediaType{MediaTypeTextPlain, MediaTypeTextMarkdown}

func (t ClaimMediaType) valid() bool {
	switch t {
	case MediaTypeTextPlain, MediaTypeTextMarkdown:
		return true
	default:
		return false
	}
}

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

type EvidenceSource string

const (
	EvidenceSourceRun   EvidenceSource = "run"
	EvidenceSourceClaim EvidenceSource = "claim"
)

var AllEvidenceSources = []EvidenceSource{EvidenceSourceRun, EvidenceSourceClaim}

func (s EvidenceSource) valid() bool {
	switch s {
	case EvidenceSourceRun, EvidenceSourceClaim:
		return true
	default:
		return false
	}
}

type EvidenceAvailability string

const (
	EvidenceAvailable   EvidenceAvailability = "available"
	EvidenceBytesAbsent EvidenceAvailability = "bytes_absent"
)

var AllEvidenceAvailabilities = []EvidenceAvailability{EvidenceAvailable, EvidenceBytesAbsent}

func (a EvidenceAvailability) valid() bool {
	switch a {
	case EvidenceAvailable, EvidenceBytesAbsent:
		return true
	default:
		return false
	}
}

type HeadBinding string

const (
	HeadBound       HeadBinding = "head_bound"
	HeadIndependent HeadBinding = "head_independent"
)

var AllHeadBindings = []HeadBinding{HeadBound, HeadIndependent}

func (b HeadBinding) valid() bool {
	switch b {
	case HeadBound, HeadIndependent:
		return true
	default:
		return false
	}
}

type DeliveryStatus string

const (
	DeliverySubmitted       DeliveryStatus = "submitted"
	DeliveryChannelAccepted DeliveryStatus = "channel_accepted"
	DeliveryOpened          DeliveryStatus = "opened"
)

var AllDeliveryStatuses = []DeliveryStatus{DeliverySubmitted, DeliveryChannelAccepted, DeliveryOpened}

func (s DeliveryStatus) valid() bool {
	switch s {
	case DeliverySubmitted, DeliveryChannelAccepted, DeliveryOpened:
		return true
	default:
		return false
	}
}

type DeviceStatus string

const (
	DeviceActive  DeviceStatus = "active"
	DeviceRevoked DeviceStatus = "revoked"
)

var AllDeviceStatuses = []DeviceStatus{DeviceActive, DeviceRevoked}

func (s DeviceStatus) valid() bool {
	switch s {
	case DeviceActive, DeviceRevoked:
		return true
	default:
		return false
	}
}

type ConnectionMode string

const (
	ConnectionLoopback  ConnectionMode = "loopback"
	ConnectionTailscale ConnectionMode = "tailscale"
)

var AllConnectionModes = []ConnectionMode{ConnectionLoopback, ConnectionTailscale}

func (m ConnectionMode) valid() bool {
	switch m {
	case ConnectionLoopback, ConnectionTailscale:
		return true
	default:
		return false
	}
}

type DeviceScope string

const (
	DeviceScopeOperator   DeviceScope = "operator"
	DeviceScopeSubmitOnly DeviceScope = "submit_only"
)

var AllDeviceScopes = []DeviceScope{DeviceScopeOperator, DeviceScopeSubmitOnly}

func (s DeviceScope) valid() bool {
	switch s {
	case DeviceScopeOperator, DeviceScopeSubmitOnly:
		return true
	default:
		return false
	}
}

type DeviceCredentialKind string

const (
	CredentialHash      DeviceCredentialKind = "credential_hash" //nolint:gosec // enum token naming a storage shape, not a credential
	CredentialPublicKey DeviceCredentialKind = "device_public_key"
)

var AllDeviceCredentialKinds = []DeviceCredentialKind{CredentialHash, CredentialPublicKey}

func (k DeviceCredentialKind) valid() bool {
	switch k {
	case CredentialHash, CredentialPublicKey:
		return true
	default:
		return false
	}
}

type InterruptionClass string

const (
	InterruptionPlannedGate InterruptionClass = "planned_gate"
	InterruptionExceptional InterruptionClass = "exceptional"
)

var AllInterruptionClasses = []InterruptionClass{InterruptionPlannedGate, InterruptionExceptional}

func (c InterruptionClass) valid() bool {
	switch c {
	case InterruptionPlannedGate, InterruptionExceptional:
		return true
	default:
		return false
	}
}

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

type RecommendationSource string

const (
	RecommendationDaemonPolicy  RecommendationSource = "daemon_policy"
	RecommendationAgentJudgment RecommendationSource = "agent_judgment"
	RecommendationProjectPolicy RecommendationSource = "project_policy"
)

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

type JudgmentSite string

const (
	JudgmentSiteFindingAdjudicator JudgmentSite = "finding_adjudicator"
	JudgmentSiteTaskNamer          JudgmentSite = "task_namer"
)

var AllJudgmentSites = []JudgmentSite{JudgmentSiteFindingAdjudicator, JudgmentSiteTaskNamer}

func (s JudgmentSite) valid() bool {
	switch s {
	case JudgmentSiteFindingAdjudicator, JudgmentSiteTaskNamer:
		return true
	default:
		return false
	}
}

type ComprehensionEventKind string

const (
	ComprehensionCardOpened                ComprehensionEventKind = "card_opened"
	ComprehensionDrillDownOpened           ComprehensionEventKind = "drill_down_opened"
	ComprehensionDetailsOpenedBeforeActing ComprehensionEventKind = "details_opened_before_acting"
	ComprehensionActionTaken               ComprehensionEventKind = "action_taken"
	ComprehensionRecommendationOverride    ComprehensionEventKind = "recommendation_override"
	ComprehensionNotDecidableHereShown     ComprehensionEventKind = "not_decidable_here_shown"
)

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

type Priority string

const (
	PriorityLow    Priority = "low"
	PriorityNormal Priority = "normal"
	PriorityHigh   Priority = "high"
	PriorityUrgent Priority = "urgent"
)

var AllPriorities = []Priority{PriorityLow, PriorityNormal, PriorityHigh, PriorityUrgent}

func (p Priority) valid() bool {
	switch p {
	case PriorityLow, PriorityNormal, PriorityHigh, PriorityUrgent:
		return true
	default:
		return false
	}
}

type ItemStatus string

const (
	StatusOpen       ItemStatus = "open"
	StatusResolved   ItemStatus = "resolved"
	StatusSuperseded ItemStatus = "superseded"
	StatusDismissed  ItemStatus = "dismissed"
	StatusExpired    ItemStatus = "expired"
)

var AllItemStatuses = []ItemStatus{StatusOpen, StatusResolved, StatusSuperseded, StatusDismissed, StatusExpired}

func (s ItemStatus) valid() bool {
	switch s {
	case StatusOpen, StatusResolved, StatusSuperseded, StatusDismissed, StatusExpired:
		return true
	default:
		return false
	}
}

type ConclusionCause string

const (
	ConcludedByDecision     ConclusionCause = "decision"
	ConcludedByExpiry       ConclusionCause = "expired"
	ConcludedBySupersession ConclusionCause = "superseded"
	ConcludedByDaemon       ConclusionCause = "resolved_by_daemon"
)

var AllConclusionCauses = []ConclusionCause{ConcludedByDecision, ConcludedByExpiry, ConcludedBySupersession, ConcludedByDaemon}

func (c ConclusionCause) valid() bool {
	switch c {
	case ConcludedByDecision, ConcludedByExpiry, ConcludedBySupersession, ConcludedByDaemon:
		return true
	default:
		return false
	}
}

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

type SensitivityClass string

const (
	SensitivityNormal    SensitivityClass = "normal"
	SensitivitySensitive SensitivityClass = "sensitive"
	SensitivityHigh      SensitivityClass = "high_sensitivity"
)

var AllSensitivityClasses = []SensitivityClass{SensitivityNormal, SensitivitySensitive, SensitivityHigh}

func (c SensitivityClass) valid() bool {
	switch c {
	case SensitivityNormal, SensitivitySensitive, SensitivityHigh:
		return true
	default:
		return false
	}
}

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

func (c SensitivityClass) MoreRestrictiveThan(other SensitivityClass) bool {
	return c.sensitivityRank() > other.sensitivityRank()
}

type Author string

const (
	AuthorUser   Author = "user"
	AuthorAgent  Author = "agent"
	AuthorDaemon Author = "daemon"
)

var AllAuthors = []Author{AuthorUser, AuthorAgent, AuthorDaemon}

func (a Author) valid() bool {
	switch a {
	case AuthorUser, AuthorAgent, AuthorDaemon:
		return true
	default:
		return false
	}
}

type ConversationStatus string

const (
	ConversationIdle          ConversationStatus = "idle"
	ConversationAwaitingAgent ConversationStatus = "awaiting_agent"
)

var AllConversationStatuses = []ConversationStatus{ConversationIdle, ConversationAwaitingAgent}

func (s ConversationStatus) valid() bool {
	switch s {
	case ConversationIdle, ConversationAwaitingAgent:
		return true
	default:
		return false
	}
}

type ProvenanceSource string

const (
	ProvenancePreset   ProvenanceSource = "preset"
	ProvenanceOverride ProvenanceSource = "override"
	ProvenanceGeneral  ProvenanceSource = "general"
	ProvenanceProject  ProvenanceSource = "project"
)

var AllProvenanceSources = []ProvenanceSource{ProvenancePreset, ProvenanceOverride, ProvenanceGeneral, ProvenanceProject}

func (s ProvenanceSource) valid() bool {
	switch s {
	case ProvenancePreset, ProvenanceOverride, ProvenanceGeneral, ProvenanceProject:
		return true
	default:
		return false
	}
}

type PRExecutionMode string

const (
	PRExecutionAuditedSameRepo PRExecutionMode = "audited_same_repo"
	PRExecutionForkUntrusted   PRExecutionMode = "fork_untrusted"
	PRExecutionLocalOnly       PRExecutionMode = "local_only"
)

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

type AutomationChangePolicy string

const (
	AutomationChangesBlocked  AutomationChangePolicy = "block"
	AutomationChangesAdvisory AutomationChangePolicy = "advisory"
)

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

type TokenPermissionsMode string

const (
	TokenPermissionsReadOnly  TokenPermissionsMode = "read_only"
	TokenPermissionsReadWrite TokenPermissionsMode = "read_write"
)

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

type ReviewMode string

const (
	ReviewFreesideInvoked ReviewMode = "freeside_invoked"
)

var AllReviewModes = []ReviewMode{ReviewFreesideInvoked}

func (m ReviewMode) valid() bool {
	switch m {
	case ReviewFreesideInvoked:
		return true
	default:
		return false
	}
}

type ExternalReviewForge string

const (
	ExternalReviewForgeGitHub ExternalReviewForge = "github"
)

var AllExternalReviewForges = []ExternalReviewForge{ExternalReviewForgeGitHub}

func (f ExternalReviewForge) valid() bool {
	switch f {
	case ExternalReviewForgeGitHub:
		return true
	default:
		return false
	}
}

type FindingProvenanceClass string

const (
	FindingProvenanceExternalUntrusted FindingProvenanceClass = "external_untrusted"
)

var AllFindingProvenanceClasses = []FindingProvenanceClass{FindingProvenanceExternalUntrusted}

func (c FindingProvenanceClass) valid() bool {
	switch c {
	case FindingProvenanceExternalUntrusted:
		return true
	default:
		return false
	}
}

type ExternalReviewAuthority string

const (
	ExternalReviewDriveRound ExternalReviewAuthority = "drive_round"
)

var AllExternalReviewAuthorities = []ExternalReviewAuthority{ExternalReviewDriveRound}

func (a ExternalReviewAuthority) valid() bool {
	switch a {
	case ExternalReviewDriveRound:
		return true
	default:
		return false
	}
}

type IssueCommentWorkflowChange string

const (
	IssueCommentWorkflowUnaccepted IssueCommentWorkflowChange = "unaccepted"
	IssueCommentWorkflowAdded      IssueCommentWorkflowChange = "added"
	IssueCommentWorkflowRemoved    IssueCommentWorkflowChange = "removed"
	IssueCommentWorkflowChanged    IssueCommentWorkflowChange = "changed"
)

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

type ReviewOutcome string

const (
	ReviewClean    ReviewOutcome = "clean"
	ReviewFindings ReviewOutcome = "findings"
)

var AllReviewOutcomes = []ReviewOutcome{ReviewClean, ReviewFindings}

func (o ReviewOutcome) valid() bool {
	switch o {
	case ReviewClean, ReviewFindings:
		return true
	default:
		return false
	}
}

type FindingSeverity string

const (
	FindingSeverityP0 FindingSeverity = "P0"
	FindingSeverityP1 FindingSeverity = "P1"
	FindingSeverityP2 FindingSeverity = "P2"
	FindingSeverityP3 FindingSeverity = "P3"
)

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

type ReviewDisposition string

const (
	ReviewDispositionFixed    ReviewDisposition = "fixed"
	ReviewDispositionDeclined ReviewDisposition = "declined"
	ReviewDispositionDeferred ReviewDisposition = "deferred"
)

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

type ReviewFailureClass string

const (
	ReviewFailureTransient     ReviewFailureClass = "transient"
	ReviewFailureConfiguration ReviewFailureClass = "configuration"
	ReviewFailureQuota         ReviewFailureClass = "quota"
	ReviewFailureContradiction ReviewFailureClass = "contradiction"
)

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

type CommitPlanMode string

const (
	CommitPlanSingleCommit  CommitPlanMode = "single_commit"
	CommitPlanPlanPreferred CommitPlanMode = "plan_preferred"
)

var AllCommitPlanModes = []CommitPlanMode{CommitPlanSingleCommit, CommitPlanPlanPreferred}

func (m CommitPlanMode) valid() bool {
	switch m {
	case CommitPlanSingleCommit, CommitPlanPlanPreferred:
		return true
	default:
		return false
	}
}

type MessageRuleset string

const (
	MessageRulesetGitHub1 MessageRuleset = "github/1"
)

var AllMessageRulesets = []MessageRuleset{MessageRulesetGitHub1}

func (r MessageRuleset) valid() bool {
	switch r {
	case MessageRulesetGitHub1:
		return true
	default:
		return false
	}
}

type IssueTextRuleset string

const (
	IssueTextRulesetGitHubIssue1 IssueTextRuleset = "github-issue/1"
)

var AllIssueTextRulesets = []IssueTextRuleset{IssueTextRulesetGitHubIssue1}

func (r IssueTextRuleset) valid() bool {
	switch r {
	case IssueTextRulesetGitHubIssue1:
		return true
	default:
		return false
	}
}

type CommitPlanNoticeReason string

const (
	CommitPlanNoticeAbsent               CommitPlanNoticeReason = "absent"
	CommitPlanNoticeStructural           CommitPlanNoticeReason = "structural"
	CommitPlanNoticeScreening            CommitPlanNoticeReason = "screening"
	CommitPlanNoticePresentButNotHonored CommitPlanNoticeReason = "present_but_not_honored"
)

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

type CandidateFindingClass string

const (
	FindingClassControlPlane     CandidateFindingClass = "control_plane"
	FindingClassImportIntegrity  CandidateFindingClass = "import_integrity"
	FindingClassRepoChangePolicy CandidateFindingClass = "repo_change_policy"
	FindingClassSecret           CandidateFindingClass = "secret"
)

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

type ControlPlaneCategory string

const (
	ControlPlaneWorkflowConfiguration ControlPlaneCategory = "workflow_configuration"
	ControlPlanePromptsAndPolicy      ControlPlaneCategory = "prompts_and_policy"
	ControlPlaneEgressAndTrust        ControlPlaneCategory = "egress_and_trust_profiles"
	ControlPlaneVerificationRecipes   ControlPlaneCategory = "verification_recipes"
	ControlPlaneMaterialityRules      ControlPlaneCategory = "materiality_rules"
	ControlPlaneReviewerInstructions  ControlPlaneCategory = "reviewer_instructions"
)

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

type FindingDisposition string

const (
	DispositionBlocking FindingDisposition = "blocking"
	DispositionWaived   FindingDisposition = "waived"
	DispositionAdvisory FindingDisposition = "advisory"
)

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

type CandidateFindingOrigin string

const (
	FindingOriginImport       CandidateFindingOrigin = "import"
	FindingOriginVerification CandidateFindingOrigin = "verification"
)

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

type VerificationOutcome string

const (
	VerificationPassed VerificationOutcome = "passed"
	VerificationFailed VerificationOutcome = "failed"
)

var AllVerificationOutcomes = []VerificationOutcome{VerificationPassed, VerificationFailed}

func (o VerificationOutcome) valid() bool {
	switch o {
	case VerificationPassed, VerificationFailed:
		return true
	default:
		return false
	}
}

type OperatingMode string

const (
	ModeAttendedDev OperatingMode = "attended_dev"
	ModeUnattended  OperatingMode = "unattended"
)

var AllOperatingModes = []OperatingMode{ModeAttendedDev, ModeUnattended}

func (m OperatingMode) valid() bool {
	switch m {
	case ModeAttendedDev, ModeUnattended:
		return true
	default:
		return false
	}
}

type CredentialMode string

const (
	CredentialSubscriptionContained CredentialMode = "subscription_contained"
	CredentialAPIKeyIsolated        CredentialMode = "api_key_isolated"
	CredentialLocalTrusted          CredentialMode = "local_trusted"
)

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

type EgressProfile string

const (
	EgressProviderOnly      EgressProfile = "provider_only"
	EgressProviderRegistry  EgressProfile = "provider_registry"
	EgressProviderWebRead   EgressProfile = "provider_web_read"
	EgressCleanVerification EgressProfile = "clean_verification"
	EgressHostOpen          EgressProfile = "host_open"
)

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

func (p EgressProfile) hostNetwork() bool {
	switch p {
	case EgressHostOpen:
		return true
	default:
		return false
	}
}

type RefreshStrategy string

const (
	RefreshOnDemand RefreshStrategy = "refresh_on_demand"
	RefreshExternal RefreshStrategy = "refresh_external"
)

var AllRefreshStrategies = []RefreshStrategy{RefreshOnDemand, RefreshExternal}

func (s RefreshStrategy) valid() bool {
	switch s {
	case RefreshOnDemand, RefreshExternal:
		return true
	default:
		return false
	}
}

type AuthProvider string

const (
	AuthProviderClaude AuthProvider = "claude"
	AuthProviderOpenAI AuthProvider = "openai"
	AuthProviderGoogle AuthProvider = "google"
)

var AllAuthProviders = []AuthProvider{AuthProviderClaude, AuthProviderOpenAI, AuthProviderGoogle}

func (p AuthProvider) valid() bool {
	switch p {
	case AuthProviderClaude, AuthProviderOpenAI, AuthProviderGoogle:
		return true
	default:
		return false
	}
}

type IntakeOccurrenceState string

const (
	IntakeOccurrencePresent  IntakeOccurrenceState = "present"
	IntakeOccurrenceAbsent   IntakeOccurrenceState = "absent"
	IntakeOccurrenceClosed   IntakeOccurrenceState = "closed"
	IntakeOccurrenceReleased IntakeOccurrenceState = "released"
)

var AllIntakeOccurrenceStates = []IntakeOccurrenceState{
	IntakeOccurrencePresent, IntakeOccurrenceAbsent, IntakeOccurrenceClosed, IntakeOccurrenceReleased,
}

func (s IntakeOccurrenceState) valid() bool {
	switch s {
	case IntakeOccurrencePresent, IntakeOccurrenceAbsent, IntakeOccurrenceClosed, IntakeOccurrenceReleased:
		return true
	default:
		return false
	}
}

type IntakeStartRefusalReason string

const (
	IntakeRefusalWIPCapExhausted     IntakeStartRefusalReason = "wip_cap_exhausted"
	IntakeRefusalModeNotAuthorized   IntakeStartRefusalReason = "mode_not_authorized"
	IntakeRefusalSubjectInputMissing IntakeStartRefusalReason = "subject_input_missing"
	IntakeRefusalSubjectInputStale   IntakeStartRefusalReason = "subject_input_stale"
)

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

type IntakeSupersessionReason string

const (
	IntakeSupersededLabelRemoved IntakeSupersessionReason = "label_removed"
	IntakeSupersededIssueClosed  IntakeSupersessionReason = "issue_closed"
	IntakeSupersededTaskDeleted  IntakeSupersessionReason = "task_deleted"
)

var AllIntakeSupersessionReasons = []IntakeSupersessionReason{
	IntakeSupersededLabelRemoved, IntakeSupersededIssueClosed, IntakeSupersededTaskDeleted,
}

func (r IntakeSupersessionReason) valid() bool {
	switch r {
	case IntakeSupersededLabelRemoved, IntakeSupersededIssueClosed, IntakeSupersededTaskDeleted:
		return true
	default:
		return false
	}
}

type SpecificationSourceKind string

const (
	SpecificationSourceWorkItemArtifact SpecificationSourceKind = "work_item_artifact"
	SpecificationSourceIssueSubject     SpecificationSourceKind = "issue_subject"
)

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

type GoalRelationship string

const (
	GoalRequired      GoalRelationship = "required"
	GoalAdjacent      GoalRelationship = "adjacent"
	GoalContradictory GoalRelationship = "contradictory"
	GoalUnclear       GoalRelationship = "unclear"
)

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

type WorkUnitCompatibility string

const (
	CompatibilityAllowed          WorkUnitCompatibility = "allowed"
	CompatibilityWorkUnitRevision WorkUnitCompatibility = "work_unit_revision_required"
	CompatibilitySeparateWork     WorkUnitCompatibility = "separate_work_required"
	CompatibilityHumanDecision    WorkUnitCompatibility = "human_decision_required"
	CompatibilityUnknown          WorkUnitCompatibility = "unknown"
)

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

type ProposedCompatibility string

const (
	ProposedWorkUnitRevision ProposedCompatibility = "work_unit_revision_required"
	ProposedSeparateWork     ProposedCompatibility = "separate_work_required"
	ProposedHumanDecision    ProposedCompatibility = "human_decision_required"
	ProposedUnknown          ProposedCompatibility = "unknown"
)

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

type AdjudicationProducer string

const (
	AdjudicationProducerEngine      AdjudicationProducer = "engine"
	AdjudicationProducerModel       AdjudicationProducer = "model"
	AdjudicationProducerEngineModel AdjudicationProducer = "engine_model"
	AdjudicationProducerHuman       AdjudicationProducer = "human"
)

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

type AdjudicationConfidence string

const (
	ConfidenceLow    AdjudicationConfidence = "low"
	ConfidenceMedium AdjudicationConfidence = "medium"
	ConfidenceHigh   AdjudicationConfidence = "high"
)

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

func (c AdjudicationConfidence) meets(t DispatchThreshold) bool {
	return c.rank() >= t.rank()
}

type DriftVerdict string

const (
	DriftVerdictConverged    DriftVerdict = "converged"
	DriftVerdictOverHardened DriftVerdict = "over_hardened"
	DriftVerdictStuck        DriftVerdict = "stuck"
)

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

type DriftAuditRoute string

const (
	DriftAuditRouteAuto DriftAuditRoute = "auto"
	DriftAuditRoutePark DriftAuditRoute = "park"
)

var DefaultDriftAuditRoute = DriftAuditRouteAuto

var AllDriftAuditRoutes = []DriftAuditRoute{DriftAuditRouteAuto, DriftAuditRoutePark}

func (r DriftAuditRoute) valid() bool {
	switch r {
	case DriftAuditRouteAuto, DriftAuditRoutePark:
		return true
	default:
		return false
	}
}

type ReviewDiminishingCause string

const (
	ReviewDiminishingLowValue              ReviewDiminishingCause = "low_value_streak"
	ReviewDiminishingFixedRecurrence       ReviewDiminishingCause = "fixed_recurrence"
	ReviewDiminishingFinalFindings         ReviewDiminishingCause = "final_review_findings"
	ReviewDiminishingGrowthWithoutBlockers ReviewDiminishingCause = "growth_without_blockers"
	ReviewDiminishingDriftAudit            ReviewDiminishingCause = "drift_audit"
)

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

type DispositionSupersessionAuthorityKind string

const (
	DispositionSupersessionAutoRoute    DispositionSupersessionAuthorityKind = "auto_route"
	DispositionSupersessionHumanCommand DispositionSupersessionAuthorityKind = "human_command"
)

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

type DispatchThreshold string

const (
	DispatchThresholdMedium DispatchThreshold = "medium"
	DispatchThresholdHigh   DispatchThreshold = "high"
)

var AllDispatchThresholds = []DispatchThreshold{
	DispatchThresholdMedium, DispatchThresholdHigh,
}

var DefaultDispatchThreshold = DispatchThresholdHigh

const FindingConfidenceThresholdKey = "review.adjudication_confidence_threshold"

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

func (t DispatchThreshold) rank() int {
	switch t {
	case DispatchThresholdMedium:
		return 2
	case DispatchThresholdHigh:
		return 3
	}
	return 0
}

type TaskLifecycleFactKind string

const (
	TaskLifecycleStarted           TaskLifecycleFactKind = "started"
	TaskLifecycleCompleted         TaskLifecycleFactKind = "completed"
	TaskLifecycleAbandoned         TaskLifecycleFactKind = "abandoned"
	TaskLifecycleOperatorCompleted TaskLifecycleFactKind = "operator_completed"
)

var AllTaskLifecycleFactKinds = []TaskLifecycleFactKind{
	TaskLifecycleStarted, TaskLifecycleCompleted, TaskLifecycleAbandoned, TaskLifecycleOperatorCompleted,
}

func (k TaskLifecycleFactKind) valid() bool {
	switch k {
	case TaskLifecycleStarted, TaskLifecycleCompleted, TaskLifecycleAbandoned, TaskLifecycleOperatorCompleted:
		return true
	default:
		return false
	}
}

type DaemonFeature string

const (
	DaemonFeatureParkedTaskMove         DaemonFeature = "parked_task_move"
	DaemonFeatureWorkHours              DaemonFeature = "work_hours"
	DaemonFeatureQuestionOptionAnswers  DaemonFeature = "question_option_answers"
	DaemonFeatureExecutionHosts         DaemonFeature = "execution_hosts"
	DaemonFeatureDeviceTestNotification DaemonFeature = "device_test_notification"
	DaemonFeatureSettings               DaemonFeature = "settings"
	DaemonFeatureTaskDelete             DaemonFeature = "task_delete"
)

var AllDaemonFeatures = []DaemonFeature{
	DaemonFeatureParkedTaskMove,
	DaemonFeatureWorkHours,
	DaemonFeatureQuestionOptionAnswers,
	DaemonFeatureExecutionHosts,
	DaemonFeatureDeviceTestNotification,
	DaemonFeatureSettings,
	DaemonFeatureTaskDelete,
}

func (f DaemonFeature) valid() bool {
	switch f {
	case DaemonFeatureParkedTaskMove, DaemonFeatureWorkHours, DaemonFeatureQuestionOptionAnswers,
		DaemonFeatureExecutionHosts, DaemonFeatureDeviceTestNotification, DaemonFeatureSettings,
		DaemonFeatureTaskDelete:
		return true
	default:
		return false
	}
}

type CommandRequestRejectionReason string

const (
	CommandRequestRejectionUnknownCommandKind CommandRequestRejectionReason = "unknown_command_kind"
)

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
