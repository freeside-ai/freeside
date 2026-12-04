package domain_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/domain/domaintest"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
)

// validator is implemented by every domain type; the golden fixtures below are
// each a valid value, so they double as validation-positive cases.
type validator interface{ Validate() error }

// TestGolden is acceptance criterion 9: golden-file coverage of the serialized
// shape of every exported type. Each fixture is a fixed, valid value; its
// json.MarshalIndent bytes are compared against testdata/<name>.golden.
// Regenerate with: go test ./internal/domain -run TestGolden -update.
func TestGolden(t *testing.T) {
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	recipe := domain.Digest("sha256:recipe-approved")
	approved := map[domain.Digest]bool{recipe: true}

	provenance := domain.Provenance{
		ProducerClass:            domain.ProducerVerifier,
		ProducerInvocationID:     "inv-1",
		HeadBinding:              domain.HeadBound,
		SourceHeadSHA:            "cafebabe", // matches the item's pr_head_sha (evidence head-binding)
		VerificationRecipeDigest: &recipe,
		SensitivityClass:         domain.SensitivityNormal,
	}
	artifact, err := domain.NewArtifact(domain.ArtifactInput{
		ID: "art-1", Type: domain.ArtifactKindVerifyLog, Digest: "sha256:log", Provenance: provenance,
		Metadata: domain.EvidenceMetadata{
			MediaType: domain.EvidenceMediaApplicationJSON, SizeBytes: 512, CreatedAt: ts,
			Source: domain.EvidenceSourceRun, Availability: domain.EvidenceAvailable,
		},
	}, approved)
	if err != nil {
		t.Fatal(err)
	}

	// Head-independent provenance (plan §5.15 rule 2): evidence intentionally
	// decoupled from repository head carries no source_head_sha and survives a
	// remediation head. Both modes appear in the goldens so the api examples
	// lifted from them exercise both discriminator branches.
	indepProvenance := domain.Provenance{
		ProducerClass:            domain.ProducerVerifier,
		ProducerInvocationID:     "inv-1",
		HeadBinding:              domain.HeadIndependent,
		VerificationRecipeDigest: &recipe,
		SensitivityClass:         domain.SensitivityNormal,
	}
	indepArtifact, err := domain.NewArtifact(domain.ArtifactInput{
		ID: "art-3", Type: domain.ArtifactKindLicenseScan, Digest: "sha256:lic", Provenance: indepProvenance,
		// Availability bytes_absent so a standalone golden pins that member: the
		// digest is held but its bytes are not currently in the blob store.
		Metadata: domain.EvidenceMetadata{
			MediaType: domain.EvidenceMediaApplicationJSON, SizeBytes: 128, CreatedAt: ts,
			Source: domain.EvidenceSourceRun, Availability: domain.EvidenceBytesAbsent,
		},
	}, approved)
	if err != nil {
		t.Fatal(err)
	}

	acceptedAt := ts.Add(time.Minute)
	openedAt := ts.Add(5 * time.Minute)
	delivery := domain.AttentionDelivery{
		ItemID: "item-1", DeviceID: "device-1", Channel: "ntfy", Attempt: 1,
		SubmittedAt: ts, ChannelAcceptedAt: &acceptedAt, OpenedAt: &openedAt,
		Status: domain.DeliveryOpened,
	}
	timing := domain.TimingAggregates([]domain.AttentionDelivery{delivery})

	runID := domain.RunID("run-1")
	convID := domain.ConversationID("conv-1")
	expires := ts.Add(24 * time.Hour)
	agentClaim := domain.AgentClaim{
		Label: "screenshot", Artifact: "art-2", Digest: "sha256:img",
		Provenance: domain.Provenance{
			ProducerClass:        domain.ProducerAgent,
			ProducerInvocationID: "inv-2",
			HeadBinding:          domain.HeadBound,
			SourceHeadSHA:        "cafebabe",
			SensitivityClass:     domain.SensitivityNormal,
		},
		Metadata: domain.EvidenceMetadata{
			MediaType: domain.EvidenceMediaImagePNG, SizeBytes: 4096, CreatedAt: ts,
			Source: domain.EvidenceSourceClaim, Availability: domain.EvidenceAvailable,
		},
	}
	// A text claim's digest is computed, never hand-written: Validate
	// recomputes it over the content bytes, so a placeholder would make the
	// fixture validation-negative.
	claimText := domain.ClaimText{
		MediaType: domain.MediaTypeTextMarkdown,
		Content:   "All checks green; the diff touches only docs.",
	}
	textClaim := domain.AgentClaim{
		Label: "freeside.summary", Artifact: "art-3", Digest: claimText.ComputeDigest(),
		Text: &claimText,
		Provenance: domain.Provenance{
			ProducerClass:        domain.ProducerAgent,
			ProducerInvocationID: "inv-2",
			HeadBinding:          domain.HeadBound,
			SourceHeadSHA:        "cafebabe",
			SensitivityClass:     domain.SensitivityNormal,
		},
		// The metadata media type must equal the inline text's (text/markdown).
		Metadata: domain.EvidenceMetadata{
			MediaType: domain.EvidenceMediaTextMarkdown, SizeBytes: int64(len(claimText.Content)), CreatedAt: ts,
			Source: domain.EvidenceSourceClaim, Availability: domain.EvidenceAvailable,
		},
	}
	subject := domain.Subject{Type: domain.SubjectRun, ID: "run-1", RunID: &runID}

	// The base item carries a present commit-plan notice so the goldens pin
	// both renders: present here (and on the decided fixture derived from
	// it), explicit null on the blocked fixture.
	noticeReason := domain.CommitPlanNoticePresentButNotHonored
	readiness := domain.ReadinessSummary{
		Class: domain.ReadinessReadyClean, EvaluationSetDigest: "sha256:evaluation-clean",
	}
	// The detail behind the summary (issue #982): the production set's two
	// required checks, both passed against the published head and admitted
	// base, so the card can list every requirement and its bound coordinates.
	verificationRecipe := domain.Digest("sha256:recipe")
	reviewRecipe := domain.Digest("sha256:review-config")
	readinessDetail := domain.ReadinessDetail{
		EvaluationSetDigest: readiness.EvaluationSetDigest, CandidateHead: "cafebabe",
		Base: domain.ReadinessBoundBase{BaseRef: "main", BaseSHA: "deadbeef"},
		Requirements: []domain.ReadinessRequirement{
			{
				RequirementKey: "clean-verification", CheckClass: domain.CheckClassCleanVerification,
				Kind: domain.RequirementRequired, State: domain.ReadinessRequirementPassed,
				ProofRecipeDigest: &verificationRecipe,
			},
			{
				RequirementKey: "independent-review", CheckClass: domain.CheckClassIndependentReview,
				Kind: domain.RequirementRequired, State: domain.ReadinessRequirementPassed,
				ProofRecipeDigest: &reviewRecipe,
			},
		},
	}
	yieldHistory := domain.ReviewYieldHistory{
		Rounds: []domain.ReviewYieldRound{
			{
				Round: 1, FindingsIngested: 2, NewFindings: 2, Fixed: 1, Deferred: 1,
				Outcome: domain.ReviewFindings,
			},
			{
				Round: 2, FindingsIngested: 2, NewFindings: 1, RecurringFindings: 1,
				Fixed: 1, Declined: 1, Outcome: domain.ReviewFindings,
			},
			{Round: 3, Outcome: domain.ReviewClean},
		},
		TerminalOutcome: domain.ReviewClean,
	}
	// The metrics fixture is separate so review_yield_history keeps pinning the
	// bytes of a history stored before the field existed. Round 2 carries no
	// metrics: an unrecorded round is omitted, never rendered as null.
	firstRoundDiff := domain.DiffStats{
		FilesChanged: 4, Additions: 120, Deletions: 8, BaseSHA: "deadbeef", HeadSHA: "0a1b2c3d",
	}
	yieldHistoryDiffMetrics := domain.ReviewYieldHistory{
		Rounds: []domain.ReviewYieldRound{
			{
				Round: 1, FindingsIngested: 2, NewFindings: 2, Fixed: 1, Deferred: 1,
				Outcome:     domain.ReviewFindings,
				DiffMetrics: &domain.ReviewRoundDiffMetrics{Cumulative: firstRoundDiff, Round: firstRoundDiff},
			},
			{
				Round: 2, FindingsIngested: 2, NewFindings: 1, RecurringFindings: 1,
				Fixed: 1, Declined: 1, Outcome: domain.ReviewFindings,
			},
			{
				Round: 3, Outcome: domain.ReviewClean,
				DiffMetrics: &domain.ReviewRoundDiffMetrics{
					Cumulative: domain.DiffStats{
						FilesChanged: 6, Additions: 210, Deletions: 14,
						BaseSHA: "deadbeef", HeadSHA: "cafebabe",
					},
					Round: domain.DiffStats{
						FilesChanged: 2, Additions: 35, Deletions: 3,
						BaseSHA: "4e5f6a7b", HeadSHA: "cafebabe",
					},
				},
			},
		},
		TerminalOutcome: domain.ReviewClean,
	}
	// The verdict fixture is separate for the same reason. Round 2 was not
	// audited and the last round never shows a verdict: both are omitted.
	yieldHistoryDriftVerdict := domain.ReviewYieldHistory{
		Rounds: []domain.ReviewYieldRound{
			{
				Round: 1, FindingsIngested: 2, NewFindings: 2, Fixed: 1, Deferred: 1,
				Outcome: domain.ReviewFindings, DriftVerdict: new(domain.DriftVerdictOverHardened),
			},
			{
				Round: 2, FindingsIngested: 2, NewFindings: 1, RecurringFindings: 1,
				Fixed: 1, Declined: 1, Outcome: domain.ReviewFindings,
			},
			{
				Round: 3, FindingsIngested: 1, NewFindings: 1, Fixed: 1,
				Outcome: domain.ReviewFindings, DriftVerdict: new(domain.DriftVerdictStuck),
			},
			{Round: 4, Outcome: domain.ReviewClean},
		},
		TerminalOutcome: domain.ReviewClean,
	}
	displayNames := domain.DisplayNames{
		Project: domain.DisplayName{Text: "owner/repo", Source: domain.DisplayNameSourceName},
		Task:    domain.DisplayName{Text: "#724", Source: domain.DisplayNameSourceName},
	}
	diffStats := domain.DiffStats{
		FilesChanged: 12, Additions: 240, Deletions: 31,
		BaseSHA: "deadbeef", HeadSHA: "cafebabe",
	}
	readyInput := domain.AttentionItemInput{
		ID: "item-1", ProjectID: "proj-1", Subject: subject,
		Type: domain.AttentionReadyForFinalReview, Priority: domain.PriorityNormal,
		Reason:            "checks are green and the diff is ready",
		RequestedDecision: []domain.Action{domain.ActionOpenPR, domain.ActionReturnToAgent, domain.ActionDismiss},
		EvidenceSnapshot:  []domain.Artifact{artifact},
		AgentClaims:       []domain.AgentClaim{agentClaim},
		PRHeadSHA:         "cafebabe",
		PRReference:       &domain.PRReference{Repo: "owner/repo", Number: 123},
		Readiness:         &readiness,
		ReadinessDetail:   &readinessDetail,
		YieldHistory:      &yieldHistory,
		CommitPlanNotice:  &noticeReason,
		DisplayNames:      &displayNames,
		DiffStats:         &diffStats,
		ItemVersion:       1,
		InterruptionClass: domain.InterruptionPlannedGate,
		ConversationID:    &convID, CreatedAt: &ts, ExpiresWhen: &expires, Status: domain.StatusOpen,
	}
	item, err := domain.NewAttentionItem(readyInput, approved)
	if err != nil {
		t.Fatal(err)
	}
	// The same ready item carrying a review guide and the reserved claim it
	// was parsed from, so the guide's every field is pinned on an item.
	guide := reviewGuideFixture(readyInput.PRHeadSHA)
	guideInput := readyInput
	guideInput.ID = "item-review-guide"
	guideInput.AgentClaims = append([]domain.AgentClaim{agentClaim}, reviewGuideClaimFixture(readyInput.PRHeadSHA))
	guideInput.ReviewGuide = &guide
	guideItem, err := domain.NewAttentionItem(guideInput, approved)
	if err != nil {
		t.Fatal(err)
	}
	// The guide item again with the notice the importer records when it
	// trims a guide to its caps, and the ready item whose guide was too
	// large to read, so both notice shapes are pinned on an item.
	trimmedNotice := trimmedReviewGuideNotice()
	trimmedInput := guideInput
	trimmedInput.ID = "item-review-guide-trimmed"
	trimmedInput.ReviewGuideNotice = &trimmedNotice
	trimmedGuideItem, err := domain.NewAttentionItem(trimmedInput, approved)
	if err != nil {
		t.Fatal(err)
	}
	fileTooLarge := domain.ReviewGuideOmissionFileTooLarge
	omittedInput := readyInput
	omittedInput.ID = "item-review-guide-omitted"
	omittedInput.ReviewGuideNotice = &domain.ReviewGuideNotice{
		Omission: &fileTooLarge, Trims: []domain.ReviewGuideTrim{},
	}
	omittedGuideItem, err := domain.NewAttentionItem(omittedInput, approved)
	if err != nil {
		t.Fatal(err)
	}
	// The decision-surface identity of the base item at creation (plan §4):
	// the persisted record the store derives, kept off the item body until
	// #917 projects {epoch, digest} onto the wire.
	decisionSurface, err := domain.NewDecisionSurface(item)
	if err != nil {
		t.Fatal(err)
	}
	diminishingItem, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-diminishing-yield", ProjectID: "proj-1", Subject: subject,
		Type: domain.AttentionReviewDiminishing, Priority: domain.PriorityNormal,
		Reason: "review rounds are surfacing only marginal findings",
		RequestedDecision: []domain.Action{
			domain.ActionFinishNow, domain.ActionApplyThenFinish,
		},
		EvidenceSnapshot:  []domain.Artifact{},
		AgentClaims:       []domain.AgentClaim{},
		YieldHistory:      &yieldHistory,
		BillableCostSoFar: &domain.CostSoFar{Currency: "USD", Amount: "42.75", Invocations: 6, Complete: false},
		ItemVersion:       1,
		InterruptionClass: domain.InterruptionPlannedGate,
		CreatedAt:         &ts,
		Status:            domain.StatusOpen,
	}, approved)
	if err != nil {
		t.Fatal(err)
	}
	// One diminishing item per new stop cause, and per verdict under
	// drift_audit, so the card facts' every shape is pinned.
	diminishingFactsItem := func(suffix string, facts domain.ReviewDiminishingFacts) domain.AttentionItem {
		t.Helper()
		in := domain.AttentionItemInput{
			ID: domain.ItemID("item-diminishing-" + suffix), ProjectID: "proj-1", Subject: subject,
			Type: domain.AttentionReviewDiminishing, Priority: domain.PriorityNormal,
			Reason: "review rounds are surfacing only marginal findings",
			RequestedDecision: []domain.Action{
				domain.ActionFinishNow, domain.ActionApplyThenFinish, domain.ActionContinueUnderPolicy,
			},
			EvidenceSnapshot:  []domain.Artifact{},
			AgentClaims:       []domain.AgentClaim{},
			YieldHistory:      &yieldHistory,
			ReviewDiminishing: &facts,
			ItemVersion:       1,
			InterruptionClass: domain.InterruptionPlannedGate,
			CreatedAt:         &ts,
			Status:            domain.StatusOpen,
		}
		built, err := domain.NewAttentionItem(in, approved)
		if err != nil {
			t.Fatal(err)
		}
		return built
	}
	growthItem := diminishingFactsItem("growth", domain.ReviewDiminishingFacts{
		Cause: domain.ReviewDiminishingGrowthWithoutBlockers,
	})
	driftItems := map[domain.DriftVerdict]domain.AttentionItem{}
	for _, verdict := range domain.AllDriftVerdicts {
		driftItems[verdict] = diminishingFactsItem(
			"drift-"+string(verdict), reviewDiminishingDriftFacts(verdict))
	}
	degradedItem := item
	degradedItem.Readiness = &domain.ReadinessSummary{
		Class: domain.ReadinessReadyDegraded, EvaluationSetDigest: "sha256:evaluation-degraded",
	}
	// Degraded: the same two passes plus a waived required policy failure and
	// an optional check that never ran, so the goldens pin the waiver's
	// identity and granting authority beside the advisory entry.
	degradedDetail := readinessDetail
	degradedDetail.EvaluationSetDigest = degradedItem.Readiness.EvaluationSetDigest
	degradedDetail.Requirements = append(slices.Clone(readinessDetail.Requirements),
		domain.ReadinessRequirement{
			RequirementKey: "license-headers", CheckClass: domain.CheckClassRepoChangePolicy,
			Kind: domain.RequirementOptional, State: domain.ReadinessRequirementNotRun,
		},
		domain.ReadinessRequirement{
			RequirementKey: "repo-change-policy", CheckClass: domain.CheckClassRepoChangePolicy,
			Kind: domain.RequirementRequired, State: domain.ReadinessRequirementFailed,
			Waiver: &domain.ReadinessWaiver{
				ID: "waiver-1", Dimension: "repo_change_policy",
				Authority: domain.WaiverAuthorityHumanApproval, GrantedAt: ts.Add(-time.Hour),
			},
		},
	)
	degradedItem.ReadinessDetail = &degradedDetail
	if err := degradedItem.Validate(); err != nil {
		t.Fatal(err)
	}
	item, err = item.WithTiming([]domain.AttentionDelivery{delivery})
	if err != nil {
		t.Fatal(err)
	}

	// The retired blocked type offered no action (relaxed by #96) and is
	// valid only closed: this fixture pins that actionless shape, with every
	// collection rendering as the required non-null empty array the wire
	// contract declares.
	blockedOnItemID := domain.ItemID("item-spec-approval")
	blockedItem, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-2", ProjectID: "proj-1",
		Subject: domain.Subject{Type: domain.SubjectRun, ID: "run-1", RunID: &runID},
		Type:    domain.AttentionBlocked, Priority: domain.PriorityNormal,
		Reason:            "waiting on an external dependency",
		RequestedDecision: []domain.Action{},
		EvidenceSnapshot:  []domain.Artifact{},
		AgentClaims:       []domain.AgentClaim{},
		BlockedOn: &domain.BlockedWait{
			Kind: domain.BlockedWaitSpecApproval, Since: ts, ItemID: &blockedOnItemID,
		},
		ItemVersion:       1,
		InterruptionClass: domain.InterruptionPlannedGate,
		CreatedAt:         &ts,
		Status:            domain.StatusSuperseded,
	}, approved)
	if err != nil {
		t.Fatal(err)
	}

	executionFailureItem, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-execution-failure", ProjectID: "proj-1", Subject: subject,
		Type: domain.AttentionExecutionFailure, Priority: domain.PriorityUrgent,
		Reason:            "the implementation stage failed",
		RequestedDecision: []domain.Action{domain.ActionRetry, domain.ActionStop},
		ExecutionFailure: &domain.ExecutionFailureFacts{
			Outcome: domain.ExecutionOutcomeFailed, Cause: domain.FailureCauseInvalidConfiguration,
			Stage:        domain.StageNameImplementation,
			InvocationID: "inv-implementation-1",
		},
		ItemVersion: 1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: &ts, Status: domain.StatusOpen,
	}, approved)
	if err != nil {
		t.Fatal(err)
	}

	// A quota failure whose card offers two enrollments on other pools, at
	// the role's lineup model (#2735).
	alternateAgentOffers := []domain.AlternateAgentOffer{
		{
			Enrollment: "claude-max-b/claude_code", Pool: "claude-max-b", Harness: domain.HarnessClientClaudeCode,
			Model: "claude-opus-4-1", Qualification: domain.AlternateAgentDifferentPool,
		},
		{
			Enrollment: "claude-max-c/claude_code", Pool: "claude-max-c", Harness: domain.HarnessClientClaudeCode,
			Model: "claude-opus-4-1", Qualification: domain.AlternateAgentDifferentPool,
		},
	}
	alternateAgentItem, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-execution-failure-quota", ProjectID: "proj-1", Subject: subject,
		Type: domain.AttentionExecutionFailure, Priority: domain.PriorityHigh,
		Reason: "the implementation stage failed",
		RequestedDecision: []domain.Action{
			domain.ActionRetryWithAlternateAgent, domain.ActionDiscuss, domain.ActionStop,
		},
		ExecutionFailure: &domain.ExecutionFailureFacts{
			Outcome: domain.ExecutionOutcomeFailed, Cause: domain.FailureCauseQuota,
			Stage:        domain.StageNameImplementation,
			InvocationID: "inv-implementation-1",
		},
		AlternateAgents: alternateAgentOffers,
		ItemVersion:     1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: &ts, Status: domain.StatusOpen,
	}, approved)
	if err != nil {
		t.Fatal(err)
	}
	retrySelection := &domain.TaskLineSelection{
		EnrollmentID: "claude-max-b/claude_code", ModelID: "claude-sonnet-4-5", Effort: "medium",
	}
	alternateAgentRetry, err := domain.NewAlternateAgentRetry(domain.AlternateAgentRetry{
		TaskID: "task-1", Role: domain.RoleImplementer, FailedInvocationID: "inv-implementation-1",
		ItemID: "item-execution-failure-quota", CommandID: "cmd-alternate-1",
		Selection: retrySelection, Pool: "claude-max-b", Qualification: domain.AlternateAgentDifferentPool,
		RecordedAt: ts,
	})
	if err != nil {
		t.Fatal(err)
	}
	parkedMoveRetry, err := domain.NewAlternateAgentRetry(domain.AlternateAgentRetry{
		TaskID: "task-1", Role: domain.RoleImplementer, FailedInvocationID: "inv-implementation-1",
		CommandID: "cmd-move-1", Selection: retrySelection, Pool: "claude-max-b",
		Qualification: domain.AlternateAgentDifferentPool, RecordedAt: ts,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Each record above as stored before #2735, naming its tree agent: no
	// writer builds one now, so the fixture computes the id itself. Their
	// goldens keep the v1 bytes and ids, which still decode and admit.
	retryAsV1 := func(record domain.AlternateAgentRetry) domain.AlternateAgentRetry {
		t.Helper()
		record.Selection, record.Agent = nil, "claude-b"
		if record.ID, err = record.ComputeID(); err != nil {
			t.Fatal(err)
		}
		if err := record.Validate(); err != nil {
			t.Fatal(err)
		}
		return record
	}
	v1AlternateAgentRetry, v1ParkedMoveRetry := retryAsV1(alternateAgentRetry), retryAsV1(parkedMoveRetry)

	interpretationFailureItem, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-interpretation-failure", ProjectID: "proj-1", Subject: subject,
		Type: domain.AttentionExecutionFailure, Priority: domain.PriorityUrgent,
		Reason:            "the specification stage failed",
		RequestedDecision: []domain.Action{domain.ActionDiscuss, domain.ActionStop},
		InterpretationFailure: &domain.InterpretationFailureFacts{
			Cause: domain.InterpretationFailureResearchFetchFailed, Stage: domain.StageNameSpecification,
			InvocationID: "inv-specify-1",
		},
		ItemVersion: 1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: &ts, Status: domain.StatusOpen,
	}, approved)
	if err != nil {
		t.Fatal(err)
	}

	questionProvenance := domain.Provenance{
		ProducerClass: domain.ProducerAgent, ProducerInvocationID: "inv-specify-1",
		HeadBinding: domain.HeadIndependent, SensitivityClass: domain.SensitivityNormal,
	}
	agentQuestionFacts := &domain.AgentQuestionFacts{
		Stage: domain.StageNameSpecification, InvocationID: "inv-specify-1",
		Decisions: []domain.Decision{{
			Question:    "Which retention period applies to exported logs?",
			WhyBlocking: "The specification cannot fix the schema without it.",
			Options: []domain.DecisionOption{
				{Label: "30 days", Tradeoffs: "Cheaper storage, shorter audit window."},
				{Label: "1 year", Tradeoffs: "Longer audit window, higher storage cost."},
			},
			Recommendation: "30 days",
		}},
	}
	questionDigest, err := agentQuestionFacts.ComputeDigest()
	if err != nil {
		t.Fatal(err)
	}
	agentQuestionItem, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-agent-question", ProjectID: "proj-1", Subject: subject,
		Type: domain.AttentionAgentQuestion, Priority: domain.PriorityNormal,
		Reason:            "the specifier needs an owner decision",
		RequestedDecision: []domain.Action{domain.ActionAnswerAndRetry, domain.ActionStop},
		AgentClaims: []domain.AgentClaim{{
			Label: domain.AgentQuestionClaimLabel, Artifact: "decisions-inv-specify-1",
			Digest: questionDigest, Provenance: questionProvenance,
			Metadata: domain.EvidenceMetadata{
				MediaType: domain.EvidenceMediaApplicationJSON, SizeBytes: 256, CreatedAt: ts,
				Source: domain.EvidenceSourceClaim, Availability: domain.EvidenceAvailable,
			},
		}},
		AgentQuestion: agentQuestionFacts,
		ItemVersion:   1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: &ts, Status: domain.StatusOpen,
	}, approved)
	if err != nil {
		t.Fatal(err)
	}
	previousLabel, previousNote := "1 year", "Keep them for 90 days; legal asked."
	previousFacts := &domain.AgentQuestionFacts{
		Stage: domain.StageNameSpecification, InvocationID: "inv-specify-2",
		Decisions: append(slices.Clone(agentQuestionFacts.Decisions), domain.Decision{
			Question:    "Where are exported logs stored?",
			WhyBlocking: "The export target decides the storage schema.",
			Options: []domain.DecisionOption{
				{Label: "Object storage", Tradeoffs: "Cheap, slower to query."},
				{Label: "Warehouse", Tradeoffs: "Fast to query, costlier."},
			},
			Recommendation: "Object storage",
		}),
		PreviousAnswers: []domain.PreviousAnswer{
			{DecisionIndex: 0, OptionLabel: &previousLabel, ItemID: "item-agent-question"},
			{DecisionIndex: 1, Note: &previousNote, ItemID: "item-agent-question-earlier"},
		},
	}
	previousDigest, err := previousFacts.ComputeDigest()
	if err != nil {
		t.Fatal(err)
	}
	previousProvenance := questionProvenance
	previousProvenance.ProducerInvocationID = "inv-specify-2"
	agentQuestionPreviousItem, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-agent-question-again", ProjectID: "proj-1", Subject: subject,
		Type: domain.AttentionAgentQuestion, Priority: domain.PriorityNormal,
		Reason:            "the specifier needs an owner decision",
		RequestedDecision: []domain.Action{domain.ActionAnswerAndRetry, domain.ActionStop},
		AgentClaims: []domain.AgentClaim{{
			Label: domain.AgentQuestionClaimLabel, Artifact: "decisions-inv-specify-2",
			Digest: previousDigest, Provenance: previousProvenance,
			Metadata: domain.EvidenceMetadata{
				MediaType: domain.EvidenceMediaApplicationJSON, SizeBytes: 512, CreatedAt: ts,
				Source: domain.EvidenceSourceClaim, Availability: domain.EvidenceAvailable,
			},
		}},
		AgentQuestion: previousFacts,
		ItemVersion:   1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: &ts, Status: domain.StatusOpen,
	}, approved)
	if err != nil {
		t.Fatal(err)
	}
	blockedKind := domain.BlockedKindOwnerDecision
	blockedOutcome := domain.BlockedOutcome{
		Version: domain.BlockedOutcomeEncodingVersion, Kind: blockedKind,
		Decisions: agentQuestionItem.AgentQuestion.Decisions,
	}

	trustRule := domain.TrustRuleTrustProfileDrift
	publishBlockedItem, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-publish-blocked", ProjectID: "proj-1", Subject: subject,
		Type: domain.AttentionPublishBlocked, Priority: domain.PriorityHigh,
		Reason:            "current trust state blocked publication",
		RequestedDecision: []domain.Action{domain.ActionInspectTrustFailure, domain.ActionStop},
		PublishBlock:      &domain.PublishBlockFacts{TrustRule: &trustRule},
		ItemVersion:       1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: &ts, Status: domain.StatusOpen,
	}, approved)
	if err != nil {
		t.Fatal(err)
	}

	// The hold on a run whose pull request already exists: the present render
	// of pr_reference on publish_blocked, beside the explicit null above.
	publishBlockedPRReferenceItem, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-publish-blocked-pr", ProjectID: "proj-1", Subject: subject,
		Type: domain.AttentionPublishBlocked, Priority: domain.PriorityHigh,
		Reason:            "current trust state blocked the publication update",
		RequestedDecision: []domain.Action{domain.ActionInspectTrustFailure, domain.ActionOpenPR},
		PublishBlock:      &domain.PublishBlockFacts{TrustRule: &trustRule},
		PRReference:       &domain.PRReference{Repo: "owner/repo", Number: 123},
		ItemVersion:       1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: &ts, Status: domain.StatusOpen,
	}, approved)
	if err != nil {
		t.Fatal(err)
	}

	reviewDisputeItem, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-review-dispute", ProjectID: "proj-1", Subject: subject,
		Type: domain.AttentionReviewDispute, Priority: domain.PriorityHigh,
		Reason:            "the review finding conflicts with the work contract",
		RequestedDecision: []domain.Action{domain.ActionApprove, domain.ActionDiscuss, domain.ActionStop},
		ReviewDispute: &domain.ReviewDisputeBinding{
			RunID: "run-1", Round: 2, FindingIDs: []domain.FindingID{"finding-1", "finding-2"},
			CompletionEvidence: "sha256:review-completion",
		},
		ItemVersion: 1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: &ts, Status: domain.StatusOpen,
	}, approved)
	if err != nil {
		t.Fatal(err)
	}

	// The decided fixture pins the present render of decided_at (issue #171):
	// the item above, concluded by its offered dismiss decision, stamped at a
	// UTC-fixed instant. The base fixture keeps the explicit-null render.
	decidedItem := item
	decidedItem.ItemVersion = 2
	decidedItem.Status = domain.StatusDismissed
	decidedItem, err = decidedItem.WithDecidedAt(ts.Add(2 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	dismissConclusion, err := domain.NewDecisionConclusion(ts.Add(2*time.Hour), domain.ConclusionDecision{
		CommandID: "cmd-1", Action: domain.ActionDismiss, DeviceID: "dev-1", DeviceDisplayName: "Ben's Mac",
	})
	if err != nil {
		t.Fatal(err)
	}
	if decidedItem, err = decidedItem.WithConclusion(dismissConclusion); err != nil {
		t.Fatal(err)
	}

	// The viewed fixture pins the present render of surface_first_opened_at
	// (issue #2930): the open item above as the signet read projection serves
	// it once a device has opened its current decision surface. Every other
	// fixture keeps the explicit-null render.
	surfaceViewedItem := item
	surfaceOpenedAt := ts.Add(time.Hour)
	surfaceViewedItem.SurfaceFirstOpenedAt = &surfaceOpenedAt

	// The waived-posture shape (issues #319/#321): a system_health notice
	// carrying the typed condition that supersedes its blocking effect, so the
	// goldens pin the present render of blocking_supersession beside the
	// explicit null the fixtures above keep.
	blockingPosture := domain.HealthPostureBlocking
	supersededItem, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-3", ProjectID: "proj-1",
		Subject: domain.Subject{Type: domain.SubjectRun, ID: "run-1", RunID: &runID},
		Type:    domain.AttentionSystemHealth, Priority: domain.PriorityNormal,
		Reason:            "unattended execution admitted under the backup-encryption waiver for repository 424242",
		RequestedDecision: []domain.Action{domain.ActionAcknowledge, domain.ActionStopUnattended},
		EvidenceSnapshot:  []domain.Artifact{},
		AgentClaims:       []domain.AgentClaim{},
		ItemVersion:       1,
		InterruptionClass: domain.InterruptionExceptional,
		Posture:           &blockingPosture,
		BlockingSupersession: &domain.BlockingSupersession{
			Kind: domain.SupersessionBackupEncryptionWaiver, RepositoryID: 424242,
		},
		Status: domain.StatusOpen,
	}, approved)
	if err != nil {
		t.Fatal(err)
	}

	advisoryPosture := domain.HealthPostureAdvisory
	advisoryItem, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-4", ProjectID: "proj-1",
		Subject: domain.Subject{Type: domain.SubjectSystem, ID: "daemon"},
		Type:    domain.AttentionSystemHealth, Priority: domain.PriorityNormal,
		Reason:            "active-resource observation is temporarily unavailable",
		RequestedDecision: []domain.Action{domain.ActionAcknowledge, domain.ActionRunDoctor},
		EvidenceSnapshot:  []domain.Artifact{},
		AgentClaims:       []domain.AgentClaim{},
		ItemVersion:       1,
		InterruptionClass: domain.InterruptionExceptional,
		Posture:           &advisoryPosture,
		HealthDiagnostic: &domain.HealthDiagnostic{
			Code: "run_projection.unavailable", Impairs: domain.ImpairedCapabilityRunVisibility,
		},
		Status: domain.StatusOpen,
	}, approved)
	if err != nil {
		t.Fatal(err)
	}

	device := domain.Device{
		ID: "device-1", DisplayName: "Ben's iPhone",
		Status: domain.DeviceActive, PairedAt: ts,
	}
	// The credential fixture carries only verifier material (the digest of an
	// issued token), per the §5.14 no-reusable-plaintext contract.
	credential := domain.DeviceCredential{ //nolint:gosec // fixture digest of a fixture string, not a credential
		DeviceID: "device-1", Kind: domain.CredentialHash, Credential: "sha256:4d1566a1d7df42a8517456d60ea06ed284e535cfe4c956aa6ee172dbcdf945f7",
	}
	notificationPreference := domain.DeviceNotificationPreference{
		DeviceID: "device-1", Enabled: true, UpdatedAt: ts.Add(time.Hour),
	}
	consumedAt := ts.Add(time.Minute)
	consumingDevice := domain.DeviceID("device-1")
	pairingCode := domain.PairingCode{
		CodeHash: "sha256:e5da4a1cdb3c241cc8b3f2a9d7ba70a679960729bd9d8700791d412b34feef97", CreatedAt: ts, ExpiresAt: ts.Add(10 * time.Minute),
		ConsumedAt: &consumedAt, DeviceID: &consumingDevice,
	}

	msg := domain.Message{
		ID: "msg-1", ConversationID: "conv-1", Sequence: 1,
		Author: domain.AuthorUser, Body: "please proceed",
		Attachments: []domain.Digest{"sha256:img"}, CreatedAt: ts,
	}
	conversation := domain.Conversation{ID: "conv-1", Status: domain.ConversationAwaitingAgent, Messages: []domain.Message{msg}}
	// The invocation fixture binds both immutable input classes: artifact IDs
	// and a conversation prefix (the discuss shape, §5.14).
	invocationConv := domain.ConversationID("conv-1")
	invocation, err := domain.NewAgentInvocation("inv-1", []domain.ArtifactID{"art-1", "art-2"}, &invocationConv, 1)
	if err != nil {
		t.Fatal(err)
	}
	// An artifact-bound invocation renders the conversation binding's explicit
	// null (pointer-for-optional), pinning the pre-discuss shape.
	artifactInvocation, err := domain.NewAgentInvocation("inv-2", []domain.ArtifactID{"art-1"}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}

	finding := domain.Finding{
		ID: "find-1", RunID: "run-1", Source: "codex_github",
		Severity: "P2", Location: &domain.FindingLocation{Path: "daemon/main.go", StartLine: 42, EndLine: 42}, Message: "unchecked error", RawText: "err not handled", CreatedAt: ts,
	}
	findingExternal, err := domain.NewExternalFinding(domain.ExternalFindingInput{
		RunID: "run-1", Forge: domain.ExternalReviewForgeGitHub,
		ReviewerAccountID: 41, ReviewerLogin: "codex[bot]",
		ThreadID: "PRRT_kwDOexample", HeadSHA: "cafebabe",
		Severity: "P1", Location: &domain.FindingLocation{Path: "daemon/main.go", StartLine: 42, EndLine: 42},
		Message: "unchecked error", RawText: "P1: the error return is dropped", CreatedAt: ts,
	})
	if err != nil {
		t.Fatal(err)
	}
	reviewRecord := domaintest.ReviewRecord()
	shadowReviewRecord, err := domain.NewShadowReviewRecord(domain.ShadowReviewRecord{
		InvocationID: "shadow-review-run-1-1", RunID: "run-1", ShadowedRound: 1,
		Source: domain.ShadowReviewClaudeLocal,
		Admission: fake.RecordAdmission(
			domain.RoleShadowReviewer, "run-1", "shadow-review-run-1-1"),
		ConfigurationDigest: domain.Digest("sha256:" + strings.Repeat("f", 64)),
		InstructionDigest:   domain.Digest("sha256:" + strings.Repeat("d", 64)),
		BaseSHA:             "beefcafe", HeadSHA: "cafebabe",
		CompletedAt: ts, CompletionEvidence: domain.Digest("sha256:" + strings.Repeat("a", 64)),
		Outcome: domain.ReviewFindings, FindingIDs: []domain.FindingID{"shadow-find-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	classifierAccuracySample := domain.ClassifierAccuracySample{
		RunID: "run-1", FindingID: "shadow-find-1", ClassificationVersion: 1,
		ShadowInvocationID: shadowReviewRecord.InvocationID,
		Assessment:         domain.ClassifierAssessmentAccurate,
		RecordedAt:         ts.Add(time.Minute),
	}
	reviewDisposition := domain.ReviewDispositionRecord{
		FindingID: finding.ID, RunID: finding.RunID, Round: 1,
		Disposition:        domain.ReviewDispositionDeferred,
		Reason:             "requires a separate hardening unit",
		AdjudicationDigest: domain.Digest("sha256:" + strings.Repeat("a", 64)),
		CreatedAt:          ts,
	}
	externalAdjudication := domain.Digest("sha256:" + strings.Repeat("a", 64))
	externalRemediation := domain.InvocationID("review-run-1-3")
	externalDispositionDeferred := domain.ExternalFindingDisposition{
		FindingID: findingExternal.ID, RunID: findingExternal.RunID, Round: 2,
		Disposition:        domain.ReviewDispositionDeferred,
		Reason:             "requires a separate hardening unit",
		AdjudicationDigest: &externalAdjudication,
		CreatedAt:          ts,
	}
	externalDispositionFixed := domain.ExternalFindingDisposition{
		FindingID: findingExternal.ID, RunID: findingExternal.RunID, Round: 2,
		Disposition: domain.ReviewDispositionFixed, Reason: "remediated in the cycle's next round",
		RemediationInvocationID: &externalRemediation,
		CreatedAt:               ts,
	}
	humanSupersession := domain.FindingDispositionSupersession{
		RunID: finding.RunID, ReversingRound: 3, FindingID: finding.ID, SupersededRound: 1,
		RemediationInvocationID: "review-run-1-2",
		DriftAuditDigest:        domain.Digest("sha256:" + strings.Repeat("b", 64)),
		Authority: domain.DispositionSupersessionAuthority{
			Kind: domain.DispositionSupersessionHumanCommand,
			Command: &domain.DispositionSupersessionCommand{
				ItemID: "production-review-diminishing-run-1-3", ItemVersion: 1, CommandID: "command-1",
			},
		},
		CreatedAt: ts,
	}
	autoSupersession := humanSupersession
	autoSupersession.Authority = domain.DispositionSupersessionAuthority{
		Kind: domain.DispositionSupersessionAutoRoute,
	}
	initiator := domain.InitiatorConfig{
		Type: domain.InitiatorTypeLabel, Label: "freeside", Mode: domain.InitiatorModePropose,
	}
	manualInitiator := domain.InitiatorConfig{Type: domain.InitiatorTypeManual}
	reviewFailure := domain.ReviewFailure{
		InvocationID: "review-run-1-2", RunID: "run-1", Round: 2,
		BaseSHA: "beefcafe", HeadSHA: "cafebabe", Class: domain.ReviewFailureQuota,
		Reason: "provider quota exhausted", ObservedAt: ts,
	}
	commandID := "command-recover-review-1"
	reviewRecovery := domain.ReviewRecoveryTransition{
		RunID: "run-1", InvocationID: "review-run-1-2", Round: 2,
		BaseSHA: "beefcafe", HeadSHA: "cafebabe",
		FailureDigest: "sha256:review-failure-body", CommandID: &commandID,
		Reason: "operator authorized recovery of the displayed contradiction", OccurredAt: ts,
	}
	configCommandID := "command-adopt-review-configuration-1"
	configRecovery := domain.ReviewConfigurationRecoveryTransition{
		RunID: "run-1", InvocationID: "review-run-1-2", Round: 2,
		BaseSHA: "beefcafe", HeadSHA: "cafebabe",
		FailureDigest: "sha256:review-failure-body",
		Repo:          "owner/repo", RepositoryID: 84958515,
		SupersededProfileDigest:  "sha256:profile-superseded",
		SupersedingProfileDigest: "sha256:profile-superseding",
		CommandID:                &configCommandID,
		Reason:                   "operator adopted the superseding review configuration",
		OccurredAt:               ts,
	}
	recoveryRunID := domain.RunID("run-1")
	recoveryItem, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-review-recovery", ProjectID: "proj-1",
		Subject: domain.Subject{Type: domain.SubjectRun, ID: "run-1", RunID: &recoveryRunID},
		Type:    domain.AttentionReviewContradiction, Priority: domain.PriorityHigh,
		Reason:            "review contradicted its execution contract",
		RequestedDecision: []domain.Action{domain.ActionRecoverReview},
		PRHeadSHA:         "cafebabe", ReviewRecoveryBinding: &domain.ReviewRecoveryBinding{
			RunID: "run-1", InvocationID: "review-run-1-2", Round: 2,
			BaseSHA: "beefcafe", HeadSHA: "cafebabe", FailureDigest: "sha256:review-failure-body",
		},
		ItemVersion: 1, InterruptionClass: domain.InterruptionExceptional, Status: domain.StatusOpen,
	}, approved)
	if err != nil {
		t.Fatal(err)
	}
	configRecoveryItem, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-review-configuration", ProjectID: "proj-1",
		Subject: domain.Subject{Type: domain.SubjectRun, ID: "run-1", RunID: &recoveryRunID},
		Type:    domain.AttentionReviewConfiguration, Priority: domain.PriorityHigh,
		Reason:            "review parked on a configuration the trust profile no longer approves",
		RequestedDecision: []domain.Action{domain.ActionAdoptReviewConfiguration, domain.ActionDiscuss, domain.ActionStop},
		PRHeadSHA:         "cafebabe", ReviewConfigurationRecovery: &domain.ReviewConfigurationRecoveryBinding{
			RunID: "run-1", InvocationID: "review-run-1-2", Round: 2,
			BaseSHA: "beefcafe", HeadSHA: "cafebabe", FailureDigest: "sha256:review-failure-body",
			Repo: "owner/repo", RepositoryID: 84958515,
			SupersededProfileDigest: "sha256:profile-superseded",
		},
		ItemVersion: 1, InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen,
	}, approved)
	if err != nil {
		t.Fatal(err)
	}
	adjudicationConfidence := domain.ConfidenceHigh
	findingAdjudicationItem, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-finding-adjudication", ProjectID: "proj-1",
		Subject: domain.Subject{Type: domain.SubjectRun, ID: "run-1", RunID: &recoveryRunID},
		Type:    domain.AttentionFindingAdjudication, Priority: domain.PriorityHigh,
		Reason: "Accepting records each finding's outcome, and the run continues.\n" +
			"finding-1 (reported at daemon/example.go:12): Decline the finding. It's recorded as declined and isn't fixed.",
		RequestedDecision: []domain.Action{
			domain.ActionAcceptRecommendedRoute, domain.ActionChooseAlternativeRoute,
			domain.ActionDiscuss, domain.ActionStop,
		},
		FindingAdjudication: &domain.FindingAdjudicationBinding{
			RunID: "run-1", Round: 2,
			AdjudicationDigest: domain.Digest("sha256:" + strings.Repeat("d", 64)),
			Proposals: []domain.FindingAdjudicationProposal{{
				FindingID:        "finding-1",
				FindingMessage:   "the finding contradicts the approved work unit",
				FindingLocation:  &domain.FindingLocation{Path: "daemon/example.go", StartLine: 12, EndLine: 12},
				Producer:         domain.AdjudicationProducerModel,
				GoalRelationship: domain.GoalContradictory, Route: domain.RouteDecline,
				Rationale:     "the finding contradicts the approved work unit",
				Evidence:      []string{"the reported change lies outside the declared work-unit paths"},
				CitedRules:    []string{"AGENTS.md: stay focused"},
				Assumptions:   []string{"the reported path is accurate"},
				OpenQuestions: []string{"Should a follow-up issue be filed?"},
				Confidence:    &adjudicationConfidence,
				OfferedAlternatives: []domain.OfferedAlternative{{
					Route:       domain.RouteDispute,
					Consequence: "Park the run: nothing is declined, fixed, or published.",
				}},
			}},
		},
		ItemVersion: 1, InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen,
	}, approved)
	if err != nil {
		t.Fatal(err)
	}
	reenrollmentBinding := domain.CodexReenrollmentRecoveryBinding{
		AuthIdentityID: "codex-primary", LeaseFence: 4,
		AuthStoreDigest:      "sha256:replacement-store",
		AccessTokenExpiresAt: ts.Add(24 * time.Hour),
	}
	reenrollmentItem, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-codex-reenrollment", ProjectID: "proj-1",
		Subject: domain.Subject{Type: domain.SubjectSystem, ID: "daemon"},
		Type:    domain.AttentionSystemHealth, Priority: domain.PriorityHigh,
		Reason:                           "Codex identity requires verified re-enrollment",
		RequestedDecision:                []domain.Action{domain.ActionAcknowledge, domain.ActionResolveReenrollment},
		CodexReenrollmentRecoveryBinding: &reenrollmentBinding,
		ItemVersion:                      2, InterruptionClass: domain.InterruptionExceptional,
		Posture: &advisoryPosture, Status: domain.StatusOpen,
	}, approved)
	if err != nil {
		t.Fatal(err)
	}
	hostLossIdentity := domain.AuthIdentityID("claude-primary")
	hostLossItem, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-host-loss", ProjectID: "project-system",
		Subject: domain.Subject{Type: domain.SubjectSystem, ID: "daemon"},
		Type:    domain.AttentionSystemHealth, Priority: domain.PriorityHigh,
		Reason:            "Execution host studio (host-1) takes no new launches",
		RequestedDecision: []domain.Action{domain.ActionAcknowledge, domain.ActionDeclareHostLost},
		HostLossBinding: &domain.HostLossBinding{HostID: "host-1", Launches: []domain.HostLossLaunch{
			{InvocationID: "inv-1", AuthIdentityID: &hostLossIdentity},
			{InvocationID: "inv-2"},
		}},
		ItemVersion: 1, InterruptionClass: domain.InterruptionExceptional,
		Posture: &advisoryPosture, Status: domain.StatusOpen,
	}, approved)
	if err != nil {
		t.Fatal(err)
	}
	reenrollmentCommandID := "command-resolve-reenrollment-1"
	reenrollmentTransition := domain.CodexReenrollmentRecoveryTransition{
		AuthIdentityID:       reenrollmentBinding.AuthIdentityID,
		LeaseFence:           reenrollmentBinding.LeaseFence,
		AuthStoreDigest:      reenrollmentBinding.AuthStoreDigest,
		AccessTokenExpiresAt: reenrollmentBinding.AccessTokenExpiresAt,
		CommandID:            &reenrollmentCommandID,
		Reason:               "operator resolved the verified Codex re-enrollment",
		OccurredAt:           ts,
	}
	classification := domain.Classification{
		FindingID: "find-1", Version: 1, Materiality: "medium", Confidence: "high", Note: "worth fixing",
	}

	policyKey := domain.PolicyKey{
		Key: "rein", Value: "tight",
		Provenance: domain.KeyProvenance{Source: domain.ProvenancePreset, Digest: "sha256:preset"},
	}
	resolvedPolicy, err := domain.NewResolvedPolicy("run-1", []domain.PolicyKey{policyKey})
	if err != nil {
		t.Fatal(err)
	}

	// The protected-path extras are passed unsorted with a duplicate to
	// exercise NewAutomationTrustProfile's canonicalization.
	trustProfileInput := domain.AutomationTrustProfileInput{
		Repo:                       "freeside-ai/demo",
		RepositoryID:               123456789,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        "sha256:workflow-audit",
		Review: domain.ReviewSettings{
			Mode: domain.ReviewFreesideInvoked, ConfigDigest: "sha256:review-config",
		},
		ProtectedPaths: domain.ProtectedPathConfig{
			ExtraAutomationControlPatterns:   []string{"deploy/**", "ci/*.sh", "deploy/**"},
			ExtraVerificationControlPatterns: []string{"Makefile"},
			ExtraPromptsAndPolicyPatterns:    []string{"prompts/**", "policy/**", "prompts/**"},
			ExtraMaterialityRulesPatterns:    []string{"docs/plan.md"},
		},
	}
	trustProfile, err := domain.NewAutomationTrustProfile(trustProfileInput)
	if err != nil {
		t.Fatal(err)
	}
	// The allowlist is passed unsorted with a duplicate, for the same
	// reason; the fixture is otherwise the profile above, so the two goldens
	// differ only in the member and the digest.
	reviewersInput := trustProfileInput
	reviewersInput.ExternalReviewers = []domain.ExternalReviewer{
		{Forge: domain.ExternalReviewForgeGitHub, AccountID: 900, Login: "maintainer", Authority: domain.ExternalReviewDriveRound},
		{Forge: domain.ExternalReviewForgeGitHub, AccountID: 41, Login: "codex[bot]", Authority: domain.ExternalReviewDriveRound},
		{Forge: domain.ExternalReviewForgeGitHub, AccountID: 900, Login: "maintainer", Authority: domain.ExternalReviewDriveRound},
	}
	trustProfileExternalReviewers, err := domain.NewAutomationTrustProfile(reviewersInput)
	if err != nil {
		t.Fatal(err)
	}
	// The issue_comment set is passed unsorted with a duplicate, for the
	// same reason; a listed set needs the key.
	issueCommentInput := trustProfileInput
	issueCommentInput.AllowIssueCommentWorkflows = true
	issueCommentInput.IssueCommentWorkflows = []domain.IssueCommentWorkflow{
		{Path: ".github/workflows/triage.yml", Digest: "sha256:triage-closure"},
		{Path: ".github/workflows/bot.yml", Digest: "sha256:bot-closure"},
		{Path: ".github/workflows/triage.yml", Digest: "sha256:triage-closure"},
	}
	trustProfileIssueCommentWorkflows, err := domain.NewAutomationTrustProfile(issueCommentInput)
	if err != nil {
		t.Fatal(err)
	}
	issueWorkflowInput := trustProfileInput
	issueWorkflowInput.AllowIssueWorkflows = true
	issueWorkflowInput.IssueWorkflows = []domain.IssueCommentWorkflow{
		{Path: ".github/workflows/label.yml", Digest: "sha256:label-closure"},
		{Path: ".github/workflows/auto.yml", Digest: "sha256:auto-closure"},
		{Path: ".github/workflows/label.yml", Digest: "sha256:label-closure"},
	}
	trustProfileIssueWorkflows, err := domain.NewAutomationTrustProfile(issueWorkflowInput)
	if err != nil {
		t.Fatal(err)
	}
	pullRequestChecks := true
	workflowAudit := domain.WorkflowAudit{
		Repo:                "freeside-ai/demo",
		AuditedCommitSHA:    "cafebabe",
		AuditedRef:          "main",
		AuditedAt:           ts,
		WorkflowAuditDigest: "sha256:workflow-audit",
		EffectiveTokenPerms: domain.TokenPermissionsReadOnly,
		OIDCAvailable:       false,
		PullRequestTarget:   true,
		ReusableWorkflows:   true,
		IssueCommentWorkflows: []domain.IssueCommentWorkflow{
			{Path: ".github/workflows/triage.yml", Digest: "sha256:triage-closure"},
		},
		IssueWorkflows: []domain.IssueCommentWorkflow{
			{Path: ".github/workflows/label.yml", Digest: "sha256:label-closure"},
		},
		PullRequestChecks: &pullRequestChecks,
		ReviewDecisionRef: "decision-1",
	}

	// The findings are passed out of canonical order to exercise
	// NewCandidateAuthorization's canonicalization; the waived
	// repo-change-policy finding carries the full waiver shape, and the
	// authorizing variant below shows the computed bit flipping with the
	// finding set.
	controlPlaneCategory := domain.ControlPlaneReviewerInstructions
	blockedAuthorization, err := domain.NewCandidateAuthorization(domain.CandidateAuthorizationInput{
		Repo: "freeside-ai/demo", BaseSHA: "beefcafe", HeadSHA: "cafebabe",
		ImportResultDigest:       "sha256:import-result",
		VerificationRecipeDigest: recipe,
		EvidenceSnapshotDigest:   "sha256:evidence-snapshot",
		VerificationOutcome:      domain.VerificationPassed,
		Findings: []domain.CandidateFinding{
			{
				Class: domain.FindingClassSecret, Origin: domain.FindingOriginImport,
				Kind: "secret", Path: "config/app.env", Detail: "rule aws-key line 3",
				Disposition: domain.DispositionBlocking,
			},
			{
				Class: domain.FindingClassControlPlane, Category: &controlPlaneCategory,
				Origin: domain.FindingOriginImport, Kind: "reviewer_instruction_path",
				Path: "AGENTS.md", Disposition: domain.DispositionBlocking,
			},
			{
				Class: domain.FindingClassImportIntegrity, Origin: domain.FindingOriginImport,
				Kind: "non_regular_change", Path: "bin/tool",
				Disposition: domain.DispositionBlocking,
			},
		},
		TrustProfileDigest: trustProfile.ProfileDigest,
		InvocationID:       "inv-1",
		CreatedAt:          ts,
	})
	if err != nil {
		t.Fatal(err)
	}
	authorization, err := domain.NewCandidateAuthorization(domain.CandidateAuthorizationInput{
		Repo: "freeside-ai/demo", BaseSHA: "beefcafe", HeadSHA: "cafebabe",
		ImportResultDigest:       "sha256:import-result",
		VerificationRecipeDigest: recipe,
		EvidenceSnapshotDigest:   "sha256:evidence-snapshot",
		VerificationOutcome:      domain.VerificationPassed,
		Findings: []domain.CandidateFinding{
			{
				Class: domain.FindingClassRepoChangePolicy, Origin: domain.FindingOriginImport,
				Kind: "size_violation", Path: "assets/big.bin",
				Disposition: domain.DispositionWaived,
				Waiver: &domain.WaiverRecord{
					DecisionID: "decision-2", DecidedBy: domain.AuthorUser, DecidedAt: ts,
					Justification:  "generated fixture, reviewed",
					DecisionDigest: "sha256:decision",
				},
			},
		},
		TrustProfileDigest: trustProfile.ProfileDigest,
		InvocationID:       "inv-1",
		CreatedAt:          ts,
	})
	if err != nil {
		t.Fatal(err)
	}

	// The advisory variant carries the one advisory category (reviewer
	// instructions, plan §5.8 revision 42): surfaced, never waived, and
	// authorizing on its own.
	advisoryAuthorization, err := domain.NewCandidateAuthorization(domain.CandidateAuthorizationInput{
		Repo: "freeside-ai/demo", BaseSHA: "beefcafe", HeadSHA: "cafebabe",
		ImportResultDigest:       "sha256:import-result",
		VerificationRecipeDigest: recipe,
		EvidenceSnapshotDigest:   "sha256:evidence-snapshot",
		VerificationOutcome:      domain.VerificationPassed,
		Findings: []domain.CandidateFinding{
			{
				Class: domain.FindingClassControlPlane, Category: &controlPlaneCategory,
				Origin: domain.FindingOriginImport, Kind: "reviewer_instruction_path",
				Path: "AGENTS.md", Disposition: domain.DispositionAdvisory,
			},
		},
		TrustProfileDigest: trustProfile.ProfileDigest,
		InvocationID:       "inv-1",
		CreatedAt:          ts,
	})
	if err != nil {
		t.Fatal(err)
	}

	attempt := domain.Attempt{ID: "attempt-1", StageID: "stage-1", Number: 1, InvocationID: "inv-1"}
	stage := domain.Stage{ID: "stage-1", RunID: "run-1", Name: "implementation", Attempts: []domain.Attempt{attempt}}
	run := domaintest.Run()
	productionAttempt := domain.ProductionAttempt{
		CampaignID: "campaign-1", AttemptNumber: 2, Kind: domain.ProductionAttemptRetry,
		Reason: "Retry after repairing the acceptance rig", ParentRunID: "run-0",
		SourceDigest: "sha256:source", ApprovedSpecDigest: "sha256:spec",
		SpecificationRunID: "run-specification-1", ImplementationRunID: "run-1",
	}

	// A fresh campaign's initial attempt that revises a blocked implementation
	// run: the typed link back to the blocked run and the answering command
	// (#1083 D2). ParentRunID stays empty because a revision is a new campaign,
	// not a retry.
	revisesRunID := domain.RunID("run-blocked")
	revisionCommandID := "cmd-answer-1"
	productionRevisionAttempt := domain.ProductionAttempt{
		CampaignID: "campaign-2", AttemptNumber: 1, Kind: domain.ProductionAttemptInitial,
		SourceDigest:       "sha256:source",
		SpecificationRunID: "run-specification-2", ImplementationRunID: "run-2",
		RevisesRunID: &revisesRunID, RevisionCommandID: &revisionCommandID,
	}

	// The provider identity the stage below runs under, and a live lease on
	// its auth store. The identity carries the narrowed §5.4 shape: account
	// and operator fields on the identity, the interim client facts under
	// Interim until the #867 adoption moves them onto an enrollment.
	identity := domaintest.AuthIdentity()
	mutationLease := domain.AuthStoreMutationLease{
		AuthIdentityID: identity.ID, Holder: "inv-1", Fence: 1,
		AcquiredAt: ts, ExpiresAt: ts.Add(5 * time.Minute),
	}
	readHold := domain.AuthStoreReadHold{
		AuthIdentityID: identity.ID, Holder: "inv-2",
		AcquiredAt: ts, ExpiresAt: ts.Add(5 * time.Minute),
	}

	// One enrolled harness client on that identity, with the newest entry of
	// its append-only store history. The Claude setup token observes no
	// expiry, so the generation's token_expiry is the explicit null §5.4
	// admits by design; the lease above carries the binding its fence guards.
	enrollment := domain.ClientEnrollment{
		ID: "enroll-claude-owner-cli", AuthIdentityID: identity.ID,
		HarnessClient: domain.HarnessClientClaudeCode, Route: "anthropic_claude_subscription",
		AuthMethod:      domain.AuthMethodSetupToken,
		CredentialMode:  domain.CredentialSubscriptionContained,
		RefreshStrategy: domain.RefreshOnDemand, SupportsReadOnlyAuthSnapshot: true,
		AccountBinding: identity.AccountBinding,
	}
	enrollmentGeneration := domain.EnrollmentGeneration{
		EnrollmentID: enrollment.ID, Ordinal: 3,
		AuthStoreVolume:     "claude-owner-cli-store",
		StoreManifestDigest: new(stageDigest("9")),
		LeaseFence:          1,
		AccountBinding:      identity.AccountBinding,
		RecordedAt:          ts,
	}
	// A generation of a sign-in the Antigravity CLI holds: the daemon never
	// reads that store, so it records no manifest digest, and no expiry.
	cliHeldGeneration := domain.EnrollmentGeneration{
		EnrollmentID: "enroll-google-owner-agy", Ordinal: 1,
		AuthStoreVolume: "agy-owner-store", LeaseFence: 1,
		AccountBinding: "acct-google-owner", RecordedAt: ts,
	}
	// The usage record of the pool that identity meters against. The model id
	// is a fixture value, not a provider claim. The five-hour reading carries a
	// status and reset alone, the shape #1713 proved. The refusal mark on that
	// window shares its instant, so the reading doesn't clear it and both windows
	// are exhausted at ts: the exhausted_mark golden is the reading's, the second.
	poolUsageObservation := domain.PoolUsageObservation{
		Pool: "claude-owner-subscription", Plan: new("max"), Collector: enrollment.ID,
		LastAttempt: &domain.CollectionAttempt{Status: domain.CollectionAttemptSucceeded, At: ts},
		Enrollments: []domain.EnrollmentAvailability{
			{EnrollmentID: enrollment.ID, Answer: domain.AvailabilitySupported, ObservedAt: ts},
		},
		ModelWindows: []domain.ModelWindow{{RouteModelID: "claude-opus-4-1", Window: "seven_day_opus"}},
		Windows: []domain.WindowReading{
			{
				Window: "five_hour", EnrollmentID: enrollment.ID, Generation: enrollmentGeneration.Ordinal,
				Status: domain.WindowStatusAllowed, ResetsAt: new(ts.Add(5 * time.Hour)), ObservedAt: ts,
			},
			{
				Window: "seven_day_opus", EnrollmentID: enrollment.ID, Generation: enrollmentGeneration.Ordinal,
				Status: domain.WindowStatusExhausted, UsedPercent: new(100),
				ResetsAt: new(ts.Add(72 * time.Hour)), Length: new(7 * 24 * time.Hour), ObservedAt: ts,
			},
		},
		RefusalMarks: []domain.RefusalMark{
			{Window: "five_hour", InvocationID: "inv-1", ResetsAt: new(ts.Add(5 * time.Hour)), SetAt: ts},
		},
	}
	poolUsageObservationUnsupported := domain.PoolUsageObservation{
		Pool: "claude-owner-subscription", Collector: enrollment.ID,
		LastAttempt: &domain.CollectionAttempt{Status: domain.CollectionAttemptUnsupported, At: ts},
		Enrollments: []domain.EnrollmentAvailability{
			{EnrollmentID: enrollment.ID, Answer: domain.AvailabilityUnsupported, ObservedAt: ts},
			{EnrollmentID: "enroll-claude-owner-cowork", Answer: domain.AvailabilityFailed, ObservedAt: ts},
		},
	}
	poolUsageObservationFailed := domain.PoolUsageObservation{
		Pool: "claude-owner-subscription", Collector: enrollment.ID,
		LastAttempt: &domain.CollectionAttempt{
			Status: domain.CollectionAttemptFailed, At: ts, Detail: "provider returned 503",
		},
		Enrollments: []domain.EnrollmentAvailability{
			{EnrollmentID: enrollment.ID, Answer: domain.AvailabilityFailed, ObservedAt: ts},
		},
		Windows: []domain.WindowReading{{
			Window: "five_hour", EnrollmentID: enrollment.ID, Generation: enrollmentGeneration.Ordinal,
			Status: domain.WindowStatusAllowed, Quantity: new(int64(1200)), Unit: new("messages"),
			ObservedAt: ts.Add(-time.Hour),
		}},
	}
	// The credential-integrity probe's mark on that generation (issue #1624):
	// a record beside the generation, so the generation's own golden above
	// stays as it was.
	generationIntegrityMark := domain.GenerationIntegrityMark{
		EnrollmentID: enrollment.ID, Ordinal: enrollmentGeneration.Ordinal,
		Finding: domain.CredentialIntegrityTruncation, ObservedAt: ts,
	}
	boundLease := mutationLease
	boundLease.GenerationBinding = &domain.LeaseGenerationBinding{
		EnrollmentID: enrollment.ID, Generation: enrollmentGeneration.Ordinal,
		AuthStoreVolume:     enrollmentGeneration.AuthStoreVolume,
		StoreManifestDigest: enrollmentGeneration.StoreManifestDigest,
	}

	// The admitted-agent configuration objects (§5.4): fragments and the
	// stage-owned launch. The digests inside these goldens pin the canonical
	// encodings — a field-order or encoding change moves them visibly.
	goldenRoute := routeFragment(t)
	goldenAdapter := adapterFragment(t)
	goldenLaunch := launchSpec(t)
	agentIdentity := domain.AuthIdentity{
		ID: "auth-openai-A", Provider: "openai", AccountBinding: "acct-openai-a",
		AuthStoreMutationLease: true, Enabled: true,
	}
	agentEnrollment := domain.ClientEnrollment{
		ID: "enroll-openai-A-codex", AuthIdentityID: agentIdentity.ID,
		HarnessClient: domain.HarnessClientCodexCLI, Route: "openai_chatgpt_codex",
		AuthMethod:      domain.AuthMethodOAuth,
		CredentialMode:  domain.CredentialSubscriptionContained,
		RefreshStrategy: domain.RefreshOnDemand, SupportsReadOnlyAuthSnapshot: true,
		AccountBinding: agentIdentity.AccountBinding,
	}
	// A binding admitted under an agent document, before #2599 removed the
	// documents, recorded that agent's digest and its offer's pricing
	// revision. These literals are the ones the removed agent_definition and
	// offer_fragment goldens held, so the stored-binding goldens below keep
	// their bytes.
	const (
		legacyAgentDigest     domain.Digest = "sha256:fba2e91b81488102b4193bb2a7730f4ec9e5198a98b9baa6c0f2fc6ee60c3b8a"
		legacyPricingRevision string        = "2026-08"
	)

	// The stage inputs of the durable execution record for that attempt; the
	// base admission itself comes from domaintest.ExecutionAdmission.
	authIdentity := identity.ID
	conversationDigest := stageDigest("7")
	vendorDigest := stageDigest("8")
	stageInputs, err := domain.NewStageInputSnapshot(domain.StageInputSnapshotInput{
		InputDigest:         stageDigest("1"),
		SpecificationDigest: stageDigest("2"),
		PromptPackageDigest: stageDigest("3"),
		PolicyDigest:        resolvedPolicy.Digest,
		VendorInstructions: &domain.VendorInstructionSnapshot{
			Vendor:   domain.AgentVendorClaude,
			Delivery: domain.VendorInstructionDeliveryAppendFile,
			Digest:   &vendorDigest,
		},
		ConversationDigest:   &conversationDigest,
		PriorArtifactDigests: []domain.Digest{stageDigest("4"), stageDigest("5")},
		ImageInputDigests:    []domain.Digest{stageDigest("6")},
	})
	if err != nil {
		t.Fatal(err)
	}
	codexStageInput := stageInputs
	codexVendorInstructions := *stageInputs.VendorInstructions
	codexVendorInstructions.Vendor = domain.AgentVendorCodex
	codexStageInput.VendorInstructions = &codexVendorInstructions
	codexStageInput.ID, err = codexStageInput.ComputeID()
	if err != nil {
		t.Fatal(err)
	}
	if err := codexStageInput.Validate(); err != nil {
		t.Fatal(err)
	}
	// The same inputs with a named image and a nested file, in presentation
	// order: the only shape whose encoding carries the attachments key.
	attachmentsStageInput := stageInputs
	attachmentsStageInput.Attachments = []domain.StageInputAttachment{
		{
			Digest: stageDigest("9"), Name: "screenshot.png",
			MediaType: domain.TaskAttachmentMediaPNG, SizeBytes: 48213,
		},
		{
			Digest: stageDigest("a"), Name: "design_handoff/tokens/colors.json",
			MediaType: domain.TaskAttachmentMediaOctetStream, SizeBytes: 1290,
		},
	}
	attachmentsStageInput.ID, err = attachmentsStageInput.ComputeID()
	if err != nil {
		t.Fatal(err)
	}
	if err := attachmentsStageInput.Validate(); err != nil {
		t.Fatal(err)
	}
	admission := domaintest.ExecutionAdmission()
	// The project readiness record: a project whose trust profile is
	// missing and whose GitHub base could not be read on a first
	// evaluation, under stored settings, and the same project ready under
	// file settings, whose revisions render as an explicit null.
	notReady := domain.ProjectReadiness{
		ProjectID: "proj-1", Settings: &domain.SettingsRevisions{Instance: 3, Project: 2}, EvaluatedAt: ts,
		Results: []domain.ProjectReadinessResult{
			{
				Check: domain.ProjectReadinessTrustProfile, Status: domain.ProjectReadinessFailed,
				Detail: "no active trust profile for owner/repo", CheckedAt: ts,
			},
			{Check: domain.ProjectReadinessReviewConfiguration, Status: domain.ProjectReadinessPassed, CheckedAt: ts},
			{
				Check: domain.ProjectReadinessRepositoryBase, Status: domain.ProjectReadinessUnavailable,
				Detail: "read the tip of owner/repo@main: connection refused", CheckedAt: ts,
			},
			{Check: domain.ProjectReadinessPublicationAuthority, Status: domain.ProjectReadinessPassed, CheckedAt: ts},
			{Check: domain.ProjectReadinessWriterImage, Status: domain.ProjectReadinessPassed, CheckedAt: ts},
		},
	}
	if err := notReady.Validate(); err != nil {
		t.Fatal(err)
	}
	ready := domain.ProjectReadiness{ProjectID: "proj-1", EvaluatedAt: ts}
	for _, check := range domain.AllProjectReadinessChecks {
		ready.Results = append(ready.Results, domain.ProjectReadinessResult{
			Check: check, Status: domain.ProjectReadinessPassed, CheckedAt: ts,
		})
	}
	if err := ready.Validate(); err != nil {
		t.Fatal(err)
	}
	// The settings-bound (v7) variant: the base admission composed from
	// stored settings, naming the revisions it was admitted under.
	settingsAdmission := domaintest.ExecutionAdmission(func(in *domain.ExecutionAdmissionInput) {
		in.SettingsRevisions = &domain.SettingsRevisions{Instance: 3, Project: 2}
	})
	// The recipe-bound (v8) variant: a project with no project image pins
	// its recipe binding by value.
	recipeBindingAdmission := domaintest.ExecutionAdmission(func(in *domain.ExecutionAdmissionInput) {
		in.SettingsRevisions = &domain.SettingsRevisions{Instance: 3, Project: 2}
		in.RecipeBinding = &domain.RecipeBinding{
			Repository: "owner/repo", RepositoryID: 424242, CommitSHA: strings.Repeat("c", 40),
			RecipeDigest: domain.Digest("sha256:" + strings.Repeat("e", 64)),
		}
	})
	// The host-bound (v9) variant: the settings-bound admission naming the
	// host its launch runs on.
	executionHostAdmission := domaintest.ExecutionAdmission(func(in *domain.ExecutionAdmissionInput) {
		in.SettingsRevisions = &domain.SettingsRevisions{Instance: 3, Project: 2}
		in.ExecutionHostID = domain.DaemonHostID
	})

	// An uncordoned writer (#3629): a Simulator project's cordoned launch,
	// on a host whose run account isn't the daemon owner's.
	uncordonedAdmission := domaintest.ExecutionAdmission(func(in *domain.ExecutionAdmissionInput) {
		in.Backend = string(domain.BackendUncordonedSimulatorHostProcess)
		in.Capabilities = nil
		in.EgressProfile = domain.EgressHostOpen
		in.SettingsRevisions = &domain.SettingsRevisions{Instance: 3, Project: 2}
		in.ExecutionHostID = "studio"
	})

	// The provider_registry variant: the profile is the only field that
	// differs from the base admission. The declared registry set is not a
	// field here; policy_digest binds it.
	registryAdmission, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
		InvocationID: "inv-1", RunID: "run-1", StageID: "stage-1", AttemptID: "attempt-1",
		Backend: "fresh_vm_read_only_volume_handoff",
		Capabilities: domain.CapabilitySnapshot{
			domain.CapPostExitExport, domain.CapDetachableWorkspace, domain.CapReadOnlyRemount,
		},
		OperatingMode:  domain.ModeAttendedDev,
		CredentialMode: domain.CredentialSubscriptionContained,
		EgressProfile:  domain.EgressProviderRegistry,
		ImageRef:       domain.ImageRef("ghcr.io/freeside-ai/agent@sha256:" + strings.Repeat("ab", 32)),
		SpecDigest:     stageDigest("2"), PolicyDigest: resolvedPolicy.Digest, InputDigest: stageDigest("1"),
		StageInputs:    &stageInputs,
		Base:           domain.BaseRevision{Repo: "owner/repo", RepositoryID: 424242, BaseRef: "refs/heads/main", BaseSHA: "deadbeef"},
		Workspace:      "freeside-handoff-run-1-ws",
		AuthIdentityID: &authIdentity,
		AdmittedAt:     ts,
	})
	if err != nil {
		t.Fatal(err)
	}

	// The plan §5.4 initial registry set. The golden pins the canonical
	// encoding together with the content address it resolves to and the
	// policy value that declares it.
	registrySet, err := domain.NewRegistrySet(initialRegistryHosts)
	if err != nil {
		t.Fatal(err)
	}
	registrySetDigest, err := registrySet.Digest()
	if err != nil {
		t.Fatal(err)
	}
	registrySetDeclaration := struct {
		PolicyKey   string             `json:"policy_key"`
		PolicyValue string             `json:"policy_value"`
		RegistrySet domain.RegistrySet `json:"registry_set"`
		Digest      domain.Digest      `json:"digest"`
	}{domain.RegistrySetPolicyKey, initialRegistryPolicyValue, registrySet, registrySetDigest}

	// A task line and the version that supersedes it: version 1 has no
	// predecessor (explicit null) and version 2 names version 1 by id.
	taskLine, err := domain.NewTaskLine(domain.TaskLineInput{
		TaskID: "task-1", Role: domain.RoleImplementer, Agent: "codex",
		Source: domain.TaskLineSourceSubmitTask, SetBy: "cmd-1",
	}, 1, nil, ts)
	if err != nil {
		t.Fatal(err)
	}
	supersedingTaskLine, err := domain.NewTaskLine(domain.TaskLineInput{
		TaskID: "task-1", Role: domain.RoleImplementer, Agent: "claude-b",
		Source: domain.TaskLineSourceCLISubmit, SetBy: "cli:submission-1",
	}, 2, &taskLine.ID, ts)
	if err != nil {
		t.Fatal(err)
	}
	// A v1 line change and its clear, as stored before v2: no writer builds
	// one now, so the fixture computes the id itself. Their goldens keep the
	// v1 bytes and ids.
	v1Change := func(agent string, cleared bool, replaces *domain.Digest) domain.TaskLineChange {
		t.Helper()
		change := domain.TaskLineChange{
			Encoding: domain.TaskLineChangeEncodingV1, TaskID: "task-1", Role: domain.RoleImplementer,
			Agent: agent, Cleared: cleared, ReplacesID: replaces, RecordedAt: ts,
		}
		if change.ID, err = change.ComputeID(); err != nil {
			t.Fatal(err)
		}
		if err := change.Validate(); err != nil {
			t.Fatal(err)
		}
		return change
	}
	taskLineChange := v1Change("claude-b", false, &taskLine.ID)
	v1ChangedTaskLine, err := domain.NewTaskLine(domain.TaskLineInput{
		TaskID: "task-1", Role: domain.RoleImplementer, Agent: "claude-b",
		Source: domain.TaskLineSourceCLILineChange, SetBy: string(taskLineChange.ID),
	}, 2, &taskLine.ID, ts)
	if err != nil {
		t.Fatal(err)
	}
	taskLineClear := v1Change("", true, &v1ChangedTaskLine.ID)
	// The selections v2 lines carry: an enrollment, a model, and an effort.
	selectionA := &domain.TaskLineSelection{EnrollmentID: "claude-max-a", ModelID: "claude-opus-4-5", Effort: "high"}
	selectionB := &domain.TaskLineSelection{EnrollmentID: "claude-max-b", ModelID: "claude-sonnet-4-5", Effort: "medium"}
	taskLineV2, err := domain.NewTaskLine(domain.TaskLineInput{
		TaskID: "task-1", Role: domain.RoleImplementer, Selection: selectionA,
		Source: domain.TaskLineSourceSubmitTask, SetBy: "cmd-1",
	}, 1, nil, ts)
	if err != nil {
		t.Fatal(err)
	}
	// A v2 line change and the line that cites it, and the clear that
	// follows: a cleared line names no agent and selects nothing.
	taskLineChangeV2, err := domain.NewTaskLineChange("task-1", domain.RoleImplementer, selectionB, &taskLineV2.ID, ts)
	if err != nil {
		t.Fatal(err)
	}
	changedTaskLine, err := domain.NewTaskLine(domain.TaskLineInput{
		TaskID: "task-1", Role: domain.RoleImplementer, Selection: selectionB,
		Source: domain.TaskLineSourceCLILineChange, SetBy: string(taskLineChangeV2.ID),
	}, 2, &taskLineV2.ID, ts)
	if err != nil {
		t.Fatal(err)
	}
	taskLineClearV2, err := domain.NewTaskLineChange("task-1", domain.RoleImplementer, nil, &changedTaskLine.ID, ts)
	if err != nil {
		t.Fatal(err)
	}
	clearedTaskLine, err := domain.NewTaskLine(domain.TaskLineInput{
		TaskID: "task-1", Role: domain.RoleImplementer, Cleared: true,
		Source: domain.TaskLineSourceCLILineChange, SetBy: string(taskLineClearV2.ID),
	}, 3, &changedTaskLine.ID, ts)
	if err != nil {
		t.Fatal(err)
	}
	// Router lines, one per tier (plan §5.4, revision 107). The readings rank
	// two pools by their weekly resets: claude-max-b resets first.
	rankedBy := []domain.TaskLineRankingReading{
		{Pool: "claude-max-b", Window: "seven_day", ResetsAt: ts.Add(30 * time.Hour), ObservedAt: ts.Add(-time.Hour)},
		{Pool: "claude-max-a", Window: "seven_day", ResetsAt: ts.Add(80 * time.Hour), ObservedAt: ts.Add(-2 * time.Hour)},
	}
	// The drain-first account takes the task whatever the resets.
	routerDrainFirstTaskLine, err := domain.NewTaskLine(domain.TaskLineInput{
		TaskID: "task-1", Role: domain.RoleImplementer, Selection: selectionA,
		Source: domain.TaskLineSourceRouter, SetBy: "router:task-1",
		Provenance: &domain.TaskLineProvenance{
			PolicyRevision: 2, Tier: domain.TaskLineSelectionDrainFirstAccount, Pool: "claude-max-a", RankedBy: rankedBy,
		},
	}, 1, nil, ts)
	if err != nil {
		t.Fatal(err)
	}
	// With no account, the pool that resets soonest takes it.
	routerSoonestResetTaskLine, err := domain.NewTaskLine(domain.TaskLineInput{
		TaskID: "task-1", Role: domain.RoleImplementer, Selection: selectionB,
		Source: domain.TaskLineSourceRouter, SetBy: "router:task-1",
		Provenance: &domain.TaskLineProvenance{
			PolicyRevision: 1, Tier: domain.TaskLineSelectionSoonestReset, Pool: "claude-max-b", RankedBy: rankedBy,
		},
	}, 1, nil, ts)
	if err != nil {
		t.Fatal(err)
	}
	routingPolicy, err := domain.NewRoutingPolicy(domain.RoutingPolicyInput{
		Roles: []domain.RoutingPolicyRole{
			{Role: domain.RoleImplementer, Enrollments: []domain.ClientEnrollmentID{"claude-max-a", "claude-max-b"}},
			{Role: domain.RoleReviewer, Enrollments: []domain.ClientEnrollmentID{"claude-max-b"}},
		},
		Source: domain.RoutingPolicySourceCLISet, SetBy: "cli:operator",
		LineupRevision: domain.Digest("sha256:" + strings.Repeat("a", 64)),
	}, 1, ts)
	if err != nil {
		t.Fatal(err)
	}
	// The same orders with a drain-first account: the pool that takes every
	// new task ahead of reset order (revision 107).
	drainFirstRoutingPolicy, err := domain.NewRoutingPolicy(domain.RoutingPolicyInput{
		Roles: []domain.RoutingPolicyRole{
			{Role: domain.RoleImplementer, Enrollments: []domain.ClientEnrollmentID{"claude-max-a", "claude-max-b"}},
			{Role: domain.RoleReviewer, Enrollments: []domain.ClientEnrollmentID{"claude-max-b"}},
		},
		Source: domain.RoutingPolicySourceClientSet, SetBy: "device:phone",
		LineupRevision:    domain.Digest("sha256:" + strings.Repeat("a", 64)),
		DrainFirstAccount: new(domain.UsagePoolID("claude-owner-subscription")),
	}, 2, ts)
	if err != nil {
		t.Fatal(err)
	}
	// No reset is known and the policy's first enrollment's window is marked,
	// so the router passes over claude-max-a and takes the next pool in the
	// order.
	routerPolicyOrderTaskLine, err := domain.NewTaskLine(domain.TaskLineInput{
		TaskID: "task-1", Role: domain.RoleImplementer, Selection: selectionB,
		Source: domain.TaskLineSourceRouter, SetBy: "router:task-1",
		Provenance: &domain.TaskLineProvenance{
			PolicyRevision: 1, Tier: domain.TaskLineSelectionPolicyOrder, Pool: "claude-max-b",
			RankedBy: []domain.TaskLineRankingReading{},
			PassedOver: &domain.TaskLinePassedOverMark{
				Enrollment: "claude-max-a", Pool: "claude-max-a", Window: "seven_day_opus",
				Source: domain.ExhaustedMarkProviderRefusal, MarkedAt: ts.Add(-time.Hour), ResetsAt: new(ts.Add(50 * time.Hour)),
			},
		},
	}, 1, nil, ts)
	if err != nil {
		t.Fatal(err)
	}
	// The operator moved the parked task off claude-a's exhausted pool: the
	// implementer's router line gains a second version on claude-b's pool,
	// citing the move's record, here one stored before #2735.
	alternateAgentMoveTaskLine, err := domain.NewTaskLine(domain.TaskLineInput{
		TaskID: "task-1", Role: domain.RoleImplementer, Selection: selectionB,
		Source: domain.TaskLineSourceAlternateAgentMove, SetBy: string(v1ParkedMoveRetry.ID),
		Provenance: &domain.TaskLineProvenance{
			PolicyRevision: 1, Tier: domain.TaskLineSelectionPolicyOrder, Pool: "claude-max-b",
			RankedBy: []domain.TaskLineRankingReading{},
			PassedOver: &domain.TaskLinePassedOverMark{
				Enrollment: "claude-max-a", Pool: "claude-max-a", Window: "seven_day_opus",
				Source: domain.ExhaustedMarkProviderRefusal, MarkedAt: ts.Add(-time.Hour), ResetsAt: new(ts.Add(50 * time.Hour)),
			},
		},
	}, 2, &routerPolicyOrderTaskLine.ID, ts)
	if err != nil {
		t.Fatal(err)
	}
	// Each line above as stored before v2, naming its agent: no writer
	// builds one now, so the fixture computes the id itself. Their goldens
	// keep the v1 bytes and ids that migration 0130 copies unchanged.
	asV1 := func(line domain.TaskLine, agent string, predecessor *domain.Digest, setBy string) domain.TaskLine {
		t.Helper()
		line.Encoding, line.Agent, line.Selection = domain.TaskLineEncodingV1, agent, nil
		line.PredecessorID, line.SetBy = predecessor, setBy
		if line.ID, err = line.ComputeID(); err != nil {
			t.Fatal(err)
		}
		if err := line.Validate(); err != nil {
			t.Fatal(err)
		}
		return line
	}
	v1ClearedTaskLine := asV1(clearedTaskLine, "", &v1ChangedTaskLine.ID, string(taskLineClear.ID))
	v1RouterDrainFirstTaskLine := asV1(routerDrainFirstTaskLine, "claude-a", nil, routerDrainFirstTaskLine.SetBy)
	v1RouterSoonestResetTaskLine := asV1(routerSoonestResetTaskLine, "claude-b", nil, routerSoonestResetTaskLine.SetBy)
	// A line stored before routing policy ordered enrollments names the
	// agent it passed over.
	agentMarked := func(line domain.TaskLine) domain.TaskLine {
		provenance, mark := *line.Provenance, *line.Provenance.PassedOver
		mark.Agent, mark.Enrollment = "claude-a", ""
		provenance.PassedOver = &mark
		line.Provenance = &provenance
		return line
	}
	v1RouterPolicyOrderTaskLine := asV1(agentMarked(routerPolicyOrderTaskLine), "claude-b", nil,
		routerPolicyOrderTaskLine.SetBy)
	v1AlternateAgentMoveTaskLine := asV1(agentMarked(alternateAgentMoveTaskLine), "claude-b",
		&v1RouterPolicyOrderTaskLine.ID, alternateAgentMoveTaskLine.SetBy)

	// The agent-bound (v4) variant: the §5.4 admission step 5 snapshot rides
	// beside the existing fields, and its presence selects the new encoding
	// version, which this golden pins through the changed content address.
	agentIdentityID := agentIdentity.ID
	agentAdmission, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
		InvocationID: "inv-3", RunID: "run-1", StageID: "stage-1", AttemptID: "attempt-3",
		Backend: "fresh_vm_read_only_volume_handoff",
		Capabilities: domain.CapabilitySnapshot{
			domain.CapPostExitExport, domain.CapDetachableWorkspace,
		},
		OperatingMode:  domain.ModeAttendedDev,
		CredentialMode: domain.CredentialSubscriptionContained,
		EgressProfile:  domain.EgressProviderOnly,
		ImageRef:       domain.ImageRef("ghcr.io/freeside-ai/agent@sha256:" + strings.Repeat("ab", 32)),
		SpecDigest:     stageDigest("2"), PolicyDigest: resolvedPolicy.Digest, InputDigest: stageDigest("1"),
		Base:           domain.BaseRevision{Repo: "owner/repo", RepositoryID: 424242, BaseRef: "refs/heads/main", BaseSHA: "deadbeef"},
		Workspace:      "freeside-handoff-run-1-ws",
		StageInputs:    &codexStageInput,
		AuthIdentityID: &agentIdentityID,
		AgentBinding: &domain.AdmissionAgentBinding{
			AgentDigest:          legacyAgentDigest,
			LaunchDigest:         goldenLaunch.Digest,
			TreatmentDigest:      stageDigest("d"),
			PricingRevision:      legacyPricingRevision,
			LineupRevision:       stageDigest("c"),
			EnrollmentID:         agentEnrollment.ID,
			EnrollmentGeneration: 2,
			StoreManifestDigest:  new(stageDigest("9")),
			EffectiveEgress:      goldenRoute.InferenceAuthorities,
			SelectionSource:      domain.AgentSelectionSourceLineup,
		},
		AdmittedAt: ts,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Before the selection source, a binding carried "attended": true, and
	// this golden pinned the id such a body was stored under. The flag is no
	// longer read: the decoded body resolves to another id, so the stored
	// record is refused rather than read as a current one.
	const attendedFlagAdmissionID = "sha256:30c98a416a17ac8c357accdf8cfca31370765dad9e6dafab9a4e427ad647822c"
	attendedAdmission := agentAdmission
	attendedBinding := *agentAdmission.AgentBinding
	attendedBinding.SelectionSource = ""
	attendedAdmission.AgentBinding = &attendedBinding
	attendedAdmission.ID = attendedFlagAdmissionID
	attendedBody, err := json.Marshal(attendedAdmission)
	if err != nil {
		t.Fatal(err)
	}
	var attendedFields map[string]any
	if err := json.Unmarshal(attendedBody, &attendedFields); err != nil {
		t.Fatal(err)
	}
	attendedFields["agent_binding"].(map[string]any)["attended"] = true
	if attendedBody, err = json.Marshal(attendedFields); err != nil {
		t.Fatal(err)
	}
	var attendedDecoded domain.ExecutionAdmission
	if err := json.Unmarshal(attendedBody, &attendedDecoded); err != nil {
		t.Fatal(err)
	}
	if err := attendedDecoded.Validate(); !errors.Is(err, domain.ErrAdmissionInconsistent) {
		t.Fatalf("admission stored with the attended flag: Validate() = %v, want %v",
			err, domain.ErrAdmissionInconsistent)
	}
	// The hydration-skipping (v6) variant: the agent-bound admission with a
	// backend configuration, a capability manifest, and the skip set, so the
	// golden pins v6 winning over every earlier label (v2 through v5).
	noHydrationManifest := stageDigest("e")
	noHydrationAdmission := agentAdmission
	noHydrationAdmission.BackendConfigurationDigest = stageDigest("f")
	noHydrationAdmission.CapabilityManifestDigest = &noHydrationManifest
	noHydrationAdmission.WorkspaceHydration = domain.WorkspaceHydrationNone
	noHydrationAdmission.ID, err = noHydrationAdmission.ComputeID()
	if err != nil {
		t.Fatal(err)
	}
	if err := noHydrationAdmission.Validate(); err != nil {
		t.Fatal(err)
	}
	// The task-line variant: the same agent chosen by a task line, which the
	// binding names by the line's id.
	taskLineBinding := *agentAdmission.AgentBinding
	taskLineBinding.SelectionSource = domain.AgentSelectionSourceTaskLine
	taskLineBinding.SelectionRecordID = taskLine.ID
	taskLineAdmission, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
		InvocationID: "inv-5", RunID: agentAdmission.RunID, StageID: agentAdmission.StageID, AttemptID: "attempt-5",
		Backend: agentAdmission.Backend, Capabilities: agentAdmission.Capabilities,
		OperatingMode: agentAdmission.OperatingMode, CredentialMode: agentAdmission.CredentialMode,
		EgressProfile: agentAdmission.EgressProfile, ImageRef: agentAdmission.ImageRef,
		SpecDigest: agentAdmission.SpecDigest, PolicyDigest: agentAdmission.PolicyDigest,
		InputDigest: agentAdmission.InputDigest, Base: agentAdmission.Base,
		Workspace: agentAdmission.Workspace, StageInputs: agentAdmission.StageInputs,
		AuthIdentityID: agentAdmission.AuthIdentityID, AgentBinding: &taskLineBinding,
		AdmittedAt: ts,
	})
	if err != nil {
		t.Fatal(err)
	}
	// A Claude agent-bound variant whose launch passes an explicit model and
	// effort: pins the optional route_model_id, requested_effort, and
	// native_effort fields, which every binding above omits.
	claudeIdentityID := domain.AuthIdentityID("auth-anthropic-A")
	claudeAdmission, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
		InvocationID: "inv-4", RunID: "run-1", StageID: "stage-1", AttemptID: "attempt-4",
		Backend: "fresh_vm_read_only_volume_handoff",
		Capabilities: domain.CapabilitySnapshot{
			domain.CapPostExitExport, domain.CapDetachableWorkspace,
		},
		OperatingMode:  domain.ModeAttendedDev,
		CredentialMode: domain.CredentialSubscriptionContained,
		EgressProfile:  domain.EgressProviderOnly,
		ImageRef:       domain.ImageRef("ghcr.io/freeside-ai/agent@sha256:" + strings.Repeat("ab", 32)),
		SpecDigest:     stageDigest("2"), PolicyDigest: resolvedPolicy.Digest, InputDigest: stageDigest("1"),
		Base:           domain.BaseRevision{Repo: "owner/repo", RepositoryID: 424242, BaseRef: "refs/heads/main", BaseSHA: "deadbeef"},
		Workspace:      "freeside-handoff-run-1-ws",
		StageInputs:    &stageInputs,
		AuthIdentityID: &claudeIdentityID,
		AgentBinding: &domain.AdmissionAgentBinding{
			AgentDigest:          stageDigest("a"),
			LaunchDigest:         goldenLaunch.Digest,
			TreatmentDigest:      stageDigest("d"),
			PricingRevision:      "2026-09",
			LineupRevision:       stageDigest("c"),
			EnrollmentID:         "anthropic-A/claude",
			EnrollmentGeneration: 1,
			StoreManifestDigest:  new(stageDigest("9")),
			EffectiveEgress:      []string{"api.anthropic.com"},
			RouteModelID:         "claude-opus-5-5",
			RequestedEffort:      domain.EffortMax,
			NativeEffort:         "max",
			SelectionSource:      domain.AgentSelectionSourceLineup,
		},
		AdmittedAt: ts,
	})
	if err != nil {
		t.Fatal(err)
	}
	// The review snapshot: the agent binding a routed review was admitted
	// under, unattended and lineup-chosen, with the model and effort the
	// review launch passed.
	reviewAdmission, err := domain.NewReviewAdmission(domain.ReviewAdmission{
		InvocationID: "review-run-1-1", RunID: "run-1", Role: domain.RoleReviewer,
		AuthIdentityID: agentIdentityID, LineageGroup: "openai",
		AgentBinding: domain.AdmissionAgentBinding{
			AgentDigest:          legacyAgentDigest,
			LaunchDigest:         goldenLaunch.Digest,
			TreatmentDigest:      stageDigest("d"),
			PricingRevision:      legacyPricingRevision,
			LineupRevision:       stageDigest("c"),
			EnrollmentID:         agentEnrollment.ID,
			EnrollmentGeneration: 2,
			StoreManifestDigest:  new(stageDigest("9")),
			EffectiveEgress:      []string{"chatgpt.com:443"},
			RouteModelID:         "gpt-5.2-codex",
			RequestedEffort:      domain.EffortHigh,
			NativeEffort:         "high",
			SelectionSource:      domain.AgentSelectionSourceLineup,
		},
		AdmittedAt: ts,
	})
	if err != nil {
		t.Fatal(err)
	}
	// The run facts #979 records on a binding: the Claude variant again, with
	// the harness, lineage group, and cost owner its closure held. Every
	// binding above omits them and keeps the id it had before they existed.
	recordedFactsBinding := *claudeAdmission.AgentBinding
	recordedFactsBinding.HarnessClient = domain.HarnessClientClaudeCode
	recordedFactsBinding.LineageGroup = "anthropic"
	recordedFactsBinding.CostOwner = "platform-team"
	recordedFactsAdmission, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
		InvocationID: "inv-6", RunID: claudeAdmission.RunID, StageID: claudeAdmission.StageID, AttemptID: "attempt-6",
		Backend: claudeAdmission.Backend, Capabilities: claudeAdmission.Capabilities,
		OperatingMode: claudeAdmission.OperatingMode, CredentialMode: claudeAdmission.CredentialMode,
		EgressProfile: claudeAdmission.EgressProfile, ImageRef: claudeAdmission.ImageRef,
		SpecDigest: claudeAdmission.SpecDigest, PolicyDigest: claudeAdmission.PolicyDigest,
		InputDigest: claudeAdmission.InputDigest, Base: claudeAdmission.Base,
		Workspace: claudeAdmission.Workspace, StageInputs: claudeAdmission.StageInputs,
		AuthIdentityID: claudeAdmission.AuthIdentityID, AgentBinding: &recordedFactsBinding,
		AdmittedAt: ts,
	})
	if err != nil {
		t.Fatal(err)
	}
	recordedFactsReviewBinding := reviewAdmission.AgentBinding
	recordedFactsReviewBinding.HarnessClient = domain.HarnessClientCodexCLI
	recordedFactsReviewBinding.LineageGroup = reviewAdmission.LineageGroup
	recordedFactsReviewBinding.CostOwner = "platform-team"
	recordedFactsReview := reviewAdmission
	recordedFactsReview.AgentBinding = recordedFactsReviewBinding
	// The binding #2734 admits under a selection: the four admission goldens
	// carry it, with the selection digest as the agent digest, a treatment
	// grouped by the launched model and effort, the lineage group derived
	// from the client and model, and neither an offer's pricing revision
	// nor a Freeside effort level. Every fixture derived from the agent
	// bindings above keeps the bytes it had before selections existed.
	goldenSelection := domain.AgentSelection{
		EncodingVersion: domain.AgentSelectionEncodingVersion, EnrollmentID: agentEnrollment.ID,
		ModelID: "gpt-5.6-sol", Effort: "xhigh", AdapterDigest: goldenAdapter.Digest,
	}
	if goldenSelection.Digest, err = goldenSelection.ComputeDigest(); err != nil {
		t.Fatal(err)
	}
	selected := func(binding domain.AdmissionAgentBinding, client domain.HarnessClientKind, model, effort string) domain.AdmissionAgentBinding {
		t.Helper()
		selection := domain.AgentSelection{
			EncodingVersion: domain.AgentSelectionEncodingVersion, EnrollmentID: binding.EnrollmentID,
			ModelID: model, Effort: effort, AdapterDigest: goldenAdapter.Digest,
		}
		if selection.Digest, err = selection.ComputeDigest(); err != nil {
			t.Fatal(err)
		}
		if binding.TreatmentDigest, err = domain.SelectionTreatmentDigest(goldenRoute, goldenAdapter, binding.LaunchDigest, selection); err != nil {
			t.Fatal(err)
		}
		binding.AgentDigest = selection.Digest
		binding.SelectionDigest = selection.Digest
		binding.SelectionModelID = selection.ModelID
		binding.SelectionEffort = selection.Effort
		binding.PricingRevision = ""
		binding.RequestedEffort = ""
		binding.HarnessClient = client
		binding.LineageGroup = domain.LineageGroupOf(client, model)
		return binding
	}
	selectedExecution := func(a domain.ExecutionAdmission, client domain.HarnessClientKind, model, effort string) domain.ExecutionAdmission {
		t.Helper()
		binding := selected(*a.AgentBinding, client, model, effort)
		a.AgentBinding = &binding
		if a.ID, err = a.ComputeID(); err != nil {
			t.Fatal(err)
		}
		if err := a.Validate(); err != nil {
			t.Fatal(err)
		}
		return a
	}
	selectedAgentAdmission := selectedExecution(agentAdmission, goldenAdapter.ClientKind, goldenSelection.ModelID, goldenSelection.Effort)
	selectedTaskLineAdmission := selectedExecution(taskLineAdmission, goldenAdapter.ClientKind, goldenSelection.ModelID, goldenSelection.Effort)
	selectedClaudeAdmission := selectedExecution(claudeAdmission, domain.HarnessClientClaudeCode, "claude-opus-5-5", "max")
	selectedReviewAdmission := reviewAdmission
	selectedReviewAdmission.AgentBinding = selected(reviewAdmission.AgentBinding, domain.HarnessClientCodexCLI, "gpt-5.2-codex", "high")
	selectedReviewAdmission.LineageGroup = selectedReviewAdmission.AgentBinding.LineageGroup
	if err := selectedReviewAdmission.Validate(); err != nil {
		t.Fatal(err)
	}
	cliHeldReviewAdmission := selectedReviewAdmission
	cliHeldBase := reviewAdmission.AgentBinding
	cliHeldBase.EnrollmentID = cliHeldGeneration.EnrollmentID
	cliHeldBase.EnrollmentGeneration = cliHeldGeneration.Ordinal
	cliHeldBinding := selected(cliHeldBase, domain.HarnessClientAntigravityCLI, "gemini-3-pro", "high")
	cliHeldBinding.StoreManifestDigest, cliHeldBinding.AuthStoreVolume = nil, cliHeldGeneration.AuthStoreVolume
	cliHeldBinding.RouteModelID = "gemini-3-pro"
	cliHeldBinding.EffectiveEgress = []string{"daily-cloudcode-pa.googleapis.com:443", "oauth2.googleapis.com:443", "www.googleapis.com:443"}
	cliHeldReviewAdmission.AgentBinding = cliHeldBinding
	cliHeldReviewAdmission.LineageGroup = cliHeldBinding.LineageGroup
	if err := cliHeldReviewAdmission.Validate(); err != nil {
		t.Fatal(err)
	}

	// The facts each kind of admission projects: a writer with every fact
	// recorded, a binding from before #979 (no harness, lineage, or cost
	// owner), a legacy admission with no binding, and a reviewer that
	// differs from the implementer and has no remediator to compare with.
	writerFacts := domain.AdmittedFactsOfExecution(recordedFactsAdmission, domain.RoleImplementer)
	preFactsWriterFacts := domain.AdmittedFactsOfExecution(claudeAdmission, domain.RoleImplementer)
	uncordonedWriterFacts := domain.AdmittedFactsOfExecution(uncordonedAdmission, domain.RoleImplementer)
	legacyWriterFacts := domain.AdmittedFactsOfExecution(admission, "")
	// A writer admitted since #2596 also carries its selection; every facts
	// fixture above predates it and keeps the four selection fields null.
	selectedWriterFacts := domain.AdmittedFactsOfExecution(
		selectedExecution(recordedFactsAdmission, domain.HarnessClientClaudeCode, "claude-opus-5-5", "max"), domain.RoleImplementer)
	reviewerFacts := domain.AdmittedFactsOfReview(recordedFactsReview, map[domain.RoleName]string{
		domain.RoleImplementer: "anthropic",
	})
	admittedFailureItem, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-execution-failure-admitted", ProjectID: "proj-1", Subject: subject,
		Type: domain.AttentionExecutionFailure, Priority: domain.PriorityUrgent,
		Reason:            "the implementation stage failed",
		RequestedDecision: []domain.Action{domain.ActionRetry, domain.ActionStop},
		ExecutionFailure: &domain.ExecutionFailureFacts{
			Outcome: domain.ExecutionOutcomeFailed, Cause: domain.FailureCauseQuota,
			Stage: domain.StageNameImplementation, InvocationID: writerFacts.InvocationID,
			Admitted: &writerFacts,
		},
		ItemVersion: 1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: &ts, Status: domain.StatusOpen,
	}, approved)
	if err != nil {
		t.Fatal(err)
	}
	adapterConformance := adapterConformanceRecord(t)

	waivedProfileDigest := domain.Digest("sha256:trust-profile-v1")
	// The waived, unattended variant: both pointer-for-optional branches
	// (waiver present, auth identity absent under clean verification) render
	// explicitly, so neither discriminator goes unpinned.
	waivedAdmission, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
		InvocationID: "inv-2", RunID: "run-1", StageID: "stage-1", AttemptID: "attempt-2",
		Backend:                    "fresh_vm_read_only_volume_handoff",
		BackendConfigurationDigest: "sha256:1111111111111111111111111111111111111111111111111111111111111111",
		Capabilities:               domain.CapabilitySnapshot(domain.AllRunnerCapabilities),
		OperatingMode:              domain.ModeUnattended,
		CredentialMode:             domain.CredentialSubscriptionContained,
		EgressProfile:              domain.EgressCleanVerification,
		ImageRef:                   domain.ImageRef("ghcr.io/freeside-ai/verifier@sha256:" + strings.Repeat("cd", 32)),
		SpecDigest:                 stageDigest("2"), PolicyDigest: resolvedPolicy.Digest, InputDigest: stageDigest("1"),
		StageInputs:        &stageInputs,
		Base:               domain.BaseRevision{Repo: "owner/repo", RepositoryID: 424242, BaseRef: "refs/heads/main", BaseSHA: "deadbeef"},
		Workspace:          "freeside-handoff-run-1-ws",
		TrustProfileDigest: &waivedProfileDigest,
		BackupEncryptionWaiver: &domain.BackupEncryptionWaiver{
			RepositoryID: 424242, Reason: "phase 1a.2 supervised runs (plan §5.7)",
		},
		AdmittedAt: ts,
	})
	if err != nil {
		t.Fatal(err)
	}

	evidenceManifest := domain.Digest("sha256:evidence-manifest")
	export, err := domain.NewExecutionExport(domain.ExecutionExportInput{
		InvocationID: "inv-1", AdmissionID: admission.ID,
		ObservedBaseSHA: "deadbeef", HeadSHA: "cafebabe",
		ManifestDigest:         "sha256:change-manifest",
		EvidenceManifestDigest: &evidenceManifest,
		CommitPlanPresent:      true,
		RecordedAt:             ts.Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	currentImportStart := domain.CurrentImportStart{
		InvocationID: admission.InvocationID,
		AdmissionID:  admission.ID,
	}

	// The command binds the item above: its accepted version, head, and the
	// item's derived binding set (union of the evidence and claim digests). The
	// digests are passed out of order to exercise NewCommand's canonicalization.
	command, err := domain.NewCommand(domain.CommandInput{
		CommandID: "cmd-1", DeviceID: "device-1", ItemID: "item-1",
		ItemVersion: 1, PRHeadSHA: "cafebabe",
		ArtifactDigests: []domain.Digest{"sha256:log", "sha256:img"},
		Action:          domain.ActionOpenPR,
	})
	if err != nil {
		t.Fatal(err)
	}
	// The discuss shape carries conversation content: the message body and its
	// attachment digests, which stay in authored order (no canonicalization).
	discussCommand, err := domain.NewCommand(domain.CommandInput{
		CommandID: "cmd-2", DeviceID: "device-1", ItemID: "item-1",
		ItemVersion: 1, PRHeadSHA: "cafebabe",
		ArtifactDigests: []domain.Digest{"sha256:log", "sha256:img"},
		Action:          domain.ActionDiscuss,
		Message:         "why does the retry loop back off twice?",
		Attachments:     []domain.Digest{"sha256:screen2", "sha256:screen1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// An answer that chose options on the card: the record keeps the typed
	// answers, and its message is the daemon-rendered answer, pinned here for
	// a mixed answer (chosen options, one decision answered in the note, and
	// the note).
	chosenTarget, chosenStore := "Current and previous", "SQLite"
	questionAnswers := []domain.QuestionAnswer{
		{DecisionIndex: 2, OptionLabel: &chosenStore},
		{DecisionIndex: 0, OptionLabel: &chosenTarget},
		{DecisionIndex: 1},
	}
	renderedAnswer, err := domain.RenderQuestionAnswers(questionAnswers,
		"Keep the old endpoint behind a flag until the next release.")
	if err != nil {
		t.Fatal(err)
	}
	answerCommand, err := domain.NewCommand(domain.CommandInput{
		CommandID: "cmd-answer", DeviceID: "device-1", ItemID: "question-1",
		ItemVersion: 1, ArtifactDigests: []domain.Digest{"sha256:question"},
		Action: domain.ActionAnswerWithoutRetry, Message: renderedAnswer,
		QuestionAnswers: questionAnswers,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Comprehension telemetry (plan §8, §9): the capability contract a device
	// registers, the daemon-derived action surface, one plain and one
	// action-bearing event, an operator-recorded defect, and a command carrying
	// the daemon-stamped decision evidence.
	clientCapabilityContract, err := domain.NewClientCapabilityContract("device-1",
		[]domain.Action{domain.ActionOpenPR, domain.ActionReturnToAgent, domain.ActionDismiss, domain.ActionApprove})
	if err != nil {
		t.Fatal(err)
	}
	decisionActionSurface, err := domain.DeriveDecisionActionSurface("device-1", decisionSurface, clientCapabilityContract)
	if err != nil {
		t.Fatal(err)
	}
	comprehensionCardOpened, err := domain.NewComprehensionEvent(domain.ComprehensionEventInput{
		DeviceID: "device-1", EventID: "event-card-1", ItemID: "item-1",
		Kind: domain.ComprehensionCardOpened, ItemDecisionSurfaceDigest: decisionSurface.Digest,
		OccurredAt: ts, Sequence: 1,
	}, ts.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	actionSurfaceDigest := decisionActionSurface.Digest
	comprehensionActionTaken, err := domain.NewComprehensionEvent(domain.ComprehensionEventInput{
		DeviceID: "device-1", EventID: "event-action-1", ItemID: "item-1",
		Kind: domain.ComprehensionActionTaken, ItemDecisionSurfaceDigest: decisionSurface.Digest,
		DecisionActionSurfaceDigest: &actionSurfaceDigest, CommandID: "cmd-1",
		OccurredAt: ts.Add(time.Minute), Sequence: 2,
	}, ts.Add(time.Minute+time.Second))
	if err != nil {
		t.Fatal(err)
	}
	comprehensionDefect := domain.ComprehensionDefect{
		ItemID: "item-1", ClaimDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
		RecordedAt: ts.Add(3 * time.Hour), Reason: "the readiness summary overstated the passing checks",
	}
	evidenceAction := domain.ActionOpenPR
	evidenceSource := domain.RecommendationDaemonPolicy
	commandWithEvidence, err := command.WithDecisionEvidence(domain.CommandDecisionEvidence{
		ActionSurfaceDigest:  decisionActionSurface.Digest,
		RecommendedAction:    &evidenceAction,
		RecommendationSource: &evidenceSource,
	})
	if err != nil {
		t.Fatal(err)
	}

	projectImage, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: "freeasinbird/gh-imgup", RepositoryID: 1278475858,
		CommitSHA:          "6ab4e3dff2be53f74bde9b8b3150290775152f9f",
		RecipeDigest:       domain.Digest("sha256:" + strings.Repeat("ef", 32)),
		PreparationCommand: []string{"/usr/local/bin/freeside-project-prepare"},
		BaseImageRef: domain.ImageRef("ghcr.io/freeside-ai/agent-claude@sha256:" +
			strings.Repeat("ab", 32)),
		ImageRef: domain.ImageRef("127.0.0.1:5100/freeside-project-freeasinbird-gh-imgup@sha256:" +
			strings.Repeat("cd", 32)),
	})
	if err != nil {
		t.Fatal(err)
	}

	projectImageWithEnvironment, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: projectImage.Repository, RepositoryID: projectImage.RepositoryID,
		CommitSHA: projectImage.CommitSHA, RecipeDigest: projectImage.RecipeDigest,
		PreparationCommand: projectImage.PreparationCommand,
		BaseImageRef:       projectImage.BaseImageRef, ImageRef: projectImage.ImageRef,
		Environment: &domain.ProjectImageEnvironment{
			PackageJSONSHA256: strings.Repeat("12", 32),
			PackageLockSHA256: strings.Repeat("34", 32),
			PreparationDigest: domain.Digest("sha256:" + strings.Repeat("56", 32)),
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	projectImageGoEnvironment, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: "freeside-ai/freeside", RepositoryID: 1023456789,
		CommitSHA: projectImage.CommitSHA, RecipeDigest: projectImage.RecipeDigest,
		PreparationCommand: projectImage.PreparationCommand,
		BaseImageRef:       projectImage.BaseImageRef,
		ImageRef: domain.ImageRef("127.0.0.1:5100/freeside-project-freeside-ai-freeside@sha256:" +
			strings.Repeat("cd", 32)),
		Environment: &domain.ProjectImageEnvironment{
			Toolchain:         domain.ProjectToolchainGo,
			GoModuleDir:       "daemon",
			GoModSHA256:       strings.Repeat("78", 32),
			GoSumSHA256:       strings.Repeat("9a", 32),
			PreparationDigest: domain.Digest("sha256:" + strings.Repeat("56", 32)),
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	projectImageSwiftEnvironment, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: "freeside-ai/freeside", RepositoryID: 1023456789,
		CommitSHA: projectImage.CommitSHA, RecipeDigest: projectImage.RecipeDigest,
		PreparationCommand: projectImage.PreparationCommand,
		BaseImageRef:       projectImage.BaseImageRef,
		ImageRef: domain.ImageRef("127.0.0.1:5100/freeside-project-freeside-ai-freeside@sha256:" +
			strings.Repeat("ef", 32)),
		Environment: &domain.ProjectImageEnvironment{
			Toolchain:             domain.ProjectToolchainSwift,
			SwiftPackageDir:       "app",
			PackageSwiftSHA256:    strings.Repeat("bc", 32),
			PackageResolvedSHA256: strings.Repeat("de", 32),
			PreparationDigest:     domain.Digest("sha256:" + strings.Repeat("56", 32)),
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	projectImageGoSwiftEnvironment, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: "freeside-ai/freeside", RepositoryID: 1023456789,
		CommitSHA: projectImage.CommitSHA, RecipeDigest: projectImage.RecipeDigest,
		PreparationCommand: projectImage.PreparationCommand,
		BaseImageRef:       projectImage.BaseImageRef,
		ImageRef: domain.ImageRef("127.0.0.1:5100/freeside-project-freeside-ai-freeside@sha256:" +
			strings.Repeat("fa", 32)),
		Environment: &domain.ProjectImageEnvironment{
			Toolchain:             domain.ProjectToolchainGoSwift,
			GoModuleDir:           "daemon",
			SwiftPackageDir:       "app",
			GoModSHA256:           strings.Repeat("78", 32),
			GoSumSHA256:           strings.Repeat("9a", 32),
			PackageSwiftSHA256:    strings.Repeat("bc", 32),
			PackageResolvedSHA256: strings.Repeat("de", 32),
			PreparationDigest:     domain.Digest("sha256:" + strings.Repeat("56", 32)),
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	admittedImagePointer := domain.AdmittedImagePointer{
		RepositoryID: projectImage.RepositoryID, Repository: projectImage.Repository,
		Harness: domain.HarnessClientClaudeCode, ImageID: projectImage.ID,
		ImageRef: projectImage.ImageRef, AdvancedAt: ts,
	}

	upkeepRefusal, err := domain.NewImageUpkeepRefusal(domain.ImageUpkeepRefusalInput{
		RepositoryID: projectImage.RepositoryID, Repository: projectImage.Repository,
		Harness: domain.HarnessClientClaudeCode, TipSHA: strings.Repeat("e", 40),
		MeasuredFromImageID: projectImage.ID, Class: domain.ImageUpkeepRefusalPolicy,
		Findings: []domain.ImageUpkeepClauseFinding{{
			Clause: domain.RebuildRefusalRecipeChanged,
			Detail: "recipe digest changed at the tip",
		}},
		RecordedAt: ts,
	})
	if err != nil {
		t.Fatal(err)
	}
	hostFaultRefusal, err := domain.NewImageUpkeepRefusal(domain.ImageUpkeepRefusalInput{
		RepositoryID: projectImage.RepositoryID, Repository: projectImage.Repository,
		Harness: domain.HarnessClientClaudeCode, TipSHA: strings.Repeat("e", 40),
		MeasuredFromImageID: projectImage.ID, Class: domain.ImageUpkeepRefusalHostFault,
		RecordedAt: ts,
	})
	if err != nil {
		t.Fatal(err)
	}
	tipObservation := domain.RepositoryTipObservation{
		RepositoryID: projectImage.RepositoryID, Repository: projectImage.Repository,
		Branch: "main", TipSHA: strings.Repeat("e", 40), ObservedAt: ts,
		UpkeepTipSHA: projectImage.CommitSHA,
	}

	project, err := domain.NewProject("project-alpha", "freeasinbird/gh-imgup", 1278475858)
	if err != nil {
		t.Fatal(err)
	}
	adoptedRecipe := domain.Digest("sha256:" + strings.Repeat("c1", 32))
	adoptionProposal, err := domain.NewImagePolicyAdoptionProposal(domain.ImagePolicyAdoptionParameters{
		ProjectID: project.ID, RefusalRecordID: upkeepRefusal.ID, RecipeDigest: &adoptedRecipe,
		RegistryAuthorities: []string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	policyAdoption, err := domain.NewImagePolicyAdoption(domain.ProposalInstance{
		ID: "proposal-0123456789abcdef0123456789abcdef",
		Admission: domain.ProposalAdmissionKey{
			Source: domain.ProposalSourceUpkeepRefusal, RefusalRecordID: upkeepRefusal.ID,
		},
		ProposalBatchID: "batch-adoption", Proposal: adoptionProposal, CreatedAt: ts,
	}, project, ts)
	if err != nil {
		t.Fatal(err)
	}

	conformanceCeiling, ok := domain.ProvableCapabilities(domain.BackendFreshVMReadOnlyVolumeHandoff)
	if !ok {
		t.Fatal("fresh-vm class has no registered ceiling")
	}
	backendConformance, err := domain.NewBackendConformance(domain.BackendConformanceInput{
		Backend:             domain.BackendFreshVMReadOnlyVolumeHandoff,
		Outcome:             domain.ConformancePassed,
		ConfigurationDigest: "sha256:1111111111111111111111111111111111111111111111111111111111111111",
		Capabilities:        conformanceCeiling,
		ProvedAt:            time.Date(2026, 7, 27, 8, 30, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	// The store stamps the generation at append; the golden pins the
	// reconstructed render.
	backendConformance.Host = domain.DaemonHostID
	backendConformance.Generation = 7
	failedConformance, err := domain.NewBackendConformance(domain.BackendConformanceInput{
		Backend:             domain.BackendFreshVMReadOnlyVolumeHandoff,
		Outcome:             domain.ConformanceFailed,
		ConfigurationDigest: "sha256:1111111111111111111111111111111111111111111111111111111111111111",
		ProvedAt:            time.Date(2026, 7, 27, 9, 15, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	failedConformance.Host = domain.DaemonHostID
	failedConformance.Generation = 8
	supersededConformance, err := domain.NewBackendConformance(domain.BackendConformanceInput{
		Backend:             domain.BackendFreshVMReadOnlyVolumeHandoff,
		Outcome:             domain.ConformanceSuperseded,
		ConfigurationDigest: "sha256:1111111111111111111111111111111111111111111111111111111111111111",
		ProvedAt:            time.Date(2026, 7, 27, 9, 20, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	supersededConformance.Host = domain.DaemonHostID
	supersededConformance.Generation = 9
	restoreTestedAt := ts.Add(2 * time.Hour)
	backupCheckpoint := domain.BackupCheckpoint{
		CheckpointID:           "0123456789abcdef0123456789abcdef",
		SyncEpoch:              "abcdef0123456789abcdef0123456789",
		ServerRevision:         42,
		SQLiteSnapshotDigest:   "sha256:snapshot",
		ArtifactManifestDigest: "sha256:artifact-manifest",
		CreatedAt:              ts,
		CompletedAt:            ts.Add(time.Hour),
		RestoreTestedAt:        &restoreTestedAt,
	}

	// Run observation fixtures (#394): the milestone timeline, hold, and
	// liveness shapes an operator client consumes. The blocked milestone and
	// the hold observation pin the closed reason-code render; the plain
	// milestone pins the explicit-null render of every kind-scoped detail
	// pointer.
	obsInvocationID := domain.InvocationID("inv-1")
	submittedMilestone := domain.RunMilestone{
		RunID: "run-1", Kind: domain.MilestoneRunSubmitted,
		InvocationID: &obsInvocationID, RecordedAt: ts,
	}
	observedTerminal := domain.ObservedStatusFailed
	terminalMilestone := domain.RunMilestone{
		RunID: "run-1", Kind: domain.MilestoneTerminalRecorded,
		InvocationID: &obsInvocationID, Terminal: &observedTerminal,
		RecordedAt: ts.Add(10 * time.Minute),
	}
	observedOutcome := domain.ExecutionOutcomeFailed
	outcomeMilestone := domain.RunMilestone{
		RunID: "run-1", Kind: domain.MilestoneExecutionOutcomeRecorded,
		InvocationID: &obsInvocationID, Outcome: &observedOutcome,
		RecordedAt: ts.Add(9 * time.Minute),
	}
	blockedReason := domain.HoldBaseAdvanced
	blockedMilestone := domain.RunMilestone{
		RunID: "run-1", Kind: domain.MilestonePublicationBlocked,
		InvocationID: &obsInvocationID, Reason: &blockedReason,
		RecordedAt: ts.Add(11 * time.Minute),
	}
	publicationInvocationID := domain.InvocationID("publish-production-run-1")
	completedMilestone := domain.RunMilestone{
		RunID: "run-1", Kind: domain.MilestoneWorkUnitCompleted,
		InvocationID: &publicationInvocationID,
		RecordedAt:   ts.Add(12 * time.Minute),
	}
	invocationObservation := domain.InvocationObservation{
		InvocationID: "inv-1", RunID: "run-1",
		Status: domain.ObservedStatusRunning, Live: true,
		ObservedAt: ts.Add(3 * time.Minute),
	}
	holdObservation := domain.RunHoldObservation{
		RunID: "run-1", InvocationID: &obsInvocationID,
		Reason:          domain.HoldOperationStopped,
		FirstObservedAt: ts.Add(time.Minute),
		LastObservedAt:  ts.Add(2 * time.Minute),
	}
	holdClearedAt := ts.Add(3 * time.Minute)
	holdSpan := domain.RunHoldSpan{
		RunID: "run-1", InvocationID: &obsInvocationID,
		Reason:          domain.HoldOperationStopped,
		FirstObservedAt: ts.Add(time.Minute),
		LastObservedAt:  ts.Add(2 * time.Minute),
		ClearedAt:       &holdClearedAt,
	}
	openHoldSpan := holdSpan
	openHoldSpan.InvocationID = nil
	openHoldSpan.ClearedAt = nil
	// Clocks derive from milestones, so the fixtures pin what RunClocksOf
	// serves: a finished run, and one still working at the read.
	clockInvocation := domain.InvocationID("inv-clock")
	clockMilestones := []domain.RunMilestone{
		{RunID: "run-1", Kind: domain.MilestoneRunSubmitted, InvocationID: &clockInvocation, RecordedAt: ts},
		{RunID: "run-1", Kind: domain.MilestoneInvocationStarted, InvocationID: &clockInvocation, RecordedAt: ts.Add(90 * time.Second)},
		{RunID: "run-1", Kind: domain.MilestoneExecutionExportRecorded, InvocationID: &clockInvocation, RecordedAt: ts.Add(5*time.Minute + 500*time.Millisecond)},
	}
	runClocks := *domain.RunClocksOf(clockMilestones, true, ts.Add(time.Hour))
	runClocksOpen := *domain.RunClocksOf(clockMilestones[:2], false, ts.Add(10*time.Minute))
	// Work hours (#3241) over the clock fixtures' run: an empty period, the
	// finished run held before it started, a run that crosses midnight, and
	// the run still working while a card waited before it started.
	workHours := func(t *testing.T, period domain.WorkHoursPeriod, asOf time.Time, project *domain.ProjectID,
		runs []domain.WorkHoursRun, items []domain.AttentionItem,
	) domain.WorkHours {
		t.Helper()
		hours, err := domain.WorkHoursOf(domain.WorkHoursInput{
			Period: period, AsOf: asOf, ProjectID: project, HoldHistorySince: ts.Add(-24 * time.Hour),
			Runs: runs, Items: items,
		})
		if err != nil {
			t.Fatalf("work hours fixture: %v", err)
		}
		return hours
	}
	workHoursDay := domain.WorkHoursPeriod{From: ts, Days: 1, Location: time.UTC}
	workHoursProject := domain.ProjectID("proj-1")
	workHoursEmpty := workHours(t, domain.WorkHoursPeriod{From: ts, Days: 2, Location: time.UTC}, ts.Add(time.Hour), nil, nil, nil)
	workHoursOneTask := workHours(t, workHoursDay, ts.Add(time.Hour), &workHoursProject,
		[]domain.WorkHoursRun{{
			RunID: "run-1", TaskID: "task-1", Milestones: clockMilestones, Finished: true,
			Holds: []domain.RunHoldSpan{{
				RunID: "run-1", Reason: domain.HoldMachineCapacity, FirstObservedAt: ts.Add(30 * time.Second),
				LastObservedAt: ts.Add(45 * time.Second), ClearedAt: new(ts.Add(time.Minute)),
			}},
		}}, nil)
	midnight := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
	crossingInvocation := domain.InvocationID("inv-crossing")
	workHoursCrossing := workHours(t, domain.WorkHoursPeriod{From: ts, Days: 2, Location: time.UTC}, midnight.Add(time.Hour), nil,
		[]domain.WorkHoursRun{{
			RunID: "run-1", TaskID: "task-1", Finished: true,
			Milestones: []domain.RunMilestone{
				{RunID: "run-1", Kind: domain.MilestoneRunSubmitted, InvocationID: &crossingInvocation, RecordedAt: midnight.Add(-10 * time.Minute)},
				{RunID: "run-1", Kind: domain.MilestoneInvocationStarted, InvocationID: &crossingInvocation, RecordedAt: midnight.Add(-5 * time.Minute)},
				{RunID: "run-1", Kind: domain.MilestoneExecutionExportRecorded, InvocationID: &crossingInvocation, RecordedAt: midnight.Add(10 * time.Minute)},
			},
		}}, nil)
	waitingRun := domain.RunID("run-1")
	workHoursInProgress := workHours(t, workHoursDay, ts.Add(10*time.Minute), nil,
		[]domain.WorkHoursRun{{RunID: waitingRun, TaskID: "task-1", Milestones: clockMilestones[:2]}},
		[]domain.AttentionItem{{
			ID: "item-1", Subject: domain.Subject{RunID: &waitingRun}, Status: domain.StatusOpen,
			CreatedAt: new(ts.Add(30 * time.Second)),
		}})
	exhaustedPool := domain.UsagePoolID("claude-owner-subscription")
	usagePoolHold := holdObservation
	usagePoolHold.Reason = domain.HoldUsagePoolExhausted
	usagePoolHold.UsagePool = &exhaustedPool
	// An unattended specification attempt whose task line names an agent
	// refused after it resolved: the attempt runs a prompt the line does not
	// select.
	refusedAgent := "implementer-agent"
	refusedStage := domain.StageNameSpecification
	refusedLaunch := domain.Digest("sha256:specification-launch")
	admissionHoldObservation := domain.RunHoldObservation{
		RunID: "run-1", InvocationID: &obsInvocationID,
		Reason: domain.HoldAdmissionPolicyRefused,
		Detail: &domain.AdmissionRefusal{
			Check: domain.AdmissionCheckAgentPrompt, Agent: &refusedAgent,
			LaunchStage: &refusedStage, LaunchDigest: &refusedLaunch,
		},
		FirstObservedAt: ts.Add(time.Minute),
		LastObservedAt:  ts.Add(2 * time.Minute),
	}
	// A task line whose enrollment does not serve the model it names: the
	// refusal names the part and the held enrollment, never the typed model.
	unservedEnrollment := domain.ClientEnrollmentID("claude-ig")
	unservedStage := domain.StageNameImplementation
	unservedLaunch := domain.Digest("sha256:implementation-launch")
	admissionUnservedHold := domain.RunHoldObservation{
		RunID: "run-1", InvocationID: &obsInvocationID,
		Reason: domain.HoldAdmissionPolicyRefused,
		Detail: &domain.AdmissionRefusal{
			Check:       domain.AdmissionCheckAgentResolution,
			LaunchStage: &unservedStage, LaunchDigest: &unservedLaunch,
			Unserved: &domain.AdmissionUnserved{
				Part: domain.AgentSelectionPartModel, EnrollmentID: &unservedEnrollment,
			},
		},
		FirstObservedAt: ts.Add(time.Minute),
		LastObservedAt:  ts.Add(2 * time.Minute),
	}
	upkeepRefusalID := domain.Digest("sha256:" + strings.Repeat("e1", 32))
	upkeepItemID := domain.ItemID("item-image-policy-adoption")
	upkeepTaskID := domain.TaskID("task-image-maintenance")
	upkeepHold := func(fact domain.ImageUpkeepHold) domain.RunHoldObservation {
		return domain.RunHoldObservation{
			RunID: "run-1", Reason: domain.HoldImageUpkeepPending, ImageUpkeep: &fact,
			FirstObservedAt: ts.Add(time.Minute), LastObservedAt: ts.Add(2 * time.Minute),
		}
	}
	rebuildHold := upkeepHold(domain.ImageUpkeepHold{Pending: domain.ImageUpkeepPendingRebuild})
	adoptionHold := upkeepHold(domain.ImageUpkeepHold{
		Pending: domain.ImageUpkeepPendingAdoptionProposal, RefusalRecordID: &upkeepRefusalID,
		ProposalItemID: &upkeepItemID,
	})
	maintenanceHold := upkeepHold(domain.ImageUpkeepHold{
		Pending: domain.ImageUpkeepPendingMaintenanceTask, RefusalRecordID: &upkeepRefusalID,
		MaintenanceTaskID: &upkeepTaskID,
	})
	quotaResetsAt := ts.Add(5 * time.Hour)
	quotaWindowHold := domain.RunHoldObservation{
		RunID: "run-2", InvocationID: &obsInvocationID,
		Reason: domain.HoldQuotaWindowExhausted,
		QuotaWindow: &domain.QuotaWindowHold{Pool: exhaustedPool, ExhaustedMark: domain.ExhaustedMark{
			Window: "five_hour", Source: domain.ExhaustedMarkProviderRefusal,
			InvocationID: new(domain.InvocationID("inv-run-1-implement")),
			ResetsAt:     &quotaResetsAt, SetAt: ts.Add(time.Minute),
		}},
		FirstObservedAt: ts.Add(time.Minute),
		LastObservedAt:  ts.Add(2 * time.Minute),
	}
	quotaWindowHoldOffers := quotaWindowHold
	quotaWindowHoldOffers.QuotaWindow = new(*quotaWindowHold.QuotaWindow)
	quotaWindowHoldOffers.QuotaWindow.AlternateAgents = alternateAgentOffers
	machineCapacityHold := domain.RunHoldObservation{
		RunID: "run-2", InvocationID: &obsInvocationID,
		Reason: domain.HoldMachineCapacity,
		MachineCapacity: &domain.MachineCapacityHold{
			ReservationMiB: 4352, ReservedMiB: 6400, BudgetMiB: 8192, Ahead: 1,
		},
		FirstObservedAt: ts.Add(time.Minute),
		LastObservedAt:  ts.Add(2 * time.Minute),
	}
	cordonedLaunchFact := domain.CordonedLaunchHold{
		Hosts: []domain.CordonedLaunchHost{
			{
				HostID:        domain.DaemonHostID,
				Conditions:    []domain.ExecutionHostCondition{domain.ExecutionHostCordonedCountFull},
				CordonedCount: &domain.CordonedLaunchCount{Running: 2, Limit: 2},
			},
			{
				HostID:     "mac-studio",
				Conditions: []domain.ExecutionHostCondition{domain.ExecutionHostNoDesktopSession},
			},
		},
		Ahead: 1,
	}
	cordonedLaunchHold := domain.RunHoldObservation{
		RunID: "run-2", InvocationID: &obsInvocationID,
		Reason:          domain.HoldCordonedLaunchCap,
		CordonedLaunch:  &cordonedLaunchFact,
		FirstObservedAt: ts.Add(time.Minute),
		LastObservedAt:  ts.Add(2 * time.Minute),
	}
	runObservation := domain.RunObservation{
		RunID:      "run-1",
		Milestones: []domain.RunMilestone{submittedMilestone, outcomeMilestone, terminalMilestone},
		Hold:       &holdObservation,
		Invocations: []domain.InvocationObservation{
			invocationObservation,
		},
	}

	// A ready item superseded because its earned-against head moved (§7, issue
	// #496): the daemon records the readiness_invalidation fact in the same
	// transition that supersedes it, so the api example's
	// readiness_invalidation branch is pinned beside the superseded status.
	invalidatedItem := item
	invalidatedItem.ItemVersion = item.ItemVersion + 1
	invalidatedItem.Status = domain.StatusSuperseded
	invalidatedItem.ReadinessInvalidation = &domain.ReadinessInvalidation{
		Reason: domain.ReadinessInvalidationHeadChanged,
		Bound:  "cafebabe", Observed: "feedface",
		ObservedAt: ts.Add(50 * time.Minute),
	}
	if err := invalidatedItem.Validate(); err != nil {
		t.Fatal(err)
	}
	// The same ready item, still open, after both publication deadlines its
	// watch armed elapsed (#2752), in firing order: each records its nominal
	// deadline's arming instant and elapses a minute after the deadline.
	elapsedDeadlinesItem := item
	elapsedDeadlinesItem.ItemVersion = item.ItemVersion + 2
	elapsedDeadlinesItem.ElapsedDeadlines = []domain.ElapsedDeadline{
		{
			Kind: domain.SchedulePRChecksDeadline, ArmedAt: ts.Add(time.Hour),
			DeadlineSeconds: 1800, ElapsedAt: ts.Add(91 * time.Minute),
		},
		{
			Kind: domain.ScheduleReviewWaitThreshold, ArmedAt: ts.Add(time.Hour),
			DeadlineSeconds: 86400, ElapsedAt: ts.Add(25*time.Hour + time.Minute),
		},
	}
	if err := elapsedDeadlinesItem.Validate(); err != nil {
		t.Fatal(err)
	}
	requiredCheckItem := item
	requiredCheckItem.ItemVersion = item.ItemVersion + 3
	infrastructure := domain.CheckFailureInfrastructure
	requiredCheckItem.RequiredCheck = &domain.RequiredCheck{
		State: domain.RequiredCheckFailed, FailureClass: &infrastructure,
		HeadSHA: item.PRHeadSHA, FailedJobs: []string{"daemon / macos (test, darwin 1/1)"},
		Reruns: 1, ObservedAt: ts.Add(95 * time.Minute),
	}
	if err := requiredCheckItem.Validate(); err != nil {
		t.Fatal(err)
	}
	identityInvalidatedItem := item
	identityInvalidatedItem.ItemVersion = item.ItemVersion + 1
	identityInvalidatedItem.Status = domain.StatusSuperseded
	identityInvalidatedItem.ReadinessInvalidation = &domain.ReadinessInvalidation{
		Reason: domain.ReadinessInvalidationIdentityChanged,
		Bound:  "84958515#450", Observed: "84958516#451",
		ObservedAt: ts.Add(51 * time.Minute),
	}
	if err := identityInvalidatedItem.Validate(); err != nil {
		t.Fatal(err)
	}

	// Durable-scheduler fixtures (§5.16, #442): one schedule per shape class
	// (a one-shot deadline, the base-advance watch with its kind-scoped
	// detail, the expiring installation poll, a permanent trusted-config job,
	// and a concluded deadline), plus an occurrence pair and the trusted
	// event. The api/openapi.yaml examples are lifted from these.
	itemID := domain.ItemID("item-1")
	itemVersion := 1
	scheduleRunID := domain.RunID("run-1")
	schedulePolicyDigest := resolvedPolicy.Digest
	deadlineAt := ts.Add(30 * time.Minute)
	deadlineSchedule, err := domain.NewSchedule(domain.ScheduleInput{
		ID: "schedule-pr_checks_deadline-item-1", ProjectID: "project-1",
		Kind: domain.SchedulePRChecksDeadline,
		Subject: domain.ScheduleSubject{
			Type: domain.ScheduleSubjectAttentionItem, ItemID: &itemID, ItemVersion: &itemVersion,
		},
		RunID: &scheduleRunID, PolicyDigest: &schedulePolicyDigest,
		CreatedAt: ts, FireAt: &deadlineAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	registrationID := int64(4385298)
	activeEpoch := int64(1)
	intentRevision := int64(2)
	pollInterval := int64(2)
	pollExpiry := ts.Add(10 * time.Minute)
	pollSchedule, err := domain.NewSchedule(domain.ScheduleInput{
		ID: "schedule-installation_poll-4385298", ProjectID: "project-system",
		Kind: domain.ScheduleInstallationPoll,
		Subject: domain.ScheduleSubject{
			Type:           domain.ScheduleSubjectInstallationIntent,
			RegistrationID: &registrationID, ActiveEpoch: &activeEpoch,
			DurableIntentRevision: &intentRevision,
		},
		CreatedAt: ts, IntervalSeconds: &pollInterval, ExpiresAt: &pollExpiry,
	})
	if err != nil {
		t.Fatal(err)
	}
	janitorInterval := int64(30)
	janitorSchedule, err := domain.NewSchedule(domain.ScheduleInput{
		ID: "schedule-janitor", ProjectID: "project-system",
		Kind:      domain.ScheduleJanitor,
		Subject:   domain.ScheduleSubject{Type: domain.ScheduleSubjectTrustedConfig},
		CreatedAt: ts, IntervalSeconds: &janitorInterval,
	})
	if err != nil {
		t.Fatal(err)
	}
	imageUpkeepSchedule, err := domain.NewSchedule(domain.ScheduleInput{
		ID: "schedule-image-upkeep", ProjectID: "project-system",
		Kind:      domain.ScheduleImageUpkeep,
		Subject:   domain.ScheduleSubject{Type: domain.ScheduleSubjectTrustedConfig},
		CreatedAt: ts, IntervalSeconds: &janitorInterval,
	})
	if err != nil {
		t.Fatal(err)
	}
	firedSchedule, err := deadlineSchedule.Concluded(
		domain.ScheduleFired, domain.ResolutionDeadlineElapsed, ts.Add(31*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	pendingOccurrence := domain.ScheduleOccurrence{
		ScheduleID: deadlineSchedule.ID, Generation: deadlineSchedule.Generation,
		NominalFireAt: deadlineAt, Status: domain.OccurrencePending,
		CreatedAt: ts.Add(31 * time.Minute),
		Gap: &domain.ScheduleFireGap{
			MissedOccurrences: 1, EarliestMissedAt: deadlineAt.Add(-time.Minute),
		},
	}
	occurrenceConsumedAt := ts.Add(32 * time.Minute)
	consumedOutcome := domain.OutcomeHandled
	consumedOccurrence := pendingOccurrence
	consumedOccurrence.Status = domain.OccurrenceConsumed
	consumedOccurrence.ConsumedAt = &occurrenceConsumedAt
	consumedOccurrence.Outcome = &consumedOutcome
	scheduleEvent, err := domain.NewScheduleEvent(
		deadlineSchedule, pendingOccurrence, ts.Add(31*time.Minute))
	if err != nil {
		t.Fatal(err)
	}

	boundIssue := 443
	unitDeclaration, err := domain.NewWorkUnitDeclaration(domain.WorkUnitDeclarationInput{
		CompletionCriterion: domain.CompletionBoundIssueClosedByMergedPR,
		BoundIssue:          &boundIssue,
		DependsOnIssues:     []int{440, 442},
		DeclaredPaths:       []string{"daemon/", "devlog/"},
		ContractSerialized:  true,
	}, "run-1", "project-1", ts)
	if err != nil {
		t.Fatal(err)
	}
	unitPRBinding := domain.WorkUnitPRBinding{
		UnitID: unitDeclaration.ID, Repo: "owner/repo", RepositoryID: 84958515,
		PRNumber: 450, BaseRef: "main", HeadSHA: "cafebabe",
		RecordedAt: ts.Add(time.Hour),
	}
	readyItemPRBinding := domain.ReadyItemPRBinding{
		ItemID: "item-ready-1", RunID: "run-1", ProducingInvocationID: "inv-1",
		PublicationInvocationID: "publish-production-run-1",
		PublicationIdentity:     "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Repo:                    "owner/repo",
		RepositoryID:            84958515, PRNumber: 450, BaseRef: "main",
		HeadSHA: "cafebabe", RecordedAt: ts.Add(time.Hour),
	}
	pullMergeFact := domain.PullMergeFact{
		Repo: "owner/repo", RepositoryID: 84958515, PRNumber: 450,
		State: domain.PullRequestClosed, Merged: true,
		MergeCommitSHA: "deadbeef", BaseRef: "main", HeadSHA: "cafebabe",
		ObservedAt: ts.Add(2 * time.Hour),
	}
	issueStateFact := domain.IssueStateFact{
		Repo: "owner/repo", RepositoryID: 84958515, IssueNumber: 443,
		State: domain.IssueClosed, ClosedByCommitSHA: "deadbeef",
		ObservedAt: ts.Add(2 * time.Hour),
	}
	nativeReviewObservation := domain.NativeReviewObservation{
		Repo: "owner/repo", RepositoryID: 84958515, PRNumber: 450,
		Provider: domain.NativeReviewCodexGitHub, Kind: domain.NativeReviewFindings,
		NativeID: 900100, AuthorLogin: "chatgpt-codex-connector",
		ReviewCommitSHA: "cafebabe", ReviewState: "COMMENTED", BindingHeadSHA: "cafebabe",
		SubmittedAt: ts.Add(2 * time.Hour), ObservedAt: ts.Add(3 * time.Hour),
		Findings: []domain.Finding{{
			ID: "native-comment-800200", RunID: "run-1", Source: "codex_github",
			Severity: "P2", Location: &domain.FindingLocation{Path: "daemon/main.go", StartLine: 42, EndLine: 42},
			Message: "unchecked error", RawText: "P2: the error return is dropped",
			CreatedAt: ts.Add(2 * time.Hour),
		}},
	}
	nativeReviewCleanPass := domain.NativeReviewObservation{
		Repo: "owner/repo", RepositoryID: 84958515, PRNumber: 450,
		Provider: domain.NativeReviewCodexGitHub, Kind: domain.NativeReviewCleanPass,
		NativeID: 700300, AuthorLogin: "chatgpt-codex-connector",
		BindingHeadSHA: "cafebabe",
		SubmittedAt:    ts.Add(2 * time.Hour), ObservedAt: ts.Add(3 * time.Hour),
	}
	unitCompletion, completed := domain.EvaluateWorkUnitCompletion(
		unitDeclaration, unitPRBinding, pullMergeFact, &issueStateFact)
	if !completed {
		t.Fatal("golden completion fixture did not evaluate as completed")
	}
	unitRebaseProof := domain.WorkUnitRebaseProof{
		UnitID: unitDeclaration.ID, RepositoryID: 84958515, PRNumber: 450,
		ReviewedBaseSHA: "facefeed", ReviewedHeadSHA: "cafebabe", ProvenHeadSHA: "c0ffee00",
		ReviewedTreeSHA: "feedf00d", Proven: true, RecordedAt: ts.Add(2 * time.Hour),
	}
	unitRebaseRefusal := domain.WorkUnitRebaseProof{
		UnitID: unitDeclaration.ID, RepositoryID: 84958515, PRNumber: 450,
		ReviewedBaseSHA: "facefeed", ReviewedHeadSHA: "cafebabe", ProvenHeadSHA: "0badc0de",
		ReviewedTreeSHA: "feedf00d",
		Detail:          `range-diff reports "1:  cafebab ! 1:  0badc0d Change the greeting"`,
		RecordedAt:      ts.Add(2 * time.Hour),
	}

	// Label-intake occurrence fixtures (issue #720). The admitted occurrence
	// derives its admission key from its own coordinates, so a valid fixture
	// sets it from ProposalAdmissionKey rather than a hand-written literal.
	intakeFreshOccurrence, err := domain.NewIntakeOccurrence("owner/repo", 42, 7, "freeside", 1, ts)
	if err != nil {
		t.Fatal(err)
	}
	intakeIssueSource := domain.SpecificationSource{
		Kind:         domain.SpecificationSourceIssueSubject,
		IssueSubject: &domain.IssueSubjectRef{Repo: "owner/repo", RepositoryID: 42, IssueNumber: 7},
	}
	intakeSpecSource := domain.SpecificationSource{
		Kind: domain.SpecificationSourceWorkItemArtifact, WorkItemArtifactID: "spec-art-1",
	}
	intakeAdmittedOccurrence := domain.IntakeOccurrence{
		Repo: "owner/repo", RepositoryID: 42, IssueNumber: 7, Label: "freeside",
		Ordinal: 2, State: domain.IntakeOccurrenceAbsent,
		Admission: &domain.IntakeAdmission{
			ProposalInstanceID: "proposal-1",
			ProposalDigest:     domain.Digest(contentaddr.Sum([]byte("intake-proposal"))),
			Subject: domain.IntakeSubjectBinding{
				ProjectID: "proj-1", SpecificationRunID: "run-spec-1",
				WorkUnitID:           domain.WorkUnitIDForRun("run-spec-1"),
				PolicyArtifactID:     "policy-art-1",
				PolicyArtifactDigest: domain.Digest(contentaddr.Sum([]byte("intake-resolved-policy"))),
				ResolvedPolicyDigest: domain.Digest(contentaddr.Sum([]byte("intake-resolved-policy"))),
				Source:               intakeIssueSource,
			},
		},
		Refusal:      &domain.IntakeStartRefusal{Reason: domain.IntakeRefusalWIPCapExhausted, RecordedAt: ts},
		Supersession: &domain.IntakeSupersession{Reason: domain.IntakeSupersededLabelRemoved, RecordedAt: ts},
		RecordedAt:   ts,
	}
	intakeAdmittedOccurrence.Admission.AdmissionKey = intakeAdmittedOccurrence.ProposalAdmissionKey()
	findingSurface, err := domain.NewDecisionSurface(findingAdjudicationItem)
	if err != nil {
		t.Fatal(err)
	}
	recommendationSource, err := domain.NewRecommendationSourceRecord(domain.RecommendationSourceRecord{
		ItemID: findingAdjudicationItem.ID, Source: domain.RecommendationAgentJudgment,
		Provenance: domain.RecommendationProvenance{AgentJudgment: &domain.AgentJudgmentRecommendationProvenance{
			JudgmentSite:   domain.JudgmentSiteFindingAdjudicator,
			InvocationID:   "review-run-1-2",
			ArtifactDigest: findingAdjudicationItem.FindingAdjudication.AdjudicationDigest,
		}},
		Action: domain.ActionAcceptRecommendedRoute,
		Reason: domain.FindingAdjudicatorRecommendationReason(
			[]domain.FindingAdjudicationEntry{{FindingID: "finding-1", Route: domain.RouteDecline}}),
		DecisionSurfaceDigest: findingSurface.Digest,
	})
	if err != nil {
		t.Fatal(err)
	}
	specRevisionItem := mustItem(t, specRevisionInput(t))

	// Closed-card conclusions (#2097): a dispute concluded by its adjudication
	// with both findings' routes, an item the daemon expired, and a ready item
	// superseded with its replacement named. The open fixtures above keep the
	// explicit-null render.
	adjudicatedDispute := reviewDisputeItem
	adjudicatedDispute.ItemVersion = 2
	adjudicatedDispute.Status = domain.StatusResolved
	if adjudicatedDispute, err = adjudicatedDispute.WithDecidedAt(ts.Add(3 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	adjudication, err := domain.NewDecisionConclusion(ts.Add(3*time.Hour), domain.ConclusionDecision{
		CommandID: "cmd-adjudicate", Action: domain.ActionAdjudicateFindings,
		DeviceID: "dev-1", DeviceDisplayName: "Ben's Mac",
		FindingRoutes: []domain.ConcludedRoute{
			{FindingID: "finding-1", Route: domain.RouteRemediate},
			{FindingID: "finding-2", Route: domain.RouteDecline},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if adjudicatedDispute, err = adjudicatedDispute.WithConclusion(adjudication); err != nil {
		t.Fatal(err)
	}
	expiredItem := publishBlockedItem
	expiredItem.ItemVersion = 2
	expiredItem.Status = domain.StatusExpired
	expiry, err := domain.NewDaemonConclusion(domain.ConcludedByExpiry, ts.Add(4*time.Hour),
		"Expired when the task was abandoned: operator stopped the task.", nil)
	if err != nil {
		t.Fatal(err)
	}
	if expiredItem, err = expiredItem.WithConclusion(expiry); err != nil {
		t.Fatal(err)
	}
	successorID := domain.ItemID("item-1/revision/cmd-2")
	succeededItem := invalidatedItem
	supersession, err := domain.NewDaemonConclusion(domain.ConcludedBySupersession, ts.Add(50*time.Minute),
		"Superseded because the pull request head moved after review.", &successorID)
	if err != nil {
		t.Fatal(err)
	}
	if succeededItem, err = succeededItem.WithConclusion(supersession); err != nil {
		t.Fatal(err)
	}

	// An extra host with every optional value set and two conditions; the
	// daemon's host fixture below renders each absent value as null.
	hostAccount := "runner"
	hostOverride := 2
	executionHost := domain.ExecutionHost{
		ID: "host-1", Name: "studio",
		RunAccount: domain.HostRunAccount{Name: &hostAccount, DaemonOwner: false},
		Reach: &domain.HostReach{
			Address: "studio.local", HostKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIHostKeyFixture",
		},
		CordonedCountOverride: &hostOverride,
		Conditions: []domain.HostObservedCondition{
			{Condition: domain.ExecutionHostUnreachable, Since: ts},
			{Condition: domain.ExecutionHostMemoryPressure, Since: ts.Add(time.Minute)},
		},
	}

	remoteHead := domain.RemoteHead{
		ControlPlaneID: "0123456789abcdef0123456789abcdef", Mode: domain.RemoteHeadPortable,
		ActiveHostID: "studio", ActiveEpoch: 3, CheckpointID: "ckpt-1", JournalFrontier: 42,
		BlobClosureDigest: "sha256:2222222222222222222222222222222222222222222222222222222222222222",
	}

	cases := []struct {
		name  string
		value any
	}{
		{"intake_occurrence", intakeFreshOccurrence},
		{"intake_occurrence_admitted", intakeAdmittedOccurrence},
		{"specification_source_work_item", intakeSpecSource},
		{"specification_source_issue", intakeIssueSource},
		{"attention_item_readiness_invalidation", invalidatedItem},
		{"attention_item_identity_changed", identityInvalidatedItem},
		{"attention_item_elapsed_deadlines", elapsedDeadlinesItem},
		{"attention_item_required_check", requiredCheckItem},
		{"schedule_deadline", deadlineSchedule},
		{"schedule_installation_poll", pollSchedule},
		{"schedule_janitor", janitorSchedule},
		{"schedule_image_upkeep", imageUpkeepSchedule},
		{"schedule_fired", firedSchedule},
		{"schedule_occurrence_pending", pendingOccurrence},
		{"schedule_occurrence_consumed", consumedOccurrence},
		{"schedule_event", scheduleEvent},
		{"attention_item", item},
		{"attention_item_ready_review_guide", guideItem},
		{"attention_item_ready_review_guide_trimmed", trimmedGuideItem},
		{"attention_item_ready_review_guide_omitted", omittedGuideItem},
		{"review_guide", guide},
		{"decision_surface", decisionSurface},
		{"recommendation_source_record", recommendationSource},
		{"attention_item_review_diminishing_yield", diminishingItem},
		{"attention_item_review_diminishing_growth", growthItem},
		{"attention_item_review_diminishing_drift_converged", driftItems[domain.DriftVerdictConverged]},
		{"attention_item_review_diminishing_drift_over_hardened", driftItems[domain.DriftVerdictOverHardened]},
		{"attention_item_review_diminishing_drift_stuck", driftItems[domain.DriftVerdictStuck]},
		{"attention_item_readiness_degraded", degradedItem},
		{"attention_item_blocked", blockedItem},
		{"attention_item_execution_failure", executionFailureItem},
		{"attention_item_execution_failure_alternate_agents", alternateAgentItem},
		{"alternate_agent_retry", alternateAgentRetry},
		{"alternate_agent_retry_parked_move", parkedMoveRetry},
		{"alternate_agent_retry_v1", v1AlternateAgentRetry},
		{"alternate_agent_retry_parked_move_v1", v1ParkedMoveRetry},
		{"attention_item_interpretation_failure", interpretationFailureItem},
		{"attention_item_publish_blocked", publishBlockedItem},
		{"attention_item_publish_blocked_pr_reference", publishBlockedPRReferenceItem},
		{"attention_item_review_dispute", reviewDisputeItem},
		{"attention_item_spec_revision", specRevisionItem},
		{"attention_item_agent_question", agentQuestionItem},
		{"attention_item_agent_question_previous_answers", agentQuestionPreviousItem},
		{"blocked_outcome", blockedOutcome},
		{"attention_item_decided", decidedItem},
		{"attention_item_surface_viewed", surfaceViewedItem},
		{"attention_item_superseded", supersededItem},
		{"attention_item_conclusion_adjudicated", adjudicatedDispute},
		{"attention_item_conclusion_expired", expiredItem},
		{"attention_item_conclusion_superseded", succeededItem},
		{"attention_item_advisory", advisoryItem},
		{"attention_item_review_recovery", recoveryItem},
		{"command", command},
		{"command_question_answers", answerCommand},
		{"subject", subject},
		{"agent_claim", agentClaim},
		{"agent_claim_text", textClaim},
		{"attention_delivery", delivery},
		{"timing_summary", timing},
		{"artifact", artifact},
		{"provenance", provenance},
		{"head_independent_artifact", indepArtifact},
		{"head_independent_provenance", indepProvenance},
		{"device", device},
		{"device_credential", credential},
		{"device_notification_preference", notificationPreference},
		{"pairing_code", pairingCode},
		{"finding", finding},
		{"finding_external", findingExternal},
		{"review_record", reviewRecord},
		{"shadow_review_record", shadowReviewRecord},
		{"classifier_accuracy_sample", classifierAccuracySample},
		{"review_disposition_record", reviewDisposition},
		{"external_finding_disposition_deferred", externalDispositionDeferred},
		{"external_finding_disposition_fixed", externalDispositionFixed},
		{"finding_disposition_supersession_human_command", humanSupersession},
		{"finding_disposition_supersession_auto_route", autoSupersession},
		{"review_failure", reviewFailure},
		{"review_recovery_transition", reviewRecovery},
		{"review_configuration_recovery_transition", configRecovery},
		{"attention_item_review_configuration", configRecoveryItem},
		{"attention_item_finding_adjudication", findingAdjudicationItem},
		{"attention_item_codex_reenrollment", reenrollmentItem},
		{"attention_item_host_loss", hostLossItem},
		{"review_yield_history", yieldHistory},
		{"review_yield_history_diff_metrics", yieldHistoryDiffMetrics},
		{"review_yield_history_drift_verdict", yieldHistoryDriftVerdict},
		{"codex_reenrollment_recovery_transition", reenrollmentTransition},
		{"restart_readiness", domain.RestartReadiness{
			Drain: &domain.UpdateDrainTransition{
				State:      domain.UpdateDrainDraining,
				Build:      "sha256:1111111111111111111111111111111111111111111111111111111111111111",
				OccurredAt: ts,
			},
			Blockers: []domain.RestartBlocker{
				{Kind: domain.RestartBlockerExecutionLaunch, Count: 2},
				{Kind: domain.RestartBlockerCredentialLease, Count: 1},
			},
			AsOf: ts.Add(time.Minute),
		}},
		{"execution_host", executionHost},
		{"execution_host_daemon", domain.ExecutionHost{
			ID: domain.DaemonHostID, Name: "daemon",
			RunAccount: domain.HostRunAccount{DaemonOwner: true},
			Conditions: []domain.HostObservedCondition{},
		}},
		{"control_plane_standalone", domain.ControlPlane{
			ID: "0123456789abcdef0123456789abcdef", Mode: domain.ControlPlaneStandalone,
		}},
		{"enrolled_host", domain.EnrolledHost{
			ID: "studio", PublicKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEnrolledHostKeyFixture", EnrolledAt: ts,
		}},
		{"remote_head_portable", remoteHead},
		{"remote_head_activating", func() domain.RemoteHead {
			head := remoteHead
			head.Mode, head.ActiveEpoch, head.JournalFrontier = domain.RemoteHeadActivating, 1, 0
			return head
		}()},
		{"update_drain_transition", domain.UpdateDrainTransition{
			State:      domain.UpdateDrainDraining,
			Build:      "sha256:1111111111111111111111111111111111111111111111111111111111111111",
			Forced:     true,
			OccurredAt: ts,
		}},
		{"classification", classification},
		{"command_discuss", discussCommand},
		{"client_capability_contract", clientCapabilityContract},
		{"decision_action_surface", decisionActionSurface},
		{"comprehension_event_card_opened", comprehensionCardOpened},
		{"comprehension_event_action_taken", comprehensionActionTaken},
		{"comprehension_defect", comprehensionDefect},
		{"command_with_decision_evidence", commandWithEvidence},
		{"task_submission", domain.TaskSubmission{
			CommandID: "cmd-2", Origin: domain.TaskSubmissionOriginDevice, DeviceID: new(domain.DeviceID("device-1")), ProjectID: "proj-1",
			SourceDigest:       "sha256:1111111111111111111111111111111111111111111111111111111111111111",
			TaskID:             "task-1",
			SpecificationRunID: "run-1",
			Name:               domain.DisplayName{Text: "Improve task navigation", Source: domain.DisplayNameSourceOperator},
		}},
		{"task_submission_lines", domain.TaskSubmission{
			CommandID: "cmd-4", Origin: domain.TaskSubmissionOriginDevice, DeviceID: new(domain.DeviceID("device-1")), ProjectID: "proj-1",
			SourceDigest:       "sha256:1111111111111111111111111111111111111111111111111111111111111111",
			TaskID:             "task-3",
			SpecificationRunID: "run-3",
			Name:               domain.DisplayName{Text: "Improve task navigation", Source: domain.DisplayNameSourceOperator},
			TaskLines: []domain.TaskLineChoice{
				{Role: domain.RoleImplementer, Agent: "claude-b"},
				{Role: domain.RoleReviewer, Agent: "codex"},
			},
		}},
		{"task_submission_lines_v2", domain.TaskSubmission{
			CommandID: "cmd-5", Origin: domain.TaskSubmissionOriginDevice, DeviceID: new(domain.DeviceID("device-1")), ProjectID: "proj-1",
			SourceDigest:       "sha256:1111111111111111111111111111111111111111111111111111111111111111",
			TaskID:             "task-4",
			SpecificationRunID: "run-4",
			Name:               domain.DisplayName{Text: "Improve task navigation", Source: domain.DisplayNameSourceOperator},
			TaskLines: []domain.TaskLineChoice{
				{Role: domain.RoleImplementer, Selection: &domain.TaskLineSelection{
					EnrollmentID: "claude-max-b", ModelID: "claude-sonnet-4-5", Effort: "medium",
				}},
				{Role: domain.RoleReviewer, Selection: &domain.TaskLineSelection{
					EnrollmentID: "codex-pro", ModelID: "gpt-5.1-codex", Effort: "xhigh",
				}},
			},
		}},
		{"task_submission_daemon", domain.TaskSubmission{
			CommandID: "cmd-3", Origin: domain.TaskSubmissionOriginDaemon, ProjectID: "proj-1",
			SourceDigest:       upkeepRefusal.ID,
			TaskID:             "task-2",
			SpecificationRunID: "run-2",
			Name:               domain.DisplayName{Text: "Repair the npm lockfile", Source: domain.DisplayNameSourceName},
		}},
		{"task_attachment", domain.TaskAttachment{
			Digest:           "sha256:2222222222222222222222222222222222222222222222222222222222222222",
			Name:             "design_handoff/screens/home.png",
			MediaType:        domain.TaskAttachmentMediaPNG,
			ClaimedMediaType: "image/png",
			SizeBytes:        48213,
		}},
		{"conversation", conversation},
		{"message", msg},
		{"agent_invocation", invocation},
		{"agent_invocation_artifact_bound", artifactInvocation},
		{"resolved_policy", resolvedPolicy},
		{"policy_key", policyKey},
		{"key_provenance", policyKey.Provenance},
		{"trust_profile", trustProfile},
		{"trust_profile_external_reviewers", trustProfileExternalReviewers},
		{"trust_profile_issue_comment_workflows", trustProfileIssueCommentWorkflows},
		{"trust_profile_issue_workflows", trustProfileIssueWorkflows},
		{"workflow_audit", workflowAudit},
		{"candidate_authorization", authorization},
		{"candidate_authorization_blocked", blockedAuthorization},
		{"candidate_authorization_advisory", advisoryAuthorization},
		{"run", run},
		{"run_unadmitted", domaintest.Run(func(r *domain.Run) { r.Base, r.Stages[0].Attempts = nil, nil })},
		{"task", domain.Task{
			ID: "task-1", ProjectID: "proj-1", Source: &intakeSpecSource,
			SubmittedIssue: &domain.IssueSubjectRef{Repo: "owner/repo", RepositoryID: 42, IssueNumber: 7},
			Name:           domain.DisplayName{Text: "Improve task navigation", Source: domain.DisplayNameSourceIssue},
			CreatedAt:      ts, CampaignIDs: []domain.CampaignID{"campaign-1"},
			LifecycleFacts: []domain.TaskLifecycleFact{
				{Ordinal: 1, Kind: domain.TaskLifecycleStarted, RunID: "run-1", CampaignID: new(domain.CampaignID("campaign-1")), SourceID: "start:run-1", RecordedAt: ts},
				{Ordinal: 2, Kind: domain.TaskLifecycleCompleted, RunID: "run-1", CampaignID: new(domain.CampaignID("campaign-1")), BindingUnitID: new(domain.WorkUnitID("workunit-run-1")), SourceID: "complete:workunit-run-1", RecordedAt: ts},
			},
		}},
		{"task_line", taskLine},
		{"task_line_superseding", supersedingTaskLine},
		{"task_line_change", taskLineChange},
		{"task_line_change_clear", taskLineClear},
		{"task_line_v2", taskLineV2},
		{"task_line_change_v2", taskLineChangeV2},
		{"task_line_change_v2_clear", taskLineClearV2},
		{"task_line_changed", changedTaskLine},
		{"task_line_cleared", clearedTaskLine},
		{"task_line_router_drain_first", routerDrainFirstTaskLine},
		{"task_line_router_soonest_reset", routerSoonestResetTaskLine},
		{"task_line_router_policy_order", routerPolicyOrderTaskLine},
		{"task_line_alternate_agent_move", alternateAgentMoveTaskLine},
		{"task_line_changed_v1", v1ChangedTaskLine},
		{"task_line_cleared_v1", v1ClearedTaskLine},
		{"task_line_router_drain_first_v1", v1RouterDrainFirstTaskLine},
		{"task_line_router_soonest_reset_v1", v1RouterSoonestResetTaskLine},
		{"task_line_router_policy_order_v1", v1RouterPolicyOrderTaskLine},
		{"task_line_alternate_agent_move_v1", v1AlternateAgentMoveTaskLine},
		{"subject_task", domain.Subject{Type: domain.SubjectTask, ID: "task-1", TaskID: new(domain.TaskID("task-1"))}},
		{"production_attempt", productionAttempt},
		{"production_attempt_revision", productionRevisionAttempt},
		{"initiator_config", initiator},
		{"initiator_config_manual", manualInitiator},
		{"stage", stage},
		{"attempt", attempt},
		{"auth_identity", identity},
		{"usage_pool", domain.UsagePool{
			ID: "claude-owner-subscription", Provider: "claude", MaxParallelExecutions: 2, MaxCallsPerSite: 1,
		}},
		{"routing_policy", routingPolicy},
		{"routing_policy_drain_first", drainFirstRoutingPolicy},
		{"pool_usage_observation", poolUsageObservation},
		{"pool_usage_observation_unsupported", poolUsageObservationUnsupported},
		{"pool_usage_observation_failed_keeps_readings", poolUsageObservationFailed},
		{"exhausted_mark", poolUsageObservation.ExhaustedMarks(ts)[1]},
		{"auth_store_mutation_lease", mutationLease},
		{"auth_store_mutation_lease_bound", boundLease},
		{"auth_store_read_hold", readHold},
		{"client_enrollment", enrollment},
		{"enrollment_generation", enrollmentGeneration},
		{"enrollment_generation_cli_held", cliHeldGeneration},
		{"generation_integrity_mark", generationIntegrityMark},
		{"route_fragment", goldenRoute},
		{"adapter_fragment", goldenAdapter},
		{"launch_spec", goldenLaunch},
		{"agent_selection", goldenSelection},
		{"stage_input_snapshot", stageInputs},
		{"stage_input_snapshot_codex", codexStageInput},
		{"stage_input_snapshot_attachments", attachmentsStageInput},
		{"execution_admission", admission},
		{"execution_admission_registry", registryAdmission},
		{"registry_set", registrySetDeclaration},
		{"execution_admission_waived", waivedAdmission},
		{"execution_admission_agent", selectedAgentAdmission},
		{"execution_admission_no_hydration", noHydrationAdmission},
		{"execution_admission_settings_revisions", settingsAdmission},
		{"execution_admission_recipe_binding", recipeBindingAdmission},
		{"execution_admission_execution_host", executionHostAdmission},
		{"execution_admission_uncordoned", uncordonedAdmission},
		{"project_readiness_not_ready", notReady},
		{"project_readiness_file_settings", ready},
		{"execution_admission_agent_explicit_model", selectedClaudeAdmission},
		{"review_admission", selectedReviewAdmission},
		{"review_admission_cli_held", cliHeldReviewAdmission},
		{"execution_admission_task_line", selectedTaskLineAdmission},
		{"execution_admission_recorded_facts", recordedFactsAdmission},
		{"review_admission_recorded_facts", recordedFactsReview},
		{"invocation_admission_facts_execution", writerFacts},
		{"invocation_admission_facts_execution_pre_facts", preFactsWriterFacts},
		{"invocation_admission_facts_execution_legacy", legacyWriterFacts},
		{"invocation_admission_facts_execution_selected", selectedWriterFacts},
		{"invocation_admission_facts_execution_uncordoned", uncordonedWriterFacts},
		{"invocation_admission_facts_review", reviewerFacts},
		{"attention_item_execution_failure_admitted", admittedFailureItem},
		{"adapter_conformance", adapterConformance},
		{"execution_export", export},
		{"execution_outcome_failed", domain.ExecutionOutcome{
			InvocationID: "inv-1", AdmissionID: "sha256:admission",
			Status: domain.ExecutionOutcomeFailed, Summary: "provider refused: quota exhausted",
			Cause: domain.FailureCauseQuota, RecordedAt: ts,
		}},
		{"execution_outcome_canceled", domain.ExecutionOutcome{
			InvocationID: "inv-1", AdmissionID: "sha256:admission",
			Status: domain.ExecutionOutcomeCanceled, Summary: "canceled by the operator", RecordedAt: ts,
		}},
		{"current_import_start", currentImportStart},
		{"project_image", projectImage},
		{"project_image_environment", projectImageWithEnvironment},
		{"project_image_go_environment", projectImageGoEnvironment},
		{"project_image_swift_environment", projectImageSwiftEnvironment},
		{"project_image_go_swift_environment", projectImageGoSwiftEnvironment},
		{"admitted_image_pointer", admittedImagePointer},
		{"image_upkeep_refusal", upkeepRefusal},
		{"image_upkeep_refusal_host_fault", hostFaultRefusal},
		{"repository_tip_observation", tipObservation},
		{"project", project},
		{"image_policy_adoption", policyAdoption},
		{"backend_conformance", backendConformance},
		{"backend_conformance_failed", failedConformance},
		{"backend_conformance_superseded", supersededConformance},
		{"backup_checkpoint", backupCheckpoint},
		{"run_milestone", submittedMilestone},
		{"run_milestone_terminal", terminalMilestone},
		{"run_milestone_outcome", outcomeMilestone},
		{"run_milestone_blocked", blockedMilestone},
		{"run_milestone_completed", completedMilestone},
		{"invocation_observation", invocationObservation},
		{"run_hold_observation", holdObservation},
		{"run_hold_observation_admission_refusal", admissionHoldObservation},
		{"run_hold_observation_admission_unserved", admissionUnservedHold},
		{"run_hold_observation_usage_pool", usagePoolHold},
		{"run_hold_observation_image_upkeep_rebuild", rebuildHold},
		{"run_hold_observation_image_upkeep_adoption", adoptionHold},
		{"run_hold_observation_image_upkeep_maintenance", maintenanceHold},
		{"run_hold_observation_quota_window", quotaWindowHold},
		{"run_hold_observation_quota_window_offers", quotaWindowHoldOffers},
		{"run_hold_observation_machine_capacity", machineCapacityHold},
		{"cordoned_launch_hold", cordonedLaunchFact},
		{"run_hold_observation_cordoned_launch", cordonedLaunchHold},
		{"run_hold_span", holdSpan},
		{"run_hold_span_open", openHoldSpan},
		{"run_clocks", runClocks},
		{"run_clocks_open", runClocksOpen},
		{"work_hours_empty", workHoursEmpty},
		{"work_hours_one_task", workHoursOneTask},
		{"work_hours_crossing_midnight", workHoursCrossing},
		{"work_hours_in_progress", workHoursInProgress},
		{"run_observation", runObservation},
		{"work_unit_declaration", unitDeclaration},
		{"work_unit_pr_binding", unitPRBinding},
		{"ready_item_pr_binding", readyItemPRBinding},
		{"pull_merge_fact", pullMergeFact},
		{"issue_state_fact", issueStateFact},
		{"native_review_observation", nativeReviewObservation},
		{"native_review_clean_pass", nativeReviewCleanPass},
		{"work_unit_completion", unitCompletion},
		{"work_unit_rebase_proof", unitRebaseProof},
		{"work_unit_rebase_refusal", unitRebaseRefusal},
	}
	cases = append(cases, filingLedgerGoldens(t)...)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			value := tc.value
			if item, ok := value.(domain.AttentionItem); ok {
				surface, err := domain.NewDecisionSurface(item)
				if err != nil {
					t.Fatalf("derive %q decision surface: %v", tc.name, err)
				}
				item.DecisionSurface = domain.DecisionSurfaceRef{Epoch: surface.Epoch, Digest: surface.Digest}
				if item.Type == domain.AttentionFindingAdjudication {
					item.Recommendation = &domain.Recommendation{
						Action:     domain.ActionAcceptRecommendedRoute,
						Reason:     recommendationSource.Reason,
						Source:     domain.RecommendationAgentJudgment,
						Provenance: recommendationSource.Provenance,
					}
				}
				value = item
			}
			if v, ok := value.(validator); ok {
				if err := v.Validate(); err != nil {
					t.Fatalf("golden fixture %q is not valid: %v", tc.name, err)
				}
			}
			got, err := json.MarshalIndent(value, "", "  ")
			if err != nil {
				t.Fatalf("marshal %q: %v", tc.name, err)
			}
			golden.Assert(t, tc.name, append(got, '\n'))
		})
	}
}

func TestReadinessGoldenContracts(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 8, 11, 1, 2, 3, 0, time.UTC)
	resolution, err := domain.NewRequirementResolution(domain.RequirementResolutionInput{
		RequirementKey: "repo-change-policy", CheckClass: domain.CheckClassRepoChangePolicy,
		Kind: domain.RequirementRequired, Applicable: true,
		RequirementSetDigest:    "sha256:requirement-set",
		FloorRegistryGeneration: domain.CurrentVerificationFloorRegistryGeneration,
		ResolvedPolicyDigest:    "sha256:policy",
	})
	if err != nil {
		t.Fatal(err)
	}
	lifecycle, err := domain.NewWaiverLifecycleEvent("waiver-1", 1, domain.WaiverLifecycleGranted, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	waiver, err := domain.NewValidatedDegradedWaiver(resolution, "waiver-1", "repo_change_policy",
		domain.WaiverAuthorityHumanApproval, "sha256:grant", lifecycle, now)
	if err != nil {
		t.Fatal(err)
	}
	state, err := domain.NewNonPassingCheckState(resolution, domain.AdvisoryFailed, &waiver)
	if err != nil {
		t.Fatal(err)
	}
	verdict, err := domain.EvaluateReadiness(domain.EvaluationTarget{CandidateHead: "head-sha"}, []domain.RequirementResolution{resolution}, []domain.CheckState{state}, func(r domain.RequirementResolution, w domain.ValidatedDegradedWaiver) error {
		return domain.ValidateDegradedWaiver(r, lifecycle, w)
	})
	if err != nil {
		t.Fatal(err)
	}
	summary := domain.ReadinessSummary{
		Class: verdict.Class, EvaluationSetDigest: verdict.EvaluationSetDigest,
	}
	proofResolution, err := domain.NewRequirementResolution(domain.RequirementResolutionInput{
		RequirementKey: "review", CheckClass: domain.CheckClassIndependentReview,
		Kind: domain.RequirementRequired, Applicable: true, BaseDependent: true,
		RequirementSetDigest:    "sha256:requirement-set",
		FloorRegistryGeneration: domain.CurrentVerificationFloorRegistryGeneration,
		ResolvedPolicyDigest:    "sha256:policy",
	})
	if err != nil {
		t.Fatal(err)
	}
	base := domain.BaseRevision{
		Repo: "freeside-ai/freeside", RepositoryID: 1, BaseRef: "refs/heads/main", BaseSHA: "base-sha",
	}
	proof, err := domain.NewCheckProof(proofResolution, "head-sha", &base, "sha256:review-config")
	if err != nil {
		t.Fatal(err)
	}
	// The same requirement proved on the prospective merge of the head into
	// the base (a base-advance re-entry). The plain proof above must keep its
	// bytes: it stands for every proof stored before merge_sha existed.
	mergeIdentity := domain.ProspectiveMergeIdentity{BaseSHA: base.BaseSHA, HeadSHA: "head-sha", MergeSHA: "merge-sha"}
	mergeProof, err := domain.NewProspectiveMergeCheckProof(proofResolution, mergeIdentity, base, "sha256:review-config")
	if err != nil {
		t.Fatal(err)
	}
	mergeTarget := domain.EvaluationTarget{CandidateHead: "head-sha", Base: &base, MergeSHA: mergeIdentity.MergeSHA}
	// The card-facing detail (issue #982) projected from the same target,
	// verdict, and states as the verdict itself: clean from the passed review
	// alone, degraded from the review beside the waived policy failure.
	passedState, err := domain.NewPassedCheckState(proofResolution, proof)
	if err != nil {
		t.Fatal(err)
	}
	target := domain.EvaluationTarget{CandidateHead: "head-sha", Base: &base}
	cleanVerdict, err := domain.EvaluateReadiness(target, []domain.RequirementResolution{proofResolution}, []domain.CheckState{passedState}, nil)
	if err != nil {
		t.Fatal(err)
	}
	cleanDetail, err := domain.NewReadinessDetail(target, cleanVerdict, []domain.CheckState{passedState}, base.BaseSHA, "")
	if err != nil {
		t.Fatal(err)
	}
	// The handoff found the target tip moved past the evidence base and
	// verified the head's merge into it (#1735).
	movedTipDetail, err := domain.NewReadinessDetail(target, cleanVerdict, []domain.CheckState{passedState}, "tip-sha", "handoff-merge-sha")
	if err != nil {
		t.Fatal(err)
	}
	degradedVerdict, err := domain.EvaluateReadiness(target, []domain.RequirementResolution{resolution, proofResolution}, []domain.CheckState{passedState, state}, func(r domain.RequirementResolution, w domain.ValidatedDegradedWaiver) error {
		return domain.ValidateDegradedWaiver(r, lifecycle, w)
	})
	if err != nil {
		t.Fatal(err)
	}
	degradedDetail, err := domain.NewReadinessDetail(target, degradedVerdict, []domain.CheckState{state, passedState}, base.BaseSHA, "")
	if err != nil {
		t.Fatal(err)
	}
	// Blocked is representable in the detail shape (a required non-pass with
	// no waiver) but never on a ready item, which the summary's ready-only
	// classes enforce; the golden pins the shape and the item pins the refusal.
	blockedDetail := cleanDetail
	blockedDetail.Requirements = append(slices.Clone(cleanDetail.Requirements), domain.ReadinessRequirement{
		RequirementKey: "unwaived-policy", CheckClass: domain.CheckClassRepoChangePolicy,
		Kind: domain.RequirementRequired, State: domain.ReadinessRequirementFailed,
	})
	if err := blockedDetail.Validate(); err != nil {
		t.Fatal(err)
	}
	if blockedDetail.Class() != domain.ReadinessBlocked {
		t.Fatalf("blocked detail class = %q", blockedDetail.Class())
	}
	blockedInput := validItemInput(domain.AttentionReadyForFinalReview)
	blockedInput.PRHeadSHA = "head-sha"
	blockedInput.Readiness = &domain.ReadinessSummary{
		Class: domain.ReadinessReadyClean, EvaluationSetDigest: blockedDetail.EvaluationSetDigest,
	}
	blockedInput.ReadinessDetail = &blockedDetail
	if _, err := domain.NewAttentionItem(blockedInput, nil); !errors.Is(err, domain.ErrReadinessDetailInconsistent) {
		t.Fatalf("ready item with a blocked detail error = %v, want ErrReadinessDetailInconsistent", err)
	}
	fixtures := []struct {
		name  string
		value any
	}{
		{"requirement_resolution", resolution},
		{"check_proof", proof},
		{"check_proof_prospective_merge", mergeProof},
		{"evaluation_target", target},
		{"evaluation_target_prospective_merge", mergeTarget},
		{"waiver_lifecycle_event", lifecycle},
		{"validated_degraded_waiver", waiver},
		{"check_state", state},
		{"readiness_summary", summary},
		{"readiness_verdict", verdict},
		{"readiness_detail_clean", cleanDetail},
		{"readiness_detail_degraded", degradedDetail},
		{"readiness_detail_blocked", blockedDetail},
		{"readiness_detail_moved_tip", movedTipDetail},
	}
	for _, fixture := range fixtures {
		t.Run(fixture.name, func(t *testing.T) {
			body, err := json.MarshalIndent(fixture.value, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			golden.Assert(t, fixture.name, append(body, '\n'))
		})
	}
}
