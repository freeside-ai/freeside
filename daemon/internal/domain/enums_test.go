package domain

import (
	"slices"
	"strings"
	"testing"
)

func TestEnumValidity(t *testing.T) {
	valids := map[string][]func() bool{}
	invalids := map[string]func() bool{}

	for _, v := range AllAttentionTypes {
		valids["AttentionType"] = append(valids["AttentionType"], v.valid)
	}
	invalids["AttentionType"] = AttentionType("").valid
	for _, v := range AllComprehensionEventKinds {
		valids["ComprehensionEventKind"] = append(valids["ComprehensionEventKind"], v.valid)
	}
	invalids["ComprehensionEventKind"] = ComprehensionEventKind("").valid
	for _, v := range AllHealthPostures {
		valids["HealthPosture"] = append(valids["HealthPosture"], v.valid)
	}
	invalids["HealthPosture"] = HealthPosture("").valid
	for _, v := range AllDisplayNameSources {
		valids["DisplayNameSource"] = append(valids["DisplayNameSource"], v.valid)
	}
	invalids["DisplayNameSource"] = DisplayNameSource("").valid
	for _, v := range AllCommandKinds {
		valids["CommandKind"] = append(valids["CommandKind"], v.valid)
	}
	invalids["CommandKind"] = CommandKind("").valid
	for _, v := range AllBlockedWaitKinds {
		valids["BlockedWaitKind"] = append(valids["BlockedWaitKind"], v.valid)
	}
	invalids["BlockedWaitKind"] = BlockedWaitKind("").valid
	for _, v := range AllImpairedCapabilities {
		valids["ImpairedCapability"] = append(valids["ImpairedCapability"], v.valid)
	}
	invalids["ImpairedCapability"] = ImpairedCapability("").valid
	for _, v := range AllTrustRules {
		valids["TrustRule"] = append(valids["TrustRule"], v.valid)
	}
	invalids["TrustRule"] = TrustRule("").valid
	for _, v := range AllSubjectTypes {
		valids["SubjectType"] = append(valids["SubjectType"], v.valid)
	}
	invalids["SubjectType"] = SubjectType("").valid
	for _, v := range AllProducerClasses {
		valids["ProducerClass"] = append(valids["ProducerClass"], v.valid)
	}
	invalids["ProducerClass"] = ProducerClass("").valid
	for _, v := range AllStageNames {
		valids["StageName"] = append(valids["StageName"], v.valid)
	}
	invalids["StageName"] = StageName("").valid
	for _, v := range AllRoleNames {
		valids["RoleName"] = append(valids["RoleName"], v.valid)
	}
	invalids["RoleName"] = RoleName("").valid
	for _, v := range AllLaunchShapes {
		valids["LaunchShape"] = append(valids["LaunchShape"], v.valid)
	}
	invalids["LaunchShape"] = LaunchShape("").valid
	for _, v := range AllLineageRelations {
		valids["LineageRelation"] = append(valids["LineageRelation"], v.valid)
	}
	invalids["LineageRelation"] = LineageRelation("").valid
	for _, v := range AllAlternateAgentQualifications {
		valids["AlternateAgentQualification"] = append(valids["AlternateAgentQualification"], v.valid)
	}
	invalids["AlternateAgentQualification"] = AlternateAgentQualification("").valid
	for _, v := range AllTaskLineSources {
		valids["TaskLineSource"] = append(valids["TaskLineSource"], v.valid)
	}
	invalids["TaskLineSource"] = TaskLineSource("").valid
	for _, v := range AllTaskLineSelectionTiers {
		valids["TaskLineSelectionTier"] = append(valids["TaskLineSelectionTier"], v.valid)
	}
	invalids["TaskLineSelectionTier"] = TaskLineSelectionTier("").valid
	for _, v := range AllTaskLineEncodings {
		valids["TaskLineEncoding"] = append(valids["TaskLineEncoding"], v.valid)
	}
	invalids["TaskLineEncoding"] = TaskLineEncoding("").valid
	for _, v := range AllTaskLineChangeEncodings {
		valids["TaskLineChangeEncoding"] = append(valids["TaskLineChangeEncoding"], v.valid)
	}
	invalids["TaskLineChangeEncoding"] = TaskLineChangeEncoding("").valid
	for _, v := range AllTriageOutcomes {
		valids["TriageOutcome"] = append(valids["TriageOutcome"], v.valid)
	}
	invalids["TriageOutcome"] = TriageOutcome("").valid
	for _, v := range AllTriageTiers {
		valids["TriageTier"] = append(valids["TriageTier"], v.valid)
	}
	invalids["TriageTier"] = TriageTier("").valid
	for _, v := range AllAgentSelectionSources {
		valids["AgentSelectionSource"] = append(valids["AgentSelectionSource"], v.valid)
	}
	invalids["AgentSelectionSource"] = AgentSelectionSource("").valid
	for _, v := range AllWorkspaceHydrations {
		valids["WorkspaceHydration"] = append(valids["WorkspaceHydration"], v.valid)
	}
	invalids["WorkspaceHydration"] = WorkspaceHydration("").valid
	for _, v := range AllProjectReadinessChecks {
		valids["ProjectReadinessCheck"] = append(valids["ProjectReadinessCheck"], v.valid)
	}
	invalids["ProjectReadinessCheck"] = ProjectReadinessCheck("").valid
	for _, v := range AllProjectReadinessStatuses {
		valids["ProjectReadinessStatus"] = append(valids["ProjectReadinessStatus"], v.valid)
	}
	invalids["ProjectReadinessStatus"] = ProjectReadinessStatus("").valid
	for _, v := range AllArtifactKinds {
		valids["ArtifactKind"] = append(valids["ArtifactKind"], v.valid)
	}
	invalids["ArtifactKind"] = ArtifactKind("").valid
	for _, v := range AllInitiatorTypes {
		valids["InitiatorType"] = append(valids["InitiatorType"], v.valid)
	}
	invalids["InitiatorType"] = InitiatorType("").valid
	for _, v := range AllInitiatorModes {
		valids["InitiatorMode"] = append(valids["InitiatorMode"], v.valid)
	}
	invalids["InitiatorMode"] = InitiatorMode("").valid
	for _, v := range AllAgentVendors {
		valids["AgentVendor"] = append(valids["AgentVendor"], v.valid)
	}
	invalids["AgentVendor"] = AgentVendor("").valid
	for _, v := range AllVendorInstructionDeliveries {
		valids["VendorInstructionDelivery"] = append(
			valids["VendorInstructionDelivery"], v.valid,
		)
	}
	invalids["VendorInstructionDelivery"] = VendorInstructionDelivery("").valid
	for _, v := range AllDeliveryStatuses {
		valids["DeliveryStatus"] = append(valids["DeliveryStatus"], v.valid)
	}
	invalids["DeliveryStatus"] = DeliveryStatus("").valid
	for _, v := range AllDeviceStatuses {
		valids["DeviceStatus"] = append(valids["DeviceStatus"], v.valid)
	}
	invalids["DeviceStatus"] = DeviceStatus("").valid
	for _, v := range AllDeviceCredentialKinds {
		valids["DeviceCredentialKind"] = append(valids["DeviceCredentialKind"], v.valid)
	}
	invalids["DeviceCredentialKind"] = DeviceCredentialKind("").valid
	for _, v := range AllInterruptionClasses {
		valids["InterruptionClass"] = append(valids["InterruptionClass"], v.valid)
	}
	invalids["InterruptionClass"] = InterruptionClass("").valid
	for _, v := range AllActions {
		valids["Action"] = append(valids["Action"], v.valid)
	}
	invalids["Action"] = Action("").valid
	for _, v := range AllPriorities {
		valids["Priority"] = append(valids["Priority"], v.valid)
	}
	invalids["Priority"] = Priority("").valid
	for _, v := range AllItemStatuses {
		valids["ItemStatus"] = append(valids["ItemStatus"], v.valid)
	}
	invalids["ItemStatus"] = ItemStatus("").valid
	for _, v := range AllSensitivityClasses {
		valids["SensitivityClass"] = append(valids["SensitivityClass"], v.valid)
	}
	invalids["SensitivityClass"] = SensitivityClass("").valid
	for _, v := range AllHeadBindings {
		valids["HeadBinding"] = append(valids["HeadBinding"], v.valid)
	}
	invalids["HeadBinding"] = HeadBinding("").valid
	for _, v := range AllAuthors {
		valids["Author"] = append(valids["Author"], v.valid)
	}
	invalids["Author"] = Author("").valid
	for _, v := range AllProvenanceSources {
		valids["ProvenanceSource"] = append(valids["ProvenanceSource"], v.valid)
	}
	invalids["ProvenanceSource"] = ProvenanceSource("").valid
	for _, v := range AllWorkflowPolicyKeys {
		valids["WorkflowPolicyKey"] = append(valids["WorkflowPolicyKey"], v.valid)
	}
	invalids["WorkflowPolicyKey"] = WorkflowPolicyKey("").valid
	for _, v := range AllWorkflowPolicyScopes {
		valids["WorkflowPolicyScope"] = append(valids["WorkflowPolicyScope"], v.valid)
	}
	invalids["WorkflowPolicyScope"] = WorkflowPolicyScope("").valid
	for _, v := range AllWorkflowPolicyOrigins {
		valids["WorkflowPolicyOrigin"] = append(valids["WorkflowPolicyOrigin"], v.valid)
	}
	invalids["WorkflowPolicyOrigin"] = WorkflowPolicyOrigin("").valid
	for _, v := range AllOperatorMessageStates {
		valids["OperatorMessageState"] = append(valids["OperatorMessageState"], v.valid)
	}
	invalids["OperatorMessageState"] = OperatorMessageState("").valid
	for _, v := range AllOperatorMessageRefusals {
		valids["OperatorMessageRefusal"] = append(valids["OperatorMessageRefusal"], v.valid)
	}
	invalids["OperatorMessageRefusal"] = OperatorMessageRefusal("").valid
	for _, v := range AllInstanceSettingsSections {
		valids["InstanceSettingsSection"] = append(valids["InstanceSettingsSection"], v.valid)
	}
	invalids["InstanceSettingsSection"] = InstanceSettingsSection("").valid
	for _, v := range AllExecutionPauseStates {
		valids["ExecutionPauseState"] = append(valids["ExecutionPauseState"], v.valid)
	}
	invalids["ExecutionPauseState"] = ExecutionPauseState("").valid
	for _, v := range AllProjectSettingsSections {
		valids["ProjectSettingsSection"] = append(valids["ProjectSettingsSection"], v.valid)
	}
	invalids["ProjectSettingsSection"] = ProjectSettingsSection("").valid
	for _, v := range AllPRExecutionModes {
		valids["PRExecutionMode"] = append(valids["PRExecutionMode"], v.valid)
	}
	invalids["PRExecutionMode"] = PRExecutionMode("").valid
	for _, v := range AllAutomationChangePolicies {
		valids["AutomationChangePolicy"] = append(valids["AutomationChangePolicy"], v.valid)
	}
	invalids["AutomationChangePolicy"] = AutomationChangePolicy("").valid
	for _, v := range AllTokenPermissionsModes {
		valids["TokenPermissionsMode"] = append(valids["TokenPermissionsMode"], v.valid)
	}
	invalids["TokenPermissionsMode"] = TokenPermissionsMode("").valid
	for _, v := range AllReviewModes {
		valids["ReviewMode"] = append(valids["ReviewMode"], v.valid)
	}
	invalids["ReviewMode"] = ReviewMode("").valid
	for _, v := range AllExternalReviewForges {
		valids["ExternalReviewForge"] = append(valids["ExternalReviewForge"], v.valid)
	}
	invalids["ExternalReviewForge"] = ExternalReviewForge("").valid
	for _, v := range AllFindingProvenanceClasses {
		valids["FindingProvenanceClass"] = append(valids["FindingProvenanceClass"], v.valid)
	}
	invalids["FindingProvenanceClass"] = FindingProvenanceClass("").valid
	for _, v := range AllExternalReviewAuthorities {
		valids["ExternalReviewAuthority"] = append(valids["ExternalReviewAuthority"], v.valid)
	}
	invalids["ExternalReviewAuthority"] = ExternalReviewAuthority("").valid
	for _, v := range AllIssueCommentWorkflowChanges {
		valids["IssueCommentWorkflowChange"] = append(valids["IssueCommentWorkflowChange"], v.valid)
	}
	invalids["IssueCommentWorkflowChange"] = IssueCommentWorkflowChange("").valid
	for _, v := range AllCandidateFindingClasses {
		valids["CandidateFindingClass"] = append(valids["CandidateFindingClass"], v.valid)
	}
	invalids["CandidateFindingClass"] = CandidateFindingClass("").valid
	for _, v := range AllControlPlaneCategories {
		valids["ControlPlaneCategory"] = append(valids["ControlPlaneCategory"], v.valid)
	}
	invalids["ControlPlaneCategory"] = ControlPlaneCategory("").valid
	for _, v := range AllFindingDispositions {
		valids["FindingDisposition"] = append(valids["FindingDisposition"], v.valid)
	}
	invalids["FindingDisposition"] = FindingDisposition("").valid
	for _, v := range AllCandidateFindingOrigins {
		valids["CandidateFindingOrigin"] = append(valids["CandidateFindingOrigin"], v.valid)
	}
	invalids["CandidateFindingOrigin"] = CandidateFindingOrigin("").valid
	for _, v := range AllVerificationOutcomes {
		valids["VerificationOutcome"] = append(valids["VerificationOutcome"], v.valid)
	}
	invalids["VerificationOutcome"] = VerificationOutcome("").valid
	for _, v := range AllRunnerCapabilities {
		valids["RunnerCapability"] = append(valids["RunnerCapability"], v.valid)
	}
	invalids["RunnerCapability"] = RunnerCapability("").valid
	for _, v := range AllRunnerBackendClasses {
		valids["RunnerBackendClass"] = append(valids["RunnerBackendClass"], v.valid)
	}
	invalids["RunnerBackendClass"] = RunnerBackendClass("").valid
	for _, v := range AllConformanceOutcomes {
		valids["ConformanceOutcome"] = append(valids["ConformanceOutcome"], v.valid)
	}
	invalids["ConformanceOutcome"] = ConformanceOutcome("").valid
	for _, v := range AllOperatingModes {
		valids["OperatingMode"] = append(valids["OperatingMode"], v.valid)
	}
	invalids["OperatingMode"] = OperatingMode("").valid
	for _, v := range AllCredentialModes {
		valids["CredentialMode"] = append(valids["CredentialMode"], v.valid)
	}
	invalids["CredentialMode"] = CredentialMode("").valid
	for _, v := range AllEgressProfiles {
		valids["EgressProfile"] = append(valids["EgressProfile"], v.valid)
	}
	invalids["EgressProfile"] = EgressProfile("").valid
	for _, v := range AllRefreshStrategies {
		valids["RefreshStrategy"] = append(valids["RefreshStrategy"], v.valid)
	}
	invalids["RefreshStrategy"] = RefreshStrategy("").valid
	for _, v := range AllAuthProviders {
		valids["AuthProvider"] = append(valids["AuthProvider"], v.valid)
	}
	invalids["AuthProvider"] = AuthProvider("").valid
	for _, v := range AllCredentialIntegrityFindings {
		valids["CredentialIntegrityFinding"] = append(valids["CredentialIntegrityFinding"], v.valid)
	}
	invalids["CredentialIntegrityFinding"] = CredentialIntegrityFinding("").valid
	for _, v := range AllHarnessClientKinds {
		valids["HarnessClientKind"] = append(valids["HarnessClientKind"], v.valid)
	}
	invalids["HarnessClientKind"] = HarnessClientKind("").valid
	for _, v := range AllAuthMethods {
		valids["AuthMethod"] = append(valids["AuthMethod"], v.valid)
	}
	invalids["AuthMethod"] = AuthMethod("").valid
	for _, v := range AllLaunchCapabilities {
		valids["LaunchCapability"] = append(valids["LaunchCapability"], v.valid)
	}
	invalids["LaunchCapability"] = LaunchCapability("").valid
	for _, v := range AllEffortLevels {
		valids["EffortLevel"] = append(valids["EffortLevel"], v.valid)
	}
	invalids["EffortLevel"] = EffortLevel("").valid
	for _, v := range AllModelListModes {
		valids["ModelListMode"] = append(valids["ModelListMode"], v.valid)
	}
	invalids["ModelListMode"] = ModelListMode("").valid
	for _, v := range AllSessionModes {
		valids["SessionMode"] = append(valids["SessionMode"], v.valid)
	}
	invalids["SessionMode"] = SessionMode("").valid
	for _, v := range AllAuxiliaryInferencePolicies {
		valids["AuxiliaryInferencePolicy"] = append(valids["AuxiliaryInferencePolicy"], v.valid)
	}
	invalids["AuxiliaryInferencePolicy"] = AuxiliaryInferencePolicy("").valid
	for _, v := range AllIntakeOccurrenceStates {
		valids["IntakeOccurrenceState"] = append(valids["IntakeOccurrenceState"], v.valid)
	}
	invalids["IntakeOccurrenceState"] = IntakeOccurrenceState("").valid
	for _, v := range AllIntakeStartRefusalReasons {
		valids["IntakeStartRefusalReason"] = append(valids["IntakeStartRefusalReason"], v.valid)
	}
	invalids["IntakeStartRefusalReason"] = IntakeStartRefusalReason("").valid
	for _, v := range AllIntakeSupersessionReasons {
		valids["IntakeSupersessionReason"] = append(valids["IntakeSupersessionReason"], v.valid)
	}
	invalids["IntakeSupersessionReason"] = IntakeSupersessionReason("").valid
	for _, v := range AllSpecificationSourceKinds {
		valids["SpecificationSourceKind"] = append(valids["SpecificationSourceKind"], v.valid)
	}
	invalids["SpecificationSourceKind"] = SpecificationSourceKind("").valid
	for _, v := range AllProductionAttemptKinds {
		valids["ProductionAttemptKind"] = append(valids["ProductionAttemptKind"], v.valid)
	}
	invalids["ProductionAttemptKind"] = ProductionAttemptKind("").valid
	for _, v := range AllBackupHealthStatuses {
		valids["BackupHealthStatus"] = append(valids["BackupHealthStatus"], v.valid)
	}
	invalids["BackupHealthStatus"] = BackupHealthStatus("").valid
	for _, v := range AllUnattendedOperationStates {
		valids["UnattendedOperationState"] = append(valids["UnattendedOperationState"], v.valid)
	}
	invalids["UnattendedOperationState"] = UnattendedOperationState("").valid
	for _, v := range AllUnattendedAdmissions {
		valids["UnattendedAdmission"] = append(valids["UnattendedAdmission"], v.valid)
	}
	invalids["UnattendedAdmission"] = UnattendedAdmission("").valid
	for _, v := range AllUnattendedStopKinds {
		valids["UnattendedStopKind"] = append(valids["UnattendedStopKind"], v.valid)
	}
	invalids["UnattendedStopKind"] = UnattendedStopKind("").valid
	for _, v := range AllUpdateDrainStates {
		valids["UpdateDrainState"] = append(valids["UpdateDrainState"], v.valid)
	}
	invalids["UpdateDrainState"] = UpdateDrainState("").valid
	for _, v := range AllRestartBlockerKinds {
		valids["RestartBlockerKind"] = append(valids["RestartBlockerKind"], v.valid)
	}
	invalids["RestartBlockerKind"] = RestartBlockerKind("").valid
	for _, v := range AllExecutionHostConditions {
		valids["ExecutionHostCondition"] = append(valids["ExecutionHostCondition"], v.valid)
	}
	invalids["ExecutionHostCondition"] = ExecutionHostCondition("").valid
	for _, v := range AllControlPlaneModes {
		valids["ControlPlaneMode"] = append(valids["ControlPlaneMode"], v.valid)
	}
	invalids["ControlPlaneMode"] = ControlPlaneMode("").valid
	for _, v := range AllRemoteHeadModes {
		valids["RemoteHeadMode"] = append(valids["RemoteHeadMode"], v.valid)
	}
	invalids["RemoteHeadMode"] = RemoteHeadMode("").valid
	for _, v := range AllSupersessionKinds {
		valids["SupersessionKind"] = append(valids["SupersessionKind"], v.valid)
	}
	invalids["SupersessionKind"] = SupersessionKind("").valid
	for _, v := range AllRunMilestoneKinds {
		valids["RunMilestoneKind"] = append(valids["RunMilestoneKind"], v.valid)
	}
	invalids["RunMilestoneKind"] = RunMilestoneKind("").valid
	for _, v := range AllObservedInvocationStatuses {
		valids["ObservedInvocationStatus"] = append(valids["ObservedInvocationStatus"], v.valid)
	}
	invalids["ObservedInvocationStatus"] = ObservedInvocationStatus("").valid
	for _, v := range AllRunHoldReasons {
		valids["RunHoldReason"] = append(valids["RunHoldReason"], v.valid)
	}
	invalids["RunHoldReason"] = RunHoldReason("").valid
	for _, v := range AllAttemptPurposes {
		valids["AttemptPurpose"] = append(valids["AttemptPurpose"], v.valid)
	}
	invalids["AttemptPurpose"] = AttemptPurpose("").valid
	for _, v := range AllAdmissionChecks {
		valids["AdmissionCheck"] = append(valids["AdmissionCheck"], v.valid)
	}
	invalids["AdmissionCheck"] = AdmissionCheck("").valid
	for _, v := range AllAgentSelectionParts {
		valids["AgentSelectionPart"] = append(valids["AgentSelectionPart"], v.valid)
	}
	invalids["AgentSelectionPart"] = AgentSelectionPart("").valid
	for _, v := range AllRunLifecycles {
		valids["RunLifecycle"] = append(valids["RunLifecycle"], v.valid)
	}
	invalids["RunLifecycle"] = RunLifecycle("").valid
	for _, v := range AllTaskLifecycles {
		valids["TaskLifecycle"] = append(valids["TaskLifecycle"], v.valid)
	}
	invalids["TaskLifecycle"] = TaskLifecycle("").valid
	for _, v := range AllInvocationLivenesses {
		valids["InvocationLiveness"] = append(valids["InvocationLiveness"], v.valid)
	}
	invalids["InvocationLiveness"] = InvocationLiveness("").valid
	for _, v := range AllScheduleKinds {
		valids["ScheduleKind"] = append(valids["ScheduleKind"], v.valid)
	}
	invalids["ScheduleKind"] = ScheduleKind("").valid
	for _, v := range AllScheduleStatuses {
		valids["ScheduleStatus"] = append(valids["ScheduleStatus"], v.valid)
	}
	invalids["ScheduleStatus"] = ScheduleStatus("").valid
	for _, v := range AllScheduleResolutionReasons {
		valids["ScheduleResolutionReason"] = append(valids["ScheduleResolutionReason"], v.valid)
	}
	invalids["ScheduleResolutionReason"] = ScheduleResolutionReason("").valid
	for _, v := range AllScheduleSubjectTypes {
		valids["ScheduleSubjectType"] = append(valids["ScheduleSubjectType"], v.valid)
	}
	invalids["ScheduleSubjectType"] = ScheduleSubjectType("").valid
	for _, v := range AllScheduleOccurrenceStatuses {
		valids["ScheduleOccurrenceStatus"] = append(valids["ScheduleOccurrenceStatus"], v.valid)
	}
	invalids["ScheduleOccurrenceStatus"] = ScheduleOccurrenceStatus("").valid
	for _, v := range AllScheduleOccurrenceOutcomes {
		valids["ScheduleOccurrenceOutcome"] = append(valids["ScheduleOccurrenceOutcome"], v.valid)
	}
	invalids["ScheduleOccurrenceOutcome"] = ScheduleOccurrenceOutcome("").valid
	for _, v := range AllCompletionCriterionKinds {
		valids["CompletionCriterionKind"] = append(valids["CompletionCriterionKind"], v.valid)
	}
	invalids["CompletionCriterionKind"] = CompletionCriterionKind("").valid
	for _, v := range AllPullRequestStates {
		valids["PullRequestState"] = append(valids["PullRequestState"], v.valid)
	}
	invalids["PullRequestState"] = PullRequestState("").valid
	for _, v := range AllIssueStates {
		valids["IssueState"] = append(valids["IssueState"], v.valid)
	}
	invalids["IssueState"] = IssueState("").valid
	for _, v := range AllReadinessInvalidationReasons {
		valids["ReadinessInvalidationReason"] = append(valids["ReadinessInvalidationReason"], v.valid)
	}
	invalids["ReadinessInvalidationReason"] = ReadinessInvalidationReason("").valid
	for _, v := range AllReviewAttentions {
		valids["ReviewAttention"] = append(valids["ReviewAttention"], v.valid)
	}
	invalids["ReviewAttention"] = ReviewAttention("").valid
	for _, v := range AllReviewExcerptSides {
		valids["ReviewExcerptSide"] = append(valids["ReviewExcerptSide"], v.valid)
	}
	invalids["ReviewExcerptSide"] = ReviewExcerptSide("").valid
	for _, v := range AllReviewExcerptUnresolved {
		valids["ReviewExcerptUnresolved"] = append(valids["ReviewExcerptUnresolved"], v.valid)
	}
	invalids["ReviewExcerptUnresolved"] = ReviewExcerptUnresolved("").valid
	for _, v := range AllReviewGuideCaps {
		valids["ReviewGuideCap"] = append(valids["ReviewGuideCap"], v.valid)
	}
	invalids["ReviewGuideCap"] = ReviewGuideCap("").valid
	for _, v := range AllReviewGuideOmissions {
		valids["ReviewGuideOmission"] = append(valids["ReviewGuideOmission"], v.valid)
	}
	invalids["ReviewGuideOmission"] = ReviewGuideOmission("").valid
	for _, v := range AllClaimMediaTypes {
		valids["ClaimMediaType"] = append(valids["ClaimMediaType"], v.valid)
	}
	invalids["ClaimMediaType"] = ClaimMediaType("").valid
	for _, v := range AllEvidenceMediaTypes {
		valids["EvidenceMediaType"] = append(valids["EvidenceMediaType"], v.valid)
	}
	invalids["EvidenceMediaType"] = EvidenceMediaType("").valid
	for _, v := range AllEvidenceSources {
		valids["EvidenceSource"] = append(valids["EvidenceSource"], v.valid)
	}
	invalids["EvidenceSource"] = EvidenceSource("").valid
	for _, v := range AllEvidenceAvailabilities {
		valids["EvidenceAvailability"] = append(valids["EvidenceAvailability"], v.valid)
	}
	invalids["EvidenceAvailability"] = EvidenceAvailability("").valid
	for _, v := range AllConnectionModes {
		valids["ConnectionMode"] = append(valids["ConnectionMode"], v.valid)
	}
	invalids["ConnectionMode"] = ConnectionMode("").valid
	for _, v := range AllDeviceScopes {
		valids["DeviceScope"] = append(valids["DeviceScope"], v.valid)
	}
	invalids["DeviceScope"] = DeviceScope("").valid
	for _, v := range AllCommitPlanModes {
		valids["CommitPlanMode"] = append(valids["CommitPlanMode"], v.valid)
	}
	invalids["CommitPlanMode"] = CommitPlanMode("").valid
	for _, v := range AllExecutionOutcomeStatuses {
		valids["ExecutionOutcomeStatus"] = append(valids["ExecutionOutcomeStatus"], v.valid)
	}
	invalids["ExecutionOutcomeStatus"] = ExecutionOutcomeStatus("").valid
	for _, v := range AllMessageRulesets {
		valids["MessageRuleset"] = append(valids["MessageRuleset"], v.valid)
	}
	invalids["MessageRuleset"] = MessageRuleset("").valid
	for _, v := range AllIssueTextRulesets {
		valids["IssueTextRuleset"] = append(valids["IssueTextRuleset"], v.valid)
	}
	invalids["IssueTextRuleset"] = IssueTextRuleset("").valid
	for _, v := range AllScreeningVerdicts {
		valids["ScreeningVerdict"] = append(valids["ScreeningVerdict"], v.valid)
	}
	invalids["ScreeningVerdict"] = ScreeningVerdict("").valid
	for _, v := range AllFollowUpSourceKinds {
		valids["FollowUpSourceKind"] = append(valids["FollowUpSourceKind"], v.valid)
	}
	invalids["FollowUpSourceKind"] = FollowUpSourceKind("").valid
	for _, v := range AllFollowUpFilingOutcomes {
		valids["FollowUpFilingOutcome"] = append(valids["FollowUpFilingOutcome"], v.valid)
	}
	invalids["FollowUpFilingOutcome"] = FollowUpFilingOutcome("").valid
	for _, v := range AllFollowUpFilingResponseClasses {
		valids["FollowUpFilingResponseClass"] = append(valids["FollowUpFilingResponseClass"], v.valid)
	}
	invalids["FollowUpFilingResponseClass"] = FollowUpFilingResponseClass("").valid
	for _, v := range AllFollowUpFilingRefusalReasons {
		valids["FollowUpFilingRefusalReason"] = append(valids["FollowUpFilingRefusalReason"], v.valid)
	}
	invalids["FollowUpFilingRefusalReason"] = FollowUpFilingRefusalReason("").valid
	for _, v := range AllNativeReviewKinds {
		valids["NativeReviewKind"] = append(valids["NativeReviewKind"], v.valid)
	}
	invalids["NativeReviewKind"] = NativeReviewKind("").valid
	for _, v := range AllNativeReviewProviders {
		valids["NativeReviewProvider"] = append(valids["NativeReviewProvider"], v.valid)
	}
	invalids["NativeReviewProvider"] = NativeReviewProvider("").valid
	for _, v := range AllShadowReviewSources {
		valids["ShadowReviewSource"] = append(valids["ShadowReviewSource"], v.valid)
	}
	invalids["ShadowReviewSource"] = ShadowReviewSource("").valid
	for _, v := range AllClassifierAccuracyAssessments {
		valids["ClassifierAccuracyAssessment"] = append(valids["ClassifierAccuracyAssessment"], v.valid)
	}
	invalids["ClassifierAccuracyAssessment"] = ClassifierAccuracyAssessment("").valid
	for _, v := range AllReviewFailureClasses {
		valids["ReviewFailureClass"] = append(valids["ReviewFailureClass"], v.valid)
	}
	invalids["ReviewFailureClass"] = ReviewFailureClass("").valid
	for _, v := range AllFailureCauses {
		valids["FailureCause"] = append(valids["FailureCause"], v.valid)
	}
	invalids["FailureCause"] = FailureCause("").valid
	for _, v := range AllWardChecks {
		valids["WardCheck"] = append(valids["WardCheck"], v.valid)
	}
	invalids["WardCheck"] = WardCheck("").valid
	for _, v := range AllRetryOutlooks {
		valids["RetryOutlook"] = append(valids["RetryOutlook"], v.valid)
	}
	invalids["RetryOutlook"] = RetryOutlook("").valid
	for _, v := range AllFailureDispositions {
		valids["FailureDisposition"] = append(valids["FailureDisposition"], v.valid)
	}
	invalids["FailureDisposition"] = FailureDisposition("").valid
	for _, v := range AllReviewOutcomes {
		valids["ReviewOutcome"] = append(valids["ReviewOutcome"], v.valid)
	}
	invalids["ReviewOutcome"] = ReviewOutcome("").valid
	for _, v := range AllReviewDispositions {
		valids["ReviewDisposition"] = append(valids["ReviewDisposition"], v.valid)
	}
	invalids["ReviewDisposition"] = ReviewDisposition("").valid
	for _, v := range AllFindingSeverities {
		valids["FindingSeverity"] = append(valids["FindingSeverity"], v.valid)
	}
	invalids["FindingSeverity"] = FindingSeverity("").valid
	for _, v := range AllUsageSources {
		valids["UsageSource"] = append(valids["UsageSource"], v.valid)
	}
	invalids["UsageSource"] = UsageSource("").valid
	for _, v := range AllUsageMeasurementKinds {
		valids["UsageMeasurementKind"] = append(valids["UsageMeasurementKind"], v.valid)
	}
	invalids["UsageMeasurementKind"] = UsageMeasurementKind("").valid
	for _, v := range AllUsageCoverages {
		valids["UsageCoverage"] = append(valids["UsageCoverage"], v.valid)
	}
	invalids["UsageCoverage"] = UsageCoverage("").valid
	for _, v := range AllCollectionAttemptStatuses {
		valids["CollectionAttemptStatus"] = append(valids["CollectionAttemptStatus"], v.valid)
	}
	invalids["CollectionAttemptStatus"] = CollectionAttemptStatus("").valid
	for _, v := range AllAvailabilityAnswers {
		valids["AvailabilityAnswer"] = append(valids["AvailabilityAnswer"], v.valid)
	}
	invalids["AvailabilityAnswer"] = AvailabilityAnswer("").valid
	for _, v := range AllWindowStatuses {
		valids["WindowStatus"] = append(valids["WindowStatus"], v.valid)
	}
	invalids["WindowStatus"] = WindowStatus("").valid
	for _, v := range AllExhaustedMarkSources {
		valids["ExhaustedMarkSource"] = append(valids["ExhaustedMarkSource"], v.valid)
	}
	invalids["ExhaustedMarkSource"] = ExhaustedMarkSource("").valid
	for _, v := range AllLaunchReservationKinds {
		valids["LaunchReservationKind"] = append(valids["LaunchReservationKind"], v.valid)
	}
	invalids["LaunchReservationKind"] = LaunchReservationKind("").valid
	for _, v := range AllRebuildRefusals {
		valids["RebuildRefusal"] = append(valids["RebuildRefusal"], v.valid)
	}
	invalids["RebuildRefusal"] = RebuildRefusal("").valid
	for _, v := range AllImageUpkeepPendings {
		valids["ImageUpkeepPending"] = append(valids["ImageUpkeepPending"], v.valid)
	}
	invalids["ImageUpkeepPending"] = ImageUpkeepPending("").valid
	for _, v := range AllImageUpkeepRefusalClasses {
		valids["ImageUpkeepRefusalClass"] = append(valids["ImageUpkeepRefusalClass"], v.valid)
	}
	invalids["ImageUpkeepRefusalClass"] = ImageUpkeepRefusalClass("").valid
	for _, v := range AllTaskSubmissionOrigins {
		valids["TaskSubmissionOrigin"] = append(valids["TaskSubmissionOrigin"], v.valid)
	}
	invalids["TaskSubmissionOrigin"] = TaskSubmissionOrigin("").valid
	for _, v := range AllEffectKinds {
		valids["EffectKind"] = append(valids["EffectKind"], v.valid)
	}
	invalids["EffectKind"] = EffectKind("").valid
	for _, v := range AllProposalAdmissionSources {
		valids["ProposalAdmissionSource"] = append(valids["ProposalAdmissionSource"], v.valid)
	}
	invalids["ProposalAdmissionSource"] = ProposalAdmissionSource("").valid
	for _, v := range AllTaskProposalIntents {
		valids["TaskProposalIntent"] = append(valids["TaskProposalIntent"], v.valid)
	}
	invalids["TaskProposalIntent"] = TaskProposalIntent("").valid
	for _, v := range AllClosureProvenances {
		valids["ClosureProvenance"] = append(valids["ClosureProvenance"], v.valid)
	}
	invalids["ClosureProvenance"] = ClosureProvenance("").valid
	for _, v := range AllClosureFlagOrigins {
		valids["ClosureFlagOrigin"] = append(valids["ClosureFlagOrigin"], v.valid)
	}
	invalids["ClosureFlagOrigin"] = ClosureFlagOrigin("").valid
	for _, v := range AllClosureApprovalActors {
		valids["ClosureApprovalActor"] = append(valids["ClosureApprovalActor"], v.valid)
	}
	invalids["ClosureApprovalActor"] = ClosureApprovalActor("").valid
	for _, v := range AllRecommendationSources {
		valids["RecommendationSource"] = append(valids["RecommendationSource"], v.valid)
	}
	invalids["RecommendationSource"] = RecommendationSource("").valid
	for _, v := range AllGoalRelationships {
		valids["GoalRelationship"] = append(valids["GoalRelationship"], v.valid)
	}
	invalids["GoalRelationship"] = GoalRelationship("").valid
	for _, v := range AllWorkUnitCompatibilities {
		valids["WorkUnitCompatibility"] = append(valids["WorkUnitCompatibility"], v.valid)
	}
	invalids["WorkUnitCompatibility"] = WorkUnitCompatibility("").valid
	for _, v := range AllProposedCompatibilities {
		valids["ProposedCompatibility"] = append(valids["ProposedCompatibility"], v.valid)
	}
	invalids["ProposedCompatibility"] = ProposedCompatibility("").valid
	for _, v := range AllAdjudicationRoutes {
		valids["AdjudicationRoute"] = append(valids["AdjudicationRoute"], v.valid)
	}
	invalids["AdjudicationRoute"] = AdjudicationRoute("").valid
	for _, v := range AllAdjudicationProducers {
		valids["AdjudicationProducer"] = append(valids["AdjudicationProducer"], v.valid)
	}
	invalids["AdjudicationProducer"] = AdjudicationProducer("").valid
	for _, v := range AllAdjudicationConfidences {
		valids["AdjudicationConfidence"] = append(valids["AdjudicationConfidence"], v.valid)
	}
	invalids["AdjudicationConfidence"] = AdjudicationConfidence("").valid
	for _, v := range AllTaskLifecycleFactKinds {
		valids["TaskLifecycleFactKind"] = append(valids["TaskLifecycleFactKind"], v.valid)
	}
	invalids["TaskLifecycleFactKind"] = TaskLifecycleFactKind("").valid

	for name, checks := range valids {
		for i, check := range checks {
			if !check() {
				t.Errorf("%s member %d: valid() = false, want true", name, i)
			}
		}
	}
	for name, check := range invalids {
		if check() {
			t.Errorf("%s zero value: valid() = true, want false", name)
		}
	}
}

func TestDeliveryStatusVocabulary(t *testing.T) {
	want := map[DeliveryStatus]bool{
		DeliverySubmitted:       true,
		DeliveryChannelAccepted: true,
		DeliveryOpened:          true,
	}
	if len(AllDeliveryStatuses) != len(want) {
		t.Fatalf("AllDeliveryStatuses = %v, want exactly %d honest statuses", AllDeliveryStatuses, len(want))
	}
	for _, s := range AllDeliveryStatuses {
		if !want[s] {
			t.Errorf("unexpected delivery status %q", s)
		}
		if strings.Contains(strings.ToLower(string(s)), "deliver") {
			t.Errorf("delivery status %q implies delivery; channel acceptance is never called delivered", s)
		}
	}
	if DeliveryChannelAccepted == "delivered" {
		t.Error("channel acceptance must not be represented as delivered")
	}
}

func TestSensitivityClassMoreRestrictiveThan(t *testing.T) {
	invalid := SensitivityClass("")
	order := []SensitivityClass{SensitivityNormal, SensitivitySensitive, SensitivityHigh}

	for i, lower := range order {
		for j, higher := range order {
			got := higher.MoreRestrictiveThan(lower)
			want := j > i
			if got != want {
				t.Fatalf("%q.MoreRestrictiveThan(%q) = %v, want %v", higher, lower, got, want)
			}
		}
	}
	for _, c := range order {
		if !invalid.MoreRestrictiveThan(c) {
			t.Fatalf("invalid class should be more restrictive than %q", c)
		}
		if c.MoreRestrictiveThan(invalid) {
			t.Fatalf("%q should not be more restrictive than the invalid class", c)
		}
	}
	if invalid.MoreRestrictiveThan(invalid) {
		t.Fatal("invalid class is not more restrictive than itself")
	}
}

func TestProposedCompatibilityWidensToItsTwinNeverAllowed(t *testing.T) {
	for _, proposed := range AllProposedCompatibilities {
		widened := proposed.compatibility()
		if widened == CompatibilityAllowed || string(widened) != string(proposed) || !widened.valid() {
			t.Errorf("%q.compatibility() = %q, want its valid non-allowed twin", proposed, widened)
		}
	}
}

func TestInvalidAdjudicationConfidenceNeverMeetsAValidThreshold(t *testing.T) {
	for _, threshold := range AllDispatchThresholds {
		for _, confidence := range []AdjudicationConfidence{"", "elevated"} {
			if confidence.meets(threshold) {
				t.Errorf("%q.meets(%q) = true, want false", confidence, threshold)
			}
		}
	}
}

func TestOrderedEnumSlicesKeepTheirOrder(t *testing.T) {
	t.Parallel()
	if want := []FindingSeverity{FindingSeverityP0, FindingSeverityP1, FindingSeverityP2, FindingSeverityP3}; !slices.Equal(AllFindingSeverities, want) {
		t.Errorf("AllFindingSeverities = %v, want severity order %v", AllFindingSeverities, want)
	}
	if want := []AdjudicationConfidence{ConfidenceLow, ConfidenceMedium, ConfidenceHigh}; !slices.Equal(AllAdjudicationConfidences, want) {
		t.Errorf("AllAdjudicationConfidences = %v, want ascending %v", AllAdjudicationConfidences, want)
	}
	if want := []DispatchThreshold{DispatchThresholdMedium, DispatchThresholdHigh}; !slices.Equal(AllDispatchThresholds, want) {
		t.Errorf("AllDispatchThresholds = %v, want ascending %v", AllDispatchThresholds, want)
	}
}
