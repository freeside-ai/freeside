package domain

import "errors"

var (
	ErrCardFactInconsistent                 = errors.New("card fact is inconsistent")
	ErrCardFactOutsideItem                  = errors.New("card fact is not valid for this attention type")
	ErrDecisionInvalid                      = errors.New("decision is invalid")
	ErrBlockedOutcomeInvalid                = errors.New("blocked outcome is invalid")
	ErrQuestionAnswerInvalid                = errors.New("question answer is invalid")
	ErrQuestionAnswersIncomplete            = errors.New("question answers must answer every decision once")
	ErrQuestionAnswerOptionUnknown          = errors.New("question answer names no option of its decision")
	ErrQuestionAnswerNoteRequired           = errors.New("a question answer that names no option requires a note")
	ErrRecommendationProvenanceInconsistent = errors.New("recommendation provenance does not match its source")
	ErrRecommendationSourceDigestMismatch   = errors.New("recommendation source digest does not match its canonical content")
)

// Sentinel validation errors. Validators wrap these with %w and context, so
// callers match a class with errors.Is without string comparison. Each names
// the invariant it guards.
var (
	// Enum-membership failures.
	ErrUnknownAttentionType             = errors.New("unknown attention type")
	ErrInvalidBlockedKind               = errors.New("invalid blocked kind")
	ErrInvalidAnswerRoute               = errors.New("invalid answer route")
	ErrInvalidSubjectType               = errors.New("invalid subject type")
	ErrInvalidProducerClass             = errors.New("invalid producer class")
	ErrInvalidArtifactKind              = errors.New("invalid artifact kind")
	ErrInvalidInitiatorType             = errors.New("invalid initiator type")
	ErrInvalidInitiatorMode             = errors.New("invalid initiator mode")
	ErrInvalidDeliveryStatus            = errors.New("invalid delivery status")
	ErrInvalidDeviceStatus              = errors.New("invalid device status")
	ErrInvalidCredentialKind            = errors.New("invalid device credential kind")
	ErrInvalidInterruptionClass         = errors.New("invalid interruption class")
	ErrInvalidAction                    = errors.New("invalid action")
	ErrInvalidCommandKind               = errors.New("invalid command kind")
	ErrInvalidPriority                  = errors.New("invalid priority")
	ErrInvalidItemStatus                = errors.New("invalid item status")
	ErrRetiredItemTypeOpen              = errors.New("retired attention type cannot be open")
	ErrInvalidSensitivityClass          = errors.New("invalid sensitivity class")
	ErrInvalidHeadBinding               = errors.New("invalid head binding")
	ErrInvalidAuthor                    = errors.New("invalid author")
	ErrInvalidConversationStatus        = errors.New("invalid conversation status")
	ErrInvalidProvenanceSource          = errors.New("invalid provenance source")
	ErrInvalidPRExecutionMode           = errors.New("invalid pr execution mode")
	ErrInvalidAutomationChanges         = errors.New("invalid automation change policy")
	ErrInvalidTokenPermissions          = errors.New("invalid token permissions mode")
	ErrInvalidReviewMode                = errors.New("invalid review mode")
	ErrInvalidExternalReviewForge       = errors.New("invalid external review forge")
	ErrInvalidExternalReviewAuthority   = errors.New("invalid external review authority")
	ErrInvalidFindingProvenanceClass    = errors.New("invalid finding provenance class")
	ErrInvalidReviewOutcome             = errors.New("invalid review outcome")
	ErrInvalidReviewDisposition         = errors.New("invalid review disposition")
	ErrInvalidReviewFailureClass        = errors.New("invalid review failure class")
	ErrInvalidFailureCause              = errors.New("invalid failure cause")
	ErrInvalidReviewCompletionEvidence  = errors.New("invalid review completion evidence digest")
	ErrInvalidCommitPlanMode            = errors.New("invalid commit plan mode")
	ErrUnknownMessageRuleset            = errors.New("message ruleset is not in the built-in ruleset registry")
	ErrInvalidCommitPlanNotice          = errors.New("invalid commit plan notice reason")
	ErrInvalidFindingClass              = errors.New("invalid candidate finding class")
	ErrInvalidFindingCategory           = errors.New("invalid control-plane category")
	ErrInvalidFindingDisposition        = errors.New("invalid finding disposition")
	ErrInvalidFindingOrigin             = errors.New("invalid candidate finding origin")
	ErrInvalidOutcome                   = errors.New("invalid verification outcome")
	ErrInvalidRunnerCapability          = errors.New("invalid runner capability")
	ErrInvalidRunnerBackendClass        = errors.New("invalid runner backend class")
	ErrInvalidConformanceOutcome        = errors.New("invalid conformance outcome")
	ErrInvalidOperatingMode             = errors.New("invalid operating mode")
	ErrInvalidCredentialMode            = errors.New("invalid credential mode")
	ErrInvalidEgressProfile             = errors.New("invalid egress profile")
	ErrInvalidWorkspaceHydration        = errors.New("invalid workspace hydration")
	ErrInvalidRefreshStrategy           = errors.New("invalid refresh strategy")
	ErrInvalidAuthProvider              = errors.New("invalid auth provider")
	ErrInvalidBackupHealthStatus        = errors.New("invalid backup health status")
	ErrInvalidExecOutcome               = errors.New("invalid execution outcome status")
	ErrInvalidRunMilestoneKind          = errors.New("invalid run milestone kind")
	ErrInvalidTaskEventKind             = errors.New("invalid task event kind")
	ErrInvalidObservedStatus            = errors.New("invalid observed invocation status")
	ErrInvalidRunHoldReason             = errors.New("invalid run hold reason")
	ErrInvalidAttemptPurpose            = errors.New("invalid attempt purpose")
	ErrInvalidAdmissionCheck            = errors.New("invalid admission check")
	ErrInvalidAgentSelectionPart        = errors.New("invalid agent selection part")
	ErrInvalidRunOutcome                = errors.New("invalid run outcome")
	ErrInvalidScheduleKind              = errors.New("invalid schedule kind")
	ErrInvalidScheduleStatus            = errors.New("invalid schedule status")
	ErrInvalidScheduleSubjectType       = errors.New("invalid schedule subject type")
	ErrInvalidScheduleResolution        = errors.New("invalid schedule resolution reason")
	ErrInvalidScheduleOccurrenceStatus  = errors.New("invalid schedule occurrence status")
	ErrInvalidScheduleOccurrenceOutcome = errors.New("invalid schedule occurrence outcome")
	ErrInvalidCompletionCriterion       = errors.New("invalid work-unit completion criterion")
	ErrInvalidPullRequestState          = errors.New("invalid pull request state")
	ErrInvalidIssueState                = errors.New("invalid issue state")
	ErrInvalidNativeReviewProvider      = errors.New("invalid native review provider")
	ErrInvalidNativeReviewKind          = errors.New("invalid native review kind")
	ErrInvalidRequirementKind           = errors.New("invalid requirement kind")
	ErrInvalidAdvisoryOutcome           = errors.New("invalid advisory outcome")
	ErrInvalidReadinessVerdictClass     = errors.New("invalid readiness verdict class")
	ErrInvalidReadinessRequirementState = errors.New("invalid readiness requirement state")
	ErrInvalidWaiverGrantingAuthority   = errors.New("invalid waiver granting authority")
	ErrInvalidVerificationCheckClass    = errors.New("invalid verification check class")
	ErrInvalidWaiverLifecycleStatus     = errors.New("invalid waiver lifecycle status")
	ErrInvalidEffectKind                = errors.New("invalid effect kind")
	ErrInvalidProposalAdmissionSource   = errors.New("invalid proposal admission source")
	ErrInvalidIntakeOccurrenceState     = errors.New("invalid intake occurrence state")
	ErrInvalidIntakeStartRefusalReason  = errors.New("invalid intake start refusal reason")
	ErrInvalidIntakeSupersessionReason  = errors.New("invalid intake supersession reason")
	ErrInvalidSpecificationSourceKind   = errors.New("invalid specification source kind")
	ErrInvalidProductionAttemptKind     = errors.New("invalid production attempt kind")
	ErrInvalidFindingSeverity           = errors.New("invalid finding severity")
	ErrInvalidHarnessClientKind         = errors.New("invalid harness client kind")
	ErrInvalidAuthMethod                = errors.New("invalid auth method")
	ErrInvalidAgentVendor               = errors.New("invalid agent vendor")
	ErrInvalidStageName                 = errors.New("invalid stage name")
	ErrInvalidEffortLevel               = errors.New("invalid effort level")
	ErrInvalidLaunchCapability          = errors.New("invalid launch capability")
	ErrInvalidAuxiliaryInference        = errors.New("invalid auxiliary inference policy")
	ErrInvalidSessionMode               = errors.New("invalid launch session mode")
	ErrInvalidShadowReviewSource        = errors.New("invalid shadow review source")
	ErrInvalidClassifierAssessment      = errors.New("invalid classifier accuracy assessment")
	ErrInvalidRecommendationSource      = errors.New("invalid recommendation source")
	ErrInvalidJudgmentSite              = errors.New("invalid judgment site")
	ErrInvalidUsageSource               = errors.New("invalid usage source")
	ErrInvalidUsageMeasurementKind      = errors.New("invalid usage measurement kind")
	ErrInvalidUsageCoverage             = errors.New("invalid usage coverage")
	ErrInvalidCollectionAttemptStatus   = errors.New("invalid collection attempt status")
	ErrInvalidAvailabilityAnswer        = errors.New("invalid availability answer")
	ErrInvalidWindowStatus              = errors.New("invalid window status")
	ErrInvalidExhaustedMarkSource       = errors.New("invalid exhausted mark source")
	ErrInvalidEvidenceMediaType         = errors.New("invalid evidence media type")
	ErrInvalidEvidenceSource            = errors.New("invalid evidence source")
	ErrInvalidEvidenceAvailability      = errors.New("invalid evidence availability")

	// Structural failures.
	ErrEmptyID    = errors.New("required identifier is empty")
	ErrEmptyField = errors.New("required field is empty")
	// ErrNoActions is raised by signet's per-type action policy, not by
	// structural validation: an empty requested_decision is structurally valid
	// (the read-only blocked type offers none, plan §4).
	ErrNoActions                     = errors.New("attention item offers no requested decision")
	ErrNonPositiveSeq                = errors.New("message sequence must be positive")
	ErrNonPositive                   = errors.New("value must be positive")
	ErrNegativeSize                  = errors.New("size must be non-negative")
	ErrEvidenceSourceMismatch        = errors.New("evidence metadata source does not match its container")
	ErrClaimTextMediaTypeMismatch    = errors.New("claim text media type does not equal its evidence metadata media type")
	ErrInvertedRange                 = errors.New("line range start is greater than end")
	ErrUnfingerprintableFinding      = errors.New("finding lacks the fields required for a cross-round fingerprint")
	ErrParentKeyMismatch             = errors.New("child record's parent key does not match its enclosing record")
	ErrStatusMissingTimestamp        = errors.New("status lacks its corresponding timestamp")
	ErrStatusTimestampTooStrong      = errors.New("record carries a timestamp stronger than its status")
	ErrMissingTimestamp              = errors.New("required timestamp is zero")
	ErrTimestampOutOfOrder           = errors.New("timestamps are out of lifecycle order")
	ErrConsumptionInconsistent       = errors.New("pairing code consumption fields are internally inconsistent")
	ErrSubjectRunIDMismatch          = errors.New("subject type must not carry a run_id")
	ErrForeignDelivery               = errors.New("delivery belongs to a different item")
	ErrDuplicate                     = errors.New("duplicate identity in a collection")
	ErrInconsistentTiming            = errors.New("timing summary is internally inconsistent")
	ErrNonContiguous                 = errors.New("ordinals must be contiguous and increasing from one")
	ErrEvidenceHeadMismatch          = errors.New("evidence artifact head does not match the item's pr_head_sha")
	ErrArtifactIdentityConflict      = errors.New("artifact id maps to conflicting digests or spans evidence and claims")
	ErrProvenanceInconsistent        = errors.New("provenance fields are internally inconsistent")
	ErrNonAgentClaim                 = errors.New("agent claim provenance must carry the agent producer class")
	ErrInvalidClaimMediaType         = errors.New("claim text media type is not a registered ClaimMediaType")
	ErrClaimTextNotUTF8              = errors.New("claim text content is not valid UTF-8")
	ErrClaimTextTooLarge             = errors.New("claim text content exceeds the inline size cap")
	ErrClaimTextDigestMismatch       = errors.New("claim digest does not match its text content")
	ErrClaimTextSizeMismatch         = errors.New("claim size_bytes does not match its text content length")
	ErrHighSensitivityClaimText      = errors.New("high-sensitivity claim content cannot be carried inline")
	ErrBindingMismatch               = errors.New("artifact_digests does not equal the item's rendered evidence and claim digests")
	ErrDigestsNotCanonical           = errors.New("artifact digests are not in canonical (sorted, deduplicated) order")
	ErrUnboundInvocation             = errors.New("agent invocation binds neither input artifacts nor a conversation prefix")
	ErrInvocationInconsistent        = errors.New("agent invocation conversation-binding fields are internally inconsistent")
	ErrPatternsNotCanonical          = errors.New("protected-path patterns are not in canonical (sorted, deduplicated) order")
	ErrExternalReviewersNotCanonical = errors.New("external reviewers are not in canonical (sorted, one entry per account) order")
	ErrExternalReviewerLoginInvalid  = errors.New("external reviewer login is not valid UTF-8 or contains whitespace or control characters")
	ErrIssueCommentWorkflowsInvalid  = errors.New("issue_comment workflows are not canonical (sorted by path, one entry per path, nil when empty) or an entry is malformed")
	ErrIssueWorkflowsInvalid         = errors.New("issues workflows are not canonical (sorted by path, one entry per path, nil when empty) or an entry is malformed")
	ErrFindingsNotCanonical          = errors.New("candidate findings are not in canonical (encoding-sorted) order")
	ErrTimestampNotUTC               = errors.New("identity-bearing timestamp must be UTC")
	ErrCategoryInconsistent          = errors.New("control-plane category is required exactly for control-plane findings")
	ErrWaiverInconsistent            = errors.New("waiver record is required exactly for waived findings")
	ErrFindingPathConflict           = errors.New("finding carries both path and path_hex")
	ErrCapabilitiesNotCanonical      = errors.New("capability snapshot is not in canonical (sorted, deduplicated) order")
	ErrImageNotDigestPinned          = errors.New("image reference is not pinned to a sha256 digest")
	ErrAuthIdentityInconsistent      = errors.New("auth identity is inconsistent with the stage's egress profile")
	ErrExportBaseMismatch            = errors.New("observed export base does not match the admitted base")
	ErrStageInputsNotCanonical       = errors.New("stage input snapshot must use canonical digest and array forms")
	ErrOutcomeInconsistent           = errors.New("execution outcome fields are internally inconsistent")
	ErrExportRejectionEmpty          = errors.New("export rejection records no findings")
	ErrMilestoneDetailMismatch       = errors.New("milestone detail fields do not match the kind's contract")
	ErrTaskEventDetailMismatch       = errors.New("task event detail fields do not match the kind's contract")
	ErrObservationInconsistent       = errors.New("invocation observation fields are internally inconsistent")
	ErrHoldDetailMismatch            = errors.New("run hold detail fields do not match the reason's contract")
	ErrInvalidImageUpkeepPending     = errors.New("invalid image upkeep pending kind")
	ErrRunOutcomeDetailMismatch      = errors.New("run outcome detail mismatch")
	ErrScheduleDetailMismatch        = errors.New("schedule detail fields do not match the kind's contract")
	ErrPRReferenceInconsistent       = errors.New("pr reference is required on ready_for_final_review, optional on publish_blocked, and rejected on every other type")
	ErrInitiatorInconsistent         = errors.New("initiator fields do not match its type")
	ErrCheckStateInconsistent        = errors.New("check state does not match its requirement resolution")
	ErrReadinessVerdictInconsistent  = errors.New("readiness verdict does not match its payload")
	ErrReadinessSummaryInconsistent  = errors.New("readiness summary does not match a ready verdict")
	ErrReadinessDetailInconsistent   = errors.New("readiness detail does not match its verdict")
	ErrUsageObservationConflict      = errors.New("usage observation identity has conflicting content")
	ErrUsageQuantityOverflow         = errors.New("usage projection quantity overflows int64")

	ErrReviewYieldHistoryInconsistent     = errors.New("review yield history is internally inconsistent")
	ErrInvalidReadinessInvalidationReason = errors.New("unknown readiness invalidation reason")
	ErrReadinessInvalidationOutsideReview = errors.New("readiness invalidation is a ready_for_final_review semantic")
	ErrReadinessInvalidationNotSuperseded = errors.New("readiness invalidation requires a superseded item")
	ErrConclusionOnOpenItem               = errors.New("an open attention item carries no conclusion")
	ErrConclusionStatusMismatch           = errors.New("conclusion cause does not admit the item status")
	ErrConclusionMissing                  = errors.New("closing an attention item requires a conclusion")
	ErrInvalidConclusion                  = errors.New("conclusion fields do not match its cause")
	ErrReadinessInvalidationNotDivergent  = errors.New("readiness invalidation bound and observed coordinates do not diverge")
	ErrInvalidElapsedDeadlineKind         = errors.New("elapsed deadline kind is not a publication deadline")
	ErrElapsedDeadlineRepeated            = errors.New("elapsed deadline kind repeats on one item")
	ErrElapsedDeadlineEarly               = errors.New("elapsed deadline elapsed before its deadline")
	ErrInvalidRequiredCheck               = errors.New("required check reading is malformed")
	ErrWorkUnitInconsistent               = errors.New("work-unit declaration fields do not match the criterion's contract")
	ErrCompletionInconsistent             = errors.New("work-unit completion fields do not match the criterion's contract")
	ErrRebaseProofInconsistent            = errors.New("work-unit rebase proof fields are internally inconsistent")
	ErrInvalidTaskLifecycleFact           = errors.New("task lifecycle fact kind or binding is invalid")
	ErrMergeFactInconsistent              = errors.New("pull merge fact fields are internally inconsistent")
	ErrIssueFactInconsistent              = errors.New("issue state fact fields are internally inconsistent")
	ErrNativeReviewInconsistent           = errors.New("native review observation fields are internally inconsistent")
	ErrNativeReviewTextNotUTF8            = errors.New("native review finding text is not valid UTF-8")
	ErrNativeReviewTextTooLarge           = errors.New("native review finding text exceeds the inline size cap")
	ErrExternalFindingInconsistent        = errors.New("external finding provenance is inconsistent with the finding")
	ErrExternalFindingQuarantined         = errors.New("external finding cannot enter a Freeside review record")
	ErrExternalReviewNotAdmitted          = errors.New("external reviewer is not admitted by the trust profile")
	ErrDependenciesNotCanonical           = errors.New("declared dependency issues are not in canonical (ascending, deduplicated) order")
	ErrDeclaredPathsNotCanonical          = errors.New("declared paths are not in canonical (sorted, deduplicated) order")
	ErrEffectProposalInconsistent         = errors.New("effect proposal fields do not match its registered kind")
	ErrEffectProposalDigestMismatch       = errors.New("effect proposal digest does not match its canonical content")
	ErrProposalParameterTooLarge          = errors.New("effect proposal parameter exceeds its bound")
	ErrProposalPolicyMismatch             = errors.New("effect proposal does not bind the resolved policy")
	ErrClosableSourceInconsistent         = errors.New("closable source fact is internally inconsistent")
	ErrClosableSourceAbsent               = errors.New("work unit has no closable source for a closure proposal")
	ErrClosureProvenanceMismatch          = errors.New("closure proposal provenance does not match current state")
	ErrClosureTargetMismatch              = errors.New("closure proposal target does not match current state")
	ErrClosureApprovalInconsistent        = errors.New("closure approval binding is internally inconsistent")
	ErrClosureOutcomeInconsistent         = errors.New("closure outcome input is internally inconsistent")
	ErrFollowUpFilingTargetInconsistent   = errors.New("follow-up filing target is internally inconsistent")
	ErrFollowUpFilingPolicyInvalid        = errors.New("follow-up filing policy value is malformed")
	ErrFollowUpFilingTargetMismatch       = errors.New("follow-up filing target does not match current state")
	ErrFollowUpFilingSourceMismatch       = errors.New("follow-up filing source does not match its durable rows")
	ErrFollowUpFilingSourceStale          = errors.New("follow-up filing source no longer backs the filing")
	ErrFollowUpFilingUnsearched           = errors.New("follow-up filing source has no duplicate search answering new")
	ErrFollowUpFilingTextUnscreened       = errors.New("follow-up filing text does not carry a passed screening under a registered ruleset")
	ErrFollowUpFilingTextRejected         = errors.New("follow-up filing text fails the ruleset it records")
	ErrFollowUpFilingLedgerInconsistent   = errors.New("follow-up filing ledger record is internally inconsistent")
	ErrFollowUpFilingNotApproved          = errors.New("proposal instance is not a human-approved follow-up filing")
	ErrFollowUpFilingRepositoryBusy       = errors.New("repository already holds an outstanding follow-up filing intent")
	ErrFollowUpFilingIntentResolved       = errors.New("follow-up filing intent already has a terminal outcome")
	ErrFollowUpFilingPreDispatchFixed     = errors.New("follow-up filing pre-dispatch set is written once, before the first attempt")
	ErrFollowUpFilingPreDispatchMissing   = errors.New("follow-up filing pre-dispatch set is not recorded")
	ErrFollowUpFilingIdentityMissing      = errors.New("follow-up filing pre-dispatch set records no dispatching identity")
	ErrFollowUpFilingCreateUnproven       = errors.New("follow-up filing create may start only with no earlier attempt or after a recorded transient rejection")
	ErrFollowUpFilingResponseConflict     = errors.New("follow-up filing attempt response is recorded once, on the dispatched attempt")
	ErrFollowUpFilingAdoptionRefused      = errors.New("follow-up filing intent may not adopt this issue")
	ErrFollowUpFilingOutcomeRefused       = errors.New("follow-up filing attempts do not support this terminal outcome")
	ErrFollowUpFilingIssueLedgered        = errors.New("issue is already in the follow-up filing ledger")
	ErrIssueCommentTargetMismatch         = errors.New("issue comment target does not match current state")
	ErrIssueCommentSourceMismatch         = errors.New("issue comment source does not match its duplicate search record")
	ErrIssueCommentNotDuplicate           = errors.New("issue comment source's duplicate search names no duplicate issue")
	ErrIssueCommentTextRejected           = errors.New("issue comment body fails the ruleset it records")
	ErrIssueCommentLedgerInconsistent     = errors.New("issue comment ledger record is internally inconsistent")
	ErrIssueCommentNotApproved            = errors.New("proposal instance is not a human-approved issue comment")
	ErrIssueCommentIssueBusy              = errors.New("issue already holds an outstanding comment intent")
	ErrIssueCommentIntentResolved         = errors.New("issue comment intent already has a terminal outcome")
	ErrIssueCommentPreDispatchFixed       = errors.New("issue comment pre-dispatch set is written once, before the first attempt")
	ErrIssueCommentPreDispatchMissing     = errors.New("issue comment pre-dispatch set is not recorded")
	ErrIssueCommentCreateUnproven         = errors.New("issue comment create may start only with no earlier attempt or after a recorded transient rejection")
	ErrIssueCommentResponseConflict       = errors.New("issue comment attempt response is recorded once, on the dispatched attempt")
	ErrIssueCommentAdoptionRefused        = errors.New("issue comment intent may not adopt this comment")
	ErrIssueCommentOutcomeRefused         = errors.New("issue comment attempts do not support this terminal outcome")
	ErrIssueCommentLedgered               = errors.New("comment is already in the issue comment ledger")
	ErrProposalAdmissionKeyInconsistent   = errors.New("proposal admission key fields do not match its source")
	ErrSpecificationSourceInconsistent    = errors.New("specification source fields do not match its kind")
	ErrIntakeOccurrenceInconsistent       = errors.New("intake occurrence fields are internally inconsistent")
	ErrProjectInvalid                     = errors.New("project record is invalid")
	ErrProductionAttemptInconsistent      = errors.New("production attempt lineage is inconsistent")

	// Finding-adjudication failures (plan §7).
	ErrInvalidGoalRelationship            = errors.New("invalid finding-adjudication goal relationship")
	ErrInvalidWorkUnitCompatibility       = errors.New("invalid finding-adjudication work-unit compatibility")
	ErrInvalidProposedCompatibility       = errors.New("invalid finding-adjudication proposed compatibility")
	ErrInvalidAdjudicationRoute           = errors.New("invalid finding-adjudication route")
	ErrInvalidHumanAdjudicationReason     = errors.New("invalid human finding-adjudication reason")
	ErrInvalidAdjudicationProducer        = errors.New("invalid finding-adjudication producer")
	ErrInvalidAdjudicationConfidence      = errors.New("invalid finding-adjudication confidence")
	ErrInvalidDispatchThreshold           = errors.New("invalid finding-adjudication dispatch threshold")
	ErrInvalidDispositionAdjudication     = errors.New("review disposition is not authorized by finding adjudication")
	ErrAdjudicationAxisMismatch           = errors.New("finding-adjudication axes and route do not form a valid §7 row")
	ErrModelEntryMintsAllowed             = errors.New("model-residue adjudication entry cannot mint allowed compatibility")
	ErrEngineEntryNonDeterministicRow     = errors.New("engine fast-path adjudication entry must carry the required/allowed remediation row")
	ErrEngineModelEntryNonRemediationRow  = errors.New("engine-model adjudication entry must carry the required/allowed remediation row")
	ErrAdjudicationConfidenceMisplaced    = errors.New("proposal confidence must be present exactly on model-backed adjudication entries")
	ErrFindingAdjudicationInconsistent    = errors.New("finding adjudication fields are internally inconsistent")
	ErrFindingAdjudicationOversized       = errors.New("finding adjudication exceeds the persisted size bound")
	ErrProposedRouteMisplaced             = errors.New("proposed route must appear only on a demoted required model adjudication entry")
	ErrFindingAdjudicationDigestMismatch  = errors.New("finding adjudication digest does not match its canonical content")
	ErrInvalidDriftVerdict                = errors.New("invalid drift-audit verdict")
	ErrInvalidDriftAuditRoute             = errors.New("invalid drift-audit route")
	ErrDriftAuditInconsistent             = errors.New("drift audit fields are internally inconsistent")
	ErrDriftAuditDigestMismatch           = errors.New("drift audit digest does not match its canonical content")
	ErrDuplicateSearchInconsistent        = errors.New("duplicate search fields are internally inconsistent")
	ErrDuplicateSearchDigestMismatch      = errors.New("duplicate search digest does not match its canonical content")
	ErrInvalidSupersessionAuthorityKind   = errors.New("invalid disposition-supersession authority kind")
	ErrInvalidReviewDiminishingCause      = errors.New("invalid review-diminishing cause")
	ErrInvalidReviewGuide                 = errors.New("review guide is invalid")
	ErrDispositionSupersessionInvalid     = errors.New("disposition supersession fields are internally inconsistent")
	ErrPublicationAuthoringInconsistent   = errors.New("publication authoring fields are internally inconsistent")
	ErrPublicationAuthoringDigestMismatch = errors.New("publication authoring digest does not match its canonical content")

	// Trust-boundary failures.
	ErrPlaintextCredential               = errors.New("credential material must be a sha256 digest, never plaintext")
	ErrAgentArtifactInEvidence           = errors.New("agent-produced artifact cannot enter evidence snapshot")
	ErrUnapprovedRecipe                  = errors.New("artifact was not produced under an approved recipe")
	ErrMissingKeyProvenance              = errors.New("resolved-policy key lacks provenance")
	ErrPublishEligibleInconsistent       = errors.New("publish_eligible is inconsistent with provenance")
	ErrPolicyDigestMismatch              = errors.New("resolved-policy digest does not match its content")
	ErrKeysNotCanonical                  = errors.New("resolved-policy keys are not in canonical (key-sorted) order")
	ErrProfileDigestMismatch             = errors.New("trust-profile digest does not match its content")
	ErrWorkflowAuditEvidenceInvalid      = errors.New("workflow-audit evidence is invalid")
	ErrWorkflowAuditEvidenceTooLarge     = errors.New("workflow-audit evidence exceeds the storage limit")
	ErrWorkflowAuditEvidenceMismatch     = errors.New("workflow-audit evidence does not match its audit binding")
	ErrAuthorizationInconsistent         = errors.New("candidate authorization id or authorizes_publication does not match its content")
	ErrTrustProfileDrift                 = errors.New("observed automation authority drifted from the approved trust profile")
	ErrIssueCommentWorkflowsNotApproved  = errors.New("observed issue_comment workflows are not the set the trust profile approved")
	ErrIssueWorkflowsNotApproved         = errors.New("observed issues workflows are not the set the trust profile approved")
	ErrAdmissionInconsistent             = errors.New("execution admission id does not match its content")
	ErrUsagePoolExhausted                = errors.New("usage pool execution limit reached")
	ErrMachineCapacity                   = errors.New("launch memory reservation does not fit the instance budget yet")
	ErrCordonedLaunchCap                 = errors.New("no eligible host has a free cordoned place, or an older cordoned launch waits")
	ErrLaunchNeverFits                   = errors.New("launch memory reservation exceeds the whole instance budget")
	ErrRuntimeOverheadUnknown            = errors.New("container runtime version has no recorded per-VM overhead")
	ErrInvalidLaunchReservationKind      = errors.New("invalid launch reservation kind")
	ErrDaemonReservationRun              = errors.New("a reservation for the daemon's own work names a run")
	ErrUnknownAdmissionFloor             = errors.New("no capability floor is configured for the admission's operating mode")
	ErrCapabilityBelowFloor              = errors.New("admitted capability class is below the current policy floor")
	ErrCredentialModeNotApproved         = errors.New("unattended admission runs under a credential mode policy has not approved")
	ErrWaiverNotConfigured               = errors.New("admission claims a backup encryption waiver the operator has not configured")
	ErrWaiverRepositoryMismatch          = errors.New("admission targets a repository the backup encryption waiver does not cover")
	ErrWaiverModeMismatch                = errors.New("backup encryption waiver claimed outside unattended running")
	ErrTrustProfileInconsistent          = errors.New("trust profile digest is inconsistent with the admission's operating mode")
	ErrTrustProfileSuperseded            = errors.New("admission names a trust profile revision that is no longer active")
	ErrReviewConfigurationUnapproved     = errors.New("trust profile does not approve the effective reviewer configuration")
	ErrShadowApprovalDigestMismatch      = errors.New("shadow review configuration approval digest does not match its content")
	ErrShadowReviewConfigUnapproved      = errors.New("shadow review configuration is not independently approved")
	ErrBackupAuthorizationMissing        = errors.New("unattended admission presents no backup authorization")
	ErrBackupEncryptionWaiverUnsupported = errors.New(
		"backup encryption waiver is unsupported by this encrypted-checkpoint build")
	ErrBackupHealthUnavailable    = errors.New("backup health is unavailable")
	ErrCheckpointNotEncrypted     = errors.New("backup checkpoint is not encrypted")
	ErrCheckpointAuthentication   = errors.New("backup checkpoint authentication failed")
	ErrCheckpointDigestMismatch   = errors.New("backup checkpoint digest does not match its content")
	ErrCheckpointNotCurrent       = errors.New("backup checkpoint is not current")
	ErrArtifactClosureIncomplete  = errors.New("backup artifact closure is incomplete")
	ErrRestoreTestStale           = errors.New("backup restore test is stale")
	ErrRepositoryIdentityMismatch = errors.New("recorded repository identity does not match the repository's trusted profile")
	// ErrPathBoundaryMismatch is a current-configuration verdict, not record
	// corruption: the run's durable declared paths and the containment
	// boundary this runner is configured to enforce disagree, which a
	// reconfigured daemon resolves without touching the recorded attempt.
	ErrPathBoundaryMismatch          = errors.New("resolved run policy's declared paths disagree with the configured containment boundary")
	ErrStageInputDigestMismatch      = errors.New("stage input snapshot digest does not match its content")
	ErrNonWaivableFinding            = errors.New("finding class is non-waivable")
	ErrNonAdvisoryFinding            = errors.New("finding category is not advisory")
	ErrAgentWaiver                   = errors.New("an agent cannot author a waiver")
	ErrVerificationFloorRegressed    = errors.New("verification floor or registry generation regressed")
	ErrWaiverLifecycleInactive       = errors.New("waiver lifecycle is not currently granted")
	ErrRequirementSetEmpty           = errors.New("readiness evaluation requires the nonempty current requirement set")
	ErrEvaluationTargetMismatch      = errors.New("check proof is not bound to the evaluation target")
	ErrRequirementSetUntrusted       = errors.New("requirement set is not registered in the daemon's trusted requirement registry")
	ErrRequirementDefinitionMismatch = errors.New(
		"requirement resolution does not match its trusted requirement definition")
	ErrCheckProofAuthorityUnregistered = errors.New("check class has no registered proof recipe authority")

	// Admitted-agent enrollment and admission failures (plan §5.4, issue
	// #894). ErrInvalidDigest is the generic shape refusal for a field that
	// must be a content address; digest-vs-content mismatches keep their
	// per-type sentinels.
	ErrInvalidDigest                    = errors.New("digest is not a valid content address")
	ErrCapabilityManifestInvalid        = errors.New("capability manifest is invalid")
	ErrCapabilityManifestDigestMismatch = errors.New(
		"capability manifest digest does not match its canonical content")
	// ErrRegistrySetInvalid refuses a declared registry set, or a policy that
	// requests provider_registry without one (plan §5.4).
	ErrRegistrySetInvalid     = errors.New("registry set is invalid")
	ErrAccountBindingMismatch = errors.New(
		"credential account binding does not match its identity's")
	ErrAccountBindingTaken = errors.New(
		"account binding already belongs to another identity")
	// ErrEnrollmentPairing refuses an enrollment whose harness client, auth
	// method, credential mode, and identity provider don't belong together:
	// the Antigravity CLI holds its own Google sign-in (cli_held), and
	// nothing else does.
	ErrEnrollmentPairing = errors.New(
		"enrollment harness client, auth method, credential mode, and provider do not pair")
	ErrGenerationExpiryInconsistent = errors.New(
		"enrollment generation expiry is inconsistent with its auth method")
	ErrGenerationDigestInconsistent = errors.New(
		"enrollment generation store manifest digest is inconsistent with its auth method")
	// ErrGenerationUndigested refuses a use that needs the store bytes a
	// generation recorded, such as an admission, when the generation (a
	// CLI-held sign-in's) records no digest.
	ErrGenerationUndigested = errors.New(
		"enrollment generation records no store manifest digest")
	ErrInvalidAdmissionStoreBinding = errors.New(
		"admission agent binding must record exactly one of a store manifest digest and an auth store volume")
	ErrGenerationExpiryInsufficient = errors.New(
		"enrollment generation token expiry does not cover the attempt deadline plus margin")
	// ErrAntigravityCallNotApproved refuses an Antigravity call no person
	// started when no live approval on the enrollment's current generation
	// names its kind (#3946).
	ErrAntigravityCallNotApproved = errors.New(
		"no standing approval on the enrollment's current sign-in names this kind of Antigravity call")
	// ErrAntigravityCallKindUnknown refuses a call kind outside the enum,
	// whether a launch names it or a stored approval claims it.
	ErrAntigravityCallKindUnknown = errors.New("unknown Antigravity call kind")
	// ErrAntigravityCallApprovalInvalid refuses a malformed approval record.
	ErrAntigravityCallApprovalInvalid = errors.New("antigravity call approval is invalid")
	// ErrGenerationIntegrityMarked classifies the refusal of work that would
	// start on a generation the credential-integrity probe marked (§5.4
	// admission rule 4, issue #1624); GenerationIntegrityMarkedError is its
	// concrete form.
	ErrGenerationIntegrityMarked = errors.New(
		"enrollment generation is marked by the credential-integrity probe")
	ErrInvalidCredentialIntegrityFinding = errors.New(
		"invalid credential-integrity finding")
	ErrAgentEncodingVersion = errors.New(
		"agent document carries an unsupported encoding version")
	ErrAgentDigestMismatch = errors.New(
		"agent document digest does not match its canonical content")
	// ErrAgentJoinInvalid classifies every §5.4 resolution-join refusal: an
	// enrollment whose route or client kind disagrees with the agent's, an
	// effort the offer does not allow or the adapter cannot send, or a
	// disabled identity. The wrapping message names the exact leg.
	ErrAgentJoinInvalid = errors.New(
		"agent resolution join is invalid")
	ErrEffortUntranslatable = errors.New(
		"requested effort has no native value for the harness client")
	// ErrNoAdapterForLaunch and ErrAmbiguousAdapterForLaunch are
	// SelectAdapterForLaunch's refusals: no adapter for the client kind
	// sends the effort and covers the stage launch, or more than one does.
	ErrNoAdapterForLaunch = errors.New(
		"no adapter for the client kind sends the effort and covers the stage launch")
	ErrAmbiguousAdapterForLaunch = errors.New(
		"more than one adapter for the client kind sends the effort and covers the stage launch")
	ErrAgentBodyUnresolved = errors.New(
		"agent canonical body carries a name where a resolved reference belongs")
	ErrInvalidAgentName = errors.New(
		"agent name is not at most 246 bytes of lowercase ASCII alphanumeric with interior '-' or '_'")
	ErrLaunchCapabilityUnproved = errors.New(
		"launch requires capabilities beyond the adapter build's proved set")
	ErrInvalidLineupKey = errors.New(
		"lineup policy key or selection value is malformed")
	ErrUnknownStageRole = errors.New(
		"stage name resolves to no canonical stage role")
	ErrInvalidRoleName = errors.New(
		"role name is not in the closed role list")
	ErrTaskLineRoleIneligible = errors.New(
		"role takes no task line; only the specifier, implementer, remediator, and reviewer do")
	ErrDuplicateTaskLineRole = errors.New(
		"task lines name a role more than once")
	ErrInvalidTaskLineSource = errors.New(
		"task line source is not a path that may set a line")
	ErrInvalidTaskLineSelection = errors.New(
		"task line selection needs an enrollment, a model, and an effort, each one launch option value")
	// ErrInvalidRouteModelList marks a route model list with an unknown mode,
	// no model, a duplicate model, or a model that is not one launch option
	// value.
	ErrInvalidRouteModelList = errors.New(
		"route model list needs allow or deny and distinct models, each one launch option value")
	ErrInvalidTaskLineEncoding = errors.New(
		"task line or change encoding is not v1 or v2, or its fields do not fit it")
	ErrSyntheticWindow = errors.New(
		"usage record carries a window reading its collector never answered with")
	ErrReadingNotFromCollector = errors.New(
		"window reading comes from an enrollment other than the pool's collector")
	ErrWindowReadingMeasureConflict = errors.New(
		"window reading must carry at most one of used_percent and quantity, and quantity and unit together")
	ErrExhaustedMarkInconsistent = errors.New(
		"exhausted mark must name exactly the invocation or the reading its source implies")
	ErrInvalidTaskLineSelectionTier = errors.New(
		"task line selection tier is not drain_first_account, soonest_reset, or policy_order")
	ErrTaskLineProvenanceInconsistent = errors.New(
		"task line provenance does not fit its source, tier, or ranking")
	ErrTaskLineReadingNotUTF8 = errors.New(
		"task line reading pool or window is not valid UTF-8")
	ErrTaskLineRoleRunning = errors.New(
		"an attempt of the role is running")
	ErrTaskLineInconsistent = errors.New(
		"task line id or predecessor does not match its content")
	ErrInvalidAlternateAgentQualification = errors.New(
		"alternate agent qualification is not different_pool, valid_generation, or different_route")
	ErrAlternateAgentRetryInconsistent = errors.New(
		"alternate agent retry id does not match its content")
	ErrInvalidTriageOutcome = errors.New(
		"triage outcome is not a member of the closed list")
	ErrInvalidTriageTier = errors.New(
		"triage tier is not a member of the closed list")
	ErrTaskTriageInconsistent = errors.New(
		"task triage tier, reason, or escalated bit does not fit its outcome")
	ErrRoutingPolicyNoRoles = errors.New(
		"routing policy orders no role")
	ErrRoutingPolicyRoleRepeated = errors.New(
		"routing policy names a role more than once")
	ErrRoutingPolicyOrderEmpty = errors.New(
		"routing policy role has an empty order")
	ErrRoutingPolicyAgentRepeated = errors.New(
		"routing policy role lists an agent more than once")
	ErrRoutingPolicyEnrollmentRepeated = errors.New(
		"routing policy role lists an enrollment more than once")
	ErrInvalidRoutingPolicyEnrollment = errors.New(
		"routing policy enrollment is empty or not one launch option value")
	ErrRoutingPolicyFormMixed = errors.New(
		"routing policy role holds both enrollments and agents")
	ErrRoutingPolicyAgentsForm = errors.New(
		"a new routing policy revision orders enrollments, not agents")
	ErrRoutingPolicyNotCanonical = errors.New(
		"routing policy roles are not in task-line role order")
	ErrInvalidRoutingPolicySource = errors.New(
		"routing policy source is not a path that may set a policy")
	ErrRoutingPolicyAgentUnknown = errors.New(
		"routing policy agent is not in the committed agent tree")
	ErrRoutingPolicyDrainFirstUnknown = errors.New(
		"routing policy drain-first account is the usage pool of no ordered enrollment")
	ErrRoutingPolicyEnrollmentUnknown = errors.New(
		"routing policy enrollment is not one the store holds")
	ErrRoutingPolicyEnrollmentDisabled = errors.New(
		"routing policy enrollment's identity is disabled")
	ErrRoutingPolicyEnrollmentUnserved = errors.New(
		"routing policy enrollment's catalog does not serve the role's lineup model and effort")
	ErrRoutingPolicyRoleUnbound = errors.New(
		"routing policy orders a role the lineup leaves unbound")
	ErrInvalidWorkflowPolicyKey = errors.New(
		"workflow policy key is not one the Workflow pane exposes")
	ErrInvalidWorkflowPolicyScope = errors.New(
		"workflow policy scope is not general or project")
	ErrInvalidWorkflowPolicyValue = errors.New(
		"workflow policy value is not one the key takes")
	ErrWorkflowPolicyProjectMismatch = errors.New(
		"workflow policy names a project exactly when its scope is project")
	ErrWorkflowPolicyProjectUnserved = errors.New(
		"workflow policy project is not one the daemon serves")
	ErrInvalidOperatorMessageText = errors.New(
		"operator message text is empty, not UTF-8, or over the size limit")
	ErrInvalidOperatorMessageCommandID = errors.New(
		"operator message command id is over the size limit")
	ErrInvalidOperatorMessageState   = errors.New("invalid operator message state")
	ErrInvalidOperatorMessageRefusal = errors.New("invalid operator message refusal")
	// ErrInvalidOperatorMessageSettlement marks a record whose ordinal,
	// times, or refusal disagree with its state.
	ErrInvalidOperatorMessageSettlement = errors.New("operator message settlement disagrees with its state")
	ErrOperatorMessageSettled           = errors.New("operator message is already settled")
	// ErrTaskLinesNotCanonical marks a submission record whose lines are
	// present but empty or out of role order.
	ErrTaskLinesNotCanonical       = errors.New("recorded task lines are empty or out of role order")
	ErrInvalidAgentSelectionSource = errors.New(
		"agent selection source is not lineup, task_line, or card")
	ErrAgentSelectionInconsistent = errors.New(
		"agent selection record id does not fit its selection source")
	ErrSelectionBindingInconsistent = errors.New(
		"admission agent binding admitted under a selection carries an offer's pricing revision or an effort level")
	ErrLineupShadowOnWardRole = errors.New(
		"lineup shadow line names a ward role; only a wardless role takes one")
	ErrLineupShadowLimit = errors.New(
		"lineup carries more than one shadow line for a role")
	ErrLineupEscalatedRole = errors.New(
		"lineup escalated line names a role other than the specifier")
	ErrLineupEscalatedPrompt = errors.New(
		"lineup escalated line's prompt is not its role's line's prompt")
	ErrLineupEscalatedPair = errors.New(
		"lineup escalated line does not escalate its key's enrollment to another model or effort on that enrollment")
	ErrRoleNotWardless = errors.New(
		"role is not a wardless role")
	ErrLineupSelectionMismatch = errors.New(
		"resolved agent or prompt digest is not the one the lineup line names")
	// ErrCallLaunchUnproved classifies the wardless Proved-step refusals of a
	// well-formed input: no launch proof, or a proof that does not cover the
	// agent's adapter build. A malformed proof fails with its field's error.
	ErrCallLaunchUnproved = errors.New(
		"adapter build has no proof that its call launch runs with no tools")
	// ErrInvalidCallLaunch refuses a call launch that states anything but the
	// one launch plan §5.4 defines for a judgment call.
	ErrInvalidCallLaunch = errors.New(
		"call launch does not state the judgment call's fixed clauses")
	ErrInvalidLineageRelation = errors.New(
		"lineage relation is not matched, differed, or unknown")
	ErrAdmissionDerivationMismatch = errors.New(
		"admission's derived fields disagree with its admitted agent closure")
	ErrReviewAdmissionInvalid = errors.New(
		"review admission records a binding no review launch could have run")
	ErrReviewAdmissionMismatch = errors.New(
		"review result's admission is not the one its invocation was admitted under")
	ErrAdmissionFactsInconsistent = errors.New(
		"invocation admission facts are not ones an admission record could carry")

	// Backend-conformance failures (issues #327, #320).
	ErrConformanceOverclaim = errors.New(
		"conformance record claims capabilities beyond the backend class's provable ceiling")
	ErrConformanceCapabilitiesWithoutPass = errors.New(
		"only a passed conformance record can carry a proven capability set")
	ErrConformanceConfigurationUnbound = errors.New(
		"conformance record is not bound to a backend configuration")
	ErrAdmissionExceedsConformance = errors.New(
		"admission capability snapshot exceeds the backend's proven conformance declaration")
	ErrAdmissionConfigurationMismatch = errors.New(
		"admission backend configuration differs from the current conformance proof")

	// Unattended operating-state and §4 blocking failures (issues #319, #321).
	ErrInvalidUnattendedOperationState     = errors.New("unknown unattended operation state")
	ErrInvalidHealthPosture                = errors.New("unknown system_health posture")
	ErrHealthPostureInconsistent           = errors.New("health posture is required exactly for system_health items")
	ErrInvalidSupersessionKind             = errors.New("unknown blocking supersession kind")
	ErrSupersessionOutsideSystemHealth     = errors.New("blocking supersession is a system_health semantic")
	ErrSupersessionOnAdvisoryHealth        = errors.New("blocking supersession requires a blocking health posture")
	ErrUnattendedOperationStopped          = errors.New("unattended operation is stopped by operator decision")
	ErrBlockingSystemHealth                = errors.New("an open system_health item blocks unattended admission")
	ErrTransitionUnbacked                  = errors.New("operating transition names no accepted command")
	ErrTransitionCommandMismatch           = errors.New("operating transition disagrees with its accepted command")
	ErrInvalidUpdateDrainState             = errors.New("unknown update drain state")
	ErrUpdateDrainLiftForced               = errors.New("only a draining update drain transition can be forced")
	ErrInvalidRestartBlockerKind           = errors.New("unknown restart blocker kind")
	ErrRestartReadinessInconsistent        = errors.New("restart readiness disagrees with its drain or blockers")
	ErrReviewRecoveryBindingMissing        = errors.New("review contradiction item lacks its recovery binding")
	ErrReviewRecoveryBindingOutsideItem    = errors.New("review recovery binding is a review_contradiction semantic")
	ErrReviewRecoveryBindingMismatch       = errors.New("review recovery binding disagrees with its persisted failure")
	ErrCodexReenrollmentBindingOutsideItem = errors.New("codex re-enrollment recovery binding is a system_health semantic")
	ErrCodexReenrollmentBindingMissing     = errors.New("codex re-enrollment recovery item lacks its verified binding")
	ErrCodexReenrollmentBindingMismatch    = errors.New("codex re-enrollment recovery binding disagrees with its verified operation")
	ErrHostLossBindingOutsideItem          = errors.New("host loss binding is a system_health semantic")
	ErrHostLossBindingMissing              = errors.New("host loss declaration lacks its binding")
	ErrHostLossBindingInvalid              = errors.New("host loss binding is invalid")
	ErrCodexReenrollmentMarkerMismatch     = errors.New("codex re-enrollment recovery disagrees with its revoked-identity marker")

	ErrReviewConfigRecoveryBindingMissing     = errors.New("review configuration item lacks its recovery binding")
	ErrReviewConfigRecoveryBindingOutsideItem = errors.New("review configuration recovery binding is a review_configuration semantic")
	ErrReviewConfigRecoveryBindingMismatch    = errors.New("review configuration recovery binding disagrees with its persisted authority")
	ErrFindingAdjudicationBindingMissing      = errors.New("finding adjudication item lacks its binding")
	ErrFindingAdjudicationBindingOutsideItem  = errors.New("finding adjudication binding is a finding_adjudication semantic")
	ErrFindingAdjudicationBindingMismatch     = errors.New("finding adjudication binding disagrees with its persisted authority")
	ErrReviewConfigSupersessionInvalid        = errors.New("review configuration supersession exceeds the review configuration digest")
	// ErrReviewConfigRecoveryIneffective classifies every determinate
	// integrity or policy rejection of a persisted adoption on the read
	// re-gate (tampered, unbacked, missing referents, moved-on, or
	// over-broad): the row grants nothing right now, as opposed to an
	// environmental read failure that should retry. Consumers treat it as
	// no adoption so the run stays visibly parked instead of error-looping.
	ErrReviewConfigRecoveryIneffective = errors.New("review configuration recovery cannot currently grant authority")
	// ErrReviewConfigAdoptionIneffective rejects an adoption at decision
	// time when the resolved target could not grant authority even if
	// recorded: accepting it would conclude the item and permanently park
	// the run behind an ineffective transition (one adoption per failure
	// row). The item stays open so the operator can activate the matching
	// revision and retry. This is a usability gate at the decision
	// boundary; authority is still re-derived on every read.
	ErrReviewConfigAdoptionIneffective = errors.New("adopted profile does not approve the effective reviewer configuration")

	// Transition failures: how a persisted aggregate may change between its
	// stored version and an update (the transition validators). A writer maps
	// these onto its own conflict/stale-write errors at its boundary.
	ErrImmutableTransition = errors.New("an immutable field or recorded history would change")
	ErrStaleTransition     = errors.New("an update does not advance the aggregate's version or lifecycle")
)

// ErrUnsupportedVendorInstructionBinding is a typed admission refusal for a
// vendor/delivery pair that has not passed its native-binding conformance gate.
var ErrUnsupportedVendorInstructionBinding = errors.New(
	"vendor instruction delivery binding is unsupported")

// Decision-surface identity (plan §4; decision_surface.go). A mismatch is the
// per-record refusal #917 maps onto an invalid, non-rendering recommendation;
// the other two are shape and transition refusals the store fails closed on.
var (
	ErrDecisionSurfaceMismatch     = errors.New("decision surface digest does not match the item's current surface")
	ErrDecisionSurfaceNotCanonical = errors.New("decision surface set field is not sorted and deduplicated")
	ErrDecisionSurfaceEpoch        = errors.New("decision surface epoch must advance by exactly one per surface change")
)

// Comprehension telemetry (plan §8, §9; comprehension.go). The digest
// mismatches are content-address refusals on decode; the inconsistency
// sentinels guard the by-kind field contract and the derived-surface shape.
var (
	ErrInvalidComprehensionEventKind       = errors.New("invalid comprehension event kind")
	ErrActionsNotCanonical                 = errors.New("action set is not in canonical (sorted, deduplicated) order")
	ErrCapabilityContractDigestMismatch    = errors.New("client capability contract digest does not match its canonical content")
	ErrDecisionActionSurfaceDigestMismatch = errors.New("decision action surface digest does not match its canonical content")
	ErrDecisionActionSurfaceInconsistent   = errors.New("decision action surface fields are internally inconsistent")
	ErrComprehensionEventInconsistent      = errors.New("comprehension event fields do not match the event kind's contract")
	ErrComprehensionDefectTooLarge         = errors.New("comprehension defect reason exceeds the inline size cap")
	ErrCommandDecisionEvidenceInconsistent = errors.New("command decision evidence recommendation action and source must be present together")
)

// ErrProspectiveMergeIdentityInconsistent marks a prospective-merge identity
// whose base, head, and merge are not three distinct commits.
var ErrProspectiveMergeIdentityInconsistent = errors.New("prospective merge identity does not name three distinct commits")

// Settings record errors (issue #2082).
var (
	ErrUnknownSettingsSection         = errors.New("unknown settings section")
	ErrRequiredSettingsSectionCleared = errors.New("a required settings section cannot be cleared")
	ErrSettingsSectionMissing         = errors.New("required settings section is not set")
	ErrSettingsKeyMissing             = errors.New("required settings key is absent")
	ErrSettingsRevisionOrder          = errors.New("settings revisions are not numbered 1, 2, 3 in order")
	// ErrProjectRecipeSourceAmbiguous refuses project settings that hold
	// both agent_image and recipe_binding (#3620).
	ErrProjectRecipeSourceAmbiguous = errors.New("a project's settings hold both a project image and a recipe binding")
	// ErrProjectNotReady refuses or defers work for a project whose
	// readiness record is missing, unreadable, keyed to other settings
	// revisions, or holds a check that has not passed.
	ErrProjectNotReady              = errors.New("project is not ready to run unattended work")
	ErrProjectReadinessInconsistent = errors.New("project readiness record is inconsistent")
)

// Writer class errors (issue #3471).
var (
	ErrInvalidWriterClass       = errors.New("not a class a writer may run on")
	ErrTaskWriterClassNotWarded = errors.New("a task can only require the warded writer class")
	// ErrWardedWithoutProjectImage refuses the warded class for a project
	// with no project image, or for one of its tasks (#3620): the warded
	// writer runs in the project image.
	ErrWardedWithoutProjectImage = errors.New("the warded writer class needs a project image, and the project has none")
	// ErrSlotVerificationWithoutProjectImage refuses the operator's setting
	// that the host executor's slots verify a project's cordoned candidates,
	// or one of its tasks', when the project has no project image (#3628).
	ErrSlotVerificationWithoutProjectImage = errors.New("the project has no project image, and so no slot to verify in")
	// ErrUncordonedOnDaemonOwnerHost refuses an uncordoned admission on a
	// host whose run account is the daemon owner's, the daemon's own host
	// always among them, or on a host with no record (#3629).
	ErrUncordonedOnDaemonOwnerHost = errors.New("an uncordoned launch runs only on a host whose run account isn't the daemon owner's")
)

// Execution host errors (issue #2162).
var (
	ErrInvalidExecutionHostCondition = errors.New("unknown execution host condition")
	ErrInvalidExecutionHost          = errors.New("execution host record is invalid")
	ErrExecutionHostExists           = errors.New("an execution host with this id or name already exists")
	ErrDaemonHostRemoval             = errors.New("the daemon's own execution host cannot be removed")
	ErrInvalidCordonedLaunchHold     = errors.New("cordoned launch hold names no host, or repeats or misorders one")
)

// Control-plane record errors (issue #265).
var (
	ErrInvalidControlPlane = errors.New("control plane record is invalid")
	ErrInvalidEnrolledHost = errors.New("enrolled host record is invalid")
	ErrEnrolledHostExists  = errors.New("an enrolled host with this id or public key already exists")
)

// Control-plane seat errors (issue #265): an invalid remote head, and each
// reason ControlPlane.Seat grants no seat.
var (
	ErrInvalidRemoteHead     = errors.New("remote head is invalid")
	ErrSeatHeadInStandalone  = errors.New("a standalone control plane takes no remote head")
	ErrSeatNoLocalHost       = errors.New("a portable seat needs this machine's enrolled host id")
	ErrSeatNoObservedHead    = errors.New("a portable seat needs a freshly observed remote head")
	ErrSeatOtherControlPlane = errors.New("the remote head names another control plane")
	ErrSeatHeadNotPortable   = errors.New("only a portable remote head grants the seat")
	ErrSeatHeldByOtherHost   = errors.New("the remote head names another active host")
)

// ErrInvalidWorkHoursPeriod refuses a work-hours period outside 1 to
// MaxWorkHoursDays days or without a time zone (issue #3241).
var ErrInvalidWorkHoursPeriod = errors.New("invalid work hours period")
